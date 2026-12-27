package store

import (
	"context"
	"embed"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	DB *pgxpool.Pool
}

func Open(ctx context.Context) (*Store, error) {
	return OpenDSN(ctx, "postgres://camoucat:camoucat@db:5432/camoucat?sslmode=disable")
}

// OpenDSN connects to dsn, retries until PostgreSQL is reachable, and applies
// the embedded migrations. Tests and non-Compose deployments can supply dsn.
func OpenDSN(ctx context.Context, dsn string) (*Store, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.MaxConns = 20
	var pool *pgxpool.Pool
	for attempt := 0; attempt < 30; attempt++ {
		pool, err = pgxpool.NewWithConfig(ctx, config)
		if err == nil {
			err = pool.Ping(ctx)
		}
		if err == nil {
			break
		}
		if pool != nil {
			pool.Close()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	s := &Store{DB: pool}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	// No WebSocket survives a process restart, so a stored connected flag is stale.
	if err := s.ResetConnections(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.DB.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		body, err := migrations.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return err
		}
		tx, err := s.DB.Begin(ctx)
		if err != nil {
			return err
		}
		// The lock serializes servers starting at once. Checking and applying
		// under the same lock makes a concurrent starter see the migration
		// committed by the server that acquired the lock first.
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, entry.Name()); err == nil {
			var applied bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name=$1)`, entry.Name()).Scan(&applied); err == nil && applied {
				if err = tx.Commit(ctx); err != nil {
					return err
				}
				continue
			}
		}
		if err == nil {
			_, err = tx.Exec(ctx, string(body))
		}
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO schema_migrations(name) VALUES ($1)`, entry.Name())
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", entry.Name(), err)
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Close() { s.DB.Close() }

func (s *Store) ResetConnections(ctx context.Context) error {
	_, err := s.DB.Exec(ctx, `UPDATE runners SET connected=false WHERE connected`)
	return err
}

// RunnerRegistration checks the fields of a runner.hello and returns the name
// to store. Every runner registry of this server applies the same rules.
func RunnerRegistration(id uuid.UUID, name, os string, slots int) (string, error) {
	if name == "" {
		name = "runner-" + id.String()[:8]
	}
	if os != "linux" && os != "windows" {
		return "", fmt.Errorf("os must be linux or windows")
	}
	if slots < 1 || slots > 1000 {
		return "", fmt.Errorf("slot_limit must be between 1 and 1000")
	}
	return name, nil
}
