#!/usr/bin/env bash
# Local KubeBallast playground on kind: cluster + metrics-server + demo workloads.
#
#   hack/kind-setup.sh up       create cluster, install metrics-server, deploy demo pods (default)
#   hack/kind-setup.sh demo     (re)apply only the demo workloads
#   hack/kind-setup.sh deploy   build the image, load it into kind, apply deploy/k8s
#   hack/kind-setup.sh down     delete the cluster
#
# Env: CLUSTER_NAME (kubeballast), METRICS_SERVER_VERSION (latest, e.g. v0.8.0),
#      KIND_NODE_IMAGE (kind's default), IMAGE (ghcr.io/pfurpass/kubeballast:dev)
set -euo pipefail

CLUSTER_NAME="${CLUSTER_NAME:-kubeballast}"
METRICS_SERVER_VERSION="${METRICS_SERVER_VERSION:-latest}"
KIND_NODE_IMAGE="${KIND_NODE_IMAGE:-}"
IMAGE="${IMAGE:-ghcr.io/pfurpass/kubeballast:dev}"
CONTEXT="kind-${CLUSTER_NAME}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }
# Always pin the context so we never touch whatever cluster is current.
k()    { kubectl --context "${CONTEXT}" "$@"; }

require() {
  local missing=()
  for bin in "$@"; do command -v "$bin" >/dev/null 2>&1 || missing+=("$bin"); done
  if ((${#missing[@]})); then
    die "missing tools: ${missing[*]} (install: https://kind.sigs.k8s.io/docs/user/quick-start/#installation, https://kubernetes.io/docs/tasks/tools/)"
  fi
  docker info >/dev/null 2>&1 || die "docker daemon not reachable"
}

# Feed grep via <<< rather than a pipe: with pipefail, `grep -q` closing the
# pipe early can make the pipeline fail even when the line was found.
cluster_exists() { grep -qx "${CLUSTER_NAME}" <<<"$(kind get clusters 2>/dev/null)"; }

create_cluster() {
  if cluster_exists; then
    log "kind cluster '${CLUSTER_NAME}' already exists, reusing it"
    return
  fi
  log "creating kind cluster '${CLUSTER_NAME}' (1 control-plane, 1 worker)"
  local args=(create cluster --name "${CLUSTER_NAME}" --wait 120s --config -)
  [[ -n "${KIND_NODE_IMAGE}" ]] && args+=(--image "${KIND_NODE_IMAGE}")
  kind "${args[@]}" <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
  - role: worker
EOF
}

install_metrics_server() {
  local url
  if [[ "${METRICS_SERVER_VERSION}" == "latest" ]]; then
    url="https://github.com/kubernetes-sigs/metrics-server/releases/latest/download/components.yaml"
  else
    url="https://github.com/kubernetes-sigs/metrics-server/releases/download/${METRICS_SERVER_VERSION}/components.yaml"
  fi
  log "installing metrics-server (${METRICS_SERVER_VERSION})"
  k apply -f "${url}"

  # kind's kubelets use self-signed serving certs.
  local args
  args="$(k -n kube-system get deploy metrics-server -o jsonpath='{.spec.template.spec.containers[0].args}')"
  if ! grep -q -- '--kubelet-insecure-tls' <<<"${args}"; then
    k -n kube-system patch deploy metrics-server --type=json \
      -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--kubelet-insecure-tls"}]'
  fi
  k -n kube-system rollout status deploy/metrics-server --timeout=180s

  log "waiting for metrics.k8s.io to serve data"
  for _ in $(seq 1 36); do
    if k top nodes >/dev/null 2>&1; then
      k top nodes
      return
    fi
    sleep 5
  done
  die "metrics API did not become ready within 3 minutes (check: kubectl --context ${CONTEXT} -n kube-system logs deploy/metrics-server)"
}

apply_demo() {
  log "applying demo workloads (namespaces demo-shop, demo-batch)"
  k apply -f "${ROOT}/hack/demo/demo-workloads.yaml"
  k -n demo-shop rollout status deploy/frontend --timeout=180s
  k -n demo-shop rollout status deploy/legacy-api --timeout=180s
  k -n demo-shop rollout status statefulset/session-cache --timeout=180s
  k -n demo-batch rollout status deploy/report-cruncher --timeout=180s
  k -n demo-batch rollout status deploy/besteffort-worker --timeout=180s
  k -n demo-batch wait --for=condition=Ready pod/debug-toolbox --timeout=180s
}

deploy_kubeballast() {
  cluster_exists || die "cluster '${CLUSTER_NAME}' not found, run '$0 up' first"
  log "building ${IMAGE}"
  docker build -t "${IMAGE}" "${ROOT}"
  log "loading image into kind"
  kind load docker-image "${IMAGE}" --name "${CLUSTER_NAME}"
  k apply -k "${ROOT}/deploy/k8s"
  # Pick up a rebuilt image with the same tag.
  k -n kubeballast rollout restart deploy/kubeballast
  k -n kubeballast rollout status deploy/kubeballast --timeout=120s
  log "open the dashboard: kubectl --context ${CONTEXT} -n kubeballast port-forward svc/kubeballast 8080:80"
}

cmd="${1:-up}"
case "${cmd}" in
  up)
    require kind kubectl docker
    create_cluster
    install_metrics_server
    apply_demo
    log "done. Metrics need ~1 min to appear for new pods:"
    echo "    kubectl --context ${CONTEXT} top pods -n demo-shop"
    echo "    kubectl --context ${CONTEXT} top pods -n demo-batch"
    ;;
  demo)
    require kubectl docker
    apply_demo
    ;;
  deploy)
    require kind kubectl docker
    deploy_kubeballast
    ;;
  down)
    require kind docker
    if cluster_exists; then
      log "deleting kind cluster '${CLUSTER_NAME}'"
      kind delete cluster --name "${CLUSTER_NAME}"
    else
      log "cluster '${CLUSTER_NAME}' does not exist"
    fi
    ;;
  *)
    die "unknown command '${cmd}' (use: up | demo | deploy | down)"
    ;;
esac
