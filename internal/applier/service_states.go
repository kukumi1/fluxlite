package applier

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/sshx"
)

// statesReuse is how long one listing of a node's relays answers for every
// route on it. Routes are sampled together every few seconds, so this covers
// one sampling round and never the next.
const statesReuse = 5 * time.Second

// serviceStates caches which relay services run on each node. Sampling asks
// per route, but a node carrying several routes used to answer one SSH
// command per route per round; now it answers one for all of them.
type serviceStates struct {
	mu    sync.Mutex
	nodes map[int64]*nodeServices
}

type nodeServices struct {
	// mu serializes the listing, so routes sampled at the same moment share
	// one command instead of each sending their own.
	mu     sync.Mutex
	at     time.Time
	active map[string]bool
}

func (s *serviceStates) node(id int64) *nodeServices {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nodes == nil {
		s.nodes = map[int64]*nodeServices{}
	}
	n := s.nodes[id]
	if n == nil {
		n = &nodeServices{}
		s.nodes[id] = n
	}
	return n
}

// lookup returns the node's active services, listing them with fetch unless
// a listing younger than statesReuse is at hand. A failed listing is not
// kept: the next caller asks again.
func (s *serviceStates) lookup(ctx context.Context, nodeID int64, fetch func(context.Context) (map[string]bool, error)) (map[string]bool, error) {
	n := s.node(nodeID)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.active != nil && time.Since(n.at) < statesReuse {
		return n.active, nil
	}
	active, err := fetch(ctx)
	if err != nil {
		return nil, err
	}
	n.active, n.at = active, time.Now()
	return active, nil
}

// forget drops a node's listing after the panel started or stopped one of
// its relays, so the next sample sees the change.
func (s *serviceStates) forget(nodeID int64) {
	n := s.node(nodeID)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.active = nil
}

// listServicesCommand prints the name of every relay service that is
// running, one per line. A unit systemd has not loaded is not running, which
// is what `systemctl is-active` says about it as well. Some systemd versions
// mark a failed unit with a leading "●" even under --plain; that shifts its
// columns, so its third is never "active", which is right for a failed unit.
func listServicesCommand(init model.InitSystem) (string, error) {
	switch init {
	case model.InitSystemd:
		return `systemctl list-units --all --plain --no-legend --no-pager 'fluxlite-relay@*' 2>/dev/null |` +
			` awk '$3 == "active" { sub(/\.service$/, "", $1); print $1 }'`, nil
	case model.InitOpenRC:
		return `for f in /etc/init.d/fluxlite-*; do [ -e "$f" ] || continue; s=${f##*/};` +
			` rc-service "$s" status >/dev/null 2>&1 && echo "$s"; done; :`, nil
	default:
		return "", fmt.Errorf("unsupported init system %q", init)
	}
}

func parseServices(out string) map[string]bool {
	active := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			active[name] = true
		}
	}
	return active
}

func (a *Applier) listServices(ctx context.Context, node *model.Node) (map[string]bool, error) {
	cmd, err := listServicesCommand(node.InitSystem)
	if err != nil {
		return nil, err
	}
	client, err := a.pool.Get(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", node.Name, err)
	}
	res, err := sshx.RunCheck(ctx, client.Client, cmd)
	if err != nil {
		return nil, fmt.Errorf("check service state: %w", err)
	}
	return parseServices(res), nil
}
