package phase3

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const MaxRunnerConfigName = 200
const MinRunnerWorkers = 1
const MaxRunnerWorkers = 10

var (
	ErrRunnerOffline         = errors.New("runner is offline")
	ErrConfigSyncUnsupported = errors.New("runner does not support live configuration sync; upgrade Admin")
	ErrOperationPending      = errors.New("a configuration update is already pending for this runner")
	ErrOperationResolved     = errors.New("configuration operation is no longer pending")
	ErrConfigAckMismatch     = errors.New("administrator applied a different configuration")
)

// RevisionConflictError reports a stale base revision; Unwrap keeps
// errors.Is(err, store.ErrConflict) true for existing HTTP error handling.
type RevisionConflictError struct {
	CurrentRevision int64
}

func (e *RevisionConflictError) Error() string {
	return fmt.Sprintf("configuration revision changed (current revision %d)", e.CurrentRevision)
}

func (e *RevisionConflictError) Unwrap() error { return store.ErrConflict }

type RunnerConfigValues struct {
	Name        string   `json:"name"`
	State       string   `json:"state"`
	WorkerLimit int      `json:"worker_limit"`
	Proxies     []string `json:"proxies"`
}

// MarshalJSON keeps the documented "proxies" field name while the Go field
// avoids collision with the package's proxy terminology.
func (c RunnerConfigValues) MarshalJSON() ([]byte, error) {
	type wire struct {
		Name        string   `json:"name"`
		State       string   `json:"state"`
		WorkerLimit int      `json:"worker_limit"`
		Proxies     []string `json:"proxies"`
	}
	if c.Proxies == nil {
		c.Proxies = []string{}
	}
	return json.Marshal(wire{c.Name, c.State, c.WorkerLimit, c.Proxies})
}

func (c *RunnerConfigValues) UnmarshalJSON(data []byte) error {
	type wire struct {
		Name        string   `json:"name"`
		State       string   `json:"state"`
		WorkerLimit int      `json:"worker_limit"`
		Proxies     []string `json:"proxies"`
	}
	var w wire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	c.Name, c.State, c.WorkerLimit = w.Name, w.State, w.WorkerLimit
	if w.Proxies == nil {
		c.Proxies = []string{}
	} else {
		c.Proxies = w.Proxies
	}
	return nil
}

type RunnerRuntime struct {
	Connected     bool       `json:"connected"`
	ActiveJobs    int        `json:"active_jobs"`
	LastSeenAt    *time.Time `json:"last_seen_at,omitempty"`
	CPUPercent    float64    `json:"cpu_percent"`
	MemoryPercent float64    `json:"memory_percent"`
	AppVersion    string     `json:"app_version,omitempty"`
}

type RunnerSync struct {
	Status      string     `json:"status"`
	OperationID *uuid.UUID `json:"operation_id,omitempty"`
	Error       string     `json:"error,omitempty"`
}

type RunnerSnapshot struct {
	RunnerID       uuid.UUID          `json:"runner_id"`
	ConfigRevision int64              `json:"config_revision"`
	Config         RunnerConfigValues `json:"config"`
	ProxySHA256    string             `json:"proxy_sha256"`
	Runtime        RunnerRuntime      `json:"runtime"`
	Sync           RunnerSync         `json:"sync"`
	CreatedAt      time.Time          `json:"created_at"`
}

type RunnerConfigOperation struct {
	ID           uuid.UUID          `json:"operation_id"`
	RunnerID     uuid.UUID          `json:"runner_id"`
	BaseRevision int64              `json:"base_revision"`
	Origin       string             `json:"origin"`
	Config       RunnerConfigValues `json:"config"`
	ProxySHA256  string             `json:"proxy_sha256"`
	Status       string             `json:"status"`
	Error        string             `json:"error,omitempty"`
	CreatedAt    time.Time          `json:"created_at"`
}

func canonicalProxyText(proxies []string) string {
	return strings.Join(proxies, "\n") + "\n"
}

// RunnerProxiesHash hashes the exact LF canonical file form used by the
// Admin proxy manager (which always terminates the file with one newline).
func RunnerProxiesHash(proxies []string) string {
	sum := sha256.Sum256([]byte(canonicalProxyText(proxies)))
	return hex.EncodeToString(sum[:])
}

func NormalizeRunnerConfig(name, state string, workers int, proxies []string) (RunnerConfigValues, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > MaxRunnerConfigName {
		return RunnerConfigValues{}, fmt.Errorf("name must be 1-%d characters", MaxRunnerConfigName)
	}
	state = strings.TrimSpace(state)
	if state != "ready" && state != "maintenance" {
		return RunnerConfigValues{}, errors.New("state must be ready or maintenance")
	}
	if workers < MinRunnerWorkers || workers > MaxRunnerWorkers {
		return RunnerConfigValues{}, fmt.Errorf("workers must be between %d and %d", MinRunnerWorkers, MaxRunnerWorkers)
	}
	text := strings.Join(proxies, "\n")
	parsed, err := ParseRunnerProxies(text)
	if err != nil {
		return RunnerConfigValues{}, err
	}
	if parsed == nil {
		parsed = []string{}
	}
	return RunnerConfigValues{Name: name, State: state, WorkerLimit: workers, Proxies: parsed}, nil
}

func (s *Store) runnerSnapshotQuery(ctx context.Context, id *uuid.UUID) ([]RunnerSnapshot, error) {
	query := `SELECT r.id,r.name,r.state,r.slot_limit,r.active_slots,r.connected,
		r.cpu_percent,r.memory_percent,r.last_seen_at,r.app_version,r.created_at,r.config_revision,
		COALESCE((SELECT array_agg(p.proxy ORDER BY p.line_no) FROM phase3.runner_proxies p WHERE p.runner_id=r.id),'{}'::text[]),
		COALESCE(o.id,'00000000-0000-0000-0000-000000000000'::uuid), COALESCE(o.status,'confirmed'), COALESCE(o.error,'')
		FROM phase3.runners r
		LEFT JOIN LATERAL (
			SELECT id,status,error FROM phase3.runner_config_operations
			WHERE runner_id=r.id ORDER BY created_at DESC,id DESC LIMIT 1
		) o ON true`
	args := []any{}
	if id != nil {
		query += ` WHERE r.id=$1`
		args = append(args, *id)
	}
	query += ` ORDER BY r.name,r.id`
	rows, err := s.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunnerSnapshot{}
	for rows.Next() {
		var snap RunnerSnapshot
		var proxies []string
		var opID uuid.UUID
		var status, opErr string
		if err := rows.Scan(&snap.RunnerID, &snap.Config.Name, &snap.Config.State,
			&snap.Config.WorkerLimit, &snap.Runtime.ActiveJobs, &snap.Runtime.Connected,
			&snap.Runtime.CPUPercent, &snap.Runtime.MemoryPercent, &snap.Runtime.LastSeenAt,
			&snap.Runtime.AppVersion, &snap.CreatedAt, &snap.ConfigRevision,
			&proxies, &opID, &status, &opErr); err != nil {
			return nil, err
		}
		if proxies == nil {
			proxies = []string{}
		}
		snap.Config.Proxies = proxies
		snap.ProxySHA256 = RunnerProxiesHash(proxies)
		snap.Sync.Status = status
		snap.Sync.Error = opErr
		if opID != uuid.Nil {
			id := opID
			snap.Sync.OperationID = &id
		}
		out = append(out, snap)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if id != nil && len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, nil
}

func (s *Store) RunnerSnapshot(ctx context.Context, id uuid.UUID) (RunnerSnapshot, error) {
	items, err := s.runnerSnapshotQuery(ctx, &id)
	if err != nil {
		return RunnerSnapshot{}, err
	}
	if len(items) == 0 {
		return RunnerSnapshot{}, ErrNotFound
	}
	return items[0], nil
}

func (s *Store) RunnerSnapshots(ctx context.Context) ([]RunnerSnapshot, error) {
	return s.runnerSnapshotQuery(ctx, nil)
}

func (s *Store) SubmitRunnerConfig(ctx context.Context, id uuid.UUID, baseRevision int64, name, state string, workers int, proxies []string, origin string) (RunnerConfigOperation, RunnerSnapshot, error) {
	if origin != "board" && origin != "admin" {
		return RunnerConfigOperation{}, RunnerSnapshot{}, errors.New("origin must be board or admin")
	}
	cfg, err := NormalizeRunnerConfig(name, state, workers, proxies)
	if err != nil {
		return RunnerConfigOperation{}, RunnerSnapshot{}, err
	}
	proxyHash := RunnerProxiesHash(cfg.Proxies)
	configJSON, err := json.Marshal(cfg)
	if err != nil {
		return RunnerConfigOperation{}, RunnerSnapshot{}, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return RunnerConfigOperation{}, RunnerSnapshot{}, err
	}
	defer tx.Rollback(ctx)

	var current int64
	var connected bool
	var capabilities []string
	err = tx.QueryRow(ctx, `SELECT config_revision,connected,capabilities FROM phase3.runners WHERE id=$1 FOR UPDATE`, id).Scan(&current, &connected, &capabilities)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunnerConfigOperation{}, RunnerSnapshot{}, ErrNotFound
	}
	if err != nil {
		return RunnerConfigOperation{}, RunnerSnapshot{}, err
	}
	if baseRevision != current {
		return RunnerConfigOperation{}, RunnerSnapshot{}, &RevisionConflictError{CurrentRevision: current}
	}
	var pending bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM phase3.runner_config_operations WHERE runner_id=$1 AND status='pending')`, id).Scan(&pending); err != nil {
		return RunnerConfigOperation{}, RunnerSnapshot{}, err
	}
	if pending {
		return RunnerConfigOperation{}, RunnerSnapshot{}, ErrOperationPending
	}
	if !connected {
		return RunnerConfigOperation{}, RunnerSnapshot{}, ErrRunnerOffline
	}
	if !hasCapability(capabilities, "config_sync") {
		return RunnerConfigOperation{}, RunnerSnapshot{}, ErrConfigSyncUnsupported
	}
	op := RunnerConfigOperation{ID: uuid.New(), RunnerID: id, BaseRevision: baseRevision, Origin: origin, Config: cfg, ProxySHA256: proxyHash, Status: "pending"}
	err = tx.QueryRow(ctx, `INSERT INTO phase3.runner_config_operations(id,runner_id,base_revision,origin,config,proxy_sha256,status) VALUES($1,$2,$3,$4,$5::jsonb,$6,'pending') RETURNING created_at`, op.ID, id, baseRevision, origin, string(configJSON), proxyHash).Scan(&op.CreatedAt)
	if err != nil {
		return RunnerConfigOperation{}, RunnerSnapshot{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RunnerConfigOperation{}, RunnerSnapshot{}, err
	}
	snap, err := s.RunnerSnapshot(ctx, id)
	if err != nil {
		return RunnerConfigOperation{}, RunnerSnapshot{}, err
	}
	s.publish(id, "config")
	return op, snap, nil
}

func (s *Store) failOperationTx(ctx context.Context, tx pgx.Tx, opID uuid.UUID, message string) error {
	_, err := tx.Exec(ctx, `UPDATE phase3.runner_config_operations SET status='failed',error=$2,completed_at=now() WHERE id=$1 AND status='pending'`, opID, message)
	return err
}

func (s *Store) ConfirmRunnerConfig(ctx context.Context, runnerID, opID uuid.UUID, proxyHash string, proxyCount int) (RunnerSnapshot, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return RunnerSnapshot{}, err
	}
	defer tx.Rollback(ctx)

	var baseRevision int64
	var configRaw []byte
	var expectedHash, status string
	err = tx.QueryRow(ctx, `SELECT base_revision,config,proxy_sha256,status FROM phase3.runner_config_operations WHERE id=$1 AND runner_id=$2 FOR UPDATE`, opID, runnerID).Scan(&baseRevision, &configRaw, &expectedHash, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunnerSnapshot{}, ErrNotFound
	}
	if err != nil {
		return RunnerSnapshot{}, err
	}
	if status != "pending" {
		return RunnerSnapshot{}, ErrOperationResolved
	}
	var cfg RunnerConfigValues
	if err := json.Unmarshal(configRaw, &cfg); err != nil {
		return RunnerSnapshot{}, err
	}
	var current int64
	err = tx.QueryRow(ctx, `SELECT config_revision FROM phase3.runners WHERE id=$1 FOR UPDATE`, runnerID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunnerSnapshot{}, ErrNotFound
	}
	if err != nil {
		return RunnerSnapshot{}, err
	}
	failReason := ""
	if current != baseRevision {
		failReason = "configuration revision changed while update was pending"
	} else if proxyHash != expectedHash || proxyCount != len(cfg.Proxies) {
		failReason = fmt.Sprintf("proxy sync mismatch: expected %d lines with hash %s", len(cfg.Proxies), expectedHash)
	}
	if failReason != "" {
		if err := s.failOperationTx(ctx, tx, opID, failReason); err != nil {
			return RunnerSnapshot{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return RunnerSnapshot{}, err
		}
		s.publish(runnerID, "config")
		snap, snapErr := s.RunnerSnapshot(ctx, runnerID)
		if errors.Is(snapErr, ErrNotFound) {
			return RunnerSnapshot{}, ErrConfigAckMismatch
		}
		if snapErr != nil {
			return RunnerSnapshot{}, snapErr
		}
		return snap, ErrConfigAckMismatch
	}
	_, err = tx.Exec(ctx, `UPDATE phase3.runners SET name=$2,state=$3,slot_limit=$4,config_revision=config_revision+1 WHERE id=$1`, runnerID, cfg.Name, cfg.State, cfg.WorkerLimit)
	if err != nil {
		return RunnerSnapshot{}, err
	}
	if err := replaceRunnerProxiesTx(ctx, tx, runnerID, cfg.Proxies); err != nil {
		return RunnerSnapshot{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE phase3.runner_config_operations SET status='confirmed',error='',completed_at=now() WHERE id=$1`, opID); err != nil {
		return RunnerSnapshot{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RunnerSnapshot{}, err
	}
	s.publish(runnerID, "config")
	snap, err := s.RunnerSnapshot(ctx, runnerID)
	if err != nil {
		return RunnerSnapshot{}, err
	}
	return snap, nil
}

func (s *Store) FailRunnerConfig(ctx context.Context, runnerID, opID uuid.UUID, message string) (RunnerSnapshot, error) {
	if strings.TrimSpace(message) == "" {
		message = "administrator rejected configuration update"
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return RunnerSnapshot{}, err
	}
	defer tx.Rollback(ctx)
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM phase3.runner_config_operations WHERE id=$1 AND runner_id=$2 FOR UPDATE`, opID, runnerID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunnerSnapshot{}, ErrNotFound
	}
	if err != nil {
		return RunnerSnapshot{}, err
	}
	if status == "pending" {
		if err := s.failOperationTx(ctx, tx, opID, message); err != nil {
			return RunnerSnapshot{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return RunnerSnapshot{}, err
		}
		s.publish(runnerID, "config")
	} else {
		_ = tx.Rollback(ctx)
	}
	return s.RunnerSnapshot(ctx, runnerID)
}

// FailExpiredConfigOperations marks pending updates failed after timeout so
// a disconnected/lost Admin response can never leave a runner permanently
// blocked from new leases.
func (s *Store) FailExpiredConfigOperations(ctx context.Context, olderThan time.Duration) (int, error) {
	if olderThan <= 0 {
		olderThan = 30 * time.Second
	}
	rows, err := s.DB.Query(ctx, `UPDATE phase3.runner_config_operations SET status='failed',error='configuration update timed out before administrator confirmation',completed_at=now() WHERE status='pending' AND created_at < now() - $1::interval RETURNING runner_id`, olderThan.String())
	if err != nil {
		return 0, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		s.publish(id, "config")
	}
	return len(ids), nil
}

// RunnerApplicableConfig returns the current confirmed config and revision
// used by the Admin protocol handshake and snapshot reconciliation.
func (s *Store) RunnerApplicableConfig(ctx context.Context, id uuid.UUID) (RunnerSnapshot, error) {
	return s.RunnerSnapshot(ctx, id)
}
