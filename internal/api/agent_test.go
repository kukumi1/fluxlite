package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kukumi1/fluxlite/internal/agentbin"
	"github.com/kukumi1/fluxlite/internal/agentproto"
	"github.com/kukumi1/fluxlite/internal/cryptox"
	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/service"
)

func TestAgentConnectionEndToEnd(t *testing.T) {
	srv, st, _, cookie := recoveryServer(t)
	ctx := context.Background()
	seal, err := cryptox.NewSealer(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	srv.svc = service.New(st, seal, nil, nil, nil, nil, nil)
	srv.svc.EnableAgents("2.0.0")
	panel := httptest.NewServer(srv.Handler())
	// Registered first so it runs last, after the agent connections close.
	t.Cleanup(panel.Close)

	n := &model.Node{Name: "edge", Host: "192.0.2.10", SSHPort: 22, SSHUser: "root", AuthType: model.AuthPassword, AuthSecret: []byte("x"), PortStart: 10000, PortEnd: 11000}
	if err := st.CreateNode(ctx, n); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("agent-token"))
	if err := st.PutNodeAgent(ctx, n.ID, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}

	socket := "ws" + strings.TrimPrefix(panel.URL, "http") + agentproto.PathSocket
	dial := func(token string) (*websocket.Conn, *http.Response, error) {
		dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return websocket.Dial(dctx, socket, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	}
	if _, resp, err := dial("wrong"); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token: %v %v", resp, err)
	}

	hello := func(version string) *websocket.Conn {
		t.Helper()
		conn, _, err := dial("agent-token")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.CloseNow() })
		if err := wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeHello, Hello: &agentproto.Hello{Version: version, Arch: "amd64"}}); err != nil {
			t.Fatal(err)
		}
		var welcome agentproto.Message
		if err := wsjson.Read(ctx, conn, &welcome); err != nil || welcome.Welcome == nil || welcome.Welcome.PanelVersion != "2.0.0" {
			t.Fatalf("welcome: %+v %v", welcome, err)
		}
		return conn
	}

	get := func(path string) string {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	agentState := func() model.NodeAgent {
		t.Helper()
		var all map[string]model.NodeAgent
		body := get("/api/agents")
		if strings.Contains(body, "token") {
			t.Fatalf("agent list leaks the token: %s", body)
		}
		if err := json.Unmarshal([]byte(body), &all); err != nil {
			t.Fatal(err)
		}
		return all[strconv.FormatInt(n.ID, 10)]
	}
	eventually := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	conn := hello("2.0.0")
	cpu := 5.0
	if err := wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeMetrics, Metrics: &model.NodeMetrics{CPUPercent: &cpu}}); err != nil {
		t.Fatal(err)
	}
	eventually("pushed metrics", func() bool {
		body := get("/api/metrics")
		return strings.Contains(body, `"source":"agent"`) && strings.Contains(body, `"cpu_percent":5`)
	})
	if a := agentState(); !a.Online || a.Version != "2.0.0" || a.LastReportAt == nil || a.UpgradeError != "" {
		t.Fatalf("agent state: %+v", a)
	}

	binary := func(token string) int {
		r := httptest.NewRequest("GET", agentproto.PathBinary+"?arch=amd64", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, r)
		return w.Code
	}
	if code := binary("wrong"); code != http.StatusUnauthorized {
		t.Fatalf("binary with a wrong token: %d", code)
	}
	// Whether this build carries agents depends on whether they were built
	// first; either way the endpoint must say so plainly.
	_, bundleErr := agentbin.Binary("amd64")
	bundled := bundleErr == nil
	if code, want := binary("agent-token"), map[bool]int{true: http.StatusOK, false: http.StatusNotFound}[bundled]; code != want {
		t.Fatalf("binary (bundled=%v): %d, want %d", bundled, code, want)
	}

	// An older agent is told to upgrade. Whether the panel cannot supply a
	// build or the agent refuses it, the failure must surface rather than
	// loop silently.
	old := hello("1.0.0")
	if bundled {
		var msg agentproto.Message
		if err := wsjson.Read(ctx, old, &msg); err != nil || msg.Command == nil || msg.Command.Name != agentproto.CommandUpgrade || msg.Command.Upgrade.SHA256 == "" {
			t.Fatalf("upgrade command: %+v %v", msg, err)
		}
		res := agentproto.Result{ID: msg.Command.ID, Error: "disk full"}
		if err := wsjson.Write(ctx, old, agentproto.Message{Type: agentproto.TypeResult, Result: &res}); err != nil {
			t.Fatal(err)
		}
	}
	eventually("upgrade failure", func() bool { return agentState().UpgradeError != "" })
}
