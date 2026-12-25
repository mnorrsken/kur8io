# Domain `backup`

Backups made by K8up and Velero. Backups of PostgreSQL by CloudNativePG are in the domain
[`database`](../database/README.md).

Kuratio only reports here. It never starts, deletes or restores a backup, and never unlocks
a repository.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `backup-k8up-failing` | warning | The newest finished backup, check, prune or archive of a K8up Schedule failed | 5m | report |
| `backup-k8up-missing` | warning | A K8up Schedule has made no good backup for too long | 10m | report |
| `backup-velero-failing` | warning | The newest finished backup of a Velero Schedule failed, also in part, or Velero refuses the Schedule | 5m | report |
| `backup-velero-missing` | warning | A Velero Schedule has made no complete backup for too long | 10m | report |
| `backup-velero-location-unavailable` | warning | Velero cannot use a storage location | 10m | report |
| `backup-velero-repository-not-ready` | warning | Velero cannot open the repository with the files of a namespace's volumes | 10m | report |
| `backup-operator-cannot-start` | warning | The pod of K8up or Velero crashes again and again, or never starts | 10m | report |

There are no runbooks. Without K8up or Velero in the cluster the checks pass.

## What "too long" is

| The schedule runs | Too long |
| --- | --- |
| Every day or more often | 36 hours |
| On certain weekdays, or `@weekly` | 8 days |
| On certain days of the month, or `@monthly` | 33 days |

Kuratio does not judge other schedules by their time: `@every 48h`, certain months, and days
of the month from 29 on, which not every month has. A failed run is still reported. A new
Schedule gets this time before its first backup. Nor does it judge a K8up Schedule that keeps
no successful runs (`successfulJobsHistoryLimit: 0`).

An older run that failed is not a fault once a newer one succeeded. A paused Velero Schedule
is not checked.

## What it does not see

- **Whether a backup can be restored.** Test that yourself.
- **Data without a Schedule**, and backups started by hand.
- **Why a K8up job failed.** The reason, such as a locked repository or a wrong password, is
  only in the log of its pod, which Kuratio may not read.

## When it is reported

**A K8up job failed.** Read the log of its pod:

```sh
kubectl logs -n <namespace> -l k8upjob=true --tail=50 --prefix
```

If restic says that the repository is already locked, make sure that no other job uses it,
also from other clusters. Then remove the old lock with `restic unlock`.

**A Velero backup failed.** `velero backup describe <name> --details` and
`velero backup logs <name>` say why.

**No backup for too long, and none failed.** The operator does not start them. Look at its
log, and whether an earlier job still runs.

**The storage is not available.** The evidence has Velero's message. Usually the credential
expired, the bucket is gone, or the network does not reach it.

## Tests

`platform_test.go` in [`test/fault`](../../test/fault): `make test-fault-platform`, on kind
with K8up, Velero and an S3 store.
