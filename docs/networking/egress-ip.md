# EgressIPs

Part of the domain [`networking`](README.md). For OVN-Kubernetes, as OKD and OpenShift run it.
Tested on OKD 5.0 with one node.

An EgressIP gives the traffic that some pods send out of the cluster a fixed address. When it
fails, the pods mostly still reach the outside, but **with the address of their node**. Then a
firewall outside blocks them, or their traffic is seen as that of every other pod on the node.
Nothing in the cluster fails, so nobody notices.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `networking-egressip-not-assigned` | warning | No node holds an address of the EgressIP (IPv4 and IPv6 count on their own) | 2m | report |
| `networking-egressip-partly-assigned` | warning | Some of its addresses are not held. The traffic uses the others | 5m | report |
| `networking-egressip-not-applied` | warning | The status says that it is assigned, but OVN on a node does not use it (needs the plugin) | 3m | `networking-restart-ovnkube-node-egressip` |
| `networking-egress-service-no-node` | warning | An EgressService has no node, so its pods leave with their node's address too | 3m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `networking-restart-ovnkube-node-egressip` | Deletes the node's `ovnkube-node` pod, which writes everything again when it starts | high | 30m | no |

It waits for approval. What such a restart does to other traffic is on the page
[OVN-Kubernetes](../cni/ovn-kubernetes.md#runbooks). Kuratio never sets a label on a node and
never changes an EgressIP.

## Assigned, but not applied

This is the hard one to see: `kubectl get egressip` shows a node, and still the traffic leaves
with the wrong address. The [OVN plugin](../cni/ovn-kubernetes.md#turn-on-the-plugin) compares,
on each node, what the API says with OVN's northbound database:

- for each pod on the node: the policy that sends its traffic to the egress node;
- for each pod in the cluster that leaves through this node: the translation to the EgressIP.

The incident is on the node that lacks something. Its evidence:

| Evidence | Meaning |
| --- | --- |
| `egress-ips`, `pods` | What is affected (at most 10 names) |
| `missing` | `policy`, `address translation`, or both |
| `leave-with-the-node-address` | How many of the pods leave with the node's address. The others get no answer at all |

To look by hand:

```sh
kubectl -n openshift-ovn-kubernetes exec <ovnkube-node pod> -c nbdb -- \
  ovn-nbctl find NAT logical_ip=<pod IP>
kubectl -n openshift-ovn-kubernetes exec <ovnkube-node pod> -c nbdb -- \
  ovn-nbctl find Logical_Router_Policy priority=100
```

## When it is reported

**Not assigned.** The evidence `egress-nodes` lists the nodes that may hold one, and `reason`
has OVN-Kubernetes' own events:

| Cause | What to do |
| --- | --- |
| No node has the label | `kubectl label node <node> k8s.ovn.org/egress-assignable=` |
| No labelled node is ready or can be reached | Repair the node, or label another one |
| The address is not in the network of a labelled node | Use an address of that network |
| `EgressIPConflict`: a node has the address itself | Use another address |

**Partly assigned.** A node holds at most one address of an EgressIP. Label more nodes, or
give it fewer addresses.

## What it does not see

- Pods in a namespace with a primary network of its own (UserDefinedNetwork): OVN does it
  differently there.
- An address on another network card than the node's main one is translated by the node's
  kernel. There only the policy is checked.
- A pod that two EgressIPs select: OVN uses one of them, and which one is not defined. The
  check looks only for a policy of either.
- A pod is checked two minutes after its start.
- What happens to the packets outside the node, such as another machine with the same address.

## Tests

`openshift_test.go` in [`test/fault`](../../test/fault) (`make test-fault-okd`). It looks from
outside which address the traffic has. Two free addresses in the node's network are needed:
`OKD_LAB_EGRESS_IP` and `OKD_LAB_EGRESS_IP2`.
