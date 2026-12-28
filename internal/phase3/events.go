package phase3

import (
	"sync"

	"github.com/google/uuid"
)

// RunnerEvent is a post-commit notification for the Phase 3 event stream.
type RunnerEvent struct {
	Seq      uint64
	RunnerID uuid.UUID
	Kind     string
}

type eventBroker struct {
	mu     sync.Mutex
	seq    uint64
	subs   map[chan RunnerEvent]struct{}
	closed bool
}

func newEventBroker() *eventBroker {
	return &eventBroker{subs: make(map[chan RunnerEvent]struct{})}
}

func (b *eventBroker) publish(id uuid.UUID, kind string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.seq++
	ev := RunnerEvent{Seq: b.seq, RunnerID: id, Kind: kind}
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	b.mu.Unlock()
}

func (b *eventBroker) currentSeq() uint64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

func (b *eventBroker) subscribe() (<-chan RunnerEvent, func()) {
	ch := make(chan RunnerEvent, 64)
	if b == nil {
		return nil, func() {}
	}
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

func (s *Store) publish(id uuid.UUID, kind string) {
	if s != nil && s.events != nil {
		s.events.publish(id, kind)
	}
}

// SubscribeEvents registers a listener for post-commit runner changes.
func (s *Store) SubscribeEvents() (<-chan RunnerEvent, func()) {
	if s.events == nil {
		ch := make(chan RunnerEvent)
		return ch, func() {}
	}
	return s.events.subscribe()
}

// CurrentEventSeq returns the latest published event sequence.
func (s *Store) CurrentEventSeq() uint64 {
	return s.events.currentSeq()
}
