// Package service orchestrates the storage, planning, deployment and
// verification layers into the operations the API exposes.
package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kukumi1/fluxlite/internal/applier"
	"github.com/kukumi1/fluxlite/internal/cryptox"
	"github.com/kukumi1/fluxlite/internal/ipgeo"
	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/planner"
	"github.com/kukumi1/fluxlite/internal/prober"
	"github.com/kukumi1/fluxlite/internal/sshx"
	"github.com/kukumi1/fluxlite/internal/store"
	"github.com/kukumi1/fluxlite/internal/verifier"
)

var (
	ErrNodeInUse = errors.New("node is still referenced")
	// ErrNodeUnreachable means a node could not be cleaned up before deletion
	// because the panel cannot reach it.
	ErrNodeUnreachable = errors.New("node cannot be reached")
	ErrProbeFirst      = errors.New("node must be probed before it can carry a route")
	ErrRouteNeedsHops  = errors.New("route needs at least one hop")
)

// Service is the application core.
type Service struct {
	store    *store.Store
	sealer   *cryptox.Sealer
	pool     *sshx.Pool
	applier  *applier.Applier
	verifier *verifier.Verifier
	realm    applier.RealmSource
	log      *slog.Logger
	audit    *connAudit
	events   *liveEvents
	online   *onlineIPs
	// geo locates online addresses; nil leaves them unlocated.
	geo *ipgeo.Locator
	// agents is nil until EnableAgents; without it agents cannot connect.
	agents *agentState

	// Serialize pending ticket edits with consumption, never the SSH probe.
	enrollMu sync.Mutex

	// Adoption briefly stops a node's shared service. This low-frequency
	// operation is serialized across the panel rather than keeping unbounded
	// per-node locks, so both duplicate users and different fragments are safe.
	subscriptionLocksMu sync.Mutex
	subscriptionLocks   map[int64]*subscriptionLock
	singBoxAdoptionOnce sync.Once
	singBoxAdoptionGate chan struct{}

	reach  reachability
	alerts alertTracker
	levels levelTracker
}

func New(st *store.Store, sealer *cryptox.Sealer, pool *sshx.Pool, ap *applier.Applier, vf *verifier.Verifier, realm applier.RealmSource, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{store: st, sealer: sealer, pool: pool, applier: ap, verifier: vf, realm: realm, log: log, audit: newConnAudit(), events: newLiveEvents(), online: newOnlineIPs()}
}

// NodeInput is the client-supplied description of a node.
type NodeInput struct {
	Name      string         `json:"name"`
	Host      string         `json:"host"`
	SSHPort   int            `json:"ssh_port"`
	SSHUser   string         `json:"ssh_user"`
	AuthType  model.AuthType `json:"auth_type"`
	Secret    string         `json:"secret"`
	ViaNodeID *int64         `json:"via_node_id"`
	PortStart int            `json:"port_start"`
	PortEnd   int            `json:"port_end"`
	SkipUDP   bool           `json:"skip_udp_probe"`

	// IPv6Entry is the public IPv6 address the provider forwards to this node,
	// for NAT boxes whose own IPv6 is private. Empty means none, or that the
	// node holds its own public IPv6 and the probe will find it.
	IPv6Entry string `json:"ipv6_entry"`
}

var (
	// ErrIPv6Unprobed means the node's address families are not known yet.
	// Enabling IPv6 entry on a guess would rewrite the listen address of every
	// relay on the node, and realm cannot reload — so a wrong guess costs every
	// live connection there.
	ErrIPv6Unprobed = errors.New("请先探测该节点，面板还不知道它支不支持 IPv6")

	// ErrIPv6Unavailable means binding [::] here would not serve both families:
	// either the node has no global IPv6 address, or net.ipv6.bindv6only is 1,
	// in which case the switch would take IPv4 entry away from every existing
	// route on the node.
	ErrIPv6Unavailable = errors.New("该节点无法用一个监听同时服务 IPv4 和 IPv6（没有全局 IPv6 地址，或 net.ipv6.bindv6only 不是 0）")
)

var (
	ErrIPv6EntryInvalid   = errors.New("IPv6 入口地址格式不对，应当是一个 IPv6 地址，例如 2400:c620:22:282::10")
	ErrIPv6EntryNotPublic = errors.New("IPv6 入口地址必须是公网地址；fc00::/7（如 fd91:…）、fe80:: 这类是内网或链路本地地址，外面连不到")
	ErrIPv6EntryInUse     = errors.New("还有 IPv6 链路以这台机器为入口，而它自己没有公网 IPv6；清空入口地址会让那些链路静默收不到流量，请先关掉它们的 IPv6 入口")
)

// normalizeIPv6Entry checks an operator-typed IPv6 entry and returns it in
// canonical form. Brackets are tolerated because the address is so often
// copied out of a "[addr]:port" string.
func normalizeIPv6Entry(raw string) (string, error) {
	s := strings.Trim(strings.TrimSpace(raw), "[]")
	if s == "" {
		return "", nil
	}
	ip := net.ParseIP(s)
	if ip == nil || ip.To4() != nil {
		return "", ErrIPv6EntryInvalid
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return "", ErrIPv6EntryNotPublic
	}
	return ip.String(), nil
}

// allowListenIPv6 guards turning IPv6 entry on for a route.
//
// The node checked is the entry hop's, because that is the only hop that binds
// the IPv6 wildcard. Only the transition is checked, never the steady state: a
// node that loses its IPv6 later must not have every unrelated edit to the
// route rejected because of a flag set months ago, and realm failing to bind is
// visible on its own.
func allowListenIPv6(entry *model.Node, was, want bool) error {
	if !want || was {
		return nil
	}
	if entry.IPv6Reachable() {
		return nil
	}
	if entry.IPv6Capable == nil {
		return ErrIPv6Unprobed
	}
	return ErrIPv6Unavailable
}

// checkCredential refuses a key the panel could never log in with, while
// the operator is still looking at the form, rather than at the first
// connection. A public key pasted for the private one is the usual mistake.
func checkCredential(kind model.AuthType, secret string) error {
	if kind != model.AuthKey {
		return nil
	}
	trimmed := strings.TrimSpace(secret)
	for _, prefix := range []string{"ssh-", "ecdsa-sha2-", "sk-"} {
		if strings.HasPrefix(trimmed, prefix) {
			return errors.New("填的是公钥（" + prefix + "… 开头的那一行）；这里要填私钥，即 -----BEGIN … PRIVATE KEY----- 开头的整段")
		}
	}
	if _, err := ssh.ParsePrivateKey([]byte(trimmed + "\n")); err != nil {
		var protected *ssh.PassphraseMissingError
		if errors.As(err, &protected) {
			return errors.New("这把私钥设了密码，面板用不了；换一把没有密码的私钥，或改用密码登录")
		}
		return errors.New("私钥读不出来，请粘贴 -----BEGIN … PRIVATE KEY----- 到 -----END … PRIVATE KEY----- 的完整内容：" + err.Error())
	}
	return nil
}

// CreateNode stores a node with its credential encrypted at rest.
func (s *Service) CreateNode(ctx context.Context, in NodeInput) (*model.Node, error) {
	if err := model.ValidateDisplayName(in.Name); err != nil {
		return nil, err
	}
	if in.Secret == "" {
		return nil, errors.New("credential must not be empty")
	}
	if err := checkCredential(in.AuthType, in.Secret); err != nil {
		return nil, err
	}
	sealed, err := s.sealer.Seal([]byte(in.Secret))
	if err != nil {
		return nil, fmt.Errorf("seal credential: %w", err)
	}

	node := &model.Node{
		Name:         in.Name,
		Host:         in.Host,
		SSHPort:      in.SSHPort,
		SSHUser:      in.SSHUser,
		AuthType:     in.AuthType,
		AuthSecret:   sealed,
		ViaNodeID:    in.ViaNodeID,
		PortStart:    in.PortStart,
		PortEnd:      in.PortEnd,
		SkipUDPProbe: in.SkipUDP,
		Status:       model.StatusUnknown,
	}
	entry, err := normalizeIPv6Entry(in.IPv6Entry)
	if err != nil {
		return nil, err
	}
	node.IPv6Entry = entry
	if err := s.store.CreateNode(ctx, node); err != nil {
		return nil, err
	}
	return node, nil
}

// UpdateNode changes a node's connection details. An empty secret keeps the
// stored credential.
func (s *Service) UpdateNode(ctx context.Context, id int64, in NodeInput) (*model.Node, error) {
	node, err := s.store.NodeByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Name) == "" {
		in.Name = node.Name
	}
	if err := model.ValidateDisplayName(in.Name); err != nil {
		return nil, err
	}
	if in.ViaNodeID != nil && *in.ViaNodeID == id {
		return nil, model.ErrNodeSelfVia
	}

	// A changed address invalidates the pinned host key: the operator is
	// pointing at a different machine, so trust must be established again.
	if node.Host != in.Host || node.SSHPort != in.SSHPort {
		node.HostKey = ""
	}

	node.Name = in.Name
	node.Host = in.Host
	node.SSHPort = in.SSHPort
	node.SSHUser = in.SSHUser
	node.ViaNodeID = in.ViaNodeID
	node.PortStart = in.PortStart
	node.PortEnd = in.PortEnd
	node.SkipUDPProbe = in.SkipUDP

	entry, err := normalizeIPv6Entry(in.IPv6Entry)
	if err != nil {
		return nil, err
	}
	if entry == "" && node.IPv6Entry != "" && !(node.IPv6Capable != nil && *node.IPv6Capable) {
		inUse, err := s.ipv6EntryInUse(ctx, id)
		if err != nil {
			return nil, err
		}
		if inUse {
			return nil, ErrIPv6EntryInUse
		}
	}
	node.IPv6Entry = entry

	if in.Secret != "" {
		if !in.AuthType.Valid() {
			return nil, model.ErrNodeAuthType
		}
		if err := checkCredential(in.AuthType, in.Secret); err != nil {
			return nil, err
		}
		sealed, err := s.sealer.Seal([]byte(in.Secret))
		if err != nil {
			return nil, fmt.Errorf("seal credential: %w", err)
		}
		node.AuthType, node.AuthSecret = in.AuthType, sealed
	}

	if err := s.store.UpdateNode(ctx, node); err != nil {
		return nil, err
	}
	return node, nil
}

// RunNodeCommand runs the signed bridge's installer on a managed node.
// Keep output separate from errors: installer logs can contain credentials.
func (s *Service) RunNodeCommand(ctx context.Context, nodeID int64, command string) (string, error) {
	node, err := s.store.NodeByID(ctx, nodeID)
	if err != nil {
		return "", err
	}
	client, err := s.pool.Get(ctx, node)
	if err != nil {
		return "", err
	}
	result, err := sshx.Run(ctx, client.Client, command)
	if err != nil {
		return "", err
	}
	output := result.Stdout + result.Stderr
	if result.ExitCode != 0 {
		return output, fmt.Errorf("remote command exited %d", result.ExitCode)
	}
	return output, nil
}

// nodeReachWait bounds the check that a node can be cleaned up before it is
// deleted. A machine that is gone should be reported quickly, not after the
// full dial timeout.
const nodeReachWait = 10 * time.Second

// DeleteNode removes a node once nothing references it. What the panel put on
// the machine — its sing-box nodes and its agent — is removed first, which
// needs the machine reachable. With force, only the panel's record goes: for
// a machine that no longer exists, there is nothing left to clean.
func (s *Service) DeleteNode(ctx context.Context, id int64, force bool) error {
	members, guardErr := s.store.ListSingBoxUsersOnNode(ctx, id)
	if guardErr != nil {
		return guardErr
	}
	for _, u := range members {
		if guardErr = s.subscriptionIndependentOnly(ctx, u.ID); guardErr != nil {
			return guardErr
		}
	}

	routes, err := s.store.RoutesOnNode(ctx, id)
	if err != nil {
		return err
	}
	if len(routes) > 0 {
		return fmt.Errorf("%w by %d route(s)", ErrNodeInUse, len(routes))
	}
	dependents, err := s.store.NodesReferencing(ctx, id)
	if err != nil {
		return err
	}
	if len(dependents) > 0 {
		return fmt.Errorf("%w as jump host by %d node(s)", ErrNodeInUse, len(dependents))
	}
	node, err := s.store.NodeByID(ctx, id)
	if err != nil {
		return err
	}
	if !force {
		if err := s.cleanUpNode(ctx, node, members); err != nil {
			return err
		}
	}
	if err := s.store.DeleteNode(ctx, id); err != nil {
		return err
	}
	s.dropAgent(id)
	return nil
}

// cleanUpNode removes the panel's sing-box nodes and agent from a machine
// about to be deleted.
func (s *Service) cleanUpNode(ctx context.Context, node *model.Node, users []*model.SingBoxUser) error {
	var managed []*model.SingBoxUser
	for _, u := range users {
		if u.Source == model.SingBoxManaged {
			managed = append(managed, u)
		}
	}
	// Left behind, the agent would keep reporting to a panel that no longer
	// knows its token.
	_, err := s.store.NodeAgent(ctx, node.ID)
	hasAgent := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if len(managed) == 0 && !hasAgent {
		return nil
	}

	reachCtx, cancel := context.WithTimeout(ctx, nodeReachWait)
	_, err = s.pool.Get(reachCtx, node)
	cancel()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNodeUnreachable, err)
	}
	for _, user := range managed {
		if err := s.removeSingBoxUser(ctx, node, user); err != nil {
			return fmt.Errorf("remove sing-box user %s before deleting node: %w", user.Name, err)
		}
	}
	if hasAgent {
		if err := s.removeAgentFromNode(ctx, node); err != nil {
			return fmt.Errorf("remove agent before deleting node: %w", err)
		}
	}
	return nil
}

// InstallRealm puts the forwarding kernel on a node ahead of any route, and
// records the version so the node list stops reporting it as absent.
func (s *Service) InstallRealm(ctx context.Context, id int64) (string, error) {
	node, err := s.store.NodeByID(ctx, id)
	if err != nil {
		return "", err
	}
	if node.Arch == "" {
		return "", ErrProbeFirst
	}
	if _, err := s.applier.InstallRealm(ctx, node); err != nil {
		return "", err
	}
	node.RealmVersion = applier.RealmVersion
	if err := s.store.UpdateNode(ctx, node); err != nil {
		return "", err
	}
	return node.RealmVersion, nil
}

// ProbeResult reports what a probe learned.
type ProbeResult struct {
	Facts *prober.Facts     `json:"facts"`
	UDP   *prober.UDPResult `json:"udp"`
}

// ProbeNode connects to a node, records its capabilities, and checks whether
// UDP survives the path to it.
func (s *Service) ProbeNode(ctx context.Context, id int64) (*ProbeResult, error) {
	node, err := s.store.NodeByID(ctx, id)
	if err != nil {
		return nil, err
	}

	client, err := s.pool.Get(ctx, node)
	if err != nil {
		now := time.Now().UTC()
		if serr := s.store.SetNodeStatus(ctx, id, model.StatusOffline, &now); serr != nil {
			return nil, fmt.Errorf("connect failed (%v) and status update failed: %w", err, serr)
		}
		return nil, fmt.Errorf("connect to %s: %w", node.Name, err)
	}

	facts, err := prober.Probe(ctx, client.Client)
	if err != nil {
		return nil, err
	}

	node.Arch = facts.Arch
	node.OSID = facts.OSID
	node.InitSystem = facts.InitSystem
	node.RealmVersion = facts.RealmVersion
	dualStack := facts.DualStack
	node.IPv6Capable = &dualStack
	node.IPv6Address = facts.IPv6Address
	node.Status = model.StatusOnline
	now := time.Now().UTC()
	node.LastSeen = &now

	udp := s.probeUDP(ctx, node)
	if udp != nil && udp.Supported != nil {
		node.UDPCapable = udp.Supported
	}

	if err := s.store.UpdateNode(ctx, node); err != nil {
		return nil, err
	}

	if err := s.collectMetrics(ctx, node, client.Client); err != nil {
		s.log.Warn("could not collect node metrics", "node", node.Name, "error", err)
	}
	// Only now is the key in use proven to work, which is what makes it safe
	// to drop the ones it replaced.
	s.sweepStaleKeys(ctx, node, client.Client)
	return &ProbeResult{Facts: facts, UDP: udp}, nil
}

// collectMetrics rides along on the probe's session rather than opening one of
// its own, so watching eight machines costs no extra logins.
//
// Callers decide whether a metrics failure should affect the node's status.
func (s *Service) collectMetrics(ctx context.Context, node *model.Node, client *ssh.Client) error {
	metrics, err := prober.Metrics(ctx, client)
	if err != nil {
		return fmt.Errorf("collect metrics for %s: %w", node.Name, err)
	}
	return s.storeMetrics(ctx, node, metrics)
}

func (s *Service) storeMetrics(ctx context.Context, node *model.Node, metrics *model.NodeMetrics) error {
	if s.agentReporting(node.ID) {
		return nil
	}
	metrics.NodeID = node.ID
	if err := s.store.UpsertNodeMetrics(ctx, metrics); err != nil {
		return fmt.Errorf("store metrics for %s: %w", node.Name, err)
	}
	return nil
}

// SampleNodeMetrics refreshes the latest resource snapshot without running the
// full capability probe. The watcher calls this on its faster sampling loop so
// dashboard load cards do not wait for the five-minute reconciliation pass.
func (s *Service) SampleNodeMetrics(ctx context.Context, id int64) error {
	node, err := s.store.NodeByID(ctx, id)
	if err != nil {
		return err
	}
	client, err := s.pool.Get(ctx, node)
	if err != nil {
		s.noteUnreachable(ctx, node)
		return fmt.Errorf("connect to %s: %w", node.Name, err)
	}
	// An agent already reports this machine's readings, so all that is left
	// to prove is that SSH still works, and the cheapest command proves it.
	if s.agentReporting(node.ID) {
		if _, err := sshx.Run(ctx, client.Client, "true"); err != nil {
			s.noteUnreachable(ctx, node)
			return fmt.Errorf("check %s: %w", node.Name, err)
		}
		s.noteReachable(ctx, node)
		return nil
	}
	// A connection is not an answer. A machine starved of memory can keep a
	// pooled connection open while every command on it fails, and counting
	// that as reachable is how such a node kept flipping back to online.
	metrics, err := prober.Metrics(ctx, client.Client)
	if err != nil {
		s.noteUnreachable(ctx, node)
		return fmt.Errorf("collect metrics for %s: %w", node.Name, err)
	}
	s.noteReachable(ctx, node)
	return s.storeMetrics(ctx, node, metrics)
}

// NodeMetrics returns the latest snapshot for every node that has one: an
// agent's live reading where it is newer than the stored one.
func (s *Service) NodeMetrics(ctx context.Context) (map[int64]*model.NodeMetrics, error) {
	stored, err := s.store.ListNodeMetrics(ctx)
	if err != nil {
		return nil, err
	}
	return s.withAgentReadings(stored), nil
}

// probeUDP tests whether UDP survives the path to the node.
//
// The datagrams are aimed at the node's configured ingress address, which is
// where relay traffic actually lands. A NAT host egresses from a different
// address than it ingresses on, so asking the node for its own public IP
// would test a path no traffic ever takes.
func (s *Service) probeUDP(ctx context.Context, node *model.Node) *prober.UDPResult {
	if node.SkipUDPProbe {
		return &prober.UDPResult{Detail: "已按节点设置跳过 UDP 检测"}
	}

	target, err := s.pool.Get(ctx, node)
	if err != nil {
		return &prober.UDPResult{Detail: "target unreachable: " + err.Error()}
	}

	source, why := s.udpVantagePoint(ctx, node)
	if source == nil {
		return &prober.UDPResult{Detail: why}
	}

	res, err := prober.ProbeUDP(ctx, target.Client, source.Client, node.Host, node.PortEnd)
	if err != nil {
		return &prober.UDPResult{Detail: "probe error: " + err.Error()}
	}
	return res
}

// udpVantagePoint picks a machine to send the external datagrams from.
//
// The jump host is preferred because it is the direction real traffic arrives
// from. Otherwise any other reachable node will do — what matters is only that
// the packets cross the public network rather than loop back inside the target.
func (s *Service) udpVantagePoint(ctx context.Context, node *model.Node) (*sshx.Client, string) {
	if node.ViaNodeID != nil {
		if via, err := s.store.NodeByID(ctx, *node.ViaNodeID); err == nil {
			if c, err := s.pool.Get(ctx, via); err == nil {
				return c, ""
			}
		}
	}

	others, err := s.store.ListNodes(ctx)
	if err != nil {
		return nil, "无法枚举可用的发送点：" + err.Error()
	}
	for _, candidate := range others {
		if candidate.ID == node.ID || candidate.Host == node.Host {
			continue
		}
		if c, err := s.pool.Get(ctx, candidate); err == nil {
			return c, ""
		}
	}
	return nil, "没有其他可用节点作为发送点，无法判定 UDP 是否可达（至少需要两台在线节点）"
}

// RouteInput is the client-supplied description of a route.
type RouteInput struct {
	Name      string         `json:"name"`
	Target    string         `json:"target"`
	Protocol  model.Protocol `json:"protocol"`
	NodeIDs   []int64        `json:"node_ids"`
	EntryPort *int           `json:"entry_port"`
	Enabled   bool           `json:"enabled"`

	// ListenIPv6 makes the entry hop accept clients over IPv6 as well as IPv4.
	ListenIPv6 bool `json:"listen_ipv6"`

	// QuotaBytes is nil for an uncapped route. Zero is not a synonym: it would
	// mean an allowance of nothing, which stops the route the moment it moves
	// a byte.
	QuotaBytes    *int64 `json:"quota_bytes"`
	QuotaResetDay int    `json:"quota_reset_day"`
}

// ipv6EntryInUse reports whether any IPv6-entry route starts on this node.
func (s *Service) ipv6EntryInUse(ctx context.Context, nodeID int64) (bool, error) {
	routes, err := s.store.RoutesOnNode(ctx, nodeID)
	if err != nil {
		return false, err
	}
	for _, r := range routes {
		if !r.ListenIPv6 {
			continue
		}
		full, err := s.store.RouteByID(ctx, r.ID)
		if err != nil {
			return false, err
		}
		if len(full.Hops) > 0 && full.Hops[0].NodeID == nodeID {
			return true, nil
		}
	}
	return false, nil
}

// checkEntryIPv6 applies allowListenIPv6 to whichever node ends up carrying the
// entry hop, which is the only hop that binds the IPv6 wildcard.
func (s *Service) checkEntryIPv6(ctx context.Context, hops []model.RouteHop, was, want bool) error {
	if !want || was || len(hops) == 0 {
		return nil
	}
	entry, err := s.store.NodeByID(ctx, hops[0].NodeID)
	if err != nil {
		return err
	}
	return allowListenIPv6(entry, was, want)
}

// resetDayOr falls back to the first of the month when the client sends
// nothing, which is what an older client or a hand-written request will do.
func (in RouteInput) resetDayOr() int {
	if in.QuotaResetDay == 0 {
		return 1
	}
	return in.QuotaResetDay
}

// CreateRoute allocates ports for every hop and persists the route. It does
// not deploy; call ApplyRoute for that.
func (s *Service) CreateRoute(ctx context.Context, in RouteInput) (*model.Route, error) {
	if err := model.ValidateDisplayName(in.Name); err != nil {
		return nil, err
	}
	if len(in.NodeIDs) == 0 {
		return nil, ErrRouteNeedsHops
	}

	slug, err := makeSlug(ctx, s.store, in.Name)
	if err != nil {
		return nil, err
	}

	hops := make([]model.RouteHop, len(in.NodeIDs))
	for i, nodeID := range in.NodeIDs {
		hops[i] = model.RouteHop{HopOrder: i, NodeID: nodeID}
	}

	// Allocation consults the live listener list on each node, not just
	// fluxlite's own bookkeeping, so a wide port pool cannot hand out a port
	// that sshd or another service already holds.
	allocated, err := planner.Allocate(ctx, s.newLiveLookup(nil), hops, in.Protocol, in.EntryPort, nil)
	if err != nil {
		return nil, err
	}

	if err := s.checkEntryIPv6(ctx, allocated, false, in.ListenIPv6); err != nil {
		return nil, err
	}

	route := &model.Route{
		Name:          in.Name,
		Slug:          slug,
		Target:        in.Target,
		Protocol:      in.Protocol,
		Enabled:       in.Enabled,
		ListenIPv6:    in.ListenIPv6,
		QuotaBytes:    in.QuotaBytes,
		QuotaResetDay: in.resetDayOr(),
		Hops:          allocated,
	}
	if len(allocated) > 0 {
		route.EntryPort = allocated[0].RelayPort
	}
	if err := s.store.CreateRoute(ctx, route); err != nil {
		return nil, err
	}
	return route, nil
}

// UpdateRoute re-plans a route, reusing its own ports where possible.
func (s *Service) UpdateRoute(ctx context.Context, id int64, in RouteInput) (*model.Route, error) {
	route, err := s.store.RouteByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := model.ValidateDisplayName(in.Name); err != nil {
		return nil, err
	}
	if len(in.NodeIDs) == 0 {
		return nil, ErrRouteNeedsHops
	}

	previous := make([]model.RouteHop, len(route.Hops))
	copy(previous, route.Hops)

	hops := make([]model.RouteHop, len(in.NodeIDs))
	for i, nodeID := range in.NodeIDs {
		hops[i] = model.RouteHop{RouteID: id, HopOrder: i, NodeID: nodeID}
	}
	allocated, err := planner.Allocate(ctx, s.newLiveLookup(&id), hops, in.Protocol, in.EntryPort, &id)
	if err != nil {
		return nil, err
	}

	if err := s.checkEntryIPv6(ctx, allocated, route.ListenIPv6, in.ListenIPv6); err != nil {
		return nil, err
	}

	route.Name = in.Name
	route.Target = in.Target
	route.Protocol = in.Protocol
	route.Enabled = in.Enabled
	route.ListenIPv6 = in.ListenIPv6
	route.QuotaBytes = in.QuotaBytes
	route.QuotaResetDay = in.resetDayOr()
	route.Hops = allocated
	if len(allocated) > 0 {
		route.EntryPort = allocated[0].RelayPort
	}
	if err := s.store.UpdateRoute(ctx, route); err != nil {
		return nil, err
	}

	// Nodes dropped from the chain keep running a relay nobody routes to
	// until their deployment is torn down.
	s.removeOrphanedHops(ctx, previous, allocated, route.Slug)
	return route, nil
}

// removeOrphanedHops tears down deployments on nodes no longer in the chain.
// Failures are tolerated: the route itself is already updated, and a stale
// relay on an unreachable node is removed by a later reconcile rather than
// blocking the operator here.
func (s *Service) removeOrphanedHops(ctx context.Context, previous, current []model.RouteHop, slug string) {
	inUse := make(map[int64]bool, len(current))
	for _, h := range current {
		inUse[h.NodeID] = true
	}
	for _, h := range previous {
		if inUse[h.NodeID] {
			continue
		}
		node, err := s.store.NodeByID(ctx, h.NodeID)
		if err != nil {
			continue
		}
		_ = s.applier.Remove(ctx, node, slug)
	}
}

// ApplyRoute deploys a route to every hop.
func (s *Service) ApplyRoute(ctx context.Context, id int64) (*applier.Result, error) {
	route, err := s.store.RouteByID(ctx, id)
	if err != nil {
		return nil, err
	}
	plan, err := planner.Build(ctx, s.store, route)
	if err != nil {
		return nil, err
	}
	result, err := s.applier.Apply(ctx, plan)
	if err != nil {
		return nil, err
	}

	// The applier already confirmed each service stayed up, so the operator
	// should not have to wait for the next sample to see it. Only hops the
	// applier actually reached are recorded; a skipped hop is still unknown.
	for _, hop := range result.Hops {
		if hop.Action == "skipped" || hop.Action == "unreachable" {
			continue
		}
		if serr := s.store.SetHopRunning(ctx, id, hop.HopOrder, hop.Error == ""); serr != nil {
			s.log.Warn("record hop liveness after apply", "route", route.Name, "error", serr)
		}
		// Rebuilt counters start from zero. Left in place, the stored baseline
		// would make the next reading look like a counter reset and credit the
		// route with the whole of it a second time.
		if hop.Accounting == applier.AcctRebuilt {
			if serr := s.store.ResetTrafficBaseline(ctx, id); serr != nil {
				s.log.Warn("reset traffic baseline after apply", "route", route.Name, "error", serr)
			}
		}
		// A hop that will not count leaves the route's traffic permanently
		// unknown. Nothing else surfaces that, so it has to be said out loud.
		if hop.Accounting == applier.AcctUnavailable {
			s.log.Warn("hop will not report traffic",
				"route", route.Name, "node", hop.NodeName,
				"reason", cmp.Or(hop.AccountingError, "node has no usable iptables"))
		}
	}
	return result, nil
}

// VerifyRoute proves whether a deployed route actually carries traffic.
func (s *Service) VerifyRoute(ctx context.Context, id int64) (*verifier.Report, error) {
	route, err := s.store.RouteByID(ctx, id)
	if err != nil {
		return nil, err
	}
	plan, err := planner.Build(ctx, s.store, route)
	if err != nil {
		return nil, err
	}
	report, err := s.verifier.Verify(ctx, plan)
	if err != nil {
		return nil, err
	}

	latencies := make(map[int]int)
	for _, check := range report.Checks {
		if check.HopOrder != nil && check.LatencyMS != nil {
			latencies[*check.HopOrder] = *check.LatencyMS
		}
	}
	// The report is the operator's answer; failing to cache it must not turn a
	// successful verification into an error.
	if err := s.store.SetHopLatencies(ctx, id, latencies); err != nil {
		s.log.Warn("record hop latencies", "route", route.Name, "error", err)
	}
	return report, nil
}

// SampleRoute refreshes the runtime facts shown on the route list: whether
// each relay is running, and how long each hop takes to reach what it forwards
// to. Both come from the same pass over the chain, since asking twice would
// double the sessions opened on every node.
//
// It is deliberately cheaper than a verification: no marker, no capture, and
// therefore no proof of delivery. Proof stays where an operator asks for it.
func (s *Service) SampleRoute(ctx context.Context, id int64) error {
	route, err := s.store.RouteByID(ctx, id)
	if err != nil {
		return err
	}
	plan, err := planner.Build(ctx, s.store, route)
	if err != nil {
		return err
	}

	// Liveness is recorded per hop as it is learned. A node that has gone away
	// must not prevent the hops behind it from reporting.
	var firstErr error
	for _, hop := range plan.Hops {
		running, err := s.applier.Status(ctx, hop.Node, route.Slug)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", hop.Node.Name, err)
			}
			continue
		}
		if serr := s.store.SetHopRunning(ctx, id, hop.HopOrder, running); serr != nil {
			return serr
		}
	}

	links, err := s.verifier.MeasureLinks(ctx, plan)
	if err != nil {
		return err
	}
	// A hop that could not be asked keeps its previous verdict and reading:
	// not knowing is not the same as the link being down, and a node without
	// a usable timer must not erase a good latency.
	latencies := make(map[int]int, len(links))
	for hopOrder, check := range links {
		switch check.Verdict {
		case verifier.VerdictPass:
			if check.LatencyMS != nil {
				latencies[hopOrder] = *check.LatencyMS
			}
			err = s.store.SetHopReachable(ctx, id, hopOrder, true)
		case verifier.VerdictFail:
			err = s.store.SetHopReachable(ctx, id, hopOrder, false)
		default:
			continue
		}
		if err != nil {
			return err
		}
	}
	if err := s.store.SetHopLatencies(ctx, id, latencies); err != nil {
		return err
	}
	return firstErr
}

// routeCleanupTimeout bounds one hop's teardown while a route is being deleted.
//
// Deleting a route must not depend on the machine still being there. Tearing
// down a live relay is a handful of short commands and finishes in a couple of
// seconds; anything past this budget is a machine that is not going to answer,
// and waiting longer cannot change the outcome — the relay stays behind either
// way, and the leftover reported to the operator says so.
const routeCleanupTimeout = 10 * time.Second

// RouteLeftover names a node whose relay outlived the route's deletion.
type RouteLeftover struct {
	NodeID   int64  `json:"node_id"`
	NodeName string `json:"node_name"`
	Reason   string `json:"reason"`
}

// DeleteRoute tears the route down on every hop it can still reach, then
// removes it.
//
// Deletion always succeeds. Cleanup runs on a best effort basis because the
// commonest reason to delete a route is that one of its machines is gone for
// good — letting an unreachable node veto the delete strands the route, and
// with it the node record the route refers to, with no way out from the panel.
//
// What cleanup could not do is returned rather than swallowed: a relay left
// running on a machine that later comes back is still forwarding traffic the
// panel no longer knows about.
func (s *Service) DeleteRoute(ctx context.Context, id int64) ([]RouteLeftover, error) {
	route, err := s.store.RouteByID(ctx, id)
	if err != nil {
		return nil, err
	}

	var leftovers []RouteLeftover
	for _, hop := range route.Hops {
		node, err := s.store.NodeByID(ctx, hop.NodeID)
		if err != nil {
			continue
		}
		// Dialling a node already known to be down only makes the caller wait
		// out the SSH timeout to learn what the panel had already recorded.
		if node.Status == model.StatusOffline {
			leftovers = append(leftovers, RouteLeftover{
				NodeID: node.ID, NodeName: node.Name,
				Reason: "node is offline, cleanup was not attempted",
			})
			continue
		}

		// Every other node gets a short budget rather than a status check.
		// "Not offline" is not the same as "answering": a node still marked
		// online may have died a second ago, and one marked unknown may be
		// perfectly reachable — skipping it on the label would strand a relay
		// that could have been removed. Bounding the attempt keeps the fast
		// path fast and stops an unreachable machine from holding the delete
		// open for the whole SSH timeout, which is what turned a delete into a
		// spinner that ends in a failed request.
		cleanupCtx, cancel := context.WithTimeout(ctx, routeCleanupTimeout)
		rerr := s.applier.Remove(cleanupCtx, node, route.Slug)
		timedOut := errors.Is(cleanupCtx.Err(), context.DeadlineExceeded)
		cancel()

		if rerr != nil {
			reason := rerr.Error()
			if timedOut {
				reason = fmt.Sprintf("node did not answer within %s, cleanup was not completed",
					routeCleanupTimeout)
			}
			leftovers = append(leftovers, RouteLeftover{
				NodeID: node.ID, NodeName: node.Name, Reason: reason,
			})
		}
	}

	if err := s.store.DeleteRoute(ctx, id); err != nil {
		return nil, err
	}
	for _, l := range leftovers {
		s.log.Warn("route deleted but its relay could not be removed",
			"route", route.Name, "slug", route.Slug, "node", l.NodeName, "reason", l.Reason)
	}
	return leftovers, nil
}

// StopRoute disables and stops a route without deleting it.
func (s *Service) StopRoute(ctx context.Context, id int64) error {
	route, err := s.store.RouteByID(ctx, id)
	if err != nil {
		return err
	}
	for _, hop := range route.Hops {
		node, err := s.store.NodeByID(ctx, hop.NodeID)
		if err != nil {
			continue
		}
		if rerr := s.applier.Remove(ctx, node, route.Slug); rerr != nil {
			return fmt.Errorf("stop route on %s: %w", node.Name, rerr)
		}
	}
	if err := s.store.ClearHopRunning(ctx, id); err != nil {
		return err
	}
	return s.store.SetRouteEnabled(ctx, id, false)
}

// RouteStatus reports where each hop of a route currently stands.
type RouteStatus struct {
	RouteID int64            `json:"route_id"`
	Name    string           `json:"name"`
	Hops    []HopStatusEntry `json:"hops"`
}

// HopStatusEntry is one hop's runtime state.
type HopStatusEntry struct {
	NodeID   int64  `json:"node_id"`
	NodeName string `json:"node_name"`
	HopOrder int    `json:"hop_order"`
	Listen   int    `json:"listen"`
	// Running is nil until the background sampler has reached this hop. Nil is
	// not false: a hop nobody has checked yet must not be drawn as down.
	Running   *bool      `json:"running"`
	CheckedAt *time.Time `json:"checked_at"`
	Error     string     `json:"error,omitempty"`
}

// RouteStatuses reports runtime state for every route.
//
// It answers from what the background sampler recorded rather than asking the
// nodes. Asking meant an SSH session per hop on every call, which is why this
// could not be polled; served from the database the route list can refresh
// itself as often as it likes.
func (s *Service) RouteStatuses(ctx context.Context) ([]RouteStatus, error) {
	routes, err := s.store.ListRoutes(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]RouteStatus, 0, len(routes))
	for _, r := range routes {
		status := RouteStatus{RouteID: r.ID, Name: r.Name}
		for _, hop := range r.Hops {
			entry := HopStatusEntry{
				NodeID:    hop.NodeID,
				HopOrder:  hop.HopOrder,
				Listen:    hop.RelayPort,
				Running:   hop.Running,
				CheckedAt: hop.CheckedAt,
			}
			node, err := s.store.NodeByID(ctx, hop.NodeID)
			if err != nil {
				entry.Error = err.Error()
			} else {
				entry.NodeName = node.Name
			}
			status.Hops = append(status.Hops, entry)
		}
		out = append(out, status)
	}
	return out, nil
}

// Store exposes the underlying store for read-only handlers.
func (s *Service) Store() *store.Store { return s.store }

// DialConsole opens a connection reserved for an interactive terminal. The
// caller owns it and must close it; see sshx.Pool.Dedicated for why it is not
// the pooled one.
func (s *Service) DialConsole(ctx context.Context, nodeID int64) (*sshx.Client, *model.Node, error) {
	node, err := s.store.NodeByID(ctx, nodeID)
	if err != nil {
		return nil, nil, err
	}
	client, err := s.pool.Dedicated(ctx, node)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to %s: %w", node.Name, err)
	}
	return client, node, nil
}
