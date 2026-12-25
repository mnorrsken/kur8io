# Domain `networking`

Traffic into the cluster, and between its nodes.

- [Load balancers and BGP](load-balancer.md) (MetalLB, kube-vip)
- [Ingress, Gateway API and certificates](ingress.md) (Traefik, ingress-nginx, cert-manager)
- [The network between nodes](node-network.md)
- [Services](services.md): endpoints and stale connection tracking entries
- [NetworkPolicies](network-policy.md) that block DNS or the API
- [EgressIPs](egress-ip.md) (OKD, OpenShift): traffic that leaves with the node's address
- [OVN-Kubernetes objects](ovn-objects.md) that are not in force (OKD, OpenShift)

The pod network has its own domain, [`cni`](../cni/README.md), and so have the Service
rules on each node, [`kube-proxy`](../kube-proxy/README.md).

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `networking-metallb-not-ready` | warning | A speaker, controller or routing pod of MetalLB runs but is not ready | 4m | `networking-restart-metallb-pod` |
| `networking-kube-vip-no-leader` | critical | No node holds the virtual IP of the control plane for 2 minutes | 1m | kube-vip runs on the last holder: `networking-restart-kube-vip`. Else: report |
| `networking-service-no-address` | warning | A Service of type `LoadBalancer` has no address | 5m | report |
| `networking-service-not-announced` | critical | MetalLB gave the Service an address, but no node announces it | 5m | report |
| `networking-metallb-config-invalid` | warning | MetalLB says that its configuration is invalid | 5m | report |
| `networking-bgp-node-lost-sessions` | warning | A node has no BGP session to a router that other nodes have one to | 5m | No session left on the node: `networking-restart-routing-pod`. Else: report |
| `networking-bgp-router-down` | critical | No node has a BGP session to a router | 5m | report |
| `networking-frr-config-not-applied` | warning | FRR on a node does not take its configuration | 5m | report |
| `networking-ingress-controller-not-ready` | warning | A Traefik or ingress-nginx pod runs but is not ready | 3m | `networking-restart-ingress-controller` |
| `networking-openshift-router-not-ready` | warning | A router pod of OKD or OpenShift runs but is not ready | 3m | report |
| `networking-openshift-route-not-admitted` | warning | A router refuses a Route, such as one whose host is taken | 5m | report |
| `networking-gateway-not-programmed` | warning | No controller took the Gateway, or it or a listener is not usable | 5m | report |
| `networking-route-not-programmed` | warning | A Gateway refuses an HTTPRoute, or its Service is missing | 5m | report |
| `networking-certificate-not-renewed` | warning | A cert-manager certificate is not ready, or should have been renewed an hour ago | 30m | report |
| `networking-cert-manager-hung` | warning | The leader of cert-manager's controller or cainjector runs, but has not renewed its Lease for 5 minutes | 1m | `networking-restart-cert-manager` |
| `networking-cert-manager-cannot-start` | warning | A pod of cert-manager crashes again and again, or never starts | 10m | report |
| `networking-issuer-not-ready`, `networking-clusterissuer-not-ready` | warning | An Issuer or ClusterIssuer is not ready | 10m | report |
| `networking-node-unreachable` | critical | A node cannot reach another one, or only one way | 5m | report |
| `networking-node-mtu` | critical | Large packets to another node are lost | 10m | report |
| `networking-node-test-blocked` | info | The other nodes answer, but none of their agents: the test cannot run | 30m | report |
| `networking-conntrack-stale` | warning | A node still sends a Service's UDP packets to a pod that is gone | 3m | `networking-flush-stale-conntrack` |
| `networking-endpoints-missing` | critical | An infrastructure Service has ready pods, but no ready endpoint | 3m | report |
| `networking-endpoints-stale` | warning | An EndpointSlice of an infrastructure Service has a pod that is gone | 3m | report |
| `networking-egressip-not-assigned` | warning | No node holds an EgressIP: traffic leaves with the node's address | 2m | report |
| `networking-egressip-partly-assigned` | warning | Some addresses of an EgressIP are not held | 5m | report |
| `networking-egressip-not-applied` | warning | An EgressIP is assigned, but OVN on a node does not use it (needs the OVN plugin) | 3m | `networking-restart-ovnkube-node-egressip` |
| `networking-egress-service-no-node` | warning | An EgressService has no node | 3m | report |
| Seven checks `networking-…-not-applied` and `-not-created` | warning, one info | OVN-Kubernetes refuses an object, see [the list](ovn-objects.md) | 3m | report |
| `networking-policy-blocks-dns` | warning | A NetworkPolicy keeps infrastructure pods from the DNS server | 3m | report |
| `networking-policy-blocks-api` | warning | A NetworkPolicy keeps infrastructure pods from the API servers | 3m | report |
| `networking-policy-blocks-dns-server` | critical | The DNS server's own NetworkPolicy keeps pods out | 3m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `networking-restart-metallb-pod` | Deletes that one pod | low | 30m | no |
| `networking-restart-kube-vip` | Deletes the kube-vip pod on the last holder's node | low | 30m | no |
| `networking-restart-routing-pod` | Deletes the node's frr-k8s pod | low | 1h | no |
| `networking-restart-ingress-controller` | Deletes that one pod | low | 30m | no |
| `networking-restart-cert-manager` | Deletes that one pod | low | 30m | no |
| `networking-restart-ovnkube-node-egressip` | Deletes the node's `ovnkube-node` pod | high | 30m | no |
| `networking-flush-stale-conntrack` | Deletes those UDP connection tracking entries on the node | low | 30m | no |

A product that is not in the cluster is not checked: its checks pass.

## Tests

`metallb_test.go` and `ingress_test.go` in [`test/fault`](../../test/fault):
`make test-fault-networking`, on kind with MetalLB, a router (FRR) in a container next to
the nodes, Traefik and cert-manager. `platform_test.go`: `make test-fault-platform`, on kind with
cert-manager and an ACME server. `node_network_test.go`,
`services_test.go` and `network_policy_test.go`: `make test-fault`. `openshift_test.go`:
`make test-fault-okd`, on an OKD lab VM.
