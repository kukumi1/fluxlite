package service

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/kukumi1/fluxlite/internal/agenthub"
	"github.com/kukumi1/fluxlite/internal/agentproto"
	"github.com/kukumi1/fluxlite/internal/ipgeo"
	"github.com/kukumi1/fluxlite/internal/model"
)

const (
	// OnlineWindow is how long an address counts as online after a
	// connection from it was last seen.
	OnlineWindow = 2 * time.Minute

	// entryPeersWait bounds one question to an entry machine's agent. The
	// answer is a read of two kernel tables.
	entryPeersWait = 5 * time.Second

	// hostResolveTTL is how long a resolved machine or landing name is
	// reused. Pages ask every few seconds; names change rarely.
	hostResolveTTL  = 10 * time.Minute
	hostResolveWait = 2 * time.Second
)

// What the panel knows about a route's entry: whether it can see who is
// connected there.
const (
	EntryPending  = "pending"  // not asked yet since the panel started
	EntryWatched  = "ok"       // the entry machine's agent answered
	EntryNoAgent  = "no_agent" // the entry machine has no connected agent
	EntryOutdated = "outdated" // its agent predates the question
	EntryFailed   = "failed"   // its agent could not answer
)

// endpoint is a port on a machine: a sing-box node, or what a route lands on.
type endpoint struct {
	node int64
	port int
}

// directSighting is a client the audit saw connect to a node. name is what
// the audit list calls the node, which for an inbound the panel did not
// create is the only name it has.
type directSighting struct {
	at   endpoint
	name string
	addr netip.Addr
}

// onlineIPs remembers which addresses were recently connected, and nothing
// longer than OnlineWindow. It is never written to the database.
//
// Two places see clients. A node's sing-box log names whoever connected to
// it, which for a node reached through a route is the route's last hop. The
// route's entry machine is the one place that sees that client itself, so
// its agent is asked who holds connections to the entry port.
type onlineIPs struct {
	mu      sync.Mutex
	direct  map[endpoint]map[netip.Addr]time.Time
	names   map[endpoint]string
	entry   map[int64]map[netip.Addr]time.Time
	states  map[int64]string
	changed bool

	hostsMu sync.Mutex
	hosts   map[string]resolvedHost
}

type resolvedHost struct {
	addrs []netip.Addr
	at    time.Time
}

func newOnlineIPs() *onlineIPs {
	return &onlineIPs{
		direct: map[endpoint]map[netip.Addr]time.Time{},
		names:  map[endpoint]string{},
		entry:  map[int64]map[netip.Addr]time.Time{},
		states: map[int64]string{},
		hosts:  map[string]resolvedHost{},
	}
}

// see records addr in set, reporting whether it was not there before.
func see(set map[netip.Addr]time.Time, addr netip.Addr, now time.Time) bool {
	_, known := set[addr]
	set[addr] = now
	return !known
}

// sawDirect is a no-op on a nil receiver: a Service assembled without one, as
// tests do, keeps no online view.
func (o *onlineIPs) sawDirect(sightings []directSighting, now time.Time) {
	if o == nil || len(sightings) == 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, s := range sightings {
		set := o.direct[s.at]
		if set == nil {
			set = map[netip.Addr]time.Time{}
			o.direct[s.at] = set
		}
		o.names[s.at] = s.name
		if see(set, s.addr, now) {
			o.changed = true
		}
	}
}

// sawEntry records one answer about a route's entry. An answer that could
// not be had changes only the state: the addresses seen before age out on
// their own.
func (o *onlineIPs) sawEntry(route int64, state string, addrs []netip.Addr, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.states[route] != state {
		o.states[route] = state
		o.changed = true
	}
	if len(addrs) == 0 {
		return
	}
	set := o.entry[route]
	if set == nil {
		set = map[netip.Addr]time.Time{}
		o.entry[route] = set
	}
	for _, a := range addrs {
		if see(set, a, now) {
			o.changed = true
		}
	}
}

// keepRoutes forgets routes no longer watched: deleted, stopped, or moved to
// another entry.
func (o *onlineIPs) keepRoutes(watched map[int64]bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for id := range o.states {
		if !watched[id] {
			delete(o.states, id)
			delete(o.entry, id)
			o.changed = true
		}
	}
}

// prune drops addresses not seen within the window.
func (o *onlineIPs) prune(now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	expire := func(set map[netip.Addr]time.Time) {
		for a, seen := range set {
			if now.Sub(seen) > OnlineWindow {
				delete(set, a)
				o.changed = true
			}
		}
	}
	for ep, set := range o.direct {
		if expire(set); len(set) == 0 {
			delete(o.direct, ep)
			delete(o.names, ep)
		}
	}
	for id, set := range o.entry {
		if expire(set); len(set) == 0 {
			delete(o.entry, id)
		}
	}
}

// takeChanged reports whether an address came or went, or a route's state
// moved, since it was last asked.
func (o *onlineIPs) takeChanged() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	changed := o.changed
	o.changed = false
	return changed
}

type onlineSnapshot struct {
	direct map[endpoint]map[netip.Addr]time.Time
	names  map[endpoint]string
	entry  map[int64]map[netip.Addr]time.Time
	states map[int64]string
}

// snapshot copies what is within the window at now.
func (o *onlineIPs) snapshot(now time.Time) onlineSnapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	fresh := func(set map[netip.Addr]time.Time) map[netip.Addr]time.Time {
		out := make(map[netip.Addr]time.Time, len(set))
		for a, seen := range set {
			if now.Sub(seen) <= OnlineWindow {
				out[a] = seen
			}
		}
		return out
	}
	snap := onlineSnapshot{
		direct: make(map[endpoint]map[netip.Addr]time.Time, len(o.direct)),
		names:  maps.Clone(o.names),
		entry:  make(map[int64]map[netip.Addr]time.Time, len(o.entry)),
		states: make(map[int64]string, len(o.states)),
	}
	for ep, set := range o.direct {
		snap.direct[ep] = fresh(set)
	}
	for id, set := range o.entry {
		snap.entry[id] = fresh(set)
	}
	for id, st := range o.states {
		snap.states[id] = st
	}
	return snap
}

// resolve returns a host's addresses, an address being its own. A failed
// lookup is remembered like a successful one, so a dead name is not asked
// for on every page refresh.
func (o *onlineIPs) resolve(ctx context.Context, host string) []netip.Addr {
	if host == "" {
		return nil
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr.Unmap()}
	}
	o.hostsMu.Lock()
	cached, ok := o.hosts[host]
	o.hostsMu.Unlock()
	if ok && time.Since(cached.at) < hostResolveTTL {
		return cached.addrs
	}
	rctx, cancel := context.WithTimeout(ctx, hostResolveWait)
	found, err := net.DefaultResolver.LookupNetIP(rctx, "ip", host)
	cancel()
	var addrs []netip.Addr
	if err == nil {
		for _, a := range found {
			addrs = append(addrs, a.Unmap())
		}
	}
	o.hostsMu.Lock()
	o.hosts[host] = resolvedHost{addrs: addrs, at: time.Now()}
	o.hostsMu.Unlock()
	return addrs
}

// CollectOnlinePeers asks each route entry's agent who is connected, and
// lets addresses not seen for OnlineWindow go.
func (s *Service) CollectOnlinePeers(ctx context.Context) error {
	routes, err := s.store.ListRoutes(ctx)
	if err != nil {
		return err
	}
	type entryPort struct {
		route int64
		port  int
	}
	byNode := map[int64][]entryPort{}
	watched := map[int64]bool{}
	for _, r := range routes {
		if !r.Enabled || len(r.Hops) == 0 {
			continue
		}
		watched[r.ID] = true
		byNode[r.Hops[0].NodeID] = append(byNode[r.Hops[0].NodeID], entryPort{route: r.ID, port: r.EntryPort})
	}
	s.online.keepRoutes(watched)

	var wg sync.WaitGroup
	for nodeID, entries := range byNode {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ports := make([]int, len(entries))
			for i, e := range entries {
				ports[i] = e.port
			}
			peers, state, err := s.askEntry(ctx, nodeID, ports)
			if errors.Is(err, errEntryBusy) {
				return
			}
			if err != nil {
				s.log.Debug("ask entry for its clients", "node", nodeID, "error", err)
			}
			now := time.Now()
			for _, e := range entries {
				s.online.sawEntry(e.route, state, peers[e.port], now)
			}
		}()
	}
	wg.Wait()

	s.online.prune(time.Now())
	s.publishOnlineChanges()
	return nil
}

// errEntryBusy means the agent had no room this round; the next one asks
// again, and nothing about the entry changed.
var errEntryBusy = errors.New("agent busy")

// askEntry asks a machine's agent who holds connections to its entry ports.
func (s *Service) askEntry(ctx context.Context, nodeID int64, ports []int) (map[int][]netip.Addr, string, error) {
	if s.agents == nil {
		return nil, EntryNoAgent, nil
	}
	ctx, cancel := context.WithTimeout(ctx, entryPeersWait)
	defer cancel()
	res, err := s.agents.hub.Send(ctx, nodeID, agentproto.Command{
		Name:  agentproto.CommandPeers,
		Peers: &agentproto.PeersRequest{Ports: ports},
	})
	switch {
	case errors.Is(err, agenthub.ErrOffline):
		return nil, EntryNoAgent, nil
	case err != nil:
		return nil, EntryFailed, err
	case res.Error == agentproto.ErrBusy:
		return nil, "", errEntryBusy
	case res.Error == agentproto.ErrUnsupported:
		return nil, EntryOutdated, nil
	case !res.OK || res.Peers == nil:
		return nil, EntryFailed, errors.New(cmp.Or(res.Error, "no peers in the answer"))
	}
	out := make(map[int][]netip.Addr, len(res.Peers.Ports))
	for port, addrs := range res.Peers.Ports {
		for _, a := range addrs {
			if addr, err := netip.ParseAddr(a); err == nil {
				out[port] = append(out[port], addr.Unmap())
			}
		}
	}
	return out, EntryWatched, nil
}

func (s *Service) publishOnlineChanges() {
	if s.online.takeChanged() {
		s.events.publishOnline()
	}
}

// UseIPGeo locates the online addresses with geo.
func (s *Service) UseIPGeo(geo *ipgeo.Locator) {
	s.geo = geo
}

// RefreshIPGeo fetches the address databases when they changed upstream.
func (s *Service) RefreshIPGeo(ctx context.Context) error {
	if s.geo == nil {
		return nil
	}
	return s.geo.Refresh(ctx)
}

// OnlinePeer is one address connected within OnlineWindow.
type OnlinePeer struct {
	IP       string    `json:"ip"`
	LastSeen time.Time `json:"last_seen"`
	ipgeo.Location
	// Machine names the panel machine the address belongs to: a hop handing
	// on a route's connection, not a client.
	Machine string `json:"machine,omitempty"`
	// Via names the route a node's client came in through, seen at that
	// route's entry. Empty for a client the node itself saw connect.
	Via string `json:"via,omitempty"`
	// Gateway marks a private or shared address that is not a panel
	// machine: a provider's NAT gateway that rewrote the source on the way
	// in, hiding whoever connected through it.
	Gateway bool `json:"gateway,omitempty"`
}

// RouteOnline is who is connected to a route's entry.
type RouteOnline struct {
	State string       `json:"state"`
	Peers []OnlinePeer `json:"peers"`
}

// OnlineIPs is the online view the pages show.
type OnlineIPs struct {
	WindowSec int                    `json:"window_sec"`
	Routes    map[int64]*RouteOnline `json:"routes"`
	// SingBox holds, per sing-box node, the clients that connected to it
	// directly and those that reached it through a route.
	SingBox map[int64][]OnlinePeer `json:"singbox"`
	// Clients is the same view turned around: one row per client address
	// with everything it is using, for reading the whole panel at once.
	Clients []OnlineClient `json:"clients"`
	// Blind lists the routes whose entry cannot say who is connected, so a
	// short client list is not mistaken for a complete one.
	Blind []BlindRoute `json:"blind"`
}

// OnlineClient is one client address and what it is connected to.
type OnlineClient struct {
	IP       string    `json:"ip"`
	LastSeen time.Time `json:"last_seen"`
	ipgeo.Location
	// Machine is set when the address is one of the panel's machines handing
	// on connections no route of the panel's accounts for, such as a relay
	// set up by hand. Its own clients cannot be seen from here.
	Machine string `json:"machine,omitempty"`
	// Gateway names the machine whose provider's NAT gateway the address
	// is. Everyone connecting to that machine directly arrives from it.
	Gateway string      `json:"gateway,omitempty"`
	Uses    []OnlineUse `json:"uses"`
}

// OnlineUse is one thing a client is connected to: a sing-box node, reached
// directly or through Route, or a route whose landing is not a node the
// panel manages.
type OnlineUse struct {
	Node string `json:"node,omitempty"`
	// Machine is the machine the node runs on.
	Machine  string    `json:"machine,omitempty"`
	Route    string    `json:"route,omitempty"`
	LastSeen time.Time `json:"last_seen"`
}

// BlindRoute is a route whose entry machine could not be asked.
type BlindRoute struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// OnlineIPs returns the addresses connected within OnlineWindow, per route
// entry and per sing-box node.
func (s *Service) OnlineIPs(ctx context.Context) (*OnlineIPs, error) {
	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	routes, err := s.store.ListRoutes(ctx)
	if err != nil {
		return nil, err
	}
	users, err := s.store.ListSingBoxUsers(ctx)
	if err != nil {
		return nil, err
	}

	machines := s.machineAddrs(ctx, nodes)
	byID := make(map[int64]*model.Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}
	snap := s.online.snapshot(time.Now())
	peer := func(addr netip.Addr, seen time.Time, via string) OnlinePeer {
		p := OnlinePeer{IP: addr.String(), LastSeen: seen.UTC(), Via: via}
		if n := machines[addr]; n != nil {
			p.Machine = n.Name
		} else if behindGateway(addr) {
			p.Gateway = true
			return p
		}
		if s.geo != nil {
			p.Location = s.geo.Lookup(addr)
		}
		return p
	}
	peersOf := func(set map[netip.Addr]time.Time, via string, into []OnlinePeer) []OnlinePeer {
		for a, seen := range set {
			into = append(into, peer(a, seen, via))
		}
		return into
	}

	out := &OnlineIPs{
		WindowSec: int(OnlineWindow / time.Second),
		Routes:    map[int64]*RouteOnline{},
		SingBox:   map[int64][]OnlinePeer{},
		Blind:     []BlindRoute{},
	}
	clients := onlineClients{}
	landings := map[endpoint][]*model.Route{}
	entryOf := map[string]string{}
	for _, r := range routes {
		if !r.Enabled || len(r.Hops) == 0 {
			continue
		}
		ro := &RouteOnline{State: cmp.Or(snap.states[r.ID], EntryPending), Peers: peersOf(snap.entry[r.ID], "", []OnlinePeer{})}
		sortPeers(ro.Peers)
		out.Routes[r.ID] = ro
		if n := byID[r.Hops[0].NodeID]; n != nil {
			entryOf[r.Name] = n.Name
		}
		for _, p := range ro.Peers {
			use := OnlineUse{Route: r.Name}
			if p.Gateway {
				clients.addGateway(p, entryOf[r.Name], use)
				continue
			}
			clients.add(p, use)
		}
		if ro.State != EntryWatched && ro.State != EntryPending {
			out.Blind = append(out.Blind, BlindRoute{Name: r.Name, State: ro.State})
		}
		if ep, ok := s.landing(ctx, r, byID, machines); ok {
			landings[ep] = append(landings[ep], r)
		}
	}
	// A node's clients are those its log saw plus those the entries of the
	// routes landing on it saw. A panel machine in its log is the last hop of
	// one of those routes, or else a relay the panel knows nothing about.
	nodePeers := func(ep endpoint) []OnlinePeer {
		peers := peersOf(snap.direct[ep], "", nil)
		for _, r := range landings[ep] {
			peers = peersOf(snap.entry[r.ID], r.Name, peers)
		}
		sortPeers(peers)
		return peers
	}
	routedHop := func(ep endpoint, p OnlinePeer) bool {
		hop := machines[netip.MustParseAddr(p.IP)]
		for _, r := range landings[ep] {
			if r.Hops[len(r.Hops)-1].NodeID == hop.ID {
				return true
			}
		}
		return false
	}
	noteUses := func(ep endpoint, name string, peers []OnlinePeer) {
		var machine string
		if n := byID[ep.node]; n != nil {
			machine = n.Name
		}
		for _, p := range peers {
			use := OnlineUse{Node: name, Machine: machine, Route: p.Via}
			switch {
			case p.Gateway && p.Via != "":
				clients.addGateway(p, entryOf[p.Via], use)
			case p.Gateway:
				clients.addGateway(p, machine, use)
			case p.Machine != "" && p.Via == "" && !routedHop(ep, p):
				clients.addHop(p, use)
			default:
				clients.add(p, use)
			}
		}
	}

	managed := map[endpoint]bool{}
	for _, u := range users {
		ep := endpoint{node: u.NodeID, port: u.Port}
		managed[ep] = true
		peers := nodePeers(ep)
		if len(peers) > 0 {
			out.SingBox[u.ID] = peers
		}
		noteUses(ep, u.Name, peers)
	}
	// Inbounds the panel did not create are audited all the same, and their
	// clients are as much online as anyone's.
	for ep, set := range snap.direct {
		if managed[ep] || len(set) == 0 {
			continue
		}
		noteUses(ep, cmp.Or(snap.names[ep], strconv.Itoa(ep.port)), nodePeers(ep))
	}
	out.Clients = clients.list()
	return out, nil
}

// onlineClients gathers the uses of each client address. The panel's own
// machines are hops, not clients, and are left out unless nothing else
// explains them; so are the gateways that hide clients.
type onlineClients map[string]*OnlineClient

func (c onlineClients) add(p OnlinePeer, use OnlineUse) {
	if p.Machine == "" && !p.Gateway {
		c.put(p.IP, p, use)
	}
}

// addHop lists a panel machine relaying connections no route accounts for,
// so the node it relays to does not look unused.
func (c onlineClients) addHop(p OnlinePeer, use OnlineUse) {
	c.put(p.IP, p, use).Machine = p.Machine
}

// addGateway lists the gateway in front of machine. Providers reuse the
// same private ranges, so one address on two machines is two gateways.
func (c onlineClients) addGateway(p OnlinePeer, machine string, use OnlineUse) {
	c.put(machine+"/"+p.IP, p, use).Gateway = machine
}

func (c onlineClients) put(key string, p OnlinePeer, use OnlineUse) *OnlineClient {
	client := c[key]
	if client == nil {
		client = &OnlineClient{IP: p.IP, Location: p.Location}
		c[key] = client
	}
	if p.LastSeen.After(client.LastSeen) {
		client.LastSeen = p.LastSeen
	}
	use.LastSeen = p.LastSeen
	client.Uses = append(client.Uses, use)
	return client
}

// list orders the clients by when they were last seen. A client seen at a
// route's entry and again on the node that route lands on is one use, named
// by the node; the route alone stays only where it lands somewhere else.
func (c onlineClients) list() []OnlineClient {
	out := make([]OnlineClient, 0, len(c))
	for _, client := range c {
		reached := map[string]bool{}
		for _, u := range client.Uses {
			if u.Node != "" && u.Route != "" {
				reached[u.Route] = true
			}
		}
		uses := client.Uses[:0]
		for _, u := range client.Uses {
			if u.Node != "" || !reached[u.Route] {
				uses = append(uses, u)
			}
		}
		slices.SortFunc(uses, func(a, b OnlineUse) int {
			if c := b.LastSeen.Compare(a.LastSeen); c != 0 {
				return c
			}
			return cmp.Or(cmp.Compare(a.Node, b.Node), cmp.Compare(a.Route, b.Route))
		})
		client.Uses = uses
		out = append(out, *client)
	}
	slices.SortFunc(out, func(a, b OnlineClient) int {
		if c := b.LastSeen.Compare(a.LastSeen); c != 0 {
			return c
		}
		return cmp.Or(cmp.Compare(a.IP, b.IP), cmp.Compare(a.Gateway, b.Gateway))
	})
	return out
}

// sortPeers puts the most recently seen first.
func sortPeers(peers []OnlinePeer) {
	slices.SortFunc(peers, func(a, b OnlinePeer) int {
		if c := b.LastSeen.Compare(a.LastSeen); c != 0 {
			return c
		}
		return cmp.Compare(a.IP, b.IP)
	})
}

// machineAddrs maps every address the panel's machines are known by to the
// machine. A NAT machine leaving from an address it was not entered with
// is not in it: nothing the panel stores names that address.
func (s *Service) machineAddrs(ctx context.Context, nodes []*model.Node) map[netip.Addr]*model.Node {
	out := map[netip.Addr]*model.Node{}
	for _, n := range nodes {
		for _, host := range []string{n.Host, n.IPv6Address, n.IPv6Entry} {
			for _, a := range s.online.resolve(ctx, host) {
				if _, taken := out[a]; !taken {
					out[a] = n
				}
			}
		}
	}
	return out
}

// landing finds the machine port a route delivers to, when that is one of
// the panel's machines. A loopback target is on the route's last hop.
func (s *Service) landing(ctx context.Context, r *model.Route, byID map[int64]*model.Node, machines map[netip.Addr]*model.Node) (endpoint, bool) {
	host, portText, err := net.SplitHostPort(r.Target)
	if err != nil {
		return endpoint{}, false
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return endpoint{}, false
	}
	last := r.Hops[len(r.Hops)-1].NodeID
	if host == "localhost" {
		return endpoint{node: last, port: port}, byID[last] != nil
	}
	if addr, err := netip.ParseAddr(host); err == nil && addr.Unmap().IsLoopback() {
		return endpoint{node: last, port: port}, byID[last] != nil
	}
	for _, n := range byID {
		if n.Host == host {
			return endpoint{node: n.ID, port: port}, true
		}
	}
	for _, a := range s.online.resolve(ctx, host) {
		if n := machines[a]; n != nil {
			return endpoint{node: n.ID, port: port}, true
		}
	}
	return endpoint{}, false
}

// sharedAddressSpace is the carrier-grade NAT range (RFC 6598), which
// netip does not count as private.
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

// behindGateway reports an address no client connects from over the
// internet: a NAT gateway or relay inside the provider's network stands
// between the client and the machine.
func behindGateway(addr netip.Addr) bool {
	return addr.IsPrivate() || addr.IsLinkLocalUnicast() || sharedAddressSpace.Contains(addr)
}
