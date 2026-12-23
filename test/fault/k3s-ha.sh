#!/usr/bin/env bash
# Makes a k3s cluster of three servers with embedded etcd in Docker, for the
# fault tests of the runbooks that restart k3s.service. The containers run
# kind's node image, for its systemd, with k3s installed as on a real machine.
#
#   test/fault/k3s-ha.sh up <cluster> <image>...   images go on every node
#   test/fault/k3s-ha.sh down <cluster>
#
# It writes the kubeconfig to $KUBECONFIG with the context <cluster>.
set -euo pipefail

K3S_VERSION=${K3S_VERSION:-v1.37.4+k3s1}
NODE_IMAGE=${NODE_IMAGE:-kindest/node:v1.37.0}
cmd=$1 cluster=$2
shift 2
nodes=("$cluster-1" "$cluster-2" "$cluster-3")

down() {
  docker rm -fv "${nodes[@]}" >/dev/null 2>&1 || true
  docker network rm "$cluster" >/dev/null 2>&1 || true
}

if [[ $cmd == down ]]; then
  down
  exit
fi

: "${KUBECONFIG:?set it to the file to write}"
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
binary=k3s
[[ $(docker version --format '{{.Server.Arch}}') == arm64 ]] && binary=k3s-arm64
curl -sSfL -o "$dir/k3s" "https://github.com/k3s-io/k3s/releases/download/${K3S_VERSION/+/%2B}/$binary"
curl -sSfL -o "$dir/install.sh" "https://raw.githubusercontent.com/k3s-io/k3s/${K3S_VERSION/+/%2B}/install.sh"
chmod +x "$dir/k3s" "$dir/install.sh"

down
docker network create "$cluster" >/dev/null
for n in "${nodes[@]}"; do
  docker run -d --name "$n" --hostname "$n" --network "$cluster" --privileged --cgroupns=private \
    --security-opt seccomp=unconfined --security-opt apparmor=unconfined --tmpfs /tmp --tmpfs /run \
    --volume /var --volume /lib/modules:/lib/modules:ro -p 127.0.0.1::6443 "$NODE_IMAGE" >/dev/null
  until docker exec "$n" systemctl is-system-running 2>/dev/null | grep -qE 'running|degraded'; do sleep 1; done
  # kind's own containerd and kubelet: k3s brings its own.
  docker exec "$n" systemctl disable --now kubelet containerd >/dev/null 2>&1
  docker cp -q "$dir/k3s" "$n:/usr/local/bin/k3s"
  docker cp -q "$dir/install.sh" "$n:/root/install.sh"
  join=(--cluster-init)
  [[ $n == "${nodes[0]}" ]] || join=(--server "https://${nodes[0]}:6443")
  # Joins one after the other: etcd takes one new member at a time.
  docker exec -e INSTALL_K3S_SKIP_DOWNLOAD=true -e K3S_TOKEN=kur8io-fault "$n" /root/install.sh server "${join[@]}" \
    --disable traefik,servicelb,metrics-server,local-storage --kube-proxy-arg conntrack-max-per-core=0 >/dev/null
  until docker exec "$n" k3s kubectl get node "$n" 2>/dev/null | grep -q ' Ready'; do sleep 2; done
  for image in "$@"; do
    docker save "$image" | docker exec -i "$n" k3s ctr images import - >/dev/null
  done
  echo "$n is ready"
done
port=$(docker port "${nodes[0]}" 6443/tcp | cut -d: -f2)
docker exec "${nodes[0]}" cat /etc/rancher/k3s/k3s.yaml |
  sed -e "s/127.0.0.1:6443/127.0.0.1:$port/" -e "s/: default$/: $cluster/" >"$KUBECONFIG"
chmod 600 "$KUBECONFIG"
