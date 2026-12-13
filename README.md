# KubeBallast

KubeBallast finds the capacity your Kubernetes workloads reserve but never use.
It runs as a single small deployment with read-only access, compares real CPU and
memory usage with each container's `requests`, and tells you what to change:
right-sized `resources` blocks, a ready-to-run `kubectl` command, and what it saves
per month.

Website: https://pfurpass.github.io/kubeballast/

![KubeBallast dashboard with monthly savings, CPU and memory split into used, headroom and ballast, and a workload table sorted by savings](docs/dashboard.png)

## What it reports

Every container gets one verdict, based on up to 24 hours of samples:

| Verdict | When |
|---|---|
| **Dead weight** | Average and p95 CPU at or below 5m for at least 6 hours. Scale it down or remove it. |
| **Heavy ballast** | Average use below 30% of the request, and the recommendation is lower than the request. |
| **Under-provisioned** | p95 CPU above the CPU request, or peak memory above the memory request. |
| **No requests** | No requests set (BestEffort). Shown with the values it actually needs. |
| **Right-sized** | Everything else. |
| **Collecting data** | Fewer than 10 samples so far. |

The recommended request is the observed **peak + 20%**, rounded up to readable
values and never below 10m CPU / 32Mi memory. The memory limit is set equal to
the memory request; a CPU limit is only kept where one was already set, with the
same limit-to-request ratio.

Savings are honest about both directions: under-provisioned workloads show the
extra cost, and the headline gives the net change. CronJobs are priced by how long
they actually run.

![Workload details with usage statistics, current and recommended YAML side by side, and a kubectl patch command](docs/drawer.png)

## Quick start

### Without a cluster

```bash
make run-mock        # or: go run ./cmd/kubeballast --mock
```

Open http://localhost:8080. Mock mode serves a fabricated cluster with 24 hours of
history, covering every verdict.

### On a local kind cluster

Requires `docker`, `kind` and `kubectl`.

```bash
make kind-up         # kind cluster + metrics-server + deliberately mis-sized demo workloads
make kind-deploy     # build the image, load it into kind, apply deploy/k8s
kubectl --context kind-kubeballast -n kubeballast port-forward svc/kubeballast 8080:80
make kind-down       # delete the cluster
```

Verdicts appear after 10 minutes; dead weight needs 6 hours of history.

### On any cluster

The cluster needs [metrics-server](https://github.com/kubernetes-sigs/metrics-server).

```bash
kubectl apply -k deploy/k8s
```

Or run it locally against your current kubeconfig context:

```bash
go run ./cmd/kubeballast
```

## Configuration

Environment variables override defaults; flags override both.

| Variable | Flag | Default | Meaning |
|---|---|---|---|
| `KUBEBALLAST_LISTEN_ADDR` | `--listen` | `:8080` | HTTP address |
| `KUBECONFIG` | `--kubeconfig` | in-cluster, then `~/.kube/config` | Cluster access |
| `KUBEBALLAST_MOCK` | `--mock` | `false` | Serve mock data |
| `KUBEBALLAST_SCRAPE_INTERVAL` | `--scrape-interval` | `60s` | Time between scans |
| `KUBEBALLAST_RETENTION` | `--retention` | `24h` | History kept in memory |
| `KUBEBALLAST_EXCLUDE_NAMESPACES` | `--exclude-namespaces` | `kube-system` | Comma-separated |
| `KUBEBALLAST_PRICE_CPU_HOUR` | | `0.0316` | Price per vCPU-hour |
| `KUBEBALLAST_PRICE_MEMORY_GIB_HOUR` | | `0.0042` | Price per GiB-hour |
| `KUBEBALLAST_CURRENCY` | | `USD` | Display only |
| `KUBEBALLAST_HEAVY_BALLAST_RATIO` | | `0.30` | Heavy-ballast threshold |
| `KUBEBALLAST_DEAD_WEIGHT_CPU_MILLI` | | `5` | Idle CPU threshold in millicores |
| `KUBEBALLAST_DEAD_WEIGHT_WINDOW` | | `6h` | How long a container must be idle |
| `KUBEBALLAST_SAFETY_MARGIN` | | `0.20` | Margin on top of the peak |

The default prices are rough on-demand list prices. Set your provider's rates for
meaningful numbers.

## API

All endpoints return JSON.

| Endpoint | Returns |
|---|---|
| `GET /api/v1/report` | Full analysis: summary, namespaces, workloads |
| `GET /api/v1/summary` | Cluster totals |
| `GET /api/v1/namespaces` | Totals per namespace, sorted by savings |
| `GET /api/v1/workloads?namespace=&category=&q=` | Workloads, sorted by savings |
| `GET /api/v1/workloads/{namespace}/{kind}/{name}` | One workload with recommendations |
| `GET /api/v1/scan` | Last scan time, duration and errors |
| `GET /api/v1/series` | Raw statistics per container |
| `GET /api/v1/series/history?key=ns/Kind/name/container` | Samples of one container |
| `GET /healthz`, `GET /readyz` | Probes; ready after the first scan |

## Security

KubeBallast only reads. Its ClusterRole allows `get`, `list` and `watch` on
`pods`, `nodes` and their `metrics.k8s.io` counterparts, nothing else. It never
applies a recommendation itself.

The pod runs as non-root (UID 65532) on a distroless image with a read-only root
filesystem, no capabilities and the `RuntimeDefault` seccomp profile, in a
namespace that enforces the `restricted` Pod Security Standard.

## How it works

```
metrics.k8s.io + pods ──► collector ──► store (ring buffer per container) ──► analyzer ──► REST API
        every 60s         (or mock)       1440 samples = 24h                              └─► dashboard
```

- History is kept per workload container (`namespace/Kind/name/container`), so it
  survives restarts and rollouts. Pods are mapped to their Deployment, StatefulSet,
  DaemonSet or CronJob from their owner references alone.
- Everything lives in memory: no database, one binary, one replica. History starts
  again after a restart.
- metrics-server reports usage averaged over roughly 15–30 seconds, once per scan.
  Short spikes between scans are not seen; the safety margin is there to cover them.

## Development

```bash
make test            # go test ./...
make vet
make build           # bin/kubeballast
make docker-build    # ghcr.io/pfurpass/kubeballast:dev
```

```
cmd/kubeballast/     entry point
internal/config/     defaults, environment variables, flags
internal/model/      domain types, free of Kubernetes dependencies
internal/collector/  Kubernetes and mock sources, scan loop
internal/store/      in-memory ring buffers and statistics
internal/analyzer/   verdicts, recommendations, YAML, costs
internal/api/        JSON API
internal/web/        dashboard (html/template, HTMX, Tailwind), embedded in the binary
deploy/k8s/          namespace, RBAC, deployment, service (kustomize)
hack/                kind setup and demo workloads
```

The dashboard needs no internet access: HTMX, Tailwind and the fonts are embedded
in the binary (`internal/web/static/vendor/`, licenses in `LICENSES.md` there), and
a Content-Security-Policy allows only same-origin resources.

## License

Apache License 2.0, see [LICENSE](LICENSE).
