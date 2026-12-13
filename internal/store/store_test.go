package store

import (
	"slices"
	"testing"
	"time"

	"github.com/pfurpass/kubeballast/internal/model"
)

func TestRingOverwritesOldest(t *testing.T) {
	r := NewRing[int](3)
	for i := 1; i <= 5; i++ {
		r.Push(i)
	}
	if got := slices.Collect(r.All()); !slices.Equal(got, []int{3, 4, 5}) {
		t.Fatalf("All = %v, want [3 4 5]", got)
	}
	if last, _ := r.Last(); last != 5 || r.Len() != 3 {
		t.Fatalf("Last=%d Len=%d", last, r.Len())
	}
}

func TestRingPartial(t *testing.T) {
	r := NewRing[int](4)
	if _, ok := r.Last(); ok {
		t.Fatal("empty ring has no last element")
	}
	r.Push(7)
	r.Push(8)
	if got := slices.Collect(r.All()); !slices.Equal(got, []int{7, 8}) {
		t.Fatalf("All = %v", got)
	}
}

var (
	t0  = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	web = model.ContainerKey{Workload: model.WorkloadRef{Namespace: "shop", Kind: model.KindDeployment, Name: "web"}, Container: "nginx"}
	sp  = model.ResourceSpec{Requests: model.Resources{CPUMilli: 500, MemoryBytes: 512 << 20}}
)

func snap(pod string, cpu int64, hasUsage bool) model.ContainerSnapshot {
	return model.ContainerSnapshot{Key: web, Pod: pod, Spec: sp, Usage: model.Resources{CPUMilli: cpu, MemoryBytes: cpu << 20}, HasUsage: hasUsage}
}

func scan(at time.Time, cs ...model.ContainerSnapshot) model.ScanResult {
	return model.ScanResult{StartedAt: at, Containers: cs}
}

func TestIngestAggregatesReplicas(t *testing.T) {
	st := New(10, time.Hour)
	st.Ingest(scan(t0, snap("web-a", 100, true), snap("web-b", 300, true)))
	st.Ingest(scan(t0.Add(time.Minute), snap("web-a", 50, true), snap("web-b", 50, true)))

	views := st.Snapshot()
	if len(views) != 1 {
		t.Fatalf("want 1 series, got %d", len(views))
	}
	v := views[0]
	// per-replica avg: (200 + 50) / 2 = 125; peak = hottest single pod = 300
	if v.Stats.Avg.CPUMilli != 125 || v.Stats.Peak.CPUMilli != 300 {
		t.Fatalf("avg=%d peak=%d, want 125/300", v.Stats.Avg.CPUMilli, v.Stats.Peak.CPUMilli)
	}
	if v.Replicas != 2 || !v.Active || v.Stats.Samples != 2 || v.Stats.Window != time.Minute {
		t.Fatalf("unexpected view %+v", v)
	}
	if !slices.Equal(v.Pods, []string{"web-a", "web-b"}) {
		t.Fatalf("pods = %v", v.Pods)
	}
}

func TestPodsWithoutMetricsDoNotFakeZeroUsage(t *testing.T) {
	st := New(10, time.Hour)
	st.Ingest(scan(t0, snap("web-a", 200, true), snap("web-new", 0, false)))
	v := st.Snapshot()[0]
	if v.Stats.Avg.CPUMilli != 200 || v.Replicas != 2 {
		t.Fatalf("avg=%d replicas=%d, want 200/2", v.Stats.Avg.CPUMilli, v.Replicas)
	}
	st.Ingest(scan(t0.Add(time.Minute), snap("web-new", 0, false)))
	if h, _ := st.History(web.Key()); len(h) != 1 {
		t.Fatalf("scan without any usage must not add a sample, history=%d", len(h))
	}
}

func TestStaleSeriesArePrunedAndInactive(t *testing.T) {
	st := New(100, time.Hour)
	other := snap("db-0", 10, true)
	other.Key.Workload.Name = "db"

	st.Ingest(scan(t0, snap("web-a", 100, true), other))
	st.Ingest(scan(t0.Add(30*time.Minute), other))
	for _, v := range st.Snapshot() {
		if v.Key.Workload.Name == "web" && v.Active {
			t.Fatal("web was not in the latest scan, must be inactive")
		}
	}
	st.Ingest(scan(t0.Add(61*time.Minute), other))
	if n := len(st.Snapshot()); n != 1 {
		t.Fatalf("web should be pruned after retention, have %d series", n)
	}
}

func TestStatsIgnoreSamplesOlderThanRetention(t *testing.T) {
	st := New(100, time.Hour)
	st.Ingest(scan(t0, snap("web-a", 1000, true)))
	st.Ingest(scan(t0.Add(90*time.Minute), snap("web-a", 100, true)))
	v := st.Snapshot()[0]
	if v.Stats.Samples != 1 || v.Stats.Peak.CPUMilli != 100 {
		t.Fatalf("old sample leaked into stats: %+v", v.Stats)
	}
}

func TestP95IgnoresSingleSpike(t *testing.T) {
	st := New(100, time.Hour)
	for i := range 40 {
		cpu := int64(100)
		if i == 7 {
			cpu = 900
		}
		st.Ingest(scan(t0.Add(time.Duration(i)*time.Minute), snap("web-a", cpu, true)))
	}
	s := st.Snapshot()[0].Stats
	if s.P95.CPUMilli != 100 || s.Peak.CPUMilli != 900 {
		t.Fatalf("p95=%d peak=%d, want 100/900", s.P95.CPUMilli, s.Peak.CPUMilli)
	}
}

func TestDominantSpecDuringRollout(t *testing.T) {
	newSpec := model.ResourceSpec{Requests: model.Resources{CPUMilli: 200}}
	a, b, c := snap("web-a", 1, true), snap("web-b", 1, true), snap("web-c", 1, true)
	c.Spec = newSpec
	st := New(10, time.Hour)
	st.Ingest(scan(t0, a, b, c))
	if got := st.Snapshot()[0].Spec; got != sp {
		t.Fatalf("majority spec expected, got %+v", got)
	}
}
