package runnerhub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

type Service struct {
	Store    Store
	Hub      *Hub
	Upgrader websocket.Upgrader
}

// Store is what the connection loop needs from a runner registry. The main
// app and Runner Phase 3 each implement it over their own tables, so the
// protocol exists once.
type Store interface {
	RunnerHello(ctx context.Context, id uuid.UUID, name, os, version string, slots int, capabilities []string) error
	Lease(ctx context.Context, runnerID uuid.UUID) (store.Assignment, error)
	Heartbeat(ctx context.Context, runnerID, attemptID uuid.UUID, cpuPercent, memoryPercent float64) error
	StartAttempt(ctx context.Context, runnerID, attemptID uuid.UUID) error
	AddEvent(ctx context.Context, runnerID, attemptID uuid.UUID, level, phase, message string, data map[string]any) error
	CompleteAttempt(ctx context.Context, runnerID, attemptID uuid.UUID, result map[string]any) error
	RunnerDisconnected(ctx context.Context, id uuid.UUID)
}

// ResumeHelloStore is the optional phase3 extension of RunnerHello that also
// receives the attempts the runner still holds after a socket drop.
type ResumeHelloStore interface {
	RunnerHelloResume(ctx context.Context, id uuid.UUID, name, os, version string, slots int, capabilities []string, activeAttemptIDs []string) error
}

// LateResultStore is the optional phase3 behaviour for a result whose active
// attempt is already gone (lease expired, runner reconnect, cancel race).
type LateResultStore interface {
	CompleteLateResult(ctx context.Context, runnerID, jobID, attemptID uuid.UUID, result map[string]any) error
}

func NewService(s Store, h *Hub) *Service {
	return &Service{Store: s, Hub: h, Upgrader: websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}}
}

func text(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.URL.Query().Get("runner_id"))
	if err != nil {
		http.Error(w, "runner_id is required", http.StatusBadRequest)
		return
	}
	conn, err := s.Upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(MaxMessageBytes)
	const readTimeout = 90 * time.Second
	_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(readTimeout))
	})
	out := make(chan []byte, 32)
	done := make(chan struct{})
	defer close(done)
	pingTicker := time.NewTicker(20 * time.Second)
	defer pingTicker.Stop()
	go func() {
		for {
			select {
			case data, ok := <-out:
				if !ok {
					_ = conn.Close()
					return
				}
				_ = conn.SetWriteDeadline(time.Now().Add(20 * time.Second))
				if conn.WriteMessage(websocket.TextMessage, data) != nil {
					_ = conn.Close()
					return
				}
			case <-done:
				return
			case <-pingTicker.C:
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
					_ = conn.Close()
					return
				}
			}
		}
	}()
	if s.Hub.Add(id, out) {
		// The replaced socket's deferred Remove no longer matches the hub, so
		// release its slots here instead of waiting for lease expiry.
		s.Store.RunnerDisconnected(context.Background(), id)
	}
	defer func() {
		if s.Hub.Remove(id, out) {
			s.Store.RunnerDisconnected(context.Background(), id)
		}
	}()

	for {
		var msg Envelope
		if err := conn.ReadJSON(&msg); err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		if msg.Protocol != ProtocolVersion {
			_ = s.reply(id, errorMessage(msg.MessageID, "unsupported protocol"))
			continue
		}
		switch msg.Type {
		case "runner.hello":
			var p runnerHello
			if json.Unmarshal(msg.Payload, &p) != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid runner registration"))
				continue
			}
			var helloErr error
			if resume, ok := s.Store.(ResumeHelloStore); ok {
				helloErr = resume.RunnerHelloResume(r.Context(), id, p.Name, p.OS, p.AppVersion, p.SlotLimit, p.Capabilities, p.ActiveAttemptIDs)
			} else {
				helloErr = s.Store.RunnerHello(r.Context(), id, p.Name, p.OS, p.AppVersion, p.SlotLimit, p.Capabilities)
			}
			if helloErr != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid runner registration"))
				continue
			}
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.welcome", MessageID: msg.MessageID, Payload: text(map[string]any{"runner_id": id, "status": "connected"})})
		case "runner.ready":
			assignment, err := s.Store.Lease(r.Context(), id)
			if errors.Is(err, store.ErrNoJob) {
				_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.idle", MessageID: msg.MessageID})
				continue
			}
			if err != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, err.Error()))
				continue
			}
			payload, _ := json.Marshal(map[string]any{"job": assignment.Job, "work": assignment.Payload})
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "job.assign", MessageID: msg.MessageID, JobID: assignment.Job.ID, AttemptID: assignment.AttemptID, Payload: payload})
		case "runner.heartbeat":
			var p heartbeat
			if json.Unmarshal(msg.Payload, &p) != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid heartbeat"))
				continue
			}
			if err := s.Store.Heartbeat(r.Context(), id, msg.AttemptID, p.CPUPercent, p.MemoryPercent); err != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, err.Error()))
				continue
			}
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.heartbeat_ack", MessageID: msg.MessageID, AttemptID: msg.AttemptID})
		case "job.ack":
			if err := s.Store.StartAttempt(r.Context(), id, msg.AttemptID); err != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, err.Error()))
			}
		case "job.event", "job.progress":
			var p jobEvent
			if json.Unmarshal(msg.Payload, &p) != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid event"))
				continue
			}
			if p.Message == "" {
				p.Message = msg.Type
			}
			if err := s.Store.AddEvent(r.Context(), id, msg.AttemptID, p.Level, p.Phase, p.Message, p.Data); err != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, err.Error()))
			}
		case "job.result":
			var result map[string]any
			if json.Unmarshal(msg.Payload, &result) != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid result"))
				continue
			}
			if err := s.Store.CompleteAttempt(r.Context(), id, msg.AttemptID, result); err != nil {
				if !errors.Is(err, store.ErrNotFound) {
					_ = s.reply(id, errorMessage(msg.MessageID, err.Error()))
					continue
				}
				// A lease can expire (or a connection can drop) while a finished
				// account is still on its way back. Phase 3 accepts a matching
				// late success instead of throwing it away.
				late, ok := s.Store.(LateResultStore)
				if !ok || msg.JobID == uuid.Nil {
					_ = s.reply(id, errorMessage(msg.MessageID, "attempt_not_active"))
					continue
				}
				if lateErr := late.CompleteLateResult(r.Context(), id, msg.JobID, msg.AttemptID, result); lateErr != nil {
					if errors.Is(lateErr, store.ErrNotFound) {
						_ = s.reply(id, errorMessage(msg.MessageID, "attempt_not_active"))
					} else {
						_ = s.reply(id, errorMessage(msg.MessageID, lateErr.Error()))
					}
					continue
				}
			}
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "job.ack_result", MessageID: msg.MessageID, JobID: msg.JobID, AttemptID: msg.AttemptID})
		default:
			_ = s.reply(id, errorMessage(msg.MessageID, "unknown message type"))
		}
	}
}

func (s *Service) reply(id uuid.UUID, msg Envelope) error {
	if !s.Hub.Send(id, text(msg)) {
		return fmt.Errorf("runner unavailable")
	}
	return nil
}

func errorMessage(id, message string) Envelope {
	return Envelope{Protocol: ProtocolVersion, Type: "error", MessageID: id, Payload: text(map[string]string{"error": message})}
}

func (s *Service) Cancel(jobID, runnerID, attemptID uuid.UUID) {
	if runnerID == uuid.Nil || attemptID == uuid.Nil {
		return
	}
	data := text(Envelope{Protocol: ProtocolVersion, Type: "job.cancel", JobID: jobID, AttemptID: attemptID})
	s.Hub.Send(runnerID, data)
}
