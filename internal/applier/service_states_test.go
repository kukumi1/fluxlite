package applier

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kukumi1/fluxlite/internal/model"
)

// 同一轮里同一台机器上的多条链路只查一次；查失败不缓存；面板重启或停掉服务后
// 立刻重查，不能拿旧结果。
func TestServiceStatesListOncePerRound(t *testing.T) {
	var s serviceStates
	calls := 0
	fetch := func(context.Context) (map[string]bool, error) {
		calls++
		return map[string]bool{"fluxlite-relay@a": true}, nil
	}
	for range 3 {
		active, err := s.lookup(context.Background(), 1, fetch)
		if err != nil || !active["fluxlite-relay@a"] {
			t.Fatalf("%v %v", active, err)
		}
	}
	if calls != 1 {
		t.Fatalf("同一轮应只查一次，查了 %d 次", calls)
	}
	if _, err := s.lookup(context.Background(), 2, fetch); err != nil || calls != 2 {
		t.Fatalf("另一台机器要单独查: %d %v", calls, err)
	}

	s.forget(1)
	if _, err := s.lookup(context.Background(), 1, fetch); err != nil || calls != 3 {
		t.Fatalf("服务变动后应重查: %d %v", calls, err)
	}

	s.forget(1)
	if _, err := s.lookup(context.Background(), 1, func(context.Context) (map[string]bool, error) {
		return nil, errors.New("ssh down")
	}); err == nil {
		t.Fatal("查询失败应报错")
	}
	if _, err := s.lookup(context.Background(), 1, fetch); err != nil || calls != 4 {
		t.Fatalf("失败的结果不该被缓存: %d %v", calls, err)
	}
}

// 在真 shell 里用假的 systemctl 跑列表命令：运行中的算在跑，停了的、失败的（有的
// 版本即使 --plain 也带「●」）都不算，和 systemctl is-active 的判断一致。
func TestSystemdListingMatchesIsActive(t *testing.T) {
	sh := lookShell(t)
	dir := t.TempDir()
	fake := `#!/bin/sh
cat <<'OUT'
fluxlite-relay@up.service       loaded active   running fluxlite relay up
fluxlite-relay@down.service     loaded inactive dead    fluxlite relay down
● fluxlite-relay@crash.service  loaded failed   failed  fluxlite relay crash
fluxlite-relay@start.service    loaded activating start fluxlite relay start
OUT
`
	writeExec(t, filepath.Join(dir, "systemctl"), fake)
	cmd, err := listServicesCommand(model.InitSystemd)
	if err != nil {
		t.Fatal(err)
	}
	out := runWithPath(t, sh, dir, cmd)
	got := parseServices(out)
	if len(got) != 1 || !got[serviceName(model.InitSystemd, "up")] {
		t.Fatalf("只有 up 在跑: %v (输出 %q)", got, out)
	}
}

func TestOpenRCListingParses(t *testing.T) {
	sh := lookShell(t)
	cmd, err := listServicesCommand(model.InitOpenRC)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(sh, "-n", "-c", cmd).CombinedOutput(); err != nil {
		t.Fatalf("OpenRC 命令语法错误: %v %s", err, out)
	}
}

// 机器上没有 iptables 时，前导脚本会 exit；它必须只退出自己那一段，ip6tables 的
// 计数照样要读出来。
func TestCountersReadOneFamilyWithoutTheOther(t *testing.T) {
	sh := lookShell(t)
	dir := t.TempDir()
	writeExec(t, filepath.Join(dir, "ip6tables"), `#!/bin/sh
echo "      7      700 ACCEPT tcp -- * * ::/0 ::/0 tcp dpt:443 /* fluxlite:r6:in */"
`)
	out := runWithPath(t, sh, dir, readCountersCommand())
	found := false
	for _, line := range strings.Split(out, "\n") {
		if m := acctLine.FindStringSubmatch(line); m != nil && m[2] == "r6" && m[1] == "700" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ip6tables 的计数没读出来: %q", out)
	}
}

func lookShell(t *testing.T) string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("没有 sh")
	}
	return sh
}

func writeExec(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

// runWithPath runs cmd with dir first on PATH, so the fakes there shadow any
// real tool of the same name.
func runWithPath(t *testing.T, sh, dir, cmd string) string {
	t.Helper()
	c := exec.Command(sh, "-c", cmd)
	sep := ":"
	if runtime.GOOS == "windows" {
		sep = ";"
	}
	c.Env = append(os.Environ(), "PATH="+dir+sep+os.Getenv("PATH"))
	out, err := c.Output()
	if err != nil {
		t.Fatalf("命令失败: %v", err)
	}
	return string(out)
}
