package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"camoucat.local/server/internal/domain"
	"camoucat.local/server/internal/mailedu"
	"github.com/jackc/pgx/v5"
)

func automationPaused(ctx context.Context, tx pgx.Tx) (bool, error) {
	var paused bool
	err := tx.QueryRow(ctx, `SELECT paused FROM phase3.queue_state WHERE id=true FOR SHARE`).Scan(&paused)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return paused, err
}

const phase2BufferFactor = 2

func phase3RunnerCapacityTx(ctx context.Context, tx pgx.Tx) (int, error) {
	var capacity int
	err := tx.QueryRow(ctx, `SELECT COALESCE(sum(slot_limit),0) FROM phase3.runners WHERE connected AND state='ready'`).Scan(&capacity)
	return capacity, err
}

func costPipelineTx(ctx context.Context, tx pgx.Tx) (supply, phase2Stock, freeGoogle int, err error) {
	var harvested, activePhase3, eligiblePersistent, activePhase2, activeHarvest int
	err = tx.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM roblox_accounts WHERE state='harvested' AND deleted_at IS NULL),
		(SELECT count(*) FROM phase3.jobs WHERE state IN ('queued','assigned','running') AND roblox_account_id IS NOT NULL),
		(SELECT count(*) FROM roblox_accounts r WHERE r.state='persistent' AND r.deleted_at IS NULL AND r.cookie<>''
			AND NOT EXISTS (SELECT 1 FROM phase3.jobs j WHERE j.roblox_account_id=r.id)
			AND NOT EXISTS (SELECT 1 FROM phase3.jobs j WHERE j.cookie_hash=encode(sha256(convert_to(r.cookie,'UTF8')),'hex'))),
		(SELECT count(*) FROM jobs WHERE state IN ('queued','assigned','running') AND type IN ('phase1_phase2_harvest','phase1_phase2','phase2')),
		(SELECT count(*) FROM jobs WHERE state IN ('queued','assigned','running') AND type='phase1_phase2_phase3_harvest'),
		(SELECT count(*) FROM google_accounts g WHERE g.state='available' AND g.deleted_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM jobs j WHERE j.google_account_id=g.id AND j.state IN ('queued','assigned','running')))`).Scan(&harvested, &activePhase3, &eligiblePersistent, &activePhase2, &activeHarvest, &freeGoogle)
	if err != nil {
		return 0, 0, 0, err
	}
	return harvested + activePhase3 + eligiblePersistent + activePhase2 + activeHarvest, eligiblePersistent + activePhase2, freeGoogle, nil
}

func costPipelineNewJobs(target, capacity, supply, phase2Stock int) int {
	need := target - supply
	if need <= 0 {
		return 0
	}
	room := capacity*phase2BufferFactor - phase2Stock
	if room <= 0 {
		return 0
	}
	if need > room {
		need = room
	}
	return need
}

func (s *Store) AutoBuyGoogle(ctx context.Context, client *mailedu.Client) (int, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('masterboard-auto-buy', 0))`).Scan(&locked); err != nil {
		return 0, err
	}
	if !locked {
		return 0, nil
	}
	var threshold, target int
	var costOptimized bool
	if err := tx.QueryRow(ctx, `SELECT auto_buy_below,phase3_target,cost_optimized FROM masterboard_settings WHERE id=true FOR SHARE`).Scan(&threshold, &target, &costOptimized); err != nil {
		return 0, err
	}
	if (costOptimized && target == 0) || (!costOptimized && threshold == 0) {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	paused, err := automationPaused(ctx, tx)
	if err != nil {
		return 0, err
	}
	if paused {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	var shortfall int
	if costOptimized {
		supply, phase2Stock, freeGoogle, err := costPipelineTx(ctx, tx)
		if err != nil {
			return 0, err
		}
		capacity, err := phase3RunnerCapacityTx(ctx, tx)
		if err != nil {
			return 0, err
		}
		shortfall = costPipelineNewJobs(target, capacity, supply, phase2Stock) - freeGoogle
	} else {
		var available int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM google_accounts WHERE state='available' AND deleted_at IS NULL`).Scan(&available); err != nil {
			return 0, err
		}
		shortfall = threshold - available
	}
	if shortfall <= 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	if client == nil || client.HTTP == nil || client.Price <= 0 {
		return 0, fmt.Errorf("mailedu client is not configured")
	}
	_, money, err := client.Profile(ctx)
	if err != nil {
		return 0, err
	}
	affordable := int(math.Floor(money / float64(client.Price)))
	if affordable <= 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	amount := shortfall
	if amount > affordable {
		amount = affordable
	}
	entries, err := client.Buy(ctx, amount)
	if err != nil {
		return 0, err
	}
	accounts := make([]domain.GoogleAccount, 0, amount)
	seen := make(map[string]struct{}, amount)
	for _, entry := range entries {
		if len(accounts) == amount {
			break
		}
		account, err := mailedu.ParseAccount(entry)
		if err != nil {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(account.Email))
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		accounts = append(accounts, account)
	}
	if len(accounts) == 0 {
		return 0, fmt.Errorf("mailedu buy returned no valid accounts")
	}
	applied, err := upsertGoogleBatch(ctx, tx, accounts)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return int(applied), nil
}

func (s *Store) AutoRegisterPersistent(ctx context.Context) (int, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('masterboard-auto-reg', 0))`).Scan(&locked); err != nil {
		return 0, err
	}
	if !locked {
		return 0, nil
	}
	var threshold, target int
	var costOptimized bool
	if err := tx.QueryRow(ctx, `SELECT auto_reg_below,phase3_target,cost_optimized FROM masterboard_settings WHERE id=true FOR SHARE`).Scan(&threshold, &target, &costOptimized); err != nil {
		return 0, err
	}
	if (costOptimized && target == 0) || (!costOptimized && threshold == 0) {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	paused, err := automationPaused(ctx, tx)
	if err != nil {
		return 0, err
	}
	if paused {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	var shortfall int
	if costOptimized {
		supply, phase2Stock, _, err := costPipelineTx(ctx, tx)
		if err != nil {
			return 0, err
		}
		capacity, err := phase3RunnerCapacityTx(ctx, tx)
		if err != nil {
			return 0, err
		}
		shortfall = costPipelineNewJobs(target, capacity, supply, phase2Stock)
	} else {
		var persistent, inflight int
		if err := tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM roblox_accounts WHERE state='persistent' AND deleted_at IS NULL),
			(SELECT count(*) FROM jobs WHERE state IN ('queued','assigned','running') AND type IN ('phase1_phase2_harvest','phase1_phase2','phase2'))`).Scan(&persistent, &inflight); err != nil {
			return 0, err
		}
		shortfall = threshold - persistent - inflight
	}
	if shortfall <= 0 {
		if err := tx.Commit(ctx); err != nil {
			return 0, err
		}
		return 0, nil
	}
	if shortfall > MaxBatchJobs {
		shortfall = MaxBatchJobs
	}
	created, err := s.createBatchJobsTx(ctx, tx, domain.Job{Type: "phase1_phase2_harvest"}, shortfall)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(created), nil
}
