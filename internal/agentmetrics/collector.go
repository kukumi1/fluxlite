// Package agentmetrics reads a node's resource usage from inside the node,
// for the agent. It answers the same questions as the SSH metrics script in
// package prober, by the same rules, but reads files directly instead of
// spawning a few dozen processes per sample — the agent samples every few
// seconds, where that cost would show up in the very CPU figure it reports.
package agentmetrics

import (
	"bufio"
	"bytes"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/kukumi1/fluxlite/internal/model"
)

// clockTicks is USER_HZ, the unit of process start times in /proc. Linux has
// fixed it at 100 on every architecture the agent is built for.
const clockTicks = 100

// cgroupV1Unlimited is what cgroup v1 reports as a limit when there is none:
// the largest page-aligned int64.
const cgroupV1Unlimited = 9223372036854770000

// Collector produces snapshots. Rates and CPU usage are differences between
// consecutive samples, so the first Sample after New carries neither.
type Collector struct {
	root   string
	statfs func(path string) (total, used int64, err error)
	now    func() time.Time

	cores     int
	cpuModel  string
	kernel    string
	container string
	// own* record whether the container sees its own copy of a /proc file
	// (lxcfs) or the host's, which would describe the wrong machine.
	ownStat, ownUptime, ownLoad bool

	prev *counters
}

type counters struct {
	at               time.Time
	cpuTotal, cpuIdl uint64
	cgUsageNs        uint64
	hasCg            bool
	rx, tx           int64
	hasNet           bool
}

// New returns a collector for the machine it runs on.
func New() *Collector {
	return newCollector("", runtime.NumCPU(), statfsRoot, time.Now)
}

func newCollector(root string, cores int, statfs func(string) (int64, int64, error), now func() time.Time) *Collector {
	c := &Collector{root: root, statfs: statfs, now: now, cores: cores}
	c.cpuModel = c.readCPUModel()
	c.kernel = strings.TrimSpace(c.readString("/proc/sys/kernel/osrelease"))
	c.container = c.detectContainer()
	c.ownStat = c.ownView("/proc/stat")
	c.ownUptime = c.ownView("/proc/uptime")
	c.ownLoad = c.ownView("/proc/loadavg")
	c.prev = c.readCounters()
	return c
}

// Sample reads the machine now. Anything unreadable stays nil.
func (c *Collector) Sample() *model.NodeMetrics {
	m := &model.NodeMetrics{
		CPUModel:    c.cpuModel,
		Kernel:      c.kernel,
		Container:   c.container,
		MemSource:   model.MemSourceHost,
		CollectedAt: c.now().UTC(),
	}
	if c.cores > 0 {
		cores := c.cores
		m.Cores = &cores
	}
	c.readUptime(m)
	if c.ownLoad {
		c.readLoad(m)
	}
	c.readMemory(m)
	c.readCgroupMemory(m)
	if c.statfs != nil {
		if total, used, err := c.statfs(c.path("/")); err == nil {
			m.DiskTotal, m.DiskUsed = &total, &used
		}
	}

	cur := c.readCounters()
	c.applyRates(m, c.prev, cur)
	c.prev = cur

	m.Normalize()
	return m
}

func (c *Collector) path(p string) string {
	if c.root == "" {
		return p
	}
	return filepath.Join(c.root, filepath.FromSlash(p))
}

func (c *Collector) readString(p string) string {
	b, err := os.ReadFile(c.path(p))
	if err != nil {
		return ""
	}
	return string(b)
}

func (c *Collector) exists(p string) bool {
	_, err := os.Stat(c.path(p))
	return err == nil
}

func (c *Collector) readCPUModel() string {
	info := c.readString("/proc/cpuinfo")
	for _, key := range []string{"model name", "Model"} {
		for _, line := range strings.Split(info, "\n") {
			name, value, ok := strings.Cut(line, ":")
			if ok && strings.TrimSpace(name) == key {
				if v := strings.TrimSpace(value); v != "" {
					return v
				}
			}
		}
	}
	return ""
}

var containerCgroup = regexp.MustCompile(`docker|lxc|kubepods|libpod`)

func (c *Collector) detectContainer() string {
	if c.exists("/.dockerenv") {
		return "docker"
	}
	if env := c.readString("/proc/1/environ"); env != "" {
		for _, kv := range strings.Split(env, "\x00") {
			if v, ok := strings.CutPrefix(kv, "container="); ok {
				return v
			}
		}
	}
	if containerCgroup.MatchString(c.readString("/proc/1/cgroup")) {
		return "container"
	}
	return ""
}

// ownView reports whether path describes this machine. Outside a container it
// always does; inside one only when lxcfs has mounted the container's own
// version over it.
func (c *Collector) ownView(path string) bool {
	if c.container == "" {
		return true
	}
	for _, line := range strings.Split(c.readString("/proc/mounts"), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[1] == path && strings.Contains(f[2], "lxcfs") {
			return true
		}
	}
	return false
}

func (c *Collector) readUptime(m *model.NodeMetrics) {
	f := strings.Fields(c.readString("/proc/uptime"))
	if len(f) == 0 {
		return
	}
	up, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return
	}
	if !c.ownUptime {
		// 容器的开机时刻就是它 1 号进程的启动时刻，记在 /proc/1/stat 第 22 个
		// 字段，单位是从宿主机开机起的时钟滴答。进程名可能带空格，所以从
		// 右括号之后数起。
		stat := c.readString("/proc/1/stat")
		i := strings.LastIndex(stat, ") ")
		if i < 0 {
			return
		}
		fields := strings.Fields(stat[i+2:])
		if len(fields) < 20 {
			return
		}
		start, err := strconv.ParseFloat(fields[19], 64)
		if err != nil || up-start/clockTicks <= 0 {
			return
		}
		up -= start / clockTicks
	}
	secs := int64(math.Round(up))
	m.UptimeSec = &secs
}

func (c *Collector) readLoad(m *model.NodeMetrics) {
	f := strings.Fields(c.readString("/proc/loadavg"))
	if len(f) < 3 {
		return
	}
	loads := make([]*float64, 3)
	for i := range loads {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return
		}
		loads[i] = &v
	}
	m.Load1, m.Load5, m.Load15 = loads[0], loads[1], loads[2]
}

func (c *Collector) readMemory(m *model.NodeMetrics) {
	kb := map[string]int64{}
	for _, line := range strings.Split(c.readString("/proc/meminfo"), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) == 0 {
			continue
		}
		if v, err := strconv.ParseInt(f[0], 10, 64); err == nil {
			kb[name] = v
		}
	}
	total, ok := kb["MemTotal"]
	if !ok {
		return
	}
	avail, ok := kb["MemAvailable"]
	if !ok {
		avail = kb["MemFree"] + kb["Buffers"] + kb["Cached"]
	}
	memTotal, memUsed := total*1024, (total-avail)*1024
	m.MemTotal, m.MemUsed = &memTotal, &memUsed
	if st := kb["SwapTotal"]; st > 0 {
		swapTotal, swapUsed := st*1024, (st-kb["SwapFree"])*1024
		m.SwapTotal, m.SwapUsed = &swapTotal, &swapUsed
	}
}

// readCgroupMemory replaces the /proc reading with the container's own limit
// and usage when the cgroup has a limit.
//
// cgroup 的用量把文件缓存也算在内。小容器读过的文件很快把额度填满，用量常年
// 贴着上限，看上去像内存耗尽，其实程序只用了一小部分。和非容器机器用的
// MemTotal - MemAvailable 保持同一口径：文件缓存可回收，扣掉；共享内存虽然记在
// 文件缓存里却回收不了，加回来。
func (c *Collector) readCgroupMemory(m *model.NodeMetrics) {
	if raw := c.readString("/sys/fs/cgroup/memory.max"); raw != "" {
		limit := strings.TrimSpace(raw)
		cur, ok := c.readInt("/sys/fs/cgroup/memory.current")
		if !ok || limit == "max" {
			return
		}
		lim, err := strconv.ParseInt(limit, 10, 64)
		if err != nil {
			return
		}
		used := c.inUse(cur, "file", "shmem", "/sys/fs/cgroup/memory.stat")
		m.MemTotal, m.MemUsed, m.MemSource = &lim, &used, model.MemSourceCgroup
		return
	}
	lim, ok := c.readInt("/sys/fs/cgroup/memory/memory.limit_in_bytes")
	if !ok || lim >= cgroupV1Unlimited {
		return
	}
	cur, ok := c.readInt("/sys/fs/cgroup/memory/memory.usage_in_bytes")
	if !ok {
		return
	}
	used := c.inUse(cur, "total_cache", "total_shmem", "/sys/fs/cgroup/memory/memory.stat")
	m.MemTotal, m.MemUsed, m.MemSource = &lim, &used, model.MemSourceCgroup
}

func (c *Collector) inUse(cur int64, cacheKey, shmemKey, statPath string) int64 {
	stat := c.statValues(statPath)
	cache, ok := stat[cacheKey]
	if !ok || cache > cur {
		return cur
	}
	return cur - cache + stat[shmemKey]
}

func (c *Collector) statValues(p string) map[string]int64 {
	out := map[string]int64{}
	for _, line := range strings.Split(c.readString(p), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if v, err := strconv.ParseInt(f[1], 10, 64); err == nil {
			out[f[0]] = v
		}
	}
	return out
}

func (c *Collector) readInt(p string) (int64, bool) {
	v, err := strconv.ParseInt(strings.TrimSpace(c.readString(p)), 10, 64)
	return v, err == nil
}

func (c *Collector) readCounters() *counters {
	cur := &counters{at: c.now()}
	if !c.ownStat {
		cur.cgUsageNs, cur.hasCg = c.cgroupCPUUsage()
	}
	cur.cpuTotal, cur.cpuIdl = c.procCPU()
	cur.rx, cur.tx, cur.hasNet = c.netTotals()
	return cur
}

// procCPU sums the aggregate cpu line. iowait counts as idle: the CPU was not
// working, a process was waiting on disk. steal counts towards the total but
// not as this machine's use.
func (c *Collector) procCPU() (total, idle uint64) {
	sc := bufio.NewScanner(bytes.NewReader([]byte(c.readString("/proc/stat"))))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 9 || f[0] != "cpu" {
			continue
		}
		var v [8]uint64
		for i := range v {
			n, err := strconv.ParseUint(f[i+1], 10, 64)
			if err != nil {
				return 0, 0
			}
			v[i] = n
		}
		for _, n := range v {
			total += n
		}
		return total, v[3] + v[4]
	}
	return 0, 0
}

func (c *Collector) cgroupCPUUsage() (uint64, bool) {
	if v, ok := c.statValues("/sys/fs/cgroup/cpu.stat")["usage_usec"]; ok {
		return uint64(v) * 1000, true
	}
	for _, p := range []string{"/sys/fs/cgroup/cpuacct/cpuacct.usage", "/sys/fs/cgroup/cpu,cpuacct/cpuacct.usage"} {
		if v, ok := c.readInt(p); ok {
			return uint64(v), true
		}
	}
	return 0, false
}

// cgroupQuota is the number of CPUs' worth of time the container may use, or
// 0 when it is not capped.
func (c *Collector) cgroupQuota() float64 {
	if f := strings.Fields(c.readString("/sys/fs/cgroup/cpu.max")); len(f) == 2 && f[0] != "max" {
		q, err1 := strconv.ParseFloat(f[0], 64)
		p, err2 := strconv.ParseFloat(f[1], 64)
		if err1 == nil && err2 == nil && p > 0 {
			return q / p
		}
		return 0
	}
	for _, d := range []string{"/sys/fs/cgroup/cpu", "/sys/fs/cgroup/cpu,cpuacct"} {
		q, ok1 := c.readInt(d + "/cpu.cfs_quota_us")
		p, ok2 := c.readInt(d + "/cpu.cfs_period_us")
		if ok1 && ok2 {
			if q > 0 && p > 0 {
				return float64(q) / float64(p)
			}
			return 0
		}
	}
	return 0
}

func (c *Collector) netTotals() (rx, tx int64, ok bool) {
	lines := strings.Split(c.readString("/proc/net/dev"), "\n")
	if len(lines) < 3 {
		return 0, 0, false
	}
	for _, line := range lines[2:] {
		name, rest, found := strings.Cut(line, ":")
		if !found || strings.TrimSpace(name) == "lo" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		r, err1 := strconv.ParseInt(f[0], 10, 64)
		t, err2 := strconv.ParseInt(f[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		rx += r
		tx += t
	}
	return rx, tx, true
}

func (c *Collector) applyRates(m *model.NodeMetrics, prev, cur *counters) {
	if cur.hasNet {
		rx, tx := cur.rx, cur.tx
		m.NetRxBytes, m.NetTxBytes = &rx, &tx
	}
	if prev == nil {
		return
	}
	dt := cur.at.Sub(prev.at).Seconds()
	if dt <= 0 {
		return
	}

	if cur.hasCg && prev.hasCg {
		capacity := float64(c.cores)
		if q := c.cgroupQuota(); q > 0 {
			capacity = q
			cores := int(math.Ceil(q))
			m.Cores = &cores
		}
		if capacity > 0 {
			v := (float64(cur.cgUsageNs) - float64(prev.cgUsageNs)) / 1e9 / dt / capacity * 100
			m.CPUPercent = &v
		}
	} else if cur.cpuTotal > prev.cpuTotal {
		dTotal := float64(cur.cpuTotal - prev.cpuTotal)
		dIdle := float64(cur.cpuIdl) - float64(prev.cpuIdl)
		v := (1 - dIdle/dTotal) * 100
		m.CPUPercent = &v
	}

	if cur.hasNet && prev.hasNet {
		rxRate := int64(math.Round(float64(cur.rx-prev.rx) / dt))
		txRate := int64(math.Round(float64(cur.tx-prev.tx) / dt))
		m.NetRxRate, m.NetTxRate = &rxRate, &txRate
	}
}
