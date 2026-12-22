# Disks, images and logs

Part of the domain [`capacity`](README.md).

## When a disk is a fault

Every minute the agent asks its kubelet how full the node's disks are. A disk is a fault
when, for 5 minutes, one of these is true:

- 80% of its space is used, or 90% of its inodes;
- at least 70% is used, and at its present speed it will be full within a day. The speed
  is that of the last hour, so there is no forecast in the first 10 minutes after the
  agent starts. One jump, such as the pull of a large image, does not count.

This is meant to come before the kubelet acts. By default the kubelet removes images
itself at 85%, and evicts pods when less than 10% of its own disk or 15% of the images'
disk is free. If your kubelet starts earlier (`imageGCHighThresholdPercent`), it often
does the work before Kuratio.

## Unused images

An image is removed only when all of this is true:

- no container on the node, running or stopped, has used it for **24 hours**, also not as
  an image volume;
- it is not pinned in the container runtime, and is not the pause image.

The largest goes first, and the agent stops as soon as the disk is below **65%**. It
looks again at what is in use before each one.

The agent counts the 24 hours itself, in memory. After a restart of the agent, or when
the runtime did not answer for 10 minutes, the count begins again.

> **Clusters that cannot pull images** (no registry, images loaded by hand): a removed
> image is gone. Pin such images in the runtime, or leave the domain in `observe` or
> `suggest`. The kubelet's own cleanup has the same effect.

## The journal

Kuratio deletes the oldest *archived* files of the systemd journal until 500 MiB are
left, like `journalctl --vacuum-size`. Files that journald still writes to, and those of
the last 24 hours, stay.

## When it is reported

The evidence of `capacity-node-filesystem-filling` has the size of the journal and the
three pods with the most logs. To see the rest on the node:

```sh
du -xh --max-depth=3 /var | sort -h | tail -20
kubectl get --raw /api/v1/nodes/<node>/proxy/stats/summary | jq '.pods[] | {n: .podRef.name, b: ."ephemeral-storage".usedBytes}'
```

**Large logs.** The kubelet rotates container logs (10 MiB, 5 files by default). A pod over
1 GiB means that the limit is set very high, or that the pod writes faster than the
kubelet rotates. See `containerLogMaxSize` and `containerLogMaxFiles` in the kubelet's
configuration.

**No forecast helps** when a disk fills in minutes. Give pods a limit for
`ephemeral-storage`.
