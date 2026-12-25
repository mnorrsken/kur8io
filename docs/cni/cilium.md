# Cilium

Part of the domain [`cni`](README.md).

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `cni-cilium-not-ready` | warning | A Cilium agent pod runs but is not ready | 4m | `cni-restart-cilium-not-ready` |
| `cni-cilium-operator-not-ready` | warning | The Cilium operator runs but is not ready | 5m | `cni-restart-cilium-operator` |
| `cni-cilium-agent-health` | warning | The agent does not answer, or says it is not healthy (needs the plugin) | 2m | `cni-restart-cilium-agent` |
| `cni-cilium-ipam-exhausted` | warning | 95% of the node's pod addresses are in use (needs the plugin) | 5m | report |
| `cni-cilium-node-connectivity` | critical | The node cannot reach another node or its pods (needs the plugin) | 5m | report |
| `cni-cilium-endpoint-regeneration` | warning | Cilium cannot write a pod's network rules into the kernel (needs the plugin) | 5m | report |
| `cni-cilium-map-pressure` | warning | One of Cilium's BPF maps is 90% full (needs the plugin and Cilium's metrics) | 10m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `cni-restart-cilium-not-ready` | Deletes that one agent pod | low | 30m | no |
| `cni-restart-cilium-agent` | Deletes the node's agent pod | low | 30m | no |
| `cni-restart-cilium-operator` | Deletes the operator pod | high | 1h | no |

Restarting an agent leaves the pods on the node connected, because Cilium's data path
is in the kernel. New pods wait until the agent is back. The operator works for the
whole cluster, so its restart needs approval.

## Turn on the plugin

```yaml
# Helm values
plugins:
  cilium:
    enabled: true
---
# Policy
spec:
  plugins:
    - name: cilium
```

It has checks only, no actions. It asks the node's Cilium agent over its sockets in
`/var/run/cilium` (`plugins.cilium.socketDir`) and does not use the API. How full the maps
are is only in the agent's Prometheus metrics (`plugins.cilium.metrics`, default
`127.0.0.1:9962`). Cilium's chart turns them on with `prometheus.enabled: true`. Without
them that one check passes.

The plugin finds a hung agent sooner than the pod's readiness does, and it is the only
way to see addresses and connectivity.

## When it is reported

**A node cannot reach another one.** The evidence names the nodes. The cause can be
anywhere between them: a firewall, routing, the MTU. A node in maintenance is not
reported by the others.

```sh
kubectl -n kube-system exec ds/cilium -- cilium-health status
kubectl -n kube-system exec ds/cilium -- cilium status
```

VXLAN needs UDP port 8472 between the nodes, and the health check TCP port 4240.

**Addresses nearly used up.** Run fewer pods on the node, or add a pod range to Cilium's
IPAM configuration.

**A pod does not get its rules.** The pod keeps the ones it had, so a changed NetworkPolicy
does not work for it. With `policy-map-full: yes` its policies need more entries than the
policy map has room for: use larger address ranges in them, or raise `bpf.policyMapMax` in
Cilium's chart. Else the message says what failed; a restart of the node's Cilium pod makes
it build everything again.

**A map is nearly full.** The size is part of Cilium's configuration
(`bpf.mapDynamicSizeRatio`, `bpf.policyMapMax`, `bpf.lbMapMax`). A full connection tracking
map (`ct4_global`) drops connections.

```sh
kubectl -n kube-system exec ds/cilium -- cilium-dbg endpoint list
kubectl -n kube-system exec ds/cilium -- cilium-dbg metrics list -p map_pressure
```

**The agent is still unhealthy after a restart.** The evidence names Cilium's failing
controllers. Look at the agent's log.
