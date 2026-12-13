package analyzer

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/pfurpass/kubeballast/internal/collector"
	"github.com/pfurpass/kubeballast/internal/config"
	"github.com/pfurpass/kubeballast/internal/model"
	"github.com/pfurpass/kubeballast/internal/store"
)

func TestRounding(t *testing.T) {
	cpu := map[float64]int64{0: 0, 1: 5, 41: 45, 232.8: 240, 999: 1000, 1001: 1050}
	for in, want := range cpu {
		if got := roundCPU(in); got != want {
			t.Errorf("roundCPU(%v) = %d, want %d", in, got, want)
		}
	}
	mem := map[float64]int64{1: 8 * mib, 97 * mib: 104 * mib, 300 * mib: 320 * mib, 3000 * mib: 3072 * mib}
	for in, want := range mem {
		if got := roundMemory(in); got != want {
			t.Errorf("roundMemory(%v) = %d, want %d", in, got/mib, want/mib)
		}
	}
}

func TestFormat(t *testing.T) {
	for in, want := range map[int64]string{1000: "1", 2000: "2", 1500: "1500m", 45: "45m"} {
		if got := FormatCPU(in); got != want {
			t.Errorf("FormatCPU(%d) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[int64]string{1 << 30: "1Gi", 3 << 29: "1536Mi", 104 * mib: "104Mi", mib + 1: "2Mi", 0: "0"} {
		if got := FormatMemory(in); got != want {
			t.Errorf("FormatMemory(%d) = %q, want %q", in, got, want)
		}
	}
}

var web = model.WorkloadRef{Namespace: "shop", Kind: model.KindDeployment, Name: "web"}

func TestRecommendKeepsCPULimitRatio(t *testing.T) {
	th := config.Default().Thresholds
	st := model.UsageStats{Peak: model.Resources{CPUMilli: 100, MemoryBytes: 80 * mib}}
	cur := model.ResourceSpec{Requests: model.Resources{CPUMilli: 500}, Limits: model.Resources{CPUMilli: 1000}}
	rec := recommend(st, cur, th)
	want := model.ResourceSpec{
		Requests: model.Resources{CPUMilli: 120, MemoryBytes: 96 * mib},
		Limits:   model.Resources{CPUMilli: 240, MemoryBytes: 96 * mib},
	}
	if rec != want {
		t.Fatalf("recommend = %+v, want %+v", rec, want)
	}
	cur.Limits.CPUMilli = 0
	if recommend(st, cur, th).Limits.CPUMilli != 0 {
		t.Fatal("must not invent a CPU limit")
	}
	if floor := recommend(model.UsageStats{}, cur, th); floor.Requests.CPUMilli != 10 || floor.Requests.MemoryBytes != 32*mib {
		t.Fatalf("floors not applied: %+v", floor)
	}
}

func TestPatchAndYAML(t *testing.T) {
	rec := model.ResourceSpec{
		Requests: model.Resources{CPUMilli: 120, MemoryBytes: 96 * mib},
		Limits:   model.Resources{MemoryBytes: 96 * mib},
	}
	wantYAML := "resources:\n  requests:\n    cpu: 120m\n    memory: 96Mi\n  limits:\n    memory: 96Mi"
	if got := resourcesYAML(rec); got != wantYAML {
		t.Fatalf("yaml:\n%s\nwant:\n%s", got, wantYAML)
	}
	if got := resourcesYAML(model.ResourceSpec{}); got != "resources: {}" {
		t.Fatalf("empty yaml = %q", got)
	}

	p := patchCommand(web, "nginx", false, rec)
	prefix := "kubectl -n shop patch deployment web --type strategic -p '"
	if !strings.HasPrefix(p, prefix) {
		t.Fatalf("patch = %s", p)
	}
	var body struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name      string                       `json:"name"`
						Resources map[string]map[string]string `json:"resources"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimPrefix(p, prefix), "'")), &body); err != nil {
		t.Fatal(err)
	}
	c := body.Spec.Template.Spec.Containers[0]
	if c.Name != "nginx" || c.Resources["requests"]["cpu"] != "120m" || c.Resources["limits"]["memory"] != "96Mi" {
		t.Fatalf("patch body = %+v", body)
	}

	if p := patchCommand(web, "proxy", true, rec); !strings.Contains(p, `"initContainers"`) {
		t.Errorf("sidecar patch must target initContainers: %s", p)
	}
	cron := model.WorkloadRef{Namespace: "a", Kind: model.KindCronJob, Name: "nightly"}
	if p := patchCommand(cron, "c", false, rec); !strings.Contains(p, `"jobTemplate"`) {
		t.Errorf("cronjob patch: %s", p)
	}
	pod := model.WorkloadRef{Namespace: "a", Kind: model.KindPod, Name: "dbg"}
	if p := patchCommand(pod, "c", false, rec); !strings.Contains(p, "--subresource resize") {
		t.Errorf("pod patch: %s", p)
	}
	if p := patchCommand(model.WorkloadRef{Kind: model.KindJob}, "c", false, rec); p != "" {
		t.Errorf("jobs are immutable, got %s", p)
	}
}

func TestDutyCycle(t *testing.T) {
	st := model.UsageStats{Samples: 360, Window: 1439 * time.Minute}
	if d := dutyCycle(st, time.Minute); math.Abs(d-0.25) > 0.001 {
		t.Fatalf("duty = %v, want 0.25", d)
	}
	if d := dutyCycle(model.UsageStats{Samples: 61, Window: time.Hour}, time.Minute); d != 1 {
		t.Fatalf("duty = %v, want 1", d)
	}
}

func view(spec model.ResourceSpec, st model.UsageStats) store.SeriesView {
	return store.SeriesView{Key: model.ContainerKey{Workload: web, Container: "app"}, Spec: spec, Replicas: 2, Active: true, Stats: st}
}

func TestNoRequestsNeverShowsSavings(t *testing.T) {
	set := Settings{Pricing: config.Default().Pricing, Thresholds: config.Default().Thresholds, Interval: time.Minute}
	st := model.UsageStats{Samples: 100, Window: 99 * time.Minute, Avg: model.Resources{CPUMilli: 300, MemoryBytes: 500 * mib},
		P95: model.Resources{CPUMilli: 400, MemoryBytes: 550 * mib}, Peak: model.Resources{CPUMilli: 500, MemoryBytes: 600 * mib}}
	rep := Analyze([]store.SeriesView{view(model.ResourceSpec{}, st)}, store.ScanInfo{}, set, time.Now())
	w := rep.Workloads[0]
	if w.Category != model.CategoryNoRequests || w.Cost.MonthlySavings != 0 || w.Containers[0].Recommendation == nil {
		t.Fatalf("got %s savings=%v", w.Category, w.Cost.MonthlySavings)
	}
	if rep.Summary.Utilization.CPU != nil {
		t.Fatal("BestEffort usage must not count towards utilization")
	}
}

func TestInactiveDeploymentIsHidden(t *testing.T) {
	set := Settings{Pricing: config.Default().Pricing, Thresholds: config.Default().Thresholds, Interval: time.Minute}
	v := view(model.ResourceSpec{Requests: model.Resources{CPUMilli: 100}}, model.UsageStats{Samples: 50})
	v.Active = false
	if rep := Analyze([]store.SeriesView{v}, store.ScanInfo{}, set, time.Now()); len(rep.Workloads) != 0 {
		t.Fatal("deleted deployment must not be reported")
	}
}

// TestMockClusterVerdicts runs the full pipeline (mock -> store -> analyzer)
// and pins the verdict for every demo workload.
func TestMockClusterVerdicts(t *testing.T) {
	cfg := config.Default()
	st := store.New(cfg.HistoryCapacity(), cfg.Retention)
	mock := collector.NewMockSource()
	end := time.Date(2026, 12, 13, 18, 5, 0, 0, time.UTC) // CronJob active (minute 5 < 15)
	mock.Backfill(end.Add(time.Minute), cfg.Retention, cfg.ScrapeInterval, func(s model.ScanResult) {
		kept := s.Containers[:0:0]
		for _, c := range s.Containers {
			if !cfg.IsExcluded(c.Key.Workload.Namespace) {
				kept = append(kept, c)
			}
		}
		s.Containers = kept
		st.Ingest(s)
	})
	rep := Analyze(st.Snapshot(), st.LastScan(), Settings{Pricing: cfg.Pricing, Thresholds: cfg.Thresholds, Interval: cfg.ScrapeInterval, Mock: true}, end)

	want := map[string]model.Category{
		"shop/Deployment/frontend":            model.CategoryHeavyBallast,
		"shop/Deployment/checkout":            model.CategoryOptimal,
		"shop/Deployment/legacy-api":          model.CategoryDeadWeight,
		"shop/StatefulSet/session-cache":      model.CategoryHeavyBallast,
		"payments/Deployment/payment-gateway": model.CategoryHeavyBallast,
		"payments/Deployment/fraud-scorer":    model.CategoryUnderProvisioned,
		"analytics/CronJob/nightly-report":    model.CategoryUnderProvisioned, // p95 above 1 core
		"analytics/Deployment/etl-worker":     model.CategoryNoRequests,
		"monitoring/StatefulSet/prometheus":   model.CategoryOptimal, // 53 % CPU, 71 % memory
		"monitoring/DaemonSet/node-exporter":  model.CategoryHeavyBallast,
		"dev/Deployment/feature-preview-4711": model.CategoryDeadWeight,
		"dev/Pod/debug-toolbox":               model.CategoryDeadWeight,
	}
	got := map[string]model.WorkloadAnalysis{}
	for _, w := range rep.Workloads {
		got[w.Workload.Key()] = w
		t.Logf("%-40s %-17s x%d savings %8.2f %s", w.Workload.Key(), w.Category, w.Replicas, w.Cost.MonthlySavings, w.Cost.Currency)
	}
	for k, cat := range want {
		if got[k].Category != cat {
			t.Errorf("%s: category %q, want %q", k, got[k].Category, cat)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %d workloads, want %d (kube-system must be excluded)", len(got), len(want))
	}

	// Sorted by savings; the fraud scorer needs the most extra capacity.
	if rep.Workloads[0].Cost.MonthlySavings < rep.Workloads[1].Cost.MonthlySavings {
		t.Error("workloads not sorted by savings")
	}
	if last := rep.Workloads[len(rep.Workloads)-1]; last.Workload.Name != "fraud-scorer" || last.Cost.MonthlySavings >= 0 {
		t.Errorf("fraud-scorer should be last with negative savings, got %s %.2f", last.Workload.Name, last.Cost.MonthlySavings)
	}

	legacy := got["shop/Deployment/legacy-api"]
	if math.Abs(legacy.Cost.MonthlySavings-legacy.Cost.CurrentMonthly) > 1e-9 || legacy.Ballast != legacy.Requested {
		t.Error("dead weight must save its full cost")
	}
	if rec := legacy.Containers[0].Recommendation; rec == nil || rec.ScaleDown != "kubectl -n shop scale deployment legacy-api --replicas=0" {
		t.Errorf("scale-down command missing: %+v", rec)
	}
	cron := got["analytics/CronJob/nightly-report"]
	if full := cfg.Pricing.MonthlyCost(cron.Requested); cron.Cost.CurrentMonthly > full*0.3 {
		t.Errorf("cronjob cost must reflect its ~25 %% duty cycle: %.2f of %.2f", cron.Cost.CurrentMonthly, full)
	}
	if rep.Summary.Cost.MonthlySavings <= 0 || rep.Summary.ByCategory[model.CategoryDeadWeight] != 3 {
		t.Errorf("summary = %+v", rep.Summary)
	}
}
