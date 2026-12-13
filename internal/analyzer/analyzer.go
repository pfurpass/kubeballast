// Package analyzer is the "Ballast-Rechner": it turns the usage history in
// the store into categories, right-sized resources, YAML and savings.
//
// Rules, per container and per replica:
//
//   - fewer than MinSamples samples            -> InsufficientData
//   - no requests at all                       -> NoRequests
//   - observed >= DeadWeightWindow and avg and
//     p95 CPU <= DeadWeightCPUMilli            -> DeadWeight
//   - p95 CPU > CPU request, or
//     peak memory > memory request             -> UnderProvisioned
//   - avg < HeavyBallastRatio × request and the
//     recommendation is below that request     -> HeavyBallast
//   - otherwise                                -> Optimal
//
// Recommended request = peak × (1 + SafetyMargin), rounded up, never below
// the floors. Memory limit = memory request; a CPU limit is only kept if one
// was set, with its old limit/request ratio.
package analyzer

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pfurpass/kubeballast/internal/model"
	"github.com/pfurpass/kubeballast/internal/store"
)

// Settings are the inputs that don't come from the store.
type Settings struct {
	Pricing    model.Pricing
	Thresholds model.Thresholds
	Interval   time.Duration // scrape interval, used for the duty cycle
	Mock       bool
}

// Analyzer caches the report until the store has ingested a new scan.
type Analyzer struct {
	store *store.Store
	set   Settings

	mu       sync.Mutex
	cached   model.Report
	cachedAt int // store.ScanInfo.Total of the cached report
}

func New(st *store.Store, set Settings) *Analyzer {
	return &Analyzer{store: st, set: set, cachedAt: -1}
}

// Report returns the current analysis, recomputed at most once per scan.
func (a *Analyzer) Report() model.Report {
	scan := a.store.LastScan()
	a.mu.Lock()
	defer a.mu.Unlock()
	if scan.Total != a.cachedAt {
		a.cached = Analyze(a.store.Snapshot(), scan, a.set, time.Now())
		a.cachedAt = scan.Total
	}
	return a.cached
}

// Analyze is the pure core: same input, same report.
func Analyze(views []store.SeriesView, scan store.ScanInfo, set Settings, now time.Time) model.Report {
	rep := model.Report{
		GeneratedAt: now,
		LastScanAt:  scan.At,
		Mock:        set.Mock,
		ScanErrors:  scan.Errors,
		Pricing:     set.Pricing,
		Thresholds:  set.Thresholds,
		Summary:     model.ClusterSummary{ByCategory: map[model.Category]int{}},
	}

	// Group containers by workload, keeping store order (sorted by key).
	byWorkload := map[string][]store.SeriesView{}
	var order []string
	for _, v := range views {
		if !v.Active && !intermittent(v.Key.Workload.Kind) {
			continue // deleted workload, history will expire
		}
		k := v.Key.Workload.Key()
		if _, seen := byWorkload[k]; !seen {
			order = append(order, k)
		}
		byWorkload[k] = append(byWorkload[k], v)
		rep.DataWindow = max(rep.DataWindow, v.Stats.Window)
	}

	namespaces := map[string]*model.NamespaceSummary{}
	sum := &rep.Summary
	for _, k := range order {
		w := analyzeWorkload(byWorkload[k], set)
		rep.Workloads = append(rep.Workloads, w)

		ns := namespaces[w.Workload.Namespace]
		if ns == nil {
			ns = &model.NamespaceSummary{Namespace: w.Workload.Namespace}
			namespaces[w.Workload.Namespace] = ns
		}
		ns.Workloads++
		ns.Requested = ns.Requested.Add(w.Requested)
		ns.AvgUsage = ns.AvgUsage.Add(w.AvgUsage)
		ns.Ballast = ns.Ballast.Add(w.Ballast)
		ns.Cost = ns.Cost.Add(w.Cost)

		sum.WorkloadCount++
		sum.ContainerCount += len(w.Containers)
		sum.ByCategory[w.Category]++
		sum.Requested = sum.Requested.Add(w.Requested)
		sum.Ballast = sum.Ballast.Add(w.Ballast)
		sum.Cost = sum.Cost.Add(w.Cost)
		for _, c := range w.Containers {
			// Only dimensions with a request count towards utilization.
			used := model.Resources{}
			if c.Spec.Requests.CPUMilli > 0 {
				used.CPUMilli = c.Stats.Avg.CPUMilli
			}
			if c.Spec.Requests.MemoryBytes > 0 {
				used.MemoryBytes = c.Stats.Avg.MemoryBytes
			}
			sum.AvgUsage = sum.AvgUsage.Add(used.Mul(int64(w.Replicas)))
		}
	}
	sum.Utilization = model.UtilizationOf(sum.AvgUsage, sum.Requested)
	if sum.Cost.Currency == "" {
		sum.Cost.Currency = set.Pricing.Currency
	}

	for _, ns := range namespaces {
		rep.Namespaces = append(rep.Namespaces, *ns)
	}
	slices.SortFunc(rep.Namespaces, func(a, b model.NamespaceSummary) int {
		return cmp.Or(cmp.Compare(b.Cost.MonthlySavings, a.Cost.MonthlySavings), cmp.Compare(a.Namespace, b.Namespace))
	})
	slices.SortStableFunc(rep.Workloads, func(a, b model.WorkloadAnalysis) int {
		return cmp.Or(cmp.Compare(b.Cost.MonthlySavings, a.Cost.MonthlySavings), cmp.Compare(a.Workload.Key(), b.Workload.Key()))
	})
	return rep
}

// intermittent kinds legitimately disappear between runs.
func intermittent(k model.WorkloadKind) bool {
	return k == model.KindCronJob || k == model.KindJob
}

func analyzeWorkload(views []store.SeriesView, set Settings) model.WorkloadAnalysis {
	w := model.WorkloadAnalysis{Workload: views[0].Key.Workload, Cost: model.CostEstimate{Currency: set.Pricing.Currency}}
	allDead := true
	for _, v := range views {
		w.Replicas = max(w.Replicas, v.Replicas)
		w.Active = w.Active || v.Active
	}
	for _, v := range views {
		c := analyzeContainer(v, w.Workload, set)
		w.Containers = append(w.Containers, c)
		allDead = allDead && c.Category == model.CategoryDeadWeight
	}

	// A workload is only dead weight if every container is idle. Then the
	// whole reservation can go: savings become the full current cost.
	if allDead {
		cmd := scaleDownCommand(w.Workload)
		for i := range w.Containers {
			c := &w.Containers[i]
			c.Cost = scale(set.Pricing.Estimate(c.Spec.Requests, model.Resources{}), dutyCycle(c.Stats, set.Interval))
			if c.Recommendation != nil {
				c.Recommendation.ScaleDown = cmd
			}
		}
	}

	// Biggest lever first, so the main container leads, not a sidecar.
	slices.SortStableFunc(w.Containers, func(a, b model.ContainerAnalysis) int {
		return cmp.Or(cmp.Compare(b.Cost.MonthlySavings, a.Cost.MonthlySavings), cmp.Compare(a.Key.Container, b.Key.Container))
	})

	n := int64(w.Replicas)
	best := model.CategoryInsufficientData
	for _, c := range w.Containers {
		cat := c.Category
		if cat == model.CategoryDeadWeight && !allDead {
			cat = model.CategoryHeavyBallast // an idle sidecar next to a busy app
		}
		if cat.Severity() > best.Severity() {
			best = cat
		}
		w.Requested = w.Requested.Add(c.Spec.Requests.Mul(n))
		w.AvgUsage = w.AvgUsage.Add(c.Stats.Avg.Mul(n))
		w.Ballast = w.Ballast.Add(ballastOf(c, allDead).Mul(n))
		w.Cost = w.Cost.Add(scaleN(c.Cost, n))
	}
	w.Category = best
	return w
}

// ballastOf is the reserved-but-not-needed part of one replica.
func ballastOf(c model.ContainerAnalysis, removeAll bool) model.Resources {
	if removeAll {
		return c.Spec.Requests
	}
	if c.Recommendation == nil || c.Category == model.CategoryNoRequests {
		return model.Resources{}
	}
	return c.Spec.Requests.Sub(c.Recommendation.Recommended.Requests)
}

func analyzeContainer(v store.SeriesView, w model.WorkloadRef, set Settings) model.ContainerAnalysis {
	th, st, cur := set.Thresholds, v.Stats, v.Spec
	c := model.ContainerAnalysis{
		Key:             v.Key,
		Spec:            cur,
		Stats:           st,
		AvgUtilization:  model.UtilizationOf(st.Avg, cur.Requests),
		PeakUtilization: model.UtilizationOf(st.Peak, cur.Requests),
	}
	duty := dutyCycle(st, set.Interval)

	if st.Samples < th.MinSamples {
		c.Category = model.CategoryInsufficientData
		c.Cost = scale(set.Pricing.Estimate(cur.Requests, cur.Requests), duty)
		return c
	}

	rec := recommend(st, cur, th)
	// Dimensions without a request keep "no change" for the cost estimate,
	// so adding a missing request never shows up as fake savings or costs.
	costBase := cur.Requests
	if costBase.CPUMilli == 0 {
		costBase.CPUMilli = rec.Requests.CPUMilli
	}
	if costBase.MemoryBytes == 0 {
		costBase.MemoryBytes = rec.Requests.MemoryBytes
	}

	req := cur.Requests
	under := (req.CPUMilli > 0 && st.P95.CPUMilli > req.CPUMilli) ||
		(req.MemoryBytes > 0 && st.Peak.MemoryBytes > req.MemoryBytes)
	ballast := (req.CPUMilli > 0 && float64(st.Avg.CPUMilli) < th.HeavyBallastRatio*float64(req.CPUMilli) && rec.Requests.CPUMilli < req.CPUMilli) ||
		(req.MemoryBytes > 0 && float64(st.Avg.MemoryBytes) < th.HeavyBallastRatio*float64(req.MemoryBytes) && rec.Requests.MemoryBytes < req.MemoryBytes)
	dead := st.Window >= th.DeadWeightWindow && st.Avg.CPUMilli <= th.DeadWeightCPUMilli && st.P95.CPUMilli <= th.DeadWeightCPUMilli

	switch {
	case !cur.HasRequests():
		c.Category = model.CategoryNoRequests
	case dead:
		c.Category = model.CategoryDeadWeight
	case under:
		c.Category = model.CategoryUnderProvisioned
	case ballast:
		c.Category = model.CategoryHeavyBallast
	default:
		c.Category = model.CategoryOptimal
		c.Cost = scale(set.Pricing.Estimate(cur.Requests, cur.Requests), duty)
		return c
	}

	c.Cost = scale(set.Pricing.Estimate(costBase, rec.Requests), duty)
	c.Recommendation = &model.Recommendation{
		Current:         cur,
		Recommended:     rec,
		Reason:          reason(c.Category, st, cur, rec, th),
		CurrentYAML:     resourcesYAML(cur),
		RecommendedYAML: resourcesYAML(rec),
		Patch:           patchCommand(w, v.Key.Container, v.Sidecar, rec),
	}
	return c
}

// recommend sizes requests to peak + safety margin and derives limits.
func recommend(st model.UsageStats, cur model.ResourceSpec, th model.Thresholds) model.ResourceSpec {
	f := 1 + th.SafetyMargin
	var rec model.ResourceSpec
	rec.Requests.CPUMilli = max(roundCPU(float64(st.Peak.CPUMilli)*f), th.MinCPUMilli)
	rec.Requests.MemoryBytes = max(roundMemory(float64(st.Peak.MemoryBytes)*f), th.MinMemoryBytes)

	// Memory is incompressible: limit = request avoids surprise OOM kills
	// under node pressure and makes the reservation honest.
	rec.Limits.MemoryBytes = rec.Requests.MemoryBytes
	// CPU limits are kept only where the owner chose to set one.
	if cur.Limits.CPUMilli > 0 {
		ratio := 2.0
		if cur.Requests.CPUMilli > 0 {
			ratio = float64(cur.Limits.CPUMilli) / float64(cur.Requests.CPUMilli)
		}
		rec.Limits.CPUMilli = max(roundCPU(float64(rec.Requests.CPUMilli)*ratio), rec.Requests.CPUMilli)
	}
	return rec
}

// dutyCycle is the share of the observed window in which the container ran:
// ~0.25 for a CronJob running 15 min per hour, 1 for anything always on.
func dutyCycle(st model.UsageStats, interval time.Duration) float64 {
	if st.Samples == 0 || interval <= 0 {
		return 1
	}
	expected := float64(st.Window/interval) + 1
	return math.Min(float64(st.Samples)/expected, 1)
}

func scale(c model.CostEstimate, f float64) model.CostEstimate {
	c.CurrentMonthly *= f
	c.RecommendedMonthly *= f
	c.MonthlySavings *= f
	return c
}

func scaleN(c model.CostEstimate, n int64) model.CostEstimate { return scale(c, float64(n)) }

func pct(part, whole int64) string {
	if whole <= 0 {
		return "–"
	}
	return fmt.Sprintf("%.0f%%", 100*float64(part)/float64(whole))
}

// reason explains the numbers in one or two sentences per dimension.
func reason(cat model.Category, st model.UsageStats, cur, rec model.ResourceSpec, th model.Thresholds) string {
	m := fmt.Sprintf("%.0f%%", th.SafetyMargin*100)
	var parts []string
	switch cat {
	case model.CategoryDeadWeight:
		parts = append(parts, fmt.Sprintf("CPU stayed at or below %s (avg %s, p95 %s) for %s. "+
			"Scale it down if nobody needs it, or shrink it to the minimum below.",
			FormatCPU(th.DeadWeightCPUMilli), FormatCPU(st.Avg.CPUMilli), FormatCPU(st.P95.CPUMilli), roundWindow(st.Window)))
	case model.CategoryNoRequests:
		parts = append(parts, "No requests are set, so the scheduler cannot reserve capacity and the pod is evicted first under pressure. "+
			"The values below are what it actually needs.")
	}
	parts = append(parts,
		fmt.Sprintf("CPU: peak %s + %s → request %s (avg %s, %s of the current request).",
			FormatCPU(st.Peak.CPUMilli), m, FormatCPU(rec.Requests.CPUMilli), FormatCPU(st.Avg.CPUMilli), pct(st.Avg.CPUMilli, cur.Requests.CPUMilli)),
		fmt.Sprintf("Memory: peak %s + %s → request and limit %s (avg %s, %s of the current request).",
			FormatMemory(st.Peak.MemoryBytes), m, FormatMemory(rec.Requests.MemoryBytes), FormatMemory(st.Avg.MemoryBytes), pct(st.Avg.MemoryBytes, cur.Requests.MemoryBytes)))
	if cat == model.CategoryUnderProvisioned {
		parts = append(parts, "Usage regularly exceeds the request: the pod relies on spare node capacity and is at risk of throttling or eviction.")
	}
	return strings.Join(parts, " ")
}

func roundWindow(d time.Duration) string {
	if d >= time.Hour {
		return fmt.Sprintf("%.0f h", d.Hours())
	}
	return fmt.Sprintf("%.0f min", d.Minutes())
}
