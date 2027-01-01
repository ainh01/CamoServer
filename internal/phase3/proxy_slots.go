package phase3

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const MaxRunnerProxySlots = 5

var ErrProxySlotEmpty = errors.New("proxy backup slot is empty")

type RunnerProxySlot struct {
	Slot        int        `json:"slot"`
	SavedAt     *time.Time `json:"saved_at,omitempty"`
	RunnerCount int        `json:"runner_count"`
	ProxyCount  int        `json:"proxy_count"`
}

type RunnerProxyTarget struct {
	RunnerID uuid.UUID
	Name     string
	Proxies  []string
}

func SplitRunnerProxies(proxies []string, count int) [][]string {
	if count <= 0 {
		return nil
	}
	shuffled := append([]string(nil), proxies...)
	rand.Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})
	out := make([][]string, count)
	base := len(shuffled) / count
	extra := len(shuffled) % count
	offset := 0
	for i := range out {
		n := base
		if i < extra {
			n++
		}
		out[i] = append([]string{}, shuffled[offset:offset+n]...)
		offset += n
	}
	return out
}

func (s *Store) ConnectedRunnerProxyTargets(ctx context.Context) ([]RunnerProxyTarget, error) {
	rows, err := s.DB.Query(ctx, `SELECT id,name FROM phase3.runners WHERE connected ORDER BY name,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunnerProxyTarget{}
	for rows.Next() {
		item := RunnerProxyTarget{Proxies: []string{}}
		if err := rows.Scan(&item.RunnerID, &item.Name); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func validateRunnerProxySlot(slot int) error {
	if slot < 1 || slot > MaxRunnerProxySlots {
		return fmt.Errorf("slot must be between 1 and %d", MaxRunnerProxySlots)
	}
	return nil
}

func (s *Store) RunnerProxySlots(ctx context.Context) ([]RunnerProxySlot, error) {
	rows, err := s.DB.Query(ctx, `SELECT s.slot,s.saved_at,
		(SELECT count(*) FROM phase3.runner_proxy_slot_runners r WHERE r.slot=s.slot),
		(SELECT count(*) FROM phase3.runner_proxy_slot_proxies p WHERE p.slot=s.slot)
		FROM phase3.runner_proxy_slots s ORDER BY s.slot`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunnerProxySlot{}
	for rows.Next() {
		var item RunnerProxySlot
		if err := rows.Scan(&item.Slot, &item.SavedAt, &item.RunnerCount, &item.ProxyCount); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) SaveRunnerProxySlot(ctx context.Context, slot int) (RunnerProxySlot, error) {
	if err := validateRunnerProxySlot(slot); err != nil {
		return RunnerProxySlot{}, err
	}
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return RunnerProxySlot{}, err
	}
	defer tx.Rollback(ctx)
	var locked int
	err = tx.QueryRow(ctx, `SELECT slot FROM phase3.runner_proxy_slots WHERE slot=$1 FOR UPDATE`, slot).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunnerProxySlot{}, ErrNotFound
	}
	if err != nil {
		return RunnerProxySlot{}, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM phase3.runner_proxy_slot_runners WHERE slot=$1`, slot); err != nil {
		return RunnerProxySlot{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO phase3.runner_proxy_slot_runners(slot,runner_id,runner_name)
		SELECT $1,id,name FROM phase3.runners WHERE connected`, slot); err != nil {
		return RunnerProxySlot{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO phase3.runner_proxy_slot_proxies(slot,runner_id,line_no,proxy)
		SELECT sr.slot,p.runner_id,p.line_no,p.proxy
		FROM phase3.runner_proxy_slot_runners sr
		JOIN phase3.runner_proxies p ON p.runner_id=sr.runner_id
		WHERE sr.slot=$1`, slot); err != nil {
		return RunnerProxySlot{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE phase3.runner_proxy_slots SET saved_at=now(),updated_at=now() WHERE slot=$1`, slot); err != nil {
		return RunnerProxySlot{}, err
	}
	var out RunnerProxySlot
	err = tx.QueryRow(ctx, `SELECT s.slot,s.saved_at,
		(SELECT count(*) FROM phase3.runner_proxy_slot_runners r WHERE r.slot=s.slot),
		(SELECT count(*) FROM phase3.runner_proxy_slot_proxies p WHERE p.slot=s.slot)
		FROM phase3.runner_proxy_slots s WHERE s.slot=$1`, slot).Scan(&out.Slot, &out.SavedAt, &out.RunnerCount, &out.ProxyCount)
	if err != nil {
		return RunnerProxySlot{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return RunnerProxySlot{}, err
	}
	return out, nil
}

func (s *Store) RunnerProxySlotTargets(ctx context.Context, slot int) ([]RunnerProxyTarget, error) {
	if err := validateRunnerProxySlot(slot); err != nil {
		return nil, err
	}
	var savedAt *time.Time
	err := s.DB.QueryRow(ctx, `SELECT saved_at FROM phase3.runner_proxy_slots WHERE slot=$1`, slot).Scan(&savedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if savedAt == nil {
		return nil, ErrProxySlotEmpty
	}
	rows, err := s.DB.Query(ctx, `SELECT r.id,r.name,
		COALESCE(array_agg(p.proxy ORDER BY p.line_no) FILTER (WHERE p.proxy IS NOT NULL),'{}'::text[])
		FROM phase3.runners r
		JOIN phase3.runner_proxy_slot_runners sr ON sr.slot=$1 AND sr.runner_id=r.id
		LEFT JOIN phase3.runner_proxy_slot_proxies p ON p.slot=sr.slot AND p.runner_id=sr.runner_id
		WHERE r.connected
		GROUP BY r.id,r.name
		ORDER BY r.name,r.id`, slot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []RunnerProxyTarget{}
	for rows.Next() {
		var item RunnerProxyTarget
		if err := rows.Scan(&item.RunnerID, &item.Name, &item.Proxies); err != nil {
			return nil, err
		}
		if item.Proxies == nil {
			item.Proxies = []string{}
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
