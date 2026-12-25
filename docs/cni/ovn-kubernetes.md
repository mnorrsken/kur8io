# OVN-Kubernetes

Part of the domain [`cni`](README.md). For OVN-Kubernetes as **OKD and OpenShift** run it:
namespace `openshift-ovn-kubernetes`, Open vSwitch (OVS) as systemd units on the node.
Tested on OKD 5.0 with one node.

Kuratio does not support OKD as a distribution yet. Its rules for the control plane, etcd,
DNS and certificates expect kubeadm or k3s, and some report faults on OKD that are none
(such as `control-plane-no-leader`). On OKD, put only the domain `cni` in `suggest` or
`enforce`, and also [`networking`](../networking/README.md) if you like. Leave the rest in
`observe`.

EgressIPs have a page of their own: [EgressIPs](../networking/egress-ip.md).

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `cni-ovn-node-health` | warning | A part of `ovnkube-node` hangs or lost its database (needs the plugin) | 3m | `cni-restart-ovnkube-node` |
| `cni-ovn-node-not-ready` | warning | An `ovnkube-node` pod runs but is not ready | 5m | `cni-restart-ovnkube-node-not-ready` |
| `cni-ovn-ports-out-of-sync` | warning | OVN has no port for a pod that runs on the node, or one for a pod that is gone (needs the plugin) | 5m | `cni-restart-ovnkube-node-ports` |
| `cni-ovn-control-plane-no-leader` | warning | Nobody renewed the control plane's Lease for 5 minutes | 1m | `cni-restart-ovnkube-control-plane` |
| `cni-ovn-vswitchd-down` | critical | `ovs-vswitchd.service` is not active on the node | 1m | report |
| `cni-ovn-ovsdb-down` | critical | `ovsdb-server.service` is not active on the node | 1m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `cni-restart-ovnkube-node` | Deletes the node's `ovnkube-node` pod | high | 30m | no |
| `cni-restart-ovnkube-node-not-ready` | Deletes that one pod | high | 30m | no |
| `cni-restart-ovnkube-node-ports` | Deletes the node's `ovnkube-node` pod | high | 1h | no |
| `cni-restart-ovnkube-control-plane` | Deletes the control-plane pods, one at a time | high | 1h | no |

All of them wait for approval. What a restart of `ovnkube-node` did on our test node, which
stayed Ready:

- **Running pods** kept their traffic to other pods, Services and the API, and from
  outside. New connections to the outside failed for about a second.
- **New pods** got no network until OVN's CNI file was back, after about 7 seconds. The
  `ovnkube-node` pod was fully ready after about 40.

The `ovnkube-node` runbooks do nothing while OVS is down on that node: a restart does
not help then.

## Turn on the plugin

```yaml
# Helm values
plugins:
  ovn:
    enabled: true
---
# Policy
spec:
  plugins:
    - name: ovn
```

It has four probes and no actions. It reads:

- the metrics that `ovnkube-node` serves on the node itself (`127.0.0.1:29103` and
  `127.0.0.1:29105`, values `plugins.ovn.ovnkubeMetrics` and `plugins.ovn.ovnMetrics`);
- the node's northbound database, `ovnnb_db.sock` in `/run/ovn-ic`
  (`plugins.ovn.databaseDir`). The socket would also take changes; the plugin only sends
  `select`;
- the health of the node's Multus daemon, on its socket in `/run/multus`
  (`plugins.ovn.multusDir`), see [Multus](multus.md);
- pods, namespaces, its Node and EgressIPs from the API.

The plugin is the only way to see a hung `northd`, `ovn-controller` or `ovnkube`. Their
containers have no liveness probe, so the pod looks fine and nobody restarts it. If a new
OVN version renames a metric that the plugin needs, the check says nothing instead of
reporting a fault.

### Allow the pods on OKD

Kuratio's pods use the host network and host folders. OKD allows that only with the
`privileged` SecurityContextConstraints. The chart does not set this, so do it by hand
before you install:

```sh
kubectl create namespace kur8io-system
kubectl label namespace kur8io-system pod-security.kubernetes.io/enforce=privileged
kubectl -n kur8io-system create rolebinding kur8io-privileged-scc \
  --clusterrole=system:openshift:scc:privileged \
  --serviceaccount=kur8io-system:kur8io \
  --serviceaccount=kur8io-system:kur8io-agent \
  --serviceaccount=kur8io-system:kur8io-plugin-ovn
```

The names are those of a release called `kur8io`.

## When it is reported

**OVS is down.** OVS carries the node's own address too. A restart that goes wrong cuts
the node off, so a human does it, best with a console at hand:

```sh
systemctl status ovs-vswitchd ovsdb-server
journalctl -u ovs-vswitchd -u ovsdb-server --since -1h
```

`cni-ovn-node-health` and `kube-proxy-service-unreachable` then report the same node too.
All three clear by themselves shortly after OVS is back.

**The node is still unhealthy after a restart.** The evidence `problems` names the part:

| Problem | Meaning | Look at |
| --- | --- | --- |
| `ovnkube` | The metrics do not answer | Container `ovnkube-controller` |
| `northbound` | `ovnkube` cannot write to the northbound database | Containers `ovnkube-controller`, `nbdb` |
| `northd` | `northd` is not active, or its copy is over 2 minutes late | Containers `northd`, `sbdb` |
| `ovn-daemons` | The metrics of the OVN daemons do not answer: `northd` or `ovn-controller` hangs | Containers `northd`, `ovn-controller` |
| `ovn-controller` | It is not connected to the southbound database | Containers `ovn-controller`, `sbdb` |

```sh
kubectl -n openshift-ovn-kubernetes get pods -o wide
kubectl -n openshift-ovn-kubernetes logs <ovnkube-node pod> -c northd --tail=50
```

**Ports out of sync after a restart.** Compare them by hand. The ports of pods are called
`<namespace>_<pod>`:

```sh
kubectl -n openshift-ovn-kubernetes exec <ovnkube-node pod> -c nbdb -- ovn-nbctl lsp-list <node>
```

**`node-network-not-ready` on OKD.** Nothing is restarted for it. The kubelet's CNI
configuration comes from Multus, so look there too (namespace `openshift-multus`, see
[Multus](multus.md)).

**Not found:** nodes that cannot reach each other. OVN-Kubernetes needs UDP port 6081
between the nodes.

## Tests

`ovn_test.go` and `openshift_test.go` in [`test/fault`](../../test/fault), on an OKD lab VM
(`make test-fault-okd`).
