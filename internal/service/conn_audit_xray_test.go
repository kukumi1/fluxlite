package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kukumi1/fluxlite/internal/agentproto"
	"github.com/kukumi1/fluxlite/internal/audit"
	"github.com/kukumi1/fluxlite/internal/model"
)

// DMIT-US 上 3x-ui 的 xray：x-ui 用相对路径 -c bin/config.json 启动它，访问日志
// 写到配置里指定的文件，入站有 x-ui 自己的 API、vless 和 trojan。
func xuiDiscovery(logPath string) string {
	m := auditMarker + " "
	return strings.Join([]string{
		m + "DISC",
		m + "PROC 61317",
		m + "KIND xray",
		m + "CWD /usr/local/x-ui",
		m + "EXE /usr/local/x-ui/bin/xray-linux-amd64",
		m + "CG 0::/system.slice/x-ui.service",
		m + "FD2 /dev/null",
		m + "CFG c /usr/local/x-ui/bin/config.json",
		`{"log":{"access":"` + logPath + `","loglevel":"info"},"api":{"tag":"api"},`,
		`"inbounds":[{"listen":"127.0.0.1","port":62789,"protocol":"tunnel","tag":"api"},{"port":2083,"protocol":"vless","tag":"in-2083-tcp"},{"port":443,"protocol":"trojan","tag":"inbound-443"}],`,
		`"outbounds":[{"protocol":"freedom","tag":"direct"},{"protocol":"blackhole","tag":"blocked"}]}`,
		"",
		m + "CFGEND",
		m + "DEND",
	}, "\n") + "\n"
}

func TestXrayAccessLogBecomesRecords(t *testing.T) {
	// The machine's path is what the config names; the test serves its
	// content from a local file.
	const logID = "f:/var/log/x-ui/access.log"
	logPath := filepath.Join(t.TempDir(), "access.log")
	if err := os.WriteFile(logPath, []byte("2026/12/12 04:00:00 from 198.51.100.1:1 accepted tcp:old.example:443 [inbound-443 >> direct] email: old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	node := &model.Node{ID: 64, Name: "DMIT-US"}
	a := newConnAudit()
	read := func() {
		t.Helper()
		out := parseAuditOutput(xuiDiscovery("/var/log/x-ui/access.log"))
		m := a.machine(node.ID)
		if src := m.sources[logID]; src != nil {
			data, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			fi, _ := os.Stat(logPath)
			chunk := &fileChunk{stat: true, inode: "1", size: fi.Size()}
			if src.file != nil {
				chunk.data = string(data[src.file.offset:])
			}
			out.files[src.id] = chunk
		}
		if fixes := a.apply(node, out, nil, time.Now()); len(fixes) != 0 {
			t.Fatalf("xray 的配置面板从不改: %+v", fixes)
		}
	}

	read() // 认出进程和日志
	read() // 记下日志末尾，旧内容不回放
	if _, total := a.ring.Page(1, 10, audit.Filter{}); total != 0 {
		t.Fatal("面板启动前的日志不该回放")
	}
	src := a.machines[64].sources[logID]
	if src == nil || src.xray == nil || len(src.nodes) != 3 {
		t.Fatalf("xray 日志源没认出来: %+v", src)
	}

	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(strings.Join([]string{
		"2026/12/12 04:14:15.009115 from 127.0.0.1:34034 accepted tcp:127.0.0.1:62789 [api -> api]",
		"2026/12/12 04:14:31.344644 from 198.51.100.7:64145 accepted tcp:chatgpt.com:443 [inbound-443 >> direct] email: renyuanxing",
		"2026/12/12 04:14:34.183306 from 203.0.113.9:58875 accepted tcp:ads.example:443 [inbound-443 -> blocked] email: 鱿鱼",
		"2026/12/12 04:14:37.224493 from tcp:203.0.113.9:55267 accepted udp:apple-relay.cloudflare.com:443 [in-2083-tcp >> direct] email: 鱿鱼",
		"2026/12/12 04:14:38.000000 [Info] app/proxyman/inbound: connection ends",
		"",
	}, "\n"))
	f.Close()
	read()

	got, total := a.ring.Page(1, 10, audit.Filter{})
	if total != 3 {
		t.Fatalf("x-ui 的 API 轮询和非访问行不该成记录: %+v", got)
	}
	byTarget := map[string]audit.Record{}
	for _, r := range got {
		byTarget[r.Target] = r
	}
	if r := byTarget["chatgpt.com:443"]; r.Client != "renyuanxing" || r.ClientIP != "198.51.100.7" || r.Name != "DMIT-US:443" || r.Protocol != "trojan" || r.Port != 443 || r.Blocked {
		t.Errorf("trojan 记录 = %+v", r)
	}
	if r := byTarget["ads.example:443"]; !r.Blocked || r.Client != "鱿鱼" {
		t.Errorf("进了 blackhole 出站要标成拦截: %+v", r)
	}
	if r := byTarget["apple-relay.cloudflare.com:443"]; r.Name != "DMIT-US:2083" || r.Protocol != "vless" || r.ClientIP != "203.0.113.9" {
		t.Errorf("vless 的 UDP 记录 = %+v", r)
	}

	seen := map[string]bool{}
	for _, s := range a.seen {
		seen[s.name+" "+s.addr.String()] = true
	}
	if !seen["DMIT-US:443 198.51.100.7"] || !seen["DMIT-US:2083 203.0.113.9"] || len(a.seen) != 3 {
		t.Errorf("x-ui 的客户端要进在线 IP，API 的回环连接不进: %+v", a.seen)
	}
}

func TestResolveXrayLog(t *testing.T) {
	cfg := func(log string) []audit.ConfigFile {
		return []audit.ConfigFile{{Path: "/usr/local/x-ui/bin/config.json", Data: []byte(`{"log":` + log + `,"inbounds":[{"port":443,"protocol":"trojan","tag":"t"}]}`)}}
	}
	cases := []struct {
		name string
		p    procReport
		id   string
	}{
		{"配置里写了文件", procReport{configs: cfg(`{"access":"/var/log/x-ui/access.log"}`)}, "f:/var/log/x-ui/access.log"},
		{"相对路径相对工作目录", procReport{cwd: "/usr/local/x-ui", configs: cfg(`{"access":"access.log"}`)}, "f:/usr/local/x-ui/access.log"},
		{"没写文件、systemd 管", procReport{stderr: "socket:[1]", cgroup: []string{"0::/system.slice/xray.service"}, configs: cfg(`{}`)}, "u:xray.service"},
		{"关掉了访问日志", procReport{cgroup: []string{"0::/system.slice/xray.service"}, configs: cfg(`{"access":"none"}`)}, ""},
		{"配置坏了", procReport{configs: []audit.ConfigFile{{Path: "x.json", Data: []byte("{")}}}, ""},
	}
	for _, c := range cases {
		c.p.kind = agentproto.KindXray
		l := resolveLog(&c.p)
		if l.id != c.id || l.detail == "" || l.quiet {
			t.Errorf("%s: %+v", c.name, l)
		}
		if c.id != "" && (l.xray == nil || len(l.cfg.Inbounds) != 1) {
			t.Errorf("%s: 入站没带上: %+v", c.name, l)
		}
	}
}
