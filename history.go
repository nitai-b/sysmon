package main

import (
	"math"
	"sync"
	"time"
)

// Point is the compact per-sample record kept for history graphs.
// Metrics that were unavailable are nil.
type Point struct {
	T        int64    `json:"t"` // unix seconds
	CPU      float64  `json:"cpu_pct"`
	Mem      float64  `json:"mem_pct"`
	CPUTemp  *float64 `json:"cpu_temp_c"`
	PowerW   *float64 `json:"cpu_power_w"`
	RxBps    float64  `json:"rx_bytes_per_sec"`
	TxBps    float64  `json:"tx_bytes_per_sec"`
	ReadBps  float64  `json:"read_bytes_per_sec"`
	WriteBps float64  `json:"write_bytes_per_sec"`
}

func pointFrom(s Snapshot) Point {
	return Point{
		T: s.Time.Unix(), CPU: s.CPU.UsedPct, Mem: s.Memory.UsedPct,
		CPUTemp: s.CPUTempC, PowerW: s.PowerW,
		RxBps: s.Network.RxBps, TxBps: s.Network.TxBps,
		ReadBps: s.DiskIO.ReadBps, WriteBps: s.DiskIO.WriteBps,
	}
}

// History is a fixed-size ring buffer of points, safe for concurrent use.
type History struct {
	mu     sync.RWMutex
	buf    []Point
	next   int
	filled bool
	latest Snapshot
}

func NewHistory(capacity int) *History {
	return &History{buf: make([]Point, capacity)}
}

func (h *History) Add(s Snapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.latest = s
	h.buf[h.next] = pointFrom(s)
	h.next = (h.next + 1) % len(h.buf)
	if h.next == 0 {
		h.filled = true
	}
}

func (h *History) Latest() Snapshot {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.latest
}

// Since returns points newer than t, oldest first, averaged down to at most
// maxPoints buckets.
func (h *History) Since(t time.Time, maxPoints int) []Point {
	h.mu.RLock()
	var pts []Point
	n := h.next
	start := 0
	if h.filled {
		n = len(h.buf)
		start = h.next
	}
	cut := t.Unix()
	for i := 0; i < n; i++ {
		p := h.buf[(start+i)%len(h.buf)]
		if p.T > cut {
			pts = append(pts, p)
		}
	}
	h.mu.RUnlock()
	if maxPoints <= 0 || len(pts) <= maxPoints {
		return pts
	}
	size := int(math.Ceil(float64(len(pts)) / float64(maxPoints)))
	out := make([]Point, 0, maxPoints)
	for i := 0; i < len(pts); i += size {
		out = append(out, average(pts[i:min(i+size, len(pts))]))
	}
	return out
}

func average(ps []Point) Point {
	var a Point
	var tempSum, powSum float64
	var tempN, powN int
	for _, p := range ps {
		a.CPU += p.CPU
		a.Mem += p.Mem
		a.RxBps += p.RxBps
		a.TxBps += p.TxBps
		a.ReadBps += p.ReadBps
		a.WriteBps += p.WriteBps
		if p.CPUTemp != nil {
			tempSum += *p.CPUTemp
			tempN++
		}
		if p.PowerW != nil {
			powSum += *p.PowerW
			powN++
		}
	}
	n := float64(len(ps))
	a.T = ps[len(ps)-1].T
	a.CPU /= n
	a.Mem /= n
	a.RxBps /= n
	a.TxBps /= n
	a.ReadBps /= n
	a.WriteBps /= n
	if tempN > 0 {
		v := tempSum / float64(tempN)
		a.CPUTemp = &v
	}
	if powN > 0 {
		v := powSum / float64(powN)
		a.PowerW = &v
	}
	return a
}

// Stat is min/avg/max of one metric over a window.
type Stat struct {
	Min float64 `json:"min"`
	Avg float64 `json:"avg"`
	Max float64 `json:"max"`
}

// Summary condenses a window of points for agents.
type Summary struct {
	Minutes  int   `json:"minutes"`
	Samples  int   `json:"samples"`
	CPU      *Stat `json:"cpu_pct,omitempty"`
	Mem      *Stat `json:"mem_pct,omitempty"`
	CPUTemp  *Stat `json:"cpu_temp_c,omitempty"`
	PowerW   *Stat `json:"cpu_power_w,omitempty"`
	RxBps    *Stat `json:"rx_bytes_per_sec,omitempty"`
	TxBps    *Stat `json:"tx_bytes_per_sec,omitempty"`
	ReadBps  *Stat `json:"read_bytes_per_sec,omitempty"`
	WriteBps *Stat `json:"write_bytes_per_sec,omitempty"`
}

func summarize(minutes int, pts []Point) Summary {
	s := Summary{Minutes: minutes, Samples: len(pts)}
	stat := func(get func(Point) *float64) *Stat {
		var st Stat
		n := 0
		for _, p := range pts {
			v := get(p)
			if v == nil {
				continue
			}
			if n == 0 || *v < st.Min {
				st.Min = *v
			}
			if n == 0 || *v > st.Max {
				st.Max = *v
			}
			st.Avg += *v
			n++
		}
		if n == 0 {
			return nil
		}
		st.Avg /= float64(n)
		st.Min, st.Avg, st.Max = round1(st.Min), round1(st.Avg), round1(st.Max)
		return &st
	}
	ptr := func(f func(Point) float64) func(Point) *float64 {
		return func(p Point) *float64 { v := f(p); return &v }
	}
	s.CPU = stat(ptr(func(p Point) float64 { return p.CPU }))
	s.Mem = stat(ptr(func(p Point) float64 { return p.Mem }))
	s.CPUTemp = stat(func(p Point) *float64 { return p.CPUTemp })
	s.PowerW = stat(func(p Point) *float64 { return p.PowerW })
	s.RxBps = stat(ptr(func(p Point) float64 { return p.RxBps }))
	s.TxBps = stat(ptr(func(p Point) float64 { return p.TxBps }))
	s.ReadBps = stat(ptr(func(p Point) float64 { return p.ReadBps }))
	s.WriteBps = stat(ptr(func(p Point) float64 { return p.WriteBps }))
	return s
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
