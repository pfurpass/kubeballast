// Package model holds KubeBallast's core domain types.
//
// The package deliberately has no dependency on k8s.io/* so that the analyzer,
// the store, the API and the mock collector can all be built and tested
// without a cluster. The collector converts resource.Quantity values into
// these plain integer units at the boundary.
package model

// Resources is a CPU/memory pair in canonical integer units.
// A zero value means "not set" when used inside a ResourceSpec.
type Resources struct {
	CPUMilli    int64 `json:"cpuMilli"`    // millicores (1000 = 1 vCPU)
	MemoryBytes int64 `json:"memoryBytes"` // bytes
}

// Add returns r + o.
func (r Resources) Add(o Resources) Resources {
	return Resources{CPUMilli: r.CPUMilli + o.CPUMilli, MemoryBytes: r.MemoryBytes + o.MemoryBytes}
}

// Sub returns r - o, clamped at zero per dimension.
func (r Resources) Sub(o Resources) Resources {
	return Resources{CPUMilli: max(r.CPUMilli-o.CPUMilli, 0), MemoryBytes: max(r.MemoryBytes-o.MemoryBytes, 0)}
}

// Mul scales both dimensions by n (e.g. replica count).
func (r Resources) Mul(n int64) Resources {
	return Resources{CPUMilli: r.CPUMilli * n, MemoryBytes: r.MemoryBytes * n}
}

// Max returns the per-dimension maximum of r and o.
func (r Resources) Max(o Resources) Resources {
	return Resources{CPUMilli: max(r.CPUMilli, o.CPUMilli), MemoryBytes: max(r.MemoryBytes, o.MemoryBytes)}
}

// Utilization is usage relative to a reference (usually requests), as a
// fraction (0.25 = 25 %). A dimension is nil when the reference is unset,
// because "no request" is not the same as "0 % used".
type Utilization struct {
	CPU    *float64 `json:"cpu,omitempty"`
	Memory *float64 `json:"memory,omitempty"`
}

// UtilizationOf computes usage / ref per dimension.
func UtilizationOf(usage, ref Resources) Utilization {
	var u Utilization
	if ref.CPUMilli > 0 {
		v := float64(usage.CPUMilli) / float64(ref.CPUMilli)
		u.CPU = &v
	}
	if ref.MemoryBytes > 0 {
		v := float64(usage.MemoryBytes) / float64(ref.MemoryBytes)
		u.Memory = &v
	}
	return u
}

// ResourceSpec mirrors a container's `resources` block.
type ResourceSpec struct {
	Requests Resources `json:"requests"`
	Limits   Resources `json:"limits"`
}

// HasRequests reports whether at least one request is set.
func (s ResourceSpec) HasRequests() bool {
	return s.Requests.CPUMilli > 0 || s.Requests.MemoryBytes > 0
}
