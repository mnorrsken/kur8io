# Domain `kuratio`

Kuratio itself: checks that cannot see what they look for, and Kuratio's own pods.

When a check cannot read something, it opens and closes nothing. That is safe, but it looks
as if all is well. These checks tell you.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `kuratio-check-no-answer` | warning | A check that the controller runs has had no answer for 15 minutes, for all of its targets or for some | - | report |
| `kuratio-agent-no-answer` | warning | The same for checks that the node agent runs. One incident for each node | - | report |
| `kuratio-plugin-down` | warning | A plugin that the Policy lists runs nowhere, or not next to the controller, or does not answer. For 15 minutes | - | report |
| `kuratio-plugin-hung` | warning | A plugin's pod is ready, but the plugin does not answer. The pod is at least 30 minutes old | 5m | `kuratio-restart-plugin` |
| `kuratio-pod-failing` | warning | A pod of Kuratio cannot start, crashes again and again, or is not ready | 10m | report |
| `kuratio-pods-missing` | warning | A DaemonSet of Kuratio has fewer pods than it should | 15m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `kuratio-restart-plugin` | Deletes that one pod of the plugin | low | 30m | no |

A plugin keeps no data, so a restart loses nothing. A plugin that hangs again and again is
restarted at most about twice an hour, because a new pod is left alone for 30 minutes.

The agents and the controller need no runbook: the kubelet restarts one that hangs.

## When it is reported

**A check without an answer.** The evidence `why` has the reason, and the check keeps it too:

```sh
kubectl get kuratiocheck.kur8io.nlforge.se <name> -o jsonpath='{.status.conditions}' | jq
```

| The reason says | Look at |
| --- | --- |
| `is forbidden` | Kuratio's rights. After an upgrade: were the chart and the CRDs both updated? |
| `asking instance ... from node ...` | [PostgreSQL by CloudNativePG](../database/cnpg.md#the-plugin-gets-no-answer) |
| `no such key` | An expression that reads a field that is not there. For your own check see [Write your own checks](../write-rules.md) |
| `deadline exceeded` | What the check asks is too slow, or the check's `timeout` is too short |
| `cost limit` | The check has too many objects to look at |

Incidents that were open stay open while a check has no answer. A new fault is not seen.

**A plugin that is down.** Is it turned on in the Helm values (`plugins.<name>.enabled`), and
do its pods run on the nodes that need it? If you do not want the plugin, take it out of the
Policy's `spec.plugins`. A plugin that the Policy does not list is never reported.

**A pod that fails.** The evidence has the message of Kubernetes. A controller pod that is
`Pending` on a cluster with one control-plane node means that `replicaCount` is 2: set it to
1.

## What it does not see

- **The controller is down.** Then nobody looks. An alert outside Kuratio must watch for
  that, such as on the metric `up` of the controller.
- **A plugin that does not run on one node** while it runs on others, if no pod was planned
  there. It may not be meant for that node.
- **A plugin that waits on purpose**, such as for the end of a failover, is not reported.

## Your own plugins

Give the pods of your own plugin the labels `app.kubernetes.io/part-of: kuratio` and
`kur8io.nlforge.se/plugin: <name>`, and run it in Kuratio's namespace. Then the same checks
count for it, and Kuratio may restart it.

## Tests

`kuratio_test.go` in [`test/fault`](../../test/fault): `make test-fault`, and with a real
plugin `make test-fault-cnpg`.
