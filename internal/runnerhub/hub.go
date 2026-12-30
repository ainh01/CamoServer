package runnerhub

import (
	"sort"
	"sync"

	"github.com/google/uuid"
)

type Hub struct {
	mu          sync.Mutex
	connections map[uuid.UUID]chan []byte
}

func New() *Hub { return &Hub{connections: map[uuid.UUID]chan []byte{}} }
func (h *Hub) Add(id uuid.UUID, ch chan []byte) bool {
	h.mu.Lock()
	previous := h.connections[id]
	h.connections[id] = ch
	h.mu.Unlock()
	if previous != nil {
		close(previous)
		return true
	}
	return false
}
func (h *Hub) Remove(id uuid.UUID, ch chan []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.connections[id] != ch {
		return false
	}
	delete(h.connections, id)
	return true
}
func (h *Hub) Send(id uuid.UUID, data []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := h.connections[id]
	if ch == nil {
		return false
	}
	select {
	case ch <- data:
		return true
	default:
		return false
	}
}

func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, ch := range h.connections {
		delete(h.connections, id)
		close(ch)
	}
}
func (h *Hub) Online(id uuid.UUID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.connections[id] != nil
}

func (h *Hub) IDs() []uuid.UUID {
	h.mu.Lock()
	ids := make([]uuid.UUID, 0, len(h.connections))
	for id := range h.connections {
		ids = append(ids, id)
	}
	h.mu.Unlock()
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	return ids
}
