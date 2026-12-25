# OVN-Kubernetes objects that are not in force

Part of the domain [`networking`](README.md). For OVN-Kubernetes, as OKD and OpenShift run it.

The API server takes these objects, and then a node cannot put them to work. Only their status
says so. All are reported, with the node and the reason in the evidence `problems`. Kuratio
changes nothing: the mistake is in the object.

| Check | Severity | Object | Effect |
| --- | --- | --- | --- |
| `networking-admin-policy-not-applied` | warning | AdminNetworkPolicy | Not enforced. OVN takes priorities from 0 to 99 only |
| `networking-baseline-policy-not-applied` | warning | BaselineAdminNetworkPolicy | Not enforced |
| `networking-egress-firewall-not-applied` | warning | EgressFirewall | Not enforced as written |
| `networking-egress-qos-not-applied` | info | EgressQoS | Packets are not marked as written |
| `networking-external-route-not-applied` | warning | AdminPolicyBasedExternalRoute | Traffic does not take the external gateway |
| `networking-user-network-not-created` | warning | UserDefinedNetwork | Its pods have no such network |
| `networking-cluster-user-network-not-created` | warning | ClusterUserDefinedNetwork | The same |

A primary network needs the label `k8s.ovn.org/primary-user-defined-network` on the namespace,
and OVN-Kubernetes lets you set it only when you create the namespace.

For an AdminNetworkPolicy that works, but blocks too much, see
[NetworkPolicies](network-policy.md). For EgressIPs and EgressServices see
[EgressIPs](egress-ip.md).

RouteAdvertisements and NetworkQoS are not checked: the test cluster does not have them.

## Tests

`openshift_test.go` in [`test/fault`](../../test/fault) (`make test-fault-okd`).
