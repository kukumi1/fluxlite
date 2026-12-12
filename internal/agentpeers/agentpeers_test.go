package agentpeers

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/kukumi1/fluxlite/internal/agentproto"
)

// endpoint encodes an address the way the kernel prints it on this machine.
func endpoint(t *testing.T, addrPort string) string {
	t.Helper()
	ap := netip.MustParseAddrPort(addrPort)
	raw := ap.Addr().AsSlice()
	for i := 0; i < len(raw); i += 4 {
		binary.NativeEndian.PutUint32(raw[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	return fmt.Sprintf("%s:%04X", strings.ToUpper(hex.EncodeToString(raw)), ap.Port())
}

func table(t *testing.T, rows ...[3]string) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n")
	for i, r := range rows {
		fmt.Fprintf(&b, "%4d: %s %s %s 00000000:00000000 00:00000000 00000000     0        0 %d 1 0000000000000000 20 4 30 10 -1\n",
			i, endpoint(t, r[0]), endpoint(t, r[1]), r[2], 1000+i)
	}
	return b.String()
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunListsTheClientsOfEachRequestedPort(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "tcp", table(t,
		[3]string{"0.0.0.0:10071", "0.0.0.0:0", "0A"},
		[3]string{"10.0.0.5:10071", "125.69.1.69:51234", "01"},
		[3]string{"10.0.0.5:10071", "125.69.1.69:51235", "01"},
		[3]string{"10.0.0.5:10071", "117.136.0.1:40000", "01"},
		[3]string{"10.0.0.5:10071", "61.139.2.69:40001", "06"},
		[3]string{"10.0.0.5:10072", "127.0.0.1:40002", "01"},
		[3]string{"10.0.0.5:22", "203.0.113.9:40003", "01"},
		[3]string{"10.0.0.5:40004", "198.51.100.7:10071", "01"},
	))
	write(t, dir, "tcp6", table(t,
		[3]string{"[::ffff:10.0.0.5]:10072", "[::ffff:36.112.0.1]:40005", "01"},
		[3]string{"[2001:db8::5]:10072", "[240e:398::1]:40006", "01"},
		[3]string{"[2001:db8::5]:10071", "[::1]:40007", "01"},
	))

	got, err := (&Reader{ProcNet: dir}).Run(agentproto.PeersRequest{Ports: []int{10071, 10072, 10073}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[int][]string{
		10071: {"117.136.0.1", "125.69.1.69"},
		10072: {"36.112.0.1", "240e:398::1"},
	}
	if !reflect.DeepEqual(got.Ports, want) {
		t.Fatalf("ports = %v, want %v", got.Ports, want)
	}
}

func TestRunWithoutIPv6StillAnswers(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "tcp", table(t, [3]string{"10.0.0.5:10071", "125.69.1.69:51234", "01"}))

	got, err := (&Reader{ProcNet: dir}).Run(agentproto.PeersRequest{Ports: []int{10071}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Ports, map[int][]string{10071: {"125.69.1.69"}}) {
		t.Fatalf("ports = %v", got.Ports)
	}
}

func TestRunFailsWithoutTheIPv4Table(t *testing.T) {
	if _, err := (&Reader{ProcNet: t.TempDir()}).Run(agentproto.PeersRequest{Ports: []int{10071}}); err == nil {
		t.Fatal("a missing tcp table must not read as nobody connected")
	}
}

func TestRunCapsEachPort(t *testing.T) {
	rows := make([][3]string, 0, maxPerPort+10)
	for i := range maxPerPort + 10 {
		rows = append(rows, [3]string{"10.0.0.5:10071", fmt.Sprintf("198.18.%d.%d:40000", i/250, i%250+1), "01"})
	}
	dir := t.TempDir()
	write(t, dir, "tcp", table(t, rows...))

	got, err := (&Reader{ProcNet: dir}).Run(agentproto.PeersRequest{Ports: []int{10071}})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(got.Ports[10071]); n != maxPerPort {
		t.Fatalf("got %d addresses, want the cap of %d", n, maxPerPort)
	}
}

func TestParseEndpointReadsTheKernelsFormat(t *testing.T) {
	// Written out as a little-endian kernel prints them, so the decoding is
	// checked against the format itself and not only against the fixture
	// helper above, which mirrors it.
	if binary.NativeEndian.Uint16([]byte{1, 0}) != 1 {
		t.Skip("fixture is little-endian")
	}
	addr, port, ok := parseEndpoint("4501457D:2747")
	if !ok || addr != netip.MustParseAddr("125.69.1.69") || port != 10055 {
		t.Fatalf("got %v %d %v", addr, port, ok)
	}
	addr, _, ok = parseEndpoint("0000000000000000FFFF000004030201:2747")
	if !ok || addr != netip.MustParseAddr("1.2.3.4") {
		t.Fatalf("mapped address decoded as %v", addr)
	}
}

// TestLiveSocketTables reads this machine's own tables when
// FLUXLITE_PEERS_PORT names a port with connections on it, such as sshd's.
func TestLiveSocketTables(t *testing.T) {
	port, err := strconv.Atoi(os.Getenv("FLUXLITE_PEERS_PORT"))
	if err != nil {
		t.Skip("FLUXLITE_PEERS_PORT not set")
	}
	got, err := New().Run(agentproto.PeersRequest{Ports: []int{port}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Ports[port]) == 0 {
		t.Fatalf("nobody connected to port %d", port)
	}
	t.Logf("port %d: %v", port, got.Ports[port])
}
