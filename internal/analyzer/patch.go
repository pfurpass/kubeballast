package analyzer

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pfurpass/kubeballast/internal/model"
)

// resourcesYAML renders a `resources:` block. Unset values are omitted.
func resourcesYAML(s model.ResourceSpec) string {
	var b strings.Builder
	b.WriteString("resources:")
	section := func(name string, r model.Resources) {
		if r.CPUMilli == 0 && r.MemoryBytes == 0 {
			return
		}
		fmt.Fprintf(&b, "\n  %s:", name)
		if r.CPUMilli > 0 {
			fmt.Fprintf(&b, "\n    cpu: %s", FormatCPU(r.CPUMilli))
		}
		if r.MemoryBytes > 0 {
			fmt.Fprintf(&b, "\n    memory: %s", FormatMemory(r.MemoryBytes))
		}
	}
	section("requests", s.Requests)
	section("limits", s.Limits)
	if b.Len() == len("resources:") {
		return "resources: {}"
	}
	return b.String()
}

func resourceMap(r model.Resources) map[string]string {
	m := map[string]string{}
	if r.CPUMilli > 0 {
		m["cpu"] = FormatCPU(r.CPUMilli)
	}
	if r.MemoryBytes > 0 {
		m["memory"] = FormatMemory(r.MemoryBytes)
	}
	return m
}

// patchCommand builds a strategic-merge `kubectl patch` for one container.
// Containers are merged by name, so other containers stay untouched. Kinds
// whose pod template is immutable or unknown (Job, operator CRDs) get none.
func patchCommand(w model.WorkloadRef, container string, sidecar bool, rec model.ResourceSpec) string {
	resources := map[string]any{}
	if m := resourceMap(rec.Requests); len(m) > 0 {
		resources["requests"] = m
	}
	if m := resourceMap(rec.Limits); len(m) > 0 {
		resources["limits"] = m
	}
	listName := "containers"
	if sidecar {
		listName = "initContainers"
	}
	podSpec := map[string]any{listName: []any{map[string]any{"name": container, "resources": resources}}}
	template := map[string]any{"template": map[string]any{"spec": podSpec}}

	var (
		body  any
		kind  string
		extra string
	)
	switch w.Kind {
	case model.KindDeployment, model.KindStatefulSet, model.KindDaemonSet, model.KindReplicaSet:
		body, kind = map[string]any{"spec": template}, strings.ToLower(string(w.Kind))
	case model.KindCronJob:
		body, kind = map[string]any{"spec": map[string]any{"jobTemplate": map[string]any{"spec": template}}}, "cronjob"
	case model.KindPod:
		// In-place pod resize (Kubernetes >= 1.33).
		body, kind, extra = map[string]any{"spec": podSpec}, "pod", " --subresource resize"
	default:
		return ""
	}
	js, _ := json.Marshal(body) // maps of strings cannot fail
	return fmt.Sprintf("kubectl -n %s patch %s %s%s --type strategic -p '%s'", w.Namespace, kind, w.Name, extra, js)
}

// scaleDownCommand removes a dead workload's whole reservation.
func scaleDownCommand(w model.WorkloadRef) string {
	switch w.Kind {
	case model.KindDeployment, model.KindStatefulSet, model.KindReplicaSet:
		return fmt.Sprintf("kubectl -n %s scale %s %s --replicas=0", w.Namespace, strings.ToLower(string(w.Kind)), w.Name)
	case model.KindCronJob:
		return fmt.Sprintf(`kubectl -n %s patch cronjob %s -p '{"spec":{"suspend":true}}'`, w.Namespace, w.Name)
	case model.KindDaemonSet, model.KindJob, model.KindPod:
		return fmt.Sprintf("kubectl -n %s delete %s %s", w.Namespace, strings.ToLower(string(w.Kind)), w.Name)
	default:
		return ""
	}
}
