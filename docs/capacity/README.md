# Domain `capacity`

Nodes that run out of something, and what evictions leave behind.

- [Disks, images and logs](disk.md)
- [Pressure and evictions](pressure.md)
- [Kernel limits and the clock](kernel.md)
- [Limits, quotas and blocked drains](sizing.md)

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `capacity-node-filesystem-filling` | warning | The disk with the kubelet's folder is nearly full, or will be within a day | 5m | With the images on it: `capacity-free-node-disk`. A journal over 500 MiB: `capacity-vacuum-journal`. Else: report |
| `capacity-image-filesystem-filling` | warning | The same for the disk with the images, when that is another one | 5m | `capacity-remove-unused-images` |
| `capacity-container-logs-large` | info | The logs of one pod take more than 1 GiB on the node | 15m | report |
| `capacity-node-pressure` | warning | The node has `MemoryPressure`, `DiskPressure` or `PIDPressure` | 10m | report |
| `capacity-eviction-storm` | warning | 10 pods in the cluster were evicted within 30 minutes | - | report |
| `capacity-failed-pods-left` | info | 10 failed pods, already replaced, are older than 70 minutes | - | `capacity-remove-failed-pods` |
| `capacity-kernel-limit-near` | warning | A kernel limit of the node is 80% used: connection tracking, open files, processes, inotify | 5m | report |
| `capacity-clock-not-synchronized` | warning | The time service does not run, or the clock is 5 seconds off | 10m | `capacity-restart-time-sync`; without a time service: report |
| `capacity-infra-oom-killed` | warning | An infrastructure container was OOM-killed in the last hour, and restarted twice or more | - | report |
| `capacity-infra-cpu-throttled` | info | An infrastructure container waits for its CPU limit half of the time | 15m | report |
| `capacity-infra-pod-unschedulable` | warning | No node has the resources for an infrastructure pod | 10m | report |
| `capacity-infra-quota-blocks-pods` | warning | A ResourceQuota or LimitRange keeps infrastructure pods from being made | 5m | report |
| `capacity-pdb-blocks-drain` | info | A PodDisruptionBudget never lets a pod be evicted | 30m | report |
| `capacity-pdb-broken` | warning | An infrastructure PodDisruptionBudget cannot work: its pods cannot be counted, or another one covers them too | 10m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `capacity-free-node-disk` | Deletes old journal files, then removes unused images | low | 1h | no |
| `capacity-remove-unused-images` | Removes unused images | low | 1h | no |
| `capacity-vacuum-journal` | Deletes old journal files | low | 1h | no |
| `capacity-remove-failed-pods` | Deletes the objects of failed pods that a ReplicaSet has replaced | low | 30m | no |
| `capacity-restart-time-sync` | Restarts chrony, systemd-timesyncd or ntpd | low | 1h | no |

## Tests

`capacity_test.go`, `pressure_test.go`, `kernel_test.go`, `sizing_test.go` and
`drain_test.go` in [`test/fault`](../../test/fault) (kind; a wrong clock on the k3s lab).
