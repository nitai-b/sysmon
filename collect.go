package main

import (
	"bufio"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Snapshot is one reading of the machine's state. Rates (CPU %, bytes/s,
// watts) are averages over the time since the previous reading.
type Snapshot struct {
	Time         time.Time `json:"time"`
	Hostname     string    `json:"hostname"`
	DashboardURL string    `json:"dashboard_url,omitempty"`
	UptimeSec    float64   `json:"uptime_sec"`
	Load         [3]float64 `json:"load_avg"`

	CPU     CPUStats    `json:"cpu"`
	Memory  MemStats    `json:"memory"`
	Disks   []DiskUsage `json:"disks"`
	DiskIO  IORates     `json:"disk_io"`
	Network NetRates    `json:"network"`
	Temps   []Temp      `json:"temperatures"`
	// CPUTempC is the hottest CPU sensor; nil when no sensor is readable.
	CPUTempC *float64 `json:"cpu_temp_c"`
	// PowerW is the CPU package power from Intel RAPL; nil when the counter
	// is not readable (it needs a permission change, see README).
	PowerW   *float64 `json:"cpu_power_w"`
	TopProcs []Proc   `json:"top_processes"`
}

type CPUStats struct {
	UsedPct    float64   `json:"used_pct"`
	PerCorePct []float64 `json:"per_core_pct"`
	Cores      int       `json:"cores"`
}

type MemStats struct {
	TotalBytes     uint64  `json:"total_bytes"`
	AvailableBytes uint64  `json:"available_bytes"`
	UsedPct        float64 `json:"used_pct"`
	SwapTotalBytes uint64  `json:"swap_total_bytes"`
	SwapUsedBytes  uint64  `json:"swap_used_bytes"`
}

type DiskUsage struct {
	Mount      string  `json:"mount"`
	TotalBytes uint64  `json:"total_bytes"`
	FreeBytes  uint64  `json:"free_bytes"`
	UsedPct    float64 `json:"used_pct"`
}

type IORates struct {
	ReadBps  float64 `json:"read_bytes_per_sec"`
	WriteBps float64 `json:"write_bytes_per_sec"`
}

type NetRates struct {
	RxBps float64 `json:"rx_bytes_per_sec"`
	TxBps float64 `json:"tx_bytes_per_sec"`
}

type Temp struct {
	Sensor  string  `json:"sensor"`
	Label   string  `json:"label"`
	Celsius float64 `json:"celsius"`
}

type Proc struct {
	PID      int     `json:"pid"`
	Name     string  `json:"name"`
	CPUPct   float64 `json:"cpu_pct"` // of one core, like top
	RSSBytes uint64  `json:"rss_bytes"`
}

type cpuTimes struct{ idle, total uint64 }

// Collector keeps the previous counter values so it can turn the kernel's
// ever-increasing counters into rates.
type Collector struct {
	mounts []string

	prevTime  time.Time
	prevCPU   []cpuTimes
	prevRx    uint64
	prevTx    uint64
	prevRead  uint64
	prevWrite uint64
	prevRAPL  uint64
	raplMax   uint64
	prevProcs map[int]uint64
}

func NewCollector(mounts []string) *Collector {
	return &Collector{mounts: mounts, prevProcs: map[int]uint64{}}
}

// Sample reads everything once. The first call has zero rates.
func (c *Collector) Sample() Snapshot {
	now := time.Now()
	dt := now.Sub(c.prevTime).Seconds()
	first := c.prevTime.IsZero()
	s := Snapshot{Time: now}
	s.Hostname, _ = os.Hostname()
	s.UptimeSec = readUptime()
	s.Load = readLoadavg()

	// CPU
	cpus := readCPUTimes()
	var totalDelta uint64
	if len(cpus) > 0 {
		s.CPU.Cores = len(cpus) - 1
		if len(c.prevCPU) == len(cpus) {
			s.CPU.UsedPct = cpuPct(c.prevCPU[0], cpus[0])
			for i := 1; i < len(cpus); i++ {
				s.CPU.PerCorePct = append(s.CPU.PerCorePct, cpuPct(c.prevCPU[i], cpus[i]))
			}
			totalDelta = cpus[0].total - c.prevCPU[0].total
		} else {
			s.CPU.PerCorePct = make([]float64, s.CPU.Cores)
		}
		c.prevCPU = cpus
	}

	s.Memory = readMem()
	for _, m := range c.mounts {
		if d, ok := diskUsage(m); ok {
			s.Disks = append(s.Disks, d)
		}
	}

	rx, tx := readNet()
	rd, wr := readDiskIO()
	if !first && dt > 0 {
		s.Network = NetRates{rate(c.prevRx, rx, dt), rate(c.prevTx, tx, dt)}
		s.DiskIO = IORates{rate(c.prevRead, rd, dt), rate(c.prevWrite, wr, dt)}
	}
	c.prevRx, c.prevTx, c.prevRead, c.prevWrite = rx, tx, rd, wr

	s.Temps = readTemps()
	for _, t := range s.Temps {
		if t.Sensor == "coretemp" || t.Sensor == "k10temp" || t.Sensor == "zenpower" {
			if s.CPUTempC == nil || t.Celsius > *s.CPUTempC {
				v := t.Celsius
				s.CPUTempC = &v
			}
		}
	}

	if uj, max, ok := readRAPL(); ok {
		if !first && dt > 0 && c.prevRAPL > 0 {
			d := uj - c.prevRAPL
			if uj < c.prevRAPL { // counter wrapped
				d = max - c.prevRAPL + uj
			}
			w := float64(d) / 1e6 / dt
			s.PowerW = &w
		}
		c.prevRAPL, c.raplMax = uj, max
	}

	s.TopProcs = c.topProcs(totalDelta, s.CPU.Cores, 8)
	c.prevTime = now
	s.round()
	return s
}

// round trims readings to one decimal so JSON stays readable for people and agents.
func (s *Snapshot) round() {
	s.CPU.UsedPct = round1(s.CPU.UsedPct)
	for i := range s.CPU.PerCorePct {
		s.CPU.PerCorePct[i] = round1(s.CPU.PerCorePct[i])
	}
	s.Memory.UsedPct = round1(s.Memory.UsedPct)
	for i := range s.Disks {
		s.Disks[i].UsedPct = round1(s.Disks[i].UsedPct)
	}
	s.DiskIO = IORates{round1(s.DiskIO.ReadBps), round1(s.DiskIO.WriteBps)}
	s.Network = NetRates{round1(s.Network.RxBps), round1(s.Network.TxBps)}
	if s.PowerW != nil {
		v := round1(*s.PowerW)
		s.PowerW = &v
	}
	for i := range s.TopProcs {
		s.TopProcs[i].CPUPct = round1(s.TopProcs[i].CPUPct)
	}
}

func cpuPct(a, b cpuTimes) float64 {
	total := float64(b.total - a.total)
	if total <= 0 {
		return 0
	}
	return clamp(100*(1-float64(b.idle-a.idle)/total), 0, 100)
}

func rate(prev, cur uint64, dt float64) float64 {
	if cur < prev {
		return 0
	}
	return float64(cur-prev) / dt
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// readCPUTimes returns the aggregate line first, then one entry per core.
func readCPUTimes() []cpuTimes {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []cpuTimes
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 9 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}
		// user nice system idle iowait irq softirq steal (guest is already in user)
		var v [8]uint64
		for i := range v {
			v[i], _ = strconv.ParseUint(fields[i+1], 10, 64)
		}
		var t cpuTimes
		for _, x := range v {
			t.total += x
		}
		t.idle = v[3] + v[4]
		out = append(out, t)
	}
	return out
}

func readMem() MemStats {
	m := map[string]uint64{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return MemStats{}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		n, _ := strconv.ParseUint(fields[0], 10, 64)
		m[k] = n * 1024
	}
	ms := MemStats{
		TotalBytes:     m["MemTotal"],
		AvailableBytes: m["MemAvailable"],
		SwapTotalBytes: m["SwapTotal"],
		SwapUsedBytes:  m["SwapTotal"] - m["SwapFree"],
	}
	if ms.TotalBytes > 0 {
		ms.UsedPct = 100 * float64(ms.TotalBytes-ms.AvailableBytes) / float64(ms.TotalBytes)
	}
	return ms
}

func readUptime() float64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}

func readLoadavg() [3]float64 {
	var out [3]float64
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return out
	}
	fields := strings.Fields(string(b))
	for i := 0; i < 3 && i < len(fields); i++ {
		out[i], _ = strconv.ParseFloat(fields[i], 64)
	}
	return out
}

func diskUsage(mount string) (DiskUsage, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(mount, &st); err != nil {
		return DiskUsage{}, false
	}
	bs := uint64(st.Bsize)
	total := st.Blocks * bs
	avail := st.Bavail * bs
	used := (st.Blocks - st.Bfree) * bs
	d := DiskUsage{Mount: mount, TotalBytes: total, FreeBytes: avail}
	if used+avail > 0 {
		d.UsedPct = 100 * float64(used) / float64(used+avail)
	}
	return d, true
}

// readNet sums traffic on physical interfaces only (those backed by a
// device), so loopback, docker bridges and the Tailscale tunnel are not
// counted twice.
func readNet() (rx, tx uint64) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if _, err := os.Stat("/sys/class/net/" + name + "/device"); err != nil {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			continue
		}
		r, _ := strconv.ParseUint(fields[0], 10, 64)
		t, _ := strconv.ParseUint(fields[8], 10, 64)
		rx += r
		tx += t
	}
	return
}

// readDiskIO sums bytes read/written on physical disks (not partitions,
// loop, zram or device-mapper devices).
func readDiskIO() (read, write uint64) {
	f, err := os.Open("/proc/diskstats")
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			continue
		}
		if _, err := os.Stat("/sys/block/" + fields[2] + "/device"); err != nil {
			continue
		}
		r, _ := strconv.ParseUint(fields[5], 10, 64)
		w, _ := strconv.ParseUint(fields[9], 10, 64)
		read += r * 512
		write += w * 512
	}
	return
}

func readTemps() []Temp {
	var out []Temp
	dirs, _ := filepath.Glob("/sys/class/hwmon/hwmon*")
	for _, d := range dirs {
		name := readTrim(filepath.Join(d, "name"))
		inputs, _ := filepath.Glob(filepath.Join(d, "temp*_input"))
		for _, in := range inputs {
			raw := readTrim(in)
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				continue
			}
			label := readTrim(strings.TrimSuffix(in, "_input") + "_label")
			if label == "" {
				label = strings.TrimSuffix(filepath.Base(in), "_input")
			}
			out = append(out, Temp{Sensor: name, Label: label, Celsius: v / 1000})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sensor != out[j].Sensor {
			return out[i].Sensor < out[j].Sensor
		}
		return out[i].Label < out[j].Label
	})
	return out
}

func readRAPL() (uj, max uint64, ok bool) {
	const base = "/sys/class/powercap/intel-rapl:0/"
	v, err := strconv.ParseUint(readTrim(base+"energy_uj"), 10, 64)
	if err != nil {
		return 0, 0, false
	}
	max, _ = strconv.ParseUint(readTrim(base+"max_energy_range_uj"), 10, 64)
	return v, max, true
}

func (c *Collector) topProcs(totalDelta uint64, cores, n int) []Proc {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	page := uint64(os.Getpagesize())
	cur := make(map[int]uint64, len(entries))
	var procs []Proc
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(b)
		open, close := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if open < 0 || close < open {
			continue
		}
		name := s[open+1 : close]
		fields := strings.Fields(s[close+1:])
		if len(fields) < 22 {
			continue
		}
		ut, _ := strconv.ParseUint(fields[11], 10, 64)
		st, _ := strconv.ParseUint(fields[12], 10, 64)
		rss, _ := strconv.ParseUint(fields[21], 10, 64)
		ticks := ut + st
		cur[pid] = ticks
		p := Proc{PID: pid, Name: name, RSSBytes: rss * page}
		if prev, ok := c.prevProcs[pid]; ok && totalDelta > 0 && ticks >= prev {
			// totalDelta counts all cores; scale so 100% = one full core.
			p.CPUPct = 100 * float64(ticks-prev) / float64(totalDelta) * float64(cores)
		}
		procs = append(procs, p)
	}
	c.prevProcs = cur
	sort.Slice(procs, func(i, j int) bool {
		if procs[i].CPUPct != procs[j].CPUPct {
			return procs[i].CPUPct > procs[j].CPUPct
		}
		return procs[i].RSSBytes > procs[j].RSSBytes
	})
	if len(procs) > n {
		procs = procs[:n]
	}
	return procs
}

func readTrim(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
