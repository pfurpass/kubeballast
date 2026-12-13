// Package store keeps the usage history of every container in memory.
//
// History is keyed by model.ContainerKey (namespace/kind/workload/container),
// not by pod, so it survives restarts and rollouts. Each key owns a ring
// buffer of one model.Sample per scan: usage summed over all replicas plus the
// hottest single replica. With 60s scans and 24h retention that is 1440
// samples (~80 KiB) per container.
package store

import (
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/pfurpass/kubeballast/internal/model"
)

// Store is safe for concurrent use: one writer (the collector) and many
// readers (API, analyzer).
type Store struct {
	mu        sync.RWMutex
	capacity  int
	retention time.Duration
	series    map[string]*series
	lastScan  ScanInfo
}

type series struct {
	key      model.ContainerKey
	sidecar  bool
	spec     model.ResourceSpec
	replicas int
	pods     []string
	lastSeen time.Time
	samples  *Ring[model.Sample]
}

// ScanInfo describes the most recent ingested scan.
type ScanInfo struct {
	At         time.Time     `json:"at"`
	Duration   time.Duration `json:"duration"`
	Containers int           `json:"containers"`
	Errors     []string      `json:"errors,omitempty"`
	Total      int           `json:"total"` // scans ingested since start
}

// SeriesView is a read-only copy of one container's state and statistics.
type SeriesView struct {
	Key      model.ContainerKey `json:"key"`
	Sidecar  bool               `json:"sidecar,omitempty"`
	Spec     model.ResourceSpec `json:"spec"`
	Replicas int                `json:"replicas"`
	Pods     []string           `json:"pods"`
	LastSeen time.Time          `json:"lastSeen"`
	Active   bool               `json:"active"` // present in the latest scan
	Stats    model.UsageStats   `json:"stats"`
}

// New creates a store with capacity samples per container. Series not seen
// for longer than retention are dropped, and samples older than retention are
// ignored by statistics even if the ring still holds them.
func New(capacity int, retention time.Duration) *Store {
	return &Store{capacity: capacity, retention: retention, series: map[string]*series{}}
}

// Ingest folds one scan into the history.
func (s *Store) Ingest(scan model.ScanResult) {
	type agg struct {
		key       model.ContainerKey
		sidecar   bool
		specs     map[model.ResourceSpec]int
		pods      []string
		sum, peak model.Resources
		withUsage int
	}
	groups := map[string]*agg{}
	for _, c := range scan.Containers {
		k := c.Key.Key()
		g := groups[k]
		if g == nil {
			g = &agg{key: c.Key, specs: map[model.ResourceSpec]int{}}
			groups[k] = g
		}
		g.specs[c.Spec]++
		g.sidecar = g.sidecar || c.Sidecar
		g.pods = append(g.pods, c.Pod)
		if c.HasUsage {
			g.sum = g.sum.Add(c.Usage)
			g.peak = g.peak.Max(c.Usage)
			g.withUsage++
		}
	}

	at := scan.StartedAt
	s.mu.Lock()
	defer s.mu.Unlock()

	for k, g := range groups {
		sr := s.series[k]
		if sr == nil {
			sr = &series{key: g.key, samples: NewRing[model.Sample](s.capacity)}
			s.series[k] = sr
		}
		sr.spec = dominantSpec(g.specs)
		sr.sidecar = g.sidecar
		sr.replicas = len(g.pods)
		slices.Sort(g.pods)
		sr.pods = g.pods
		sr.lastSeen = at
		// Pods without metrics yet (just started) update the spec but don't
		// produce a sample, so they cannot fake a 0 % reading.
		if g.withUsage > 0 {
			sr.samples.Push(model.Sample{Timestamp: at, Usage: g.sum, PerPodMax: g.peak, Replicas: g.withUsage})
		}
	}

	cutoff := at.Add(-s.retention)
	for k, sr := range s.series {
		if sr.lastSeen.Before(cutoff) {
			delete(s.series, k)
		}
	}

	s.lastScan = ScanInfo{
		At:         at,
		Duration:   scan.Duration,
		Containers: len(scan.Containers),
		Errors:     scan.Errors,
		Total:      s.lastScan.Total + 1,
	}
}

// dominantSpec picks the resources block used by most replicas. Ties (e.g.
// a rollout at 50 %) are broken deterministically by the larger request.
func dominantSpec(specs map[model.ResourceSpec]int) model.ResourceSpec {
	var best model.ResourceSpec
	bestN := -1
	for spec, n := range specs {
		if n > bestN || (n == bestN && specLess(best, spec)) {
			best, bestN = spec, n
		}
	}
	return best
}

func specLess(a, b model.ResourceSpec) bool {
	if a.Requests.CPUMilli != b.Requests.CPUMilli {
		return a.Requests.CPUMilli < b.Requests.CPUMilli
	}
	return a.Requests.MemoryBytes < b.Requests.MemoryBytes
}

// LastScan returns metadata of the latest ingested scan.
func (s *Store) LastScan() ScanInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastScan
}

// Snapshot returns all series with statistics, sorted by key.
func (s *Store) Snapshot() []SeriesView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := s.lastScan.At
	out := make([]SeriesView, 0, len(s.series))
	for _, k := range slices.Sorted(maps.Keys(s.series)) {
		sr := s.series[k]
		out = append(out, SeriesView{
			Key:      sr.key,
			Sidecar:  sr.sidecar,
			Spec:     sr.spec,
			Replicas: sr.replicas,
			Pods:     slices.Clone(sr.pods),
			LastSeen: sr.lastSeen,
			Active:   sr.lastSeen.Equal(now),
			Stats:    s.stats(sr, now),
		})
	}
	return out
}

// History returns the samples of one container within the retention window,
// oldest first.
func (s *Store) History(key string) ([]model.Sample, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sr, ok := s.series[key]
	if !ok {
		return nil, false
	}
	cutoff := s.lastScan.At.Add(-s.retention)
	out := make([]model.Sample, 0, sr.samples.Len())
	for smp := range sr.samples.All() {
		if !smp.Timestamp.Before(cutoff) {
			out = append(out, smp)
		}
	}
	return out, true
}

// stats computes per-replica average and single-replica peak. Must be called
// with the read lock held.
func (s *Store) stats(sr *series, now time.Time) model.UsageStats {
	cutoff := now.Add(-s.retention)
	var st model.UsageStats
	var cpuSum, memSum float64
	cpuPeaks := make([]int64, 0, sr.samples.Len())
	memPeaks := make([]int64, 0, sr.samples.Len())
	for smp := range sr.samples.All() {
		if smp.Timestamp.Before(cutoff) || smp.Replicas == 0 {
			continue
		}
		if st.Samples == 0 {
			st.FirstSeen = smp.Timestamp
		}
		st.Samples++
		st.LastSeen = smp.Timestamp
		cpuSum += float64(smp.Usage.CPUMilli) / float64(smp.Replicas)
		memSum += float64(smp.Usage.MemoryBytes) / float64(smp.Replicas)
		st.Peak = st.Peak.Max(smp.PerPodMax)
		cpuPeaks = append(cpuPeaks, smp.PerPodMax.CPUMilli)
		memPeaks = append(memPeaks, smp.PerPodMax.MemoryBytes)
	}
	if st.Samples > 0 {
		n := float64(st.Samples)
		st.Avg = model.Resources{CPUMilli: int64(cpuSum/n + 0.5), MemoryBytes: int64(memSum/n + 0.5)}
		st.Window = st.LastSeen.Sub(st.FirstSeen)
		st.P95 = model.Resources{CPUMilli: percentile(cpuPeaks, 0.95), MemoryBytes: percentile(memPeaks, 0.95)}
	}
	return st
}

// percentile uses the nearest-rank method; it sorts vs in place.
func percentile(vs []int64, p float64) int64 {
	if len(vs) == 0 {
		return 0
	}
	slices.Sort(vs)
	rank := int(math.Ceil(p*float64(len(vs)))) - 1
	return vs[max(rank, 0)]
}
