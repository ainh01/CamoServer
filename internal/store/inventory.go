package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"camoucat.local/server/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("not found")
var ErrConflict = errors.New("conflict")

func isNotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (s *Store) CreateProxy(ctx context.Context, p domain.Proxy) (domain.Proxy, error) {
	p.ID = uuid.New()
	err := s.DB.QueryRow(ctx, `INSERT INTO proxies(id,scheme,host,port,username,password,enabled)
		VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING created_at,updated_at`, p.ID, p.Scheme, p.Host, p.Port, p.Username, p.Password, p.Enabled).Scan(&p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func (s *Store) ImportProxies(ctx context.Context, proxies []domain.Proxy) error {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows := make([][]any, len(proxies))
	for i, p := range proxies {
		rows[i] = []any{uuid.New(), p.Scheme, p.Host, p.Port, p.Username, p.Password}
	}
	_, err = tx.CopyFrom(ctx, pgx.Identifier{"proxies"}, []string{"id", "scheme", "host", "port", "username", "password"}, pgx.CopyFromRows(rows))
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func scanProxy(row pgx.Row) (domain.Proxy, error) {
	var p domain.Proxy
	err := row.Scan(&p.ID, &p.Scheme, &p.Host, &p.Port, &p.Username, &p.Password, &p.Enabled, &p.CreatedAt, &p.UpdatedAt, &p.DeletedAt)
	return p, isNotFound(err)
}

const proxyColumns = `id,scheme,host,port,username,password,enabled,created_at,updated_at,deleted_at`

func (s *Store) GetProxy(ctx context.Context, id uuid.UUID) (domain.Proxy, error) {
	return scanProxy(s.DB.QueryRow(ctx, `SELECT `+proxyColumns+` FROM proxies WHERE id=$1`, id))
}

func (s *Store) ListProxies(ctx context.Context, includeArchived bool, limit, offset int) ([]domain.Proxy, error) {
	filter := `WHERE deleted_at IS NULL`
	if includeArchived {
		filter = ``
	}
	rows, err := s.DB.Query(ctx, `SELECT `+proxyColumns+` FROM proxies `+filter+` ORDER BY created_at DESC,id DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.Proxy
	for rows.Next() {
		p, err := scanProxy(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}

func (s *Store) UpdateProxy(ctx context.Context, p domain.Proxy) (domain.Proxy, error) {
	return checkedEdit(scanProxy(s.DB.QueryRow(ctx, `UPDATE proxies SET scheme=$2,host=$3,port=$4,username=$5,password=$6,enabled=$7
		WHERE id=$1 AND deleted_at IS NULL AND updated_at=$8 RETURNING `+proxyColumns,
		p.ID, p.Scheme, p.Host, p.Port, p.Username, p.Password, p.Enabled, p.UpdatedAt)))
}

func checkedEdit[T any](record T, err error) (T, error) {
	if errors.Is(err, ErrNotFound) {
		return record, fmt.Errorf("%w: record changed or archived; reload before editing", ErrConflict)
	}
	return record, err
}

func archive(ctx context.Context, db *pgxpool.Pool, table string, id uuid.UUID, restore bool) error {
	value := `now()`
	condition := `deleted_at IS NULL`
	if restore {
		value = `NULL`
		condition = `deleted_at IS NOT NULL`
	}
	tag, err := db.Exec(ctx, `UPDATE `+table+` SET deleted_at=`+value+` WHERE id=$1 AND `+condition, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
func (s *Store) ArchiveProxy(ctx context.Context, id uuid.UUID, restore bool) error {
	return archive(ctx, s.DB, "proxies", id, restore)
}

func (s *Store) EmptyProxies(ctx context.Context) (int64, error) {
	return s.emptyActive(ctx, "proxies")
}

func (s *Store) EmptyGoogle(ctx context.Context) (int64, error) {
	return s.emptyActive(ctx, "google_accounts")
}

func (s *Store) emptyActive(ctx context.Context, table string) (int64, error) {
	tag, err := s.DB.Exec(ctx, `UPDATE `+table+` SET deleted_at=now() WHERE deleted_at IS NULL`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (s *Store) CreateGoogle(ctx context.Context, g domain.GoogleAccount) (domain.GoogleAccount, error) {
	g.ID = uuid.New()
	if g.State == "" {
		g.State = "available"
	}
	err := s.DB.QueryRow(ctx, `INSERT INTO google_accounts(id,email,password,login_url,state,assigned_runner_id) VALUES($1,$2,$3,$4,$5,$6) RETURNING created_at,updated_at`, g.ID, g.Email, g.Password, g.LoginURL, g.State, g.AssignedRunnerID).Scan(&g.CreatedAt, &g.UpdatedAt)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		err = ErrConflict
	}
	return g, err
}

func scanGoogle(row pgx.Row) (domain.GoogleAccount, error) {
	var g domain.GoogleAccount
	err := row.Scan(&g.ID, &g.Email, &g.Password, &g.LoginURL, &g.State, &g.AssignedRunnerID, &g.CurrentSessionID, &g.FailureReason, &g.CreatedAt, &g.UpdatedAt, &g.DeletedAt)
	return g, isNotFound(err)
}

const googleColumns = `id,email,password,login_url,state,assigned_runner_id,current_session_id,failure_reason,created_at,updated_at,deleted_at`

func (s *Store) GetGoogle(ctx context.Context, id uuid.UUID) (domain.GoogleAccount, error) {
	return scanGoogle(s.DB.QueryRow(ctx, `SELECT `+googleColumns+` FROM google_accounts WHERE id=$1`, id))
}

type GoogleSummary struct {
	Total       int64 `json:"total"`
	Available   int64 `json:"available"`
	Phase1Ready int64 `json:"phase1_ready"`
	Archived    int64 `json:"archived"`
}

func (s *Store) GoogleSummary(ctx context.Context) (GoogleSummary, error) {
	var summary GoogleSummary
	err := s.DB.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE deleted_at IS NULL),
		count(*) FILTER (WHERE deleted_at IS NULL AND state='available'),
		count(*) FILTER (WHERE deleted_at IS NULL AND state='phase1_ready'),
		count(*) FILTER (WHERE deleted_at IS NOT NULL)
		FROM google_accounts`).Scan(&summary.Total, &summary.Available, &summary.Phase1Ready, &summary.Archived)
	return summary, err
}

func (s *Store) listGoogle(ctx context.Context, includeArchived bool, limit, offset int, beforeCreated *time.Time, beforeID *uuid.UUID) ([]domain.GoogleAccount, error) {
	clauses := []string{}
	args := []any{}
	if !includeArchived {
		clauses = append(clauses, "deleted_at IS NULL")
	}
	if beforeCreated != nil && beforeID != nil {
		args = append(args, *beforeCreated, *beforeID)
		clauses = append(clauses, fmt.Sprintf("(created_at,id) < ($%d,$%d)", len(args)-1, len(args)))
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	args = append(args, limit, offset)
	rows, err := s.DB.Query(ctx, `SELECT `+googleColumns+` FROM google_accounts`+where+fmt.Sprintf(" ORDER BY created_at DESC,id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.GoogleAccount
	for rows.Next() {
		g, err := scanGoogle(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) ListGoogle(ctx context.Context, includeArchived bool, limit, offset int) ([]domain.GoogleAccount, error) {
	return s.listGoogle(ctx, includeArchived, limit, offset, nil, nil)
}

func (s *Store) ListGoogleBefore(ctx context.Context, includeArchived bool, limit int, beforeCreated time.Time, beforeID uuid.UUID) ([]domain.GoogleAccount, error) {
	return s.listGoogle(ctx, includeArchived, limit, 0, &beforeCreated, &beforeID)
}
func (s *Store) UpdateGoogle(ctx context.Context, g domain.GoogleAccount) (domain.GoogleAccount, error) {
	return checkedEdit(scanGoogle(s.DB.QueryRow(ctx, `UPDATE google_accounts SET email=$2,password=$3,login_url=$4,state=$5,assigned_runner_id=$6
		WHERE id=$1 AND deleted_at IS NULL AND updated_at=$7 RETURNING `+googleColumns,
		g.ID, g.Email, g.Password, g.LoginURL, g.State, g.AssignedRunnerID, g.UpdatedAt)))
}
func (s *Store) ArchiveGoogle(ctx context.Context, id uuid.UUID, restore bool) error {
	return archive(ctx, s.DB, "google_accounts", id, restore)
}

func scanRoblox(row pgx.Row) (domain.RobloxAccount, error) {
	var a domain.RobloxAccount
	err := row.Scan(&a.ID, &a.Username, &a.Password, &a.Cookie, &a.State, &a.GoogleAccountID, &a.Phase2JobID, &a.Phase3JobID, &a.HarvestText, &a.CreatedAt, &a.UpdatedAt, &a.DeletedAt)
	return a, isNotFound(err)
}

const robloxColumns = `id,username,password,cookie,state,google_account_id,phase2_job_id,phase3_job_id,harvest_text,created_at,updated_at,deleted_at`

func (s *Store) CreateRoblox(ctx context.Context, a domain.RobloxAccount) (domain.RobloxAccount, error) {
	a.ID = uuid.New()
	err := s.DB.QueryRow(ctx, `INSERT INTO roblox_accounts(id,username,password,cookie,state,harvest_text) VALUES($1,$2,$3,$4,$5,$6) RETURNING created_at,updated_at`, a.ID, a.Username, a.Password, a.Cookie, a.State, a.HarvestText).Scan(&a.CreatedAt, &a.UpdatedAt)
	return a, err
}
func (s *Store) GetRoblox(ctx context.Context, id uuid.UUID) (domain.RobloxAccount, error) {
	return scanRoblox(s.DB.QueryRow(ctx, `SELECT `+robloxColumns+` FROM roblox_accounts WHERE id=$1`, id))
}

type RobloxSummary struct {
	Total          int64 `json:"total"`
	Persistent     int64 `json:"persistent"`
	Harvested      int64 `json:"harvested"`
	HarvestedTotal int64 `json:"harvested_total"`
	Available      int64 `json:"available"`
	Archived       int64 `json:"archived"`
	Phase2Bin      int64 `json:"phase2_bin"`
}

func (s *Store) RobloxSummary(ctx context.Context) (RobloxSummary, error) {
	var summary RobloxSummary
	err := s.DB.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE r.deleted_at IS NULL),
		count(*) FILTER (WHERE r.deleted_at IS NULL AND r.state='persistent'),
		count(*) FILTER (WHERE r.deleted_at IS NULL AND r.state='harvested'),
		count(*) FILTER (WHERE r.state='harvested'),
		count(*) FILTER (WHERE r.deleted_at IS NULL AND r.state='persistent' AND NOT EXISTS (
			SELECT 1 FROM jobs j WHERE j.roblox_account_id=r.id
			AND j.type='phase3_harvest' AND j.state IN ('queued','assigned','running'))),
		count(*) FILTER (WHERE r.deleted_at IS NOT NULL),
		count(*) FILTER (WHERE r.state='persistent' AND r.deleted_at IS NOT NULL)
		FROM roblox_accounts r`).Scan(
		&summary.Total, &summary.Persistent, &summary.Harvested, &summary.HarvestedTotal, &summary.Available, &summary.Archived, &summary.Phase2Bin,
	)
	return summary, err
}

func (s *Store) ListRoblox(ctx context.Context, state string, includeArchived bool, limit, offset int) ([]domain.RobloxAccount, error) {
	clauses := []string{}
	args := []any{}
	if state != "" {
		args = append(args, state)
		clauses = append(clauses, fmt.Sprintf("state=$%d", len(args)))
	}
	if !includeArchived {
		clauses = append(clauses, "deleted_at IS NULL")
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	args = append(args, limit, offset)
	rows, err := s.DB.Query(ctx, `SELECT `+robloxColumns+` FROM roblox_accounts`+where+fmt.Sprintf(" ORDER BY created_at DESC,id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.RobloxAccount
	for rows.Next() {
		a, err := scanRoblox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func (s *Store) UpdateRoblox(ctx context.Context, a domain.RobloxAccount) (domain.RobloxAccount, error) {
	return checkedEdit(scanRoblox(s.DB.QueryRow(ctx, `UPDATE roblox_accounts SET username=$2,password=$3,cookie=$4,harvest_text=$5
		WHERE id=$1 AND deleted_at IS NULL AND updated_at=$6 RETURNING `+robloxColumns,
		a.ID, a.Username, a.Password, a.Cookie, a.HarvestText, a.UpdatedAt)))
}
func (s *Store) ArchiveRoblox(ctx context.Context, id uuid.UUID, restore bool) error {
	return archive(ctx, s.DB, "roblox_accounts", id, restore)
}
func (s *Store) CleanArchivedRobloxCookies(ctx context.Context) (int64, error) {
	tag, err := s.DB.Exec(ctx, `UPDATE roblox_accounts
		SET cookie='', password=NULL, harvest_text=NULL, updated_at=now()
		WHERE deleted_at IS NOT NULL AND (cookie <> '' OR password IS NOT NULL OR harvest_text IS NOT NULL)`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
