package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kukumi1/fluxlite/internal/agentaudit"
	"github.com/kukumi1/fluxlite/internal/agentmetrics"
	"github.com/kukumi1/fluxlite/internal/agentproto"
)

// 慢命令在读循环之外跑：探测卡着时，面板的心跳照样有回应，审计照样能答；同时在跑
// 的命令满了，新命令立刻回 busy，让面板改走 SSH，而不是排队等。
func TestSlowCommandsDoNotBlockTheConnection(t *testing.T) {
	release := make(chan struct{})
	defer close(release)

	panel := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		var hello agentproto.Message
		if err := wsjson.Read(r.Context(), conn, &hello); err != nil {
			return
		}
		_ = wsjson.Write(r.Context(), conn, agentproto.Message{Type: agentproto.TypeWelcome,
			Welcome: &agentproto.Welcome{ReportInterval: 60}})
		panel <- conn
		<-r.Context().Done()
	}))
	defer srv.Close()

	a := &agent{
		cfg:       config{PanelURL: srv.URL, Token: "tok"},
		collector: agentmetrics.New(),
		auditor:   &agentaudit.Reader{ProcDir: t.TempDir()},
		probe: func(ctx context.Context, _ agentproto.ProbeRequest) agentproto.ProbeResult {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return agentproto.ProbeResult{}
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { _ = a.session(ctx) }()

	var conn *websocket.Conn
	select {
	case conn = <-panel:
	case <-ctx.Done():
		t.Fatal("agent 没连上")
	}
	results := make(chan agentproto.Result, 16)
	go func() {
		for {
			var msg agentproto.Message
			if err := wsjson.Read(ctx, conn, &msg); err != nil {
				return
			}
			if msg.Result != nil {
				results <- *msg.Result
			}
		}
	}()
	command := func(id int, cmd agentproto.Command) {
		cmd.ID = strconv.Itoa(id)
		if err := wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeCommand, Command: &cmd}); err != nil {
			t.Fatal(err)
		}
	}
	await := func(what string) agentproto.Result {
		select {
		case res := <-results:
			return res
		case <-time.After(3 * time.Second):
			t.Fatalf("等不到%s的回答", what)
			return agentproto.Result{}
		}
	}

	for i := range maxRunning - 1 {
		command(i, agentproto.Command{Name: agentproto.CommandProbe, Probe: &agentproto.ProbeRequest{Host: "slow", Port: 1}})
	}
	command(100, agentproto.Command{Name: agentproto.CommandAudit, Audit: &agentproto.AuditRequest{}})
	if res := await("审计"); res.ID != "100" || !res.OK || res.Audit == nil {
		t.Fatalf("探测卡着时审计应照常回答: %+v", res)
	}

	pctx, pcancel := context.WithTimeout(ctx, 2*time.Second)
	defer pcancel()
	if err := conn.Ping(pctx); err != nil {
		t.Fatalf("探测卡着时心跳应有回应: %v", err)
	}

	// 审计的名额在回答送出后才让出，所以 101 可能补上它，也可能已经被拒；但两条里
	// 至少有一条超出上限。探测都卡着不回答，所以先到的回答只能是 busy。
	command(101, agentproto.Command{Name: agentproto.CommandProbe, Probe: &agentproto.ProbeRequest{Host: "slow", Port: 1}})
	command(102, agentproto.Command{Name: agentproto.CommandProbe, Probe: &agentproto.ProbeRequest{Host: "slow", Port: 1}})
	if res := await("超出上限的命令"); (res.ID != "101" && res.ID != "102") || res.Error != agentproto.ErrBusy {
		t.Fatalf("满了应立刻回 busy: %+v", res)
	}
}
