#!/usr/bin/env bash
# Build the image from this repo, push it to the internal registry, and
# install or update Kuratio from the chart in this repo.
#
#   hack/install.sh [helm args...]   e.g. --set manager.logLevel=debug
#
# Log in to the registry once with docker login. The nodes must be able to
# pull the image. Remove everything again with hack/cleanup.sh.
#
# Settings, from the environment or from .env in the repo root (not
# committed), for example:
#   KUBE_CONTEXT=my-cluster
#   IMAGE=registry.example.com/me/kur8io
#
#   KUBE_CONTEXT  cluster to install to (required)
#   IMAGE         image repository to push to (required)
#   TAG           default dev-<commit>, with a timestamp added when the
#                 working tree has changes, so every run rolls out new pods
#   PLATFORMS     default linux/amd64,linux/arm64
#   NAMESPACE     default kur8io-system
#   RELEASE       default kur8io

set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
chart=$root/charts/kur8io
# Settings come from the environment, then from .env in the repo root
# (KEY=value lines, not committed).
if [[ -f $root/.env ]]; then
  while IFS='=' read -r key value; do
    [[ $key =~ ^[A-Z_][A-Z0-9_]*$ ]] || continue
    value=${value%\"}; value=${value#\"}
    [[ -n ${!key:-} ]] || export "$key=$value"
  done <"$root/.env"
fi
ctx=${KUBE_CONTEXT:?set KUBE_CONTEXT in .env or the environment}
image=${IMAGE:?set IMAGE in .env or the environment}
platforms=${PLATFORMS:-linux/amd64,linux/arm64}
ns=${NAMESPACE:-kur8io-system}
release=${RELEASE:-kur8io}

commit=$(git -C "$root" rev-parse --short HEAD)
tag=${TAG:-dev-$commit}
if [[ -z ${TAG:-} && -n $(git -C "$root" status --porcelain) ]]; then
  tag=$tag-$(date +%Y%m%d%H%M%S)
fi

k() { kubectl --context "$ctx" "$@"; }
h() { helm --kube-context "$ctx" "$@"; }

echo "Installing $image:$tag as $release in $ctx/$ns"

docker buildx build --platform "$platforms" \
  --build-arg VERSION="$tag" --build-arg COMMIT="$commit" \
  -t "$image:$tag" --push "$root"

# The agent mounts host paths, which needs the privileged Pod Security level.
k create namespace "$ns" --dry-run=client -o yaml | k apply -f -
k label namespace "$ns" pod-security.kubernetes.io/enforce=privileged --overwrite
# Helm installs crds/ on the first install only and never updates them.
k apply --server-side --force-conflicts -f "$chart/crds"

h upgrade --install "$release" "$chart" -n "$ns" --wait --timeout 10m \
  --set image.repository="$image" --set image.tag="$tag" "$@"

k -n "$ns" get pods -l app.kubernetes.io/instance="$release" -o wide
