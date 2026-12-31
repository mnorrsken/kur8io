# Build a plugin

A plugin adds checks, and sometimes repairs, for one product. It is a small program that
runs on the node and answers over a Unix socket. It looks and it acts when asked. It never
decides: Kuratio keeps the incidents, picks the runbook, asks for approval, limits the
rate and verifies.

Start from the sample in [`examples/plugin-sample`](../examples/plugin-sample): one probe,
one action, about 100 lines.

## Do you need one?

A plugin is one more thing to run and to trust. Often a rule is enough:

| What you need to know | Use |
| --- | --- |
| A field, label or condition of an API object | A Check with source `Kubernetes` |
| A systemd unit, a port, an HTTP page or memory on the node | A Check with source `Node` |
| Whether each pod of a Service answers | A Check with source `Endpoints` |
| Something only the product's own API, socket, files or logs tell | A plugin |
| A repair other than Kuratio's own actions | A plugin |

See [Write your own checks and runbooks](write-rules.md), and the lists of [node probes](reference/probes.md)
and [actions](reference/actions.md).

## Node or Cluster

Choose the scope first. It decides who calls the plugin and where it runs.

| | `Node` | `Cluster` |
| --- | --- | --- |
| For | Something each node has, such as the CNI | One thing for the whole cluster, such as a storage backend |
| Called by | The node agent, on every node | The controller that leads, on its own node |
| Runs on | Every node | The control-plane nodes, where the controller runs |
| Socket | `/run/kur8io/plugins/<name>.sock` | `/run/kur8io/cluster-plugins/<name>.sock` |
| Serve with | `sdk.Serve` | `sdk.ServeGroup`, with the controller's group |
| Target of the incident | The node, unless the probe names others | What the probe names |
| Examples | `flannel`, `cilium`, `ovn` | `ceph`, `cnpg` |

## Try the sample

The sample calls a node broken while the file `/run/kur8io-sample/broken` exists. Its
action removes the file. You need a test cluster with Kuratio; this is for
[kind](https://kind.sigs.k8s.io):

```sh
make sample-plugin                       # tests it and builds kur8io-plugin-sample:dev
kind load docker-image kur8io-plugin-sample:dev --name <cluster>
kubectl -n kur8io-system apply -f examples/plugin-sample/sample.yaml
kubectl edit kuratiopolicy.kur8io.nlforge.se cluster     # the lines at the top of sample.yaml
```

Then break a node and watch:

```sh
docker exec <cluster>-worker sh -c 'echo "just a test" > /run/kur8io-sample/broken'
kubectl get kuratioincidents.kur8io.nlforge.se,kuratioremediations.kur8io.nlforge.se -w
```

After a minute or two there is an incident, and then a remediation that removes the file.
In a domain that is new to `enforce`, the remediation first waits for your approval: set
`soakPeriod: 0s` in the Policy of a test cluster to skip that.

The sample has a build tag (`sample`), so `go build ./...`, `make build` and Kuratio's
image leave it out.

## Write the program

Import only [`pkg/plugin/sdk`](../pkg/plugin/sdk). The code can live in your own
repository. In another language, use [`proto`](../proto) and serve gRPC on the socket.

```go
p := &sdk.Plugin{
	Name:    "sample",
	Version: "0.1.0",
	Probes:  []sdk.Probe{{Name: "Marker", Description: "...", Run: probe}},
	Actions: []sdk.Action{{Name: "RemoveMarker", Risk: sdk.RiskLow, DryRun: true, Run: remove}},
}
err := sdk.Serve(ctx, p, sdk.DefaultSocketDir)
```

- `Name` is the socket's name, and the name in the Policy and in the rules: small letters,
  digits and `-`.
- Names of probes and actions have letters and digits only.
- A request and an answer are at most 64 KiB.

### Probes

A probe has three possible answers. Keep them apart:

| Answer | Meaning | What Kuratio does |
| --- | --- | --- |
| `Result{OK: true}` | It works | Ends the incident |
| `Result{OK: false, Error: "..."}` | It is broken | Opens an incident, if the Check's `faultWhen` says so |
| `return Result{}, err` | It cannot say | Opens nothing and ends nothing; the Check shows `Error`, and after 15 minutes [an incident](kuratio/README.md) has your error |

The third one matters most. If the API does not answer or a file cannot be read, return an
error. Reported as broken, it starts repairs of things that work. Reported as fine, it
ends an incident that is still there.

- `Values` holds your own fields. Rules read them as `result.<name>`. Always set every
  field: a rule that reads a missing one fails.
- Return within the Check's `timeout` (10 seconds by default, at most 60), and stop when
  `ctx` ends.
- A probe only reads.
- Do not put passwords or tokens in values or errors. They end up in incidents.

### More than one target

A probe can name what is broken, instead of the node as a whole:

```go
sdk.Result{OK: false, Values: map[string]any{"targets": []any{
	map[string]any{"kind": "Pod", "namespace": "db", "name": "pg-2", "node": "worker-1",
		"broken": true, "reason": "damaged"},
}}}
```

- Each target gets its own incident. In rules, `result` is then that one target.
- `kind` and `name` are required. `node` is the node it is on, if there is one.
- Leave out what works: an incident ends when its target is no longer in the list.
- If you cannot say for one target, name it with `sdk.Unknown: "<why>"`, such as what did
  not answer. Its incident stays as it is, and after 15 minutes
  [an incident](kuratio/README.md) has the reason.
- If you leave a target for later on purpose, such as until a failover is over, name it with
  `sdk.Later: "<what it waits for>"`. Its incident stays as it is, and nobody is told.
- At most 256 targets count, so put the broken ones first.

### Actions

- **Look again first.** Minutes or days can pass between the fault and the action, for
  example while it waits for approval. Check that the target is still broken, for the same
  reason, and that the action is still safe. If not, return an error.
- **Refuse when in doubt.** If you cannot read something that the decision needs, do
  nothing.
- **Do only the named thing.** No action that takes a command, a path or a free text to
  run.
- **Support dry run.** With `req.DryRun`, make all the checks, change nothing, and say what
  you would do. Kuratio refuses an action without it.
- **Say what you did.** The returned text goes into the remediation.
- **Set the risk honestly.** `RiskLow`: it can be undone and stops little, such as a pod
  restart. Everything else is `RiskHigh`, which is also the default. A runbook can raise
  the risk, never lower it.

Kuratio calls an action once per step of a remediation. It does not try again by itself.

## Run it

A plugin is a DaemonSet. [`sample.yaml`](../examples/plugin-sample/sample.yaml) has one for
scope `Node`. What matters in it:

- **Host network**, so that it works with the pod network down.
- **Root, without capabilities.** Only root can use the socket's directory. Everything else
  is taken away: read-only file system, all capabilities dropped.
- **Its own ServiceAccount**, with only the rights it needs, or no token at all.
- **Tolerations** for all nodes it must look at.
- **Labels** `app.kubernetes.io/part-of: kuratio` and `kur8io.nlforge.se/plugin: <name>`, so
  that Kuratio reports pods that fail and [restarts a plugin that hangs](kuratio/README.md).
- Kuratio's namespace must allow privileged pods, for the `hostPath` volumes. It already
  does for the node agent.

For scope `Cluster` two things differ:

- Mount `/run/kur8io/cluster-plugins`, and run on the control-plane nodes.
- The controller is not root. Run as root with the controller's group (`runAsGroup`, the
  chart's `podSecurityContext.runAsGroup`), and give that group to `sdk.ServeGroup`.

If the plugin can change something that RBAC cannot limit enough, add a
ValidatingAdmissionPolicy for its ServiceAccount.
[`plugin-cnpg.yaml`](../charts/kur8io/templates/plugin-cnpg.yaml) does that.

## Write the rules

A Check calls the probe, and a Runbook calls the action:

```yaml
kind: Check
spec:
  domain: sample
  interval: 30s
  for: 1m
  source:
    type: Plugin
    plugin: {plugin: sample, probe: Marker, scope: Node}
  faultWhen: "!result.ok"
  evidence:
    - {name: reason, expression: result.reason}
---
kind: Runbook
spec:
  domain: sample
  diagnosis:
    name: sample-marker-exists
    checks: [sample-marker]
    when: "'reason' in evidence && evidence['reason'] == 'just a test'"   # optional
  risk: low
  steps:
    - name: remove-marker
      action:
        type: Plugin
        plugin: {plugin: sample, action: RemoveMarker, scope: Node}
```

- `for` should be longer than the time the product needs to repair itself.
- `scope` must be the same in the Check, the Runbook and the way the plugin runs.
- A runbook's `when` sees the evidence, not `result`. Put what it needs in the evidence.
  Values there are text.
- At most one runbook may match an incident. If two match, a human must act.
- **An incident is diagnosed once.** If the repair is not allowed at that moment, for
  example in the middle of a failover, it stays with a human. When that will pass by
  itself, let the probe name this target with `sdk.Later` until it has passed.

Then list the plugin in the Policy, with the actions it may run. Without that, nothing
calls it:

```yaml
spec:
  plugins:
    - name: sample
      actions: [RemoveMarker]     # leave out to only observe
```

## Test it

[`plugintest`](../pkg/plugin/plugintest) serves the plugin on a real socket and gives you a
client. [`main_test.go`](../examples/plugin-sample/main_test.go) shows how. Test at least:

- broken, fine and "cannot say", each on its own;
- that a dry run changes nothing;
- that an action refuses: the wrong target, a target that is fine again, and each thing
  that makes it unsafe.

Then break the real thing in a test cluster, and watch Kuratio repair it. What a product
reports about itself is often wrong just when it is broken.

## When it does not work

```sh
kubectl get kuratiopolicy.kur8io.nlforge.se cluster -o jsonpath='{.status.plugins}' | jq
kubectl describe kuratiocheck.kur8io.nlforge.se <name>
kubectl -n kur8io-system logs daemonset/<plugin>
```

| What you see | Look at |
| --- | --- |
| The plugin is not in `status.plugins` | Its pod, and the socket's directory. The scope decides which one |
| `is not in the Policy's spec.plugins` | Add it to the Policy |
| `the socket x.sock serves a plugin named "y"` | `Name` in the program and the socket's name must be the same |
| `does not support dry run` | Set `DryRun: true`, and handle `req.DryRun` |
| The Check shows `Error` | The probe returned an error, or a rule reads a field that is not there. For scope `Cluster` the Check's condition `Answering` has the reason, for scope `Node` the agent's log |
| An incident, but no remediation | The domain's mode, and the runbook's `when` |
| A low-risk runbook waits for approval | The plugin declares the action `RiskHigh`, or the domain is still in its soak period |

## Add it to Kuratio itself

For a plugin that ships with Kuratio, look at `flannel` (scope `Node`, only probes) or
`ceph` (scope `Cluster`, with an action), and change:

| Where | What |
| --- | --- |
| `internal/plugins/<name>/` | The code and its tests |
| `cmd/plugin-<name>/main.go` | The program: flags, clients, `sdk.Serve` |
| `Dockerfile` | One more `go build`, and the binary in the last `COPY` |
| `charts/kur8io/values.yaml` | `plugins.<name>`, with `enabled: false` |
| `charts/kur8io/templates/` | `plugins.yaml` for scope `Node`, a file of its own for `Cluster`. For `Cluster` also `$sockets` in `deployment.yaml` and the condition in `NOTES.txt` |
| `charts/kur8io/templates/policy.yaml` | The policy packs list the plugin; all but `observe` list its actions too, or they could not propose them |
| `charts/kur8io/rules/<domain>/` | Checks and runbooks |
| `pkg/catalog/plugins.go` | Its probes, results and actions; then `make reference`. A test compares it with the plugin |
| `internal/controller/` | `policy_pack_test.go`, and a test of the rules like `cnpg_rules_test.go` |
| `test/fault/` | A test that breaks the real thing. No rule goes in without one |
| `docs/<domain>/`, `README.md`, `CHANGELOG.md` | The page of the rules, the plugin table, the entry |

Then run `make verify`.
