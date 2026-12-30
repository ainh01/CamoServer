package runnerhub

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"camoucat.local/server/internal/domain"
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
