# Domain `database`

Databases that run inside the cluster. For now one kind:

- [PostgreSQL by CloudNativePG](cnpg.md), with a plugin

Kuratio repairs replicas only. It never touches a primary, never promotes an instance
and never restores a backup.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `database-cnpg-replica-broken` | warning | A replica gets no data from the primary, and does not catch up | 10m | One of the runbooks below. Else: report |
| `database-cnpg-no-primary` | critical | The primary is missing or not ready, or a failover hangs | 5m | report |
| `database-cnpg-blocked` | critical | CloudNativePG says that it needs a human, such as for a full disk | 5m | report |
| `database-cnpg-instances-missing` | warning | Fewer instances are ready than wanted | 1h | report |
| `database-cnpg-archiving-failing` | warning | WAL files do not reach the backup store | 15m | report |
| `database-cnpg-backup-failed` | warning | The last backup failed | 5m | report |
| `database-cnpg-operator-down` | warning | The CloudNativePG operator does not run | 10m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `database-cnpg-restart-replica` | Deletes the replica's pod. Its volumes stay | low | 1h | no |
| `database-cnpg-recreate-damaged-replica` | Deletes the replica with its volumes and copies the primary again. Its files are damaged | high | 6h | no |
| `database-cnpg-recreate-outdated-replica` | The same. Its data is too old to catch up | high | 6h | no |
| `database-cnpg-recreate-diverged-replica` | The same. It has changes that the primary never had | high | 6h | no |

## Tests

`cnpg_test.go` in [`test/fault`](../../test/fault): `make test-fault-cnpg`, on kind with
the CloudNativePG operator.
