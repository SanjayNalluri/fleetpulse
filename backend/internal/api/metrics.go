package api

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Metrics tracks ingest throughput and latency.
type Metrics struct {
	total    atomic.Int64
	rejected atomic.Int64

	mu      sync.Mutex
	lat     []time.Duration // ring buffer of recent ingest latencies
	latPos  int
	latFull bool
	buckets [60]int64 // pings per second, last 60 seconds
	bucketT [60]int64 // which unix second each bucket holds
	started time.Time
}

// NewMetrics creates Metrics keeping the last n latency samples.
func NewMetrics(n int) *Metrics {
	return &Metrics{lat: make([]time.Duration, n), started: time.Now()}
}

// Observe records a request that carried `pings` pings and took d.
func (m *Metrics) Observe(pings int, d time.Duration) {
	m.total.Add(int64(pings))
	now := time.Now().Unix()
	i := now % 60
	m.mu.Lock()
	if m.bucketT[i] != now {
		m.bucketT[i] = now
		m.buckets[i] = 0
	}
	m.buckets[i] += int64(pings)
	m.lat[m.latPos] = d
	m.latPos = (m.latPos + 1) % len(m.lat)
	if m.latPos == 0 {
		m.latFull = true
	}
	m.mu.Unlock()
}

// Reject counts a request that failed validation.
func (m *Metrics) Reject() { m.rejected.Add(1) }

// Snapshot is what /api/stats returns about ingest.
type Snapshot struct {
	PingsTotal    int64   `json:"pings_total"`
	PingsRejected int64   `json:"pings_rejected"`
	PingsPerSec   float64 `json:"pings_per_sec"`
	PeakPerSec    int64   `json:"peak_pings_per_sec"`
	P50Ms         float64 `json:"ingest_p50_ms"`
	P95Ms         float64 `json:"ingest_p95_ms"`
	P99Ms         float64 `json:"ingest_p99_ms"`
	UptimeSec     float64 `json:"uptime_sec"`
}

// Snapshot computes current throughput and latency percentiles.
func (m *Metrics) Snapshot() Snapshot {
	now := time.Now().Unix()
	m.mu.Lock()
	var sum10, peak int64
	for i := 0; i < 60; i++ {
		age := now - m.bucketT[i]
		if age < 0 || age >= 60 {
			continue
		}
		if age >= 1 && age <= 10 { // last 10 complete seconds
			sum10 += m.buckets[i]
		}
		if age >= 1 && m.buckets[i] > peak {
			peak = m.buckets[i]
		}
	}
	n := m.latPos
	if m.latFull {
		n = len(m.lat)
	}
	sample := make([]time.Duration, n)
	copy(sample, m.lat[:n])
	m.mu.Unlock()

	sort.Slice(sample, func(i, j int) bool { return sample[i] < sample[j] })
	pct := func(p float64) float64 {
		if len(sample) == 0 {
			return 0
		}
		idx := int(p * float64(len(sample)-1))
		return float64(sample[idx].Microseconds()) / 1000
	}
	return Snapshot{
		PingsTotal:    m.total.Load(),
		PingsRejected: m.rejected.Load(),
		PingsPerSec:   float64(sum10) / 10,
		PeakPerSec:    peak,
		P50Ms:         pct(0.50),
		P95Ms:         pct(0.95),
		P99Ms:         pct(0.99),
		UptimeSec:     time.Since(m.started).Seconds(),
	}
}
