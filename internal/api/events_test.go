package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kukumi1/fluxlite/internal/agentproto"
	"github.com/kukumi1/fluxlite/internal/cryptox"
	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/service"
)

// agent 推上来的读数要通过打开着的事件流立刻送到页面，不等页面下一次轮询。
func TestEventsStreamAgentReadings(t *testing.T) {
	srv, st, _, cookie := recoveryServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	seal, err := cryptox.NewSealer(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	srv.svc = service.New(st, seal, nil, nil, nil, nil, nil)
	srv.svc.EnableAgents("2.0.0")
	panel := httptest.NewServer(srv.Handler())
	t.Cleanup(panel.Close)

	n := &model.Node{Name: "edge", Host: "192.0.2.10", SSHPort: 22, SSHUser: "root", AuthType: model.AuthPassword, AuthSecret: []byte("x"), PortStart: 10000, PortEnd: 11000}
	if err := st.CreateNode(ctx, n); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("agent-token"))
	if err := st.PutNodeAgent(ctx, n.ID, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}

	noCookie, err := http.Get(panel.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	noCookie.Body.Close()
	if noCookie.StatusCode != http.StatusUnauthorized {
		t.Fatalf("没登录不该能订阅: %d", noCookie.StatusCode)
	}

	req, _ := http.NewRequestWithContext(ctx, "GET", panel.URL+"/api/events", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("事件流没打开: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := bufio.NewScanner(resp.Body)
	if !lines.Scan() || lines.Text() != ": connected" {
		t.Fatalf("应先收到连接确认: %q", lines.Text())
	}

	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(panel.URL, "http")+agentproto.PathSocket,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer agent-token"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if err := wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeHello, Hello: &agentproto.Hello{Version: "2.0.0", Arch: "amd64"}}); err != nil {
		t.Fatal(err)
	}
	var welcome agentproto.Message
	if err := wsjson.Read(ctx, conn, &welcome); err != nil {
		t.Fatal(err)
	}
	cpu := 37.5
	if err := wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeMetrics, Metrics: &model.NodeMetrics{CPUPercent: &cpu}}); err != nil {
		t.Fatal(err)
	}

	var event string
	for lines.Scan() {
		line := lines.Text()
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			event = name
			continue
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok && event == "metrics" {
			if !strings.Contains(data, `"cpu_percent":37.5`) || !strings.Contains(data, `"source":"agent"`) {
				t.Fatalf("读数内容不对: %s", data)
			}
			return
		}
	}
	t.Fatalf("没收到读数事件: %v", lines.Err())
}
