package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"camoucat.local/server/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrNoJob = errors.New("no eligible job")

const (
	leaseDuration  = 2 * time.Minute
	maxJobAttempts = 3
)

type Assignment struct {
	Job       domain.Job
	AttemptID uuid.UUID
	Payload   map[string]any
}

func selectProxy(ctx context.Context, tx pgx.Tx) (uuid.UUID, error) {
	if _, err := tx.Exec(ctx, `LOCK TABLE proxy_rotation_state IN ROW EXCLUSIVE MODE`); err != nil {
		return uuid.Nil, err
	}
	var lastID *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT last_id FROM proxy_rotation_state WHERE singleton=true`).Scan(&lastID); err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM proxies WHERE enabled AND deleted_at IS NULL AND ($1::uuid IS NULL OR id > $1) ORDER BY id LIMIT 1`, lastID).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, err
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT id FROM proxies WHERE enabled AND deleted_at IS NULL ORDER BY id LIMIT 1`).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, fmt.Errorf("no_proxy_available")
		}
		if err != nil {
			return uuid.Nil, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE proxy_rotation_state SET last_id=$1 WHERE singleton=true`, id); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

const MaxBatchJobs = 100000

func (s *Store) CreateJobs(ctx context.Context, job domain.Job, count int) ([]domain.Job, error) {
	if count < 1 || count > MaxBatchJobs {
		return nil, fmt.Errorf("count must be between 1 and %d", MaxBatchJobs)
	}
	switch job.Type {
	case "phase1_phase2":
		return nil, fmt.Errorf("phase1_phase2 jobs are created by Looping")
	case "phase1_phase2_harvest", "phase1_phase2_phase3_harvest", "phase3_harvest":
		return s.createBatchJobs(ctx, job, count)
	case "phase1", "phase2", "phase2_phase3_harvest":
		if count != 1 {
			return nil, fmt.Errorf("count is only supported for phase1_phase2_harvest, phase1_phase2_phase3_harvest and phase3_harvest")
		}
		created, err := s.CreateJob(ctx, job)
		if err != nil {
			return nil, err
		}
		return []domain.Job{created}, nil
	default:
		return nil, fmt.Errorf("invalid job type")
	}
}

func (s *Store) createBatchJobs(ctx context.Context, job domain.Job, count int) ([]domain.Job, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	created, err := s.createBatchJobsTx(ctx, tx, job, count)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return created, nil
}

func (s *Store) createBatchJobsTx(ctx context.Context, tx pgx.Tx, job domain.Job, count int) ([]domain.Job, error) {
	var err error
	if job.Payload == nil {
		job.Payload = map[string]any{}
	}
	if count > 1 && (job.GoogleAccountID != nil || job.RobloxAccountID != nil) {
		return nil, fmt.Errorf("an explicit account can only be used with count 1")
	}
	created := make([]domain.Job, 0, count)
	for i := 0; i < count; i++ {
		id := uuid.New()
		var googleAccount, robloxAccount *uuid.UUID
		if job.Type == "phase3_harvest" {
			var picked uuid.UUID
			if i == 0 && job.RobloxAccountID != nil {
				err = tx.QueryRow(ctx, `SELECT r.id FROM roblox_accounts r WHERE r.id=$1 AND r.state='persistent' AND r.deleted_at IS NULL AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.roblox_account_id=r.id AND j.type='phase3_harvest' AND j.state IN ('queued','assigned','running')) FOR UPDATE OF r`, job.RobloxAccountID).Scan(&picked)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil, fmt.Errorf("%w: roblox account is not persistent, is archived, or already has an active job", ErrConflict)
				}
			} else {
				err = tx.QueryRow(ctx, `SELECT r.id FROM roblox_accounts r WHERE r.state='persistent' AND r.deleted_at IS NULL AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.roblox_account_id=r.id AND j.type='phase3_harvest' AND j.state IN ('queued','assigned','running')) ORDER BY r.created_at,r.id LIMIT 1 FOR UPDATE OF r SKIP LOCKED`).Scan(&picked)
				if errors.Is(err, pgx.ErrNoRows) {
					break
				}
			}
			if err != nil {
				return nil, err
			}
			robloxAccount = &picked
		} else {
			var picked uuid.UUID
			if i == 0 && job.GoogleAccountID != nil {
				err = tx.QueryRow(ctx, `SELECT g.id FROM google_accounts g WHERE g.id=$1 AND g.state='available' AND g.deleted_at IS NULL AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.google_account_id=g.id AND j.state IN ('queued','assigned','running')) FOR UPDATE OF g`, job.GoogleAccountID).Scan(&picked)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil, fmt.Errorf("%w: google account is not available, is archived, or already has an active job", ErrConflict)
				}
			} else {
				err = tx.QueryRow(ctx, `SELECT g.id FROM google_accounts g WHERE g.state='available' AND g.deleted_at IS NULL AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.google_account_id=g.id AND j.state IN ('queued','assigned','running')) ORDER BY g.created_at,g.id LIMIT 1 FOR UPDATE OF g SKIP LOCKED`).Scan(&picked)
				if errors.Is(err, pgx.ErrNoRows) {
					break
				}
			}
			if err != nil {
				return nil, err
			}
			googleAccount = &picked
		}
		proxy, err := selectProxy(ctx, tx)
		if err != nil {
			return nil, err
		}
		var createdAt time.Time
		err = tx.QueryRow(ctx, `INSERT INTO jobs(id,type,requested_runner_id,google_account_id,roblox_account_id,proxy_id,payload,created_at) VALUES($1,$2,$3,$4,$5,$6,$7,clock_timestamp() + ($8 * interval '1 microsecond')) RETURNING created_at`, id, job.Type, job.RequestedRunnerID, googleAccount, robloxAccount, proxy, job.Payload, i).Scan(&createdAt)
		if err != nil {
			return nil, err
		}
		created = append(created, domain.Job{
			ID:                id,
			Type:              job.Type,
			State:             "queued",
			RequestedRunnerID: job.RequestedRunnerID,
			GoogleAccountID:   googleAccount,
			RobloxAccountID:   robloxAccount,
			ProxyID:           &proxy,
			Payload:           job.Payload,
			CreatedAt:         createdAt,
		})
	}
	return created, nil
}

func (s *Store) CreateJob(ctx context.Context, job domain.Job) (domain.Job, error) {
	switch job.Type {
	case "phase1_phase2_harvest", "phase1_phase2_phase3_harvest", "phase3_harvest":
		created, err := s.CreateJobs(ctx, job, 1)
		if err != nil {
			return job, err
		}
		if len(created) == 0 {
			return job, fmt.Errorf("%w: no eligible account", ErrConflict)
		}
		return created[0], nil
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return job, err
	}
	defer tx.Rollback(ctx)
	job.ID = uuid.New()
	job.State = "queued"

	var activeAccount *uuid.UUID
	switch job.Type {
	case "phase1":
		if job.GoogleAccountID == nil {
			return job, fmt.Errorf("google_account_id is required")
		}
		activeAccount = job.GoogleAccountID
		var state string
		var assignedRunner *uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT state,assigned_runner_id FROM google_accounts WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, job.GoogleAccountID).Scan(&state, &assignedRunner); err != nil {
			return job, isNotFound(err)
		}
		if state != "available" {
			return job, fmt.Errorf("%w: google account is not available", ErrConflict)
		}
		if job.RequestedRunnerID == nil {
			job.RequestedRunnerID = assignedRunner
		}
		proxy, err := selectProxy(ctx, tx)
		if err != nil {
			return job, err
		}
		job.ProxyID = &proxy
	case "phase2", "phase2_phase3_harvest":
		if job.GoogleAccountID == nil {
			return job, fmt.Errorf("google_account_id is required")
		}
		activeAccount = job.GoogleAccountID
		var session, runnerID, proxyID uuid.UUID
		err := tx.QueryRow(ctx, `SELECT bs.id,bs.runner_id,bs.proxy_id FROM browser_sessions bs JOIN google_accounts ga ON ga.current_session_id=bs.id WHERE ga.id=$1 AND ga.state='phase1_ready' AND bs.state='ready' AND ga.deleted_at IS NULL FOR UPDATE OF bs`, job.GoogleAccountID).Scan(&session, &runnerID, &proxyID)
		if err != nil {
			return job, isNotFound(err)
		}
		job.SessionID = &session
		job.RequestedRunnerID = &runnerID
		job.ProxyID = &proxyID
	default:
		return job, fmt.Errorf("invalid job type")
	}

	var active bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM jobs WHERE state IN ('queued','assigned','running') AND ((google_account_id=$1 AND type IN ('phase1','phase2','phase2_phase3_harvest','phase1_phase2','phase1_phase2_harvest','phase1_phase2_phase3_harvest')) OR (roblox_account_id=$2 AND type='phase3_harvest')))`, activeAccount, activeAccount).Scan(&active); err != nil {
		return job, err
	}
	if active {
		return job, fmt.Errorf("%w: account already has an active job", ErrConflict)
	}
	if job.Payload == nil {
		job.Payload = map[string]any{}
	}
	err = tx.QueryRow(ctx, `INSERT INTO jobs(id,type,requested_runner_id,google_account_id,roblox_account_id,session_id,proxy_id,payload) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING created_at`, job.ID, job.Type, job.RequestedRunnerID, job.GoogleAccountID, job.RobloxAccountID, job.SessionID, job.ProxyID, job.Payload).Scan(&job.CreatedAt)
	if err != nil {
		return job, err
	}
	return job, tx.Commit(ctx)
}

func scanJob(row pgx.Row) (domain.Job, error) {
	var j domain.Job
	var payload, result []byte
	err := row.Scan(&j.ID, &j.Type, &j.State, &j.RequestedRunnerID, &j.RunnerID, &j.GoogleAccountID, &j.RobloxAccountID, &j.SessionID, &j.ProxyID, &payload, &result, &j.AttemptNumber, &j.ActiveAttemptID, &j.CancelRequested, &j.ErrorCode, &j.ErrorMessage, &j.CreatedAt, &j.StartedAt, &j.FinishedAt, &j.GoogleEmail, &j.RobloxUsername)
	if err != nil {
		return j, isNotFound(err)
	}
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &j.Payload); err != nil {
			return j, err
		}
	}
	if len(result) > 0 {
		if err := json.Unmarshal(result, &j.Result); err != nil {
			return j, err
		}
	}
	return j, nil
}

const jobColumns = `j.id,j.type,j.state,j.requested_runner_id,j.runner_id,j.google_account_id,j.roblox_account_id,j.session_id,j.proxy_id,j.payload,j.result,j.attempt_number,j.active_attempt_id,j.cancel_requested,j.error_code,j.error_message,j.created_at,j.started_at,j.finished_at,COALESCE(ga.email,''),COALESCE(ra.username,'')`

const jobListColumns = `j.id,j.type,j.state,j.requested_runner_id,j.runner_id,j.google_account_id,j.roblox_account_id,j.session_id,j.proxy_id,j.attempt_number,j.active_attempt_id,j.cancel_requested,j.error_code,j.error_message,j.created_at,j.started_at,j.finished_at,COALESCE(ga.email,''),COALESCE(ra.username,'')`

const jobFrom = ` FROM jobs j LEFT JOIN google_accounts ga ON ga.id=j.google_account_id LEFT JOIN roblox_accounts ra ON ra.id=j.roblox_account_id`

func (s *Store) GetJob(ctx context.Context, id uuid.UUID) (domain.Job, error) {
	return scanJob(s.DB.QueryRow(ctx, `SELECT `+jobColumns+jobFrom+` WHERE j.id=$1`, id))
}

func scanJobList(row pgx.Row) (domain.Job, error) {
	var j domain.Job
	err := row.Scan(&j.ID, &j.Type, &j.State, &j.RequestedRunnerID, &j.RunnerID, &j.GoogleAccountID, &j.RobloxAccountID, &j.SessionID, &j.ProxyID, &j.AttemptNumber, &j.ActiveAttemptID, &j.CancelRequested, &j.ErrorCode, &j.ErrorMessage, &j.CreatedAt, &j.StartedAt, &j.FinishedAt, &j.GoogleEmail, &j.RobloxUsername)
	if err != nil {
		return j, isNotFound(err)
	}
	return j, nil
}

func (s *Store) ListJobs(ctx context.Context, limit, offset int) ([]domain.Job, error) {
	rows, err := s.DB.Query(ctx, `SELECT `+jobListColumns+jobFrom+` ORDER BY j.created_at DESC,j.id DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Job
	for rows.Next() {
		j, err := scanJobList(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

type CancelTarget struct {
	RunnerID  *uuid.UUID
	AttemptID *uuid.UUID
}

func (s *Store) CancelJob(ctx context.Context, id uuid.UUID) (CancelTarget, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return CancelTarget{}, err
	}
	defer tx.Rollback(ctx)
	var typ, state string
	var runner, attempt, session, google *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT type,state,runner_id,active_attempt_id,session_id,google_account_id FROM jobs WHERE id=$1 FOR UPDATE`, id).Scan(&typ, &state, &runner, &attempt, &session, &google)
	if errors.Is(err, pgx.ErrNoRows) {
		return CancelTarget{}, ErrNotFound
	}
	if err != nil {
		return CancelTarget{}, err
	}
	if state != "queued" && state != "assigned" && state != "running" {
		return CancelTarget{}, ErrNotFound
	}
	target, err := cancelJobTx(ctx, tx, id, typ, state, runner, attempt, session, google)
	if err != nil {
		return CancelTarget{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CancelTarget{}, err
	}
	return target, nil
}

func cancelJobTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, typ, state string, runner, attempt, session, google *uuid.UUID) (CancelTarget, error) {
	target := CancelTarget{RunnerID: runner, AttemptID: attempt}
	if state == "queued" {
		if _, err := tx.Exec(ctx, `UPDATE jobs SET state='canceled',cancel_requested=true,finished_at=now() WHERE id=$1`, id); err != nil {
			return CancelTarget{}, err
		}
		return target, nil
	}
	if attempt != nil {
		if _, err := tx.Exec(ctx, `UPDATE job_attempts SET state='canceled',finished_at=now() WHERE id=$1 AND state IN ('assigned','running')`, *attempt); err != nil {
			return CancelTarget{}, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE jobs SET state='canceled',cancel_requested=true,finished_at=now(),active_attempt_id=NULL,lease_expires_at=NULL WHERE id=$1`, id); err != nil {
		return CancelTarget{}, err
	}
	if runner != nil {
		if _, err := tx.Exec(ctx, `UPDATE runners SET active_slots=GREATEST(active_slots-1,0) WHERE id=$1`, *runner); err != nil {
			return CancelTarget{}, err
		}
	}
	if typ == "phase1" {
		if err := resetPhase1(ctx, tx, id, uuidValue(session), uuidValue(google)); err != nil {
			return CancelTarget{}, err
		}
	}
	return target, nil
}

type CancelAllJobTarget struct {
	JobID     uuid.UUID
	RunnerID  *uuid.UUID
	AttemptID *uuid.UUID
}

type CancelAllJobResult struct {
	Canceled int
	Targets  []CancelAllJobTarget
}

func (s *Store) CancelAllJobs(ctx context.Context) (CancelAllJobResult, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return CancelAllJobResult{}, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id,type,state,runner_id,active_attempt_id,session_id,google_account_id FROM jobs WHERE state IN ('queued','assigned','running') ORDER BY created_at,id FOR UPDATE`)
	if err != nil {
		return CancelAllJobResult{}, err
	}
	type activeJob struct {
		id      uuid.UUID
		typ     string
		state   string
		runner  *uuid.UUID
		attempt *uuid.UUID
		session *uuid.UUID
		google  *uuid.UUID
	}
	var jobs []activeJob
	for rows.Next() {
		var item activeJob
		if err := rows.Scan(&item.id, &item.typ, &item.state, &item.runner, &item.attempt, &item.session, &item.google); err != nil {
			rows.Close()
			return CancelAllJobResult{}, err
		}
		jobs = append(jobs, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return CancelAllJobResult{}, err
	}
	rows.Close()
	result := CancelAllJobResult{}
	for _, item := range jobs {
		target, err := cancelJobTx(ctx, tx, item.id, item.typ, item.state, item.runner, item.attempt, item.session, item.google)
		if err != nil {
			return CancelAllJobResult{}, err
		}
		result.Canceled++
		result.Targets = append(result.Targets, CancelAllJobTarget{JobID: item.id, RunnerID: target.RunnerID, AttemptID: target.AttemptID})
	}
	if err := tx.Commit(ctx); err != nil {
		return CancelAllJobResult{}, err
	}
	return result, nil
}

func (s *Store) Lease(ctx context.Context, runnerID uuid.UUID) (Assignment, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return Assignment{}, err
	}
	defer tx.Rollback(ctx)
	var slots, slotLimit int
	var connected bool
	err = tx.QueryRow(ctx, `SELECT active_slots,slot_limit,connected FROM runners WHERE id=$1 FOR UPDATE`, runnerID).Scan(&slots, &slotLimit, &connected)
	if errors.Is(err, pgx.ErrNoRows) {
		return Assignment{}, ErrNoJob
	}
	if err != nil {
		return Assignment{}, err
	}
	if !connected || slots >= slotLimit {
		return Assignment{}, ErrNoJob
	}

	var jobID uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM jobs WHERE state='queued' AND requested_runner_id=$1 ORDER BY created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, runnerID).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {

		var leastBusy *int
		if err := tx.QueryRow(ctx, `SELECT min(active_slots) FROM runners WHERE connected AND active_slots<slot_limit AND id<>$1`, runnerID).Scan(&leastBusy); err != nil {
			return Assignment{}, err
		}
		if leastBusy != nil && slots > *leastBusy {
			return Assignment{}, ErrNoJob
		}
		err = tx.QueryRow(ctx, `SELECT id FROM jobs WHERE state='queued' AND requested_runner_id IS NULL ORDER BY created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&jobID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Assignment{}, ErrNoJob
	}
	if err != nil {
		return Assignment{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE runners SET active_slots=active_slots+1 WHERE id=$1 AND connected AND active_slots<slot_limit`, runnerID)
	if err != nil {
		return Assignment{}, err
	}
	if tag.RowsAffected() == 0 {
		return Assignment{}, ErrNoJob
	}
	job, err := scanJob(tx.QueryRow(ctx, `SELECT `+jobColumns+jobFrom+` WHERE j.id=$1`, jobID))
	if err != nil {
		return Assignment{}, err
	}
	attempt := uuid.New()
	attemptNumber := job.AttemptNumber + 1
	leaseExpires := time.Now().Add(leaseDuration)
	if _, err = tx.Exec(ctx, `INSERT INTO job_attempts(id,job_id,runner_id,number,state,lease_expires_at) VALUES($1,$2,$3,$4,'assigned',$5)`, attempt, jobID, runnerID, attemptNumber, leaseExpires); err != nil {
		return Assignment{}, err
	}
	if _, err = tx.Exec(ctx, `UPDATE jobs SET state='assigned',runner_id=$2,attempt_number=$3,active_attempt_id=$4,lease_expires_at=$5,started_at=COALESCE(started_at,now()),cancel_requested=false WHERE id=$1`, jobID, runnerID, attemptNumber, attempt, leaseExpires); err != nil {
		return Assignment{}, err
	}
	payload := map[string]any{}
	if job.Type == "phase1" {
		session := uuid.New()
		if _, err = tx.Exec(ctx, `INSERT INTO browser_sessions(id,runner_id,google_account_id,proxy_id,state) VALUES($1,$2,$3,$4,'preparing')`, session, runnerID, job.GoogleAccountID, job.ProxyID); err != nil {
			return Assignment{}, err
		}
		tag, err := tx.Exec(ctx, `UPDATE google_accounts SET state='reserved',current_session_id=$2,updated_at=now() WHERE id=$1 AND state='available'`, job.GoogleAccountID, session)
		if err != nil {
			return Assignment{}, err
		}
		if tag.RowsAffected() != 1 {
			return Assignment{}, fmt.Errorf("%w: google account is not available", ErrConflict)
		}
		if _, err = tx.Exec(ctx, `UPDATE jobs SET session_id=$2 WHERE id=$1`, jobID, session); err != nil {
			return Assignment{}, err
		}
		job.SessionID = &session
	}
	if err = s.populatePayload(ctx, tx, &job, payload); err != nil {
		return Assignment{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return Assignment{}, err
	}
	job.State = "assigned"
	job.RunnerID = &runnerID
	job.AttemptNumber = attemptNumber
	job.ActiveAttemptID = &attempt
	return Assignment{Job: job, AttemptID: attempt, Payload: payload}, nil
}

func (s *Store) populatePayload(ctx context.Context, tx pgx.Tx, job *domain.Job, payload map[string]any) error {
	for key, value := range job.Payload {
		payload[key] = value
	}
	proxy, err := scanProxy(tx.QueryRow(ctx, `SELECT `+proxyColumns+` FROM proxies WHERE id=$1`, job.ProxyID))
	if err != nil {
		return err
	}
	payload["proxy"] = proxy
	switch job.Type {
	case "phase1", "phase1_phase2", "phase1_phase2_harvest", "phase1_phase2_phase3_harvest":
		g, err := scanGoogle(tx.QueryRow(ctx, `SELECT `+googleColumns+` FROM google_accounts WHERE id=$1`, job.GoogleAccountID))
		if err != nil {
			return err
		}
		payload["google_account"] = g
	case "phase2", "phase2_phase3_harvest":
		var workspace string
		if err := tx.QueryRow(ctx, `SELECT workspace_ref FROM browser_sessions WHERE id=$1`, job.SessionID).Scan(&workspace); err != nil {
			return err
		}
		payload["workspace_ref"] = workspace
	case "phase3_harvest":
		a, err := scanRoblox(tx.QueryRow(ctx, `SELECT `+robloxColumns+` FROM roblox_accounts WHERE id=$1`, job.RobloxAccountID))
		if err != nil {
			return err
		}
		payload["roblox_account"] = a
	}
	return nil
}

func (s *Store) RunnerHello(ctx context.Context, id uuid.UUID, name, os, version string, slots int, capabilities []string) error {
	name, err := RunnerRegistration(id, name, os, slots)
	if err != nil {
		return err
	}
	if capabilities == nil {
		capabilities = []string{}
	}
	_, err = s.DB.Exec(ctx, `INSERT INTO runners(id,name,os,app_version,slot_limit,capabilities,connected) VALUES($1,$2,$3,$4,$5,$6,true) ON CONFLICT(id) DO UPDATE SET name=$2,os=$3,app_version=$4,slot_limit=$5,capabilities=$6,connected=true,hidden=false,last_seen_at=now()`, id, name, os, version, slots, capabilities)
	return err
}

func (s *Store) RunnerDisconnected(ctx context.Context, id uuid.UUID) {
	_, _ = s.DB.Exec(ctx, `WITH disconnected AS (
		UPDATE runners SET connected=false,last_seen_at=now() WHERE id=$1 RETURNING id
	)
	UPDATE jobs SET requested_runner_id=NULL
	WHERE state='queued' AND requested_runner_id IN (SELECT id FROM disconnected)`, id)
}

func (s *Store) ClearDisconnectedRunners(ctx context.Context) (int64, error) {
	tag, err := s.DB.Exec(ctx, `UPDATE runners SET hidden=true WHERE NOT connected AND NOT hidden`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

const cleanDoneBatchSize = 1000

func (s *Store) CleanDoneJobs(ctx context.Context) (int64, error) {
	var total int64
	for {
		cleaned, err := s.cleanDoneJobsBatch(ctx)
		if err != nil {
			return total, err
		}
		total += cleaned
		if cleaned < cleanDoneBatchSize {
			return total, nil
		}
	}
}

func (s *Store) cleanDoneJobsBatch(ctx context.Context) (int64, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id FROM jobs
		WHERE state IN ('succeeded','failed','canceled')
		ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED`, cleanDoneBatchSize)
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
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	if len(ids) == 0 {
		return 0, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `UPDATE roblox_accounts SET phase2_job_id=NULL
		WHERE phase2_job_id = ANY($1::uuid[])`, ids); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE roblox_accounts SET phase3_job_id=NULL
		WHERE phase3_job_id = ANY($1::uuid[])`, ids); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM job_events WHERE job_id = ANY($1::uuid[])`, ids); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM job_attempts WHERE job_id = ANY($1::uuid[])`, ids); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM artifacts WHERE job_id = ANY($1::uuid[])`, ids); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM jobs WHERE id = ANY($1::uuid[])`, ids)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *Store) ListRunners(ctx context.Context) ([]domain.Runner, error) {
	rows, err := s.DB.Query(ctx, `SELECT id,name,os,connected,capabilities,slot_limit,active_slots,app_version,cpu_percent,memory_percent,last_seen_at,created_at FROM runners WHERE NOT hidden ORDER BY name,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Runner
	for rows.Next() {
		var r domain.Runner
		if err := rows.Scan(&r.ID, &r.Name, &r.OS, &r.Connected, &r.Capabilities, &r.SlotLimit, &r.ActiveSlots, &r.AppVersion, &r.CPUPercent, &r.MemoryPercent, &r.LastSeenAt, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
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
	tag, err := tx.Exec(ctx, `UPDATE runners SET connected=true,last_seen_at=now(),cpu_percent=$2,memory_percent=$3 WHERE id=$1`, runnerID, cpuPercent, memoryPercent)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if attemptID != uuid.Nil {
		tag, err = tx.Exec(ctx, `UPDATE job_attempts ja SET lease_expires_at=now()+interval '2 minutes' FROM jobs j WHERE ja.id=$1 AND ja.runner_id=$2 AND ja.state IN ('assigned','running') AND j.active_attempt_id=ja.id`, attemptID, runnerID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("no active attempt")
		}
		if _, err = tx.Exec(ctx, `UPDATE jobs SET lease_expires_at=now()+interval '2 minutes' WHERE active_attempt_id=$1`, attemptID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) StartAttempt(ctx context.Context, runnerID, attemptID uuid.UUID) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE jobs SET state='running' WHERE active_attempt_id=$1 AND runner_id=$2 AND state='assigned'`, attemptID, runnerID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("attempt is not assigned")
	}
	if _, err = tx.Exec(ctx, `UPDATE job_attempts SET state='running' WHERE id=$1 AND state='assigned'`, attemptID); err != nil {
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
		if err := s.DB.QueryRow(ctx, `SELECT name FROM runners WHERE id=$1`, runnerID).Scan(&runnerName); err == nil {
			message = domain.FormatRunnerError(runnerName, message)
		}
	}
	tag, err := s.DB.Exec(ctx, `INSERT INTO job_events(job_id,attempt_id,level,phase,message,data) SELECT ja.job_id,ja.id,$3,$4,$5,$6 FROM job_attempts ja JOIN jobs j ON j.active_attempt_id=ja.id WHERE ja.id=$1 AND ja.runner_id=$2`, attemptID, runnerID, level, phase, message, data)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("attempt is not active")
	}
	return nil
}

func (s *Store) JobEvents(ctx context.Context, jobID uuid.UUID) ([]domain.JobEvent, error) {
	rows, err := s.DB.Query(ctx, `SELECT id,attempt_id,level,phase,message,data,created_at FROM job_events WHERE job_id=$1 ORDER BY id LIMIT 1000`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.JobEvent
	for rows.Next() {
		var e domain.JobEvent
		var data []byte
		if err := rows.Scan(&e.ID, &e.AttemptID, &e.Level, &e.Phase, &e.Message, &data, &e.CreatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &e.Data); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) CompleteAttempt(ctx context.Context, runnerID, attemptID uuid.UUID, result map[string]any) (err error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var jobID, runner uuid.UUID
	var sessionRef, googleRef, robloxRef, activeAttempt *uuid.UUID
	var typ, state string
	err = tx.QueryRow(ctx, `SELECT j.id,j.type,j.state,j.runner_id,j.session_id,j.google_account_id,j.roblox_account_id,j.active_attempt_id FROM jobs j JOIN job_attempts ja ON ja.job_id=j.id WHERE ja.id=$1 AND ja.runner_id=$2 FOR UPDATE OF j`, attemptID, runnerID).Scan(&jobID, &typ, &state, &runner, &sessionRef, &googleRef, &robloxRef, &activeAttempt)
	if err != nil {
		return isNotFound(err)
	}
	if activeAttempt == nil || *activeAttempt != attemptID || (state != "assigned" && state != "running") {
		return nil
	}
	session, google, roblox := uuidValue(sessionRef), uuidValue(googleRef), uuidValue(robloxRef)
	outcome, _ := result["outcome"].(string)
	if outcome != "succeeded" && outcome != "failed" && outcome != "canceled" {
		return fmt.Errorf("invalid outcome")
	}
	var username, password, cookie string
	if outcome == "succeeded" {
		switch typ {
		case "phase1":
			workspace, _ := result["workspace_ref"].(string)
			if workspace == "" {
				return fmt.Errorf("workspace_ref is required")
			}
			tag, execErr := tx.Exec(ctx, `UPDATE browser_sessions SET state='ready',workspace_ref=$2,updated_at=now() WHERE id=$1 AND state='preparing'`, session, workspace)
			if execErr != nil {
				return execErr
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("browser session is not preparing")
			}
			tag, execErr = tx.Exec(ctx, `UPDATE google_accounts SET state='phase1_ready',updated_at=now() WHERE id=$1 AND current_session_id=$2 AND state='reserved'`, google, session)
			if execErr != nil {
				return execErr
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("google account is not reserved for this session")
			}
		case "phase1_phase2":

		case "phase2", "phase2_phase3_harvest", "phase1_phase2_harvest", "phase1_phase2_phase3_harvest":
			cookie, _ = result["roblox_cookie"].(string)
			if cookie == "" {
				return fmt.Errorf("roblox_cookie is required")
			}
			username, _ = result["username"].(string)
			password, _ = result["password"].(string)
			if typ != "phase2" && username == "" {
				return fmt.Errorf("username is required after harvest")
			}
			accountState := "persistent"
			if typ == "phase2_phase3_harvest" || typ == "phase1_phase2_phase3_harvest" {
				accountState = "harvested"
			}
			if accountState == "harvested" && password == "" {
				return fmt.Errorf("password is required after harvest")
			}
			err = tx.QueryRow(ctx, `INSERT INTO roblox_accounts(id,username,password,cookie,state,google_account_id,phase2_job_id,phase3_job_id,harvest_text) VALUES($6,NULLIF($1,''),NULLIF($7,''),$2,$3,$4,$5,CASE WHEN $3='harvested' THEN $5::uuid END,CASE WHEN $3='harvested' THEN $1||':'||$7||':'||$2 ELSE NULL END) ON CONFLICT(google_account_id) WHERE google_account_id IS NOT NULL DO UPDATE SET username=CASE WHEN excluded.state='harvested' THEN excluded.username ELSE roblox_accounts.username END,password=CASE WHEN excluded.state='harvested' THEN excluded.password ELSE roblox_accounts.password END,cookie=excluded.cookie,state=CASE WHEN roblox_accounts.state='harvested' THEN 'harvested' ELSE excluded.state END,phase2_job_id=excluded.phase2_job_id,phase3_job_id=CASE WHEN roblox_accounts.state='harvested' THEN roblox_accounts.phase3_job_id ELSE excluded.phase3_job_id END,harvest_text=CASE WHEN roblox_accounts.state='harvested' THEN roblox_accounts.harvest_text ELSE excluded.harvest_text END,updated_at=now() RETURNING id`, username, cookie, accountState, google, jobID, uuid.New(), password).Scan(&roblox)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `UPDATE google_accounts SET state='used',updated_at=now() WHERE id=$1`, google); err != nil {
				return err
			}
		case "phase3_harvest":
			cookie, _ = result["roblox_cookie"].(string)
			username, _ = result["username"].(string)
			password, _ = result["password"].(string)
			if cookie == "" || username == "" || password == "" {
				return fmt.Errorf("username, password and roblox_cookie are required")
			}
			tag, execErr := tx.Exec(ctx, `UPDATE roblox_accounts SET username=$2,cookie=$3,password=$4,state='harvested',phase3_job_id=$5,harvest_text=$2||':'||$4||':'||$3,updated_at=now() WHERE id=$1 AND state='persistent'`, roblox, username, cookie, password, jobID)
			if execErr != nil {
				return execErr
			}
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("account is no longer persistent")
			}
		}
	} else if typ == "phase1" {
		if err = resetPhase1(ctx, tx, jobID, session, google); err != nil {
			return err
		}
	}
	errorCode, _ := result["error_code"].(string)
	errorMessage, _ := result["error_message"].(string)
	if outcome != "succeeded" && domain.RunnerErrorNeedsName(errorMessage) {
		var runnerName string
		if nameErr := tx.QueryRow(ctx, `SELECT name FROM runners WHERE id=$1`, runnerID).Scan(&runnerName); nameErr == nil {
			errorMessage = domain.FormatRunnerError(runnerName, errorMessage)
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE jobs SET state=$2,result=$3,error_code=$4,error_message=$5,roblox_account_id=CASE WHEN $6::uuid IS NULL THEN roblox_account_id ELSE $6 END,finished_at=now(),lease_expires_at=NULL WHERE id=$1`, jobID, outcome, result, errorCode, errorMessage, nilIfUUID(roblox)); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE job_attempts SET state=$2,finished_at=now() WHERE id=$1`, attemptID, outcome); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE runners SET active_slots=GREATEST(active_slots-1,0),last_seen_at=now() WHERE id=$1`, runnerID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func resetPhase1(ctx context.Context, tx pgx.Tx, jobID, session, google uuid.UUID) error {
	if _, err := tx.Exec(ctx, `UPDATE browser_sessions SET state='failed',updated_at=now() WHERE id=$1 AND state='preparing'`, session); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE google_accounts SET state='available',current_session_id=NULL,updated_at=now() WHERE id=$1 AND current_session_id=$2 AND state='reserved'`, google, session); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE jobs SET session_id=NULL WHERE id=$1`, jobID)
	return err
}

func (s *Store) ReapExpired(ctx context.Context) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id,type,runner_id,active_attempt_id,attempt_number,cancel_requested,session_id,google_account_id FROM jobs WHERE state IN ('assigned','running') AND ((lease_expires_at IS NOT NULL AND lease_expires_at<=now()) OR cancel_requested) ORDER BY created_at,id LIMIT 100 FOR UPDATE SKIP LOCKED`)
	if err != nil {
		return err
	}
	type expiredJob struct {
		id, runner, attempt, session, google uuid.UUID
		typ                                  string
		attempts                             int
		cancel                               bool
	}
	var expired []expiredJob
	for rows.Next() {
		var item expiredJob
		var runner, attempt, session, google *uuid.UUID
		if err := rows.Scan(&item.id, &item.typ, &runner, &attempt, &item.attempts, &item.cancel, &session, &google); err != nil {
			rows.Close()
			return err
		}
		item.runner, item.attempt = uuidValue(runner), uuidValue(attempt)
		item.session, item.google = uuidValue(session), uuidValue(google)
		expired = append(expired, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, item := range expired {
		if _, err := tx.Exec(ctx, `UPDATE job_attempts SET state='expired',finished_at=now() WHERE id=$1 AND state IN ('assigned','running')`, item.attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE runners SET active_slots=GREATEST(active_slots-1,0) WHERE id=$1`, item.runner); err != nil {
			return err
		}
		state := "queued"
		errorCode := "lease_expired"
		errorMessage := "attempt lease expired; job requeued"
		if item.cancel {
			state, errorCode, errorMessage = "canceled", "canceled", "job canceled"
		} else if item.attempts >= maxJobAttempts {
			state, errorMessage = "failed", "attempt lease expired; retry limit reached"
		}
		if item.typ == "phase1" {
			if err := resetPhase1(ctx, tx, item.id, item.session, item.google); err != nil {
				return err
			}
		}
		if state == "queued" {
			_, err = tx.Exec(ctx, `UPDATE jobs SET state='queued',runner_id=NULL,active_attempt_id=NULL,lease_expires_at=NULL,error_code=$2,error_message=$3 WHERE id=$1`, item.id, errorCode, errorMessage)
		} else {
			_, err = tx.Exec(ctx, `UPDATE jobs SET state=$2,active_attempt_id=NULL,lease_expires_at=NULL,error_code=$3,error_message=$4,finished_at=now() WHERE id=$1`, item.id, state, errorCode, errorMessage)
		}
		if err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE jobs j SET requested_runner_id=NULL FROM runners r WHERE j.requested_runner_id=r.id AND j.state='queued' AND NOT r.connected`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func uuidValue(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil
	}
	return *id
}

func nilIfUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
