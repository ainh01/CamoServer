package runnerhub

import (
	"testing"

	"github.com/google/uuid"
)

func TestHubReplacementAndClose(t *testing.T) {
	hub := New()
	id := uuid.New()
	first := make(chan []byte, 1)
	second := make(chan []byte, 1)
	if hub.Add(id, first) {
		t.Fatal("first connection was reported as a replacement")
	}
	if !hub.Add(id, second) {
		t.Fatal("replacement connection was not reported")
	}
	if _, ok := <-first; ok {
		t.Fatal("replaced connection queue remained open")
	}
	if hub.Remove(id, first) {
		t.Fatal("old connection removed its replacement")
	}
	if !hub.Online(id) || !hub.Send(id, []byte("job")) {
		t.Fatal("replacement connection is not registered")
	}
	if string(<-second) != "job" {
		t.Fatal("wrong outbound payload")
	}
	hub.Close()
	if hub.Online(id) || hub.Send(id, []byte("late")) {
		t.Fatal("closed hub accepted a send")
	}
	if _, ok := <-second; ok {
		t.Fatal("connection queue remained open after shutdown")
	}
}
