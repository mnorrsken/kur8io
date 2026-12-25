# PostgreSQL by CloudNativePG

Part of the domain [`database`](README.md). For PostgreSQL clusters that
[CloudNativePG](https://cloudnative-pg.io) runs. Needs the `cnpg` plugin.

CloudNativePG handles a failover itself. What it often leaves behind after an unplanned
stop is a replica that never comes back: its files are damaged, or the primary has moved
on without it. The cluster can say `Cluster in healthy state` all the while, and the
replica's pod can be ready.

## Turn on the plugin

```yaml
# Helm values
plugins:
  cnpg:
    enabled: true
    namespaces: []            # empty: all namespaces
---
# Policy
spec:
  domains:
    - name: database
      mode: enforce
  plugins:
    - name: cnpg
      actions: [RestartReplica, RecreateReplica]   # leave out to only observe
  # Only if replicas may be made again without asking you, such as in a lab:
  autoApprove:
    - database-cnpg-recreate-damaged-replica
    - database-cnpg-recreate-outdated-replica
```

- The plugin runs next to the controller, on the control-plane nodes.
- It reads the Cluster objects, the instances' pods and logs, and each instance's status
  page on port 8000. If you have NetworkPolicies, [let the control-plane nodes in](#the-plugin-gets-no-answer)
  on that port. It does not check the certificate of that page, because the CA is in a Secret and
  the plugin cannot read Secrets. It has no database password.
- It can delete a replica's pod, and set one annotation on it. An admission policy in the
  API server refuses everything else, and every change to a primary.
- With `namespaces` set, its rights are in those namespaces only.
- To make a replica again it needs CloudNativePG 1.28.2 or later.

## What is checked

**Replicas** (`database-cnpg-replica-broken`). A replica that gets no WAL (the primary's
log of changes) and does not move forward by itself, for 10 minutes. A replica that catches
up from the backup store, one that is being copied, and one that you fenced are no fault.
The evidence `reason` says why its data is of no use, if the log proves it:

| `reason` | Meaning |
| --- | --- |
| `damaged` | Files are missing or cannot be read. PostgreSQL has stopped on this at least twice |
| `outdated` | The primary has deleted WAL that the replica still needs, and the backup store does not have it |
| `diverged` | The replica has changes that the primary never had. This happens in a failover |
| `unknown` | No proof. The data may be fine |

**Clusters** (all other checks). The primary, the phase and the conditions of each Cluster.
Hibernated clusters, and those with reconciliation turned off, are left out.

If the primary gives no answer, nobody can say whether its replicas are fine. Then
`database-cnpg-replica-broken` shows `Error`, and opens and closes nothing. After 15 minutes
`kuratio-check-no-answer` reports it, [with the reason](#the-plugin-gets-no-answer).

## What is repaired

**Restart.** When the server runs and the reason is `unknown`, the pod is deleted once. The
volumes stay.

**Make it again.** When the reason is proven, a restart does not help. The plugin sets
CloudNativePG's own annotation `alpha.cnpg.io/unrecoverable` on the pod. The CloudNativePG
operator then deletes the replica with its volumes and copies the primary. If the operator
does nothing for 2 minutes, the plugin takes the annotation away again.

This deletes data, so it waits for your approval, unless `autoApprove` names the runbook.
There is one runbook per reason, and the plugin acts only if it finds the approved reason
again.

> A `diverged` replica may hold changes that a failover lost. If you need them, save them
> before you approve. That is why the example above leaves it out of `autoApprove`.

**One at a time.** Of several broken replicas of one cluster, only one gets an incident;
its evidence `waiting` names the others. They get theirs when it is repaired. A repair
that cannot run right now, such as in a failover, also waits.

Just before it acts, the plugin checks all of this again. If one is not true, or it cannot
read it, nothing happens:

- the instance is not the primary, and not about to be;
- the primary is ready, answers, and says itself that it is the primary;
- no switchover, failover or upgrade runs. CloudNativePG can say `Failing over` long after
  it is done, because a broken replica keeps the old phase. The plugin takes a failover as
  done when the new primary has been the primary for 5 minutes;
- no other instance of the cluster is being replaced;
- the cluster has more than one instance, is not a replica of another cluster, and is not
  fenced as a whole.

The repair counts as done when the new copy is being made. A large database takes a while
after that. If the copy fails, that is a new fault.

## When it is reported

```sh
kubectl get clusters.postgresql.cnpg.io -A
kubectl -n <namespace> logs <pod> -c postgres --previous
kubectl cnpg status <cluster> -n <namespace>     # needs the kubectl plugin
```

| Evidence or check | Look at |
| --- | --- |
| `waiting` names replicas | They are broken too. Repair this one first |
| `safe-to-repair` gives a reason | Fix that first, most often the primary |
| `state: crashing`, `reason: unknown` | The `detail` has PostgreSQL's last words: memory, settings, a full disk |
| `state: starting` | It replays WAL after a crash, or waits for WAL. Look at its log |
| `state: not-started` | The pod has no node, no volume or no image, or the copy of the primary fails |
| `state: unreachable` | Its node is down, or a NetworkPolicy blocks port 8000. The `detail` names the policies |
| A restart did not help | If the primary is fine: `kubectl cnpg destroy <cluster> <number>` |
| `no-primary` | Find out why the primary is down before you delete anything. A replica's volume may be the last good copy |
| `blocked`, not enough disk space | Grow `spec.storage.size`. Often the cause is `archiving-failing`: WAL piles up until it is archived |
| `archiving-failing` | The store's address, credentials and room. `Expected empty archive`: the path belongs to an older cluster. Backups wait until this works |
| `instances-missing` | Pods that wait for a node, or a copy that never ends |

### The plugin gets no answer

The incident `kuratio-check-no-answer` about `database-cnpg-replica-broken` says which
instance was asked, from which node, and which NetworkPolicies limit who may connect to it:

```text
asking instance pg-1 from node cp-1 (192.0.2.18): ... i/o timeout; NetworkPolicies that
limit who may connect to it: ingress; none allows this node on port 8000
```

Kuratio does not change a policy. Let all control-plane nodes in, because the controller can
move to another one:

```yaml
  ingress:
    - from:
        - ipBlock: {cidr: 192.0.2.18/32}    # each control-plane node
      ports:
        - {port: 8000, protocol: TCP}
```

"They seem to allow this node" means that the policy looks right and the connection still
fails. Some networks do not apply addresses to nodes. Cilium does so only with the setting
`policy-cidr-match-mode: nodes`; without it you need Cilium's own kind of policy. Kuratio reads only the NetworkPolicies of Kubernetes, so with
"no NetworkPolicy limits" also look at other policies and firewalls.

To stop outdated replicas from happening, set up WAL archiving, or raise `wal_keep_size`.

See also CloudNativePG's
[troubleshooting](https://cloudnative-pg.io/documentation/current/troubleshooting/).
