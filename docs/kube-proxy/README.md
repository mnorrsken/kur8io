# Domain `kube-proxy`

The rules on each node that make Service addresses (ClusterIPs) work.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `kube-proxy-service-unreachable` | critical | From the node, the ClusterIP of the `kubernetes` Service fails while an API server answers directly | 1m | `kube-proxy-restart-pod`, on k3s `kube-proxy-restart-k3s-agent` or `kube-proxy-restart-k3s-server` |
| `kube-proxy-crash-loop` | warning | A kube-proxy pod is in a crash loop | 5m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `kube-proxy-restart-pod` | Deletes the node's kube-proxy pod; its DaemonSet makes a new one | low | 30m | no |
| `kube-proxy-restart-k3s-agent` | Restarts `k3s-agent.service` | low | 30m | no |
| `kube-proxy-restart-k3s-server` | Restarts `k3s.service` | high | 1h | no |

## How it works

The agent opens two connections from the node: one to the ClusterIP, which needs
kube-proxy's rules, and one straight to the API servers. Only when the first fails
and the second works is the node's proxy to blame. If no API server answers, the
check stays quiet.

The usual cause is that something removed the rules, such as a firewall reload. In
iptables mode kube-proxy writes only what changed, so it does not notice. A restart
writes all rules again.

Not found by this check: one single Service that is broken while the others work.

## Without kube-proxy

Where Cilium replaces kube-proxy there is no kube-proxy pod to restart. The fault is
still found; the repair fails and the incident goes to a human. Look at the
[Cilium agent](../cni/cilium.md) on that node.

OVN-Kubernetes has no kube-proxy either. There no repair is tried, and the incident goes
straight to a human. Look at [`ovnkube-node`](../cni/ovn-kubernetes.md) on that node.

## When it is reported

**Crash loop.** The evidence has the exit code and the last message. It is mostly the
configuration:

```sh
kubectl -n kube-system get configmap kube-proxy -o yaml
kubectl -n kube-system logs -l k8s-app=kube-proxy --previous
```

**The repair did not help.** Look for another program that writes firewall rules:
`iptables-save | grep KUBE-SERVICES | head`, or `nft list ruleset`.

## Tests

`kube_proxy_test.go`, `crash_loop_test.go` and `k3s_server_test.go` in
[`test/fault`](../../test/fault).
