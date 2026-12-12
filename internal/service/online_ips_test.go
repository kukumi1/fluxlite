package service

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kukumi1/fluxlite/internal/agentproto"
	"github.com/kukumi1/fluxlite/internal/audit"
	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/store"
)

func onlineTestService(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	st, svc := newTestLookup(t)
	svc.log = slog.New(slog.DiscardHandler)
	svc.events = newLiveEvents()
	svc.online = newOnlineIPs()
	svc.EnableAgents("test")
	return st, svc
}

func onlineNode(t *testing.T, st *store.Store, name, host string) *model.Node {
	t.Helper()
	n := &model.Node{
		Name: name, Host: host, SSHPort: 22, SSHUser: "root",
		AuthType: model.AuthPassword, AuthSecret: []byte("x"),
		PortStart: 10000, PortEnd: 65535,
	}
	if err := st.CreateNode(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	return n
}

// connectAgent connects a stand-in agent for node that answers every peers
// question with answer, or as an agent from before the question existed.
func connectAgent(t *testing.T, st *store.Store, svc *Service, node *model.Node, answer map[int][]string, outdated bool) {
	t.Helper()
	ctx := context.Background()
	token := "token-" + node.Name
	if err := st.PutNodeAgent(ctx, node.ID, hashAgentToken(token)); err != nil {
		t.Fatal(err)
	}
	panel := httptest.NewServer(http.HandlerFunc(svc.ServeAgent))
	t.Cleanup(panel.Close)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(panel.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	if err := wsjson.Write(ctx, conn, agentproto.Message{Type: agentproto.TypeHello, Hello: &agentproto.Hello{Version: "test", Arch: "amd64"}}); err != nil {
		t.Fatal(err)
	}
	var welcome agentproto.Message
	if err := wsjson.Read(ctx, conn, &welcome); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			var msg agentproto.Message
			if err := wsjson.Read(context.Background(), conn, &msg); err != nil {
				return
			}
			if msg.Command == nil {
				continue
			}
			res := agentproto.Result{ID: msg.Command.ID}
			if outdated || msg.Command.Name != agentproto.CommandPeers {
				res.Error = agentproto.ErrUnsupported
			} else {
				res.OK, res.Peers = true, &agentproto.PeersReport{Ports: answer}
			}
			if err := wsjson.Write(context.Background(), conn, agentproto.Message{Type: agentproto.TypeResult, Result: &res}); err != nil {
				return
			}
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := svc.agents.hub.Session(node.ID); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("agent did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func createRoute(t *testing.T, st *store.Store, name, target string, port int, hops ...*model.Node) *model.Route {
	t.Helper()
	r := &model.Route{Name: name, Slug: name, Target: target, Protocol: model.ProtocolTCP, Enabled: true, EntryPort: port}
	for i, n := range hops {
		r.Hops = append(r.Hops, model.RouteHop{HopOrder: i, NodeID: n.ID, RelayPort: port + i*1000})
	}
	if err := st.CreateRoute(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return r
}

func peerIPs(peers []OnlinePeer) map[string]OnlinePeer {
	out := map[string]OnlinePeer{}
	for _, p := range peers {
		out[p.IP] = p
	}
	return out
}

// 成都连 HK 入口，经 HK 转到台湾落地：台湾的 sing-box 只看得到 HK，成都的地址要从
// HK 的 agent 那里拿，再按链路的落地端口挂到台湾那个节点上。
func TestOnlineIPsJoinTheEntryToTheLandingNode(t *testing.T) {
	ctx := context.Background()
	st, svc := onlineTestService(t)
	hk := onlineNode(t, st, "wawo-hk", "192.0.2.1")
	tw := onlineNode(t, st, "tw", "192.0.2.3")
	jp := onlineNode(t, st, "jp", "192.0.2.4")
	viaHK := createRoute(t, st, "cd-hk-tw", "192.0.2.3:20001", 10071, hk)
	viaJP := createRoute(t, st, "sh-jp-tw", "192.0.2.3:20002", 10072, jp)
	createRoute(t, st, "hk-xui", "198.51.100.9:443", 10073, hk)
	now := time.Now()
	first := &model.SingBoxUser{NodeID: tw.ID, Name: "甲", Protocol: model.SingBoxSS2022, Port: 20001, Source: model.SingBoxManaged, Enabled: true, PeriodStartedAt: now, PeriodEndsAt: now.Add(time.Hour), PeriodDays: 30}
	second := &model.SingBoxUser{NodeID: tw.ID, Name: "乙", Protocol: model.SingBoxSS2022, Port: 20002, Source: model.SingBoxManaged, Enabled: true, PeriodStartedAt: now, PeriodEndsAt: now.Add(time.Hour), PeriodDays: 30}
	for _, u := range []*model.SingBoxUser{first, second} {
		if err := st.CreateSingBoxUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}

	connectAgent(t, st, svc, hk, map[int][]string{10071: {"125.69.1.69"}, 10073: {"125.69.1.69"}}, false)
	connectAgent(t, st, svc, jp, map[int][]string{10072: {"117.136.0.1"}}, false)
	if err := svc.CollectOnlinePeers(ctx); err != nil {
		t.Fatal(err)
	}
	svc.online.sawDirect([]directSighting{
		{at: endpoint{node: tw.ID, port: 20001}, addr: netip.MustParseAddr("192.0.2.1")},
		{at: endpoint{node: tw.ID, port: 20001}, addr: netip.MustParseAddr("61.139.2.69")},
	}, time.Now())

	view, err := svc.OnlineIPs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if ro := view.Routes[viaHK.ID]; ro == nil || ro.State != EntryWatched || len(ro.Peers) != 1 || ro.Peers[0].IP != "125.69.1.69" {
		t.Fatalf("hk route = %+v", ro)
	}
	if ro := view.Routes[viaJP.ID]; ro == nil || len(ro.Peers) != 1 || ro.Peers[0].IP != "117.136.0.1" {
		t.Fatalf("jp route = %+v", ro)
	}

	got := peerIPs(view.SingBox[first.ID])
	if len(got) != 3 {
		t.Fatalf("甲's node peers = %+v", view.SingBox[first.ID])
	}
	if p := got["125.69.1.69"]; p.Via != "cd-hk-tw" || p.Machine != "" {
		t.Fatalf("the client behind the route = %+v", p)
	}
	if p := got["61.139.2.69"]; p.Via != "" || p.Machine != "" {
		t.Fatalf("the direct client = %+v", p)
	}
	if p := got["192.0.2.1"]; p.Machine != "wawo-hk" {
		t.Fatalf("the relay hop must be named as the machine it is, got %+v", p)
	}

	other := view.SingBox[second.ID]
	if len(other) != 1 || other[0].IP != "117.136.0.1" || other[0].Via != "sh-jp-tw" {
		t.Fatalf("乙's node must only show 乙's route: %+v", other)
	}

	// 汇总表：一个 IP 一行。经链路到节点的那次只算节点一次，链路落地不是节点的
	// （hk-xui 落到别人的 x-ui）单独列出；中转机不是客户端，不出现。
	clients := map[string]OnlineClient{}
	for _, c := range view.Clients {
		clients[c.IP] = c
	}
	if len(clients) != 3 {
		t.Fatalf("clients = %+v", view.Clients)
	}
	uses := func(ip string) []string {
		var out []string
		for _, u := range clients[ip].Uses {
			out = append(out, u.Machine+"/"+u.Node+"/"+u.Route)
		}
		slices.Sort(out)
		return out
	}
	if got := uses("125.69.1.69"); !slices.Equal(got, []string{"//hk-xui", "tw/甲/cd-hk-tw"}) {
		t.Fatalf("成都 uses = %v", got)
	}
	if got := uses("61.139.2.69"); !slices.Equal(got, []string{"tw/甲/"}) {
		t.Fatalf("direct client uses = %v", got)
	}
	if got := uses("117.136.0.1"); !slices.Equal(got, []string{"tw/乙/sh-jp-tw"}) {
		t.Fatalf("乙 uses = %v", got)
	}
	if len(view.Blind) != 0 {
		t.Fatalf("every entry answered, blind = %+v", view.Blind)
	}
}

func TestOnlineIPsSayWhyAnEntryIsNotVisible(t *testing.T) {
	ctx := context.Background()
	st, svc := onlineTestService(t)
	bare := onlineNode(t, st, "bare", "192.0.2.10")
	old := onlineNode(t, st, "old", "192.0.2.11")
	land := onlineNode(t, st, "land", "192.0.2.12")
	noAgent := createRoute(t, st, "no-agent", "192.0.2.12:20001", 10071, bare, land)
	outdated := createRoute(t, st, "outdated", "192.0.2.12:20002", 10072, old, land)
	stopped := createRoute(t, st, "stopped", "192.0.2.12:20003", 10073, bare, land)
	stopped.Enabled = false
	if err := st.UpdateRoute(ctx, stopped); err != nil {
		t.Fatal(err)
	}
	connectAgent(t, st, svc, old, nil, true)

	view, err := svc.OnlineIPs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st := view.Routes[noAgent.ID].State; st != EntryPending {
		t.Fatalf("before the first round state = %q", st)
	}
	if err := svc.CollectOnlinePeers(ctx); err != nil {
		t.Fatal(err)
	}
	view, err = svc.OnlineIPs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st := view.Routes[noAgent.ID].State; st != EntryNoAgent {
		t.Fatalf("entry without an agent: %q", st)
	}
	if st := view.Routes[outdated.ID].State; st != EntryOutdated {
		t.Fatalf("entry with an old agent: %q", st)
	}
	if _, ok := view.Routes[stopped.ID]; ok {
		t.Fatal("a stopped route has nobody to show")
	}
	blind := map[string]string{}
	for _, b := range view.Blind {
		blind[b.Name] = b.State
	}
	if len(blind) != 2 || blind["no-agent"] != EntryNoAgent || blind["outdated"] != EntryOutdated {
		t.Fatalf("blind = %+v", view.Blind)
	}
}

func TestOnlineAddressesExpire(t *testing.T) {
	o := newOnlineIPs()
	ep := endpoint{node: 1, port: 20001}
	long := time.Now().Add(-OnlineWindow - time.Second)
	o.sawDirect([]directSighting{{at: ep, addr: netip.MustParseAddr("61.139.2.69")}}, long)
	o.sawEntry(7, EntryWatched, []netip.Addr{netip.MustParseAddr("125.69.1.69")}, long)
	if !o.takeChanged() {
		t.Fatal("new addresses must count as a change")
	}

	o.sawDirect([]directSighting{{at: ep, addr: netip.MustParseAddr("61.139.2.69")}}, time.Now())
	if o.takeChanged() {
		t.Fatal("seeing a known address again is not a change worth pushing")
	}
	if snap := o.snapshot(time.Now()); len(snap.entry[7]) != 0 || len(snap.direct[ep]) != 1 {
		t.Fatalf("snapshot must hold only the window: %+v", snap)
	}

	o.prune(time.Now())
	if !o.takeChanged() {
		t.Fatal("an address going away must count as a change")
	}
	if _, ok := o.entry[7]; ok {
		t.Fatal("expired entry addresses were kept")
	}

	o.keepRoutes(map[int64]bool{})
	if _, ok := o.states[7]; ok || !o.takeChanged() {
		t.Fatal("a route no longer watched must be forgotten")
	}
}

func TestAuditNotesTheClientOfAKnownInbound(t *testing.T) {
	a := newConnAudit()
	node := &model.Node{ID: 3, Name: "tw"}
	src := &logSource{nodes: []*auditNode{{name: "tw:20001", port: 20001, tag: "ss-in", typ: "shadowsocks"}}}

	a.noteClient(node, src, audit.Conn{From: "[::ffff:61.139.2.69]:5555", InboundType: "shadowsocks", Inbound: "ss-in", To: "example.com:443"})
	a.noteClient(node, src, audit.Conn{From: "203.0.113.5:1", InboundType: "vless", Inbound: "other", To: "example.com:443"})
	a.noteClient(node, src, audit.Conn{InboundType: "shadowsocks", Inbound: "ss-in", To: "example.com:443"})
	a.noteClient(node, src, audit.Conn{From: "127.0.0.1:40000", InboundType: "shadowsocks", Inbound: "ss-in", To: "example.com:443"})

	want := directSighting{at: endpoint{node: 3, port: 20001}, name: "tw:20001", addr: netip.MustParseAddr("61.139.2.69")}
	if len(a.seen) != 1 || a.seen[0] != want {
		t.Fatalf("seen = %+v, want only %+v", a.seen, want)
	}
}

// 机器上另装的 sing-box（不是面板建的节点）照样有人在用：客户端要列出来，挂在
// 访问记录里的那个名字下；经链路落到它的，入口看到的真实客户端也合到它名下。
// 面板里的机器手动转过来、又没有对应链路的，单列出来，说明背后的人看不到。
func TestOnlineIPsListClientsOfInboundsThePanelDidNotCreate(t *testing.T) {
	ctx := context.Background()
	st, svc := onlineTestService(t)
	hk := onlineNode(t, st, "hk", "192.0.2.1")
	fac := onlineNode(t, st, "FAC-TW", "192.0.2.3")
	cn := onlineNode(t, st, "cn-relay", "192.0.2.5")
	createRoute(t, st, "cd-hk-fac", "192.0.2.3:21342", 10071, hk)
	connectAgent(t, st, svc, hk, map[int][]string{10071: {"125.69.1.69"}}, false)
	if err := svc.CollectOnlinePeers(ctx); err != nil {
		t.Fatal(err)
	}
	svc.online.sawDirect([]directSighting{
		{at: endpoint{node: fac.ID, port: 21343}, name: "FAC-TW:21343", addr: netip.MustParseAddr("61.139.2.69")},
		{at: endpoint{node: fac.ID, port: 21343}, name: "FAC-TW:21343", addr: netip.MustParseAddr("192.0.2.5")},
		{at: endpoint{node: fac.ID, port: 21342}, name: "FAC-TW:21342", addr: netip.MustParseAddr("192.0.2.1")},
	}, time.Now())

	view, err := svc.OnlineIPs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.SingBox) != 0 {
		t.Fatalf("no panel node, nothing per node: %+v", view.SingBox)
	}
	clients := map[string]OnlineClient{}
	for _, c := range view.Clients {
		clients[c.IP] = c
	}
	if len(clients) != 3 {
		t.Fatalf("clients = %+v", view.Clients)
	}
	direct := clients["61.139.2.69"]
	if direct.Machine != "" || len(direct.Uses) != 1 || direct.Uses[0] != (OnlineUse{Node: "FAC-TW:21343", Machine: "FAC-TW", LastSeen: direct.LastSeen}) {
		t.Fatalf("direct client of the hand-made inbound = %+v", direct)
	}
	routed := clients["125.69.1.69"]
	if len(routed.Uses) != 1 || routed.Uses[0].Node != "FAC-TW:21342" || routed.Uses[0].Route != "cd-hk-fac" {
		t.Fatalf("the route's client must land on the inbound, not stand alone: %+v", routed)
	}
	if hop := clients["192.0.2.5"]; hop.Machine != cn.Name || len(hop.Uses) != 1 || hop.Uses[0].Node != "FAC-TW:21343" {
		t.Fatalf("a machine relaying without a route = %+v", hop)
	}
	if _, ok := clients["192.0.2.1"]; ok {
		t.Fatal("the last hop of a route is not a client")
	}
}

// NAT 机的机器商把来源改写成自己网关的内网地址：那不是客户端，单列成「某台机器
// 的 NAT 网关」，不算在线 IP；两家机器商用同一个内网地址时是两个网关。
func TestOnlineIPsListNATGatewaysApartFromClients(t *testing.T) {
	ctx := context.Background()
	st, svc := onlineTestService(t)
	fac := onlineNode(t, st, "FAC-TW", "192.0.2.3")
	legend := onlineNode(t, st, "Legend-SG", "192.0.2.6")
	now := time.Now()
	managed := &model.SingBoxUser{NodeID: legend.ID, Name: "丙", Protocol: model.SingBoxSS2022, Port: 21003, Source: model.SingBoxManaged, Enabled: true, PeriodStartedAt: now, PeriodEndsAt: now.Add(time.Hour), PeriodDays: 30}
	if err := st.CreateSingBoxUser(ctx, managed); err != nil {
		t.Fatal(err)
	}
	svc.online.sawDirect([]directSighting{
		{at: endpoint{node: fac.ID, port: 21343}, name: "FAC-TW:21343", addr: netip.MustParseAddr("192.168.20.100")},
		{at: endpoint{node: legend.ID, port: 21003}, name: "丙", addr: netip.MustParseAddr("192.168.20.100")},
		{at: endpoint{node: legend.ID, port: 21003}, name: "丙", addr: netip.MustParseAddr("100.64.1.1")},
		{at: endpoint{node: legend.ID, port: 21003}, name: "丙", addr: netip.MustParseAddr("61.139.2.69")},
	}, now)

	view, err := svc.OnlineIPs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	peers := peerIPs(view.SingBox[managed.ID])
	if p := peers["100.64.1.1"]; !p.Gateway || p.Region != "" {
		t.Fatalf("a shared address must read as a gateway: %+v", p)
	}
	if p := peers["61.139.2.69"]; p.Gateway {
		t.Fatalf("a public address is a client: %+v", p)
	}

	gateways := map[string]OnlineClient{}
	var people []string
	for _, c := range view.Clients {
		if c.Gateway != "" {
			gateways[c.Gateway+"/"+c.IP] = c
		} else {
			people = append(people, c.IP)
		}
	}
	if !slices.Equal(people, []string{"61.139.2.69"}) {
		t.Fatalf("clients = %v, gateways must not count", people)
	}
	if len(gateways) != 3 {
		t.Fatalf("gateways = %+v", gateways)
	}
	if g := gateways["FAC-TW/192.168.20.100"]; len(g.Uses) != 1 || g.Uses[0].Node != "FAC-TW:21343" {
		t.Fatalf("FAC-TW's gateway = %+v", g)
	}
	if g := gateways["Legend-SG/192.168.20.100"]; len(g.Uses) != 1 || g.Uses[0].Node != "丙" {
		t.Fatalf("the same address in front of another machine is another gateway: %+v", g)
	}
}
