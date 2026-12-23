# Load balancers and BGP

Part of the domain [`networking`](README.md).

## What it needs

Nothing to turn on. Kuratio reads what MetalLB writes in the cluster:

| Check | Needs |
| --- | --- |
| Pods, Services without an address | Any MetalLB, in the namespace `metallb-system` |
| Services that nobody announces | `ServiceL2Status` and `ServiceBGPStatus` |
| An invalid configuration | `ConfigurationState` |
| BGP sessions | `BGPSessionState`: MetalLB in its FRR-K8s mode |
| The FRR configuration | `FRRNodeState`: the same mode |

A version that does not have one of these is not checked for it. The rules are tested
with MetalLB 0.16 and kube-vip 1.3.

`networking-service-no-address` works for any load balancer, also a cloud's.

## One node or the router

A BGP session that is down can be the node's fault or the router's. Kuratio looks at the
other nodes:

| What it sees | What it does |
| --- | --- |
| This node has no session, others have one to the same router | Restarts the node's routing pod |
| This node lost one session but has others | Reports: a restart would cut the good ones too |
| No node has a session to the router | One report for the cluster, no restart |

MetalLB updates the session states only about every two minutes, so a short interruption
is not seen.

## When it is reported

**A Service has no address.** The evidence names the pools that are full, and the pool or
address the Service asks for. Add addresses to the pool, delete a Service that is no
longer used, or correct the annotation. A Service with a `loadBalancerClass` waits for
the controller of that class.

**A Service is not announced.** The address is given out but nobody answers for it. The
pool needs an `L2Advertisement` or a `BGPAdvertisement`, and the node and interface
selectors in it must match a node. A Service without a ready pod is not announced
either; that is normal and not reported.

**The configuration is invalid.** The evidence has MetalLB's own message. Until it is
corrected MetalLB works on with the old configuration.

**No session to a router.** Look at the router first, then at the way to it: TCP port 179,
the AS numbers, the password. If the router was removed on purpose, delete its `BGPPeer`.

```sh
kubectl get bgpsessionstates.frrk8s.metallb.io -A
kubectl -n metallb-system exec ds/frr-k8s-daemon -c frr -- vtysh -c 'show bgp summary'
```

With the Helm chart the DaemonSet has another name, such as `metallb-frr-k8s`.

**FRR does not take its configuration.** The node goes on with the old one, or with none
after a restart. The evidence has FRR's message. A line in the `raw` part of an
`FRRConfiguration` can be wrong, or something on the node keeps FRR from its files, such
as AppArmor (`journalctl -k | grep DENIED`). Do not restart the pods on the other nodes
before this is solved: they may still run on a good configuration.

```sh
kubectl get frrnodestates.frrk8s.metallb.io <node> -o jsonpath='{.status.lastReloadResult}'
```

**Nobody holds the virtual IP.** The last holder's node has no kube-vip pod now, or
kube-vip is a static pod, which Kuratio does not restart. Look at the pods and at the
Lease:

```sh
kubectl -n kube-system get lease plndr-cp-lock -o yaml
```
