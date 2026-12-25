# Domain `etcd`

The etcd member on each control-plane node: kubeadm's stacked etcd, and the etcd
built into k3s. External etcd, and k3s on SQLite or another database, are not
checked.

The agent reads the member's health and metrics on `127.0.0.1:2381`, on its own
node, without a certificate.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `etcd-member-unhealthy` | critical | The member does not answer, or says it is not healthy | 1m | `etcd-restart-member`, on k3s `etcd-restart-k3s-server`. No leader: report |
| `etcd-db-near-quota` | warning | The database has reached 80% of its quota | 2m | 30% or more of it is free space: `etcd-defragment`. Else: report |
| `etcd-nospace` | critical | The `NOSPACE` alarm is on | 15s | report, on the node only |
| `etcd-slow-disk` | warning | Writes to disk are too slow | 10m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `etcd-restart-member` | Restarts this member (kubeadm) | low | 30m | yes |
| `etcd-restart-k3s-server` | Restarts `k3s.service` | high | 1h | no |
| `etcd-defragment` | Defragments this member | low | 1h | no |

Only one member is touched at a time, and only while the other members keep quorum. A
control-plane node with an open etcd fault does not count as healthy. With one
control-plane node these repairs wait for good, and a human acts.

To defragment, the agent uses a client certificate that is already on the node:
kubeadm's healthcheck client, or k3s's etcd client. On k3s, set
`agent.distribution: k3s` so it is mounted.

**Restore from a snapshot is never automatic.**

## When it is reported

**No leader.** The cluster lost quorum, or this member is cut off. A restart fixes
neither. Bring back the other members, or the network between them.

**Database full of live data.** Defragmenting would free too little. Find what fills
it, often Events, or the objects of one operator:

```sh
kubectl get --raw /metrics | grep -E 'apiserver_(storage|resource)_objects' | sort -t' ' -k2 -n | tail
```

Then clean up, or raise `--quota-backend-bytes`.

**NOSPACE.** etcd refuses every write now, so Kuratio cannot store an incident
either. Look in the agent's journal on the node, or at the metric
`kur8io_agent_check_runs_total{check="etcd-nospace",result="Fault"}`. To repair by
hand: compact, defragment every member, then disarm the alarm. The
[etcd manual](https://etcd.io/docs/latest/op-guide/maintenance/#space-quota) has the
commands.

**Slow disk.** The 99th percentile over a minute is above 64 ms for WAL fsyncs, or
above 128 ms for backend commits. etcd itself recommends less than 10 ms and 25 ms.
Expect late heartbeats, leader changes and slow API writes. Move etcd to its own
disk or an SSD, or stop what else uses the disk. SD cards are often too slow.

## Tests

`etcd_test.go`, `etcd_disk_test.go` and `k3s_server_test.go` in [`test/fault`](../../test/fault).
