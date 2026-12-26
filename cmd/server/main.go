package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"camoucat.local/server/internal/httpapi"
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
	handler := httpapi.New(st, runners, websocketAPI)
	httpServer := &http.Server{
		Addr:              ":3323",
		Handler:           handler,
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
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runners.Close()
	_ = httpServer.Shutdown(shutdown)
}
