# Lost nodes and fencing

A node loses power, crashes, or is cut off from the network. Kubernetes marks its pods
for deletion, but then waits for the node to confirm. Until that happens:

- a StatefulSet starts no new pod, so a database or a queue stays down;
- a ReadWriteOnce volume stays attached to the lost node, so no other pod can use it.

Kubernetes waits for a good reason: the node may still run and write to its volumes. Two
nodes that write to one volume destroy its data. So somebody has to be sure that the lost
node is off. That can be you, or the node's watchdog.

Then Kuratio marks the node with the taint `node.kubernetes.io/out-of-service`.
Kubernetes deletes the pods and detaches the volumes, and they start on other nodes. This
needs Kubernetes 1.26 or later.

## Without fencing: you confirm

`node-unreachable` opens an incident after 5 minutes. In `suggest` and `enforce` the
runbook `node-mark-out-of-service` waits for approval.

1. **Make sure that the machine is off.** Look at it, pull the plug, or stop the VM.
   "It does not answer" is not enough.
2. [Approve the remediation](../../README.md#approve-a-repair).

A human always has to approve this. `autoApprove` does not count for it, not even
`"*"`.

## With fencing: the watchdog proves it

```yaml
agent:
  watchdog:
    enabled: true
    timeout: 1m
  fencing:
    enabled: true
```

Each agent renews a Lease. An agent that cannot do that asks the other nodes whether they
can. If they can, its own node is the one that is cut off: it stops feeding
[the watchdog](memory.md#the-watchdog), and the kernel resets the node. The controller
waits until this must have happened, and then `node-mark-fenced` marks the node without
asking, in `enforce`.

If nobody can renew, the API is down and not the node. Then no node is reset.

| Watchdog `timeout` | The node is marked, after it was lost |
| --- | --- |
| `30s` (the least) | after about 6 minutes |
| `1m` | after about 7 minutes |
| `5m` (default) | after about 11 minutes |
| `15m` (the most) | after about 21 minutes |

If Kuratio cannot prove the reset, the incident's remediation says why, and
`node-mark-out-of-service-unproven` waits for your approval as above.

**What it needs**

- At least 3 nodes, and more than half of the others in a node's group must answer. With
  fewer nodes nobody can tell who is cut off, and a human confirms.
- A watchdog device on each node, see [before you turn it on](memory.md#the-watchdog).
  Use a hardware one where there is one. `softdog` runs in the node's own kernel, so it
  does not help when that kernel hangs.
- The chart values `nodeNetworkPort` and `agent.ownNodeOnly`, both on by default. The
  chart refuses fencing without them.

**What to know before you turn it on**

- **A node that is cut off is reset**, with everything on it, also in `observe` and while
  Kuratio is paused. So is a node that cannot reach the API while the others can, for
  example because of a firewall rule.
- **When a switch fails and all nodes lose each other**, no node can see that the others
  are fine too. If that lasts longer than the watchdog's timeout and about 2.5 minutes,
  each node is reset, once. After that they wait for the network.
- **A virtual machine that is paused, suspended or moved** is not covered. Its watchdog
  stands still with it, and the machine goes on later as if nothing happened. Do not
  suspend VMs of a cluster with fencing.
- **A node that is shut down in order** takes its promise back first. If it stays away,
  a human confirms.
- A cordoned node is in maintenance and gets no incident.
- To turn fencing off, change only `agent.fencing.enabled`, and wait until all agents
  have restarted before you change `agent.ownNodeOnly`.

Look at the state of each node:

```sh
kubectl -n kur8io-system get leases -l kur8io.nlforge.se/fence -o yaml | grep -E 'fence-armed|name:'
```

## When the node is back

`node-remove-out-of-service` removes the mark, about 6 minutes after the node is Ready
again: a node is left alone for its first 5 minutes. Kuratio removes only its own mark,
the one with the value `kur8io`. One that you or Medik8s set stays.

In `observe` and `suggest`, or to do it at once:

```sh
kubectl taint node <node> node.kubernetes.io/out-of-service-
```

Do not remove it before the node is back or its pods have moved.

## Medik8s

Kuratio does not switch machines off through IPMI, a smart plug or a cloud's API.
[Medik8s](https://www.medik8s.io) can. Use one of the two for lost nodes: with Medik8s,
leave `agent.fencing` off and reject Kuratio's proposals, or keep the domain `node` in
`observe`.
