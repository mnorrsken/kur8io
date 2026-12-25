# Flannel

Part of the domain [`cni`](README.md). Works for Flannel as a DaemonSet
(`kube-flannel`) and for the Flannel built into k3s.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `cni-flannel-not-ready` | warning | A Flannel pod runs but is not ready | 3m | `cni-restart-flannel-not-ready` |
| `cni-flannel-backend` | critical | Flannel's setup on the node is broken (needs the plugin) | 2m | `cni-restart-flannel-pod`, on k3s `cni-restart-k3s-agent` or `cni-restart-k3s-server`. MTU: report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `cni-restart-flannel-not-ready` | Deletes that one Flannel pod | low | 30m | no |

The other runbooks are on the [domain page](README.md#runbooks).

## Turn on the plugin

```yaml
# Helm values
plugins:
  flannel:
    enabled: true
---
# Policy
spec:
  plugins:
    - name: flannel
```

It has checks only, no actions. On each node it looks at:

- the subnet file `/run/flannel/subnet.env`;
- the interface of the backend (`flannel.1`, `flannel-wg` or `flannel0`): is it there,
  and is it up;
- the routes to the pod ranges of all other nodes;
- the MTU of the interface against the one in the subnet file.

It reads Node objects from the API. While the API is down it does not check routes.

## When it is reported

**MTU mismatch** (evidence `mtu-mismatch: true`). Small packets pass and large ones
disappear, so connections open and then hang. Somebody has to choose the right MTU:
the MTU of the nodes' network minus what the tunnel needs (50 bytes for VXLAN). Set it
in Flannel's configuration, or fix the interface, and restart Flannel.

**A route is still missing after a restart.** The evidence names it in `missing-routes`.
Check that the other node has a pod range (`kubectl get node <node> -o
jsonpath='{.spec.podCIDR}'`), and that UDP port 8472 (VXLAN) is open between the nodes.
