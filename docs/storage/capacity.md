# Claims that fill up

Part of the domain [`storage`](README.md).

The agent asks its kubelet, every minute, how full each PersistentVolumeClaim on the
node is. A claim is a fault when, for 5 minutes, one of these is true:

- 90% of its space is used, or 90% of its inodes;
- at least half is used, and at its present speed it will be full within a day. The speed
  is that of the last 30 to 60 minutes.

## How a claim grows

One step adds half the claim's size, at least 1Gi. A 10Gi claim goes to 15Gi, then to
22.5Gi. If it fills up again, the next step follows, at most one an hour.

A claim grows without approval only up to its **cap**. There is no cap by default, so
nothing grows by itself until you set one:

| Where | Counts for |
| --- | --- |
| Annotation `kur8io.nlforge.se/max-size` on the claim | That claim. It wins over the Policy |
| `spec.volumeExpansion.maxSize` in the Policy | Every other claim |

```yaml
# Policy: every claim may grow to 100Gi
spec:
  volumeExpansion:
    maxSize: 100Gi
```

```sh
# this claim may grow to 500Gi
kubectl annotate pvc -n <namespace> <claim> kur8io.nlforge.se/max-size=500Gi
# never grow this claim
kubectl annotate pvc -n <namespace> <claim> kur8io.nlforge.se/expand=false
```

| Claim | What happens in `enforce` |
| --- | --- |
| Below its cap | `storage-expand-pvc` grows it by itself, to the cap at most |
| At its cap, or without one | `storage-expand-pvc-past-cap` waits for approval, for each step |

> A volume cannot shrink again. Set caps that your storage backend can really hold.

> With the policy pack `unsafe`, or with `storage-expand-pvc-past-cap` in `autoApprove`,
> claims grow without any limit.

## Claims that never grow

The incident is then `Undiagnosed`, and its history says which of these it is:

- it has the annotation `kur8io.nlforge.se/expand: "false"`;
- its StorageClass does not have `allowVolumeExpansion: true`, or it has none;
- it is being resized already;
- Argo CD, Flux or an owner such as a database operator manages it, and it has no
  `max-size` annotation. With the annotation it grows up to that size, never past it.

For a claim in Git, change the size there after it has grown. Otherwise the tool tries to
make it smaller, which Kubernetes refuses.

## When it is reported

Delete data, or grow the claim yourself:

```sh
kubectl patch pvc -n <namespace> <claim> --type merge \
  -p '{"spec":{"resources":{"requests":{"storage":"50Gi"}}}}'
```

If the **inodes** are full, there are too many small files. A larger ext4 volume also gets
more inodes.
