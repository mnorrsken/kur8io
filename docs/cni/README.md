# Domain `cni`

The pod network of each node: whether new pods get a network, and whether nodes can
reach each other's pods.

- [Flannel](flannel.md)
- [Cilium](cilium.md)
- [OVN-Kubernetes](ovn-kubernetes.md) (OKD, OpenShift)
- [Multus](multus.md)

The checks on this page need no plugin and work for any CNI. Flannel, Cilium and
OVN-Kubernetes have more, in their own pages. For Calico and others only this page applies, and most
faults are reported, not repaired.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `node-network-not-ready` | critical | The node is not Ready because of `NetworkReady=false` | 2m | See [which repair](#which-repair) |
| `node-network-unavailable` | critical | The node's condition `NetworkUnavailable` is True | 2m | See [which repair](#which-repair) |
| `cni-pod-sandbox-failing` | warning | A pod gets no network ("Failed to create pod sandbox") | 5m | `cni-recreate-stuck-pod` |
| `cni-host-local-stale` | warning | Pod addresses are held by containers that are gone | 2m | `cni-release-stale-ips` |
| `cni-host-local-exhausted` | warning | 95% of a node's pod addresses are in use | 5m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `cni-restart-flannel-pod` | Restarts the node's Flannel pod | low | 30m | no |
| `cni-restart-k3s-agent` | Restarts `k3s-agent.service`, which runs Flannel on k3s | low | 30m | no |
| `cni-restart-k3s-server` | Restarts `k3s.service` | high | 1h | no |
| `cni-restart-kindnet` | Restarts the node's kindnet pod (kind) | low | 30m | no |
| `cni-reboot-node` | Reboots the node, only after a restart failed | high | 24h | no |
| `cni-recreate-stuck-pod` | Deletes the stuck pod; its controller makes a new one | low | 15m | no |
| `cni-release-stale-ips` | Frees the addresses of containers that are gone | low | 1h | no |

## Which repair

The first two checks mean the same: whatever sets up the network on this node did
not do its work. Kuratio restarts that:

| Node | Repair |
| --- | --- |
| Flannel as a DaemonSet | `cni-restart-flannel-pod` |
| k3s agent with its own Flannel | `cni-restart-k3s-agent` |
| k3s server with its own Flannel | `cni-restart-k3s-server` |
| kind | `cni-restart-kindnet` |
| Cilium | None here; the [Cilium checks](cilium.md) repair its agent |
| OVN-Kubernetes | None here; the [OVN checks](ovn-kubernetes.md) repair its pods. The cause can also be Multus |
| Another CNI | None: report |

When the restart did not bring the network back, `cni-reboot-node` follows. It is high
risk and takes every pod on the node down, so it waits for approval.

## Pods that stay stuck

When a CNI comes back, most pods start by themselves on the next try. Some stay stuck,
because the kubelet waits longer after each failure. `cni-recreate-stuck-pod` deletes
such a pod, but only if:

- it is not stuck because of a [Multus network it cannot have](multus.md);
- a controller owns it, so a new one is made;
- the node has no other open `cni` incident, so the network works again;
- the pod is still `Pending` and no container has started.

## Leaked addresses

The `host-local` plugin (used by Flannel, the bridge plugin and kindnet) keeps one
file per pod address on the node. After a power loss the files of dead pods stay, until
no address is left. `cni-release-stale-ips` removes only files whose container the
runtime does not know and that are more than 10 minutes old. It removes nothing when
the runtime lists no container at all.

The files are in `/var/lib/cni/networks`. If yours are elsewhere, set
`agent.ipamDataDirs`. Nodes without `host-local` never have this fault.

## When it is reported

**Addresses nearly used up.** New pods will fail with "no IP addresses available". The
evidence says how many are in use and how many of them are stale. Run fewer pods on
the node, or give nodes a larger pod range (`--node-cidr-mask-size` on kubeadm; it
counts only for nodes that join later).

**No network and no repair.** Look at the CNI's own pods, and at its configuration on
the node:

```sh
kubectl get pods -A -o wide --field-selector spec.nodeName=<node>
ls -l /etc/cni/net.d      # k3s with Flannel: /var/lib/rancher/k3s/agent/etc/cni/net.d
```

## Tests

`cni_test.go`, `cni_rule_test.go`, `cni_plugins_test.go`, `ovn_test.go`, `openshift_test.go`
and `k3s_server_test.go` in [`test/fault`](../../test/fault).
