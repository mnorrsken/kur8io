# Domain `networking`

Traffic into the cluster, and between its nodes.

- [Load balancers and BGP](load-balancer.md) (MetalLB, kube-vip)
- [Ingress, Gateway API and certificates](ingress.md) (Traefik, ingress-nginx, cert-manager)
- [The network between nodes](node-network.md)
- [Services](services.md): endpoints and stale connection tracking entries
- [NetworkPolicies](network-policy.md) that block DNS or the API

The pod network has its own domain, [`cni`](../cni/README.md), and so have the Service
rules on each node, [`kube-proxy`](../kube-proxy/README.md).

## Checks

| Check | Fault | For | Then |
| --- | --- | --- | --- |
| `networking-metallb-not-ready` | A speaker, controller or routing pod of MetalLB runs but is not ready | 4m | `networking-restart-metallb-pod` |
| `networking-kube-vip-no-leader` | No node holds the virtual IP of the control plane for 2 minutes | 1m | kube-vip runs on the last holder: `networking-restart-kube-vip`. Else: report |
| `networking-service-no-address` | A Service of type `LoadBalancer` has no address | 5m | report |
| `networking-service-not-announced` | MetalLB gave the Service an address, but no node announces it | 5m | report |
| `networking-metallb-config-invalid` | MetalLB says that its configuration is invalid | 5m | report |
| `networking-bgp-node-lost-sessions` | A node has no BGP session to a router that other nodes have one to | 5m | No session left on the node: `networking-restart-routing-pod`. Else: report |
| `networking-bgp-router-down` | No node has a BGP session to a router | 5m | report |
| `networking-frr-config-not-applied` | FRR on a node does not take its configuration | 5m | report |
| `networking-ingress-controller-not-ready` | A Traefik or ingress-nginx pod runs but is not ready | 3m | `networking-restart-ingress-controller` |
| `networking-gateway-not-programmed` | No controller took the Gateway, or it or a listener is not usable | 5m | report |
| `networking-route-not-programmed` | A Gateway refuses an HTTPRoute, or its Service is missing | 5m | report |
| `networking-certificate-not-renewed` | A cert-manager certificate is not ready, or should have been renewed an hour ago | 30m | report |
| `networking-node-unreachable` | A node cannot reach another one, or only one way | 5m | report |
| `networking-node-mtu` | Large packets to another node are lost | 10m | report |
| `networking-node-test-blocked` | The other nodes answer, but none of their agents: the test cannot run | 30m | report |
| `networking-conntrack-stale` | A node still sends a Service's UDP packets to a pod that is gone | 3m | `networking-flush-stale-conntrack` |
| `networking-endpoints-missing` | An infrastructure Service has ready pods, but no ready endpoint | 3m | report |
| `networking-endpoints-stale` | An EndpointSlice of an infrastructure Service has a pod that is gone | 3m | report |
| `networking-policy-blocks-dns` | A NetworkPolicy keeps infrastructure pods from the DNS server | 3m | report |
| `networking-policy-blocks-api` | A NetworkPolicy keeps infrastructure pods from the API servers | 3m | report |
| `networking-policy-blocks-dns-server` | The DNS server's own NetworkPolicy keeps pods out | 3m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `networking-restart-metallb-pod` | Deletes that one pod | low | 30m | no |
| `networking-restart-kube-vip` | Deletes the kube-vip pod on the last holder's node | low | 30m | no |
| `networking-restart-routing-pod` | Deletes the node's frr-k8s pod | low | 1h | no |
| `networking-restart-ingress-controller` | Deletes that one pod | low | 30m | no |
| `networking-flush-stale-conntrack` | Deletes those UDP connection tracking entries on the node | low | 30m | no |

A product that is not in the cluster is not checked: its checks pass.

## Tests

`metallb_test.go` and `ingress_test.go` in [`test/fault`](../../test/fault):
`make test-fault-networking`, on kind with MetalLB, a router (FRR) in a container next to
the nodes, Traefik and cert-manager. `node_network_test.go`,
`services_test.go` and `network_policy_test.go`: `make test-fault`.
