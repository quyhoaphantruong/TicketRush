#!/usr/bin/env bash
# Starts all of TicketRush on a local k3d cluster: http://localhost:8088
#
#   deploy/k8s/up.sh           create or update everything; safe to run again
#   deploy/k8s/up.sh --build   rebuild our images first (after a code change)
#
# Needs docker, k3d and kubectl. FAKE payments, throwaway passwords: local use only.
set -euo pipefail
cd "$(dirname "$0")/../.."

CLUSTER=ticketrush
CNPG_VERSION=1.31.0
SERVICES=(catalog inventory booking user notification gateway)
THIRD_PARTY=(postgres:16-alpine redis:7-alpine migrate/migrate:v4.18.1 axllent/mailpit:v1.21.0
  docker.redpanda.com/redpandadata/redpanda:v24.2.7
  "ghcr.io/cloudnative-pg/cloudnative-pg:$CNPG_VERSION" ghcr.io/cloudnative-pg/postgresql:16-minimal-trixie)
OVERLAY=deploy/k8s/overlays/local

BUILD=false
case "${1:-}" in
  "") ;;
  --build) BUILD=true ;;
  *) echo "usage: $0 [--build]" >&2; exit 2 ;;
esac

for tool in docker k3d kubectl; do
  command -v "$tool" >/dev/null || { echo "$tool is not installed" >&2; exit 1; }
done

step() { printf '\n==> %s\n' "$*"; }
# Always name the cluster, so this can never touch another one (AWS, later).
kc() { kubectl --context "k3d-$CLUSTER" "$@"; }
k() { kc --namespace ticketrush "$@"; }

# Runs Jobs from a kustomize folder and waits for them. A Job can't be edited, so the old
# ones go first; running them again is safe.
run_jobs() {
  local dir=$1; shift
  k delete job "$@" --ignore-not-found >/dev/null
  k apply -k "$dir"
  wait_jobs "$@"
}
wait_jobs() {
  local job
  for job in "$@"; do
    if ! k wait --for=condition=Complete --timeout=180s "job/$job"; then
      echo "job $job did not finish. Its log:" >&2
      k logs "job/$job" --tail=20 >&2 || true
      exit 1
    fi
  done
}

step "Images"
build() { # name, then docker build arguments
  local image=ticketrush/$1:dev; shift
  if $BUILD || ! docker image inspect "$image" >/dev/null 2>&1; then
    docker build -t "$image" "$@"
  fi
}
build catalog services/catalog
for s in "${SERVICES[@]:1}"; do build "$s" -f "services/$s/Dockerfile" .; done
build web -f web/Dockerfile.prod --build-arg VITE_DEV_FAKE_PAYMENTS=true web
for image in "${THIRD_PARTY[@]}"; do
  docker image inspect "$image" >/dev/null 2>&1 || docker pull "$image"
done

step "Cluster"
EXISTED=false
if k3d cluster get "$CLUSTER" >/dev/null 2>&1; then
  EXISTED=true
  k3d cluster start "$CLUSTER" # does nothing if it is already running
else
  k3d cluster create "$CLUSTER" --agents 2 -p "8088:80@loadbalancer"
fi
OURS=(web "${SERVICES[@]}")
OURS=("${OURS[@]/#/ticketrush/}")
OURS=("${OURS[@]/%/:dev}")
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
# Public images list several platforms but Docker keeps only ours, and importing one with
# parts missing fails. So export just this platform.
docker save --platform "linux/$(docker version -f '{{.Server.Arch}}')" -o "$TMP/images.tar" \
  "${THIRD_PARTY[@]}" "${OURS[@]}"
k3d image import -c "$CLUSTER" "$TMP/images.tar"
rm "$TMP/images.tar"
# k3d reports success even when an import failed, so look for ours on a node. (The others
# are public: a node can still download them.)
for image in "${OURS[@]}"; do
  docker exec "k3d-$CLUSTER-agent-0" crictl inspecti -q "docker.io/$image" >/dev/null 2>&1 \
    || { echo "$image did not reach the cluster" >&2; exit 1; }
done

step "Settings and secrets"
RESTART=$BUILD # same :dev tag, new image: pods must be replaced to use it
# Pods read settings only when they start, so a change needs a restart too. (kubectl's
# "configured" is no use here: it also says that when nothing changed.)
settings_version() {
  k get configmap/platform secret/databases --ignore-not-found \
    -o jsonpath='{.items[*].metadata.resourceVersion}' 2>/dev/null || true
}
before=$(settings_version)
k apply -k "$OVERLAY/config"
[ "$before" = "$(settings_version)" ] || RESTART=true
# The JWT signing key: made once per cluster, never written to the repo.
if ! k get secret user-signing-key >/dev/null 2>&1; then
  keys=$TMP/keys
  mkdir "$keys"
  docker run --rm --network none --user "$(id -u):$(id -g)" -v "$keys:/keys" \
    ticketrush/user:dev keygen -out /keys/jwt-ed25519.pem
  k create secret generic user-signing-key --from-file="$keys/jwt-ed25519.pem"
  rm -r "$keys"
fi

step "Postgres operator (CloudNativePG $CNPG_VERSION)"
kc apply --server-side -f \
  "https://github.com/cloudnative-pg/cloudnative-pg/releases/download/v$CNPG_VERSION/cnpg-$CNPG_VERSION.yaml" >/dev/null
kc -n cnpg-system rollout status deployment/cnpg-controller-manager --timeout=300s

step "Data stores (the first time, Postgres takes a minute or two)"
k delete job redpanda-topics --ignore-not-found >/dev/null
# The operator checks our Postgres objects through a webhook that may need a few more seconds.
for try in 1 2 3 4 5 6; do
  k apply -k "$OVERLAY/data" && break
  [ "$try" = 6 ] && exit 1
  sleep 5
done
k rollout status statefulset/redpanda deployment/redis deployment/mailpit --timeout=300s
k wait --for=condition=Ready --timeout=600s cluster.postgresql.cnpg.io/postgres
k wait --for=jsonpath='{.status.applied}'=true --timeout=120s databases.postgresql.cnpg.io --all
wait_jobs redpanda-topics

step "Migrations"
run_jobs "$OVERLAY/migrations" {catalog,inventory,booking,payment,notification,user}-migrate

step "Demo data"
run_jobs "$OVERLAY/seed" {catalog,inventory}-seed

step "Apps"
k apply -k "$OVERLAY/apps"
APPS=("${SERVICES[@]/#/deployment/}" deployment/web)
if $EXISTED && $RESTART; then k rollout restart "${APPS[@]}"; fi
k rollout status "${APPS[@]}" --timeout=300s

step "Waiting for http://localhost:8088"
for _ in $(seq 60); do
  if curl -fsS -o /dev/null http://localhost:8088/api/v1/events 2>/dev/null &&
    curl -fsS -o /dev/null http://localhost:8088/ 2>/dev/null; then
    cat <<MSG

TicketRush is up.
  App      http://localhost:8088
  Emails   http://mailpit.localhost:8088
  Pods     kubectl get pods -n ticketrush
  Delete   deploy/k8s/down.sh
MSG
    exit 0
  fi
  sleep 2
done
echo "The pods are ready, but http://localhost:8088 does not answer. Look at: kubectl get pods -n kube-system" >&2
exit 1
