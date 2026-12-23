# The network between nodes

Part of the domain [`networking`](README.md).

## How it is tested

Every minute the agent on each node sends UDP packets to the agents on the others: small
ones, and ones as large as the network card allows. They go over the nodes' own network,
from the `InternalIP` of one node to that of another. The pod network is not used and no
pods are added.

| What it sees | What it means |
| --- | --- |
| Nothing comes back, and the kubelet's port does not answer either | The nodes cannot reach each other |
| The same, but the other node's packets do arrive | One direction is broken: this node's packets get lost |
| Small packets arrive, large ones do not, and no router says why | The MTU is wrong somewhere on the way |
| The node answers, but not its agent | The agent is down there, or a firewall is in the way: not a fault of the network |

Each node reports its own side, so a broken direction is in the incident of the node whose
packets get lost. Nodes that are not Ready or in maintenance are left out. In a cluster with
more than 51 nodes, each one tests the 50 that come after it by name.

## The port

The agents use UDP port 8084 on the node's own address (`agent.nodeNetworkPort`; `0` turns
the test off). Open it between the nodes when they have a firewall. If it stays closed,
`networking-node-test-blocked` says so after 30 minutes, and the other two checks see
nothing.

The agent answers the nodes of the cluster only, and its answer is never larger than the
question.

## When it is reported

Kuratio repairs nothing here: the cause is outside the cluster.

**Nodes cannot reach each other.** Compare the incidents: when all nodes report the same
one, look at that node's cable, switch port and firewall. When two groups of nodes do not
see each other, look at what is between them.

**Large packets are lost.** The evidence has the size that is lost and one that arrives.
Set the same MTU on every node and switch port on the way. Until then connections open but
hang when data flows. If the pod network uses a tunnel (VXLAN, WireGuard), its MTU must be
smaller than the nodes' by the size of the tunnel's header.

```sh
ip link show                                 # the MTU of each network card
ping -M do -s 1472 <address of the node>     # 1472 + 28 = 1500 bytes, not split
```
