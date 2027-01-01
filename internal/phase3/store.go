package phase3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"camoucat.local/server/internal/domain"
	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const MaxImportAccounts = 100000
const MaxRunnerProxies = 100000
const DefaultMaxAttempts = 200
const queueCapacityFactor = 3

const (
	pendingDownloadPredicate = `state='succeeded' AND downloaded_at IS NULL`
	activeCopiedPredicate    = `state IN ('queued','assigned','running') AND roblox_account_id IS NOT NULL`
)

func ParseRunnerProxies(text string) ([]string, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	proxies := make([]string, 0, len(lines))
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if _, err := domain.ParseProxyLine(line, "http"); err != nil {
			return nil, fmt.Errorf("proxy line %d: %s", i+1, err.Error())
		}
		proxies = append(proxies, line)
	}
	if len(proxies) > MaxRunnerProxies {
		return nil, fmt.Errorf("at most %d proxies per runner", MaxRunnerProxies)
	}
	return proxies, nil
}

var (
	ErrNoJob    = store.ErrNoJob
	ErrNotFound = store.ErrNotFound
	ErrConflict = store.ErrConflict
)

type Store struct {
	DB     *pgxpool.Pool
	events *eventBroker
}

func NewStore(db *pgxpool.Pool) (*Store, error) {
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if err := requeueActiveJobs(ctx, tx, nil, nil, "server_restarted", "server restarted; attempt requeued"); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE phase3.runners SET connected=false,active_slots=0`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE phase3.jobs SET requested_runner_id=NULL WHERE state='queued' AND requested_runner_id IS NOT NULL`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE phase3.runner_config_operations SET status='failed',error='server restarted while configuration update was pending',completed_at=now() WHERE status='pending'`); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &Store{DB: db, events: newEventBroker()}, nil
}

const jobColumns = `id,type,state,requested_runner_id,runner_id,roblox_account_id,payload,result,attempt_number,max_attempts,active_attempt_id,cancel_requested,error_code,error_message,created_at,started_at,finished_at`

type Job struct {
	domain.Job
	MaxAttempts int  `json:"max_attempts"`
	FinishAcc   bool `json:"finish_acc"`
}

func scanJob(row pgx.Row) (Job, error) {
	var j Job
	var payload, result []byte
	if err := row.Scan(&j.ID, &j.Type, &j.State, &j.RequestedRunnerID, &j.RunnerID, &j.RobloxAccountID, &payload, &result, &j.AttemptNumber, &j.MaxAttempts, &j.ActiveAttemptID, &j.CancelRequested, &j.ErrorCode, &j.ErrorMessage, &j.CreatedAt, &j.StartedAt, &j.FinishedAt); err != nil {
		return j, isNotFound(err)
	}
	if err := json.Unmarshal(payload, &j.Payload); err != nil {
		return j, err
	}
	if len(result) > 0 {
		if err := json.Unmarshal(result, &j.Result); err != nil {
			return j, err
		}
	}
	j.RobloxUsername, _ = j.Payload["username"].(string)
	j.FinishAcc, _ = j.Payload["finish_acc"].(bool)
	return j, nil
}

func isNotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}

func cookieHash(cookie string) string {
	sum := sha256.Sum256([]byte(cookie))
	return hex.EncodeToString(sum[:])
}

var cookieChunkRE = regexp.MustCompile(`[A-Za-z0-9+/=_-]{40,}`)

func cookieUID(cookie string) string {
	for _, chunk := range cookieChunkRE.FindAllString(cookie, -1) {
		chunk = strings.TrimLeft(chunk, "_")
		chunk = strings.NewReplacer("-", "+", "_", "/").Replace(chunk)
		raw, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(chunk, "="))
		if err != nil {
			continue
		}
		if !bytes.Contains(raw, []byte("uname")) || !bytes.Contains(raw, []byte("uid")) {
			continue
		}
		if uid := cookieLabelUID(raw); uid != "" {
			return uid
		}
	}
	return ""
}

func cookieLabelUID(raw []byte) string {
	for i := 0; i+3 <= len(raw); i++ {
		if string(raw[i:i+3]) != "uid" {
			continue
		}
		if i > 0 && (raw[i-1] == '_' || raw[i-1] >= '0' && raw[i-1] <= '9' || raw[i-1] >= 'A' && raw[i-1] <= 'Z' || raw[i-1] >= 'a' && raw[i-1] <= 'z') {
			continue
		}
		j := i + 3
		for j < len(raw) && (raw[j] < 0x20 || raw[j] > 0x7e) {
			j++
		}
		start := j
		for j < len(raw) && raw[j] >= '0' && raw[j] <= '9' {
			j++
		}
		if length := j - start; length >= 5 && length <= 20 {
			return string(raw[start:j])
		}
	}
	return ""
}

func hasCapability(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

func (s *Store) RunnerHello(ctx context.Context, id uuid.UUID, name, os, version string, slots int, capabilities []string) error {
	return s.RunnerHelloResume(ctx, id, name, os, version, slots, capabilities, nil)
}

func (s *Store) RunnerHelloResume(ctx context.Context, id uuid.UUID, name, os, version string, slots int, capabilities []string, activeAttemptIDs []string) error {
	return s.RunnerHelloResumeName(ctx, id, name, os, version, slots, capabilities, activeAttemptIDs, false)
}

func (s *Store) RunnerHelloResumeName(ctx context.Context, id uuid.UUID, name, os, version string, slots int, capabilities []string, activeAttemptIDs []string, nameChanged bool) error {
	name, err := store.RunnerRegistration(id, name, os, 2)
	if err != nil {
		return err
	}
	if capabilities == nil {
		capabilities = []string{}
	}
	keep := []uuid.UUID(nil)
	if activeAttemptIDs != nil {
		keep = []uuid.UUID{}
		for _, raw := range activeAttemptIDs {
			if u, parseErr := uuid.Parse(raw); parseErr == nil {
				keep = append(keep, u)
			}
		}
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := requeueActiveJobs(ctx, tx, &id, keep, "runner_reconnected", "runner reconnected; stale attempt requeued"); err != nil {
		return err
	}
	active := 0
	if keep != nil {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs WHERE runner_id=$1 AND state IN ('assigned','running')`, id).Scan(&active); err != nil {
			return err
		}
	}
	storedSlots := slots
	if storedSlots < MinRunnerWorkers || storedSlots > MaxRunnerWorkers {
		storedSlots = 2
	}
	if _, err = tx.Exec(ctx, `INSERT INTO phase3.runners(id,name,os,app_version,slot_limit,state,capabilities,connected,active_slots,last_seen_at) VALUES($1,$2,$3,$4,$5,'ready',$6,true,$7,now()) ON CONFLICT(id) DO UPDATE SET name=CASE WHEN $8::boolean OR phase3.runners.name='' THEN $2 ELSE phase3.runners.name END,os=$3,app_version=$4,slot_limit=CASE WHEN phase3.runners.slot_limit BETWEEN 1 AND 10 THEN phase3.runners.slot_limit ELSE $5 END,capabilities=$6,connected=true,active_slots=$7,last_seen_at=now()`, id, name, os, version, storedSlots, capabilities, active, nameChanged); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(id, "runtime")
	return nil
}

func (s *Store) RunnerName(ctx context.Context, id uuid.UUID) (string, error) {
	var name string
	err := s.DB.QueryRow(ctx, `SELECT name FROM phase3.runners WHERE id=$1`, id).Scan(&name)
	return name, err
}

func (s *Store) RunnerDisconnected(ctx context.Context, id uuid.UUID) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	var capabilities []string
	err = tx.QueryRow(ctx, `SELECT capabilities FROM phase3.runners WHERE id=$1 FOR UPDATE`, id).Scan(&capabilities)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = tx.Commit(ctx)
		return
	}
	if err != nil {
		return
	}
	if hasCapability(capabilities, "resume_jobs") {

		_, err = tx.Exec(ctx, `UPDATE phase3.runners SET connected=false,last_seen_at=now() WHERE id=$1`, id)
		if err != nil {
			return
		}
		_, err = tx.Exec(ctx, `INSERT INTO phase3.job_events(job_id,attempt_id,level,phase,message,data) SELECT id,active_attempt_id,'warning','connection','runner WebSocket dropped; attempt kept for resume',$1::jsonb FROM phase3.jobs WHERE runner_id=$2 AND state IN ('assigned','running') AND active_attempt_id IS NOT NULL`, map[string]any{"reason": "runner_disconnected"}, id)
		if err != nil {
			return
		}
		if _, err = tx.Exec(ctx, `UPDATE phase3.runner_config_operations SET status='failed',error='runner disconnected before configuration confirmation',completed_at=now() WHERE runner_id=$1 AND status='pending'`, id); err != nil {
			return
		}
		if _, err = tx.Exec(ctx, `UPDATE phase3.jobs SET requested_runner_id=NULL WHERE state='queued' AND requested_runner_id=$1`, id); err != nil {
			return
		}
		if tx.Commit(ctx) == nil {
			s.publish(id, "runtime")
		}
		return
	}
	if _, err = tx.Exec(ctx, `UPDATE phase3.runners SET connected=false,active_slots=0,last_seen_at=now() WHERE id=$1`, id); err != nil {
		return
	}
	if _, err = tx.Exec(ctx, `UPDATE phase3.runner_config_operations SET status='failed',error='runner disconnected before configuration confirmation',completed_at=now() WHERE runner_id=$1 AND status='pending'`, id); err != nil {
		return
	}
	if err = requeueActiveJobs(ctx, tx, &id, nil, "runner_disconnected", "runner disconnected; job requeued"); err != nil {
		return
	}
	if _, err = tx.Exec(ctx, `UPDATE phase3.jobs SET requested_runner_id=NULL WHERE state='queued' AND requested_runner_id=$1`, id); err != nil {
		return
	}
	if tx.Commit(ctx) == nil {
		s.publish(id, "runtime")
	}
}

func requeueActiveJobs(ctx context.Context, tx pgx.Tx, runnerID *uuid.UUID, keepAttemptIDs []uuid.UUID, errorCode, errorMessage string) error {
	query := `SELECT id,active_attempt_id,cancel_requested,roblox_account_id,attempt_number,max_attempts FROM phase3.jobs WHERE state IN ('assigned','running')`
	args := []any{}
	if runnerID != nil {
		query += ` AND runner_id=$1`
		args = append(args, *runnerID)
	}
	if keepAttemptIDs != nil {
		query += ` AND (active_attempt_id IS NULL OR NOT (active_attempt_id = ANY($` + fmt.Sprint(len(args)+1) + `)))`
		args = append(args, keepAttemptIDs)
	}
	query += ` ORDER BY created_at,id FOR UPDATE`
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	type activeJob struct {
		id          uuid.UUID
		attempt     *uuid.UUID
		cancel      bool
		account     *uuid.UUID
		attempts    int
		maxAttempts int
	}
	var jobs []activeJob
	for rows.Next() {
		var item activeJob
		if err := rows.Scan(&item.id, &item.attempt, &item.cancel, &item.account, &item.attempts, &item.maxAttempts); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range jobs {
		code, message := errorCode, errorMessage
		state := "queued"
		if item.cancel {
			state, code, message = "canceled", "canceled", "job canceled"
		} else if item.attempts >= item.maxAttempts {
			state, message = "failed", "attempt limit reached"
		}
		if state == "queued" {
			if _, err := tx.Exec(ctx, `UPDATE phase3.jobs SET state='queued',runner_id=NULL,active_attempt_id=NULL,lease_expires_at=NULL,error_code=$2,error_message=$3 WHERE id=$1`, item.id, code, message); err != nil {
				return err
			}
		} else {
			if state == "canceled" {
				if _, err := tx.Exec(ctx, `UPDATE phase3.jobs SET state='canceled',cancel_requested=true,active_attempt_id=NULL,lease_expires_at=NULL,error_code=$2,error_message=$3,finished_at=now() WHERE id=$1`, item.id, code, message); err != nil {
					return err
				}
			} else {
				if _, err := tx.Exec(ctx, `UPDATE phase3.jobs SET state='failed',active_attempt_id=NULL,lease_expires_at=NULL,error_code=$2,error_message=$3,finished_at=now() WHERE id=$1`, item.id, code, message); err != nil {
					return err
				}
			}
			if item.account != nil {
				if _, err := tx.Exec(ctx, `UPDATE roblox_accounts SET deleted_at=COALESCE(deleted_at,now()),updated_at=now() WHERE id=$1 AND state='persistent'`, *item.account); err != nil {
					return err
				}
			}
		}
		if item.attempt != nil {
			level, phase := "error", "lease"
			if state == "canceled" {
				level, phase = "warning", "cancel"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO phase3.job_events(job_id,attempt_id,level,phase,message,data) VALUES($1,$2,$3,$4,$5,$6)`, item.id, *item.attempt, level, phase, code+": "+message, map[string]any{"state": state, "reason": errorCode}); err != nil {
				return err
			}
		}
	}
	if runnerID != nil && keepAttemptIDs != nil {
		_, err = tx.Exec(ctx, `UPDATE phase3.runners SET active_slots=(SELECT count(*) FROM phase3.jobs WHERE runner_id=$1 AND state IN ('assigned','running')) WHERE id=$1`, *runnerID)
	} else if runnerID != nil {
		_, err = tx.Exec(ctx, `UPDATE phase3.runners SET active_slots=0 WHERE id=$1`, *runnerID)
	} else {
		_, err = tx.Exec(ctx, `UPDATE phase3.runners SET active_slots=0`)
	}
	return err
}

func (s *Store) QueuePaused(ctx context.Context) (bool, error) {
	var paused bool
	err := s.DB.QueryRow(ctx, `SELECT paused FROM phase3.queue_state WHERE id`).Scan(&paused)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return paused, err
}

func (s *Store) SetQueuePaused(ctx context.Context, paused bool) error {
	_, err := s.DB.Exec(ctx, `INSERT INTO phase3.queue_state(id,paused,updated_at) VALUES(true,$1,now())
		ON CONFLICT (id) DO UPDATE SET paused=$1,updated_at=now()`, paused)
	return err
}

func (s *Store) Lease(ctx context.Context, runnerID uuid.UUID) (store.Assignment, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return store.Assignment{}, err
	}
	defer tx.Rollback(ctx)
	var paused bool
	err = tx.QueryRow(ctx, `SELECT paused FROM phase3.queue_state WHERE id FOR SHARE`).Scan(&paused)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return store.Assignment{}, err
	}
	if paused {
		return store.Assignment{}, ErrNoJob
	}
	var slots, slotLimit int
	var connected bool
	var capabilities []string
	var proxyCursor int
	var runnerState string
	err = tx.QueryRow(ctx, `SELECT active_slots,slot_limit,connected,capabilities,proxy_cursor,state FROM phase3.runners WHERE id=$1 FOR UPDATE`, runnerID).Scan(&slots, &slotLimit, &connected, &capabilities, &proxyCursor, &runnerState)
	if errors.Is(err, pgx.ErrNoRows) {
		return store.Assignment{}, ErrNoJob
	}
	if err != nil {
		return store.Assignment{}, err
	}
	var pendingConfig bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM phase3.runner_config_operations WHERE runner_id=$1 AND status='pending')`, runnerID).Scan(&pendingConfig); err != nil {
		return store.Assignment{}, err
	}
	if runnerState == "maintenance" || !connected || slots >= slotLimit || pendingConfig {
		return store.Assignment{}, ErrNoJob
	}
	var proxy string
	nextCursor := proxyCursor + 1
	err = tx.QueryRow(ctx, `SELECT proxy FROM phase3.runner_proxies WHERE runner_id=$1 ORDER BY line_no OFFSET $2 LIMIT 1`, runnerID, proxyCursor).Scan(&proxy)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return store.Assignment{}, err
	}
	if errors.Is(err, pgx.ErrNoRows) {
		proxy = ""
		var proxyCount int
		err = tx.QueryRow(ctx, `SELECT count(*) FROM phase3.runner_proxies WHERE runner_id=$1`, runnerID).Scan(&proxyCount)
		if err != nil {
			return store.Assignment{}, err
		}
		if proxyCount > 0 {
			if err := tx.QueryRow(ctx, `SELECT proxy FROM phase3.runner_proxies WHERE runner_id=$1 ORDER BY line_no LIMIT 1`, runnerID).Scan(&proxy); err != nil {
				return store.Assignment{}, err
			}
			nextCursor = 1
		} else {
			nextCursor = 0
		}
	}
	finishAccCapable := false
	for _, capability := range capabilities {
		if capability == "finish_acc" {
			finishAccCapable = true
			break
		}
	}
	var jobID uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM phase3.jobs WHERE state='queued' AND requested_runner_id=$1 AND ($2::boolean OR payload->>'finish_acc' IS DISTINCT FROM 'true') ORDER BY created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, runnerID, finishAccCapable).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {

		err = tx.QueryRow(ctx, `SELECT id FROM phase3.jobs WHERE state='queued' AND requested_runner_id IS NULL AND ($1::boolean OR payload->>'finish_acc' IS DISTINCT FROM 'true') ORDER BY created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, finishAccCapable).Scan(&jobID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return store.Assignment{}, ErrNoJob
	}
	if err != nil {
		return store.Assignment{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE phase3.runners SET active_slots=active_slots+1,proxy_cursor=$2 WHERE id=$1 AND connected AND active_slots<slot_limit`, runnerID, nextCursor)
	if err != nil {
		return store.Assignment{}, err
	}
	if tag.RowsAffected() == 0 {
		return store.Assignment{}, ErrNoJob
	}
	attempt := uuid.New()
	job, err := scanJob(tx.QueryRow(ctx, `UPDATE phase3.jobs SET state='assigned',runner_id=$2,attempt_number=attempt_number+1,active_attempt_id=$3,lease_expires_at=now()+interval '5 minutes',started_at=COALESCE(started_at,now()),cancel_requested=false,error_code='',error_message='' WHERE id=$1 RETURNING `+jobColumns, jobID, runnerID, attempt))
	if err != nil {
		return store.Assignment{}, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO phase3.job_events(job_id,attempt_id,level,phase,message,data) VALUES($1,$2,'info','assignment',$3,$4)`, jobID, attempt, fmt.Sprintf("attempt %d assigned", job.AttemptNumber), map[string]any{"runner_id": runnerID.String()}); err != nil {
		return store.Assignment{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return store.Assignment{}, err
	}
	s.publish(runnerID, "runtime")
	cookie, _ := job.Payload["cookie"].(string)
	username, _ := job.Payload["username"].(string)
	password, _ := job.Payload["password"].(string)
	finishAcc, _ := job.Payload["finish_acc"].(bool)
	return store.Assignment{Job: job.Job, AttemptID: attempt, Payload: map[string]any{
		"roblox_account": map[string]any{"username": username, "password": password, "cookie": cookie},
		"proxy":          proxy,
		"finish_acc":     finishAcc,
	}}, nil
}

func (s *Store) Heartbeat(ctx context.Context, runnerID, attemptID uuid.UUID, cpuPercent, memoryPercent float64) error {
	if cpuPercent < 0 || cpuPercent > 100 || memoryPercent < 0 || memoryPercent > 100 {
		return fmt.Errorf("cpu_percent and memory_percent must be between 0 and 100")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE phase3.runners SET connected=true,last_seen_at=now(),cpu_percent=$2,memory_percent=$3 WHERE id=$1`, runnerID, cpuPercent, memoryPercent)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if attemptID != uuid.Nil {
		tag, err = tx.Exec(ctx, `UPDATE phase3.jobs SET lease_expires_at=now()+interval '5 minutes' WHERE active_attempt_id=$1 AND runner_id=$2 AND state IN ('assigned','running')`, attemptID, runnerID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("no active attempt")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(runnerID, "runtime")
	return nil
}

func (s *Store) StartAttempt(ctx context.Context, runnerID, attemptID uuid.UUID) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE phase3.jobs SET state='running' WHERE active_attempt_id=$1 AND runner_id=$2 AND state='assigned'`, attemptID, runnerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("attempt is not assigned")
	}
	if _, err = tx.Exec(ctx, `INSERT INTO phase3.job_events(job_id,attempt_id,level,phase,message,data) SELECT id,active_attempt_id,'info','assignment','runner acknowledged the attempt',$3 FROM phase3.jobs WHERE active_attempt_id=$1 AND runner_id=$2`, attemptID, runnerID, map[string]any{"runner_id": runnerID.String()}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) AddEvent(ctx context.Context, runnerID, attemptID uuid.UUID, level, phase, message string, data map[string]any) error {
	if level == "" {
		level = "info"
	}
	if data == nil {
		data = map[string]any{}
	}
	if domain.RunnerErrorNeedsName(message) {
		var runnerName string
		if err := s.DB.QueryRow(ctx, `SELECT name FROM phase3.runners WHERE id=$1`, runnerID).Scan(&runnerName); err == nil {
			message = domain.FormatRunnerError(runnerName, message)
		}
	}
	_, _ = s.DB.Exec(ctx, `UPDATE phase3.jobs SET lease_expires_at=now()+interval '5 minutes' WHERE active_attempt_id=$1 AND runner_id=$2 AND state IN ('assigned','running')`, attemptID, runnerID)
	tag, err := s.DB.Exec(ctx, `INSERT INTO phase3.job_events(job_id,attempt_id,level,phase,message,data) SELECT id,active_attempt_id,$3,$4,$5,$6 FROM phase3.jobs WHERE active_attempt_id=$1 AND runner_id=$2 AND state IN ('assigned','running')`, attemptID, runnerID, level, phase, message, data)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("attempt is not active")
	}
	return nil
}

func successUpdates(result map[string]any) map[string]any {
	updates := map[string]any{}
	for _, field := range []string{"username", "password", "roblox_cookie"} {
		if value, _ := result[field].(string); value != "" {
			key := field
			if key == "roblox_cookie" {
				key = "cookie"
			}
			updates[key] = value
		}
	}
	return updates
}

func validateSuccessResult(payload []byte, originalHash string, result map[string]any, updates map[string]any) (map[string]any, error) {
	var account map[string]any
	if err := json.Unmarshal(payload, &account); err != nil {
		return nil, err
	}
	finishAcc, _ := account["finish_acc"].(bool)
	originalCookie := text(account, "cookie")
	resultCookie, _ := result["roblox_cookie"].(string)
	if resultCookie == "" {
		return nil, fmt.Errorf("a successful result must include roblox_cookie")
	}
	if finishAcc {
		if cookieHash(resultCookie) == originalHash {
			return nil, fmt.Errorf("finish_acc success requires a rotated cookie")
		}
		expectedUID := cookieUID(originalCookie)
		if expectedUID == "" {
			return nil, fmt.Errorf("finish_acc job cookie has no uid to verify")
		}
		verifiedUID, _ := result["verified_uid"].(string)
		if verifiedUID == "" {
			return nil, fmt.Errorf("finish_acc success must include verified_uid")
		}
		if verifiedUID != expectedUID {
			return nil, fmt.Errorf("verified_uid does not match the job cookie")
		}
		if rotatedUID := cookieUID(resultCookie); rotatedUID != "" && rotatedUID != expectedUID {
			return nil, fmt.Errorf("rotated cookie belongs to another account")
		}
	} else if cookieHash(resultCookie) != originalHash {
		return nil, fmt.Errorf("a successful result must use the job cookie")
	}
	for key, value := range updates {
		account[key] = value
	}
	if text(account, "username") == "" || text(account, "password") == "" || text(account, "cookie") == "" {
		return nil, fmt.Errorf("a successful result must leave username, password and cookie non-empty")
	}
	return account, nil
}

func updateHarvestedAccount(ctx context.Context, tx pgx.Tx, robloxAccountID *uuid.UUID, account map[string]any) error {
	if robloxAccountID == nil {
		return nil
	}
	tag, err := tx.Exec(ctx, `UPDATE roblox_accounts SET username=$2,password=$3,cookie=$4,state='harvested',harvest_text=$2||':'||$3||':'||$4,deleted_at=NULL,updated_at=now() WHERE id=$1 AND state='persistent'`, *robloxAccountID, text(account, "username"), text(account, "password"), text(account, "cookie"))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("copied account is no longer consistent")
	}
	return nil
}

func (s *Store) CompleteAttempt(ctx context.Context, runnerID, attemptID uuid.UUID, result map[string]any) error {
	outcome, _ := result["outcome"].(string)
	if outcome != "succeeded" && outcome != "failed" && outcome != "canceled" {
		return fmt.Errorf("invalid outcome")
	}
	updates := map[string]any{}
	if outcome == "succeeded" {
		updates = successUpdates(result)
	}
	encoded, err := json.Marshal(updates)
	if err != nil {
		return err
	}
	errorCode, _ := result["error_code"].(string)
	errorMessage, _ := result["error_message"].(string)
	if outcome != "succeeded" && domain.RunnerErrorNeedsName(errorMessage) {
		var runnerName string
		if nameErr := s.DB.QueryRow(ctx, `SELECT name FROM phase3.runners WHERE id=$1`, runnerID).Scan(&runnerName); nameErr == nil {
			errorMessage = domain.FormatRunnerError(runnerName, errorMessage)
		}
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var jobID uuid.UUID
	var state string
	var attempts, maxAttempts int
	var payload []byte
	var originalHash string
	var robloxAccountID *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id,state,attempt_number,max_attempts,payload,cookie_hash,roblox_account_id FROM phase3.jobs WHERE active_attempt_id=$1 AND runner_id=$2 FOR UPDATE`, attemptID, runnerID).Scan(&jobID, &state, &attempts, &maxAttempts, &payload, &originalHash, &robloxAccountID)
	if err != nil {
		return isNotFound(err)
	}
	if state != "assigned" && state != "running" {
		return nil
	}
	if outcome == "succeeded" {
		account, err := validateSuccessResult(payload, originalHash, result, updates)
		if err != nil {
			return err
		}
		if err := updateHarvestedAccount(ctx, tx, robloxAccountID, account); err != nil {
			return err
		}
	}

	next := outcome
	var finished any = time.Now()
	if outcome == "failed" && attempts < maxAttempts {
		next = "queued"
		finished = nil
	}
	if next == "queued" {
		_, err = tx.Exec(ctx, `UPDATE phase3.jobs SET state='queued',runner_id=NULL,active_attempt_id=NULL,lease_expires_at=NULL,error_code=$2,error_message=$3,payload=payload||$4::jsonb WHERE id=$1`, jobID, errorCode, errorMessage, encoded)
	} else {
		_, err = tx.Exec(ctx, `UPDATE phase3.jobs SET state=$2,result=$3,error_code=$4,error_message=$5,finished_at=$6,lease_expires_at=NULL,active_attempt_id=NULL,payload=payload||$7::jsonb WHERE id=$1`, jobID, next, result, errorCode, errorMessage, finished, encoded)
		if err == nil && next != "succeeded" && robloxAccountID != nil {
			_, err = tx.Exec(ctx, `UPDATE roblox_accounts SET deleted_at=COALESCE(deleted_at,now()),updated_at=now() WHERE id=$1 AND state='persistent'`, *robloxAccountID)
		}
	}
	if err != nil {
		return err
	}
	eventMessage := fmt.Sprintf("attempt %d %s", attempts, outcome)
	if errorCode != "" || errorMessage != "" {
		eventMessage += ": " + strings.TrimSpace(errorCode+" "+errorMessage)
	}
	eventLevel := "info"
	if outcome != "succeeded" {
		eventLevel = "error"
	}
	if _, err = tx.Exec(ctx, `INSERT INTO phase3.job_events(job_id,attempt_id,level,phase,message,data) VALUES($1,$2,$3,'result',$4,$5)`, jobID, attemptID, eventLevel, eventMessage, map[string]any{"outcome": outcome}); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE phase3.runners SET active_slots=GREATEST(active_slots-1,0),last_seen_at=now() WHERE id=$1`, runnerID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(runnerID, "runtime")
	return nil
}

func (s *Store) CompleteLateResult(ctx context.Context, runnerID, jobID, attemptID uuid.UUID, result map[string]any) error {
	outcome, _ := result["outcome"].(string)
	if outcome != "succeeded" && outcome != "failed" && outcome != "canceled" {
		return fmt.Errorf("invalid outcome")
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var state string
	var attempts int
	var payload []byte
	var originalHash string
	var robloxAccountID, activeAttempt *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT state,attempt_number,payload,cookie_hash,roblox_account_id,active_attempt_id FROM phase3.jobs WHERE id=$1 FOR UPDATE`, jobID).Scan(&state, &attempts, &payload, &originalHash, &robloxAccountID, &activeAttempt)
	if err != nil {
		return isNotFound(err)
	}
	if state == "succeeded" || state == "failed" || state == "canceled" {
		return tx.Commit(ctx)
	}
	if activeAttempt != nil {
		return fmt.Errorf("attempt is not active")
	}
	if outcome != "succeeded" {
		return tx.Commit(ctx)
	}
	var known bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM phase3.job_events WHERE job_id=$1 AND attempt_id=$2)`, jobID, attemptID).Scan(&known); err != nil {
		return err
	}
	if !known {
		return fmt.Errorf("attempt is not active")
	}
	updates := successUpdates(result)
	account, err := validateSuccessResult(payload, originalHash, result, updates)
	if err != nil {
		return err
	}
	if err := updateHarvestedAccount(ctx, tx, robloxAccountID, account); err != nil {
		return err
	}
	encoded, err := json.Marshal(updates)
	if err != nil {
		return err
	}
	errorCode, _ := result["error_code"].(string)
	errorMessage, _ := result["error_message"].(string)
	if _, err = tx.Exec(ctx, `UPDATE phase3.jobs SET state='succeeded',result=$2,error_code=$3,error_message=$4,finished_at=now(),active_attempt_id=NULL,lease_expires_at=NULL,runner_id=$5,payload=payload||$6::jsonb WHERE id=$1`, jobID, result, errorCode, errorMessage, runnerID, encoded); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO phase3.job_events(job_id,attempt_id,level,phase,message,data) VALUES($1,$2,'info','result',$3,$4)`, jobID, attemptID, fmt.Sprintf("late attempt %d succeeded", attempts), map[string]any{"outcome": "succeeded", "late": true}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(runnerID, "runtime")
	return nil
}

func (s *Store) ReapExpired(ctx context.Context) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id,runner_id,attempt_number,max_attempts,cancel_requested,active_attempt_id,roblox_account_id FROM phase3.jobs WHERE state IN ('assigned','running') AND ((lease_expires_at IS NOT NULL AND lease_expires_at<=now()) OR cancel_requested) ORDER BY created_at,id LIMIT 100 FOR UPDATE SKIP LOCKED`)
	if err != nil {
		return err
	}
	type expired struct {
		id, runner    uuid.UUID
		attempts, max int
		cancel        bool
		attempt       *uuid.UUID
		account       *uuid.UUID
	}
	var jobs []expired
	for rows.Next() {
		var item expired
		if err := rows.Scan(&item.id, &item.runner, &item.attempts, &item.max, &item.cancel, &item.attempt, &item.account); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	changed := map[uuid.UUID]struct{}{}
	for _, item := range jobs {
		changed[item.runner] = struct{}{}
		if _, err := tx.Exec(ctx, `UPDATE phase3.runners SET active_slots=GREATEST(active_slots-1,0) WHERE id=$1`, item.runner); err != nil {
			return err
		}
		state, errorCode, errorMessage := "queued", "lease_expired", "attempt lease expired; job requeued"
		if item.cancel {
			state, errorCode, errorMessage = "canceled", "canceled", "job canceled"
		} else if item.attempts >= item.max {
			state, errorMessage = "failed", "attempt limit reached"
		}
		var err error
		if state == "queued" {
			_, err = tx.Exec(ctx, `UPDATE phase3.jobs SET state='queued',runner_id=NULL,active_attempt_id=NULL,lease_expires_at=NULL,error_code=$2,error_message=$3 WHERE id=$1`, item.id, errorCode, errorMessage)
		} else {
			_, err = tx.Exec(ctx, `UPDATE phase3.jobs SET state=$2,active_attempt_id=NULL,lease_expires_at=NULL,error_code=$3,error_message=$4,finished_at=now() WHERE id=$1`, item.id, state, errorCode, errorMessage)
			if err == nil && state != "succeeded" && item.account != nil {
				_, err = tx.Exec(ctx, `UPDATE roblox_accounts SET deleted_at=COALESCE(deleted_at,now()),updated_at=now() WHERE id=$1 AND state='persistent'`, *item.account)
			}
		}
		if err != nil {
			return err
		}
		if item.attempt != nil {
			if _, err = tx.Exec(ctx, `INSERT INTO phase3.job_events(job_id,attempt_id,level,phase,message,data) VALUES($1,$2,'error','lease',$3,$4)`, item.id, *item.attempt, errorCode+": "+errorMessage, map[string]any{"state": state}); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE phase3.jobs j SET requested_runner_id=NULL FROM phase3.runners r WHERE j.requested_runner_id=r.id AND j.state='queued' AND NOT r.connected`); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for id := range changed {
		s.publish(id, "runtime")
	}
	return nil
}

func parseLine(row string) (map[string]any, error) {
	row = strings.TrimSpace(row)
	fields := strings.SplitN(row, ":", 3)
	if len(fields) != 3 || fields[2] == "" || strings.ContainsAny(row, " \t\r") || hasControl(row) {
		return nil, fmt.Errorf("expected username:password:<cookie>")
	}
	return map[string]any{"username": fields[0], "password": fields[1], "cookie": fields[2]}, nil
}

func hasControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

type ImportResult struct {
	Inserted   int
	Duplicates int
	Invalid    int
	Ignored    int
	Errors     []domain.ImportError
}

func lockQueueCapacity(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('phase3-queue-capacity',0))`)
	return err
}

func queueRoomTx(ctx context.Context, tx pgx.Tx) (int, error) {
	var capacity, active int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(slot_limit),0) FROM phase3.runners WHERE connected AND state='ready'`).Scan(&capacity); err != nil {
		return 0, err
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs WHERE state IN ('queued','assigned','running')`).Scan(&active); err != nil {
		return 0, err
	}
	room := capacity*queueCapacityFactor - active
	if room < 0 {
		room = 0
	}
	return room, nil
}

func (s *Store) InsertAccounts(ctx context.Context, text string, maxAttempts int, runnerID *uuid.UUID, finishAcc bool, limit int) (ImportResult, error) {
	result := ImportResult{}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	if runnerID != nil {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM phase3.runners WHERE id=$1)`, *runnerID).Scan(&exists); err != nil {
			return result, err
		}
		if !exists {
			return result, ErrNotFound
		}
	}
	if err := lockQueueCapacity(ctx, tx); err != nil {
		return result, err
	}
	room, err := queueRoomTx(ctx, tx)
	if err != nil {
		return result, err
	}
	processed := 0
	for i, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if limit > 0 && processed >= limit {
			result.Ignored++
			continue
		}
		processed++
		if room <= 0 {
			result.Ignored++
			continue
		}
		account, err := parseLine(line)
		if err != nil {
			result.Invalid++
			result.Errors = append(result.Errors, domain.ImportError{Line: i + 1, Message: err.Error()})
			continue
		}
		account["finish_acc"] = finishAcc
		payload, err := json.Marshal(account)
		if err != nil {
			return ImportResult{}, err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO phase3.jobs(id,requested_runner_id,payload,cookie_hash,max_attempts) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, uuid.New(), runnerID, payload, cookieHash(account["cookie"].(string)), maxAttempts)
		if err != nil {
			return ImportResult{}, err
		}
		if tag.RowsAffected() == 1 {
			result.Inserted++
			room--
		} else {
			result.Duplicates++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return ImportResult{}, err
	}
	return result, nil
}

func healCopiedAccounts(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `UPDATE roblox_accounts r
		SET username=NULLIF(j.payload->>'username',''),password=NULLIF(j.payload->>'password',''),cookie=j.payload->>'cookie',state='harvested',
			harvest_text=(j.payload->>'username')||':'||(j.payload->>'password')||':'||(j.payload->>'cookie'),deleted_at=NULL,updated_at=now()
		FROM phase3.jobs j
		WHERE j.roblox_account_id=r.id AND j.state='succeeded' AND r.state='persistent' AND r.deleted_at IS NULL
			AND COALESCE(j.payload->>'username','')<>'' AND COALESCE(j.payload->>'password','')<>'' AND COALESCE(j.payload->>'cookie','')<>''`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE roblox_accounts r SET deleted_at=now(),updated_at=now()
		WHERE r.state='persistent' AND r.deleted_at IS NULL
			AND EXISTS (SELECT 1 FROM phase3.jobs j WHERE j.roblox_account_id=r.id)`)
	return err
}

func copyConsistentTx(ctx context.Context, tx pgx.Tx, maxAttempts int, runnerID *uuid.UUID, finishAcc bool, limit int) (int, error) {
	if err := lockQueueCapacity(ctx, tx); err != nil {
		return 0, err
	}
	if err := healCopiedAccounts(ctx, tx); err != nil {
		return 0, err
	}
	room, err := queueRoomTx(ctx, tx)
	if err != nil {
		return 0, err
	}
	if room <= 0 {
		return 0, nil
	}
	if limit <= 0 || limit > room {
		limit = room
	}
	tag, err := tx.Exec(ctx, `WITH eligible AS (
			SELECT r.id FROM roblox_accounts r
			WHERE r.state='persistent' AND r.deleted_at IS NULL AND r.cookie<>''
				AND NOT EXISTS (SELECT 1 FROM phase3.jobs j WHERE j.roblox_account_id=r.id)
				AND NOT EXISTS (SELECT 1 FROM phase3.jobs j WHERE j.cookie_hash=encode(sha256(convert_to(r.cookie,'UTF8')),'hex'))
				AND NOT EXISTS (SELECT 1 FROM jobs m WHERE m.roblox_account_id=r.id AND m.state IN ('queued','assigned','running'))
			ORDER BY r.created_at,r.id
			LIMIT $3::int
			FOR UPDATE OF r SKIP LOCKED
		), archived AS (
			UPDATE roblox_accounts r SET deleted_at=now(),updated_at=now()
			FROM eligible e WHERE r.id=e.id
			RETURNING r.id,r.username,r.password,r.cookie
		)
		INSERT INTO phase3.jobs(id,roblox_account_id,requested_runner_id,payload,cookie_hash,max_attempts)
		SELECT gen_random_uuid(),a.id,$4,jsonb_build_object('username',COALESCE(a.username,''),'password',COALESCE(a.password,''),'cookie',a.cookie,'finish_acc',$2::boolean),encode(sha256(convert_to(a.cookie,'UTF8')),'hex'),$1
		FROM archived a ON CONFLICT DO NOTHING`, maxAttempts, finishAcc, limit, runnerID)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func (s *Store) CopyConsistent(ctx context.Context, maxAttempts int, runnerID *uuid.UUID, finishAcc bool, limit int) (int, error) {
	if runnerID != nil {
		var exists bool
		if err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM phase3.runners WHERE id=$1)`, *runnerID).Scan(&exists); err != nil {
			return 0, err
		}
		if !exists {
			return 0, ErrNotFound
		}
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	copied, err := copyConsistentTx(ctx, tx, maxAttempts, runnerID, finishAcc, limit)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return copied, nil
}

func (s *Store) EnsureHarvestedTarget(ctx context.Context) (int, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('masterboard-phase3-target', 0))`).Scan(&locked); err != nil {
		return 0, err
	}
	if !locked {
		return 0, nil
	}
	var target int
	if err := tx.QueryRow(ctx, `SELECT phase3_target FROM masterboard_settings WHERE id=true FOR SHARE`).Scan(&target); err != nil {
		return 0, err
	}
	if target == 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	var paused bool
	if err := tx.QueryRow(ctx, `SELECT paused FROM phase3.queue_state WHERE id=true FOR SHARE`).Scan(&paused); err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		paused = true
	}
	if paused {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	if err := healCopiedAccounts(ctx, tx); err != nil {
		return 0, err
	}
	var harvested, inflight int
	if err := tx.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM roblox_accounts WHERE state='harvested' AND deleted_at IS NULL),
		(SELECT count(*) FROM phase3.jobs WHERE `+activeCopiedPredicate+`)`).Scan(&harvested, &inflight); err != nil {
		return 0, err
	}
	shortfall := target - harvested - inflight
	if shortfall <= 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	if shortfall > MaxImportAccounts {
		shortfall = MaxImportAccounts
	}
	copied, err := copyConsistentTx(ctx, tx, DefaultMaxAttempts, nil, false, shortfall)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return copied, nil
}

func (s *Store) GetJob(ctx context.Context, id uuid.UUID) (Job, error) {
	return scanJob(s.DB.QueryRow(ctx, `SELECT `+jobColumns+` FROM phase3.jobs WHERE id=$1`, id))
}

func (s *Store) JobEvents(ctx context.Context, jobID uuid.UUID) ([]domain.JobEvent, error) {
	rows, err := s.DB.Query(ctx, `SELECT id,attempt_id,level,phase,message,data,created_at FROM phase3.job_events WHERE job_id=$1 ORDER BY id LIMIT 1000`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.JobEvent{}
	for rows.Next() {
		var e domain.JobEvent
		var data []byte
		if err := rows.Scan(&e.ID, &e.AttemptID, &e.Level, &e.Phase, &e.Message, &data, &e.CreatedAt); err != nil {
			return nil, err
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &e.Data); err != nil {
				return nil, err
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) ListJobs(ctx context.Context, state, query string, limit, offset int) ([]Job, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+jobColumns+` FROM phase3.jobs WHERE ($1='' OR state=$1) AND ($2='' OR payload->>'username' ILIKE '%'||$2||'%' OR id::text LIKE $2||'%') ORDER BY created_at DESC,id DESC LIMIT $3 OFFSET $4`, state, query, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *Store) CountJobs(ctx context.Context, state, query string) (int, error) {
	var total int
	err := s.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs WHERE ($1='' OR state=$1) AND ($2='' OR payload->>'username' ILIKE '%'||$2||'%' OR id::text LIKE $2||'%')`, state, query).Scan(&total)
	return total, err
}

func (s *Store) CleanDoneJobs(ctx context.Context) (int, error) {
	tag, err := s.DB.Exec(ctx, `DELETE FROM phase3.jobs WHERE state IN ('succeeded','failed','canceled')`)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

func (s *Store) Summary(ctx context.Context) (map[string]int, error) {
	rows, err := s.DB.Query(ctx, `SELECT state,count(*) FROM phase3.jobs GROUP BY state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{"queued": 0, "assigned": 0, "running": 0, "succeeded": 0, "failed": 0, "canceled": 0, "pending_download": 0}
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			return nil, err
		}
		out[state] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	var pending int
	if err := s.DB.QueryRow(ctx, `SELECT count(*) FROM phase3.jobs WHERE `+pendingDownloadPredicate).Scan(&pending); err != nil {
		return nil, err
	}
	out["pending_download"] = pending
	return out, nil
}

type CancelTarget = store.CancelTarget

func (s *Store) CancelJob(ctx context.Context, id uuid.UUID) (CancelTarget, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return CancelTarget{}, err
	}
	defer tx.Rollback(ctx)
	var state string
	var attempts int
	var runner, attempt, account *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT state,attempt_number,runner_id,active_attempt_id,roblox_account_id FROM phase3.jobs WHERE id=$1 FOR UPDATE`, id).Scan(&state, &attempts, &runner, &attempt, &account)
	if err != nil {
		return CancelTarget{}, isNotFound(err)
	}
	if state != "queued" && state != "assigned" && state != "running" {
		return CancelTarget{}, ErrNotFound
	}
	target := CancelTarget{RunnerID: runner, AttemptID: attempt}
	if state == "queued" {
		if err := cancelQueuedJob(ctx, tx, id, attempts, account); err != nil {
			return CancelTarget{}, err
		}
		return CancelTarget{}, tx.Commit(ctx)
	}

	if err := requestCancel(ctx, tx, id, attempt); err != nil {
		return CancelTarget{}, err
	}
	return target, tx.Commit(ctx)
}

func cancelQueuedJob(ctx context.Context, tx pgx.Tx, id uuid.UUID, attempts int, account *uuid.UUID) error {
	if _, err := tx.Exec(ctx, `DELETE FROM phase3.jobs WHERE id=$1`, id); err != nil {
		return err
	}
	if account == nil {
		return nil
	}
	if attempts == 0 {
		_, err := tx.Exec(ctx, `UPDATE roblox_accounts SET deleted_at=NULL,updated_at=now() WHERE id=$1 AND state='persistent'`, *account)
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE roblox_accounts SET deleted_at=COALESCE(deleted_at,now()),updated_at=now() WHERE id=$1 AND state='persistent'`, *account)
	return err
}

func requestCancel(ctx context.Context, tx pgx.Tx, id uuid.UUID, attempt *uuid.UUID) error {
	if _, err := tx.Exec(ctx, `UPDATE phase3.jobs SET cancel_requested=true,error_code='cancel_requested',error_message='cancellation requested' WHERE id=$1`, id); err != nil {
		return err
	}
	if attempt == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO phase3.job_events(job_id,attempt_id,level,phase,message,data) VALUES($1,$2,'warning','cancel','job cancel requested',$3)`, id, *attempt, map[string]any{"cancel_requested": true})
	return err
}

type CancelAllTarget struct {
	JobID     uuid.UUID
	RunnerID  *uuid.UUID
	AttemptID *uuid.UUID
}

type CancelAllResult struct {
	Canceled int
	Targets  []CancelAllTarget
}

func (s *Store) CancelAllJobs(ctx context.Context) (CancelAllResult, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return CancelAllResult{}, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id,state,attempt_number,runner_id,active_attempt_id,roblox_account_id,cancel_requested FROM phase3.jobs WHERE state IN ('queued','assigned','running') ORDER BY created_at,id FOR UPDATE`)
	if err != nil {
		return CancelAllResult{}, err
	}
	type activeJob struct {
		id       uuid.UUID
		state    string
		attempts int
		runner   *uuid.UUID
		attempt  *uuid.UUID
		account  *uuid.UUID
		already  bool
	}
	var jobs []activeJob
	for rows.Next() {
		var item activeJob
		if err := rows.Scan(&item.id, &item.state, &item.attempts, &item.runner, &item.attempt, &item.account, &item.already); err != nil {
			rows.Close()
			return CancelAllResult{}, err
		}
		jobs = append(jobs, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return CancelAllResult{}, err
	}
	result := CancelAllResult{}
	for _, item := range jobs {
		result.Canceled++
		if item.state == "queued" {
			if err := cancelQueuedJob(ctx, tx, item.id, item.attempts, item.account); err != nil {
				return CancelAllResult{}, err
			}
			continue
		}
		if !item.already {
			if err := requestCancel(ctx, tx, item.id, item.attempt); err != nil {
				return CancelAllResult{}, err
			}
		}
		result.Targets = append(result.Targets, CancelAllTarget{JobID: item.id, RunnerID: item.runner, AttemptID: item.attempt})
	}
	if err := tx.Commit(ctx); err != nil {
		return CancelAllResult{}, err
	}
	return result, nil
}

func (s *Store) RetryJob(ctx context.Context, id uuid.UUID) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var state string
	if err := tx.QueryRow(ctx, `SELECT state FROM phase3.jobs WHERE id=$1 FOR UPDATE`, id).Scan(&state); err != nil {
		return isNotFound(err)
	}
	if state != "failed" && state != "canceled" {
		return ErrConflict
	}
	if err := lockQueueCapacity(ctx, tx); err != nil {
		return err
	}
	room, err := queueRoomTx(ctx, tx)
	if err != nil {
		return err
	}
	if room <= 0 {
		return fmt.Errorf("%w: phase 3 queue capacity reached", ErrConflict)
	}
	if _, err := tx.Exec(ctx, `UPDATE phase3.jobs SET state='queued',max_attempts=GREATEST(max_attempts,attempt_number+1),runner_id=NULL,active_attempt_id=NULL,lease_expires_at=NULL,cancel_requested=false,result=NULL,error_code='',error_message='',finished_at=NULL WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) DeleteJob(ctx context.Context, id uuid.UUID) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var state string
	var account *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT state,roblox_account_id FROM phase3.jobs WHERE id=$1 FOR UPDATE`, id).Scan(&state, &account)
	if err != nil {
		return isNotFound(err)
	}
	if state == "queued" || state == "assigned" || state == "running" {
		return ErrConflict
	}
	if _, err := tx.Exec(ctx, `DELETE FROM phase3.jobs WHERE id=$1`, id); err != nil {
		return err
	}
	if account != nil && state != "succeeded" {
		if _, err := tx.Exec(ctx, `UPDATE roblox_accounts SET deleted_at=COALESCE(deleted_at,now()),updated_at=now() WHERE id=$1 AND state='persistent'`, *account); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func text(account map[string]any, key string) string {
	value, _ := account[key].(string)
	return value
}

func (s *Store) DownloadLines(ctx context.Context) (string, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id,payload,roblox_account_id FROM phase3.jobs WHERE state='succeeded' AND downloaded_at IS NULL ORDER BY created_at,id FOR UPDATE`)
	if err != nil {
		return "", err
	}
	var lines []string
	var jobIDs []uuid.UUID
	var accountIDs []uuid.UUID
	for rows.Next() {
		var jobID uuid.UUID
		var payload []byte
		var accountID *uuid.UUID
		if err := rows.Scan(&jobID, &payload, &accountID); err != nil {
			rows.Close()
			return "", err
		}
		var account map[string]any
		if err := json.Unmarshal(payload, &account); err != nil {
			rows.Close()
			return "", err
		}
		lines = append(lines, text(account, "username")+":"+text(account, "password")+":"+text(account, "cookie"))
		jobIDs = append(jobIDs, jobID)
		if accountID != nil {
			accountIDs = append(accountIDs, *accountID)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	rows.Close()
	if len(jobIDs) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE phase3.jobs SET downloaded_at=now() WHERE id=ANY($1::uuid[])`, jobIDs); err != nil {
			return "", err
		}
	}
	if len(accountIDs) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE roblox_accounts SET deleted_at=COALESCE(deleted_at,now()),updated_at=now() WHERE id=ANY($1::uuid[]) AND state='harvested'`, accountIDs); err != nil {
			return "", err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	if len(lines) > 0 {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n"), nil
}

func (s *Store) UpdateRunner(ctx context.Context, id uuid.UUID, name, state string, workers int) (domain.Runner, error) {
	return s.UpdateRunnerConfig(ctx, id, name, state, workers, nil, false)
}

func (s *Store) UpdateRunnerConfig(ctx context.Context, id uuid.UUID, name, state string, workers int, proxies []string, updateProxies bool) (domain.Runner, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return domain.Runner{}, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE phase3.runners SET name=$2,state=$3,slot_limit=$4,config_revision=config_revision+1 WHERE id=$1`, id, name, state, workers)
	if err != nil {
		return domain.Runner{}, err
	}
	if tag.RowsAffected() == 0 {
		return domain.Runner{}, ErrNotFound
	}
	if updateProxies {
		if err := replaceRunnerProxiesTx(ctx, tx, id, proxies); err != nil {
			return domain.Runner{}, err
		}
	}
	var r domain.Runner
	err = tx.QueryRow(ctx, `SELECT id,name,os,state,connected,capabilities,slot_limit,slot_limit,active_slots,app_version,cpu_percent,memory_percent,last_seen_at,(SELECT count(*) FROM phase3.runner_proxies WHERE runner_id=phase3.runners.id),created_at FROM phase3.runners WHERE id=$1`, id).Scan(&r.ID, &r.Name, &r.OS, &r.State, &r.Connected, &r.Capabilities, &r.SlotLimit, &r.Workers, &r.ActiveSlots, &r.AppVersion, &r.CPUPercent, &r.MemoryPercent, &r.LastSeenAt, &r.ProxyCount, &r.CreatedAt)
	if err != nil {
		return domain.Runner{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Runner{}, err
	}
	s.publish(id, "config")
	return r, nil
}

func (s *Store) RunnerProxies(ctx context.Context, id uuid.UUID) (string, error) {
	var exists bool
	err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM phase3.runners WHERE id=$1)`, id).Scan(&exists)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", ErrNotFound
	}
	rows, err := s.DB.Query(ctx, `SELECT proxy FROM phase3.runner_proxies WHERE runner_id=$1 ORDER BY line_no`, id)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	lines := []string{}
	for rows.Next() {
		var proxy string
		if err := rows.Scan(&proxy); err != nil {
			return "", err
		}
		lines = append(lines, proxy)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func replaceRunnerProxiesTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, proxies []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM phase3.runner_proxies WHERE runner_id=$1`, id); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	for i, proxy := range proxies {
		batch.Queue(`INSERT INTO phase3.runner_proxies(runner_id,line_no,proxy) VALUES($1,$2,$3)`, id, i+1, proxy)
	}
	if len(proxies) > 0 {
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE phase3.runners SET proxy_cursor=0 WHERE id=$1`, id)
	return err
}

func (s *Store) UpdateRunnerProxies(ctx context.Context, id uuid.UUID, proxies []string) (domain.Runner, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return domain.Runner{}, err
	}
	defer tx.Rollback(ctx)
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM phase3.runners WHERE id=$1)`, id).Scan(&exists); err != nil {
		return domain.Runner{}, err
	}
	if !exists {
		return domain.Runner{}, ErrNotFound
	}
	if err := replaceRunnerProxiesTx(ctx, tx, id, proxies); err != nil {
		return domain.Runner{}, err
	}
	var r domain.Runner
	err = tx.QueryRow(ctx, `SELECT id,name,os,state,connected,capabilities,slot_limit,slot_limit,active_slots,app_version,cpu_percent,memory_percent,last_seen_at,(SELECT count(*) FROM phase3.runner_proxies WHERE runner_id=phase3.runners.id),created_at FROM phase3.runners WHERE id=$1`, id).Scan(&r.ID, &r.Name, &r.OS, &r.State, &r.Connected, &r.Capabilities, &r.SlotLimit, &r.Workers, &r.ActiveSlots, &r.AppVersion, &r.CPUPercent, &r.MemoryPercent, &r.LastSeenAt, &r.ProxyCount, &r.CreatedAt)
	if err != nil {
		return domain.Runner{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Runner{}, err
	}
	s.publish(id, "config")
	return r, nil
}

func (s *Store) ListRunners(ctx context.Context) ([]domain.Runner, error) {
	rows, err := s.DB.Query(ctx, `SELECT id,name,os,state,connected,capabilities,slot_limit,slot_limit,active_slots,app_version,cpu_percent,memory_percent,last_seen_at,(SELECT count(*) FROM phase3.runner_proxies WHERE runner_id=phase3.runners.id),created_at FROM phase3.runners ORDER BY name,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.Runner{}
	for rows.Next() {
		var r domain.Runner
		if err := rows.Scan(&r.ID, &r.Name, &r.OS, &r.State, &r.Connected, &r.Capabilities, &r.SlotLimit, &r.Workers, &r.ActiveSlots, &r.AppVersion, &r.CPUPercent, &r.MemoryPercent, &r.LastSeenAt, &r.ProxyCount, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
