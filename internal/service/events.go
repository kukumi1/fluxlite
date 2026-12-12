package service

import (
	"sync"

	"github.com/kukumi1/fluxlite/internal/model"
)

// liveEvents tells the open pages what changed, so they show an agent's
// reading or a new audit record when it arrives rather than at their next
// poll. Publishers never wait: a subscriber accumulates changes until its
// page takes them, and a later reading for a node replaces an untaken one.
type liveEvents struct {
	mu   sync.Mutex
	subs map[*EventSubscription]struct{}
}

func newLiveEvents() *liveEvents {
	return &liveEvents{subs: map[*EventSubscription]struct{}{}}
}

// LiveBatch is what changed since a subscriber last took its changes.
type LiveBatch struct {
	// Metrics holds the newest agent reading of each node that reported.
	Metrics map[int64]*model.NodeMetrics
	// Audit is set when the traffic audit list gained or updated records.
	Audit bool
	// Online is set when an address came online or went, or a route's
	// entry became visible or stopped being.
	Online bool
}

// EventSubscription is one open page's feed.
type EventSubscription struct {
	hub   *liveEvents
	ready chan struct{}

	mu      sync.Mutex
	pending LiveBatch
}

// SubscribeEvents opens a feed. The caller must Close it.
func (s *Service) SubscribeEvents() *EventSubscription {
	sub := &EventSubscription{hub: s.events, ready: make(chan struct{}, 1)}
	s.events.mu.Lock()
	s.events.subs[sub] = struct{}{}
	s.events.mu.Unlock()
	return sub
}

// Ready is signalled whenever changes are waiting to be taken.
func (e *EventSubscription) Ready() <-chan struct{} { return e.ready }

// Take returns the waiting changes and clears them.
func (e *EventSubscription) Take() LiveBatch {
	e.mu.Lock()
	defer e.mu.Unlock()
	batch := e.pending
	e.pending = LiveBatch{}
	return batch
}

// Close stops the feed.
func (e *EventSubscription) Close() {
	e.hub.mu.Lock()
	delete(e.hub.subs, e)
	e.hub.mu.Unlock()
}

// publish is a no-op on a nil hub: a Service assembled without one, as tests
// do, simply has no page listening.
func (h *liveEvents) publish(add func(*LiveBatch)) {
	if h == nil {
		return
	}
	h.mu.Lock()
	subs := make([]*EventSubscription, 0, len(h.subs))
	for sub := range h.subs {
		subs = append(subs, sub)
	}
	h.mu.Unlock()
	for _, sub := range subs {
		sub.mu.Lock()
		add(&sub.pending)
		sub.mu.Unlock()
		select {
		case sub.ready <- struct{}{}:
		default:
		}
	}
}

func (h *liveEvents) publishMetrics(m *model.NodeMetrics) {
	h.publish(func(b *LiveBatch) {
		if b.Metrics == nil {
			b.Metrics = map[int64]*model.NodeMetrics{}
		}
		b.Metrics[m.NodeID] = m
	})
}

func (h *liveEvents) publishAudit() {
	h.publish(func(b *LiveBatch) { b.Audit = true })
}

func (h *liveEvents) publishOnline() {
	h.publish(func(b *LiveBatch) { b.Online = true })
}
