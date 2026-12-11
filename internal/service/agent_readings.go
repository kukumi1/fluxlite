package service

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/kukumi1/fluxlite/internal/model"
)

// AgentFlushInterval is how often agents' readings are written to the
// database. Pages read the live readings from memory; the database copy only
// has to survive a restart, so writing every few seconds bought nothing but
// a commit per agent per report.
const AgentFlushInterval = time.Minute

// agentReadings holds each agent's latest reading. A reading is replaced,
// never modified, so a pointer handed out stays valid as it was.
type agentReadings struct {
	mu     sync.Mutex
	latest map[int64]*model.NodeMetrics
	// dirty marks readings not yet written to the database.
	dirty map[int64]bool
}

func newAgentReadings() *agentReadings {
	return &agentReadings{latest: map[int64]*model.NodeMetrics{}, dirty: map[int64]bool{}}
}

func (r *agentReadings) put(m *model.NodeMetrics) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.latest[m.NodeID] = m
	r.dirty[m.NodeID] = true
}

func (r *agentReadings) get(nodeID int64) *model.NodeMetrics {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.latest[nodeID]
}

func (r *agentReadings) all() map[int64]*model.NodeMetrics {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.latest)
}

func (r *agentReadings) forget(nodeID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.latest, nodeID)
	delete(r.dirty, nodeID)
}

// takeDirty returns the readings to write and clears their marks.
func (r *agentReadings) takeDirty() []*model.NodeMetrics {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*model.NodeMetrics, 0, len(r.dirty))
	for id := range r.dirty {
		out = append(out, r.latest[id])
	}
	clear(r.dirty)
	return out
}

// settle records the outcome of writing taken. A reading replaced since it
// was taken stays marked by its replacement; one that failed to write is
// marked again; one whose agent is gone is dropped.
func (r *agentReadings) settle(taken []*model.NodeMetrics, failed bool, gone []int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range gone {
		if m := r.latest[id]; m != nil && !r.dirty[id] {
			delete(r.latest, id)
		}
	}
	if !failed {
		return
	}
	for _, m := range taken {
		if r.latest[m.NodeID] == m {
			r.dirty[m.NodeID] = true
		}
	}
}

// FlushAgentReadings writes the readings agents pushed since the last flush.
func (s *Service) FlushAgentReadings(ctx context.Context) error {
	if s.agents == nil {
		return nil
	}
	r := s.agents.readings
	taken := r.takeDirty()
	if len(taken) == 0 {
		return nil
	}
	gone, err := s.store.RecordAgentReports(ctx, taken)
	r.settle(taken, err != nil, gone)
	if err != nil {
		return fmt.Errorf("store agent readings: %w", err)
	}
	return nil
}

// withAgentReadings lays the agents' live readings over the stored ones. The
// newer reading wins, so an SSH sample taken after an agent went quiet
// replaces the agent's last word.
func (s *Service) withAgentReadings(stored map[int64]*model.NodeMetrics) map[int64]*model.NodeMetrics {
	if s.agents == nil {
		return stored
	}
	for id, m := range s.agents.readings.all() {
		if cur := stored[id]; cur == nil || m.CollectedAt.After(cur.CollectedAt) {
			stored[id] = m
		}
	}
	return stored
}
