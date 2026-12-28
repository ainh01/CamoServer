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
	err := tx.QueryRow(ctx, `SELECT paused FROM phase3.queue_state WHERE id=true`).Scan(&paused)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	return paused, err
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
	var threshold int
	if err := tx.QueryRow(ctx, `SELECT auto_buy_below FROM masterboard_settings WHERE id=true FOR SHARE`).Scan(&threshold); err != nil {
		return 0, err
	}
	if threshold == 0 {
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
	var available int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM google_accounts WHERE state='available' AND deleted_at IS NULL`).Scan(&available); err != nil {
		return 0, err
	}
	shortfall := threshold - available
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
	emails := make([]string, len(accounts))
	passwords := make([]string, len(accounts))
	logins := make([]string, len(accounts))
	for i, item := range accounts {
		emails[i] = item.Email
		passwords[i] = item.Password
		logins[i] = item.LoginURL
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO google_accounts (id, email, password, login_url, state)
		SELECT gen_random_uuid(), email, password, login_url, 'available'
		FROM unnest($1::text[], $2::text[], $3::text[]) AS t(email, password, login_url)
		ON CONFLICT (normalized_email) DO UPDATE
		SET email = EXCLUDED.email, password = EXCLUDED.password,
			login_url = EXCLUDED.login_url, updated_at = now()
		WHERE google_accounts.deleted_at IS NULL`, emails, passwords, logins)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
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
	var threshold int
	if err := tx.QueryRow(ctx, `SELECT auto_reg_below FROM masterboard_settings WHERE id=true FOR SHARE`).Scan(&threshold); err != nil {
		return 0, err
	}
	if threshold == 0 {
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
	var persistent, inflight int
	if err := tx.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM roblox_accounts WHERE state='persistent' AND deleted_at IS NULL),
		(SELECT count(*) FROM jobs WHERE state IN ('queued','assigned','running') AND type IN ('phase1_phase2_harvest','phase1_phase2','phase2'))`).Scan(&persistent, &inflight); err != nil {
		return 0, err
	}
	shortfall := threshold - persistent - inflight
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
