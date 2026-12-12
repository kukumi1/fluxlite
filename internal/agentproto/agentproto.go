// Package agentproto is the wire contract between the panel and the agent it
// installs on nodes. Both sides are built from this module, but an agent and a
// panel of different versions must still talk: an unknown message type or
// command is answered as unsupported, never treated as a broken connection.
package agentproto

import (
	"time"

	"github.com/kukumi1/fluxlite/internal/model"
)

const (
	// PathSocket is where an agent opens its connection.
	PathSocket = "/api/agent/ws"
	// PathBinary serves the agent build matching the panel, for upgrades.
	PathBinary = "/api/agent/binary"
)

const (
	// PingInterval and PingTimeout bound how long either side keeps a dead
	// connection: a peer that stops answering is dropped within their sum.
	// Both sides ping, because a half-open connection is invisible to the side
	// that only reads.
	PingInterval = 15 * time.Second
	PingTimeout  = 30 * time.Second
	// WriteTimeout keeps a stalled network from blocking the sender.
	WriteTimeout = 10 * time.Second
	// DefaultReportInterval is how often an agent pushes metrics unless the
	// panel says otherwise.
	DefaultReportInterval = 3 * time.Second
)

// Message types.
const (
	TypeHello   = "hello"
	TypeWelcome = "welcome"
	TypeMetrics = "metrics"
	TypeCommand = "command"
	TypeResult  = "result"
)

// Commands the panel can send.
const (
	CommandUpgrade = "upgrade"
	CommandAudit   = "audit"
	CommandProbe   = "probe"
	CommandPeers   = "peers"
)

// Result errors with a fixed meaning. ErrUnsupported answers a command the
// agent does not know; ErrBusy one it has no room to run right now. Either
// way the panel does the work another way.
const (
	ErrUnsupported = "unsupported"
	ErrBusy        = "busy"
)

// Message is one frame in either direction. Exactly the field named by Type
// is set.
type Message struct {
	Type    string             `json:"type"`
	Hello   *Hello             `json:"hello,omitempty"`
	Welcome *Welcome           `json:"welcome,omitempty"`
	Metrics *model.NodeMetrics `json:"metrics,omitempty"`
	Command *Command           `json:"command,omitempty"`
	Result  *Result            `json:"result,omitempty"`
}

// Hello is the agent's first message on every connection.
type Hello struct {
	Version string `json:"version"`
	Arch    string `json:"arch"`
	// BootID changes when the machine reboots, which tells a restarted agent
	// apart from a rebooted machine.
	BootID string `json:"boot_id"`
}

// Welcome answers Hello.
type Welcome struct {
	PanelVersion   string `json:"panel_version"`
	ReportInterval int    `json:"report_interval_sec"`
}

// Command asks the agent to do something and answer with a Result carrying
// the same ID.
type Command struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Upgrade *Upgrade      `json:"upgrade,omitempty"`
	Audit   *AuditRequest `json:"audit,omitempty"`
	Probe   *ProbeRequest `json:"probe,omitempty"`
	Peers   *PeersRequest `json:"peers,omitempty"`
}

// Upgrade tells the agent to replace itself with the panel's build. The agent
// downloads from the panel it is connected to and refuses a file whose
// digest differs.
type Upgrade struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// Result answers a Command.
type Result struct {
	ID    string       `json:"id"`
	OK    bool         `json:"ok"`
	Error string       `json:"error,omitempty"`
	Audit *AuditReport `json:"audit,omitempty"`
	Probe *ProbeResult `json:"probe,omitempty"`
	Peers *PeersReport `json:"peers,omitempty"`
}

// ProbeRequest times a TCP connect from the node, as the panel's SSH probe
// does: the name is resolved before the clock starts, and every resolved
// address is tried in order, each for at most Timeout.
type ProbeRequest struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	TimeoutMS int    `json:"timeout_ms"`
}

// ProbeResult answers a ProbeRequest. LatencyMS is set only when OK: a failed
// connect's timing says nothing about the link.
type ProbeResult struct {
	OK        bool `json:"ok"`
	LatencyMS int  `json:"latency_ms,omitempty"`
}

// PeersRequest asks which remote addresses hold established TCP connections
// to the node's listed ports: who is connected to the routes entering there.
type PeersRequest struct {
	Ports []int `json:"ports"`
}

// PeersReport answers a PeersRequest with each port's distinct remote
// addresses. A port nobody is connected to is absent.
type PeersReport struct {
	Ports map[int][]string `json:"ports,omitempty"`
}

// AuditRequest is one round of the traffic audit on a node: find the sing-box
// processes, and read the logs found last round from where the panel's
// cursors stopped. The panel keeps every cursor; the agent keeps no state, so
// a restarted agent or a panel that falls back to SSH loses nothing.
type AuditRequest struct {
	// ConfigLimit caps each config file returned, ReadLimit each log read.
	ConfigLimit int                `json:"config_limit"`
	ReadLimit   int                `json:"read_limit"`
	Files       []AuditFileRead    `json:"files,omitempty"`
	Journals    []AuditJournalRead `json:"journals,omitempty"`
}

// AuditFileRead reads a log file. Without a cursor it only reports where the
// file ends, so history is never replayed.
type AuditFileRead struct {
	ID     string           `json:"id"`
	Path   string           `json:"path"`
	Cursor *AuditFileCursor `json:"cursor,omitempty"`
	// Truncate empties the file first, but only while it still ends exactly
	// at the cursor: then everything in it has been read.
	Truncate bool `json:"truncate,omitempty"`
}

// AuditFileCursor is where the last read of a file stopped.
type AuditFileCursor struct {
	Inode  string `json:"inode"`
	Offset int64  `json:"offset"`
}

// AuditJournalRead reads a systemd unit's journal after Cursor, or only
// fetches the current cursor when Cursor is empty.
type AuditJournalRead struct {
	ID     string `json:"id"`
	Unit   string `json:"unit"`
	Cursor string `json:"cursor,omitempty"`
}

// AuditReport answers an AuditRequest.
type AuditReport struct {
	Procs    []AuditProc             `json:"procs"`
	Files    map[string]AuditFile    `json:"files,omitempty"`
	Journals map[string]AuditJournal `json:"journals,omitempty"`
}

// AuditProc is one running sing-box process.
// KindXray marks an xray process in an audit report.
const KindXray = "xray"

type AuditProc struct {
	// Kind is KindXray for an xray process; empty is sing-box, which is all
	// agents before xray knew to report.
	Kind   string   `json:"kind,omitempty"`
	PID    string   `json:"pid"`
	Cwd    string   `json:"cwd"`
	Exe    string   `json:"exe"`
	Cgroup []string `json:"cgroup"`
	// Stderr is where fd 2 points; StderrFile is set when that is a regular
	// file.
	Stderr     string `json:"stderr"`
	StderrFile bool   `json:"stderr_file"`
	// Configs are the files the process loads, in sing-box's load order.
	Configs []AuditConfig `json:"configs"`
	// Args are the -c files and -C directories in command-line order.
	Args []AuditConfigArg `json:"args"`
	// Missing are -c files that could not be read.
	Missing []string `json:"missing,omitempty"`
}

// AuditConfig is one config file a process loads.
type AuditConfig struct {
	Path    string `json:"path"`
	FromDir bool   `json:"from_dir"`
	Data    string `json:"data"`
}

// AuditConfigArg is one -c file or -C directory.
type AuditConfigArg struct {
	Dir  bool   `json:"dir,omitempty"`
	Path string `json:"path"`
}

// AuditFile is what a file read found. Exists is false when the file could
// not be stat'ed; Data is set only for a read with a cursor.
type AuditFile struct {
	Exists bool   `json:"exists"`
	Inode  string `json:"inode,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Data   string `json:"data,omitempty"`
}

// AuditJournal is what a journal read found. RC is journalctl's exit status.
type AuditJournal struct {
	Lines  []string `json:"lines,omitempty"`
	Cursor string   `json:"cursor,omitempty"`
	RC     int      `json:"rc"`
}
