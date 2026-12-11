package service

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/kukumi1/fluxlite/internal/agentbin"
	"github.com/kukumi1/fluxlite/internal/agenthub"
	"github.com/kukumi1/fluxlite/internal/agentproto"
	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/sshx"
	"github.com/kukumi1/fluxlite/internal/store"
)

// agentFreshness is how recent an agent's last report must be for the SSH
// sampler to leave its reading alone. A few missed reports, not one, mark the
// agent as gone and hand the node back to SSH sampling.
const agentFreshness = 15 * time.Second

// agentConnectWait bounds how long an install waits for the agent to connect,
// which is the only proof that the node can reach the panel.
const agentConnectWait = 10 * time.Second

const (
	// agentUpgradeTimeout covers the download and the answer to the command.
	agentUpgradeTimeout = 3 * time.Minute
	// agentReturnWait is how long an upgraded agent has to come back.
	agentReturnWait = 30 * time.Second
	// agentUpgradeConcurrency limits how many agents restart at once.
	agentUpgradeConcurrency = 3
)

// ErrAgentsDisabled means this panel was started without agent support.
var ErrAgentsDisabled = errors.New("agent support is not enabled on this panel")

// agentState tracks upgrades. Upgrades are attempted once per node and
// panel version; a failure is shown and left for the operator to resolve by
// reinstalling, rather than retried on every reconnect.
type agentState struct {
	hub      *agenthub.Hub
	version  string
	slots    chan struct{}
	readings *agentReadings

	mu       sync.Mutex
	attempts map[int64]*agentUpgrade
}

type agentUpgrade struct {
	target string
	err    string
}

// EnableAgents starts accepting agent connections. version is the panel's,
// which every agent is kept at.
func (s *Service) EnableAgents(version string) {
	s.agents = &agentState{
		version:  version,
		slots:    make(chan struct{}, agentUpgradeConcurrency),
		attempts: map[int64]*agentUpgrade{},
		readings: newAgentReadings(),
	}
	s.agents.hub = agenthub.New(agentBackend{s}, version, s.log)
	if s.verifier != nil {
		s.verifier.UseAgents(s.agentTCPProbe)
	}
}

// agentProbeWait bounds a probe through an agent: the agent tries each
// resolved address for the probe's timeout, and a name rarely has more than
// a couple.
const agentProbeWait = 10 * time.Second

// agentTCPProbe times a connect from the node through its agent. An error
// means the agent could not answer, and the verifier probes over SSH.
func (s *Service) agentTCPProbe(ctx context.Context, nodeID int64, host string, port int, timeout time.Duration) (bool, int, error) {
	ctx, cancel := context.WithTimeout(ctx, agentProbeWait)
	defer cancel()
	res, err := s.agents.hub.Send(ctx, nodeID, agentproto.Command{
		Name:  agentproto.CommandProbe,
		Probe: &agentproto.ProbeRequest{Host: host, Port: port, TimeoutMS: int(timeout / time.Millisecond)},
	})
	if err != nil {
		return false, 0, err
	}
	if !res.OK || res.Probe == nil {
		return false, 0, fmt.Errorf("agent answered: %s", cmp.Or(res.Error, "no probe result"))
	}
	return res.Probe.OK, res.Probe.LatencyMS, nil
}

// ServeAgent handles an agent's connection.
func (s *Service) ServeAgent(w http.ResponseWriter, r *http.Request) {
	if s.agents == nil {
		http.Error(w, ErrAgentsDisabled.Error(), http.StatusServiceUnavailable)
		return
	}
	s.agents.hub.ServeHTTP(w, r)
}

// AgentBinaryForToken returns the agent build for an installed agent to
// upgrade to.
func (s *Service) AgentBinaryForToken(ctx context.Context, token, arch string) ([]byte, error) {
	if _, err := s.agentNode(ctx, token); err != nil {
		return nil, err
	}
	return agentbin.Binary(arch)
}

// agentBackend adapts Service to the hub without putting the hub's callbacks
// on Service's public surface.
type agentBackend struct{ s *Service }

func (b agentBackend) AgentNode(ctx context.Context, token string) (int64, error) {
	return b.s.agentNode(ctx, token)
}

func (b agentBackend) AgentConnected(nodeID int64, hello agentproto.Hello) {
	b.s.agentConnected(nodeID, hello)
}

func (b agentBackend) AgentMetrics(nodeID int64, m *model.NodeMetrics) {
	b.s.agentMetrics(nodeID, m)
}

func (s *Service) agentNode(ctx context.Context, token string) (int64, error) {
	if token == "" {
		return 0, agenthub.ErrUnknownAgent
	}
	id, err := s.store.NodeIDForAgentToken(ctx, hashAgentToken(token))
	if errors.Is(err, store.ErrNotFound) {
		return 0, agenthub.ErrUnknownAgent
	}
	return id, err
}

// agentMetrics keeps a pushed reading as the node's live one; the database
// gets it on the next flush. The agent's values are checked like any other
// input, and the panel's clock dates them: a node with a wrong clock must not
// look fresh forever, or stale at once.
func (s *Service) agentMetrics(nodeID int64, m *model.NodeMetrics) {
	m.Normalize()
	m.NodeID = nodeID
	m.Source = model.MetricsAgent
	m.CollectedAt = time.Now().UTC()
	s.agents.readings.put(m)
	s.events.publishMetrics(m)
}

func (s *Service) agentConnected(nodeID int64, hello agentproto.Hello) {
	a := s.agents
	a.mu.Lock()
	defer a.mu.Unlock()
	if hello.Version == a.version {
		delete(a.attempts, nodeID)
		return
	}
	// A development build has no version to converge on.
	if a.version == "dev" {
		return
	}
	if prev, ok := a.attempts[nodeID]; ok && prev.target == a.version {
		return
	}
	a.attempts[nodeID] = &agentUpgrade{target: a.version}
	go s.upgradeAgent(nodeID, hello.Arch)
}

func (s *Service) upgradeAgent(nodeID int64, arch string) {
	a := s.agents
	a.slots <- struct{}{}
	defer func() { <-a.slots }()

	err := s.runAgentUpgrade(nodeID, arch)
	if err != nil {
		s.log.Warn("agent upgrade failed", "node", nodeID, "error", err)
	} else {
		s.log.Info("agent upgraded", "node", nodeID, "version", a.version)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if at, ok := a.attempts[nodeID]; ok && at.target == a.version && err != nil {
		at.err = err.Error()
	}
}

func (s *Service) runAgentUpgrade(nodeID int64, arch string) error {
	a := s.agents
	build, err := agentbin.Binary(arch)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentUpgradeTimeout)
	defer cancel()
	res, err := a.hub.Send(ctx, nodeID, agentproto.Command{
		Name:    agentproto.CommandUpgrade,
		Upgrade: &agentproto.Upgrade{Version: a.version, SHA256: agentbin.Digest(build)},
	})
	if err != nil {
		return err
	}
	if !res.OK {
		return fmt.Errorf("agent refused the upgrade: %s", res.Error)
	}
	if !s.awaitAgent(ctx, nodeID, time.Now(), agentReturnWait, a.version) {
		return fmt.Errorf("agent did not reconnect as %s within %s", a.version, agentReturnWait)
	}
	return nil
}

// awaitAgent waits for a connection opened after since, optionally of a
// given version.
func (s *Service) awaitAgent(ctx context.Context, nodeID int64, since time.Time, wait time.Duration, version string) bool {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for {
		if sess, ok := s.agents.hub.Session(nodeID); ok && !sess.ConnectedAt.Before(since) &&
			(version == "" || sess.Hello.Version == version) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-tick.C:
		}
	}
}

// AgentInstallResult tells the operator whether the agent has connected.
type AgentInstallResult struct {
	Connected bool   `json:"connected"`
	PanelURL  string `json:"panel_url"`
	// Insecure means the agent talks to the panel over plain HTTP, where its
	// token can be read off the wire.
	Insecure bool `json:"insecure"`
}

// InstallAgent puts the agent on a node over SSH and waits briefly for it to
// connect. panelURL is the panel address as the operator's browser saw it,
// which the node must be able to reach.
func (s *Service) InstallAgent(ctx context.Context, panelURL string, id int64) (*AgentInstallResult, error) {
	if s.agents == nil {
		return nil, ErrAgentsDisabled
	}
	node, err := s.store.NodeByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !node.InitSystem.Valid() || node.Arch == "" {
		return nil, ErrProbeFirst
	}
	build, err := agentbin.Binary(node.Arch)
	if err != nil {
		return nil, err
	}
	unitPath, unit, start, err := agentUnit(node.InitSystem)
	if err != nil {
		return nil, err
	}
	token, err := newAgentToken()
	if err != nil {
		return nil, err
	}
	panelURL = strings.TrimRight(panelURL, "/")
	settings, err := json.Marshal(map[string]string{"panel_url": panelURL, "token": token})
	if err != nil {
		return nil, err
	}

	// The token is recorded before the agent starts so its first connection
	// is accepted; a failed install leaves a row that the next install
	// replaces and that removal clears.
	if err := s.store.PutNodeAgent(ctx, node.ID, hashAgentToken(token)); err != nil {
		return nil, err
	}
	s.agents.forgetUpgrade(node.ID)
	client, err := s.pool.Get(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", node.Name, err)
	}
	started := time.Now()
	for _, f := range []struct {
		path    string
		content []byte
		mode    string
	}{
		{agentBinaryPath, build, "755"},
		{agentConfigPath, settings, "600"},
		{unitPath, []byte(unit), "755"},
	} {
		if err := sshx.WriteFile(ctx, client.Client, f.path, f.content, f.mode); err != nil {
			return nil, fmt.Errorf("write %s on %s: %w", f.path, node.Name, err)
		}
	}
	if _, err := sshx.RunCheck(ctx, client.Client, start); err != nil {
		return nil, fmt.Errorf("start agent on %s: %w", node.Name, err)
	}

	return &AgentInstallResult{
		Connected: s.awaitAgent(ctx, node.ID, started, agentConnectWait, ""),
		PanelURL:  panelURL,
		Insecure:  strings.HasPrefix(panelURL, "http://"),
	}, nil
}

func (a *agentState) forgetUpgrade(nodeID int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.attempts, nodeID)
}

// RemoveAgent stops and deletes the agent on a node, then forgets its token.
// The record goes only after the machine confirms, so a node that cannot be
// reached keeps showing an agent the operator still has to deal with.
func (s *Service) RemoveAgent(ctx context.Context, id int64) error {
	node, err := s.store.NodeByID(ctx, id)
	if err != nil {
		return err
	}
	if err := s.removeAgentFromNode(ctx, node); err != nil {
		return err
	}
	if err := s.store.DeleteNodeAgent(ctx, node.ID); err != nil {
		return err
	}
	s.dropAgent(node.ID)
	return nil
}

func (s *Service) dropAgent(nodeID int64) {
	if s.agents == nil {
		return
	}
	s.agents.forgetUpgrade(nodeID)
	s.agents.readings.forget(nodeID)
	s.agents.hub.Disconnect(nodeID)
}

func (s *Service) removeAgentFromNode(ctx context.Context, node *model.Node) error {
	cmd, err := agentRemoval(node.InitSystem)
	if err != nil {
		return err
	}
	client, err := s.pool.Get(ctx, node)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", node.Name, err)
	}
	if _, err := sshx.RunCheck(ctx, client.Client, cmd); err != nil {
		return fmt.Errorf("remove agent on %s: %w", node.Name, err)
	}
	return nil
}

// NodeAgents returns every installed agent keyed by node id, with its live
// connection state.
func (s *Service) NodeAgents(ctx context.Context) (map[int64]*model.NodeAgent, error) {
	agents, err := s.store.ListNodeAgents(ctx)
	if err != nil || s.agents == nil {
		return agents, err
	}
	s.agents.mu.Lock()
	defer s.agents.mu.Unlock()
	for id, a := range agents {
		if m := s.agents.readings.get(id); m != nil && (a.LastReportAt == nil || m.CollectedAt.After(*a.LastReportAt)) {
			at := m.CollectedAt
			a.LastReportAt = &at
		}
		if sess, ok := s.agents.hub.Session(id); ok {
			a.Online, a.Version = true, sess.Hello.Version
		}
		if at, ok := s.agents.attempts[id]; ok && at.target == s.agents.version {
			a.UpgradeError = at.err
		}
	}
	return agents, nil
}

// agentReporting reports whether a node's agent has pushed recently enough
// that an SSH reading would only replace a fresher one with an older one.
func (s *Service) agentReporting(nodeID int64) bool {
	if s.agents == nil {
		return false
	}
	m := s.agents.readings.get(nodeID)
	return m != nil && time.Since(m.CollectedAt) < agentFreshness
}

func newAgentToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate agent token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func hashAgentToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
