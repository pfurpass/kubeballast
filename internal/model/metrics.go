package model

import "time"

// WorkloadKind is the top-level controller that owns a pod.
type WorkloadKind string

const (
	KindDeployment  WorkloadKind = "Deployment"
	KindStatefulSet WorkloadKind = "StatefulSet"
	KindDaemonSet   WorkloadKind = "DaemonSet"
	KindReplicaSet  WorkloadKind = "ReplicaSet" // bare ReplicaSet without a Deployment
	KindJob         WorkloadKind = "Job"
	KindCronJob     WorkloadKind = "CronJob"
	KindPod         WorkloadKind = "Pod" // standalone pod without an owner
)

// WorkloadRef identifies a workload. Pods are grouped by it so that a
// recommendation targets the Deployment, not an ephemeral pod name.
type WorkloadRef struct {
	Namespace string       `json:"namespace"`
	Kind      WorkloadKind `json:"kind"`
	Name      string       `json:"name"`
}

// Key is a stable map key, e.g. "shop/Deployment/frontend".
func (w WorkloadRef) Key() string { return w.Namespace + "/" + string(w.Kind) + "/" + w.Name }

// ContainerKey identifies a container within a workload, independent of the
// pod name. It is the key of the history ring buffer, so history survives
// pod restarts and rollouts.
type ContainerKey struct {
	Workload  WorkloadRef `json:"workload"`
	Container string      `json:"container"`
}

// Key is a stable map key, e.g. "shop/Deployment/frontend/nginx".
func (c ContainerKey) Key() string { return c.Workload.Key() + "/" + c.Container }

// ContainerSnapshot is one container observed in one scan: its spec from the
// pod and its live usage from metrics.k8s.io.
type ContainerSnapshot struct {
	Key ContainerKey `json:"key"`
	Pod string       `json:"pod"`
	// Sidecar marks a native sidecar (init container with restartPolicy
	// Always); patches must target spec.initContainers for it.
	Sidecar   bool         `json:"sidecar,omitempty"`
	Node      string       `json:"node"`
	Spec      ResourceSpec `json:"spec"`
	Usage     Resources    `json:"usage"`
	HasUsage  bool         `json:"hasUsage"` // false if metrics-server had no data yet (new pod)
	Timestamp time.Time    `json:"timestamp"`
}

// ScanResult is the output of one collector cycle (every ScrapeInterval).
type ScanResult struct {
	StartedAt  time.Time           `json:"startedAt"`
	Duration   time.Duration       `json:"duration"`
	Containers []ContainerSnapshot `json:"containers"`
	Errors     []string            `json:"errors,omitempty"` // non-fatal, e.g. metrics API unavailable
}

// Sample is one point in a container's history. Usage is summed over all
// replicas' containers of the same name in that scan, and Replicas records how
// many contributed, so per-replica values can be derived.
type Sample struct {
	Timestamp time.Time `json:"timestamp"`
	Usage     Resources `json:"usage"`     // sum over replicas
	PerPodMax Resources `json:"perPodMax"` // hottest single replica
	Replicas  int       `json:"replicas"`
}

// UsageStats aggregates the history window of one container (per replica).
type UsageStats struct {
	Samples   int           `json:"samples"`
	Window    time.Duration `json:"window"` // LastSeen - FirstSeen
	FirstSeen time.Time     `json:"firstSeen"`
	LastSeen  time.Time     `json:"lastSeen"`
	Avg       Resources     `json:"avg"`  // mean per replica
	P95       Resources     `json:"p95"`  // 95th percentile of the hottest replica per sample
	Peak      Resources     `json:"peak"` // max of any single replica
}
