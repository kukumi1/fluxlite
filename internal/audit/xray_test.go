package audit

import (
	"testing"
)

// DMIT-US 上 3x-ui 的 xray 访问日志原样（客户端地址换成了文档地址）。
func TestParseXrayLine(t *testing.T) {
	cases := []struct {
		name string
		line string
		want Conn
	}{
		{"按规则直连", "2026/12/12 04:14:31.344644 from 198.51.100.7:64145 accepted tcp:t2.gstatic.com:443 [inbound-443 >> direct] email: renyuanxing",
			Conn{From: "198.51.100.7:64145", To: "t2.gstatic.com:443", Inbound: "inbound-443", Outbound: "direct", User: "renyuanxing"}},
		{"UDP 前面带承载网络", "2026/12/12 04:14:37.224493 from tcp:203.0.113.9:55267 accepted udp:apple-relay.cloudflare.com:443 [inbound-443 >> direct] email: qunzhu",
			Conn{From: "203.0.113.9:55267", To: "apple-relay.cloudflare.com:443", Inbound: "inbound-443", Outbound: "direct", User: "qunzhu", Packet: true}},
		{"IPv6 目标", "2026/12/12 04:14:38.278178 from tcp:203.0.113.9:55278 accepted udp:[2620:149:af6::10]:443 [inbound-443 >> direct] email: qunzhu",
			Conn{From: "203.0.113.9:55278", To: "[2620:149:af6::10]:443", Inbound: "inbound-443", Outbound: "direct", User: "qunzhu", Packet: true}},
		{"被拦下", "2026/12/12 04:10:00.1 from [2001:db8::7]:1 accepted tcp:ads.example:443 [inbound-443 -> blocked] email: 鱿鱼",
			Conn{From: "[2001:db8::7]:1", To: "ads.example:443", Inbound: "inbound-443", Outbound: "blocked", User: "鱿鱼"}},
		{"x-ui 自己的 API", "2026/12/12 04:14:15.009115 from 127.0.0.1:34034 accepted tcp:127.0.0.1:62789 [api -> api]",
			Conn{From: "127.0.0.1:34034", To: "127.0.0.1:62789", Inbound: "api", Outbound: "api"}},
		{"老版本不带路由", "2026/12/12 04:14:15 from 198.51.100.7:1 accepted tcp:example.com:80 email: a@b",
			Conn{From: "198.51.100.7:1", To: "example.com:80", User: "a@b"}},
	}
	for _, c := range cases {
		got, ok := ParseXrayLine(c.line)
		if !ok || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v", c.name, got, ok, c.want)
		}
	}
	for _, line := range []string{
		"2026/12/12 04:14:15 from 198.51.100.7:1 rejected  proxy/trojan: not a valid trojan request",
		"2026/12/12 04:14:15 [Info] app/proxyman/inbound: connection ends",
		"",
	} {
		if c, ok := ParseXrayLine(line); ok {
			t.Errorf("不是访问记录却解析出了 %+v: %q", c, line)
		}
	}
}

func TestMergeXrayConfigs(t *testing.T) {
	cfg, err := MergeXrayConfigs([]ConfigFile{
		{Path: "/usr/local/x-ui/bin/config.json", Data: []byte(`{
  "log": {"access": "/var/log/x-ui/access.log", "loglevel": "info"},
  "api": {"tag": "api", "services": ["StatsService"]},
  "inbounds": [
    {"listen": "127.0.0.1", "port": 62789, "protocol": "tunnel", "tag": "api"},
    {"port": "2083", "protocol": "vless", "tag": "in-2083-tcp"},
    {"port": 443, "protocol": "trojan", "tag": "inbound-443"},
    {"port": "10000-10010", "protocol": "vmess", "tag": "range"}
  ],
  "outbounds": [{"protocol": "freedom", "tag": "direct"}, {"protocol": "blackhole", "tag": "blocked"}]
}`)},
		{Path: "/etc/xray/conf/zz.json", FromDir: true, Data: []byte(`{"log":{"access":"none"}}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AccessLogged() || cfg.Access != "none" {
		t.Errorf("后加载的 log 段要覆盖前面的: %q", cfg.Access)
	}
	if cfg.APITag != "api" || !cfg.Blackholes["blocked"] || cfg.Blackholes["direct"] {
		t.Errorf("api 或拦截出站认错: %+v", cfg)
	}
	want := []InboundDef{{"api", "tunnel", 62789}, {"in-2083-tcp", "vless", 2083}, {"inbound-443", "trojan", 443}, {"range", "vmess", 0}}
	if len(cfg.Inbounds) != len(want) {
		t.Fatalf("inbounds = %+v", cfg.Inbounds)
	}
	for i, in := range cfg.Inbounds {
		if in != want[i] {
			t.Errorf("inbound %d = %+v, want %+v", i, in, want[i])
		}
	}
	if _, err := MergeXrayConfigs([]ConfigFile{{Path: "x.json", Data: []byte("{")}}); err == nil {
		t.Error("坏配置要报错")
	}
}
