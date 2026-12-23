# CSI drivers and volumes

Part of the domain [`storage`](README.md). These rules work for any CSI driver. A
driver's pods are found by the images of their sidecars, such as
`csi-node-driver-registrar` and `csi-provisioner`, in any namespace.

## The driver

**A driver pod that is not ready** for 5 minutes is deleted, so its controller makes a
new one. This covers the driver's controller and the pods on the nodes.

> A driver that mounts through FUSE (ceph-fuse, s3fs, some NFS drivers) loses its
> mounts on that node when its node pod restarts, and the pods that use them need a
> restart too. If you have such a driver, keep `storage` in `suggest`.

**A driver pod in a crash loop** is only reported: a new pod would crash the same way.
The evidence has the restarts and the last exit.

**A driver that is not registered on a node** is only reported. Its node pod is missing
there, for example because of a taint it does not tolerate. Compare:

```sh
kubectl get csinode <node> -o yaml
kubectl get pods -A -o wide --field-selector spec.nodeName=<node>
```

## Making a volume

**The provisioner says nothing.** A claim has waited 10 minutes and nobody answered.
Kuratio finds the provisioner's leader through its Lease and deletes that pod; another
one takes over. It does nothing when the claim has been bound meanwhile, when the
provisioner answered with an error, or when it has no Lease. A claim that waits for its
first pod (`WaitForFirstConsumer`) is not a fault.

**The provisioner answers with an error.** Report: the configuration must change. The
evidence has the message, such as a missing Secret, a full pool or a wrong parameter.

```sh
kubectl describe pvc -n <namespace> <claim>
kubectl get storageclass <class> -o yaml
```

## Attaching a volume

**A volume attached to a node that is gone.** When a Node object was deleted, its
VolumeAttachments can stay, and the volume then attaches nowhere else. After 10 minutes
Kuratio deletes them. It reads the Node again just before.

> Delete a Node object only when the machine is really off. A machine that still runs
> could still write to the volume.

**A volume that does not attach.** Report. "Multi-Attach error" means that a
ReadWriteOnce volume is still attached to another node. Check that the old pod is gone
and its node is off, before you force anything: two nodes that write to one filesystem
destroy it.

**A detach that hangs.** Report. The driver has to finish it, so look at the driver's
controller pod and at the evidence `detach-error`. Kuratio never removes the finalizer.

## Mounting a volume

When the driver is back after a fault, most pods start by themselves. Some stay stuck,
because the kubelet waits longer after each failure. `storage-recreate-pod-mount-failed`
deletes such a pod, but only if:

- a controller owns it, so a new one is made;
- the node has no other open `storage` incident;
- the pod is still `Pending` and no container has started.

## A filesystem that failed

`storage-volume-filesystem-error` finds volumes that the kernel gave up on after an I/O
error:

- the volume was mounted read-write and is now read-only, or
- it is ext4 and has counted errors since its last check. New kernels stop all writes to
  such a filesystem while it still looks normal.

The pod keeps running and looks healthy, but its writes fail. Kuratio only reports it,
because the way back can lose data. The evidence names the pods, volumes and devices.
An XFS filesystem that failed is not found.

What to do:

1. Look for the cause in the node's kernel log: `dmesg | grep -iE 'ext4|btrfs|I/O error'`.
   It is often the disk, or the network to the storage.
2. Make sure there is a backup.
3. Scale the workload to 0, so the volume is unmounted.
4. Run `fsck` on the device, or restore the backup.

The incident stays open until `fsck` has cleared the error counter.

## Claims and volumes that do not go away

Reported after an hour in `Terminating`. The evidence names the finalizers that are left:

| Finalizer | Waits for |
| --- | --- |
| `kubernetes.io/pvc-protection` | A pod still uses the claim |
| `kubernetes.io/pv-protection` | A claim is still bound to the volume |
| One from the driver | The storage backend has not deleted the volume |

Kuratio never removes a finalizer. If you remove the driver's one by hand, the volume can
stay behind in the backend, with nothing in Kubernetes that points to it.

**A volume that nobody deletes** (`storage-pv-delete-failing`): its claim is gone and its
policy is `Delete`, but it is still there after 30 minutes. Often the provisioner fails
each time because the folder or image is already gone, or the provisioner was removed.

```sh
kubectl describe pv <name>
```

When the data in the backend is gone too, delete the PersistentVolume. A volume with the
policy `Retain` waits for you by design and is not reported.
