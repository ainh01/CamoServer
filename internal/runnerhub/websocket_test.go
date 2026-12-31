package runnerhub

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"camoucat.local/server/internal/domain"
	"camoucat.local/server/internal/phase3"
	"camoucat.local/server/internal/store"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

type dispatcherStore struct {
	mu          sync.Mutex
	assignments []store.Assignment
}

func (s *dispatcherStore) add(assignment store.Assignment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.assignments = append(s.assignments, assignment)
}

func (s *dispatcherStore) remaining() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.assignments)
}

func (s *dispatcherStore) RunnerHello(context.Context, uuid.UUID, string, string, string, int, []string) error {
	return nil
}

func (s *dispatcherStore) Lease(context.Context, uuid.UUID) (store.Assignment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.assignments) == 0 {
		return store.Assignment{}, store.ErrNoJob
	}
	assignment := s.assignments[0]
	s.assignments = s.assignments[1:]
	return assignment, nil
}

func (s *dispatcherStore) Heartbeat(context.Context, uuid.UUID, uuid.UUID, float64, float64) error {
	return nil
}

func (s *dispatcherStore) StartAttempt(context.Context, uuid.UUID, uuid.UUID) error {
	return nil
}

func (s *dispatcherStore) AddEvent(context.Context, uuid.UUID, uuid.UUID, string, string, string, map[string]any) error {
	return nil
}

func (s *dispatcherStore) CompleteAttempt(context.Context, uuid.UUID, uuid.UUID, map[string]any) error {
	return nil
}

func (s *dispatcherStore) RunnerDisconnected(context.Context, uuid.UUID) {}

type configSyncStore struct {
	dispatcherStore
	snapshot phase3.RunnerSnapshot
}

func (s *configSyncStore) RunnerSnapshot(context.Context, uuid.UUID) (phase3.RunnerSnapshot, error) {
	return s.snapshot, nil
}

func (s *configSyncStore) SubmitRunnerConfig(_ context.Context, id uuid.UUID, baseRevision int64, name, state string, workers int, proxies []string, origin string) (phase3.RunnerConfigOperation, phase3.RunnerSnapshot, error) {
	op := phase3.RunnerConfigOperation{ID: uuid.New(), RunnerID: id, BaseRevision: baseRevision, Origin: origin, Status: "pending", Config: phase3.RunnerConfigValues{Name: name, State: state, WorkerLimit: workers, Proxies: proxies}}
	snapshot := s.snapshot
	snapshot.Sync = phase3.RunnerSync{Status: "pending", OperationID: &op.ID}
	return op, snapshot, nil
}

func (s *configSyncStore) ConfirmRunnerConfig(context.Context, uuid.UUID, uuid.UUID, string, int) (phase3.RunnerSnapshot, error) {
	return s.snapshot, nil
}

func (s *configSyncStore) FailRunnerConfig(context.Context, uuid.UUID, uuid.UUID, string) (phase3.RunnerSnapshot, error) {
	return s.snapshot, nil
}

func TestConfigUpdateWithCurrentRevisionAcknowledgesSnapshot(t *testing.T) {
	runnerID := uuid.New()
	backend := &configSyncStore{snapshot: phase3.RunnerSnapshot{RunnerID: runnerID, ConfigRevision: 1, Config: phase3.RunnerConfigValues{Name: "runner", State: "ready", WorkerLimit: 2, Proxies: []string{}}}}
	hub := New()
	service := NewService(backend, hub)
	server := httptest.NewServer(service)
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "?runner_id=" + runnerID.String()
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(Envelope{Protocol: ProtocolVersion, Type: "runner.hello", MessageID: "hello", Payload: text(map[string]any{"name": "runner", "slot_limit": 2, "capabilities": []string{"config_sync"}})}); err != nil {
		t.Fatal(err)
	}
	var welcome Envelope
	if err := conn.ReadJSON(&welcome); err != nil {
		t.Fatal(err)
	}
	if welcome.Type != "runner.welcome" {
		t.Fatalf("expected runner.welcome, got %#v", welcome)
	}
	if err := conn.WriteJSON(Envelope{Protocol: ProtocolVersion, Type: "runner.ready", MessageID: "early-ready"}); err != nil {
		t.Fatal(err)
	}
	var earlyIdle Envelope
	if err := conn.ReadJSON(&earlyIdle); err != nil {
		t.Fatal(err)
	}
	if earlyIdle.Type != "runner.idle" {
		t.Fatalf("runner.ready before snapshot acknowledgement was rejected: %#v payload=%s", earlyIdle, earlyIdle.Payload)
	}
	if err := conn.WriteJSON(Envelope{Protocol: ProtocolVersion, Type: "runner.config.update", MessageID: "update", Payload: text(map[string]any{"base_revision": 1, "origin": "admin", "name": "renamed", "state": "ready", "worker_limit": 3, "proxies": []string{}})}); err != nil {
		t.Fatal(err)
	}
	var status Envelope
	if err := conn.ReadJSON(&status); err != nil {
		t.Fatal(err)
	}
	if status.Type != "runner.config_status" {
		t.Fatalf("expected runner.config_status, got %#v", status)
	}
	var payload struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(status.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Status != "pending" {
		t.Fatalf("current-revision update was rejected: %#v", payload)
	}
	var apply Envelope
	if err := conn.ReadJSON(&apply); err != nil {
		t.Fatal(err)
	}
	if apply.Type != "runner.config.apply" {
		t.Fatalf("expected runner.config.apply, got %#v", apply)
	}
	if err := conn.WriteJSON(Envelope{Protocol: ProtocolVersion, Type: "runner.ready", MessageID: "ready"}); err != nil {
		t.Fatal(err)
	}
	var idle Envelope
	if err := conn.ReadJSON(&idle); err != nil {
		t.Fatal(err)
	}
	if idle.Type != "runner.idle" {
		t.Fatalf("valid config update did not acknowledge the snapshot: %#v payload=%s", idle, idle.Payload)
	}
}

func TestConfigApplyWaitsForSnapshotAcknowledgement(t *testing.T) {
	runnerID := uuid.New()
	backend := &configSyncStore{snapshot: phase3.RunnerSnapshot{RunnerID: runnerID, ConfigRevision: 1, Config: phase3.RunnerConfigValues{Name: "runner", State: "ready", WorkerLimit: 2, Proxies: []string{}}}}
	hub := New()
	service := NewService(backend, hub)
	server := httptest.NewServer(service)
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "?runner_id=" + runnerID.String()
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(Envelope{Protocol: ProtocolVersion, Type: "runner.hello", MessageID: "hello", Payload: text(map[string]any{"name": "runner", "slot_limit": 2, "capabilities": []string{"config_sync"}})}); err != nil {
		t.Fatal(err)
	}
	var welcome Envelope
	if err := conn.ReadJSON(&welcome); err != nil {
		t.Fatal(err)
	}
	if welcome.Type != "runner.welcome" {
		t.Fatalf("expected runner.welcome, got %#v", welcome)
	}
	op := phase3.RunnerConfigOperation{ID: uuid.New(), RunnerID: runnerID, BaseRevision: 1, Config: phase3.RunnerConfigValues{Name: "renamed", State: "ready", WorkerLimit: 3, Proxies: []string{}}}
	if !service.SendConfigApply(op) {
		t.Fatal("connected runner rejected configuration operation")
	}
	var snapshot Envelope
	if err := conn.ReadJSON(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Type != "runner.snapshot" {
		t.Fatalf("apply was sent before snapshot acknowledgement: %#v payload=%s", snapshot, snapshot.Payload)
	}
	if err := conn.WriteJSON(Envelope{Protocol: ProtocolVersion, Type: "runner.snapshot_ack", MessageID: "ack", Payload: text(map[string]any{"runner_id": runnerID, "config_revision": 1})}); err != nil {
		t.Fatal(err)
	}
	var apply Envelope
	if err := conn.ReadJSON(&apply); err != nil {
		t.Fatal(err)
	}
	if apply.Type != "runner.config.apply" {
		t.Fatalf("expected queued runner.config.apply after acknowledgement, got %#v payload=%s", apply, apply.Payload)
	}
	var payload struct {
		OperationID uuid.UUID `json:"operation_id"`
	}
	if err := json.Unmarshal(apply.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.OperationID != op.ID {
		t.Fatalf("queued apply operation = %s, want %s", payload.OperationID, op.ID)
	}
}

func TestDispatcherAssignsNewWorkToIdleRunner(t *testing.T) {
	backend := &dispatcherStore{}
	hub := New()
	service := NewService(backend, hub)
	server := httptest.NewServer(service)
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "?runner_id=" + uuid.NewString()
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(Envelope{Protocol: ProtocolVersion, Type: "runner.ready", MessageID: "initial-ready"}); err != nil {
		t.Fatal(err)
	}
	var idle Envelope
	if err := conn.ReadJSON(&idle); err != nil {
		t.Fatal(err)
	}
	if idle.Type != "runner.idle" {
		t.Fatalf("expected runner.idle, got %#v", idle)
	}

	jobID := uuid.New()
	attemptID := uuid.New()
	backend.add(store.Assignment{Job: domain.Job{ID: jobID, Type: "phase1_phase2_harvest"}, AttemptID: attemptID, Payload: map[string]any{"source": "new-job"}})
	backend.add(store.Assignment{Job: domain.Job{ID: uuid.New(), Type: "phase1_phase2_harvest"}, AttemptID: uuid.New()})
	if err := service.Dispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	var assignment Envelope
	if err := conn.ReadJSON(&assignment); err != nil {
		t.Fatal(err)
	}
	if assignment.Type != "job.assign" || assignment.JobID != jobID || assignment.AttemptID != attemptID {
		t.Fatalf("unexpected proactive assignment: %#v", assignment)
	}
	if assignment.MessageID == "" || assignment.MessageID == "initial-ready" {
		t.Fatalf("proactive assignment has invalid message id %q", assignment.MessageID)
	}
	if backend.remaining() != 1 {
		t.Fatalf("one idle notification must reserve only one job, remaining=%d", backend.remaining())
	}
	if err := service.Dispatch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if backend.remaining() != 1 {
		t.Fatal("dispatcher assigned another job without a new runner.ready")
	}
}

func TestRunDispatcherWakesIdleRunner(t *testing.T) {
	backend := &dispatcherStore{}
	hub := New()
	service := NewService(backend, hub)
	server := httptest.NewServer(service)
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "?runner_id=" + uuid.NewString()
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(Envelope{Protocol: ProtocolVersion, Type: "runner.ready", MessageID: "ready"}); err != nil {
		t.Fatal(err)
	}
	var idle Envelope
	if err := conn.ReadJSON(&idle); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go service.RunDispatcher(ctx, time.Millisecond)
	jobID := uuid.New()
	backend.add(store.Assignment{Job: domain.Job{ID: jobID, Type: "phase1_phase2_harvest"}, AttemptID: uuid.New()})
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var assignment Envelope
	if err := conn.ReadJSON(&assignment); err != nil {
		t.Fatal(err)
	}
	if assignment.Type != "job.assign" || assignment.JobID != jobID {
		t.Fatalf("dispatcher did not wake idle runner: %#v", assignment)
	}
}
