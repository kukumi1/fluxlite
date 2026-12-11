// Package agenthub holds the panel's end of the agents' connections: who is
// connected, the keepalive that notices when they stop being, and the
// request/response matching for commands sent to them.
package agenthub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kukumi1/fluxlite/internal/agentproto"
	"github.com/kukumi1/fluxlite/internal/model"
)

// ErrUnknownAgent rejects a connection whose token belongs to no installed
// agent.
var ErrUnknownAgent = errors.New("unknown agent token")

// ErrOffline means the node's agent is not connected.
var ErrOffline = errors.New("agent not connected")

// helloTimeout bounds how long a fresh connection may stay silent.
const helloTimeout = 10 * time.Second

// readLimit caps one message from an agent. A metrics frame is under 1 KB;
// an audit result carries the sing-box configs and the log text read in one
// round, each capped by the request.
const readLimit = 16 << 20

// Backend is what the hub needs from the rest of the panel.
type Backend interface {
	// AgentNode resolves a connection's token to its node, or returns
	// ErrUnknownAgent.
	AgentNode(ctx context.Context, token string) (int64, error)
	// AgentConnected is called once a node's agent has said hello and is
	// reachable through Send.
	AgentConnected(nodeID int64, hello agentproto.Hello)
	// AgentMetrics receives a pushed reading.
	AgentMetrics(nodeID int64, m *model.NodeMetrics)
}

// Session describes a live connection.
type Session struct {
	Hello       agentproto.Hello
	ConnectedAt time.Time
}

// Hub accepts agent connections and keeps at most one per node.
type Hub struct {
	backend Backend
	welcome agentproto.Welcome
	log     *slog.Logger

	pingInterval time.Duration
	pingTimeout  time.Duration

	mu       sync.Mutex
	sessions map[int64]*session
	seq      atomic.Uint64
}

type session struct {
	nodeID int64
	conn   *websocket.Conn
	info   Session
	done   chan struct{}

	mu      sync.Mutex
	pending map[string]chan agentproto.Result
}

// New returns a hub announcing panelVersion to agents.
func New(backend Backend, panelVersion string, log *slog.Logger) *Hub {
	if log == nil {
		log = slog.Default()
	}
	return &Hub{
		backend: backend,
		welcome: agentproto.Welcome{
			PanelVersion:   panelVersion,
			ReportInterval: int(agentproto.DefaultReportInterval / time.Second),
		},
		log:          log,
		pingInterval: agentproto.PingInterval,
		pingTimeout:  agentproto.PingTimeout,
		sessions:     map[int64]*session{},
	}
}

// ServeHTTP authenticates an agent, upgrades the connection and serves it
// until either side goes away.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || strings.TrimSpace(token) == "" {
		http.Error(w, "missing agent token", http.StatusUnauthorized)
		return
	}
	nodeID, err := h.backend.AgentNode(r.Context(), strings.TrimSpace(token))
	if errors.Is(err, ErrUnknownAgent) {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if err != nil {
		h.log.Error("resolve agent token", "error", err)
		http.Error(w, "could not check agent token", http.StatusInternalServerError)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		h.log.Warn("agent upgrade failed", "node", nodeID, "error", err)
		return
	}
	conn.SetReadLimit(readLimit)
	defer conn.CloseNow()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	hello, err := h.handshake(ctx, conn)
	if err != nil {
		h.log.Warn("agent handshake failed", "node", nodeID, "error", err)
		_ = conn.Close(websocket.StatusPolicyViolation, "handshake failed")
		return
	}

	s := &session{
		nodeID:  nodeID,
		conn:    conn,
		info:    Session{Hello: hello, ConnectedAt: time.Now().UTC()},
		done:    make(chan struct{}),
		pending: map[string]chan agentproto.Result{},
	}
	h.register(s)
	defer h.unregister(s)
	h.log.Info("agent connected", "node", nodeID, "version", hello.Version, "arch", hello.Arch)
	h.backend.AgentConnected(nodeID, hello)

	go h.keepalive(ctx, cancel, s)
	err = h.readLoop(ctx, s)
	h.log.Info("agent disconnected", "node", nodeID, "reason", err)
}

func (h *Hub) handshake(ctx context.Context, conn *websocket.Conn) (agentproto.Hello, error) {
	hctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	var msg agentproto.Message
	if err := wsjson.Read(hctx, conn, &msg); err != nil {
		return agentproto.Hello{}, fmt.Errorf("read hello: %w", err)
	}
	if msg.Type != agentproto.TypeHello || msg.Hello == nil {
		return agentproto.Hello{}, fmt.Errorf("first message was %q, not hello", msg.Type)
	}
	welcome := h.welcome
	if err := write(ctx, conn, agentproto.Message{Type: agentproto.TypeWelcome, Welcome: &welcome}); err != nil {
		return agentproto.Hello{}, fmt.Errorf("send welcome: %w", err)
	}
	return *msg.Hello, nil
}

// register makes s the node's session. An older one is closed: after a
// reboot or a network change the old connection often has not timed out yet,
// and it must not keep receiving commands meant for the new one.
func (h *Hub) register(s *session) {
	h.mu.Lock()
	old := h.sessions[s.nodeID]
	h.sessions[s.nodeID] = s
	h.mu.Unlock()
	if old != nil {
		closeAsync(old.conn, websocket.StatusPolicyViolation, "replaced by a newer connection")
	}
}

func (h *Hub) unregister(s *session) {
	h.mu.Lock()
	if h.sessions[s.nodeID] == s {
		delete(h.sessions, s.nodeID)
	}
	h.mu.Unlock()
	close(s.done)
}

// keepalive pings the agent and drops the connection when a ping goes
// unanswered: a half-open connection otherwise looks alive to a reader
// forever.
func (h *Hub) keepalive(ctx context.Context, cancel context.CancelFunc, s *session) {
	ticker := time.NewTicker(h.pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pctx, pcancel := context.WithTimeout(ctx, h.pingTimeout)
			err := s.conn.Ping(pctx)
			pcancel()
			if err != nil {
				// A connection closed by its other half — the agent leaving
				// to upgrade, or a replacement — can race a ping; that is
				// not an agent that stopped answering.
				if ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
					h.log.Warn("agent stopped answering pings", "node", s.nodeID, "error", err)
				}
				_ = s.conn.CloseNow()
				cancel()
				return
			}
		}
	}
}

func (h *Hub) readLoop(ctx context.Context, s *session) error {
	for {
		var msg agentproto.Message
		if err := wsjson.Read(ctx, s.conn, &msg); err != nil {
			return err
		}
		switch msg.Type {
		case agentproto.TypeMetrics:
			if msg.Metrics != nil {
				h.backend.AgentMetrics(s.nodeID, msg.Metrics)
			}
		case agentproto.TypeResult:
			if msg.Result != nil {
				s.deliver(*msg.Result)
			}
		default:
			// A newer agent may say things this panel does not know yet.
			h.log.Debug("ignoring agent message", "node", s.nodeID, "type", msg.Type)
		}
	}
}

func (s *session) deliver(res agentproto.Result) {
	s.mu.Lock()
	ch, ok := s.pending[res.ID]
	delete(s.pending, res.ID)
	s.mu.Unlock()
	if ok {
		ch <- res
	}
}

// Session returns the node's live connection, if any.
func (h *Hub) Session(nodeID int64) (Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[nodeID]
	if !ok {
		return Session{}, false
	}
	return s.info, true
}

// Send delivers a command and waits for the agent's answer.
func (h *Hub) Send(ctx context.Context, nodeID int64, cmd agentproto.Command) (agentproto.Result, error) {
	h.mu.Lock()
	s, ok := h.sessions[nodeID]
	h.mu.Unlock()
	if !ok {
		return agentproto.Result{}, ErrOffline
	}

	cmd.ID = strconv.FormatUint(h.seq.Add(1), 10)
	ch := make(chan agentproto.Result, 1)
	s.mu.Lock()
	s.pending[cmd.ID] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, cmd.ID)
		s.mu.Unlock()
	}()

	if err := write(ctx, s.conn, agentproto.Message{Type: agentproto.TypeCommand, Command: &cmd}); err != nil {
		return agentproto.Result{}, fmt.Errorf("send %s: %w", cmd.Name, err)
	}
	select {
	case res := <-ch:
		return res, nil
	case <-s.done:
		return agentproto.Result{}, fmt.Errorf("%s: %w", cmd.Name, ErrOffline)
	case <-ctx.Done():
		return agentproto.Result{}, ctx.Err()
	}
}

// Disconnect drops the node's connection, used when its agent is removed.
func (h *Hub) Disconnect(nodeID int64) {
	h.mu.Lock()
	s, ok := h.sessions[nodeID]
	h.mu.Unlock()
	if ok {
		closeAsync(s.conn, websocket.StatusNormalClosure, "agent removed")
	}
}

// closeAsync closes with a reason without waiting for the peer: the close
// handshake waits up to five seconds for an answer that a dead or replaced
// connection never sends.
func closeAsync(conn *websocket.Conn, code websocket.StatusCode, reason string) {
	go func() { _ = conn.Close(code, reason) }()
}

func write(ctx context.Context, conn *websocket.Conn, msg agentproto.Message) error {
	wctx, cancel := context.WithTimeout(ctx, agentproto.WriteTimeout)
	defer cancel()
	return wsjson.Write(wctx, conn, msg)
}
