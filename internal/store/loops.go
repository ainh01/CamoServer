package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"camoucat.local/server/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const MaxLoopIntervalMinutes = 7 * 24 * 60

// CreateLoop gives a loop a fixed set of Google accounts. Those accounts stay in
// the looping state until the loop stops, so the same accounts repeat every
// cycle and normal batches cannot take them.
func (s *Store) CreateLoop(ctx context.Context, loop domain.Loop) (domain.Loop, error) {
	if loop.JobCount < 1 || loop.JobCount > MaxBatchJobs {
		return loop, fmt.Errorf("job_count must be between 1 and %d", MaxBatchJobs)
	}
	if loop.IntervalMinutes < 1 || loop.IntervalMinutes > MaxLoopIntervalMinutes {
		return loop, fmt.Errorf("interval_minutes must be between 1 and %d", MaxLoopIntervalMinutes)
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return loop, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `SELECT g.id FROM google_accounts g
		WHERE g.state='available' AND g.deleted_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.google_account_id=g.id AND j.state IN ('queued','assigned','running'))
		ORDER BY g.created_at,g.id LIMIT $1 FOR UPDATE OF g SKIP LOCKED`, loop.JobCount)
	if err != nil {
		return loop, err
	}
	var accounts []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return loop, err
		}
		accounts = append(accounts, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return loop, err
	}
	if len(accounts) != loop.JobCount {
		return loop, fmt.Errorf("%w: only %d Google accounts are available for this loop", ErrConflict, len(accounts))
	}

	loop.ID = uuid.New()
	err = tx.QueryRow(ctx, `INSERT INTO loops(id,job_count,interval_minutes,requested_runner_id,next_run_at)
		VALUES($1,$2,$3,$4,now())
		RETURNING created_at,next_run_at`, loop.ID, loop.JobCount, loop.IntervalMinutes, loop.RequestedRunnerID).Scan(&loop.CreatedAt, &loop.NextRunAt)
	if err != nil {
		return loop, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO loop_accounts(loop_id,google_account_id)
		SELECT $1, unnest($2::uuid[])`, loop.ID, accounts); err != nil {
		return loop, err
	}
	if _, err = tx.Exec(ctx, `UPDATE google_accounts SET state='looping',updated_at=now()
		WHERE id = ANY($1::uuid[])`, accounts); err != nil {
		return loop, err
	}
	if err := tx.Commit(ctx); err != nil {
		return loop, err
	}
	return loop, nil
}

func (s *Store) ListLoops(ctx context.Context) ([]domain.Loop, error) {
	rows, err := s.DB.Query(ctx, `SELECT id,job_count,interval_minutes,requested_runner_id,next_run_at,last_run_at,stopped_at,created_at
		FROM loops ORDER BY created_at DESC,id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Loop
	for rows.Next() {
		var loop domain.Loop
		if err := rows.Scan(&loop.ID, &loop.JobCount, &loop.IntervalMinutes, &loop.RequestedRunnerID, &loop.NextRunAt, &loop.LastRunAt, &loop.StoppedAt, &loop.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, loop)
	}
	return out, rows.Err()
}

// StopLoop stops future cycles and releases the loop's Google accounts. Jobs
// already created by the loop are left alone.
func (s *Store) StopLoop(ctx context.Context, id uuid.UUID) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var stoppedAt *time.Time
	if err := tx.QueryRow(ctx, `SELECT stopped_at FROM loops WHERE id=$1 FOR UPDATE`, id).Scan(&stoppedAt); err != nil {
		return isNotFound(err)
	}
	if stoppedAt != nil {
		return nil
	}
	rows, err := tx.Query(ctx, `DELETE FROM loop_accounts WHERE loop_id=$1 RETURNING google_account_id`, id)
	if err != nil {
		return err
	}
	var accounts []uuid.UUID
	for rows.Next() {
		var account uuid.UUID
		if err := rows.Scan(&account); err != nil {
			rows.Close()
			return err
		}
		accounts = append(accounts, account)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(accounts) > 0 {
		if _, err = tx.Exec(ctx, `UPDATE google_accounts SET state='available',updated_at=now()
			WHERE id = ANY($1::uuid[]) AND state='looping'`, accounts); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE loops SET stopped_at=now() WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RunDueLoops creates new jobs for loops whose next cycle is due. A single run
// creates at most one older cycle; cycles missed during a long outage are
// skipped instead of being replayed in a burst.
func (s *Store) RunDueLoops(ctx context.Context, now time.Time) error {
	rows, err := s.DB.Query(ctx, `SELECT id FROM loops WHERE stopped_at IS NULL AND next_run_at <= $1
		ORDER BY next_run_at,id LIMIT 100`, now)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := s.runLoopCycle(ctx, id, now); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Store) runLoopCycle(ctx context.Context, loopID uuid.UUID, now time.Time) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var jobCount, intervalMinutes int
	var runner *uuid.UUID
	var nextRun time.Time
	var stoppedAt *time.Time
	err = tx.QueryRow(ctx, `SELECT job_count,interval_minutes,requested_runner_id,next_run_at,stopped_at
		FROM loops WHERE id=$1 FOR UPDATE SKIP LOCKED`, loopID).Scan(&jobCount, &intervalMinutes, &runner, &nextRun, &stoppedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if stoppedAt != nil || nextRun.After(now) {
		return nil
	}
	interval := time.Duration(intervalMinutes) * time.Minute
	advance := func(at time.Time) time.Time {
		if at.After(now) {
			return at
		}
		steps := int(now.Sub(at)/interval) + 1
		return at.Add(time.Duration(steps) * interval)
	}
	if now.Sub(nextRun) > interval {
		if _, err = tx.Exec(ctx, `UPDATE loops SET next_run_at=$2 WHERE id=$1`, loopID, advance(nextRun)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}

	rows, err := tx.Query(ctx, `SELECT g.id FROM loop_accounts la
		JOIN google_accounts g ON g.id=la.google_account_id
		WHERE la.loop_id=$1 AND g.state='looping' AND g.deleted_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.google_account_id=g.id AND j.state IN ('queued','assigned','running'))
		ORDER BY g.created_at,g.id`, loopID)
	if err != nil {
		return err
	}
	var accounts []uuid.UUID
	for rows.Next() {
		var account uuid.UUID
		if err := rows.Scan(&account); err != nil {
			rows.Close()
			return err
		}
		accounts = append(accounts, account)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i, account := range accounts {
		proxyID, err := selectProxy(ctx, tx)
		if err != nil {
			return err
		}
		id := uuid.New()
		payload := map[string]any{"loop_id": loopID}
		if _, err = tx.Exec(ctx, `INSERT INTO jobs(id,type,requested_runner_id,google_account_id,proxy_id,payload,created_at)
			VALUES($1,'phase1_phase2',$2,$3,$4,$5,clock_timestamp() + ($6 * interval '1 microsecond'))`,
			id, runner, account, proxyID, payload, i); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE loops SET next_run_at=$2,last_run_at=$3 WHERE id=$1`, loopID, advance(nextRun), now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
