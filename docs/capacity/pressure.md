# Pressure and evictions

Part of the domain [`capacity`](README.md).

## A node under pressure

When a node runs low on memory, disk or process IDs, its kubelet says so in the node's
conditions, keeps new pods away with a taint, and evicts pods until it is better. That
mostly helps within minutes, so Kuratio waits 10 minutes before it reports the node.

It does not cordon or drain the node. The taint already keeps new pods away, and a drain
would move the load to the next node. For memory and disks there are other rules that act
earlier: [Memory](../node/memory.md) and [Disks](disk.md).

## An eviction storm

10 evictions in the whole cluster within 30 minutes are reported, with the pods and their
nodes. Often the same pods come back and are evicted again.

Pods of DaemonSets and StatefulSets are mostly not counted: their controllers delete an
evicted pod at once.

## Failed pods that stay

An evicted pod stays as an object in phase `Failed`, also after its ReplicaSet has made a
new one. The same goes for pods that a node shutdown ended. Kubernetes removes them only
when there are more than 12500.

From 10 of them on, `capacity-remove-failed-pods` deletes those that failed more than an
hour ago, in every namespace, 200 at most in one run. They never run again, so nothing
stops. Their last logs go with them.

Never deleted: failed pods of Jobs, and pods without an owner.

## When it is reported

```sh
kubectl describe node <node> | grep -A8 Conditions
kubectl get events -A --field-selector reason=Evicted
kubectl get pods -A --field-selector status.phase=Failed
```

The eviction message names what ran out:

- **memory**: give the pods with the most memory a limit, or the node more memory;
- **ephemeral-storage** or an `emptyDir` limit: the pod writes more than it may. Raise its
  limit, or give it a volume;
- **pids**: a program starts too many processes. Set `podPidsLimit` in the kubelet's
  configuration.
