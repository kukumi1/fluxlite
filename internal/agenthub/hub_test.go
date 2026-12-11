package agenthub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kukumi1/fluxlite/internal/agentproto"
	"github.com/kukumi1/fluxlite/internal/model"
)

type fakeBackend struct {
	mu        sync.Mutex
	connected []agentproto.Hello
	metrics   []float64
}

func (b *fakeBackend) AgentNode(_ context.Context, token string) (int64, error) {
	if token == "good" {
		return 7, nil
	}
	return 0, ErrUnknownAgent
}

func (b *fakeBackend) AgentConnected(_ int64, hello agentproto.Hello) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.connected = append(b.connected, hello)
}

func (b *fakeBackend) AgentMetrics(_ int64, m *model.NodeMetrics) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.metrics = append(b.metrics, *m.CPUPercent)
}

func (b *fakeBackend) metricCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.metrics)
}

func newTestHub(t *testing.T) (*Hub, *fakeBackend, string) {
	t.Helper()
	b := &fakeBackend{}
	h := New(b, "1.2.3", nil)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return h, b, "ws" + strings.TrimPrefix(srv.URL, "http")
}

func dial(t *testing.T, url, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
}

func connect(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	conn, _, err := dial(t, url, "good")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeHello, Hello: &agentproto.Hello{Version: "1.0.0", Arch: "arm64"}}); err != nil {
		t.Fatal(err)
	}
	var welcome agentproto.Message
	if err := wsjson.Read(ctx, conn, &welcome); err != nil {
		t.Fatal(err)
	}
	if welcome.Type != agentproto.TypeWelcome || welcome.Welcome.PanelVersion != "1.2.3" || welcome.Welcome.ReportInterval != 3 {
		t.Fatalf("welcome = %+v", welcome)
	}
	return conn
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUnknownTokenIsRefusedBeforeUpgrade(t *testing.T) {
	_, _, url := newTestHub(t)
	for _, token := range []string{"", "bad"} {
		_, resp, err := dial(t, url, token)
		if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("token %q: %v %v", token, resp, err)
		}
	}
}

func TestHandshakeMetricsAndCommands(t *testing.T) {
	h, b, url := newTestHub(t)
	conn := connect(t, url)

	eventually(t, "session", func() bool { _, ok := h.Session(7); return ok })
	if s, _ := h.Session(7); s.Hello.Version != "1.0.0" {
		t.Fatalf("session hello = %+v", s.Hello)
	}

	ctx := context.Background()
	cpu := 12.5
	if err := wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeMetrics, Metrics: &model.NodeMetrics{CPUPercent: &cpu}}); err != nil {
		t.Fatal(err)
	}
	// A message type this panel does not know must not end the connection.
	if err := wsjson.Write(ctx, conn, agentproto.Message{Type: "from-the-future"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "metrics", func() bool { return b.metricCount() == 1 })

	// Answer the next command as an agent would.
	go func() {
		var msg agentproto.Message
		if err := wsjson.Read(ctx, conn, &msg); err != nil || msg.Command == nil {
			return
		}
		_ = wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeResult, Result: &agentproto.Result{ID: msg.Command.ID, OK: false, Error: agentproto.ErrUnsupported}})
	}()
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := h.Send(sctx, 7, agentproto.Command{Name: "something-new"})
	if err != nil || res.OK || res.Error != agentproto.ErrUnsupported {
		t.Fatalf("result = %+v, %v", res, err)
	}

	if _, err := h.Send(ctx, 99, agentproto.Command{Name: agentproto.CommandUpgrade}); !errors.Is(err, ErrOffline) {
		t.Fatalf("send to an absent node: %v", err)
	}
}

func TestNewConnectionReplacesOld(t *testing.T) {
	h, _, url := newTestHub(t)
	first := connect(t, url)
	eventually(t, "first session", func() bool { _, ok := h.Session(7); return ok })
	before, _ := h.Session(7)
	// Windows' clock is coarse enough for both connections to share a
	// timestamp, and then the replacement is indistinguishable by time.
	eventually(t, "clock to move on", func() bool { return time.Now().After(before.ConnectedAt) })

	connect(t, url)
	eventually(t, "replacement", func() bool { s, ok := h.Session(7); return ok && s.ConnectedAt.After(before.ConnectedAt) })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _, err := first.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("old connection not closed as replaced: %v", err)
	}
	if _, ok := h.Session(7); !ok {
		t.Fatal("closing the replaced connection dropped the new session")
	}
}

// An agent that stops answering pings — a frozen process, a half-open
// connection — is dropped, and a command waiting on it fails rather than
// hanging.
func TestSilentAgentIsDropped(t *testing.T) {
	h, _, url := newTestHub(t)
	h.pingInterval, h.pingTimeout = 50*time.Millisecond, 100*time.Millisecond
	// The client never reads after the handshake, so it never answers a ping.
	connect(t, url)
	eventually(t, "session", func() bool { _, ok := h.Session(7); return ok })

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := h.Send(ctx, 7, agentproto.Command{Name: agentproto.CommandUpgrade}); !errors.Is(err, ErrOffline) {
		t.Fatalf("command to a silent agent: %v", err)
	}
	eventually(t, "drop", func() bool { _, ok := h.Session(7); return !ok })
}

func TestHandshakeRequiresHello(t *testing.T) {
	h, _, url := newTestHub(t)
	conn, _, err := dial(t, url, "good")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeMetrics}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("connection without hello: %v", err)
	}
	if _, ok := h.Session(7); ok {
		t.Fatal("a connection without hello was registered")
	}
}
