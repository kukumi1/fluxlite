//go:build linux

package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kukumi1/fluxlite/internal/agentaudit"
	"github.com/kukumi1/fluxlite/internal/agentproto"
)

// 同一个进程，agent 找到的和 SSH 脚本找到的必须逐字段一样：配置顺序、目录里的
// 文件、相对路径、读不到的配置、stderr 指向。面板按这些决定节点和日志在哪，两条
// 路有一点不同，机器在 agent 和 SSH 之间切换时节点就会忽隐忽现。
func TestAgentDiscoveryMatchesScript(t *testing.T) {
	got := discoverBoth(t, "sing-box", "sing-box", "run", "-c", "main.json", "-C", "conf.d", "--config=missing.json")
	if got.kind != "" || len(got.configs) != 3 || len(got.args) != 3 || len(got.missing) != 1 || !got.stderrOK {
		t.Fatalf("场景没覆盖到: %+v", *got)
	}
	if l := resolveLog(got); l.id != "" || l.detail == "" {
		t.Fatalf("读不到的配置应让日志不可读: %+v", l)
	}
}

// 3x-ui 把 xray 放在 bin/xray-linux-<架构>，内核的 comm 只留 15 个字节；xray 用
// Go 风格的单横线参数。sing-box 的 -C 对 xray 不算数。
func TestAgentDiscoveryMatchesScriptForXray(t *testing.T) {
	got := discoverBoth(t, "xray-linux-amd64", "xray-linux-amd6", "-c", "main.json", "-confdir=conf.d", "-config", "missing.json", "-C", "ignored")
	if got.kind != agentproto.KindXray || len(got.configs) != 3 || len(got.args) != 3 || len(got.missing) != 1 {
		t.Fatalf("场景没覆盖到: %+v", *got)
	}
}

// discoverBoth starts a stand-in process named bin, which the kernel shows as
// comm, and finds it through the script and through the agent. They must
// agree; the agent's view is returned.
func discoverBoth(t *testing.T, bin, comm string, args ...string) *procReport {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"main.json":          `{"log":{"level":"info"},"inbounds":[{"type":"vless","tag":"a","listen_port":1234}]}` + "\n",
		"conf.d/10-in.json":  `{"inbounds":[{"type":"shadowsocks","tag":"b","listen_port":2345}]}`,
		"conf.d/20-log.json": `{"log":{"output":"box.log"}}` + "\n",
		"conf.d/notes.txt":   "not a config",
		"bin/" + bin:         "#!/bin/sh\nsleep 60\n",
	}
	for name, content := range files {
		p := dir + "/" + name
		if err := os.MkdirAll(p[:strings.LastIndexByte(p, '/')], 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stderr, err := os.Create(dir + "/stderr.log")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stderr.Close() })

	// 内核把脚本进程的 comm 设成脚本文件名，所以这就是一个叫 bin 的进程。
	proc := exec.Command(dir+"/bin/"+bin, args...)
	proc.Dir, proc.Stderr = dir, stderr
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
	pid := strconv.Itoa(proc.Process.Pid)
	for deadline := time.Now().Add(3 * time.Second); ; {
		got, _ := os.ReadFile("/proc/" + pid + "/comm")
		if strings.TrimSpace(string(got)) == comm {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("假进程没起来: %q", got)
		}
		time.Sleep(20 * time.Millisecond)
	}

	out, err := exec.Command("sh", "-c", "M="+auditMarker+"\n"+fmt.Sprintf(discoverScript, configReadLimit)).Output()
	if err != nil {
		t.Fatalf("脚本执行失败: %v", err)
	}
	want := findProc(parseAuditOutput(string(out)).procs, pid)
	report := agentaudit.New().Run(context.Background(), agentproto.AuditRequest{ConfigLimit: configReadLimit})
	got := findProc(outputFromReport(report).procs, pid)
	if want == nil || got == nil {
		t.Fatalf("没找到进程 %s: 脚本 %v agent %v", pid, want != nil, got != nil)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("两条路结果不同\n脚本: %+v\nagent: %+v", *want, *got)
	}
	if got.cwd != dir {
		t.Fatalf("工作目录 = %q", got.cwd)
	}
	return got
}

func findProc(procs []*procReport, pid string) *procReport {
	for _, p := range procs {
		if p.pid == pid {
			return p
		}
	}
	return nil
}

// TestLiveXrayDiscovery reads this machine's own xray when FLUXLITE_LIVE_XRAY
// is set: the agent must find it, its access log, and connections in the
// log's tail. It only reads.
func TestLiveXrayDiscovery(t *testing.T) {
	if os.Getenv("FLUXLITE_LIVE_XRAY") == "" {
		t.Skip("FLUXLITE_LIVE_XRAY not set")
	}
	out := outputFromReport(agentaudit.New().Run(context.Background(), agentproto.AuditRequest{ConfigLimit: configReadLimit}))
	for _, p := range out.procs {
		if p.kind != agentproto.KindXray {
			continue
		}
		l := resolveLog(p)
		if l.path == "" || l.xray == nil {
			t.Fatalf("xray %s: no readable access log: %s", p.pid, l.detail)
		}
		t.Logf("xray %s: %s, api outbound %q, blackholes %v", p.pid, l.detail, l.xray.APITag, l.xray.Blackholes)
		for _, in := range l.cfg.Inbounds {
			t.Logf("  inbound %s %s :%d", in.Tag, in.Type, in.Port)
		}
		data, err := os.ReadFile(l.path)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > 256<<10 {
			data = data[len(data)-256<<10:]
		}
		src := &logSource{xray: l.xray}
		for _, in := range l.cfg.Inbounds {
			src.nodes = append(src.nodes, &auditNode{tag: in.Tag, typ: in.Type, port: in.Port})
		}
		users := map[string]int{}
		unknown := 0
		conns := src.feed(strings.Split(string(data), "\n"), time.Now())
		for _, c := range conns {
			users[c.User]++
			if src.lookup("", c.Inbound) == nil {
				unknown++
			}
		}
		if len(conns) == 0 {
			t.Fatal("no connections in the log's tail")
		}
		t.Logf("%d connections, %d on inbounds not in the config, by user: %v", len(conns), unknown, users)
		return
	}
	t.Fatal("no xray process found")
}
