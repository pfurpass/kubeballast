package collector

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/pfurpass/kubeballast/internal/model"
)

// RESTConfig returns the in-cluster config, or the given kubeconfig, or the
// default kubeconfig loading rules (~/.kube/config, $KUBECONFIG) for local
// development, in that order of preference.
func RESTConfig(kubeconfig string) (*rest.Config, error) {
	var (
		cfg *rest.Config
		err error
	)
	switch {
	case kubeconfig != "":
		cfg, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
	default:
		cfg, err = rest.InClusterConfig()
		if err == rest.ErrNotInCluster {
			rules := clientcmd.NewDefaultClientConfigLoadingRules()
			cfg, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, nil).ClientConfig()
		}
	}
	if err != nil {
		return nil, fmt.Errorf("kubernetes client config: %w", err)
	}
	cfg.UserAgent = "kubeballast"
	// Two list calls per minute; keep the client polite.
	cfg.QPS, cfg.Burst = 5, 10
	return cfg, nil
}

// KubeSource scans a live cluster via the core API and metrics.k8s.io.
type KubeSource struct {
	core    kubernetes.Interface
	metrics metricsclient.Interface
	now     func() time.Time
}

// NewKubeSource builds clients from a REST config.
func NewKubeSource(cfg *rest.Config) (*KubeSource, error) {
	core, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	mc, err := metricsclient.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return newKubeSource(core, mc), nil
}

func newKubeSource(core kubernetes.Interface, mc metricsclient.Interface) *KubeSource {
	return &KubeSource{core: core, metrics: mc, now: time.Now}
}

type podKey struct{ ns, name string }

// Scan lists running pods and their current usage. A failing pods list is
// fatal for this scan; a failing metrics API is not: specs are still
// recorded (HasUsage=false) and the error is reported in ScanResult.Errors.
func (k *KubeSource) Scan(ctx context.Context) (model.ScanResult, error) {
	start := k.now()
	res := model.ScanResult{StartedAt: start}

	// ResourceVersion "0" lets the API server answer from its watch cache.
	pods, err := k.core.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector:   "status.phase=Running",
		ResourceVersion: "0",
	})
	if err != nil {
		return res, fmt.Errorf("list pods: %w", err)
	}

	usage := map[podKey]map[string]model.Resources{}
	pm, err := k.metrics.MetricsV1beta1().PodMetricses(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		res.Errors = append(res.Errors, fmt.Sprintf("metrics.k8s.io unavailable (is metrics-server installed?): %v", err))
	} else {
		for _, m := range pm.Items {
			byContainer := make(map[string]model.Resources, len(m.Containers))
			for _, c := range m.Containers {
				byContainer[c.Name] = toResources(c.Usage)
			}
			usage[podKey{m.Namespace, m.Name}] = byContainer
		}
	}

	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.Status.Phase != corev1.PodRunning { // fake clients ignore field selectors
			continue
		}
		workload := resolveWorkload(pod)
		podUsage := usage[podKey{pod.Namespace, pod.Name}]
		for _, tc := range trackedContainers(pod) {
			c := tc.Container
			u, ok := podUsage[c.Name]
			res.Containers = append(res.Containers, model.ContainerSnapshot{
				Key:       model.ContainerKey{Workload: workload, Container: c.Name},
				Pod:       pod.Name,
				Sidecar:   tc.sidecar,
				Node:      pod.Spec.NodeName,
				Spec:      toSpec(c.Resources),
				Usage:     u,
				HasUsage:  ok,
				Timestamp: start,
			})
		}
	}

	res.Duration = k.now().Sub(start)
	return res, nil
}

// trackedContainers returns the long-running containers of a pod: regular
// containers plus native sidecars (init containers with restartPolicy
// Always). Classic init containers have finished and consume nothing.
func trackedContainers(pod *corev1.Pod) []trackedContainer {
	out := make([]trackedContainer, 0, len(pod.Spec.Containers)+len(pod.Spec.InitContainers))
	for _, c := range pod.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			out = append(out, trackedContainer{c, true})
		}
	}
	for _, c := range pod.Spec.Containers {
		out = append(out, trackedContainer{c, false})
	}
	return out
}

type trackedContainer struct {
	corev1.Container
	sidecar bool
}

func toResources(rl corev1.ResourceList) model.Resources {
	var r model.Resources
	if q, ok := rl[corev1.ResourceCPU]; ok {
		r.CPUMilli = q.MilliValue()
	}
	if q, ok := rl[corev1.ResourceMemory]; ok {
		r.MemoryBytes = q.Value()
	}
	return r
}

func toSpec(rr corev1.ResourceRequirements) model.ResourceSpec {
	return model.ResourceSpec{Requests: toResources(rr.Requests), Limits: toResources(rr.Limits)}
}
