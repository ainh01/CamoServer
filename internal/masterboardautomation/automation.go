package masterboardautomation

import (
	"context"
	"log"
	"sync"
	"time"

	"camoucat.local/server/internal/mailedu"
	"camoucat.local/server/internal/phase3"
	"camoucat.local/server/internal/store"
)

type Engine struct {
	Store    *store.Store
	Phase3   *phase3.Store
	Mailedu  *mailedu.Client
	Interval time.Duration
	Logf     func(format string, args ...any)

	mu sync.Mutex
}

func New(st *store.Store, p3 *phase3.Store) *Engine {
	return &Engine{Store: st, Phase3: p3, Mailedu: mailedu.New(), Interval: 15 * time.Second}
}

func (e *Engine) logf(format string, args ...any) {
	if e.Logf != nil {
		e.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

func (e *Engine) Run(ctx context.Context) {
	interval := e.Interval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	run := func() {
		if err := e.RunOnce(ctx); err != nil {
			e.logf("masterboard automation: %v", err)
		}
	}
	run()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			run()
		case <-ctx.Done():
			return
		}
	}
}

func (e *Engine) RunOnce(ctx context.Context) error {
	if !e.mu.TryLock() {
		return nil
	}
	defer e.mu.Unlock()

	bought, err := e.Store.AutoBuyGoogle(ctx, e.Mailedu)
	if err != nil {
		e.logf("auto-buy: %v", err)
	} else if bought > 0 {
		e.logf("auto-buy: bought %d Google account(s)", bought)
	}

	registered, err := e.Store.AutoRegisterPersistent(ctx)
	if err != nil {
		e.logf("auto-reg: %v", err)
	} else if registered > 0 {
		e.logf("auto-reg: created %d Phase 2 job(s)", registered)
	}

	queued, err := e.Phase3.EnsureHarvestedTarget(ctx)
	if err != nil {
		e.logf("phase3-target: %v", err)
	} else if queued > 0 {
		e.logf("phase3-target: created %d Phase 3 job(s)", queued)
	}
	return nil
}
