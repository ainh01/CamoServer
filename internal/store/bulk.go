package store

import (
	"context"

	"camoucat.local/server/internal/domain"
)

// UpsertGoogleBatch applies rows keyed by email. New emails are created as
// available; an existing active email keeps its state and only its password and
// login URL change. Rows must already be unique by normalized email.
func (s *Store) UpsertGoogleBatch(ctx context.Context, items []domain.GoogleAccount) (int64, error) {
	if len(items) == 0 {
		return 0, nil
	}
	emails := make([]string, len(items))
	passwords := make([]string, len(items))
	logins := make([]string, len(items))
	for i, item := range items {
		emails[i] = item.Email
		passwords[i] = item.Password
		logins[i] = item.LoginURL
	}
	tag, err := s.DB.Exec(ctx, `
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
	return tag.RowsAffected(), nil
}

// UpsertProxyBatch applies rows keyed by scheme, host, port and username. The
// password is the only edited field; enabled state stays as stored. Rows must
// already be unique by that key.
func (s *Store) UpsertProxyBatch(ctx context.Context, items []domain.Proxy) (int64, error) {
	if len(items) == 0 {
		return 0, nil
	}
	schemes := make([]string, len(items))
	hosts := make([]string, len(items))
	ports := make([]int32, len(items))
	usernames := make([]string, len(items))
	passwords := make([]string, len(items))
	for i, item := range items {
		schemes[i] = item.Scheme
		hosts[i] = item.Host
		ports[i] = int32(item.Port)
		if item.Username != nil {
			usernames[i] = *item.Username
		}
		if item.Password != nil {
			passwords[i] = *item.Password
		}
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var applied int64
	tag, err := tx.Exec(ctx, `
		UPDATE proxies AS p
		SET password = NULLIF(e.password, '')
		FROM unnest($1::text[], $2::text[], $3::int4[], $4::text[], $5::text[])
			AS e(scheme, host, port, username, password)
		WHERE p.deleted_at IS NULL
			AND p.scheme = e.scheme AND p.host = e.host AND p.port = e.port
			AND COALESCE(p.username, '') = e.username`,
		schemes, hosts, ports, usernames, passwords)
	if err != nil {
		return 0, err
	}
	applied += tag.RowsAffected()
	tag, err = tx.Exec(ctx, `
		INSERT INTO proxies (id, scheme, host, port, username, password, enabled)
		SELECT gen_random_uuid(), e.scheme, e.host, e.port,
			NULLIF(e.username, ''), NULLIF(e.password, ''), true
		FROM unnest($1::text[], $2::text[], $3::int4[], $4::text[], $5::text[])
			AS e(scheme, host, port, username, password)
		WHERE NOT EXISTS (
			SELECT 1 FROM proxies AS p
			WHERE p.deleted_at IS NULL
				AND p.scheme = e.scheme AND p.host = e.host AND p.port = e.port
				AND COALESCE(p.username, '') = e.username
		)`,
		schemes, hosts, ports, usernames, passwords)
	if err != nil {
		return 0, err
	}
	applied += tag.RowsAffected()
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return applied, nil
}

// UpsertRobloxBatch applies rows keyed by lowercased username. Existing rows
// keep their persistent/harvested state; new rows use newState. Rows must
// already be unique by username.
func (s *Store) UpsertRobloxBatch(ctx context.Context, items []domain.RobloxAccount, newState string) (int64, error) {
	if len(items) == 0 {
		return 0, nil
	}
	usernames := make([]string, len(items))
	passwords := make([]string, len(items))
	cookies := make([]string, len(items))
	for i, item := range items {
		if item.Username != nil {
			usernames[i] = *item.Username
		}
		if item.Password != nil {
			passwords[i] = *item.Password
		}
		cookies[i] = item.Cookie
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var applied int64
	tag, err := tx.Exec(ctx, `
		UPDATE roblox_accounts AS r
		SET username = e.username,
			password = NULLIF(e.password, ''),
			cookie = e.cookie,
			harvest_text = CASE WHEN r.state = 'harvested'
				THEN e.username || ':' || e.password || ':' || e.cookie ELSE NULL END,
			updated_at = now()
		FROM unnest($1::text[], $2::text[], $3::text[]) AS e(username, password, cookie)
		WHERE r.deleted_at IS NULL AND r.username IS NOT NULL
			AND lower(r.username) = lower(e.username)`,
		usernames, passwords, cookies)
	if err != nil {
		return 0, err
	}
	applied += tag.RowsAffected()
	tag, err = tx.Exec(ctx, `
		INSERT INTO roblox_accounts (id, username, password, cookie, state, harvest_text)
		SELECT gen_random_uuid(), e.username, NULLIF(e.password, ''), e.cookie, $4,
			CASE WHEN $4 = 'harvested' THEN e.username || ':' || e.password || ':' || e.cookie ELSE NULL END
		FROM unnest($1::text[], $2::text[], $3::text[]) AS e(username, password, cookie)
		WHERE NOT EXISTS (
			SELECT 1 FROM roblox_accounts AS r
			WHERE r.deleted_at IS NULL AND r.username IS NOT NULL
				AND lower(r.username) = lower(e.username)
		)`,
		usernames, passwords, cookies, newState)
	if err != nil {
		return 0, err
	}
	applied += tag.RowsAffected()
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return applied, nil
}

// EachGoogle streams active accounts in the same order as the recent list.
func (s *Store) EachGoogle(ctx context.Context, fn func(domain.GoogleAccount) error) error {
	rows, err := s.DB.Query(ctx, `SELECT `+googleColumns+` FROM google_accounts WHERE deleted_at IS NULL ORDER BY created_at DESC,id DESC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanGoogle(rows)
		if err != nil {
			return err
		}
		if err := fn(item); err != nil {
			return err
		}
	}
	return rows.Err()
}

// EachProxy streams active proxies in the same order as the recent list.
func (s *Store) EachProxy(ctx context.Context, fn func(domain.Proxy) error) error {
	rows, err := s.DB.Query(ctx, `SELECT `+proxyColumns+` FROM proxies WHERE deleted_at IS NULL ORDER BY created_at DESC,id DESC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanProxy(rows)
		if err != nil {
			return err
		}
		if err := fn(item); err != nil {
			return err
		}
	}
	return rows.Err()
}

func robloxExportQuery(state string, archived bool) (string, []any) {
	deleted := `deleted_at IS NULL`
	if archived {
		deleted = `deleted_at IS NOT NULL`
	}
	query := ` FROM roblox_accounts WHERE ` + deleted + ` AND username IS NOT NULL AND username <> ''`
	args := []any{}
	if state != "" {
		query += ` AND state = $1`
		args = append(args, state)
	}
	query += ` ORDER BY created_at DESC,id DESC`
	return query, args
}

func (s *Store) eachRoblox(ctx context.Context, state string, archived bool, fn func(domain.RobloxAccount) error) error {
	query, args := robloxExportQuery(state, archived)
	rows, err := s.DB.Query(ctx, `SELECT `+robloxColumns+query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanRoblox(rows)
		if err != nil {
			return err
		}
		if err := fn(item); err != nil {
			return err
		}
	}
	return rows.Err()
}

// EachRoblox streams active Roblox accounts with a username, the only rows the
// natural-key editor can address. An empty state streams both states.
func (s *Store) EachRoblox(ctx context.Context, state string, fn func(domain.RobloxAccount) error) error {
	return s.eachRoblox(ctx, state, false, fn)
}

// EachRobloxArchived streams the rows that were downloaded and archived.
func (s *Store) EachRobloxArchived(ctx context.Context, state string, fn func(domain.RobloxAccount) error) error {
	return s.eachRoblox(ctx, state, true, fn)
}

// TakeRoblox streams active rows and archives exactly the rows it streamed
// after the callback has accepted every one of them. A failed stream leaves the
// accounts active.
func (s *Store) TakeRoblox(ctx context.Context, state string, fn func(domain.RobloxAccount) error) (int, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	query, args := robloxExportQuery(state, false)
	rows, err := tx.Query(ctx, `SELECT `+robloxColumns+query, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		item, err := scanRoblox(rows)
		if err != nil {
			return 0, err
		}
		if err := fn(item); err != nil {
			return 0, err
		}
		ids = append(ids, item.ID.String())
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	rows.Close()
	if len(ids) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE roblox_accounts AS r SET deleted_at=now()
			FROM unnest($1::text[]) AS t(id)
			WHERE r.id=t.id::uuid AND r.deleted_at IS NULL`, ids); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(ids), nil
}
