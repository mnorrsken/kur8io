# Domain `node`

The kubelet, the container runtime, memory, lost nodes, certificates and cordoned nodes.

- [Kubelet and container runtime](kubelet-and-runtime.md)
- [Memory and watchdog](memory.md)
- [Lost nodes and fencing](fencing.md)
- [Certificates](certificates.md)

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `node-kubelet-healthz` | critical | The kubelet does not answer on its health port | 30s | `node-restart-kubelet`, on k3s `node-restart-k3s-agent` or `node-restart-k3s-server` |
| `node-container-runtime` | critical | The container runtime does not answer, or says it is not ready | 60s | `node-restart-containerd` or `node-restart-crio`, on k3s as above |
| `node-kubelet-pleg-unhealthy` | critical | The kubelet says "PLEG is not healthy" | 1m | The same as for the runtime |
| `node-memory-exhausted` | critical | Less than 3% memory left, or the node thrashes | 2m | `node-free-memory`, then `node-reboot-memory` |
| `node-unreachable` | critical | The API server has not heard from the node's kubelet | 5m | With [fencing](fencing.md) `node-mark-fenced`, then `node-mark-out-of-service-unproven`. Without: `node-mark-out-of-service` |
| `node-out-of-service-left` | warning | A node is back and still has the taint that Kuratio set | 1m | `node-remove-out-of-service` |
| `node-certificates-expiring` | warning | A certificate on the node expires within 30 days | - | k3s: `node-renew-k3s-agent-certificates` or `node-renew-k3s-server-certificates`. kubeadm: report |
| `node-kubelet-csr-pending` | warning | A kubelet's certificate request has waited 5 minutes | - | Serving certificate: `node-approve-kubelet-serving-csr`. Else: report |
| `node-cordoned-too-long` | info | A node has been cordoned for more than 2 hours | - | report |
| `node-drain-blocked` | warning | A pod on a cordoned node cannot be evicted, because of a PodDisruptionBudget | 15m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `node-restart-kubelet` | Restarts `kubelet.service` | low | 30m | yes |
| `node-restart-containerd` | Restarts `containerd.service` | low | 30m | yes |
| `node-restart-crio` | Restarts `crio.service` | low | 30m | yes |
| `node-restart-k3s-agent` | Restarts `k3s-agent.service` | low | 30m | yes |
| `node-restart-k3s-server` | Restarts `k3s.service` | high | 1h | no |
| `node-free-memory` | Kills the pod that uses the most memory | low | 5m | yes |
| `node-reboot-memory` | Reboots the node, only after `node-free-memory` failed | high | 1h | yes |
| `node-mark-fenced` | Marks a lost node as off, once its watchdog has reset it | low | 30m | no |
| `node-mark-out-of-service` | Marks a lost node as off. Approve only when it is off | high, always a human | 30m | no |
| `node-mark-out-of-service-unproven` | The same, only after `node-mark-fenced` failed | high, always a human | 30m | no |
| `node-remove-out-of-service` | Removes the mark | low | 1m | no |
| `node-renew-k3s-agent-certificates` | Restarts `k3s-agent.service` | high | 24h | no |
| `node-renew-k3s-server-certificates` | Restarts `k3s.service` | high | 24h | no |
| `node-approve-kubelet-serving-csr` | Approves the request, after strict checks | high | 1m | no |

On a control-plane node the restarts of units and the reboot also need the other
control-plane nodes to keep quorum. With one control-plane node they wait, and
approval does not change that. The reboot without the API is the exception.

## Cordoned nodes

A cordoned node is in maintenance: Kuratio opens no new incident on it. A node that
somebody forgot to uncordon would then be out of sight, so
`node-cordoned-too-long` reports it after 2 hours. The evidence says since when it
has been cordoned. Kuratio never uncordons a node.

```sh
kubectl uncordon <node>
```

**`node-drain-blocked`** tells you why `kubectl drain` does not finish: one incident for
each pod that the API server refuses to evict, with the budget's name. Pods of DaemonSets
and static pods are left out, as a drain does.

- The budget allows no pod to go. Look at why the other pods are not healthy. With a
  single pod, run two, or delete it by hand and accept the stop.
- The pod has more than one budget. The API server always refuses that. Keep one.

Some operators block a drain on purpose for a while: Rook while Ceph recovers,
CloudNativePG until another instance is primary. Wait for them first. A node that you
cordoned without wanting to drain it is reported too.

## Nodes nobody can reach

For headless Raspberry Pis and similar, the
[policy pack `node-recovery`](../../README.md#policy-packs) puts this domain in
`enforce` and lets `node-reboot-memory` run without approval. The other domains are in
`suggest`. Turn on [the watchdog](memory.md#the-watchdog) too, for nodes that hang
completely. If something else must take over from a lost node, see
[Lost nodes and fencing](fencing.md).

## Tests

`kubelet_test.go`, `k3s_test.go`, `runtime_test.go`, `pleg_test.go`,
`memory_test.go`, `certificates_test.go`, `kubelet_csr_test.go`, `offline_test.go`,
`maintenance_test.go`, `drain_test.go` and `unreachable_test.go` in [`test/fault`](../../test/fault). The runbooks that
restart a k3s server: `k3s_server_test.go`, with three k3s servers in Docker
(`make test-fault-k3s-ha`).
