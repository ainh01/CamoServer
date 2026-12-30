package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"camoucat.local/server/internal/httpapi"
	"camoucat.local/server/internal/masterboardautomation"
	"camoucat.local/server/internal/phase3"
	"camoucat.local/server/internal/runnerhub"
	"camoucat.local/server/internal/store"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	st, err := store.Open(ctx)
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()
	runners := runnerhub.New()
	websocketAPI := runnerhub.NewService(st, runners)
	go websocketAPI.RunDispatcher(ctx, 500*time.Millisecond)
	handler := httpapi.New(st, runners, websocketAPI)
	phase3Store, err := phase3.NewStore(st.DB)
	if err != nil {
		log.Fatal(err)
	}
	phase3Hub := runnerhub.New()
	phase3Routes := httpapi.Phase3Routes(phase3Store, phase3Hub)
	combined := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v3/") {
			phase3Routes.ServeHTTP(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})
	httpServer := &http.Server{
		Addr:              ":3323",
		Handler:           combined,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		log.Printf("server listening on :3323")
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := st.ReapExpired(context.Background()); err != nil {
					log.Printf("expire jobs: %v", err)
				}
				if err := phase3Store.ReapExpired(context.Background()); err != nil {
					log.Printf("expire phase3 jobs: %v", err)
				}
				if _, err := phase3Store.FailExpiredConfigOperations(context.Background(), 30*time.Second); err != nil {
					log.Printf("expire phase3 runner config operations: %v", err)
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		run := func() {
			if err := st.RunDueLoops(context.Background(), time.Now()); err != nil {
				log.Printf("run loops: %v", err)
			}
		}
		run()
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				run()
			case <-ctx.Done():
				return
			}
		}
	}()
	automation := masterboardautomation.New(st, phase3Store)
	go automation.Run(ctx)
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runners.Close()
	phase3Hub.Close()
	_ = httpServer.Shutdown(shutdown)
}
