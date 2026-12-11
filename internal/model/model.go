// Package model defines the domain types shared across fluxlite.
package model

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxDisplayNameLen bounds a user-supplied name in runes, so a Chinese name
// gets the same generous allowance as an ASCII one.
const MaxDisplayNameLen = 64

var (
	ErrNameEmpty   = errors.New("名称不能为空")
	ErrNameTooLong = fmt.Errorf("名称不能超过 %d 个字符", MaxDisplayNameLen)
	ErrNameControl = errors.New("名称不能包含控制字符")
)

// ValidateDisplayName accepts any human-readable label: Chinese, emoji,
// punctuation. It rejects only what would break something downstream —
// emptiness, absurd length, and control characters, which can smuggle ANSI
// escape sequences into logs and terminals.
func ValidateDisplayName(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ErrNameEmpty
	}
	if utf8.RuneCountInString(trimmed) > MaxDisplayNameLen {
		return ErrNameTooLong
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return ErrNameControl
		}
	}
	return nil
}

// AuthType selects how fluxlite authenticates to a node over SSH.
type AuthType string

const (
	AuthKey      AuthType = "key"
	AuthPassword AuthType = "password"
)

func (a AuthType) Valid() bool {
	return a == AuthKey || a == AuthPassword
}

// InitSystem is the service manager present on a node. It decides how realm
// units are installed and controlled.
type InitSystem string

const (
	InitSystemd InitSystem = "systemd"
	InitOpenRC  InitSystem = "openrc"
	InitUnknown InitSystem = ""
)

func (i InitSystem) Valid() bool {
	return i == InitSystemd || i == InitOpenRC
}

// NodeStatus is the last known reachability of a node.
type NodeStatus string

const (
	StatusUnknown NodeStatus = "unknown"
	StatusOnline  NodeStatus = "online"
	StatusOffline NodeStatus = "offline"
)

// Protocol is the transport a route carries.
type Protocol string

const (
	ProtocolTCP    Protocol = "tcp"
	ProtocolTCPUDP Protocol = "tcp+udp"
)

func (p Protocol) Valid() bool {
	return p == ProtocolTCP || p == ProtocolTCPUDP
}

// NeedsUDP reports whether every hop of a route with this protocol must be
// able to pass UDP.
func (p Protocol) NeedsUDP() bool {
	return p == ProtocolTCPUDP
}

// Node is a machine that can carry traffic and that fluxlite manages over SSH.
type Node struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Host     string   `json:"host"`
	SSHPort  int      `json:"ssh_port"`
	SSHUser  string   `json:"ssh_user"`
	AuthType AuthType `json:"auth_type"`

	// AuthSecret holds the private key PEM or the password, encrypted at rest.
	// It is never serialised to API responses.
	AuthSecret []byte `json:"-"`

	// ViaNodeID is the jump host used to reach this node. Nodes behind a NAT
	// that only accept traffic from a specific peer need this; nil means direct.
	ViaNodeID *int64 `json:"via_node_id"`

	// PortStart and PortEnd bound the ports fluxlite may allocate on this node.
	// NAT hosts typically expose only a narrow forwarded range.
	PortStart int `json:"port_start"`
	PortEnd   int `json:"port_end"`

	// HostKey is the node's SSH public key in authorized_keys form, recorded on
	// first connect and strictly verified afterwards. Without it a machine on
	// the path could impersonate the node and harvest root credentials.
	HostKey string `json:"host_key"`

	Arch       string     `json:"arch"`
	OSID       string     `json:"os_id"`
	InitSystem InitSystem `json:"init_system"`

	// UDPCapable is nil until probed. False means UDP does not survive the
	// path to this node, which disqualifies it from tcp+udp routes.
	UDPCapable *bool `json:"udp_capable"`

	// IPv6Capable is nil until probed. True means a hop here can bind [::] and
	// still serve IPv4 on the same socket.
	//
	// Two facts are folded into one because neither is useful alone: the node
	// holds a global IPv6 address, and net.ipv6.bindv6only is 0. Binding [::]
	// where bindv6only is 1 serves IPv6 only, which would take IPv4 entry away
	// from every route already running on the node.
	IPv6Capable *bool `json:"ipv6_capable"`

	// IPv6Address is the node's global IPv6 address, empty when it has none.
	//
	// Host is where the panel dials and stays IPv4, so without this the panel
	// has no way to tell an operator which address a v6 entry actually answers
	// on — it would keep printing the IPv4 one and look like nothing changed.
	IPv6Address string `json:"ipv6_address"`

	// IPv6Entry is a public IPv6 address the provider forwards to this node's
	// IPv4, entered by the operator. Empty for a node that holds its own public
	// IPv6, which the probe finds by itself.
	//
	// It exists for the same reason Host is typed in rather than detected: on a
	// NAT box the address a client dials is not one the machine can see. Worse,
	// such a provider typically hands the traffic to the container's IPv4, so a
	// relay bound to [::] would receive nothing at all — which is why a set
	// IPv6Entry also changes how the entry hop listens, not just what the
	// panel prints.
	IPv6Entry string `json:"ipv6_entry"`

	// SkipUDPProbe suppresses the UDP reachability check for this node. Most
	// NAT hosts forward TCP only, so an operator who never intends to carry
	// UDP can skip a probe that costs a dozen seconds on every refresh.
	SkipUDPProbe bool `json:"skip_udp_probe"`

	// RealmVersion is the realm build currently installed, empty if absent.
	RealmVersion string `json:"realm_version"`

	Status    NodeStatus `json:"status"`
	LastSeen  *time.Time `json:"last_seen"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// IPv6Reachable reports whether a client can reach this node over IPv6 at all,
// whether it holds the address itself or the provider forwards one to it.
func (n *Node) IPv6Reachable() bool {
	return n.IPv6Entry != "" || (n.IPv6Capable != nil && *n.IPv6Capable)
}

// IPv6DialAddress is the IPv6 address a client should use for this node, the
// operator's entry taking precedence over what the probe found.
func (n *Node) IPv6DialAddress() string {
	if n.IPv6Entry != "" {
		return n.IPv6Entry
	}
	return n.IPv6Address
}

// Addr returns the SSH dial address of the node.
func (n *Node) Addr() string {
	return net.JoinHostPort(n.Host, strconv.Itoa(n.SSHPort))
}

// PortPoolSize is the number of allocatable ports on the node.
func (n *Node) PortPoolSize() int {
	if n.PortEnd < n.PortStart {
		return 0
	}
	return n.PortEnd - n.PortStart + 1
}

// Probed reports whether the node has been through capability detection.
func (n *Node) Probed() bool {
	return n.InitSystem.Valid() && n.Arch != ""
}

var (
	ErrNodeNameEmpty = errors.New("node name must not be empty")
	ErrNodeHostEmpty = errors.New("node host must not be empty")
	ErrNodeUserEmpty = errors.New("node ssh user must not be empty")
	ErrNodeAuthType  = errors.New("node auth type must be key or password")
	ErrNodeSSHPort   = errors.New("node ssh port must be between 1 and 65535")
	ErrNodePortRange = errors.New("node port range must satisfy 1 <= start <= end <= 65535")
	ErrNodeSelfVia   = errors.New("node cannot use itself as a jump host")
)

// Validate checks the invariants that must hold before a node is persisted.
func (n *Node) Validate() error {
	if err := ValidateDisplayName(n.Name); err != nil {
		return err
	}
	if strings.TrimSpace(n.Host) == "" {
		return ErrNodeHostEmpty
	}
	if strings.TrimSpace(n.SSHUser) == "" {
		return ErrNodeUserEmpty
	}
	if !n.AuthType.Valid() {
		return ErrNodeAuthType
	}
	if n.SSHPort < 1 || n.SSHPort > 65535 {
		return ErrNodeSSHPort
	}
	if n.PortStart < 1 || n.PortEnd > 65535 || n.PortStart > n.PortEnd {
		return ErrNodePortRange
	}
	if n.ViaNodeID != nil && *n.ViaNodeID == n.ID && n.ID != 0 {
		return ErrNodeSelfVia
	}
	return nil
}

// Route is a forwarding chain: traffic enters at hop 0 and is relayed through
// each subsequent hop until the final hop dials Target.
type Route struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`

	// Slug is the ASCII-safe identifier used for systemd instance names, init
	// script names and config paths on the nodes. Name is free-form and may be
	// Chinese or contain punctuation; Slug is what actually touches the
	// filesystem and the service manager, and never changes once assigned.
	Slug string `json:"slug"`

	Target   string   `json:"target"`
	Protocol Protocol `json:"protocol"`

	// EntryPort is the port the first hop listens on: the address clients
	// connect to. It mirrors Hops[0].RelayPort, which is the stored value, so
	// that one uniqueness constraint covers entry and relay ports alike.
	EntryPort int `json:"entry_port"`

	// ListenIPv6 makes hop 0 accept clients over IPv6 as well as IPv4.
	//
	// Per route, not per node, and the distinction is not cosmetic: a node runs
	// one relay per route, and widening one of them from 0.0.0.0 to [::] takes
	// the whole IPv6 wildcard for that port. Anything already holding that port
	// on a specific IPv6 address — another proxy on the same machine, say —
	// then collides, and realm exits rather than binding. Scoping the switch to
	// the route that needs it keeps every other relay on the node untouched.
	//
	// Only hop 0 is affected. Later hops are dialled by their predecessor at
	// the node's Host, which is IPv4, so nothing would reach an IPv6 listener
	// there.
	ListenIPv6 bool `json:"listen_ipv6"`

	Enabled bool `json:"enabled"`

	// QuotaBytes caps how much the route may carry in one billing period,
	// counting both directions. Nil means no cap — which is not the same as a
	// cap of zero, so it must never be flattened into one.
	QuotaBytes *int64 `json:"quota_bytes"`

	// QuotaResetDay is the day of month the period restarts on, so a route can
	// line up with its provider's billing date. It is limited to 1-28: a reset
	// day of 29 or later simply does not occur in every month.
	//
	// Zero means unset and is normalised to the 1st on write. The zero value of
	// a Route has to be a valid Route, or every caller that does not care about
	// quotas is forced to know about them.
	QuotaResetDay int `json:"quota_reset_day"`

	// QuotaPausedAt records that the panel stopped this route for exceeding its
	// quota, as opposed to an operator stopping it. Only the former is resumed
	// automatically when the period rolls over.
	QuotaPausedAt *time.Time `json:"quota_paused_at"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// Hops is ordered by HopOrder ascending and is populated on read.
	Hops []RouteHop `json:"hops,omitempty"`
}

// RouteHop is one node in a route's chain. HopOrder 0 is the entry node.
type RouteHop struct {
	RouteID  int64 `json:"route_id"`
	HopOrder int   `json:"hop_order"`
	NodeID   int64 `json:"node_id"`

	// RelayPort is the port this hop listens on. For hop 0 it mirrors
	// Route.EntryPort; for later hops it is allocated from the node's pool.
	RelayPort int `json:"relay_port"`

	// LatencyMS is how long this hop took to reach what it forwards to — the
	// next hop, or the landing target for the final hop. It is nil until a
	// verification measures it, and nil is never shown as zero: an unmeasured
	// link and an instant one are not the same claim.
	LatencyMS *int `json:"latency_ms"`

	// LatencyAt records when that measurement was taken, so a stale number is
	// recognisable as one.
	LatencyAt *time.Time `json:"latency_at"`

	// Running is the relay's state as of the last sample, nil when it has
	// never been checked. Nil is not false: "not yet known" and "confirmed
	// down" call for different reactions.
	Running *bool `json:"running"`

	// CheckedAt dates the liveness sample. A sample that stopped refreshing
	// describes a node that stopped answering, not a healthy relay.
	CheckedAt *time.Time `json:"checked_at"`

	// Reachable is whether this hop could last connect to what it forwards to,
	// nil until it has been tried. A running relay whose next hop or landing
	// does not answer carries nothing.
	Reachable *bool      `json:"reachable"`
	ReachAt   *time.Time `json:"reach_at"`
}

var (
	ErrRouteNameEmpty  = errors.New("route name must not be empty")
	ErrRouteSlugEmpty  = errors.New("route slug must not be empty")
	ErrRouteTargetBad  = errors.New("route target must be host:port")
	ErrRouteProtocol   = errors.New("route protocol must be tcp or tcp+udp")
	ErrRouteEntryPort  = errors.New("route entry port must be between 1 and 65535")
	ErrRouteTooFewHops = errors.New("route must have at least one hop")
	ErrRouteHopRepeat  = errors.New("route must not visit the same node twice in a row")

	ErrRouteQuotaBytes    = errors.New("route quota must be greater than zero, or unset for no limit")
	ErrRouteQuotaResetDay = errors.New("route quota reset day must be between 1 and 28")
)

// Validate checks the invariants that must hold before a route is persisted.
func (r *Route) Validate() error {
	if err := ValidateDisplayName(r.Name); err != nil {
		return err
	}
	if r.Slug == "" {
		return ErrRouteSlugEmpty
	}
	if err := ValidateTarget(r.Target); err != nil {
		return err
	}
	if !r.Protocol.Valid() {
		return ErrRouteProtocol
	}
	if r.EntryPort < 1 || r.EntryPort > 65535 {
		return ErrRouteEntryPort
	}
	if len(r.Hops) < 1 {
		return ErrRouteTooFewHops
	}
	// Chaining a node to itself would make realm dial its own listener.
	for i := 1; i < len(r.Hops); i++ {
		if r.Hops[i].NodeID == r.Hops[i-1].NodeID {
			return ErrRouteHopRepeat
		}
	}
	if r.QuotaBytes != nil && *r.QuotaBytes <= 0 {
		return ErrRouteQuotaBytes
	}
	// 29-31 do not exist in every month, so a period anchored there would skip
	// or double up depending on the calendar. Zero is the unset marker.
	if r.QuotaResetDay < 0 || r.QuotaResetDay > 28 {
		return ErrRouteQuotaResetDay
	}
	return nil
}

// NormaliseQuota fills in the defaults a stored route must carry, so that what
// comes back out is always a concrete day rather than the unset marker.
func (r *Route) NormaliseQuota() {
	if r.QuotaResetDay == 0 {
		r.QuotaResetDay = 1
	}
}

// ValidateTarget checks that a landing address is a usable host:port pair.
func ValidateTarget(target string) error {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(target))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRouteTargetBad, err)
	}
	if strings.TrimSpace(host) == "" {
		return ErrRouteTargetBad
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return ErrRouteTargetBad
	}
	return nil
}

// AuditLog is an append-only record of an operator action.
type AuditLog struct {
	ID     int64     `json:"id"`
	TS     time.Time `json:"ts"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	Target string    `json:"target"`
	Detail string    `json:"detail"`
	IP     string    `json:"ip"`
}

// Traffic is a route's cumulative byte count as measured at its entry hop.
//
// In and out are named from the node's point of view: BytesIn is what clients
// sent to the entry listener, BytesOut is what the chain sent back to them.
type Traffic struct {
	BytesIn   int64     `json:"bytes_in"`
	BytesOut  int64     `json:"bytes_out"`
	UpdatedAt time.Time `json:"updated_at"`

	// HopOrder is the hop these bytes were counted at, and FromEntry says
	// whether that is the route's entry. A count taken further down the chain
	// misses whatever was dropped before it, so the difference has to travel
	// with the number rather than being assumed away.
	HopOrder  int  `json:"hop_order"`
	FromEntry bool `json:"from_entry"`
}

// DailyTraffic is one day's total for a route.
type DailyTraffic struct {
	Day      string `json:"day"`
	BytesIn  int64  `json:"bytes_in"`
	BytesOut int64  `json:"bytes_out"`
}

// DailyTotal is every route's traffic on one day, added together.
type DailyTotal struct {
	Day      string `json:"day"`
	BytesIn  int64  `json:"bytes_in"`
	BytesOut int64  `json:"bytes_out"`

	// Counted is false when no route recorded anything that day. Such a day is
	// unmeasured, not quiet: the panel may have been down, or no counter
	// installed yet, and drawing it as a zero-height bar would claim a lull
	// nobody observed.
	Counted bool `json:"counted"`
}

// MemSource says whose memory and CPU figures a sample describes.
//
// An unprivileged container shares the host's /proc, so a naive read reports
// the host's 64 GB as if it belonged to a 512 MB container. Where the cgroup
// limits are readable the sample describes the container and this says so;
// where they are not, the numbers are the host's and must be labelled as such
// rather than drawn as a reassuring progress bar about the wrong machine.
type MemSource string

const (
	MemSourceHost   MemSource = "host"
	MemSourceCgroup MemSource = "cgroup"
)

// NodeMetrics is one snapshot of a node's resource usage.
//
// Every measured field is a pointer. A node that could not be read, a busybox
// without the file, or a container that hides a counter all produce nil — and
// nil is rendered as "—", never as zero. A CPU sitting at 0% and a CPU nobody
// managed to ask are not the same claim.
type NodeMetrics struct {
	NodeID int64 `json:"node_id"`

	CPUPercent *float64 `json:"cpu_percent"`
	Cores      *int     `json:"cores"`
	CPUModel   string   `json:"cpu_model"`

	MemTotal  *int64 `json:"mem_total"`
	MemUsed   *int64 `json:"mem_used"`
	SwapTotal *int64 `json:"swap_total"`
	SwapUsed  *int64 `json:"swap_used"`

	DiskTotal *int64 `json:"disk_total"`
	DiskUsed  *int64 `json:"disk_used"`

	Load1  *float64 `json:"load1"`
	Load5  *float64 `json:"load5"`
	Load15 *float64 `json:"load15"`

	UptimeSec *int64 `json:"uptime_sec"`
	Kernel    string `json:"kernel"`

	// NetRx/TxBytes are the interfaces' lifetime totals excluding loopback, and
	// the rates are derived from the two samples taken within one session. They
	// describe the whole machine, not any one route.
	NetRxBytes *int64 `json:"net_rx_bytes"`
	NetTxBytes *int64 `json:"net_tx_bytes"`
	NetRxRate  *int64 `json:"net_rx_rate"`
	NetTxRate  *int64 `json:"net_tx_rate"`

	MemSource MemSource `json:"mem_source"`

	// Container names the containerisation detected, empty when the node looks
	// like a real machine.
	Container string `json:"container"`

	// Source tells a reading the panel pulled over SSH from one the node's
	// agent pushed; only the latter is fresh to within a few seconds.
	Source MetricsSource `json:"source"`

	CollectedAt time.Time `json:"collected_at"`
}

// Normalize discards readings that cannot be true, so that a counter reset, a
// half-read cgroup or a misbehaving agent shows as unknown rather than as a
// confident wrong number.
func (m *NodeMetrics) Normalize() {
	// 采样窗口内计数器回绕或被容器改写都会算出界外的百分比，
	// 夹回 0-100 好过在界面上画出 -300% 的进度条。
	if m.CPUPercent != nil {
		v := min(max(*m.CPUPercent, 0), 100)
		m.CPUPercent = &v
	}
	// 计数器归零会让速率算成负数，那不是「传了负的字节」，是「不知道」。
	for _, p := range []**int64{&m.NetRxRate, &m.NetTxRate, &m.NetRxBytes, &m.NetTxBytes,
		&m.MemTotal, &m.MemUsed, &m.SwapTotal, &m.SwapUsed, &m.DiskTotal, &m.DiskUsed, &m.UptimeSec} {
		if *p != nil && **p < 0 {
			*p = nil
		}
	}
	for _, p := range []**float64{&m.Load1, &m.Load5, &m.Load15} {
		if *p != nil && **p < 0 {
			*p = nil
		}
	}
	if m.Cores != nil && *m.Cores <= 0 {
		m.Cores = nil
	}
	// 用量大于总量说明两个数来自不同的世界（最典型的是容器只读到一半的
	// cgroup），与其画一条 340% 的进度条，不如两个都不报。
	if m.MemTotal != nil && m.MemUsed != nil && (*m.MemUsed > *m.MemTotal || *m.MemTotal <= 0) {
		m.MemTotal, m.MemUsed = nil, nil
	}
	if m.DiskTotal != nil && m.DiskUsed != nil && (*m.DiskUsed > *m.DiskTotal || *m.DiskTotal <= 0) {
		m.DiskTotal, m.DiskUsed = nil, nil
	}
	if m.MemSource != MemSourceCgroup {
		m.MemSource = MemSourceHost
	}
}

// MetricsSource is how a metrics snapshot reached the panel.
type MetricsSource string

const (
	MetricsSSH   MetricsSource = "ssh"
	MetricsAgent MetricsSource = "agent"
)

// NodeAgent is the metrics agent the panel installed on a node. The token it
// reports with is kept only as a hash.
type NodeAgent struct {
	NodeID       int64      `json:"node_id"`
	InstalledAt  time.Time  `json:"installed_at"`
	LastReportAt *time.Time `json:"last_report_at"`

	// The fields below describe the live connection and are never stored.
	Online  bool   `json:"online"`
	Version string `json:"version"`
	// UpgradeError is set when the agent was asked to upgrade to the panel's
	// version and did not come back with it.
	UpgradeError string `json:"upgrade_error"`
}

// ConsoleCommand is a saved shell snippet the operator can fire into an open
// terminal. Commands live on the server rather than in the browser so they
// survive a new machine and travel with the panel's backups.
type ConsoleCommand struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Command   string    `json:"command"`
	CreatedAt time.Time `json:"created_at"`
}
