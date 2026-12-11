package agentmetrics

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kukumi1/fluxlite/internal/model"
)

type fixture struct {
	t    *testing.T
	root string
	now  time.Time
}

func newFixture(t *testing.T, files map[string]string) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), now: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)}
	f.write(files)
	return f
}

func (f *fixture) write(files map[string]string) {
	f.t.Helper()
	for name, body := range files {
		p := filepath.Join(f.root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *fixture) collector(cores int, disk func(string) (int64, int64, error)) *Collector {
	return newCollector(f.root, cores, disk, func() time.Time { return f.now })
}

func (f *fixture) advance(d time.Duration, files map[string]string) {
	f.now = f.now.Add(d)
	f.write(files)
}

const netDev = `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: %d 0 0 0 0 0 0 0 %d 0 0 0 0 0 0 0
  eth0: %d 0 0 0 0 0 0 0 %d 0 0 0 0 0 0 0
`

func netDevBody(lo, rx, tx int64) string {
	return fmt.Sprintf(netDev, lo, lo, rx, tx)
}

func floatIs(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 0.01 {
		t.Fatalf("%s = %v, want %v", name, deref(got), want)
	}
}

func intIs(t *testing.T, name string, got *int64, want int64) {
	t.Helper()
	if got == nil || *got != want {
		t.Fatalf("%s = %v, want %d", name, deref(got), want)
	}
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestPlainMachine(t *testing.T) {
	f := newFixture(t, map[string]string{
		"/proc/cpuinfo":              "processor\t: 0\nmodel name\t: AMD EPYC 7B13\n",
		"/proc/sys/kernel/osrelease": "6.1.0-28-amd64\n",
		"/proc/uptime":               "86400.62 170000.00\n",
		"/proc/loadavg":              "0.10 0.20 0.30 1/100 999\n",
		"/proc/meminfo":              "MemTotal: 1000 kB\nMemFree: 100 kB\nMemAvailable: 600 kB\nSwapTotal: 200 kB\nSwapFree: 150 kB\n",
		// user nice system idle iowait irq softirq steal
		"/proc/stat":    "cpu  100 0 100 700 100 0 0 0 0 0\ncpu0 1 1 1 1 1 1 1 1\n",
		"/proc/net/dev": netDevBody(5000, 1000, 2000),
	})
	c := f.collector(2, func(string) (int64, int64, error) { return 40 << 30, 10 << 30, nil })

	first := c.Sample()
	if first.CPUPercent != nil || first.NetRxRate != nil {
		t.Fatal("first sample after start cannot know a rate")
	}

	f.advance(2*time.Second, map[string]string{
		// +400 total: +100 user, +100 system, +150 idle, +50 iowait.
		"/proc/stat":    "cpu  200 0 200 850 150 0 0 0 0 0\n",
		"/proc/net/dev": netDevBody(9000, 3000, 6000),
	})
	m := c.Sample()

	floatIs(t, "cpu", m.CPUPercent, 50)
	intIs(t, "rx rate", m.NetRxRate, 1000)
	intIs(t, "tx rate", m.NetTxRate, 2000)
	intIs(t, "rx total (loopback excluded)", m.NetRxBytes, 3000)
	intIs(t, "mem total", m.MemTotal, 1000*1024)
	intIs(t, "mem used", m.MemUsed, 400*1024)
	intIs(t, "swap used", m.SwapUsed, 50*1024)
	intIs(t, "disk used", m.DiskUsed, 10<<30)
	intIs(t, "uptime", m.UptimeSec, 86401)
	floatIs(t, "load15", m.Load15, 0.30)
	if m.Cores == nil || *m.Cores != 2 || m.CPUModel != "AMD EPYC 7B13" || m.Kernel != "6.1.0-28-amd64" {
		t.Fatalf("static facts: %v %q %q", deref(m.Cores), m.CPUModel, m.Kernel)
	}
	if m.Container != "" || m.MemSource != model.MemSourceHost {
		t.Fatalf("plain machine reported as %q/%q", m.Container, m.MemSource)
	}
}

// A docker container without lxcfs sees the host's /proc. Its CPU comes from
// the cgroup against its quota, its memory from the cgroup without file cache,
// its uptime from when its PID 1 started, and it has no load figure at all.
func TestDockerWithoutLXCFS(t *testing.T) {
	f := newFixture(t, map[string]string{
		"/.dockerenv":                   "",
		"/proc/uptime":                  "10000.00 0\n",
		"/proc/1/stat":                  "1 (my init) S 0 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 400000 0 0\n",
		"/proc/loadavg":                 "9.00 9.00 9.00 1/1 1\n",
		"/proc/stat":                    "cpu  1 0 1 1 0 0 0 0\n",
		"/proc/meminfo":                 "MemTotal: 8000000 kB\nMemAvailable: 4000000 kB\n",
		"/sys/fs/cgroup/memory.max":     "1073741824\n",
		"/sys/fs/cgroup/memory.current": "900000000\n",
		"/sys/fs/cgroup/memory.stat":    "anon 300000000\nfile 650000000\nshmem 50000000\n",
		"/sys/fs/cgroup/cpu.stat":       "usage_usec 1000000\n",
		"/sys/fs/cgroup/cpu.max":        "150000 100000\n",
		"/proc/net/dev":                 netDevBody(0, 0, 0),
		"/proc/sys/kernel/osrelease":    "6.8.0\n",
		"/proc/cpuinfo":                 "",
		"/proc/mounts":                  "overlay / overlay rw 0 0\n",
	})
	c := f.collector(8, nil)
	f.advance(2*time.Second, map[string]string{"/sys/fs/cgroup/cpu.stat": "usage_usec 2500000\n"})
	m := c.Sample()

	if m.Container != "docker" {
		t.Fatalf("container = %q", m.Container)
	}
	// 1.5 s of CPU over 2 s against a 1.5-CPU quota.
	floatIs(t, "cpu", m.CPUPercent, 50)
	if m.Cores == nil || *m.Cores != 2 {
		t.Fatalf("cores = %v, want the quota rounded up", deref(m.Cores))
	}
	intIs(t, "mem total", m.MemTotal, 1073741824)
	intIs(t, "mem used", m.MemUsed, 900000000-650000000+50000000)
	if m.MemSource != model.MemSourceCgroup {
		t.Fatalf("mem source = %q", m.MemSource)
	}
	intIs(t, "uptime", m.UptimeSec, 6000)
	if m.Load1 != nil {
		t.Fatal("the host's load was reported as the container's")
	}
}

// LXC with lxcfs mounts its own /proc/stat, uptime and loadavg; those are
// read as-is. cgroup v1 memory is used when it has a limit.
func TestLXCWithLXCFSAndCgroupV1(t *testing.T) {
	f := newFixture(t, map[string]string{
		"/proc/1/environ": "PATH=/bin\x00container=lxc\x00",
		"/proc/mounts": "lxcfs /proc/stat fuse.lxcfs rw 0 0\n" +
			"lxcfs /proc/uptime fuse.lxcfs rw 0 0\nlxcfs /proc/loadavg fuse.lxcfs rw 0 0\n",
		"/proc/uptime":  "500.4 0\n",
		"/proc/loadavg": "0.50 0.40 0.30 1/1 1\n",
		"/proc/stat":    "cpu  0 0 0 100 0 0 0 0\n",
		"/proc/meminfo": "MemTotal: 2000 kB\nMemFree: 500 kB\nBuffers: 100 kB\nCached: 400 kB\n",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes": "536870912\n",
		"/sys/fs/cgroup/memory/memory.usage_in_bytes": "300000000\n",
		"/sys/fs/cgroup/memory/memory.stat":           "total_cache 100000000\ntotal_shmem 0\n",
		"/proc/net/dev":                               netDevBody(0, 0, 0),
	})
	c := f.collector(1, nil)
	f.advance(time.Second, map[string]string{"/proc/stat": "cpu  25 0 0 175 0 0 0 0\n"})
	m := c.Sample()

	if m.Container != "lxc" {
		t.Fatalf("container = %q", m.Container)
	}
	floatIs(t, "cpu", m.CPUPercent, 25)
	intIs(t, "uptime", m.UptimeSec, 500)
	floatIs(t, "load1", m.Load1, 0.50)
	intIs(t, "mem used", m.MemUsed, 200000000)
	intIs(t, "mem total", m.MemTotal, 536870912)
}

// Without MemAvailable (very old kernels) the available figure is rebuilt
// from free, buffers and cache; an unlimited cgroup v1 keeps the /proc view.
func TestOldKernelMemory(t *testing.T) {
	f := newFixture(t, map[string]string{
		"/proc/meminfo": "MemTotal: 2000 kB\nMemFree: 500 kB\nBuffers: 100 kB\nCached: 400 kB\n",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n",
		"/sys/fs/cgroup/memory/memory.usage_in_bytes": "1\n",
	})
	m := f.collector(1, nil).Sample()
	intIs(t, "mem used", m.MemUsed, 1000*1024)
	if m.MemSource != model.MemSourceHost {
		t.Fatal("an unlimited cgroup replaced the machine's memory")
	}
}

// A counter that goes backwards (interface reset, counter wrap) is unknown,
// not a negative transfer; a missing disk stays unknown rather than zero.
func TestCounterResetAndMissingDisk(t *testing.T) {
	f := newFixture(t, map[string]string{
		"/proc/stat":    "cpu  10 0 10 80 0 0 0 0\n",
		"/proc/net/dev": netDevBody(0, 5000, 5000),
	})
	c := f.collector(1, func(string) (int64, int64, error) { return 0, 0, errors.New("no statfs") })
	f.advance(time.Second, map[string]string{"/proc/net/dev": netDevBody(0, 100, 9000)})
	m := c.Sample()
	if m.NetRxRate != nil {
		t.Fatalf("rx rate across a reset = %d", *m.NetRxRate)
	}
	intIs(t, "tx rate", m.NetTxRate, 4000)
	if m.DiskTotal != nil || m.DiskUsed != nil {
		t.Fatal("unreadable disk reported as a figure")
	}
	if m.CPUPercent != nil {
		t.Fatal("an unchanged /proc/stat produced a CPU figure")
	}
}
