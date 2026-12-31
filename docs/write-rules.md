# Write your own checks and runbooks

A `KuratioCheck` says what to look at and when it is a fault. A `KuratioRunbook` says what to
do about it. Both are normal Kubernetes objects: apply yours next to the built-in ones. A check
without a runbook is fine too: it then only reports.

This is for Kuratio, which looks after the cluster. In [Kuratio Workloads](workloads.md) teams
cannot write their own yet.

What you can use in them:

| Page | What it lists |
| --- | --- |
| [Check sources and variables](reference/sources.md) | Where a check looks, and what each expression can read |
| [Node probes](reference/probes.md) | What the agent can ask on a node, and what each probe returns |
| [Actions](reference/actions.md) | What a runbook can do, with parameters and limits |
| [Plugins](reference/plugins.md) | The probes and actions of the plugins that ship with Kuratio |

If none of them can tell or do what you need, [build a plugin](plugins.md).

## An example

Prometheus' node exporter runs on every node and listens on port 9100 there. This check
opens a connection to it from each node. The runbook restarts the pod on a node where that
fails.

```yaml
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioCheck
metadata:
  name: monitoring-node-exporter-down
spec:
  description: >-
    The node exporter on this node does not answer. Its metrics are missing in Prometheus, and
    alerts about the node may not fire.
  domain: monitoring
  interval: 1m
  for: 5m
  source:
    type: Node
    node:
      probe: TCP
      address: 127.0.0.1:9100
  faultWhen: "!result.ok"
  evidence:
    - name: error
      expression: result.error
---
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioRunbook
metadata:
  name: monitoring-restart-node-exporter
spec:
  description: Restarts the node exporter on this node. Only its metrics stop for a moment.
  domain: monitoring
  diagnosis:
    name: node-exporter-down
    checks: [monitoring-node-exporter-down]
  risk: low
  steps:
    - name: restart-pod
      action:
        type: RestartPod
        restartPod:
          namespace: monitoring
          labelSelector:
            matchLabels:
              app.kubernetes.io/name: prometheus-node-exporter
          # Only the pod on the node with the fault. This is the default.
          onIncidentNode: true
  verification:
    delay: 1m
  cooldown: 1h
```

`monitoring` is a new domain. You choose the name, and give it a mode in the
[Policy](../README.md#policy). Without that it has the Policy's `defaultMode`, and without a
Policy it only observes:

```yaml
spec:
  domains:
    - {name: monitoring, mode: suggest}
```

Then look at what it does:

```sh
kubectl get kuratioincidents.kur8io.nlforge.se
kubectl get kuratioremediations.kur8io.nlforge.se
```

## Write a check

| Field | Default | Meaning |
| --- | --- | --- |
| `domain` | **required** | The group whose mode in the Policy counts |
| `description` | - | What is wrong and what that means, in plain words, at most 500 characters. For humans only: it is on the pages of the web UI and in the notices |
| `severity` | `warning` | How bad the fault is: `critical`, `warning` or `info`, see [the README](../README.md#read-an-incident). For humans only: it does not change what Kuratio may do |
| `source` | **required** | Where to look: [sources](reference/sources.md) |
| `faultWhen` | **required** | An expression that is true when there is a fault |
| `variables` | - | Up to 16 values that the expressions share, each with `name` and `expression` |
| `interval` | `30s` | Time between two runs, 5s to 24h |
| `for` | `0s` | How long the fault must last before anything is done, at most 1h |
| `evidence` | - | Up to 16 values to keep in the incident, each with `name` and `expression` |

**Expressions** are written in [CEL](https://cel.dev). They have the functions that
Kubernetes has in its own CEL, such as `quantity()` for `500Mi`. Which variables there are
depends on the [source](reference/sources.md#variables).

- **A field that is not there is an error, not `false`.** The check then has the result
  `Error`, and its incidents stay as they are. After 15 minutes
  [`kuratio`](kuratio/README.md) reports it. Test with `has()` first:
  `has(object.status.phase) && object.status.phase == 'Failed'`.
- For a probe that can fail, choose what that means. `!result.ok` makes "I could not look"
  a fault. `has(result.limits) && ...` makes it no fault.
- An expression that starts with `!` or has `: ` in it needs quotes in YAML.
- One evaluation may take 100 ms and must stay below a cost limit. For a list of many
  objects use `aggregate.where` to pick the ones that count, and then only count them.

**Variables** are for what `faultWhen` and the evidence both need, so that it is written once:

```yaml
variables:
  - name: broken
    expression: object.status.replicas.filter(r, r.state != 'running')
faultWhen: size(variables.broken) > 0
evidence:
  - name: broken
    expression: variables.broken.map(r, r.name).join(', ')
```

- One can read those before it in the list. Its name has only letters and digits.
- It is worked out when an expression first reads it, so `has(...) && variables.x` is safe.
- An error in it is an error in the expression that reads it. The limits above hold for each
  variable, and its time also counts for the expression that waits for it.
- `exists` stops at the first match, a variable with `filter` reads the whole list. That is
  fine for hundreds of objects, not for a list within a list.
- `aggregate.where` cannot read them. To pick objects in a check with `aggregate`, use
  `where` and no variable.

**One incident for each object.** A check of source `Kubernetes` looks at each object by
itself, and each faulty one gets its own incident. With `aggregate` it looks at all of
them together and makes one incident. A probe makes one for each node, or one for each
target that it names.

**One severity for each check.** If a fault can be harmless or bad, such as one of three
replicas down or all of them, write two checks.

**Choose `for`** longer than the time in which the fault normally goes away by itself, such
as a restart or an upgrade.

**Leave out maintenance.** A node that was cordoned is often down on purpose. Compare with
`cordonedNodes` in a `Kubernetes` check, and with `maintenanceNodes` in a check on nodes:

```yaml
faultWhen: "!result.ok && !(node.metadata.name in maintenanceNodes)"
```

**Evidence** is text of at most 1024 bytes for each value. What looks like a password or a
token is removed. Put in it what a human wants to read first, and what the runbook's `when`
needs.

### Objects of other kinds

Kuratio may read only what its own rules need. For another kind, give its controller the
right to read it. This is for Longhorn's volumes, with Kuratio installed as `kur8io` in
`kur8io-system`:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: kur8io-read-longhorn
rules:
  - apiGroups: [longhorn.io]
    resources: [volumes]
    verbs: [get, list]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: kur8io-read-longhorn
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: kur8io-read-longhorn
subjects:
  - kind: ServiceAccount
    name: kur8io
    namespace: kur8io-system
```

```yaml
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioCheck
metadata:
  name: storage-longhorn-volume-faulted
spec:
  domain: storage
  for: 5m
  source:
    type: Kubernetes
    kubernetes:
      apiVersion: longhorn.io/v1beta2
      kind: Volume
      # Without Longhorn the check passes.
      optional: true
  faultWhen: has(object.status.robustness) && object.status.robustness == 'faulted'
  evidence:
    - name: state
      expression: object.status.state
```

Do not give it the right to read Secrets. Evidence is kept in the incident, where more people
can read it.

## Write a runbook

| Field | Default | Meaning |
| --- | --- | --- |
| `domain` | **required** | The group whose mode in the Policy counts |
| `description` | - | What it does and what people notice of it, in plain words, at most 500 characters. Whoever approves it reads this first |
| `diagnosis.name` | **required** | What is wrong, in a few words with dashes |
| `diagnosis.checks` | **required** | The checks whose incidents it repairs, up to 16 |
| `diagnosis.when` | - | An expression that must be true too |
| `risk` | **required** | `low` or `high` |
| `steps` | **required** | Up to 16, in order: `name`, `action`, `preconditions`, `timeout` (`5m`) |
| `verification.delay` | `30s` | Wait before the check runs again to see if it worked |
| `verification.retries` | `3` | How often it may still fail after that, one `interval` apart |
| `cooldown` | `30m` | Least time between two runs for the same target, 1m to 168h. A run of another runbook with the same actions counts too |
| `lastResort` | `false` | Only after another runbook for the same fault failed |
| `offline` | `false` | The agent may run it on its own node [while the API is down](../README.md#when-the-api-is-down) |

- **Only one runbook may fit an incident.** If two fit, none runs and a human must decide. Use `when` to keep them apart. A runbook with `lastResort` does not count.
- **`when` reads `evidence`, not `result`**, and every value there is text:
  `'state' in evidence && evidence['state'] == 'detached'`.
- **Runbooks with the same actions share one repair.** Incidents on the same target whose runbooks
  have the same `action`s in the same order wait for one `KuratioRemediation`, and need one approval. Each is
  then verified by its own check. A runbook with `preconditions` never shares.
- **Risk `low`** is for what can be undone and stops little, such as the restart of one pod. It
  runs by itself in `enforce`. **Risk `high`** waits for approval. Some
  [actions](reference/actions.md) need `high`.
- **`preconditions`** are looked at right before the step, up to 8 of them. If one is false,
  the step is skipped and the next one follows. Use them when the world can change between the diagnosis and the
  step.
- **A failed step stops the rest.** If the check still sees the fault after the last retry, the
  incident is `Undiagnosed`, and a human must look.

The [safety rules](../README.md#safety) hold for your runbooks as for the built-in ones: one
node at a time, etcd's quorum, the cooldown, the limit on actions in an hour, and
no changes to objects that GitOps or an operator manages.

## Try it

1. **See if it is valid.** `READY` must be `True`, for a check and for a runbook. A mistake in
   an expression is in the condition:

   ```sh
   kubectl get kuratiochecks.kur8io.nlforge.se,kuratiorunbooks.kur8io.nlforge.se
   kubectl describe kuratiocheck.kur8io.nlforge.se <name>
   ```

2. **See that it is quiet.** Leave the domain in `observe` for a while. A check that opens
   incidents in a healthy cluster is too strict. `RESULT` shows the last run. For a check that
   the agents run (source `Node`, and `Plugin` with scope `Node`) it is the worst of all nodes,
   a minute or two late; `kubectl get kurationodecheckreport.kur8io.nlforge.se <node> -o yaml` has the
   result on one node.
3. **Break something on purpose**, in a cluster where that does no harm. Look at the incident:
   is the target the right one, does the evidence say enough?
4. **Set the domain to `suggest`** and break it again. Kuratio now makes a remediation and
   waits. [Approve it](../README.md#approve-a-repair) and see whether the check
   passes afterwards.
5. **Then use `enforce`**, if you want it to run by itself.

| What you see | Look at |
| --- | --- |
| `READY` is `False` | The condition's message: a mistake in an expression, or a kind that the cluster does not have |
| `RESULT` is `Error` | An expression that reads a field that is not there, or a missing right to read. The condition `Answering` of the check says which, or `message` in the `KuratioNodeCheckReport` of the node |
| A check of source `Node` finds nothing | The incident `kuratio-agent-no-answer`, and the agent's log on that node. `agent.enabled` must not be `false` |
| An incident, but no remediation | The domain's mode, the runbook's `when`, or two runbooks that fit |

## Good to know

- **The built-in rules are the best examples.** They are in
  [`charts/kur8io/rules`](../charts/kur8io/rules), and each entry of the reference links to
  those that use it.
- **Do not edit a built-in rule** in the cluster: a later `helm upgrade` may undo it. Make a
  copy with another name.
- **Keep your rules in Git**, like other manifests. The kinds are cluster-scoped, so the names
  must differ from the built-in ones.
- **The reference is for the version of the page you read.** Choose the tag of your version on
  GitHub.
