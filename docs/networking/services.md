# Services

Part of the domain [`networking`](README.md). kube-proxy itself is in the domain
[`kube-proxy`](../kube-proxy/README.md).

## UDP that still goes to a pod that is gone

The kernel remembers, for each sender, which pod a Service's packets go to: a connection
tracking entry. For UDP it forgets this only when the sender is quiet for a while (30 seconds
to 2 minutes). When the pod goes away, kube-proxy deletes the entry. If kube-proxy was down
or hung at that moment, the entry stays, and a sender that never pauses and keeps its port,
such as a syslog client, sends to nowhere.

`networking-conntrack-stale` finds these entries on each node, and
`networking-flush-stale-conntrack` deletes them. The sender's next packet then goes to a pod
that is there. The agent looks again right before it deletes, and it leaves alone:

- TCP and everything else that is not UDP;
- entries that do not belong to a Service's cluster address or load balancer address;
- a Service without a ready endpoint: there is no better pod to send to;
- a pod that is ending but is still in an EndpointSlice.

A cluster where Cilium replaces kube-proxy does not use this table for Services, so the
check finds nothing there. Node ports are not checked.

Both reading and deleting need the capability `NET_ADMIN`, the only one the agent has.
`agent.staleConntrack: false` takes it away and turns the check off.

By hand, on the node:

```sh
conntrack -L -p udp -d <address of the Service>
conntrack -D -p udp -d <address of the Service> -q <address of the client> -r <old address of the pod>
```

## Endpoints that are not written

An EndpointSlice says which pods are behind a Service. The kube-controller-manager writes it.
In the infrastructure namespaces, Kuratio reports:

- `networking-endpoints-missing`: the Service's pods are ready, but none of them is a ready
  endpoint. Nobody reaches the Service.
- `networking-endpoints-stale`: a slice still has a pod that is gone. A part of the
  connections fails.

Look at the log of the kube-controller-manager, and whether it runs with
`--controllers=...,-endpointslice-controller`. The domain
[`control-plane`](../control-plane/README.md) restarts it when it hangs.
