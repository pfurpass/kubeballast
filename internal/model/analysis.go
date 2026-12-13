package model

import "time"

// Category is the verdict for a container or workload.
type Category string

const (
	CategoryInsufficientData Category = "InsufficientData" // too few samples to judge
	CategoryOptimal          Category = "Optimal"
	CategoryNoRequests       Category = "NoRequests"       // BestEffort: no requests set, unschedulable to reason about
	CategoryUnderProvisioned Category = "UnderProvisioned" // peak above requests: risk, negative savings
	CategoryHeavyBallast     Category = "HeavyBallast"     // over-provisioned: usage < threshold of requests
	CategoryDeadWeight       Category = "DeadWeight"       // zombie: ~0 CPU over the whole zombie window
)

// Severity ranks categories for rolling containers up to a workload; higher
// is more urgent. Under-provisioning outranks ballast because it is a
// reliability risk, not just money.
func (c Category) Severity() int {
	switch c {
	case CategoryDeadWeight:
		return 5
	case CategoryUnderProvisioned:
		return 4
	case CategoryHeavyBallast:
		return 3
	case CategoryNoRequests:
		return 2
	case CategoryOptimal:
		return 1
	default:
		return 0
	}
}

// Thresholds configure the Ballast-Rechner.
type Thresholds struct {
	// HeavyBallastRatio: avg usage below this fraction of requests is ballast.
	HeavyBallastRatio float64 `json:"heavyBallastRatio"` // default 0.30
	// DeadWeightCPUMilli: avg and peak CPU at or below this count as "idle".
	DeadWeightCPUMilli int64 `json:"deadWeightCpuMilli"` // default 5m
	// DeadWeightWindow: how long a container must be idle to be Dead Weight.
	DeadWeightWindow time.Duration `json:"deadWeightWindow"` // default 6h
	// MinSamples: below this, the verdict is InsufficientData.
	MinSamples int `json:"minSamples"` // default 10 (= 10 min at 60s)
	// SafetyMargin is added on top of the observed peak, 0.20 = +20 %.
	SafetyMargin float64 `json:"safetyMargin"`
	// Floors keep recommendations from going absurdly low.
	MinCPUMilli    int64 `json:"minCpuMilli"`    // default 10m
	MinMemoryBytes int64 `json:"minMemoryBytes"` // default 32Mi
}

// Recommendation is the proposed resources block for one container.
type Recommendation struct {
	Current     ResourceSpec `json:"current"`
	Recommended ResourceSpec `json:"recommended"`
	// Reason explains the numbers, e.g. "peak 120m × 1.2 = 144m".
	Reason string `json:"reason"`
	// CurrentYAML / RecommendedYAML are `resources:` snippets for the diff view.
	CurrentYAML     string `json:"currentYaml"`
	RecommendedYAML string `json:"recommendedYaml"`
	// Patch is a ready-to-run `kubectl patch` command; empty when the
	// workload kind cannot be patched in place (e.g. Job).
	Patch string `json:"patch,omitempty"`
	// ScaleDown is the command that removes the whole cost (DeadWeight only).
	ScaleDown string `json:"scaleDown,omitempty"`
}

// ContainerAnalysis is the verdict for one container of a workload,
// expressed per replica.
type ContainerAnalysis struct {
	Key             ContainerKey    `json:"key"`
	Spec            ResourceSpec    `json:"spec"`
	Stats           UsageStats      `json:"stats"`
	AvgUtilization  Utilization     `json:"avgUtilization"`  // avg / requests
	PeakUtilization Utilization     `json:"peakUtilization"` // peak / requests
	Category        Category        `json:"category"`
	Recommendation  *Recommendation `json:"recommendation,omitempty"` // nil if Optimal or InsufficientData
	Cost            CostEstimate    `json:"cost"`                     // per replica
}

// WorkloadAnalysis rolls containers up to their owning workload.
type WorkloadAnalysis struct {
	Workload   WorkloadRef         `json:"workload"`
	Replicas   int                 `json:"replicas"` // replicas seen in the latest scan
	Containers []ContainerAnalysis `json:"containers"`
	Active     bool                `json:"active"`    // seen in the latest scan (CronJobs may be between runs)
	Category   Category            `json:"category"`  // most severe container category
	Requested  Resources           `json:"requested"` // requests × replicas
	AvgUsage   Resources           `json:"avgUsage"`  // avg × replicas
	Ballast    Resources           `json:"ballast"`   // (requests − recommended) × replicas
	Cost       CostEstimate        `json:"cost"`      // × replicas, used for sorting
}

// NamespaceSummary aggregates all analyzed workloads in a namespace.
type NamespaceSummary struct {
	Namespace string       `json:"namespace"`
	Workloads int          `json:"workloads"`
	Requested Resources    `json:"requested"`
	AvgUsage  Resources    `json:"avgUsage"`
	Ballast   Resources    `json:"ballast"`
	Cost      CostEstimate `json:"cost"`
}

// ClusterSummary feeds the dashboard's KPI cards.
type ClusterSummary struct {
	Requested Resources `json:"requested"`
	// AvgUsage only counts dimensions that have a request, so BestEffort
	// pods cannot push utilization above 100 %.
	AvgUsage       Resources        `json:"avgUsage"`
	Utilization    Utilization      `json:"utilization"` // AvgUsage / Requested
	Ballast        Resources        `json:"ballast"`
	Cost           CostEstimate     `json:"cost"`
	WorkloadCount  int              `json:"workloadCount"`
	ContainerCount int              `json:"containerCount"`
	ByCategory     map[Category]int `json:"byCategory"` // workloads per category
}

// Report is one complete analysis run and the API's main payload.
type Report struct {
	GeneratedAt time.Time          `json:"generatedAt"`
	LastScanAt  time.Time          `json:"lastScanAt"`
	DataWindow  time.Duration      `json:"dataWindow"` // history span the report is based on
	Mock        bool               `json:"mock"`       // generated from mock data
	ScanErrors  []string           `json:"scanErrors,omitempty"`
	Pricing     Pricing            `json:"pricing"`
	Thresholds  Thresholds         `json:"thresholds"`
	Summary     ClusterSummary     `json:"summary"`
	Namespaces  []NamespaceSummary `json:"namespaces"` // sorted by MonthlySavings desc
	Workloads   []WorkloadAnalysis `json:"workloads"`  // sorted by MonthlySavings desc
}
