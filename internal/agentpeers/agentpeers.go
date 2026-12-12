// Package agentpeers is the agent's side of the online-address view: which
// remote addresses hold established TCP connections to a route's entry port.
// The first hop of a chain is the only machine that sees a client's own
// address — every later hop sees the hop before it — so this is where the
// panel asks. The kernel's socket tables answer directly; ss and netstat are
// missing from minimal images.
package agentpeers

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kukumi1/fluxlite/internal/agentproto"
)

const (
	// maxPerPort bounds one port's answer. An entry under a connection flood
	// would otherwise send the panel every attacking address on every round.
	maxPerPort = 256

	// stateEstablished is TCP_ESTABLISHED as /proc/net/tcp prints it.
	stateEstablished = "01"
)

// Reader reads the socket tables under ProcNet, which tests point at fixtures.
type Reader struct {
	ProcNet string
}

func New() *Reader {
	return &Reader{ProcNet: "/proc/net"}
}

// Run lists the remote addresses connected to each requested port. A kernel
// without IPv6 has no tcp6 table, which is not an error; failing to read the
// IPv4 table is, since the answer would claim nobody is connected.
func (r *Reader) Run(req agentproto.PeersRequest) (agentproto.PeersReport, error) {
	want := make(map[int]bool, len(req.Ports))
	for _, p := range req.Ports {
		if p > 0 && p <= 65535 {
			want[p] = true
		}
	}
	found := map[int]map[netip.Addr]bool{}
	for _, table := range []string{"tcp", "tcp6"} {
		f, err := os.Open(filepath.Join(r.ProcNet, table))
		if table == "tcp6" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return agentproto.PeersReport{}, fmt.Errorf("open socket table: %w", err)
		}
		err = collect(f, want, found)
		f.Close()
		if err != nil {
			return agentproto.PeersReport{}, fmt.Errorf("read %s: %w", table, err)
		}
	}

	report := agentproto.PeersReport{}
	for port, set := range found {
		addrs := make([]netip.Addr, 0, len(set))
		for a := range set {
			addrs = append(addrs, a)
		}
		slices.SortFunc(addrs, netip.Addr.Compare)
		out := make([]string, len(addrs))
		for i, a := range addrs {
			out[i] = a.String()
		}
		if report.Ports == nil {
			report.Ports = map[int][]string{}
		}
		report.Ports[port] = out
	}
	return report, nil
}

// collect adds the remote address of every established connection to a
// wanted local port. Loopback peers are the machine talking to itself, never
// a client.
func collect(r io.Reader, want map[int]bool, found map[int]map[netip.Addr]bool) error {
	sc := bufio.NewScanner(r)
	sc.Scan()
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 || fields[3] != stateEstablished {
			continue
		}
		_, port, ok := parseEndpoint(fields[1])
		if !ok || !want[port] {
			continue
		}
		remote, _, ok := parseEndpoint(fields[2])
		if !ok || remote.IsLoopback() || remote.IsUnspecified() {
			continue
		}
		set := found[port]
		if set == nil {
			set = map[netip.Addr]bool{}
			found[port] = set
		}
		if len(set) < maxPerPort {
			set[remote] = true
		}
	}
	return sc.Err()
}

// parseEndpoint decodes "0100007F:1F90". The kernel prints the address as
// 32-bit words in its own byte order and the port in big-endian hex. An IPv4
// client of a dual-stack socket appears in tcp6 as ::ffff:a.b.c.d and is
// reported as the IPv4 address it is.
func parseEndpoint(s string) (netip.Addr, int, bool) {
	hexAddr, hexPort, ok := strings.Cut(s, ":")
	if !ok {
		return netip.Addr{}, 0, false
	}
	port, err := strconv.ParseUint(hexPort, 16, 16)
	if err != nil {
		return netip.Addr{}, 0, false
	}
	raw, err := hex.DecodeString(hexAddr)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.Addr{}, 0, false
	}
	for i := 0; i < len(raw); i += 4 {
		binary.BigEndian.PutUint32(raw[i:], binary.NativeEndian.Uint32(raw[i:]))
	}
	addr, _ := netip.AddrFromSlice(raw)
	return addr.Unmap(), int(port), true
}
