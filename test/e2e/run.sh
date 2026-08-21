#!/usr/bin/env bash

set -euo pipefail

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
cluster_name=${KIND_CLUSTER:-memcached-operator-test-e2e}
artifact_dir=${E2E_ARTIFACT_DIR:-${repo_root}/artifacts/e2e}
ginkgo_bin=${GINKGO_BIN:-${repo_root}/bin/ginkgo}
keep_cluster=${E2E_KEEP_CLUSTER:-false}
node_image=${KIND_NODE_IMAGE:-}
operand_image=${E2E_MEMCACHED_IMAGE:-memcached:1.6.38-alpine}
operand_load_image=memcached-operator-e2e-operand:local
operand_runtime_image=${E2E_MEMCACHED_RUNTIME_IMAGE:-docker.io/library/memcached:1.6.38-alpine}

mkdir -p "${artifact_dir}"
run_dir=$(mktemp -d "${TMPDIR:-/tmp}/memcached-operator-e2e.XXXXXX")
kubeconfig=${run_dir}/kubeconfig
cluster_created=false

cleanup() {
  status=$?
  trap - EXIT INT TERM
  set +e

  if [[ "${cluster_created}" == "true" && ${status} -ne 0 ]]; then
    echo "E2E failed; exporting Kind logs to ${artifact_dir}/kind"
    kind export logs "${artifact_dir}/kind" --name "${cluster_name}"
  fi

  if [[ "${cluster_created}" == "true" && "${keep_cluster}" != "true" ]]; then
    kind delete cluster --name "${cluster_name}" --kubeconfig "${kubeconfig}"
  fi

  if [[ "${keep_cluster}" == "true" ]]; then
    echo "Kind cluster retained. Use KUBECONFIG=${kubeconfig} to inspect it."
  else
    rm -r -- "${run_dir}"
  fi

  exit "${status}"
}
trap cleanup EXIT INT TERM

if [[ ! -x "${ginkgo_bin}" ]]; then
  echo "Ginkgo CLI not found at ${ginkgo_bin}; run 'make ginkgo' first." >&2
  exit 1
fi

while IFS= read -r existing_cluster; do
  if [[ "${existing_cluster}" == "${cluster_name}" ]]; then
    echo "Refusing to reuse existing Kind cluster '${cluster_name}'. Choose another KIND_CLUSTER." >&2
    exit 1
  fi
done < <(kind get clusters)

kind_args=(create cluster --name "${cluster_name}" --kubeconfig "${kubeconfig}" --wait 120s)
if [[ -n "${node_image}" ]]; then
  kind_args+=(--image "${node_image}")
fi

kind "${kind_args[@]}"
cluster_created=true
export KUBECONFIG="${kubeconfig}"
export KIND_CLUSTER="${cluster_name}"

cd "${repo_root}"

echo "Preparing operand image ${operand_image} for the Kind nodes"
mapfile -t kind_nodes < <(kind get nodes --name "${cluster_name}")
if [[ ${#kind_nodes[@]} -eq 0 ]]; then
  echo "Kind cluster '${cluster_name}' has no nodes." >&2
  exit 1
fi
kind_arch=$(docker version --format '{{.Server.Arch}}')
kind_platform=${E2E_KIND_PLATFORM:-linux/${kind_arch}}
if ! docker image inspect "${operand_image}" >/dev/null 2>&1; then
  docker pull "${operand_image}"
fi
docker build \
  --network=host \
  --platform="${kind_platform}" \
  --build-arg "MEMCACHED_IMAGE=${operand_image}" \
  --tag "${operand_load_image}" \
  --file test/e2e/memcached.Dockerfile \
  .
kind load docker-image "${operand_load_image}" --name "${cluster_name}"
for kind_node in "${kind_nodes[@]}"; do
  docker exec "${kind_node}" ctr --namespace=k8s.io images tag \
    "docker.io/library/${operand_load_image}" "${operand_runtime_image}"
done

ginkgo_args=(
  -v
  --trace
  --randomize-all
  --keep-going
  --timeout=20m
  --poll-progress-after=90s
  --poll-progress-interval=30s
  --junit-report=junit.xml
  --json-report=report.json
  --output-dir="${artifact_dir}"
)
if [[ -n "${E2E_LABEL_FILTER:-}" ]]; then
  ginkgo_args+=(--label-filter="${E2E_LABEL_FILTER}")
fi

"${ginkgo_bin}" "${ginkgo_args[@]}" ./test/e2e
