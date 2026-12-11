package service

import (
	"fmt"

	"github.com/kukumi1/fluxlite/internal/model"
)

const (
	// agentBinaryPath is where the agent build is installed on a node.
	agentBinaryPath = "/usr/local/bin/fluxlite-agent"
	// agentConfigPath holds the panel address and the token. It sits under
	// /etc/fluxlite so the node uninstaller, which removes that directory,
	// takes it along.
	agentConfigPath = "/etc/fluxlite/agent.json"
	// agentService is the unit name under both service managers.
	agentService = "fluxlite-agent"
)

// agentUnit returns the service definition for the node's service manager,
// where it goes, and the command that enables and (re)starts it. Restarting
// rather than starting makes a reinstall pick up the new build and token.
func agentUnit(init model.InitSystem) (path, unit, start string, err error) {
	exec := agentBinaryPath + " -config " + agentConfigPath
	switch init {
	case model.InitSystemd:
		return "/etc/systemd/system/" + agentService + ".service", `[Unit]
Description=fluxlite agent
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=` + exec + `
Restart=always
RestartSec=5
Nice=10
# A leak in the agent must cost the agent, never the forwarding beside it.
MemoryMax=32M

[Install]
WantedBy=multi-user.target
`, "systemctl daemon-reload && systemctl enable " + agentService + ".service && systemctl restart " + agentService + ".service", nil
	case model.InitOpenRC:
		return "/etc/init.d/" + agentService, `#!/sbin/openrc-run
description="fluxlite agent"
supervisor=supervise-daemon
command=` + agentBinaryPath + `
command_args="-config ` + agentConfigPath + `"
respawn_delay=5
respawn_max=0

depend() {
	need net
}
`, "rc-update add " + agentService + " default && rc-service --ifstarted " + agentService + " stop && rc-service " + agentService + " start", nil
	default:
		return "", "", "", fmt.Errorf("unsupported init system %q", init)
	}
}

// agentRemoval stops the agent and deletes its unit, build and settings.
// Absent pieces are not errors: removal must also finish a half-done install.
func agentRemoval(init model.InitSystem) (string, error) {
	var cmd string
	switch init {
	case model.InitSystemd:
		unit := "/etc/systemd/system/" + agentService + ".service"
		cmd = "if [ -e " + unit + " ]; then systemctl disable --now " + agentService + ".service || exit 1; fi\n" +
			"rm -f " + unit + " && systemctl daemon-reload || exit 1\n"
	case model.InitOpenRC:
		script := "/etc/init.d/" + agentService
		// rc-update del fails when the service was never added to the
		// runlevel, which is exactly the half-done install being cleaned up.
		cmd = "if [ -e " + script + " ]; then rc-service --ifstarted " + agentService + " stop || exit 1; " +
			"rc-update del " + agentService + " default >/dev/null 2>&1 || :; rm -f " + script + " || exit 1; fi\n"
	default:
		return "", fmt.Errorf("unsupported init system %q", init)
	}
	return cmd + "rm -f " + agentBinaryPath + " " + agentConfigPath + "\n", nil
}
