# Domain `dns`

CoreDNS in `kube-system`: the pods with the label `k8s-app=kube-dns`, and the Service
`kube-dns`.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `dns-coredns-not-answering` | critical | A ready pod does not answer DNS queries | 1m | `dns-restart-coredns-not-answering`. Pod out of reach: report |
| `dns-coredns-not-ready` | warning | A pod runs but stays not ready | 3m | `dns-restart-coredns-pod` |
| `dns-upstream-failing` | critical | CoreDNS answers for the cluster, but not for names outside it | 2m | report |
| `dns-coredns-crash-loop` | warning | A pod is in a crash loop | 5m | report |
| `dns-coredns-replicas-missing` | warning | Fewer pods than the Deployment asks for, or it asks for 0 | 10m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `dns-restart-coredns-not-answering` | Deletes that one pod | low | 30m | no |
| `dns-restart-coredns-pod` | Deletes that one pod | low | 30m | no |

Only the faulty pod is deleted, and its Deployment makes a new one. Kuratio never
changes the Deployment or the Corefile: they belong to k3s, to GitOps or to you.

## How the pods are asked

The controller sends its queries to each pod's own address, not through the Service.
So a fault in kube-proxy does not look like a DNS fault, and there is one incident
per broken pod.

It also opens a TCP connection to the pod's port 53, which tells two faults apart:

| TCP connection | DNS answer | Meaning |
| --- | --- | --- |
| Opens | None | CoreDNS is stuck: the pod is deleted |
| Fails | None | The pod or the network to it is broken: report. See the domain [`cni`](../cni/README.md) |

Any answer counts, "no such name" too. So a cluster domain other than `cluster.local`
is fine.

## When it is reported

**Upstream DNS.** CoreDNS cannot reach the DNS servers it forwards to. The check asks
for the root (`.`), so it needs no name on the internet and also works in clusters
without internet. Look at the `forward` line, and at the resolver of the nodes:

```sh
kubectl -n kube-system get configmap coredns -o yaml
cat /etc/resolv.conf       # on the node
```

**Crash loop.** The most common cause is a forwarding loop: the node's
`/etc/resolv.conf` points at a local resolver (such as `127.0.0.53`), which sends the
queries back to CoreDNS. CoreDNS sees it and stops; the evidence then says `Loop`.
Forward to a real DNS server in the Corefile, or give the kubelet another
`resolvConf`.

**Missing replicas.** The evidence says how many are wanted and available. Look at why
the pods do not start: `kubectl -n kube-system describe pods -l k8s-app=kube-dns`.

## Tests

`dns_test.go`, `coredns_test.go` and `crash_loop_test.go` in
[`test/fault`](../../test/fault).
