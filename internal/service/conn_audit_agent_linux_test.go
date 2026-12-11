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

// 同一个 sing-box 进程，agent 找到的和 SSH 脚本找到的必须逐字段一样：配置顺序、
// -C 目录里的文件、相对路径、读不到的配置、stderr 指向。面板按这些决定节点和日志
// 在哪，两条路有一点不同，机器在 agent 和 SSH 之间切换时节点就会忽隐忽现。
func TestAgentDiscoveryMatchesScript(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"main.json":          `{"log":{"level":"info"},"inbounds":[{"type":"vless","tag":"a","listen_port":1234}]}` + "\n",
		"conf.d/10-in.json":  `{"inbounds":[{"type":"shadowsocks","tag":"b","listen_port":2345}]}`,
		"conf.d/20-log.json": `{"log":{"output":"box.log"}}` + "\n",
		"conf.d/notes.txt":   "not a config",
		"bin/sing-box":       "#!/bin/sh\nsleep 60\n",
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
	defer stderr.Close()

	// 内核把脚本进程的 comm 设成脚本文件名，所以这就是一个叫 sing-box 的进程。
	box := exec.Command(dir+"/bin/sing-box", "run", "-c", "main.json", "-C", "conf.d", "--config=missing.json")
	box.Dir, box.Stderr = dir, stderr
	if err := box.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = box.Process.Kill(); _ = box.Wait() })
	pid := strconv.Itoa(box.Process.Pid)
	for deadline := time.Now().Add(3 * time.Second); ; {
		comm, _ := os.ReadFile("/proc/" + pid + "/comm")
		if strings.TrimSpace(string(comm)) == "sing-box" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("假 sing-box 没起来: %q", comm)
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
	if len(got.configs) != 3 || len(got.args) != 3 || len(got.missing) != 1 || !got.stderrOK || got.cwd != dir {
		t.Fatalf("场景没覆盖到: %+v", *got)
	}
	if l := resolveLog(got); l.id != "" || l.detail == "" {
		t.Fatalf("读不到的配置应让日志不可读: %+v", l)
	}
}

func findProc(procs []*procReport, pid string) *procReport {
	for _, p := range procs {
		if p.pid == pid {
			return p
		}
	}
	return nil
}
