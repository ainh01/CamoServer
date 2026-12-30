package runnerhub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"camoucat.local/server/internal/phase3"
	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

type Service struct {
	Store    Store
	Hub      *Hub
	Upgrader websocket.Upgrader

	mu      sync.Mutex
	waiting map[uuid.UUID]chan []byte
}

type Store interface {
	RunnerHello(ctx context.Context, id uuid.UUID, name, os, version string, slots int, capabilities []string) error
	Lease(ctx context.Context, runnerID uuid.UUID) (store.Assignment, error)
	Heartbeat(ctx context.Context, runnerID, attemptID uuid.UUID, cpuPercent, memoryPercent float64) error
	StartAttempt(ctx context.Context, runnerID, attemptID uuid.UUID) error
	AddEvent(ctx context.Context, runnerID, attemptID uuid.UUID, level, phase, message string, data map[string]any) error
	CompleteAttempt(ctx context.Context, runnerID, attemptID uuid.UUID, result map[string]any) error
	RunnerDisconnected(ctx context.Context, id uuid.UUID)
}

type ResumeHelloStore interface {
	RunnerHelloResume(ctx context.Context, id uuid.UUID, name, os, version string, slots int, capabilities []string, activeAttemptIDs []string) error
}

type ResumeHelloNameStore interface {
	RunnerHelloResumeName(ctx context.Context, id uuid.UUID, name, os, version string, slots int, capabilities []string, activeAttemptIDs []string, nameChanged bool) error
}

type RunnerNameStore interface {
	RunnerName(ctx context.Context, id uuid.UUID) (string, error)
}

type LateResultStore interface {
	CompleteLateResult(ctx context.Context, runnerID, jobID, attemptID uuid.UUID, result map[string]any) error
}

type ConfigSyncStore interface {
	RunnerSnapshot(ctx context.Context, id uuid.UUID) (phase3.RunnerSnapshot, error)
	SubmitRunnerConfig(ctx context.Context, id uuid.UUID, baseRevision int64, name, state string, workers int, proxies []string, origin string) (phase3.RunnerConfigOperation, phase3.RunnerSnapshot, error)
	ConfirmRunnerConfig(ctx context.Context, runnerID, opID uuid.UUID, proxyHash string, proxyCount int) (phase3.RunnerSnapshot, error)
	FailRunnerConfig(ctx context.Context, runnerID, opID uuid.UUID, message string) (phase3.RunnerSnapshot, error)
}

func (s *Service) configStore() (ConfigSyncStore, bool) {
	cs, ok := s.Store.(ConfigSyncStore)
	return cs, ok
}

func (s *Service) SendConfigApply(op phase3.RunnerConfigOperation) bool {
	payload := text(map[string]any{
		"operation_id":  op.ID,
		"runner_id":     op.RunnerID,
		"base_revision": op.BaseRevision,
		"config":        op.Config,
		"proxy_sha256":  op.ProxySHA256,
	})
	env := Envelope{Protocol: ProtocolVersion, Type: "runner.config.apply", MessageID: op.ID.String(), RunnerID: op.RunnerID, Payload: payload}
	return s.Hub.Send(op.RunnerID, text(env))
}

func NewService(s Store, h *Hub) *Service {
	return &Service{Store: s, Hub: h, Upgrader: websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}, waiting: map[uuid.UUID]chan []byte{}}
}

func (s *Service) setWaiting(id uuid.UUID, out chan []byte, waiting bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if waiting {
		s.waiting[id] = out
	} else if out == nil || s.waiting[id] == out {
		delete(s.waiting, id)
	}
}

func (s *Service) isWaiting(id uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.waiting[id]
	return ok
}

func (s *Service) sendAssignment(id uuid.UUID, messageID string, assignment store.Assignment) bool {
	payload, _ := json.Marshal(map[string]any{"job": assignment.Job, "work": assignment.Payload})
	return s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "job.assign", MessageID: messageID, JobID: assignment.Job.ID, AttemptID: assignment.AttemptID, Payload: payload}) == nil
}

func (s *Service) Dispatch(ctx context.Context) error {
	var errs []error
	for _, id := range s.Hub.IDs() {
		if !s.isWaiting(id) {
			continue
		}
		for s.isWaiting(id) {
			assignment, err := s.Store.Lease(ctx, id)
			if errors.Is(err, store.ErrNoJob) {
				break
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("dispatch to runner %s: %w", id, err))
				break
			}
			s.setWaiting(id, nil, false)
			if !s.sendAssignment(id, uuid.NewString(), assignment) {
				errs = append(errs, fmt.Errorf("dispatch to runner %s: runner unavailable", id))
				break
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Service) RunDispatcher(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			_ = s.Dispatch(ctx)
		case <-ctx.Done():
			return
		}
	}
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

		s.Store.RunnerDisconnected(context.Background(), id)
	}
	defer func() {
		s.setWaiting(id, out, false)
		if s.Hub.Remove(id, out) {
			s.Store.RunnerDisconnected(context.Background(), id)
		}
	}()

	configSyncEnabled := false
	configSynced := false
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
			s.setWaiting(id, out, false)
			var p runnerHello
			if json.Unmarshal(msg.Payload, &p) != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid runner registration"))
				continue
			}
			var helloErr error
			if named, ok := s.Store.(ResumeHelloNameStore); ok {
				helloErr = named.RunnerHelloResumeName(r.Context(), id, p.Name, p.OS, p.AppVersion, p.SlotLimit, p.Capabilities, p.ActiveAttemptIDs, p.NameChanged)
			} else if resume, ok := s.Store.(ResumeHelloStore); ok {
				helloErr = resume.RunnerHelloResume(r.Context(), id, p.Name, p.OS, p.AppVersion, p.SlotLimit, p.Capabilities, p.ActiveAttemptIDs)
			} else {
				helloErr = s.Store.RunnerHello(r.Context(), id, p.Name, p.OS, p.AppVersion, p.SlotLimit, p.Capabilities)
			}
			if helloErr != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid runner registration"))
				continue
			}
			configSyncEnabled = hasCapability(p.Capabilities, "config_sync")
			configSynced = !configSyncEnabled
			welcome := map[string]any{"runner_id": id, "status": "connected"}
			if named, ok := s.Store.(RunnerNameStore); ok {
				if name, nameErr := named.RunnerName(r.Context(), id); nameErr == nil && name != "" {
					welcome["name"] = name
				}
			}
			if cs, ok := s.configStore(); ok {
				if snap, snapErr := cs.RunnerSnapshot(r.Context(), id); snapErr == nil {
					welcome["snapshot"] = snap
					welcome["name"] = snap.Config.Name
				}
			}
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.welcome", MessageID: msg.MessageID, RunnerID: id, Payload: text(welcome)})
		case "runner.snapshot_ack":
			var ack runnerSnapshotAck
			_ = json.Unmarshal(msg.Payload, &ack)
			if cs, ok := s.configStore(); ok {
				if snap, snapErr := cs.RunnerSnapshot(r.Context(), id); snapErr == nil {
					if ack.ConfigRevision > 0 && ack.ConfigRevision != snap.ConfigRevision {
						_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.config_status", MessageID: msg.MessageID, RunnerID: id, Payload: text(map[string]any{"status": "failed", "error": "snapshot revision mismatch", "snapshot": snap})})
						_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.snapshot", RunnerID: id, Payload: text(snap)})
						continue
					}
				}
			}
			configSynced = true
		case "runner.config.update":
			if !configSynced {
				_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.config_status", MessageID: msg.MessageID, RunnerID: id, Payload: text(map[string]any{"status": "failed", "error": "snapshot acknowledgement required"})})
				continue
			}
			var upd runnerConfigUpdate
			if json.Unmarshal(msg.Payload, &upd) != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid configuration update"))
				continue
			}
			cs, ok := s.configStore()
			if !ok {
				_ = s.reply(id, errorMessage(msg.MessageID, "configuration sync is unavailable"))
				continue
			}
			origin := upd.Origin
			if origin == "" {
				origin = "admin"
			}
			op, snap, err := cs.SubmitRunnerConfig(r.Context(), id, upd.BaseRevision, upd.Name, upd.State, upd.WorkerLimit, upd.Proxies, origin)
			if err != nil {
				payload := map[string]any{"status": "failed", "error": err.Error()}
				if current, snapErr := cs.RunnerSnapshot(r.Context(), id); snapErr == nil {
					payload["snapshot"] = current
				}
				_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.config_status", MessageID: msg.MessageID, RunnerID: id, Payload: text(payload)})
				continue
			}
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.config_status", MessageID: msg.MessageID, RunnerID: id, Payload: text(map[string]any{"status": "pending", "operation_id": op.ID, "snapshot": snap})})
			if !s.SendConfigApply(op) {
				if failedSnap, failErr := cs.FailRunnerConfig(r.Context(), id, op.ID, "runner disconnected before configuration could be applied"); failErr == nil {
					_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.config_status", MessageID: msg.MessageID, RunnerID: id, Payload: text(map[string]any{"status": "failed", "operation_id": op.ID, "error": "runner offline", "snapshot": failedSnap})})
				}
			}
		case "runner.config.apply_ack":
			var ack runnerConfigApplyAck
			if json.Unmarshal(msg.Payload, &ack) != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid configuration acknowledgement"))
				continue
			}
			opID, parseErr := uuid.Parse(ack.OperationID)
			if parseErr != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid operation_id"))
				continue
			}
			cs, ok := s.configStore()
			if !ok {
				_ = s.reply(id, errorMessage(msg.MessageID, "configuration sync is unavailable"))
				continue
			}
			snap, err := cs.ConfirmRunnerConfig(r.Context(), id, opID, strings.ToLower(strings.TrimSpace(ack.ProxySHA256)), ack.ProxyCount)
			if err != nil {
				payload := map[string]any{"status": "failed", "operation_id": opID, "error": err.Error()}
				if !errors.Is(err, store.ErrNotFound) {
					if current, snapErr := cs.RunnerSnapshot(r.Context(), id); snapErr == nil {
						payload["snapshot"] = current
						if errors.Is(err, phase3.ErrConfigAckMismatch) && current.Sync.Error != "" {
							payload["error"] = current.Sync.Error
						}
					}
				}
				_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.config_status", MessageID: msg.MessageID, RunnerID: id, Payload: text(payload)})
				continue
			}
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.snapshot", RunnerID: id, Payload: text(snap)})
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.config_status", MessageID: msg.MessageID, RunnerID: id, Payload: text(map[string]any{"status": "confirmed", "operation_id": opID, "snapshot": snap})})
		case "runner.config.apply_nack":
			var nack runnerConfigApplyNack
			if json.Unmarshal(msg.Payload, &nack) != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid configuration rejection"))
				continue
			}
			opID, parseErr := uuid.Parse(nack.OperationID)
			if parseErr != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, "invalid operation_id"))
				continue
			}
			cs, ok := s.configStore()
			if !ok {
				_ = s.reply(id, errorMessage(msg.MessageID, "configuration sync is unavailable"))
				continue
			}
			snap, err := cs.FailRunnerConfig(r.Context(), id, opID, nack.Error)
			if err != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, err.Error()))
				continue
			}
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.snapshot", RunnerID: id, Payload: text(snap)})
			_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.config_status", MessageID: msg.MessageID, RunnerID: id, Payload: text(map[string]any{"status": "failed", "operation_id": opID, "error": nack.Error, "snapshot": snap})})
		case "runner.runtime":
			var p struct {
				CPUPercent    *float64 `json:"cpu_percent"`
				MemoryPercent *float64 `json:"memory_percent"`
			}
			if json.Unmarshal(msg.Payload, &p) == nil && p.CPUPercent != nil && p.MemoryPercent != nil {
				_ = s.Store.Heartbeat(r.Context(), id, uuid.Nil, *p.CPUPercent, *p.MemoryPercent)
			}
		case "runner.ready":
			if configSyncEnabled && !configSynced {
				_ = s.reply(id, errorMessage(msg.MessageID, "snapshot acknowledgement required"))
				continue
			}
			s.setWaiting(id, out, false)
			assignment, err := s.Store.Lease(r.Context(), id)
			if errors.Is(err, store.ErrNoJob) {
				s.setWaiting(id, out, true)
				_ = s.reply(id, Envelope{Protocol: ProtocolVersion, Type: "runner.idle", MessageID: msg.MessageID})
				continue
			}
			if err != nil {
				_ = s.reply(id, errorMessage(msg.MessageID, err.Error()))
				continue
			}
			_ = s.sendAssignment(id, msg.MessageID, assignment)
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
