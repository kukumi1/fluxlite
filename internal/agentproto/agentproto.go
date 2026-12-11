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
)

// ErrUnsupported is the result error for a command the agent does not know.
const ErrUnsupported = "unsupported"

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
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Upgrade *Upgrade `json:"upgrade,omitempty"`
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
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}
