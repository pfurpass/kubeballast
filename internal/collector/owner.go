package collector

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pfurpass/kubeballast/internal/model"
)

// resolveWorkload maps a pod to its top-level workload using only data on
// the pod itself, so the ClusterRole needs no access to replicasets or jobs:
//
//   - ReplicaSet "web-7d9f8b6c5" with label pod-template-hash=7d9f8b6c5
//     -> Deployment "web" (Deployments always name RS "<name>-<hash>")
//   - Job "backup-29412345" (numeric suffix = scheduled minute)
//     -> CronJob "backup"
//   - StatefulSet / DaemonSet -> as is
//   - no controller -> standalone Pod
func resolveWorkload(pod *corev1.Pod) model.WorkloadRef {
	ref := model.WorkloadRef{Namespace: pod.Namespace, Kind: model.KindPod, Name: pod.Name}
	owner := metav1.GetControllerOf(pod)
	if owner == nil {
		return ref
	}

	switch owner.Kind {
	case "ReplicaSet":
		if hash := pod.Labels["pod-template-hash"]; hash != "" {
			if name, ok := strings.CutSuffix(owner.Name, "-"+hash); ok && name != "" {
				ref.Kind, ref.Name = model.KindDeployment, name
				return ref
			}
		}
		ref.Kind, ref.Name = model.KindReplicaSet, owner.Name
	case "Job":
		if name, ok := cronJobName(owner.Name); ok {
			ref.Kind, ref.Name = model.KindCronJob, name
			return ref
		}
		ref.Kind, ref.Name = model.KindJob, owner.Name
	case "StatefulSet":
		ref.Kind, ref.Name = model.KindStatefulSet, owner.Name
	case "DaemonSet":
		ref.Kind, ref.Name = model.KindDaemonSet, owner.Name
	case "Node":
		// Static/mirror pods: one per node, treat as standalone pods.
	default:
		// Operators and other controllers (e.g. Rollout, Workflow): keep
		// their kind so they still group per workload.
		ref.Kind, ref.Name = model.WorkloadKind(owner.Kind), owner.Name
	}
	return ref
}

// cronJobName recognises "<cronjob>-<scheduled unix minutes>". The suffix has
// had 8 digits since 1989 and will until 2160, which rules out most hand-made
// job names like "migrate-2".
func cronJobName(job string) (string, bool) {
	i := strings.LastIndexByte(job, '-')
	if i <= 0 {
		return "", false
	}
	suffix := job[i+1:]
	if len(suffix) < 8 {
		return "", false
	}
	for _, c := range suffix {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return job[:i], true
}
