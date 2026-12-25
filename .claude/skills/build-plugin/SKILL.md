---
name: build-plugin
description: Build, change or review a Kuratio (kur8io) plugin - a program with probes and typed actions that the node agent or the controller calls over a Unix socket. Use for a new plugin, a new probe or action in internal/plugins, its chart template, its Check and Runbook rules, or a question about how plugins work.
---

# Build a Kuratio plugin

Read `docs/plugins.md` first: it has the contract, the manifests and the list of files to
change. This file has the order of work and the rules that are easy to break.

Copy from: `examples/plugin-sample` (smallest, build tag `sample`), `internal/plugins/flannel`
(scope Node, probes only), `internal/plugins/ceph` (scope Cluster, one action),
`internal/plugins/cnpg` (scope Cluster, a destructive action with proof).

## Order of work

1. **Is a rule enough?** A Check with source `Kubernetes`, `Node` or `Endpoints` needs no
   plugin. Say so if it is.
2. **Find out how the product fails**: its issues, its docs, and by breaking a real one in a
   throwaway cluster. Note what it reports about itself while broken. "Healthy" and a Ready
   pod are often wrong then. Do not write rules from memory.
3. **Decide with the user** what may be repaired and at which risk, if it deletes data, stops
   something in use, or changes an object that another operator or GitOps owns.
4. **Choose the scope**: Node or Cluster.
5. Write the probe and its tests, then the action and its tests, then the chart, the rules,
   the fault test and the docs. For a plugin in this repository the docs include
   `pkg/catalog/plugins.go` and `make reference`, also when you only change a probe, an
   action, a result or what one means. The table "Add it to Kuratio itself" lists every file.
6. **Check**: `make test`, `make lint`, `make helm-lint`, then the fault test on a fresh kind
   cluster. A sample or a plugin outside this repository needs only its own tests.

## Must stay true

- A probe that cannot read something returns an error. It never says broken, and never says
  fine. For one target of many: name the target with `sdk.Unknown` and why. With `sdk.Later`
  only if it waits on purpose: nobody hears of that.
- A probe changes nothing.
- An action looks at everything again right before it acts, and refuses what it cannot read.
- An action finds the same reason again that was approved. Pass the reason as a parameter if
  one action serves several runbooks.
- An action with side effects works on the object it looked at: use the UID as a
  precondition for a delete or patch.
- Dry run makes the same checks and changes nothing. Without `DryRun: true` Kuratio refuses
  the action.
- Typed actions only: no parameter with a command, a script or a free path.
- `RiskLow` only if it can be undone and stops little. When unsure, `RiskHigh`.
- The Policy decides. A plugin never acts by itself, has no loop that repairs, and has no
  switch that skips approval.
- `plugins.<name>.enabled` is `false`. Every policy pack but `observe` lists its actions, so that they
  can be proposed.
- One ServiceAccount per plugin with the least rights, no cluster-admin, no reading of
  Secrets unless there is no other way.
- It works with the pod network down: host network, and no cluster DNS where it matters.

## Mistakes made before

- An incident is diagnosed once. If a repair is refused only for the moment (failover, another
  instance being replaced), the incident ends up with a human. Let the probe hold that target
  back until the moment has passed.
- Log text can come from a client. Only trust lines of the product's own processes.
- An expression that reads a missing field is an error, not `false`. Set every value always.
- `k8s.io/client-go/kubernetes/fake` applies dry runs for real. Use a new fake after one, and
  check the `DryRun` option in the recorded actions.
- An incident for a short fault during start-up is normal, and `Resolved`. Do not test that
  there is none.
