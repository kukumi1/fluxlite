// Package applier reconciles a node's on-disk state with the configuration a
// route plan calls for.
//
// Every write is guarded by a hash comparison. realm has no config reload, so
// applying an unchanged configuration would restart the relay and drop live
// connections for nothing.
package applier

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/planner"
	"github.com/kukumi1/fluxlite/internal/sshx"
)

const realmPath = "/usr/local/bin/realm"

// Applier deploys route plans onto nodes.
type Applier struct {
	pool   *sshx.Pool
	realm  RealmSource
	states serviceStates
}

func New(pool *sshx.Pool, realm RealmSource) *Applier {
	return &Applier{pool: pool, realm: realm}
}

// HopOutcome describes what happened on one hop.
type HopOutcome struct {
	NodeName string `json:"node_name"`
	HopOrder int    `json:"hop_order"`
	Listen   int    `json:"listen"`
	Remote   string `json:"remote"`
	Changed  bool   `json:"changed"`
	Action   string `json:"action"`
	Error    string `json:"error,omitempty"`

	// Accounting reports what happened to this hop's byte counters. A rebuild
	// restarts them from zero, which invalidates the stored baseline.
	Accounting AcctState `json:"accounting"`

	// AccountingError explains an unavailable counter. Without it a hop that
	// silently refuses to count is indistinguishable from one nobody has
	// polled yet, and there is nothing to search the logs for.
	AccountingError string `json:"accounting_error,omitempty"`
}

// Result aggregates the outcome of applying a route.
type Result struct {
	RouteName string       `json:"route_name"`
	Hops      []HopOutcome `json:"hops"`
}

// Failed reports whether any hop errored.
func (r *Result) Failed() bool {
	for _, h := range r.Hops {
		if h.Error != "" {
			return true
		}
	}
	return false
}

// Apply deploys every hop of a plan. Hops are configured from the last one
// backwards so that a relay never points at a listener that does not exist
// yet; the entry hop goes live only once the whole chain behind it is up.
func (a *Applier) Apply(ctx context.Context, plan *planner.Plan) (*Result, error) {
	result := &Result{RouteName: plan.Route.Name}
	outcomes := make([]HopOutcome, len(plan.Hops))

	for i := len(plan.Hops) - 1; i >= 0; i-- {
		hop := plan.Hops[i]
		outcome := HopOutcome{
			NodeName: hop.Node.Name,
			HopOrder: hop.HopOrder,
			Listen:   hop.Listen,
			Remote:   hop.Remote,
		}

		changed, action, acct, err := a.applyHop(ctx, &hop)
		outcome.Changed = changed
		outcome.Action = action
		outcome.Accounting = acct.state
		outcome.AccountingError = acct.detail
		if err != nil {
			outcome.Error = err.Error()
		}
		outcomes[i] = outcome

		// A broken hop makes every hop in front of it pointless, and bringing
		// the entry online would only advertise a dead path.
		if err != nil {
			for j := i - 1; j >= 0; j-- {
				outcomes[j] = HopOutcome{
					NodeName: plan.Hops[j].Node.Name,
					HopOrder: plan.Hops[j].HopOrder,
					Listen:   plan.Hops[j].Listen,
					Remote:   plan.Hops[j].Remote,
					Action:   "skipped",
					Error:    "upstream hop failed",
				}
			}
			break
		}
	}

	result.Hops = outcomes
	return result, nil
}

// acctResult pairs a counter outcome with the reason it is not usable.
type acctResult struct {
	state  AcctState
	detail string
}

func (a *Applier) applyHop(ctx context.Context, hop *planner.HopPlan) (bool, string, acctResult, error) {
	client, err := a.pool.Get(ctx, hop.Node)
	if err != nil {
		return false, "unreachable", acctResult{state: AcctUnavailable}, fmt.Errorf("connect: %w", err)
	}

	replacedRealm, err := a.ensureRealm(ctx, client.Client, hop.Node)
	if err != nil {
		return false, "realm-install-failed", acctResult{state: AcctUnavailable}, err
	}
	if err := a.ensureUnit(ctx, client.Client, hop.Node, hop.RouteSlug); err != nil {
		return false, "unit-install-failed", acctResult{state: AcctUnavailable}, err
	}

	// Counting is diagnostics, not forwarding. A node that will not take the
	// counter rules still relays traffic perfectly well, so this never fails
	// the hop — it only leaves that hop's traffic reported as unknown.
	acct := acctResult{state: AcctUnavailable}
	if state, aerr := a.ensureAccounting(ctx, client.Client, hop.RouteSlug, hop.Listen, hop.ListenIPv6); aerr != nil {
		acct.detail = aerr.Error()
	} else {
		acct.state = state
	}

	current, err := a.currentConfig(ctx, client.Client, hop.ConfigPath)
	if err != nil {
		return false, "read-config-failed", acct, err
	}
	if current == hop.Config {
		// A replaced binary does not reach the running process. Left alone the
		// relay keeps serving the old build while `realm --version` reports the
		// new one, so the panel would claim an upgrade that never took effect.
		if replacedRealm {
			if err := a.restart(ctx, client.Client, hop.Node, hop.RouteSlug); err != nil {
				return false, "restart-failed", acct, err
			}
			return true, "realm-upgraded", acct, nil
		}

		// Still confirm the service is actually running: a matching config on
		// a dead relay is the failure mode that hides longest.
		active, err := a.isActive(ctx, client.Client, hop.Node, hop.RouteSlug)
		if err != nil {
			return false, "status-check-failed", acct, err
		}
		if active {
			return false, "unchanged", acct, nil
		}
		if err := a.restart(ctx, client.Client, hop.Node, hop.RouteSlug); err != nil {
			return false, "restart-failed", acct, err
		}
		return true, "restarted-dead-service", acct, nil
	}

	if err := sshx.WriteFile(ctx, client.Client, hop.ConfigPath, []byte(hop.Config), "0600"); err != nil {
		return false, "write-config-failed", acct, err
	}
	if err := a.restart(ctx, client.Client, hop.Node, hop.RouteSlug); err != nil {
		return false, "restart-failed", acct, err
	}
	return true, "applied", acct, nil
}

// ensureRealm installs or upgrades the pinned realm build on the node and
// makes sure the directories it needs exist. It reports whether the binary on
// disk was replaced, which the caller must turn into a restart: an already
// running relay goes on serving the build it started with.
func (a *Applier) ensureRealm(ctx context.Context, client *ssh.Client, node *model.Node) (bool, error) {
	// These must be created unconditionally. realm refuses to start when it
	// cannot open its log file, and a node that already carries the right
	// realm build would otherwise skip directory creation entirely and end up
	// in a restart loop.
	if _, err := sshx.RunCheck(ctx, client, "mkdir -p /etc/fluxlite/realm /var/log/fluxlite"); err != nil {
		return false, fmt.Errorf("create directories: %w", err)
	}

	res, err := sshx.Run(ctx, client, realmPath+" --version 2>/dev/null | head -1")
	if err != nil {
		return false, fmt.Errorf("check realm: %w", err)
	}
	installed := ""
	if fields := strings.Fields(strings.TrimSpace(res.Stdout)); len(fields) >= 2 {
		installed = fields[1]
	}
	if installed == a.realm.Version() {
		return false, nil
	}

	bin, err := a.realm.Binary(ctx, node.Arch)
	if err != nil {
		return false, fmt.Errorf("obtain realm for %s: %w", node.Arch, err)
	}
	if err := sshx.WriteFile(ctx, client, realmPath, bin, "0755"); err != nil {
		return false, fmt.Errorf("upload realm: %w", err)
	}
	if _, err := sshx.RunCheck(ctx, client, realmPath+" --version"); err != nil {
		return false, fmt.Errorf("verify realm after upload: %w", err)
	}

	// A first install is not an upgrade: nothing is running yet, and the
	// caller is about to start it anyway.
	return installed != "", nil
}

// ensureUnit installs the service definition for the node's init system.
func (a *Applier) ensureUnit(ctx context.Context, client *ssh.Client, node *model.Node, slug string) error {
	cmds, err := commandsFor(node.InitSystem, slug)
	if err != nil {
		return err
	}

	switch node.InitSystem {
	case model.InitSystemd:
		current, err := a.currentConfig(ctx, client, systemdUnitPath)
		if err != nil {
			return err
		}
		if current != systemdTemplateUnit {
			if err := sshx.WriteFile(ctx, client, systemdUnitPath, []byte(systemdTemplateUnit), "0644"); err != nil {
				return fmt.Errorf("write systemd unit: %w", err)
			}
			if _, err := sshx.RunCheck(ctx, client, cmds.reloadUnits); err != nil {
				return fmt.Errorf("daemon-reload: %w", err)
			}
		}
	case model.InitOpenRC:
		script := openrcScript(slug)
		path := openrcScriptPath(slug)
		current, err := a.currentConfig(ctx, client, path)
		if err != nil {
			return err
		}
		if current != script {
			if err := sshx.WriteFile(ctx, client, path, []byte(script), "0755"); err != nil {
				return fmt.Errorf("write openrc script: %w", err)
			}
		}
	default:
		return fmt.Errorf("unsupported init system %q on node %s", node.InitSystem, node.Name)
	}

	if _, err := sshx.Run(ctx, client, cmds.enable); err != nil {
		return fmt.Errorf("enable service: %w", err)
	}
	return nil
}

// currentConfig reads a remote file, treating absence as empty content.
func (a *Applier) currentConfig(ctx context.Context, client *ssh.Client, path string) (string, error) {
	res, err := sshx.Run(ctx, client, "cat "+sshx.Quote(path)+" 2>/dev/null")
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return res.Stdout, nil
}

func (a *Applier) restart(ctx context.Context, client *ssh.Client, node *model.Node, slug string) error {
	defer a.states.forget(node.ID)
	cmds, err := commandsFor(node.InitSystem, slug)
	if err != nil {
		return err
	}
	if _, err := sshx.RunCheck(ctx, client, cmds.restart); err != nil {
		return fmt.Errorf("restart service: %w (%s)", err, a.serviceDetail(ctx, client, cmds))
	}

	// A restart command succeeding proves nothing: with Restart=always a relay
	// that dies on startup leaves systemd reporting success while the service
	// sits in a crash loop. Confirm it is still alive a moment later.
	if err := sleepCtx(ctx, 2*time.Second); err != nil {
		return err
	}
	active, err := a.isActive(ctx, client, node, slug)
	if err != nil {
		return err
	}
	if !active {
		return fmt.Errorf("service did not stay running after restart: %s",
			a.serviceDetail(ctx, client, cmds))
	}
	return nil
}

// serviceDetail collects whatever the service manager and realm's own log can
// say about a failure, so the operator is not left with a bare exit code.
func (a *Applier) serviceDetail(ctx context.Context, client *ssh.Client, cmds commands) string {
	var parts []string
	if status, err := sshx.Run(ctx, client, cmds.status); err == nil {
		if s := strings.TrimSpace(status.Stdout); s != "" {
			parts = append(parts, s)
		}
	}
	if logs, err := sshx.Run(ctx, client, cmds.recentLog); err == nil {
		if s := strings.TrimSpace(logs.Stdout); s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " | ")
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (a *Applier) isActive(ctx context.Context, client *ssh.Client, node *model.Node, slug string) (bool, error) {
	cmds, err := commandsFor(node.InitSystem, slug)
	if err != nil {
		return false, err
	}
	res, err := sshx.Run(ctx, client, cmds.isActive)
	if err != nil {
		return false, fmt.Errorf("check service state: %w", err)
	}
	return strings.TrimSpace(res.Stdout) == "active", nil
}

// Remove stops and deletes a route's deployment from a node.
func (a *Applier) Remove(ctx context.Context, node *model.Node, slug string) error {
	defer a.states.forget(node.ID)
	client, err := a.pool.Get(ctx, node)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", node.Name, err)
	}
	cmds, err := commandsFor(node.InitSystem, slug)
	if err != nil {
		return err
	}

	if _, err := sshx.Run(ctx, client.Client, cmds.stop); err != nil {
		return fmt.Errorf("stop service: %w", err)
	}
	if _, err := sshx.Run(ctx, client.Client, cmds.disable); err != nil {
		return fmt.Errorf("disable service: %w", err)
	}

	paths := []string{planner.ConfigPath(slug)}
	if node.InitSystem == model.InitOpenRC {
		paths = append(paths, openrcScriptPath(slug))
	}
	for _, p := range paths {
		if _, err := sshx.Run(ctx, client.Client, "rm -f "+sshx.Quote(p)); err != nil {
			return fmt.Errorf("remove %s: %w", p, err)
		}
	}
	if node.InitSystem == model.InitSystemd {
		if _, err := sshx.Run(ctx, client.Client, cmds.reloadUnits); err != nil {
			return fmt.Errorf("daemon-reload: %w", err)
		}
	}

	// Counters left behind would keep tallying whatever takes the port next,
	// under the name of a route that no longer exists.
	if err := removeAccounting(ctx, client.Client, slug); err != nil {
		return err
	}
	return nil
}

// Status reports whether a route's relay is running on a node. One listing
// of the node's relays answers every route sampled in the same round.
func (a *Applier) Status(ctx context.Context, node *model.Node, slug string) (bool, error) {
	svc := serviceName(node.InitSystem, slug)
	if svc == "" {
		return false, fmt.Errorf("unsupported init system %q", node.InitSystem)
	}
	active, err := a.states.lookup(ctx, node.ID, func(ctx context.Context) (map[string]bool, error) {
		return a.listServices(ctx, node)
	})
	if err != nil {
		return false, err
	}
	return active[svc], nil
}

// InstallRealm puts the pinned realm build on a node without deploying a
// route. A node carries no relay until a route reaches it, so its kernel would
// otherwise stay absent until the first deploy — leaving an operator unable to
// tell "not needed yet" apart from "install is broken" until the moment they
// need it to work.
func (a *Applier) InstallRealm(ctx context.Context, node *model.Node) (bool, error) {
	client, err := a.pool.Get(ctx, node)
	if err != nil {
		return false, fmt.Errorf("connect to %s: %w", node.Name, err)
	}
	return a.ensureRealm(ctx, client.Client, node)
}

// deployedCommand lists the slug of every relay a node carries, wherever it
// left a trace: a config file, an enabled or loaded systemd instance, or an
// OpenRC script. A route torn down half way can leave any one of them behind.
// OpenRC scripts are recognised by their realm command line, because managed
// sing-box services share the fluxlite- prefix in /etc/init.d.
const deployedCommand = `for f in /etc/fluxlite/realm/*.toml; do [ -f "$f" ] && basename "$f" .toml; done
for f in /etc/systemd/system/*.wants/fluxlite-relay@*.service; do [ -e "$f" ] || [ -L "$f" ] || continue; n="${f##*/fluxlite-relay@}"; echo "${n%.service}"; done
systemctl list-units --all --plain --no-legend 'fluxlite-relay@*' 2>/dev/null | awk '{ n = $1; sub(/^fluxlite-relay@/, "", n); sub(/\.service$/, "", n); print n }'
for f in /etc/init.d/fluxlite-*; do [ -f "$f" ] && grep -q '^command="/usr/local/bin/realm"' "$f" && echo "${f#/etc/init.d/fluxlite-}"; done
true`

// slugPattern is what makeSlug can produce. Anything else found on a node was
// not put there by the panel and is never touched.
var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Deployed reports the slugs of all relays present on a node.
func (a *Applier) Deployed(ctx context.Context, node *model.Node) ([]string, error) {
	client, err := a.pool.Get(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", node.Name, err)
	}
	res, err := sshx.RunCheck(ctx, client.Client, deployedCommand)
	if err != nil {
		return nil, fmt.Errorf("list relays on %s: %w", node.Name, err)
	}
	return parseDeployed(res), nil
}

func parseDeployed(out string) []string {
	seen := make(map[string]bool)
	var slugs []string
	for _, line := range strings.Split(out, "\n") {
		slug := strings.TrimSpace(line)
		if !slugPattern.MatchString(slug) || seen[slug] {
			continue
		}
		seen[slug] = true
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)
	return slugs
}
