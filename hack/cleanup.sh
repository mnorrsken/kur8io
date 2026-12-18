#!/usr/bin/env bash
# Remove Kuratio and everything it leaves behind: the Helm release, the CRDs
# with every Incident, Remediation, Policy, Check and Runbook, the agent's
# journal and cached runbooks on each node, and the namespace.
#
#   hack/cleanup.sh
#
# Settings, from the environment or from .env in the repo root (not
# committed):
#   KUBE_CONTEXT  cluster to clean (required)
#   NAMESPACE     default kur8io-system
#   RELEASE       default kur8io
#   STATE_DIR     the agent's state on the nodes (default /var/lib/kur8io)
#   YES           1 skips the question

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
ns=${NAMESPACE:-kur8io-system}
release=${RELEASE:-kur8io}
state_dir=${STATE_DIR:-/var/lib/kur8io}

k() { kubectl --context "$ctx" "$@"; }
h() { helm --kube-context "$ctx" "$@"; }

if [[ ${YES:-0} != 1 ]]; then
  read -r -p "Remove Kuratio and all its data from $ctx? [y/N] " answer
  [[ $answer == [yY] ]] || exit 1
fi

# Uninstall first, so no agent writes to the state directory meanwhile. An
# orderly stop also disarms the agent's watchdog.
if h status "$release" -n "$ns" >/dev/null 2>&1; then
  h uninstall "$release" -n "$ns" --wait
fi

# One short pod per node removes the agent's state. It mounts a host path, so
# it runs in the privileged namespace, which is deleted afterwards.
k create namespace "$ns" --dry-run=client -o yaml | k apply -f -
k label namespace "$ns" pod-security.kubernetes.io/enforce=privileged --overwrite
for node in $(k get nodes -o jsonpath='{.items[*].metadata.name}'); do
  k apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: kur8io-cleanup-$node
  namespace: $ns
  labels:
    app.kubernetes.io/name: kur8io-cleanup
spec:
  nodeName: $node
  restartPolicy: Never
  tolerations:
    - operator: Exists
  containers:
    - name: cleanup
      image: busybox:1.37
      command: ["rm", "-rf", "/host/$(basename "$state_dir")"]
      volumeMounts:
        - name: parent
          mountPath: /host
  volumes:
    - name: parent
      hostPath:
        path: $(dirname "$state_dir")
        type: Directory
EOF
done
k -n "$ns" wait pod -l app.kubernetes.io/name=kur8io-cleanup \
  --for=jsonpath='{.status.phase}'=Succeeded --timeout=5m

# Helm never deletes CRDs. Deleting them deletes all their objects.
k delete -f "$chart/crds" --ignore-not-found --wait
k delete namespace "$ns" --ignore-not-found --wait
echo "Kuratio is removed from $ctx."
