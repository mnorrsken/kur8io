# Limits, quotas and blocked drains

Part of the domain [`capacity`](README.md). Kuratio **only reports** here, with a proposed
value in the incident. It never changes requests, limits, quotas or PodDisruptionBudgets:
they belong to a chart, to Git or to an operator.

## Infrastructure namespaces

Application workloads are not Kuratio's business. These rules look at `kube-system`,
Kuratio's own namespace, and those you list:

```yaml
spec:
  infraNamespaces: [rook-ceph, ingress-nginx, cert-manager]
```

A namespace that does not exist is no error. Take one off the list, and its incidents end.

## Limits that are too low

**`capacity-infra-oom-killed`**: a container was killed for memory within the last hour and
has restarted at least twice. The proposal is its limit plus half. If it is killed again
with the new limit, it probably leaks memory. A container without a limit of its own was
killed because the pod or the node ran out.

**`capacity-infra-cpu-throttled`**: a container reached its CPU limit in at least half of
the 100 ms time slices, for 15 minutes. It is slow because of the limit, even when the
node has CPU to spare. The proposal is the limit plus half, or no limit: the CPU *request*
already protects the others. The agent reads this from the node's cgroups (cgroup v2).

## Pods that cannot be placed or made

**`capacity-infra-pod-unschedulable`**: no node has the CPU, memory or pod slots for a pod,
for 10 minutes. The evidence has what must be free on one node. Pods that wait for a taint,
a label or a volume are not reported here. Init containers are not counted.

**`capacity-infra-quota-blocks-pods`**: the API server refuses the pods of a ReplicaSet,
DaemonSet, StatefulSet or Job, because of a ResourceQuota or a LimitRange. There is no pod
to look at, only an Event. The evidence names the quota and what the pods ask for.

## Budgets that block a drain

**`capacity-pdb-blocks-drain`**: a PodDisruptionBudget wants all of its pods healthy, so
none may ever be evicted. `kubectl drain` then waits for ever. It is reported after 30
minutes:

- in the infrastructure namespaces, always;
- in every other namespace while a node is cordoned: it may be what the drain waits for.

With two or more pods, `maxUnavailable: 1` is enough. With one, run two, or accept the
stop and delete the pod by hand during the drain.

Budgets that an operator made and owns are left out: Rook, for one, blocks drains on
purpose while Ceph recovers. The budget of a CloudNativePG cluster with a **single**
instance does block a drain, and is not reported. Set `enablePDB: false` on that Cluster.

**`capacity-pdb-broken`**: a budget in the infrastructure namespaces that never lets a pod
go, whatever its numbers say:

- The API server cannot count its pods, and the evidence has its message. This happens with
  `maxUnavailable` or a percentage on pods whose owner has no scale, such as a DaemonSet.
  Use `minAvailable` with a number, or delete the budget: a drain leaves DaemonSets alone.
- Another budget covers the same pods, for example one from a chart and one of your own.
  The API server then refuses every eviction. Keep one. When a pod changes,
  Kubernetes updates the numbers of only one of them, so the other can say 0 pods.

Two budgets are compared by their `matchLabels` only. While a node is cordoned,
[`node-drain-blocked`](../node/README.md#cordoned-nodes) finds every pod that cannot go,
in all namespaces.
