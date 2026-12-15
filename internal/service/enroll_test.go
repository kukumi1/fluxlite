package service

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kukumi1/fluxlite/internal/cryptox"
	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/store"
)

func newReinstallService(t *testing.T) *Service {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "fluxlite.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	// The applier is deliberately left nil: these tests assert on paths that
	// must never dial a machine, so touching it is a panic rather than a
	// silently-passing test. The logger is real because DeleteRoute reports
	// leftovers through it.
	return &Service{store: st, log: slog.Default()}
}

func seedReinstallNode(t *testing.T, s *Service) *model.Node {
	t.Helper()
	n := &model.Node{
		Name:         "香港中转",
		Host:         "203.0.113.9",
		SSHPort:      22,
		SSHUser:      "root",
		AuthType:     model.AuthPassword,
		AuthSecret:   []byte("old-sealed-password"),
		PortStart:    10000,
		PortEnd:      20000,
		HostKey:      "ssh-ed25519 AAAAOLD original-host-key",
		Arch:         "amd64",
		OSID:         "debian",
		InitSystem:   model.InitSystemd,
		RealmVersion: "2.9.4",
	}
	if err := s.store.CreateNode(context.Background(), n); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	return n
}

func reinstallToken(target *int64) *store.EnrollToken {
	return &store.EnrollToken{
		Token: "tok",
		// Deliberately different from the node's own values: a ticket can be
		// minutes old and the operator may have corrected the address since.
		Name:          "券里的旧名字",
		Host:          "198.51.100.1",
		SSHPort:       2222,
		SSHUser:       "someone",
		PortStart:     1,
		PortEnd:       65535,
		PrivateKey:    []byte("new-sealed-key"),
		AuthorizedKey: "ssh-ed25519 AAAANEW fluxlite",
		ExpiresAt:     time.Now().UTC().Add(time.Hour),
		TargetNodeID:  target,
	}
}

var reinstallReport = EnrollReport{
	Arch:         "arm64",
	OSID:         "alpine",
	InitSystem:   "openrc",
	RealmVersion: "2.9.5",
}

// A reinstall must land on the node that already exists. Creating a second one
// is the failure that matters: the original stays unreachable, every route
// keeps pointing at it, and the panel looks like it succeeded.
func TestApplyEnrollmentReusesTargetNodeAndKeepsRoutes(t *testing.T) {
	ctx := context.Background()
	s := newReinstallService(t)
	node := seedReinstallNode(t, s)

	route := &model.Route{
		Name:      "香港转台湾",
		Slug:      "hk-tw",
		Target:    "203.0.113.200:443",
		Protocol:  model.ProtocolTCP,
		Enabled:   true,
		EntryPort: 10001,
		Hops:      []model.RouteHop{{NodeID: node.ID, HopOrder: 0, RelayPort: 10001}},
	}
	if err := s.store.CreateRoute(ctx, route); err != nil {
		t.Fatalf("seed route: %v", err)
	}

	got, reinstalled, err := s.applyEnrollment(ctx, reinstallToken(&node.ID), reinstallReport, model.InitOpenRC)
	if err != nil {
		t.Fatalf("applyEnrollment: %v", err)
	}
	if !reinstalled {
		t.Error("带目标节点的券应当被标记为重装")
	}
	if got.ID != node.ID {
		t.Fatalf("节点 id 变了 (%d -> %d)，链路会全部指向一个坏节点", node.ID, got.ID)
	}

	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if len(nodes) != 1 {
		t.Fatalf("重装不该新增节点，现在有 %d 个", len(nodes))
	}

	routes, err := s.store.RoutesOnNode(ctx, node.ID)
	if err != nil {
		t.Fatalf("routes on node: %v", err)
	}
	if len(routes) != 1 {
		t.Fatalf("链路应当仍挂在这个节点上，实际 %d 条", len(routes))
	}

	fresh, err := s.store.NodeByID(ctx, node.ID)
	if err != nil {
		t.Fatalf("reload node: %v", err)
	}
	// Replaced, because the reinstall invalidated them.
	if fresh.HostKey != "" {
		t.Errorf("主机指纹没清空，重装后的机器会因指纹不符连不上: %q", fresh.HostKey)
	}
	if string(fresh.AuthSecret) != "new-sealed-key" {
		t.Errorf("私钥没换成券里的新私钥: %q", fresh.AuthSecret)
	}
	if fresh.AuthType != model.AuthKey {
		t.Errorf("认证方式应改为密钥，实际 %q", fresh.AuthType)
	}
	if fresh.Arch != "arm64" || fresh.OSID != "alpine" || fresh.RealmVersion != "2.9.5" {
		t.Errorf("系统信息没按新机器刷新: %s/%s realm %s", fresh.OSID, fresh.Arch, fresh.RealmVersion)
	}
	// Kept, because they describe how to reach the machine and the node record
	// is newer than the ticket.
	if fresh.Name != "香港中转" || fresh.Host != "203.0.113.9" || fresh.SSHPort != 22 {
		t.Errorf("券里的旧值覆盖了节点自己的连接信息: %s %s:%d", fresh.Name, fresh.Host, fresh.SSHPort)
	}
	if fresh.PortStart != 10000 || fresh.PortEnd != 20000 {
		t.Errorf("端口池被券覆盖了: %d-%d", fresh.PortStart, fresh.PortEnd)
	}
}

// The ordinary path must stay untouched: a ticket with no target creates a
// node, and nothing about reinstall leaks into it.
func TestApplyEnrollmentCreatesNodeWhenTicketHasNoTarget(t *testing.T) {
	ctx := context.Background()
	s := newReinstallService(t)

	got, reinstalled, err := s.applyEnrollment(ctx, reinstallToken(nil), reinstallReport, model.InitOpenRC)
	if err != nil {
		t.Fatalf("applyEnrollment: %v", err)
	}
	if reinstalled {
		t.Error("没有目标节点的券不该被当成重装")
	}
	if got.ID == 0 {
		t.Fatal("新节点没有拿到 id")
	}
	if got.Host != "198.51.100.1" || got.SSHPort != 2222 {
		t.Errorf("新建节点应当用券里的连接信息，实际 %s:%d", got.Host, got.SSHPort)
	}
}

func TestAutoEnrollmentDefaultsAndValidation(t *testing.T) {
	ctx := t.Context()
	s := newReinstallService(t)
	sealer, err := cryptox.NewSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.sealer = sealer
	if _, err := s.CreateEnrollTicket(ctx, "", EnrollRequest{}); !errors.Is(err, model.ErrNameEmpty) {
		t.Fatalf("public ticket accepted incomplete input: %v", err)
	}
	ticket, err := s.CreateAutoEnrollTicket(ctx, "", EnrollRequest{})
	if err != nil {
		t.Fatal(err)
	}
	existing := seedReinstallNode(t, s)
	for _, req := range []EnrollRequest{
		{Name: existing.Name}, {Name: "bad\x00name"}, {Name: strings.Repeat("长", 65)},
		{Host: "host\u2003name"}, {SSHPort: -1}, {SSHPort: 65536},
		{PortStart: 1}, {PortEnd: 1}, {PortStart: 10, PortEnd: 9}, {PortStart: 1, PortEnd: 65536},
	} {
		if _, err := s.CreateAutoEnrollTicket(ctx, "", req); err == nil {
			t.Errorf("created ticket with invalid request %+v", req)
		}
		if err := s.UpdateAutoEnrollTicket(ctx, ticket.Token, req); err == nil {
			t.Errorf("updated ticket with invalid request %+v", req)
		}
	}
	stored, err := s.store.EnrollTokenByValue(ctx, ticket.Token)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Name != "" || stored.Host != "" || stored.SSHPort != 0 || stored.SSHUser != "root" ||
		stored.PortStart != 10000 || stored.PortEnd != 65535 || !strings.HasSuffix(stored.AuthorizedKey, " fluxlite-node") {
		t.Fatal("expected default auto ticket after rejected updates")
	}
	// A shared comment must never trigger a remote authorized_keys rewrite.
	auto := &model.Node{AuthType: model.AuthKey, AuthSecret: stored.PrivateKey}
	if removed, err := s.pruneStaleKeys(ctx, auto, nil); err != nil || removed != 0 {
		t.Fatalf("pruned keys using a placeholder comment: %d, %v", removed, err)
	}
	req := EnrollRequest{Name: "manual", Host: " nat.example ", SSHPort: 2222, SSHUser: "ops", PortStart: 1, PortEnd: 1}
	if err := s.UpdateAutoEnrollTicket(ctx, ticket.Token, req); err != nil {
		t.Fatal(err)
	}
	report := EnrollReport{Token: ticket.Token, InitSystem: "systemd", Hostname: "ignored", RemoteIP: "192.0.2.1", SSHPort: 22}
	out, err := s.consumeEnrollTicket(ctx, report)
	if err != nil {
		t.Fatal(err)
	}
	node, err := s.store.NodeByID(ctx, out.NodeID)
	if err != nil || node.Name != "manual" || node.Host != "nat.example" || node.SSHPort != 2222 || node.SSHUser != "ops" {
		t.Fatalf("manual overrides not applied: %v", err)
	}
}

func TestApplyAutoEnrollmentDerivedFields(t *testing.T) {
	s := newReinstallService(t)
	token := reinstallToken(nil)
	token.Name, token.Host, token.SSHPort = "", "", 0
	for _, host := range []string{"", "0.0.0.0", "::", "invalid"} {
		_, _, err := s.applyEnrollment(t.Context(), token, EnrollReport{RemoteIP: host}, model.InitOpenRC)
		if !errors.Is(err, model.ErrNodeHostEmpty) {
			t.Errorf("invalid address %q: %v", host, err)
		}
	}
	long := strings.Repeat("香", 64)
	for _, tc := range []struct {
		hostname, wantName string
		reported, wantPort int
	}{
		{"\x00 \r", "node-2001:db8::1", 0, 22},
		{" \x1b东\x00京\n", "东京", 65536, 22},
		{"东京", "东京-2", -1, 22},
		{"东京", "东京-3", 1, 1},
		{long + "more", long, 65535, 65535},
		{long, strings.Repeat("香", 62) + "-2", 2222, 2222},
	} {
		report := EnrollReport{RemoteIP: " 2001:db8::1 ", Hostname: tc.hostname, SSHPort: tc.reported}
		node, _, err := s.applyEnrollment(t.Context(), token, report, model.InitOpenRC)
		if err != nil {
			t.Fatal(err)
		}
		if node.Host != "2001:db8::1" || node.Name != tc.wantName || node.SSHPort != tc.wantPort {
			t.Errorf("unexpected node %q at %s:%d", node.Name, node.Host, node.SSHPort)
		}
	}
}

func TestAutoEnrollmentConcurrentConsumption(t *testing.T) {
	s := newReinstallService(t)
	token := reinstallToken(nil)
	token.Name = ""
	if err := s.store.CreateEnrollToken(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	report := EnrollReport{Token: token.Token, Hostname: "node", InitSystem: "systemd"}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.consumeEnrollTicket(t.Context(), report)
			results <- err
		}()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrEnrollTokenInvalid) {
		t.Fatalf("want one success and one spent ticket, got %v, %v", first, second)
	}
	nodes, err := s.store.ListNodes(t.Context())
	if err != nil || len(nodes) != 1 {
		t.Fatalf("single ticket produced %d nodes: %v", len(nodes), err)
	}
}

// A ticket outliving its node must fail loudly. Silently creating a node
// instead would resurrect a machine the operator had deleted on purpose.
func TestApplyEnrollmentFailsWhenTargetNodeIsGone(t *testing.T) {
	ctx := context.Background()
	s := newReinstallService(t)

	missing := int64(4242)
	if _, _, err := s.applyEnrollment(ctx, reinstallToken(&missing), reinstallReport, model.InitSystemd); err == nil {
		t.Fatal("目标节点已不存在时必须报错，而不是新建一个")
	}

	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if len(nodes) != 0 {
		t.Fatalf("失败路径不该留下节点，实际 %d 个", len(nodes))
	}
}

// 删除链路时对着一台已知离线的机器拨号，等满 SSH 超时也改变不了结果，只会把
// 删除请求拖成「处理中」然后失败 —— 这正是 CDT-HK 换 IP 之后删不掉的原因。
//
// 这里把 applier 留成 nil：只要还去拨号就会 panic，所以这条测试守的是「一次
// 都不许碰 applier」，而不只是返回值对不对。
func TestDeleteRouteSkipsDialForOfflineNodeAndStillDeletes(t *testing.T) {
	ctx := context.Background()
	s := newReinstallService(t)

	node := seedReinstallNode(t, s)
	node.Status = model.StatusOffline
	if err := s.store.UpdateNode(ctx, node); err != nil {
		t.Fatalf("置为离线: %v", err)
	}

	route := &model.Route{
		Name: "要删掉的链路", Slug: "to-delete", Target: "203.0.113.9:443",
		Protocol: model.ProtocolTCP, Enabled: true, EntryPort: 10001,
		Hops: []model.RouteHop{{NodeID: node.ID, HopOrder: 0, RelayPort: 10001}},
	}
	if err := s.store.CreateRoute(ctx, route); err != nil {
		t.Fatalf("建链路: %v", err)
	}

	leftovers, err := s.DeleteRoute(ctx, route.ID)
	if err != nil {
		t.Fatalf("删除应当成功（机器没了也要删得掉）: %v", err)
	}

	// 删除必须真的发生，而不是因为清理失败就把链路留下。
	if _, err := s.store.RouteByID(ctx, route.ID); err == nil {
		t.Fatal("链路还在，删除没生效")
	}
	// 机器上的 realm 没被清掉这件事必须如实报出来，不能默默吞掉。
	if len(leftovers) != 1 {
		t.Fatalf("应当报出 1 条未清理项，实际 %d 条", len(leftovers))
	}
	if leftovers[0].NodeName != node.Name {
		t.Errorf("未清理项指向的节点不对: %q", leftovers[0].NodeName)
	}
}
