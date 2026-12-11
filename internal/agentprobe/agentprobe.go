// Package agentprobe is the agent's side of the route latency probe: a TCP
// connect timed in-process, instead of a python3 or bash stopwatch started
// over SSH for every reading.
package agentprobe

import (
	"context"
	"net"
	"strconv"
	"time"

	"github.com/kukumi1/fluxlite/internal/agentproto"
)

const (
	defaultTimeout = 3 * time.Second
	maxTimeout     = 10 * time.Second
)

// TCP connects to the requested address and reports how long the connect
// took. The name is resolved before the clock starts: a DDNS target with a
// short TTL would otherwise read as a slow link when it is only a cold cache.
// Every resolved address is tried in order, so a node that advertises IPv6
// it cannot route still reaches the target over IPv4.
func TCP(ctx context.Context, req agentproto.ProbeRequest) agentproto.ProbeResult {
	timeout := time.Duration(req.TimeoutMS) * time.Millisecond
	if timeout <= 0 || timeout > maxTimeout {
		timeout = defaultTimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	addrs, err := net.DefaultResolver.LookupIPAddr(rctx, req.Host)
	cancel()
	if err != nil || len(addrs) == 0 {
		return agentproto.ProbeResult{}
	}

	port := strconv.Itoa(req.Port)
	dialer := net.Dialer{Timeout: timeout}
	start := time.Now()
	for _, addr := range addrs {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(addr.String(), port))
		if err == nil {
			elapsed := time.Since(start)
			conn.Close()
			return agentproto.ProbeResult{OK: true, LatencyMS: int(elapsed / time.Millisecond)}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return agentproto.ProbeResult{}
}
