package agentprobe

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/kukumi1/fluxlite/internal/agentproto"
)

// 监听只在 127.0.0.1 上，而 localhost 常常先解析出 ::1：第一个地址不通时要接着
// 试下一个，和 SSH 探测的 python 分支一致。
func TestConnectsAndTimes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port

	got := TCP(context.Background(), agentproto.ProbeRequest{Host: "localhost", Port: port, TimeoutMS: 1000})
	if !got.OK || got.LatencyMS < 0 || got.LatencyMS > 500 {
		t.Fatalf("本机端口应连通且延迟很小: %+v", got)
	}
}

// 失败不带延迟：失败花了多久说明不了链路。
func TestRefusedHasNoLatency(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	got := TCP(context.Background(), agentproto.ProbeRequest{Host: "127.0.0.1", Port: port, TimeoutMS: 1000})
	if got.OK || got.LatencyMS != 0 {
		t.Fatalf("关掉的端口应判失败且不报延迟: %+v", got)
	}
}

func TestUnresolvableFails(t *testing.T) {
	start := time.Now()
	got := TCP(context.Background(), agentproto.ProbeRequest{Host: "no-such-host.invalid", Port: 443, TimeoutMS: 2000})
	if got.OK {
		t.Fatalf("解析不了的名字应判失败: %+v", got)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("解析超时没生效")
	}
}
