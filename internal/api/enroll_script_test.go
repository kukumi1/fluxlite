package api

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kukumi1/fluxlite/internal/service"
)

func TestEnrollScriptSSHPort(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil && runtime.GOOS == "windows" {
		if git, gitErr := exec.LookPath("git"); gitErr == nil {
			sh, err = exec.LookPath(filepath.Join(filepath.Dir(git), "..", "bin", "sh.exe"))
		}
	}
	if err != nil {
		t.Skip("POSIX shell unavailable")
	}
	// Execute only the payload assembly, with no real system probes or HTTP.
	_, tail, ok := strings.Cut(enrollScript, "step 6/6 \"向面板注册\"")
	payload, _, found := strings.Cut(tail, "RESP=")
	if !ok || !found {
		t.Fatal("cannot locate enrollment payload")
	}
	const setup = `
set -eu
TOKEN=test ARCH=amd64 OSID=alpine INIT=openrc REALM_VER=1
SSHD_CONF=sshd_config
sshd() { printf '%s\n' "$SSHD_OUTPUT"; }
hostname() { echo test-host; }
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sshd_config"), []byte("# Port 555\nPort invalid\n  PORT 02223\nPort 23\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		output string
		want   int
	}{
		{"Port 2222\nport 2224", 2222}, {"", 2223}, {"port 00080", 80},
		{"port 1", 1}, {"port 65535", 65535}, {"port 0", 22}, {"port 65536", 22}, {"port +23", 22},
	} {
		cmd := exec.Command(sh, "-c", setup+payload+`printf '%s' "$PAYLOAD"`)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "SSHD_OUTPUT="+tc.output)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("script: %v: %s", err, out)
		}
		var report service.EnrollReport
		if err := json.Unmarshal(out, &report); err != nil || report.SSHPort != tc.want || report.Hostname != "test-host" {
			t.Errorf("sshd output %q: expected port %d, got %s (%v)", tc.output, tc.want, out, err)
		}
	}
}
