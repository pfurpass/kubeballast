package collector

import (
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"time"

	"github.com/pfurpass/kubeballast/internal/model"
)

// MockSource fabricates a small but realistic cluster for UI development
// without Kubernetes. Usage is a pure function of (workload, container,
// replica, time), so backfilled history and live scans form one continuous
// series and every run looks the same.
type MockSource struct {
	workloads []mockWorkload
	nodes     int
	now       func() time.Time
}

type mockWorkload struct {
	ref        model.WorkloadRef
	replicas   int
	containers []mockContainer
	// activeEvery/activeFor make a workload exist only part of the time
	// (CronJobs). Zero means always running.
	activeEvery, activeFor time.Duration
}

type mockContainer struct {
	name string
	spec model.ResourceSpec
	cpu  load // millicores
	mem  load // MiB
}

// load describes a usage curve: base * (1 + diurnal * daily wave) + noise,
// with occasional spikes of spikeMul × the value.
type load struct {
	base, diurnal, noise float64
	spikeProb, spikeMul  float64
}

func res(cpuMilli int64, memMiB int64) model.Resources {
	return model.Resources{CPUMilli: cpuMilli, MemoryBytes: memMiB << 20}
}

func spec(reqCPU, reqMemMiB, limCPU, limMemMiB int64) model.ResourceSpec {
	return model.ResourceSpec{Requests: res(reqCPU, reqMemMiB), Limits: res(limCPU, limMemMiB)}
}

func wl(ns string, kind model.WorkloadKind, name string, replicas int, cs ...mockContainer) mockWorkload {
	return mockWorkload{ref: model.WorkloadRef{Namespace: ns, Kind: kind, Name: name}, replicas: replicas, containers: cs}
}

// NewMockSource returns the built-in demo cluster. The comment after each
// workload is the verdict the analyzer is expected to reach.
func NewMockSource() *MockSource {
	cronjob := wl("analytics", model.KindCronJob, "nightly-report", 1,
		mockContainer{"report", spec(1000, 2048, 2000, 4096),
			load{base: 850, diurnal: 0.1, noise: 120, spikeProb: 0.1, spikeMul: 1.3}, load{base: 1400, noise: 200}})
	cronjob.activeEvery, cronjob.activeFor = time.Hour, 15*time.Minute

	return &MockSource{
		nodes: 3,
		now:   time.Now,
		workloads: []mockWorkload{
			// HeavyBallast: CPU ~10 % of requests, plus an idle log sidecar.
			wl("shop", model.KindDeployment, "frontend", 3,
				mockContainer{"nginx", spec(500, 512, 1000, 1024),
					load{base: 45, diurnal: 0.6, noise: 8, spikeProb: 0.01, spikeMul: 2.5}, load{base: 70, diurnal: 0.1, noise: 4}},
				mockContainer{"log-shipper", spec(100, 128, 200, 256),
					load{base: 6, diurnal: 0.4, noise: 1}, load{base: 22, noise: 1}}),
			// Optimal: steady around 60-90 % of requests.
			wl("shop", model.KindDeployment, "checkout", 2,
				mockContainer{"app", spec(250, 256, 500, 512),
					load{base: 160, diurnal: 0.35, noise: 15, spikeProb: 0.02, spikeMul: 1.3}, load{base: 190, diurnal: 0.05, noise: 6}}),
			// DeadWeight: nobody has called it in months.
			wl("shop", model.KindDeployment, "legacy-api", 2,
				mockContainer{"api", spec(250, 256, 500, 512),
					load{base: 1, noise: 0.5}, load{base: 9, noise: 0.3}}),
			// HeavyBallast on memory: 2Gi requested, ~130Mi used.
			wl("shop", model.KindStatefulSet, "session-cache", 1,
				mockContainer{"redis", spec(100, 2048, 200, 2048),
					load{base: 22, diurnal: 0.5, noise: 3}, load{base: 130, diurnal: 0.1, noise: 3}}),
			// HeavyBallast: generous "just to be safe" sizing.
			wl("payments", model.KindDeployment, "payment-gateway", 4,
				mockContainer{"gateway", spec(1000, 2048, 2000, 4096),
					load{base: 120, diurnal: 0.7, noise: 20, spikeProb: 0.01, spikeMul: 2}, load{base: 410, diurnal: 0.1, noise: 15}}),
			// UnderProvisioned: regularly above its requests.
			wl("payments", model.KindDeployment, "fraud-scorer", 2,
				mockContainer{"scorer", spec(1000, 1024, 3000, 2048),
					load{base: 1350, diurnal: 0.4, noise: 150, spikeProb: 0.03, spikeMul: 1.5}, load{base: 980, diurnal: 0.1, noise: 40}}),
			// Batch job that only exists 15 min per hour.
			cronjob,
			// NoRequests: BestEffort pod, nothing to compare against.
			wl("analytics", model.KindDeployment, "etl-worker", 2,
				mockContainer{"worker", model.ResourceSpec{},
					load{base: 300, diurnal: 0.5, noise: 60}, load{base: 600, noise: 30}}),
			// Optimal-ish, big stateful workload.
			wl("monitoring", model.KindStatefulSet, "prometheus", 1,
				mockContainer{"prometheus", spec(1000, 4096, 2000, 6144),
					load{base: 520, diurnal: 0.3, noise: 60, spikeProb: 0.02, spikeMul: 1.6}, load{base: 2900, diurnal: 0.1, noise: 80}}),
			// HeavyBallast, but tiny per pod: shows small savings × many nodes.
			wl("monitoring", model.KindDaemonSet, "node-exporter", 3,
				mockContainer{"node-exporter", spec(100, 128, 200, 256),
					load{base: 7, diurnal: 0.2, noise: 1.5}, load{base: 19, noise: 0.5}}),
			// DeadWeight: forgotten preview environment.
			wl("dev", model.KindDeployment, "feature-preview-4711", 1,
				mockContainer{"app", spec(500, 1024, 1000, 2048),
					load{base: 2, noise: 0.8}, load{base: 48, noise: 1}}),
			// DeadWeight: standalone debug pod.
			wl("dev", model.KindPod, "debug-toolbox", 1,
				mockContainer{"toolbox", spec(200, 256, 200, 256),
					load{base: 0.2, noise: 0.1}, load{base: 3, noise: 0.1}}),
			// Excluded by default (kube-system): proves the namespace filter.
			wl("kube-system", model.KindDeployment, "coredns", 2,
				mockContainer{"coredns", spec(100, 70, 0, 170),
					load{base: 4, noise: 1}, load{base: 18, noise: 0.5}}),
		},
	}
}

// Scan returns the cluster state at the current time.
func (m *MockSource) Scan(context.Context) (model.ScanResult, error) {
	return m.scanAt(m.now()), nil
}

// Backfill emits one scan per step for the span ending just before end, so
// the dashboard has a full history immediately after startup.
func (m *MockSource) Backfill(end time.Time, span, step time.Duration, emit func(model.ScanResult)) {
	for t := end.Add(-span).Add(step); t.Before(end); t = t.Add(step) {
		emit(m.scanAt(t))
	}
}

func (m *MockSource) scanAt(t time.Time) model.ScanResult {
	res := model.ScanResult{StartedAt: t}
	for _, w := range m.workloads {
		if w.activeEvery > 0 && t.Sub(t.Truncate(w.activeEvery)) >= w.activeFor {
			continue
		}
		for r := range w.replicas {
			pod := m.podName(w, r, t)
			node := fmt.Sprintf("mock-node-%d", (r+int(hash(w.ref.Key())%uint64(m.nodes)))%m.nodes+1)
			for _, c := range w.containers {
				seed := w.ref.Key() + "/" + c.name + "/" + fmt.Sprint(r)
				res.Containers = append(res.Containers, model.ContainerSnapshot{
					Key:  model.ContainerKey{Workload: w.ref, Container: c.name},
					Pod:  pod,
					Node: node,
					Spec: c.spec,
					Usage: model.Resources{
						CPUMilli:    int64(math.Round(c.cpu.at(seed+"/cpu", t))),
						MemoryBytes: int64(c.mem.at(seed+"/mem", t) * (1 << 20)),
					},
					HasUsage:  true,
					Timestamp: t,
				})
			}
		}
	}
	res.Duration = 3 * time.Millisecond
	return res
}

// podName imitates real controller naming so the UI looks familiar.
func (m *MockSource) podName(w mockWorkload, replica int, t time.Time) string {
	suffix := func(s string) string { return fmt.Sprintf("%05x", hash(s)%0xfffff) }
	switch w.ref.Kind {
	case model.KindStatefulSet:
		return fmt.Sprintf("%s-%d", w.ref.Name, replica)
	case model.KindDeployment:
		return fmt.Sprintf("%s-%08x-%s", w.ref.Name, hash(w.ref.Key())%0xffffffff, suffix(fmt.Sprint(w.ref.Key(), replica)))
	case model.KindCronJob:
		run := t.Truncate(w.activeEvery).Unix() / 60
		return fmt.Sprintf("%s-%d-%s", w.ref.Name, run, suffix(fmt.Sprint(w.ref.Key(), run, replica)))
	case model.KindDaemonSet:
		return fmt.Sprintf("%s-%s", w.ref.Name, suffix(fmt.Sprint(w.ref.Key(), replica)))
	default:
		return w.ref.Name
	}
}

// at evaluates the curve at t. The daily wave peaks at 14:00 UTC.
func (l load) at(seed string, t time.Time) float64 {
	minute := t.Unix() / 60
	hours := float64(t.UTC().Hour()) + float64(t.UTC().Minute())/60
	wave := math.Cos(2 * math.Pi * (hours - 14) / 24)
	v := l.base * (1 + l.diurnal*wave)
	v += l.noise * (2*unit(seed, minute, 0) - 1)
	if l.spikeProb > 0 && unit(seed, minute, 1) < l.spikeProb {
		v *= l.spikeMul
	}
	return max(v, 0)
}

// unit returns a deterministic pseudo-random number in [0,1).
func unit(seed string, minute int64, stream uint64) float64 {
	h := fnv.New64a()
	h.Write([]byte(seed))
	var b [16]byte
	binary.LittleEndian.PutUint64(b[:8], uint64(minute))
	binary.LittleEndian.PutUint64(b[8:], stream)
	h.Write(b[:])
	return float64(splitmix(h.Sum64())>>11) / (1 << 53)
}

func hash(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return splitmix(h.Sum64())
}

// splitmix improves the avalanche of FNV for nearly identical inputs.
func splitmix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}
