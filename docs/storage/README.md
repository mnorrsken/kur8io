# Domain `storage`

> In progress (milestone 2).

Volumes and the drivers behind them.

- [CSI drivers and volumes](csi.md), for any CSI driver
- [Claims that fill up](capacity.md)
- [Rook-Ceph](ceph.md), with a plugin

One rule comes before all others here: **no automatic action deletes data, or lowers
the redundancy of a storage backend that is degraded.**

## Checks

| Check | Fault | For | Then |
| --- | --- | --- | --- |
| `storage-csi-driver-pod-not-ready` | A CSI driver pod has not been ready for 5 minutes | - | `storage-restart-csi-driver-pod` |
| `storage-csi-driver-pod-crash-looping` | A CSI driver pod is in a crash loop | 5m | report |
| `storage-csi-driver-not-registered` | A pod's volume cannot mount: its driver is missing on the node | 5m | report |
| `storage-pvc-waiting-for-provisioner` | A claim has waited 10 minutes, and the provisioner says nothing | - | `storage-restart-provisioner` |
| `storage-pvc-provisioning-failed` | The provisioner answers with an error | 10m | report |
| `storage-attach-failing` | A volume does not attach to the pod's node | 10m | report |
| `storage-volumeattachment-node-gone` | A volume is still attached to a node that no longer exists | 10m | `storage-delete-stale-volumeattachment` |
| `storage-volumeattachment-detach-stuck` | A volume has been detaching for 10 minutes | - | report |
| `storage-mount-failing` | A pod's volume does not mount | 10m | `storage-recreate-pod-mount-failed` |
| `storage-volume-filesystem-error` | A volume's filesystem failed | - | report |
| `storage-pvc-stuck-terminating` | A claim has been terminating for an hour | - | report |
| `storage-pv-stuck-terminating` | A volume has been terminating for an hour | - | report |
| `storage-pv-delete-failing` | A volume with the policy `Delete` is still there, but its claim is gone | 30m | report |
| `storage-volume-nearly-full` | A claim is nearly full, or will be within a day | 5m | `storage-expand-pvc` or `storage-expand-pvc-past-cap` |
| `storage-ceph-health` | Ceph says `HEALTH_ERR` or `HEALTH_WARN` | 10m | report |
| `storage-ceph-daemon-down` | An OSD or a monitor is down | 5m | Crashed and safe: `storage-ceph-restart-daemon`. Else: report |
| `storage-ceph-pool-near-full` | A pool is 80% full | 10m | report |
| `storage-ceph-pgs-stuck` | Placement groups do not serve, or have too few copies | 15m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `storage-restart-csi-driver-pod` | Deletes that one driver pod | low | 30m | no |
| `storage-restart-provisioner` | Deletes the provisioner's leader pod | low | 30m | no |
| `storage-delete-stale-volumeattachment` | Deletes the VolumeAttachment of a node that is gone | low | 30m | no |
| `storage-recreate-pod-mount-failed` | Deletes the stuck pod; its controller makes a new one | low | 15m | no |
| `storage-expand-pvc` | Grows the claim, up to its cap | low | 1h | no |
| `storage-expand-pvc-past-cap` | Grows the claim one step past its cap | high | 1h | no |
| `storage-ceph-restart-daemon` | Deletes a crashed OSD's or monitor's pod, if Ceph can do without it | low | 30m | no |

## Tests

`storage_test.go` (kind with the CSI hostpath driver) and `ceph_test.go` (k3s lab with
Rook-Ceph) in [`test/fault`](../../test/fault).
