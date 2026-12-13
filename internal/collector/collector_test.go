package collector

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	mfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	"github.com/pfurpass/kubeballast/internal/model"
	"github.com/pfurpass/kubeballast/internal/store"
)

func ctrl(kind, name string) []metav1.OwnerReference {
	yes := true
	return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: name, Controller: &yes}}
}

func TestResolveWorkload(t *testing.T) {
	cases := []struct {
		name   string
		labels map[string]string
		owners []metav1.OwnerReference
		want   model.WorkloadRef
	}{
		{"deployment", map[string]string{"pod-template-hash": "7d9f8b6c5"}, ctrl("ReplicaSet", "web-api-7d9f8b6c5"),
			model.WorkloadRef{Namespace: "ns", Kind: model.KindDeployment, Name: "web-api"}},
		{"bare replicaset", nil, ctrl("ReplicaSet", "manual-rs"),
			model.WorkloadRef{Namespace: "ns", Kind: model.KindReplicaSet, Name: "manual-rs"}},
		{"cronjob", nil, ctrl("Job", "backup-29412345"),
			model.WorkloadRef{Namespace: "ns", Kind: model.KindCronJob, Name: "backup"}},
		{"plain job", nil, ctrl("Job", "migrate-2"),
			model.WorkloadRef{Namespace: "ns", Kind: model.KindJob, Name: "migrate-2"}},
		{"statefulset", nil, ctrl("StatefulSet", "db"),
			model.WorkloadRef{Namespace: "ns", Kind: model.KindStatefulSet, Name: "db"}},
		{"daemonset", nil, ctrl("DaemonSet", "agent"),
			model.WorkloadRef{Namespace: "ns", Kind: model.KindDaemonSet, Name: "agent"}},
		{"operator", nil, ctrl("Rollout", "canary"),
			model.WorkloadRef{Namespace: "ns", Kind: "Rollout", Name: "canary"}},
		{"standalone", nil, nil,
			model.WorkloadRef{Namespace: "ns", Kind: model.KindPod, Name: "the-pod"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "the-pod", Labels: tc.labels, OwnerReferences: tc.owners}}
			if got := resolveWorkload(pod); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func rl(cpu, mem string) corev1.ResourceList {
	return corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem)}
}

func testPod(name string, phase corev1.PodPhase) *corev1.Pod {
	always := corev1.ContainerRestartPolicyAlways
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: name,
			Labels: map[string]string{"pod-template-hash": "abc12"}, OwnerReferences: ctrl("ReplicaSet", "web-abc12")},
		Spec: corev1.PodSpec{
			NodeName: "node-1",
			InitContainers: []corev1.Container{
				{Name: "migrate"}, // classic init container: ignored
				{Name: "proxy", RestartPolicy: &always, Resources: corev1.ResourceRequirements{Requests: rl("50m", "64Mi")}},
			},
			Containers: []corev1.Container{{Name: "nginx", Resources: corev1.ResourceRequirements{
				Requests: rl("500m", "512Mi"), Limits: rl("1", "1Gi")}}},
		},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func metricsReactor(items ...metricsv1beta1.PodMetrics) k8stesting.ReactionFunc {
	// The generated fake tracker maps PodMetrics to the wrong resource name,
	// so answer list calls directly.
	return func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &metricsv1beta1.PodMetricsList{Items: items}, nil
	}
}

func TestKubeSourceScan(t *testing.T) {
	core := kfake.NewClientset(testPod("web-abc12-x1", corev1.PodRunning), testPod("web-abc12-x2", corev1.PodPending))
	mc := mfake.NewSimpleClientset()
	mc.PrependReactor("list", "pods", metricsReactor(metricsv1beta1.PodMetrics{
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-abc12-x1"},
		Containers: []metricsv1beta1.ContainerMetrics{
			{Name: "nginx", Usage: rl("42m", "100Mi")},
			{Name: "proxy", Usage: rl("3m", "20Mi")},
		},
	}))

	res, err := newKubeSource(core, mc).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 0 || len(res.Containers) != 2 {
		t.Fatalf("want 2 containers from the running pod, got %d (errors %v)", len(res.Containers), res.Errors)
	}
	byName := map[string]model.ContainerSnapshot{}
	for _, c := range res.Containers {
		byName[c.Key.Container] = c
	}
	nginx := byName["nginx"]
	if nginx.Key.Workload != (model.WorkloadRef{Namespace: "shop", Kind: model.KindDeployment, Name: "web"}) {
		t.Errorf("workload = %+v", nginx.Key.Workload)
	}
	if nginx.Usage != (model.Resources{CPUMilli: 42, MemoryBytes: 100 << 20}) || !nginx.HasUsage {
		t.Errorf("usage = %+v", nginx.Usage)
	}
	if nginx.Spec.Requests.CPUMilli != 500 || nginx.Spec.Limits.MemoryBytes != 1<<30 || nginx.Node != "node-1" {
		t.Errorf("spec = %+v node=%s", nginx.Spec, nginx.Node)
	}
	if p, ok := byName["proxy"]; !ok || !p.Sidecar || nginx.Sidecar {
		t.Error("native sidecar must be tracked and flagged")
	}
}

func TestKubeSourceSurvivesMissingMetricsAPI(t *testing.T) {
	core := kfake.NewClientset(testPod("web-abc12-x1", corev1.PodRunning))
	mc := mfake.NewSimpleClientset()
	mc.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, context.DeadlineExceeded
	})
	res, err := newKubeSource(core, mc).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "metrics-server") {
		t.Fatalf("expected a metrics error, got %v", res.Errors)
	}
	for _, c := range res.Containers {
		if c.HasUsage {
			t.Fatal("no container may claim usage without metrics")
		}
	}
}

func TestMockIsDeterministic(t *testing.T) {
	at := time.Date(2026, 12, 13, 14, 7, 0, 0, time.UTC)
	a, b := NewMockSource().scanAt(at), NewMockSource().scanAt(at)
	if len(a.Containers) == 0 || len(a.Containers) != len(b.Containers) {
		t.Fatal("mock scans differ in size")
	}
	for i := range a.Containers {
		if a.Containers[i] != b.Containers[i] {
			t.Fatalf("mock not deterministic at %d", i)
		}
	}
}

// TestMockProfiles checks that the backfilled history has the shape the
// analyzer in step 4 relies on.
func TestMockProfiles(t *testing.T) {
	m := NewMockSource()
	end := time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)
	st := store.New(1440, 24*time.Hour)
	r := NewRunner(m, st, time.Minute, 24*time.Hour, func(ns string) bool { return ns == "kube-system" },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.Backfill(end, 24*time.Hour, time.Minute, func(s model.ScanResult) { r.ingest(s) })

	views := map[string]store.SeriesView{}
	for _, v := range st.Snapshot() {
		views[v.Key.Key()] = v
		if v.Key.Workload.Namespace == "kube-system" {
			t.Fatal("excluded namespace leaked into the store")
		}
	}
	ratio := func(key string) float64 {
		v, ok := views[key]
		if !ok {
			t.Fatalf("missing series %s", key)
		}
		return float64(v.Stats.Avg.CPUMilli) / float64(v.Spec.Requests.CPUMilli)
	}

	if v := views["shop/Deployment/frontend/nginx"]; v.Stats.Samples != 1439 || v.Replicas != 3 {
		t.Errorf("frontend: samples=%d replicas=%d", v.Stats.Samples, v.Replicas)
	}
	if r := ratio("shop/Deployment/frontend/nginx"); r > 0.3 {
		t.Errorf("frontend should be heavy ballast, avg/request = %.2f", r)
	}
	if r := ratio("shop/Deployment/checkout/app"); r < 0.5 || r > 1 {
		t.Errorf("checkout should be well sized, avg/request = %.2f", r)
	}
	if v := views["shop/Deployment/legacy-api/api"]; v.Stats.Peak.CPUMilli > 5 {
		t.Errorf("legacy-api should be dead weight, peak = %dm", v.Stats.Peak.CPUMilli)
	}
	if v := views["payments/Deployment/fraud-scorer/scorer"]; v.Stats.Peak.CPUMilli <= v.Spec.Requests.CPUMilli {
		t.Errorf("fraud-scorer should exceed requests, peak = %dm", v.Stats.Peak.CPUMilli)
	}
	if v := views["analytics/CronJob/nightly-report/report"]; v.Stats.Samples < 300 || v.Stats.Samples > 400 {
		t.Errorf("cronjob runs 15 of 60 min, expected ~360 samples, got %d", v.Stats.Samples)
	}
	if v := views["analytics/Deployment/etl-worker/worker"]; v.Spec.HasRequests() {
		t.Error("etl-worker must have no requests")
	}
}
