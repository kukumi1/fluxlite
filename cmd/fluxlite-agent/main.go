// Command fluxlite-agent runs on a node and keeps a connection open to the
// panel that installed it, pushing the node's resource usage every few
// seconds, answering the traffic audit's reads of the sing-box logs, timing
// the route probes' TCP connects and listing who is connected to the routes
// entering the node. It forwards no traffic and runs no
// commands of the panel's choosing: forwarding stays with realm and sing-box,
// which keep running whatever happens to the agent.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kukumi1/fluxlite/internal/agentaudit"
	"github.com/kukumi1/fluxlite/internal/agentmetrics"
	"github.com/kukumi1/fluxlite/internal/agentpeers"
	"github.com/kukumi1/fluxlite/internal/agentprobe"
	"github.com/kukumi1/fluxlite/internal/agentproto"
)

// version is set at build time and always equals the panel's.
var version = "dev"

const (
	dialTimeout = 15 * time.Second
	// rejectedBackoff is the wait after the panel refuses the token. The
	// panel only does that when the agent was removed or reinstalled, so
	// there is nothing to gain from asking again soon.
	rejectedBackoff = 5 * time.Minute
	minBackoff      = time.Second
	maxBackoff      = time.Minute
	// stableSession is how long a connection must last before the next
	// failure starts the backoff from the bottom again.
	stableSession = time.Minute
)

type config struct {
	PanelURL string `json:"panel_url"`
	Token    string `json:"token"`
}

var errRejected = errors.New("panel rejected the agent token")

func main() {
	configPath := flag.String("config", "/etc/fluxlite/agent.json", "agent configuration")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("fluxlite-agent", version)
		return
	}
	log.SetFlags(0)

	cfg, err := loadConfig(*configPath)
	if err != nil {
		log.Fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	a := &agent{cfg: cfg, collector: agentmetrics.New(), auditor: agentaudit.New(), peers: agentpeers.New(), probe: agentprobe.TCP}
	backoff := minBackoff
	for {
		started := time.Now()
		err := a.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errUpgraded) {
			log.Print("upgraded; exiting so the service manager starts the new build")
			return
		}
		if time.Since(started) > stableSession {
			backoff = minBackoff
		}
		wait := jitter(backoff)
		if errors.Is(err, errRejected) {
			wait = rejectedBackoff
		} else {
			backoff = min(backoff*2, maxBackoff)
		}
		log.Printf("disconnected: %v; reconnecting in %s", err, wait.Round(time.Second))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func loadConfig(path string) (config, error) {
	var cfg config
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config: %w", err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("parse config: %w", err)
	}
	cfg.PanelURL = strings.TrimRight(cfg.PanelURL, "/")
	if !strings.HasPrefix(cfg.PanelURL, "http://") && !strings.HasPrefix(cfg.PanelURL, "https://") {
		return cfg, fmt.Errorf("config panel_url %q is not an http(s) URL", cfg.PanelURL)
	}
	if cfg.Token == "" {
		return cfg, errors.New("config has no token")
	}
	return cfg, nil
}

// jitter spreads reconnects by ±20%, so agents dropped by a panel restart do
// not all return in the same instant.
func jitter(d time.Duration) time.Duration {
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}

type agent struct {
	cfg       config
	collector *agentmetrics.Collector
	auditor   *agentaudit.Reader
	peers     *agentpeers.Reader
	probe     func(context.Context, agentproto.ProbeRequest) agentproto.ProbeResult
}

func (a *agent) authHeader() http.Header {
	return http.Header{"Authorization": {"Bearer " + a.cfg.Token}}
}

// session runs one connection until it fails. It returns errUpgraded when the
// agent replaced itself and should exit.
func (a *agent) session(parent context.Context) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)

	dctx, dcancel := context.WithTimeout(ctx, dialTimeout)
	conn, resp, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(a.cfg.PanelURL, "http")+agentproto.PathSocket,
		&websocket.DialOptions{HTTPHeader: a.authHeader()})
	dcancel()
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return errRejected
		}
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)

	interval, err := a.handshake(ctx, conn)
	if err != nil {
		return err
	}
	log.Printf("connected to %s, reporting every %s", a.cfg.PanelURL, interval)

	go a.keepalive(ctx, cancel, conn)
	go a.readLoop(ctx, cancel, conn)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			err := context.Cause(ctx)
			if errors.Is(err, errUpgraded) {
				_ = conn.Close(websocket.StatusNormalClosure, "upgrading")
			}
			return err
		case <-ticker.C:
			if err := send(ctx, conn, agentproto.Message{Type: agentproto.TypeMetrics, Metrics: a.collector.Sample()}); err != nil {
				return fmt.Errorf("send metrics: %w", err)
			}
		}
	}
}

func (a *agent) handshake(ctx context.Context, conn *websocket.Conn) (time.Duration, error) {
	hello := agentproto.Hello{Version: version, Arch: runtime.GOARCH, BootID: bootID()}
	if err := send(ctx, conn, agentproto.Message{Type: agentproto.TypeHello, Hello: &hello}); err != nil {
		return 0, fmt.Errorf("send hello: %w", err)
	}
	rctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	var msg agentproto.Message
	if err := wsjson.Read(rctx, conn, &msg); err != nil {
		return 0, fmt.Errorf("read welcome: %w", err)
	}
	if msg.Type != agentproto.TypeWelcome || msg.Welcome == nil {
		return 0, fmt.Errorf("panel answered hello with %q", msg.Type)
	}
	interval := time.Duration(msg.Welcome.ReportInterval) * time.Second
	if interval < time.Second || interval > time.Minute {
		interval = agentproto.DefaultReportInterval
	}
	return interval, nil
}

// keepalive pings the panel. Reading alone cannot notice a half-open
// connection — the agent would wait for messages that never come, reporting
// into the void — so an unanswered ping ends the session and the agent
// reconnects.
func (a *agent) keepalive(ctx context.Context, cancel context.CancelCauseFunc, conn *websocket.Conn) {
	ticker := time.NewTicker(agentproto.PingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pctx, pcancel := context.WithTimeout(ctx, agentproto.PingTimeout)
			err := conn.Ping(pctx)
			pcancel()
			if err != nil {
				cancel(fmt.Errorf("panel stopped answering pings: %w", err))
				return
			}
		}
	}
}

// maxRunning bounds the panel's commands in flight. A probe can wait out its
// timeout; running commands beside the read loop keeps one from holding up
// the audit, and the bound answers a flood with "busy" instead of goroutines.
const maxRunning = 4

// readLoop must never block on a command: while it is not reading, the
// connection cannot see the panel's pongs and would be dropped as dead.
func (a *agent) readLoop(ctx context.Context, cancel context.CancelCauseFunc, conn *websocket.Conn) {
	running := make(chan struct{}, maxRunning)
	for {
		var msg agentproto.Message
		if err := wsjson.Read(ctx, conn, &msg); err != nil {
			cancel(fmt.Errorf("read: %w", err))
			return
		}
		if msg.Type != agentproto.TypeCommand || msg.Command == nil {
			continue
		}
		cmd := *msg.Command
		select {
		case running <- struct{}{}:
			go func() {
				defer func() { <-running }()
				a.run(ctx, cancel, conn, cmd)
			}()
		default:
			a.answer(ctx, cancel, conn, agentproto.Result{ID: cmd.ID, Error: agentproto.ErrBusy})
		}
	}
}

func (a *agent) run(ctx context.Context, cancel context.CancelCauseFunc, conn *websocket.Conn, cmd agentproto.Command) {
	res := agentproto.Result{ID: cmd.ID}
	upgraded := false
	switch {
	case cmd.Name == agentproto.CommandUpgrade && cmd.Upgrade != nil:
		if err := a.upgrade(ctx, *cmd.Upgrade); err != nil {
			res.Error = err.Error()
		} else {
			res.OK, upgraded = true, true
		}
	case cmd.Name == agentproto.CommandAudit && cmd.Audit != nil:
		res.OK, res.Audit = true, a.auditor.Run(ctx, *cmd.Audit)
	case cmd.Name == agentproto.CommandProbe && cmd.Probe != nil:
		probe := a.probe(ctx, *cmd.Probe)
		res.OK, res.Probe = true, &probe
	case cmd.Name == agentproto.CommandPeers && cmd.Peers != nil:
		if peers, err := a.peers.Run(*cmd.Peers); err != nil {
			res.Error = err.Error()
		} else {
			res.OK, res.Peers = true, &peers
		}
	default:
		res.Error = agentproto.ErrUnsupported
	}
	if a.answer(ctx, cancel, conn, res) && upgraded {
		cancel(errUpgraded)
	}
}

// answer sends a result, ending the session when it cannot be delivered.
func (a *agent) answer(ctx context.Context, cancel context.CancelCauseFunc, conn *websocket.Conn, res agentproto.Result) bool {
	if err := send(ctx, conn, agentproto.Message{Type: agentproto.TypeResult, Result: &res}); err != nil {
		cancel(fmt.Errorf("send result: %w", err))
		return false
	}
	return true
}

func send(ctx context.Context, conn *websocket.Conn, msg agentproto.Message) error {
	wctx, cancel := context.WithTimeout(ctx, agentproto.WriteTimeout)
	defer cancel()
	return wsjson.Write(wctx, conn, msg)
}

func bootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
