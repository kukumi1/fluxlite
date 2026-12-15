package api

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kukumi1/fluxlite/internal/auth"
	"github.com/kukumi1/fluxlite/internal/cryptox"
	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/service"
	"github.com/kukumi1/fluxlite/internal/sshx"
	"github.com/kukumi1/fluxlite/internal/store"
)

const bridgeTestSecret = "test-bridge-secret"
const bridgeTestURL = "https://public.example"

// Fail before the dialer can open a socket, including during enrollment.
type offlineBridgeSecrets struct{}

func (offlineBridgeSecrets) Open([]byte) ([]byte, error) {
	return nil, errors.New("offline test node")
}

func newBridgeServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	return bridgeServerWithSSH(t, offlineBridgeSecrets{})
}

func bridgeServerWithSSH(t *testing.T, opener sshx.SecretOpener) (*Server, *store.Store) {
	t.Helper()
	_, st := newAuditTestServer(t)
	seal, err := cryptox.NewSealer(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if opener == nil {
		opener = seal
	}
	pool := sshx.NewPool(sshx.NewDialer(st, opener, st, time.Second))
	t.Cleanup(pool.Close)
	return NewServer(Config{
		Auth: auth.New(st), Service: service.New(st, seal, pool, nil, nil, nil, nil),
		Logger: slog.Default(), BridgeSecret: bridgeTestSecret, PublicURL: bridgeTestURL,
	}), st
}

// Sign the client's path verbatim, independently of the server's URL parsing.
func bridgeRequest(method, path, body string, ts int64) *http.Request {
	path = "/api/internal" + path
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:6789"
	mac := hmac.New(sha256.New, []byte(bridgeTestSecret))
	fmt.Fprintf(mac, "%d\n%s\n%s\n%x", ts, method, path, sha256.Sum256([]byte(body)))
	r.Header.Set("X-Pulse-Bridge-Ts", strconv.FormatInt(ts, 10))
	r.Header.Set("X-Pulse-Bridge-Sig", fmt.Sprintf("%x", mac.Sum(nil)))
	return r
}

func bridgeResponse(t *testing.T, h http.Handler, r *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: want %d, got %d: %s", r.Method, r.URL, want, w.Code, w.Body)
	}
	return w
}

func bridgeCall(t *testing.T, h http.Handler, method, path, body string, want int) string {
	t.Helper()
	r := bridgeRequest(method, path, body, time.Now().Unix())
	w := bridgeResponse(t, h, r, want)
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cacheable bridge response for %s", path)
	}
	return w.Body.String()
}

func TestBridgeAuthentication(t *testing.T) {
	disabled, _ := newAuditTestServer(t)
	now := time.Now().Unix()
	bridgeResponse(t, disabled.Handler(), bridgeRequest("GET", "/nodes", "", now), 404)
	srv, _ := newBridgeServer(t)
	h := srv.Handler()
	r := bridgeRequest("GET", "/nodes", "", now)
	r.RemoteAddr = "192.0.2.5:4444"
	r.Header.Set("X-Forwarded-For", "127.0.0.1")
	bridgeResponse(t, h, r, 403)

	r = bridgeRequest("GET", "/nodes?b=1&a=%2B", "", now)
	r.RemoteAddr = "[::1]:4567"
	r.Header.Set("X-Real-IP", "192.0.2.5")
	bridgeResponse(t, h, r, 200)
	for _, ts := range []int64{now - 31, now + 60, -1 << 63} {
		bridgeResponse(t, h, bridgeRequest("GET", "/nodes", "", ts), 401)
	}
	for _, sig := range []string{"", strings.Repeat("0", 64), strings.ToUpper(r.Header.Get("X-Pulse-Bridge-Sig"))} {
		bad := bridgeRequest("GET", "/nodes?b=1&a=%2B", "", now)
		bad.Header.Set("X-Pulse-Bridge-Sig", sig)
		bridgeResponse(t, h, bad, 401)
	}
	r = bridgeRequest("POST", "/sso/revoke", "{}", now)
	r.Body = io.NopCloser(strings.NewReader(`{"token":"changed"}`))
	bridgeResponse(t, h, r, 401)
	r = bridgeRequest("DELETE", "/nodes/1", "", now)
	r.URL.RawQuery = "force=1"
	bridgeResponse(t, h, r, 401)
	bridgeCall(t, h, "GET", "/nodes", strings.Repeat("x", 1<<20), 200)
	bridgeCall(t, h, "GET", "/nodes", strings.Repeat("x", 1<<20+1), 413)
}

func TestBridgeSSO(t *testing.T) {
	srv, st := newBridgeServer(t)
	h := srv.Handler()
	bridgeCall(t, h, "POST", "/sso/issue", "", 404)
	for _, name := range []string{"operator", "admin"} {
		if err := st.CreateUser(t.Context(), &store.User{Username: name, TOTPEnrolled: name == "operator"}); err != nil {
			t.Fatal(err)
		}
	}
	before := time.Now().Add(auth.SessionTTL).Unix()
	body := bridgeCall(t, h, "POST", "/sso/issue", "", 200)
	var session struct {
		Token     string
		Username  string
		ExpiresAt int64 `json:"expires_at"`
		MaxAge    int   `json:"max_age"`
		TOTP      bool  `json:"totp_enrolled"`
	}
	if err := json.Unmarshal([]byte(body), &session); err != nil {
		t.Fatal(err)
	}
	if len(session.Token) != 43 || session.Username != "operator" || !session.TOTP ||
		session.MaxAge != int(auth.SessionTTL.Seconds()) || session.ExpiresAt < before || session.ExpiresAt > time.Now().Add(auth.SessionTTL).Unix() {
		t.Fatal("incorrect SSO identity or session lifetime")
	}
	log, err := st.ListAudit(t.Context(), 10)
	if err != nil || len(log) != 1 || log[0].Action != "auth.sso_issue" || log[0].Actor != "pulse" {
		t.Fatalf("missing SSO audit: %v %v", log, err)
	}
	get := func(path string, status int) string {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session.Token})
		r.Header.Set("X-Forwarded-Host", "proxy.example")
		return bridgeResponse(t, h, r, status).Body.String()
	}
	if me := get("/api/me", 200); !strings.Contains(me, `"public_url":"`+bridgeTestURL+`"`) {
		t.Fatalf("unexpected account: %s", me)
	}
	if !strings.Contains(get("/api/nodes/1/console", 403), "终端未解锁") {
		t.Fatal("expected the console unlock gate")
	}
	bridgeCall(t, h, "POST", "/sso/revoke", fmt.Sprintf(`{"token":%q}`, session.Token), 200)
	get("/api/me", 401)
	bridgeCall(t, h, "POST", "/sso/revoke", "{}", 200)
}

func TestBridgeNodes(t *testing.T) {
	srv, st := newBridgeServer(t)
	ctx := t.Context()
	h := srv.Handler()
	for _, name := range []string{"edge", "relay", "spare", "bare"} {
		n := &model.Node{Name: name, Host: "192.0.2.1", SSHPort: 22, SSHUser: "root",
			AuthType: model.AuthPassword, AuthSecret: []byte("sealed"), HostKey: "pinned",
			PortStart: 10000, PortEnd: 20000}
		if err := st.CreateNode(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	route := &model.Route{Name: "route", Slug: "route", Target: "example.org:443",
		Protocol: model.ProtocolTCP, EntryPort: 10001,
		Hops: []model.RouteHop{
			{NodeID: 1, HopOrder: 0, RelayPort: 10001},
			{NodeID: 2, HopOrder: 1, RelayPort: 10002},
			{NodeID: 1, HopOrder: 2, RelayPort: 10003},
		}}
	if err := st.CreateRoute(ctx, route); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateSingBoxUser(ctx, &model.SingBoxUser{
		Name: "entry", NodeID: 1, Port: 12345, Protocol: model.SingBoxAnyTLS,
		Source: model.SingBoxManaged, ConfigBlob: []byte("sealed"), PeriodDays: 1,
		PeriodStartedAt: now, PeriodEndsAt: now.Add(24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutNodeAgent(ctx, 3, "test-hash"); err != nil {
		t.Fatal(err)
	}
	if err := st.ReorderNodes(ctx, []int64{1, 3, 4, 2}); err != nil {
		t.Fatal(err)
	}
	bridgeCall(t, h, "PUT", "/nodes/order", `{"ids":[999,2,2,1]}`, 200)
	body := bridgeCall(t, h, "GET", "/nodes", "", 200)
	var result struct {
		PublicURL string           `json:"public_url"`
		Nodes     []map[string]any `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		t.Fatal(err)
	}
	nodes := result.Nodes
	if result.PublicURL != bridgeTestURL || len(nodes) != 4 || strings.Contains(body, "pinned") || strings.Contains(body, "sealed") {
		t.Fatalf("unexpected node list: %s", body)
	}
	for i, id := range []float64{2, 1, 3, 4} {
		if nodes[i]["id"] != id {
			t.Fatalf("wrong merged order: %s", body)
		}
	}
	if nodes[0]["route_count"] != 1.0 || nodes[1]["route_count"] != 1.0 || nodes[1]["singbox_count"] != 1.0 ||
		nodes[0]["singbox_count"] != 0.0 || nodes[2]["agent_installed"] != true || nodes[2]["agent_online"] != false ||
		nodes[2]["agent_version"] != "" || nodes[3]["agent_installed"] != false {
		t.Fatalf("unexpected counts or agent state: %s", body)
	}

	bridgeCall(t, h, "POST", "/nodes/1/rename", `{"name":"  new edge  "}`, 200)
	bridgeCall(t, h, "POST", "/nodes/1/rename", `{"name":"relay"}`, 409)
	bridgeCall(t, h, "POST", "/nodes/1/rename", `{"name":"  "}`, 400)
	bridgeCall(t, h, "POST", "/nodes/99/rename", `{"name":"missing"}`, 404)
	n, err := st.NodeByID(ctx, 1)
	if err != nil || n.Name != "new edge" || string(n.AuthSecret) != "sealed" || n.HostKey != "pinned" || n.PortStart != 10000 || n.PortEnd != 20000 {
		t.Fatalf("rename changed node configuration: %v %v", n, err)
	}
	entries, err := st.ListAudit(ctx, 1)
	if err != nil || len(entries) != 1 || entries[0].Action != "node.rename" {
		t.Fatalf("missing rename audit: %v %v", entries, err)
	}
	for _, tc := range []struct {
		path   string
		status int
		match  string
	}{
		{"/nodes/1?force=1&auto_force_unreachable=1", 409, `"code":"node_in_use"`},
		{"/nodes/3", 409, `"code":"node_unreachable"`},
		{"/nodes/3?auto_force_unreachable=1", 200, `"forced":true`},
		{"/nodes/3", 404, `"code":"node_not_found"`},
		{"/nodes/4", 200, `"forced":false`},
	} {
		if got := bridgeCall(t, h, "DELETE", tc.path, "", tc.status); !strings.Contains(got, tc.match) {
			t.Errorf("delete %s: %s", tc.path, got)
		}
	}
}

func TestBridgeEnrollment(t *testing.T) {
	srv, st := newBridgeServer(t)
	h := srv.Handler()
	srv.rememberAutoAgentTicket(&service.EnrollTicket{Token: "expired", ExpiresAt: time.Now().Add(-time.Minute)}, "unused")
	const request = `{"name":"edge","host":"192.0.2.4","ssh_port":22,"ssh_user":"root","port_start":10000,"port_end":11000,"skip_udp_probe":true,"via_node_id":null,"install_agent":true,"base_url":" https://custom.example/// "}`
	body := bridgeCall(t, h, "POST", "/enroll/ticket", request, 201)
	var ticket service.EnrollTicket
	if err := json.Unmarshal([]byte(body), &ticket); err != nil {
		t.Fatal(err)
	}
	entry, ok := srv.autoAgentTickets[ticket.Token]
	if !ok || len(srv.autoAgentTickets) != 1 || entry.baseURL != "https://custom.example" || !entry.expiresAt.Equal(ticket.ExpiresAt) ||
		!strings.Contains(ticket.Command, "https://custom.example/enroll.sh") {
		t.Fatal("incorrect installation ticket or cleanup")
	}
	report := fmt.Sprintf(`{"token":%q,"arch":"arm64","init_system":"systemd"}`, ticket.Token)
	r := httptest.NewRequest("POST", "/api/enroll/report", strings.NewReader(report))
	bridgeResponse(t, h, r, 200)
	if _, ok := srv.takeAutoAgentTicket(ticket.Token); ok {
		t.Fatal("successful report did not consume the auto-install request")
	}
	if _, err := st.NodeByName(t.Context(), "edge"); err != nil {
		t.Fatal(err)
	}
	if got := bridgeCall(t, h, "POST", "/nodes/1/reenroll", "", 201); !strings.Contains(got, bridgeTestURL+"/enroll.sh") {
		t.Fatal("reenrollment did not use configured public URL")
	}
	// Agents are disabled on this test server. The enrollment succeeded
	// independently, and the explicit install endpoint reports that failure.
	if got := bridgeCall(t, h, "POST", "/nodes/1/install-agent", "", 400); !strings.Contains(got, service.ErrAgentsDisabled.Error()) {
		t.Fatalf("unexpected install result: %s", got)
	}
}

func TestBridgeAutoEnrollment(t *testing.T) {
	srv, st := newBridgeServer(t)
	h, ctx := srv.Handler(), t.Context()
	bridgeCall(t, h, "POST", "/enroll/ticket", "{}", 400)
	bridgeCall(t, h, "GET", "/enroll/ticket/missing", "", 404)
	bridgeCall(t, h, "PUT", "/enroll/ticket/missing", "{}", 404)

	issue := func() string {
		body := bridgeCall(t, h, "POST", "/enroll/ticket", `{"auto_detect":true}`, 201)
		var ticket service.EnrollTicket
		if err := json.Unmarshal([]byte(body), &ticket); err != nil || ticket.Token == "" {
			t.Fatalf("issue auto ticket: %v", err)
		}
		return ticket.Token
	}
	token := issue()
	path := "/enroll/ticket/" + token
	before, err := st.EnrollTokenByValue(ctx, token)
	if err != nil || before.SSHPort != 0 || before.SSHUser != "root" || before.Host != "" || before.Name != "" ||
		before.PortStart != 10000 || before.PortEnd != 65535 || !strings.Contains(before.AuthorizedKey, "fluxlite-node") {
		t.Fatalf("unexpected auto defaults: %v", err)
	}
	checkStatus := func(used, expired bool, id any) {
		t.Helper()
		body := bridgeCall(t, h, "GET", path, "", 200)
		var status map[string]any
		if err := json.Unmarshal([]byte(body), &status); err != nil || len(status) != 4 ||
			status["token"] != token || status["used"] != used || status["expired"] != expired || status["node_id"] != id {
			t.Fatal("unexpected or unsafe ticket status")
		}
	}
	checkStatus(false, false, nil)
	bridgeCall(t, h, "PUT", path, `{"install_agent":true,"base_url":"https://new.example///","ssh_port":5555}`, 200)
	bridgeCall(t, h, "PUT", path, `{"ssh_user":"tester"}`, 200)
	if entry, ok := srv.autoAgentTickets[token]; !ok || entry.baseURL != "https://new.example" || !entry.expiresAt.Equal(before.ExpiresAt) {
		t.Fatal("agent preference lost or ticket lifetime changed")
	}
	bridgeCall(t, h, "PUT", path, `{"install_agent":false,"port_start":12000,"port_end":12100,"skip_udp_probe":true}`, 200)
	if _, ok := srv.autoAgentTickets[token]; ok {
		t.Fatal("agent install still scheduled")
	}
	after, err := st.EnrollTokenByValue(ctx, token)
	if err != nil || !after.ExpiresAt.Equal(before.ExpiresAt) || !after.CreatedAt.Equal(before.CreatedAt) ||
		!bytes.Equal(after.PrivateKey, before.PrivateKey) || after.AuthorizedKey != before.AuthorizedKey {
		t.Fatal("editing a pending ticket replaced its identity")
	}
	report := func(value, addr string) {
		body := fmt.Sprintf(`{"token":%q,"hostname":" edge ","ssh_port":2222,"arch":"arm64","init_system":"systemd"}`, value)
		r := httptest.NewRequest("POST", "/api/enroll/report", strings.NewReader(body))
		r.RemoteAddr = addr
		bridgeResponse(t, h, r, 200)
	}
	report(issue(), "[2001:db8::1]")
	report(token, "203.0.113.17:5050")
	first, err := st.NodeByName(ctx, "edge")
	if err != nil || first.Host != "2001:db8::1" {
		t.Fatalf("IPv6 address without port: %v", err)
	}
	node, err := st.NodeByName(ctx, "edge-2")
	if err != nil || node.Host != "203.0.113.17" || node.SSHPort != 2222 || node.SSHUser != "root" ||
		!node.SkipUDPProbe || node.PortStart != 12000 || node.PortEnd != 12100 ||
		node.AuthType != model.AuthKey || !bytes.Equal(node.AuthSecret, before.PrivateKey) {
		t.Fatalf("automatic report did not use pending settings: %v", err)
	}
	if err := st.PurgeExpiredEnrollTokens(ctx); err != nil {
		t.Fatal(err)
	}
	checkStatus(true, false, float64(node.ID))
	bridgeCall(t, h, "PUT", path, "{}", 404)
	entries, err := st.ListAudit(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	var edits int
	for _, entry := range entries {
		if entry.Action == "enroll.ticket_update" && entry.Actor == "pulse" {
			edits++
		}
		if strings.Contains(entry.Target+entry.Detail, token) {
			t.Fatal("ticket leaked in audit")
		}
	}
	if edits != 3 {
		t.Fatalf("expected three ticket edits, got %d", edits)
	}
	token = issue()
	path = "/enroll/ticket/" + token
	if _, err := st.DB().ExecContext(ctx, "UPDATE enroll_tokens SET expires_at=? WHERE token=?", time.Now().UTC().Add(-time.Minute), token); err != nil {
		t.Fatal(err)
	}
	checkStatus(false, true, nil)
	bridgeCall(t, h, "PUT", path, `{"install_agent":true}`, 404)
}

func TestBridgePortPoolKeepsKey(t *testing.T) {
	srv, st := newBridgeServer(t)
	h, ctx := srv.Handler(), t.Context()
	n := &model.Node{Name: "edge", Host: "example.org", SSHUser: "operator", SSHPort: 2200,
		AuthType: model.AuthKey, AuthSecret: []byte("sealed-key"), HostKey: "pinned", SkipUDPProbe: true,
		IPv6Entry: "2001:db8::10", PortStart: 10000, PortEnd: 11000}
	if err := st.CreateNode(ctx, n); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/nodes/%d", n.ID)
	body := bridgeCall(t, h, "PUT", path, `{"name":" ","auth_type":"password","secret":"","port_start":30000,"port_end":31000}`, 200)
	for _, result := range []string{body, bridgeCall(t, h, "GET", "/nodes", "", 200)} {
		if !strings.Contains(result, `"auth_type":"key"`) || !strings.Contains(result, `"skip_udp_probe":true`) ||
			strings.Contains(result, "auth_secret") || strings.Contains(result, "host_key") || strings.Contains(result, "pinned") {
			t.Fatalf("unexpected node projection: %s", result)
		}
	}
	bridgeCall(t, h, "PUT", path, `{"secret":"new","auth_type":"invalid"}`, 400)
	bridgeCall(t, h, "PUT", path, `{"secret":"invalid","auth_type":"key"}`, 400)
	got, err := st.NodeByID(ctx, n.ID)
	if err != nil || got.AuthType != model.AuthKey || !bytes.Equal(got.AuthSecret, n.AuthSecret) ||
		got.HostKey != n.HostKey || got.Name != n.Name || got.Host != n.Host || got.SSHPort != n.SSHPort ||
		got.SSHUser != n.SSHUser || got.IPv6Entry != n.IPv6Entry || !got.SkipUDPProbe ||
		got.PortStart != 30000 || got.PortEnd != 31000 {
		t.Fatalf("port edit changed connection settings: %v", err)
	}
	entries, err := st.ListAudit(ctx, 1)
	if err != nil || len(entries) != 1 || entries[0].Action != "node.bridge_update" {
		t.Fatalf("missing node update audit: %v", err)
	}
	bridgeCall(t, h, "POST", path+"/install-realm", "", 400)
	bridgeCall(t, h, "POST", path+"/probe", "", 400)
	bridgeCall(t, h, "PUT", path, `{"secret":"new","auth_type":"password","skip_udp_probe":false}`, 200)
	got, err = st.NodeByID(ctx, n.ID)
	if err != nil || got.AuthType != model.AuthPassword || bytes.Equal(got.AuthSecret, n.AuthSecret) || got.SkipUDPProbe {
		t.Fatal("explicit credential replacement failed")
	}
}

func TestBridgeCreateProbeRollback(t *testing.T) {
	srv, st := newBridgeServer(t)
	body := bridgeCall(t, srv.Handler(), "POST", "/nodes",
		`{"name":"test","host":"example.org","auth_type":"password","secret":"test-secret","pulse_command":"test-command"}`, 502)
	if !strings.Contains(body, "offline test node") || strings.Contains(body, "test-secret") || strings.Contains(body, "test-command") {
		t.Fatalf("unexpected probe failure: %s", body)
	}
	if _, err := st.NodeByName(t.Context(), "test"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed probe left a node: %v", err)
	}
}

// A loopback SSH peer returns canned replies. It never runs shell commands.
func bridgeSSHPeer(t *testing.T) int {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		listener.Close()
		<-done
	})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		server, channels, requests, err := ssh.NewServerConn(conn, cfg)
		if err != nil {
			return
		}
		defer server.Close()
		go ssh.DiscardRequests(requests)
		for incoming := range channels {
			ch, requests, err := incoming.Accept()
			if err != nil {
				return
			}
			req := <-requests
			var exec struct{ Command string }
			if req == nil || req.Type != "exec" || ssh.Unmarshal(req.Payload, &exec) != nil {
				ch.Close()
				return
			}
			req.Reply(true, nil)
			var status uint32
			switch {
			case strings.Contains(exec.Command, "uname -m"):
				io.WriteString(ch, "aarch64\nalpine\nopenrc\nrealm 2.9.4\nedge\n")
			case exec.Command == "installer-ok", exec.Command == "installer-failed":
				io.WriteString(ch, "private-output")
				io.WriteString(ch.Stderr(), "private-error")
				if exec.Command == "installer-failed" {
					status = 9
				}
			case strings.Contains(exec.Command, "nproc"):
				io.WriteString(ch, "cores=2\n")
			default:
				status = 127
			}
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
			ch.Close()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestBridgeCreateWithInstallers(t *testing.T) {
	for _, cmd := range []string{"installer-ok", "installer-failed"} {
		t.Run(cmd, func(t *testing.T) {
			port := bridgeSSHPeer(t)
			srv, _ := bridgeServerWithSSH(t, nil)
			h := srv.Handler()
			req := fmt.Sprintf(`{"name":"test","host":"127.0.0.1","ssh_port":%d,"auth_type":"password","secret":"test-secret","skip_udp_probe":true,"install_agent":true,"pulse_command":%q}`, port, cmd)
			body := bridgeCall(t, h, "POST", "/nodes", req, 201)
			var result struct {
				Node         model.Node          `json:"node"`
				Probe        service.ProbeResult `json:"probe"`
				AgentWarning string              `json:"agent_warning"`
				Installed    bool                `json:"pulse_installed"`
				PulseError   string              `json:"pulse_error"`
			}
			if err := json.Unmarshal([]byte(body), &result); err != nil {
				t.Fatal(err)
			}
			n := result.Node
			if n.Arch != "arm64" || n.Status != model.StatusOnline || n.SSHUser != "root" ||
				n.PortStart != 10000 || n.PortEnd != 65535 || result.Probe.Facts == nil ||
				result.AgentWarning != service.ErrAgentsDisabled.Error() || result.Installed != (cmd == "installer-ok") ||
				(result.Installed && result.PulseError != "") || (!result.Installed && !strings.Contains(result.PulseError, "exited 9")) {
				t.Fatalf("incorrect installation result: %s", body)
			}
			bridgeCall(t, h, "POST", fmt.Sprintf("/nodes/%d/probe", n.ID), "", 200)
			logs := bridgeCall(t, h, "GET", "/audit", "", 200)
			if !strings.Contains(logs, "node.bridge_create") || !strings.Contains(logs, "node.probe") {
				t.Fatal("missing creation or probe audit")
			}
			for _, secret := range []string{"auth_secret", "host_key", cmd, "test-secret", "private-output", "private-error"} {
				if strings.Contains(body+logs, secret) {
					t.Fatal("sensitive data in node response or audit")
				}
			}
			out, err := srv.svc.RunNodeCommand(t.Context(), n.ID, cmd)
			if out != "private-outputprivate-error" || (err == nil) != result.Installed {
				t.Fatalf("incorrect command result: %q %v", out, err)
			}
		})
	}
}

func TestBridgeHeadersAndOrigin(t *testing.T) {
	srv, _ := newAuditTestServer(t)
	srv.static = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.URL.Path) })
	h := srv.Handler()
	for _, tc := range []struct {
		peer, embed, frame, ancestors string
	}{
		{"127.0.0.1:123", "1", "SAMEORIGIN", "'self'"},
		{"[::1]:123", "1", "SAMEORIGIN", "'self'"},
		{"127.0.0.1:123", "", "DENY", "'none'"},
		{"127.0.0.1:123", "true", "DENY", "'none'"},
		{"192.0.2.1:123", "1", "DENY", "'none'"},
		{"", "1", "DENY", "'none'"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		r.Header.Set("X-Pulse-Embed", tc.embed)
		headers := bridgeResponse(t, h, r, 200).Header()
		if headers.Get("X-Frame-Options") != tc.frame || !strings.Contains(headers.Get("Content-Security-Policy"), "frame-ancestors "+tc.ancestors) {
			t.Errorf("peer %q, embed %q: %v", tc.peer, tc.embed, headers)
		}
	}
	r := httptest.NewRequest("GET", "/telegram/", nil)
	r.RemoteAddr = "127.0.0.1:123"
	r.Header.Set("X-Pulse-Embed", "1")
	headers := bridgeResponse(t, h, r, 200).Header()
	if headers.Get("X-Frame-Options") != "" || !strings.Contains(headers.Get("Content-Security-Policy"), "https://web.telegram.org") {
		t.Fatal("embed header changed the Telegram policy")
	}
	asset := httptest.NewRequest("GET", "/telegram/assets/app.js", nil)
	if got := bridgeResponse(t, h, asset, 200).Body.String(); got != "/assets/app.js" {
		t.Fatalf("Telegram asset path: %s", got)
	}
	r.Header.Set("X-Forwarded-Proto", "https,http")
	r.Header.Set("X-Forwarded-Host", "forwarded.example,proxy.example")
	if got := srv.externalBaseURL(r); got != "https://forwarded.example" {
		t.Fatalf("forwarded URL: %s", got)
	}
}
