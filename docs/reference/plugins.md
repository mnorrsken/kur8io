<!-- Made by `make reference` from pkg/catalog. Do not edit. -->

# Plugins

The probes and actions of the plugins that ship with Kuratio. A plugin works only when it is turned on in the Helm
values (`plugins.<name>.enabled`) and listed in the Policy's `spec.plugins`, with the actions it may run. What your
cluster runs is in the Policy's status:

```sh
kubectl get kuratiopolicy.kur8io.nlforge.se cluster -o jsonpath='{.status.plugins}' | jq
```

To make one, see [Build a plugin](../plugins.md).

Every probe has these fields in `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `ok` | bool | the probe's own idea of healthy |
| `error` | string | why not; empty when ok |
| `latencyMs` | int | how long the probe took |

A probe that names targets is judged once for each of them, and each gets its own incident. `result` is then about
that one target, and also has:

| Name | Type | Meaning |
| --- | --- | --- |
| `kind` | string | the target's kind |
| `namespace` | string | its namespace, empty without one |
| `name` | string | its name |

| Plugin | Scope | Probes | Actions |
| --- | --- | --- | --- |
| [`cilium`](#cilium) | `Node` | [`AgentHealth`](#agenthealth), [`NodeConnectivity`](#nodeconnectivity), [`EndpointRegeneration`](#endpointregeneration), [`MapPressure`](#mappressure) | - |
| [`flannel`](#flannel) | `Node` | [`Backend`](#backend) | - |
| [`ovn`](#ovn) | `Node` | [`NodeHealth`](#nodehealth), [`EgressIP`](#egressip), [`LogicalPorts`](#logicalports), [`Multus`](#multus) | - |
| [`ceph`](#ceph) | `Cluster` | [`Health`](#health), [`Daemons`](#daemons), [`Pools`](#pools) | [`RestartDaemon`](#restartdaemon) |
| [`cnpg`](#cnpg) | `Cluster` | [`Replicas`](#replicas), [`Clusters`](#clusters) | [`RestartReplica`](#restartreplica), [`RecreateReplica`](#recreatereplica) |

## cilium

Asks the Cilium agent on each node. Scope `Node`.

### AgentHealth

The state of the node's Cilium agent.

`ok` is true when: it answers, and its state and its connection to Kubernetes are Ok.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `reachable` | bool | the agent answers |
| `state` | string | such as Ok, Warning or Failure |
| `message` | string | what the agent says about it |
| `kubernetesState` | string | its connection to the API |
| `kvstoreState` | string | its connection to the key-value store, if it uses one |
| `healthState` | string | of cilium-health |
| `cniFileState` | string | of the CNI configuration it writes |
| `failingControllers` | int | background jobs that fail |
| `failingControllerNames` | list of strings | their names |
| `ipamUsed` | int | pod addresses in use |
| `ipamCapacity` | int | pod addresses of the node |
| `ipamUsedPercent` | double | the same in percent |

```yaml
source:
  type: Plugin
  plugin:
    plugin: cilium
    probe: AgentHealth
faultWhen: "!result.ok"
```

Built-in rules that use it: [`cni-cilium-agent-health`](../../charts/kur8io/rules/cni/cilium.yaml), [`cni-cilium-ipam-exhausted`](../../charts/kur8io/rules/cni/cilium.yaml).

### NodeConnectivity

What cilium-health last saw of the other nodes.

`ok` is true when: every node, and a pod address on it, answered.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `reachable` | bool | cilium-health answers |
| `nodes` | int | the nodes it knows |
| `unreachableNodes` | int | nodes that did not answer |
| `unreachableNodeNames` | list of strings | their names |
| `unreachableEndpoints` | int | nodes whose pod address did not answer |
| `unreachableEndpointNames` | list of strings | their names |
| `ageSeconds` | int | how old the answer is |

```yaml
source:
  type: Plugin
  plugin:
    plugin: cilium
    probe: NodeConnectivity
faultWhen: result.reachable && result.unreachableNodes > 0
```

Built-in rules that use it: [`cni-cilium-node-connectivity`](../../charts/kur8io/rules/cni/cilium.yaml).

### EndpointRegeneration

Whether the agent can write the network rules of the node's pods into the kernel.

`ok` is true when: no pod's last try failed.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `reachable` | bool | the agent answers |
| `endpoints` | int | the pods on the node |
| `failing` | int | how many failed |
| `failingNames` | list of strings | their names |
| `messages` | list of strings | the agent's errors |
| `mapFull` | bool | a failure is about a full policy map |

```yaml
source:
  type: Plugin
  plugin:
    plugin: cilium
    probe: EndpointRegeneration
faultWhen: result.failing > 0
```

Built-in rules that use it: [`cni-cilium-endpoint-regeneration`](../../charts/kur8io/rules/cni/cilium.yaml).

### MapPressure

How full Cilium's BPF maps are. Needs Cilium's Prometheus metrics.

`ok` is true when: every map is below 90%.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `metrics` | bool | false when Cilium's metrics are turned off |
| `fullest` | string | the fullest map |
| `maxPercent` | double | how full it is |
| `fullMaps` | list of strings | the maps at 90% or more |

```yaml
source:
  type: Plugin
  plugin:
    plugin: cilium
    probe: MapPressure
faultWhen: result.metrics && result.maxPercent >= 95.0
```

Built-in rules that use it: [`cni-cilium-map-pressure`](../../charts/kur8io/rules/cni/cilium.yaml).

## flannel

Looks at Flannel's files, interface and routes on each node. Scope `Node`.

### Backend

Flannel's subnet file, its interface and a route to the pods of each other node.

`ok` is true when: all of them are there and fit together.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `subnetFile` | bool | Flannel's subnet file is there |
| `network` | string | the pods' network |
| `subnet` | string | the node's part of it |
| `mtu` | int | the MTU in the file |
| `backend` | string | such as vxlan |
| `interface` | string | such as flannel.1; empty for a backend without one |
| `interfaceUp` | bool | it is up |
| `interfaceMTU` | int | its MTU |
| `mtuMismatch` | bool | it is not the one in the file |
| `routesChecked` | bool | the routes were looked at |
| `peers` | int | pod ranges of other nodes |
| `missingRoutes` | list of strings | nodes without a route |
| `nodesError` | string | why the Nodes could not be read |

```yaml
source:
  type: Plugin
  plugin:
    plugin: flannel
    probe: Backend
faultWhen: "!result.ok"
```

Built-in rules that use it: [`cni-flannel-backend`](../../charts/kur8io/rules/cni/flannel.yaml).

## ovn

Reads OVN-Kubernetes' metrics and database on each node, and asks Multus. Scope `Node`.

### NodeHealth

The node's OVN daemons.

`ok` is true when: ovnkube answers and writes, northd is active, and ovn-controller is connected.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `reachable` | bool | ovnkube answers |
| `nbAgeSeconds` | int | since ovnkube last wrote to the northbound database |
| `sbLagSeconds` | int | how far the southbound database is behind |
| `controllerConnected` | bool | ovn-controller is connected to its database |
| `northdStatus` | string | active, paused or unknown |
| `problems` | list of strings | the parts that do not work |

```yaml
source:
  type: Plugin
  plugin:
    plugin: ovn
    probe: NodeHealth
faultWhen: "!result.ok"
```

Built-in rules that use it: [`cni-ovn-node-health`](../../charts/kur8io/rules/cni/ovn-kubernetes.yaml).

### EgressIP

Whether OVN on the node has what the EgressIPs need.

`ok` is true when: nothing is missing.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `checked` | int | how much was compared |
| `podCount` | int | pods that something is missing for |
| `pods` | list of strings | the first of them |
| `egressIPs` | list of strings | the EgressIPs |
| `missing` | list of strings | what is missing |
| `nodeAddressCount` | int | pods whose traffic leaves with the node's address |

```yaml
source:
  type: Plugin
  plugin:
    plugin: ovn
    probe: EgressIP
faultWhen: "!result.ok"
```

Built-in rules that use it: [`networking-egressip-not-applied`](../../charts/kur8io/rules/networking/egress-ip.yaml).

### LogicalPorts

Whether OVN on the node has a port for each running pod, and none for a pod that is gone.

`ok` is true when: both are so.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `checked` | int | how much was compared |
| `missingCount` | int | pods without a port |
| `missing` | list of strings | the first of them |
| `staleCount` | int | ports of pods that are gone |
| `stale` | list of strings | the first of them |

```yaml
source:
  type: Plugin
  plugin:
    plugin: ovn
    probe: LogicalPorts
faultWhen: result.missingCount > 0
```

Built-in rules that use it: [`cni-ovn-ports-out-of-sync`](../../charts/kur8io/rules/cni/ovn-kubernetes.yaml).

### Multus

Whether the node's Multus daemon answers. New pods wait for it.

`ok` is true when: it answers, or the node has none.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `installed` | bool | the node has a Multus socket |

```yaml
source:
  type: Plugin
  plugin:
    plugin: ovn
    probe: Multus
faultWhen: "!result.ok"
```

Built-in rules that use it: [`cni-multus-not-answering`](../../charts/kur8io/rules/cni/multus.yaml).

## ceph

Reads the state of a Ceph cluster that Rook runs. Scope `Cluster`.

### Health

What Ceph says about itself.

`ok` is true when: it says HEALTH_OK.

Targets: each `CephCluster` it names.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `health` | string | HEALTH_OK, HEALTH_WARN or HEALTH_ERR |
| `checks` | list of strings | the names of its active health checks |
| `messages` | list of strings | what they say |

```yaml
source:
  type: Plugin
  plugin:
    plugin: ceph
    probe: Health
    scope: Cluster
faultWhen: result.health == 'HEALTH_ERR'
```

Built-in rules that use it: [`storage-ceph-health`](../../charts/kur8io/rules/storage/ceph.yaml).

### Daemons

The OSDs that are down, the monitors out of quorum, and those that keep crashing.

`ok` is true when: there are none.

Targets: each `Deployment` it names.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `node` | string | the node of its pod |
| `daemon` | string | such as osd.3 |
| `type` | string | osd or mon |
| `up` | bool | Ceph has it up |
| `flapping` | bool | it is up only for a moment between two crashes |
| `in` | bool | an OSD that holds data |
| `pod` | string | its pod |
| `podState` | string | what its container does |
| `crashed` | bool | its container has crashed |
| `safe` | bool | Ceph can do without it |
| `unsafeReason` | string | why not |

```yaml
source:
  type: Plugin
  plugin:
    plugin: ceph
    probe: Daemons
    scope: Cluster
faultWhen: "!result.up"
```

Built-in rules that use it: [`storage-ceph-daemon-down`](../../charts/kur8io/rules/storage/ceph.yaml).

### Pools

Every pool: how full it is, and its placement groups.

`ok` is true when: Ceph's numbers could be read.

Targets: each `CephPool` it names.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `percentUsed` | double | how full it is |
| `pgTotal` | int | placement groups |
| `pgActive` | int | those that serve data |
| `pgStale` | int | those that no OSD reports |
| `pgClean` | int | those with all copies |
| `pgUndersized` | int | those with too few copies |
| `pgDegraded` | int | those with copies that are behind |

```yaml
source:
  type: Plugin
  plugin:
    plugin: ceph
    probe: Pools
    scope: Cluster
faultWhen: result.percentUsed > 85.0
```

Built-in rules that use it: [`storage-ceph-pool-near-full`](../../charts/kur8io/rules/storage/ceph.yaml), [`storage-ceph-pgs-stuck`](../../charts/kur8io/rules/storage/ceph.yaml).

### RestartDaemon

Deletes the pod of an OSD or monitor that has crashed.

Works on: the daemon's Deployment, as the probe Daemons names it. Least risk: `low`.

- Only while Ceph has the daemon down and all data stays available without it, and for a monitor while the others keep quorum.

```yaml
action:
  type: Plugin
  plugin:
    plugin: ceph
    action: RestartDaemon
    scope: Cluster
```

Built-in rules that use it: [`storage-ceph-restart-daemon`](../../charts/kur8io/rules/storage/ceph.yaml).

## cnpg

Looks at PostgreSQL clusters that CloudNativePG runs. Scope `Cluster`.

### Replicas

The replicas that get no WAL from their primary and do not catch up.

`ok` is true when: there are none.

Targets: each `Pod` it names.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `node` | string | the pod's node |
| `cluster` | string | its Cluster |
| `broken` | bool | always true when it is there |
| `state` | string | such as crashing or not-streaming |
| `reason` | string | why its data is of no use: damaged, outdated, diverged or empty; empty text when it still may be |
| `detail` | string | what was seen, such as a line of its log |
| `safe` | bool | the primary and the cluster allow a repair |
| `unsafeReason` | string | why not |
| `waiting` | string | other broken replicas of the cluster that have to wait |

- For a replica that the plugin does not judge there are only cluster and node, with unknown or later. Test with has(result.broken).

```yaml
source:
  type: Plugin
  plugin:
    plugin: cnpg
    probe: Replicas
    scope: Cluster
faultWhen: has(result.broken) && result.broken
```

Built-in rules that use it: [`database-cnpg-replica-broken`](../../charts/kur8io/rules/database/cnpg.yaml).

### Clusters

Every Cluster that is not hibernated.

`ok` is true when: the Clusters could be read.

Targets: each `Cluster` it names.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `phase` | string | as CloudNativePG calls it |
| `phaseReason` | string | why |
| `blocked` | bool | it needs a human |
| `primary` | string | the pod of the primary |
| `primaryProblem` | string | what is wrong with it, empty when nothing |
| `instances` | int | how many there should be |
| `readyInstances` | int | how many are ready |
| `archivingProblem` | string | why WAL archiving fails, empty when it does not |
| `backupProblem` | string | why the last backup failed, empty when it did not |

```yaml
source:
  type: Plugin
  plugin:
    plugin: cnpg
    probe: Clusters
    scope: Cluster
faultWhen: result.primaryProblem != ''
```

Built-in rules that use it: [`database-cnpg-no-primary`](../../charts/kur8io/rules/database/cnpg.yaml), [`database-cnpg-blocked`](../../charts/kur8io/rules/database/cnpg.yaml), [`database-cnpg-instances-missing`](../../charts/kur8io/rules/database/cnpg.yaml), [`database-cnpg-archiving-failing`](../../charts/kur8io/rules/database/cnpg.yaml), [`database-cnpg-backup-failed`](../../charts/kur8io/rules/database/cnpg.yaml).

### RestartReplica

Deletes the pod of a replica that gets no WAL. Its volumes stay.

Works on: the replica's Pod. Least risk: `low`.

- Never a primary, and only while the primary is healthy.

```yaml
action:
  type: Plugin
  plugin:
    plugin: cnpg
    action: RestartReplica
    scope: Cluster
```

Built-in rules that use it: [`database-cnpg-restart-replica`](../../charts/kur8io/rules/database/cnpg.yaml).

### RecreateReplica

Has the CloudNativePG operator delete the replica with its volumes and copy the primary again.

Works on: the replica's Pod. Least risk: `high`.

Parameters, under `action.plugin.params`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `reason` | string | **required** | damaged, outdated or diverged: what must be wrong with the data |

- Never a primary, and only while the primary is healthy.
- Only if the plugin finds the same reason again right before.

```yaml
action:
  type: Plugin
  plugin:
    plugin: cnpg
    action: RecreateReplica
    scope: Cluster
    params:
      reason: damaged
```

Built-in rules that use it: [`database-cnpg-recreate-damaged-replica`](../../charts/kur8io/rules/database/cnpg.yaml), [`database-cnpg-recreate-outdated-replica`](../../charts/kur8io/rules/database/cnpg.yaml), [`database-cnpg-recreate-diverged-replica`](../../charts/kur8io/rules/database/cnpg.yaml).
