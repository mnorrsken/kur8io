<!-- Made by `make reference` from pkg/catalog. Do not edit. -->

# Node probes

What a `KuratioCheck` with source `Node` can ask. The [node agent](../../README.md#how-it-works) runs them on every node,
or on those that `nodeSelector` picks. How to write a check is in
[Write your own checks and runbooks](../write-rules.md).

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

| Probe | What it does |
| --- | --- |
| [`HTTP`](#http) | Sends a GET to a URL from the node |
| [`TCP`](#tcp) | Opens a TCP connection from the node and closes it |
| [`DNS`](#dns) | Looks up a name from the node |
| [`SystemdUnit`](#systemdunit) | Reads the state of a systemd service |
| [`KubeletHealthz`](#kubelethealthz) | Asks the kubelet's health page on the node |
| [`ContainerRuntime`](#containerruntime) | Asks containerd or CRI-O for its state |
| [`CNIConfig`](#cniconfig) | Reads the CNI configuration that the container runtime uses |
| [`Memory`](#memory) | Reads the node's memory and how long programs wait for it |
| [`NodeFilesystems`](#nodefilesystems) | Asks the kubelet how full its own disk and the disk with the images are |
| [`VolumeStats`](#volumestats) | Asks the kubelet how full the volume claims on the node are |
| [`VolumeMounts`](#volumemounts) | Finds volumes whose filesystem failed: it turned read-only, or ext4 has counted errors |
| [`ContainerLogs`](#containerlogs) | Adds up the log files of each pod on the node |
| [`KernelLimits`](#kernellimits) | Reads how much of the kernel's limits the node uses |
| [`TimeSync`](#timesync) | Finds the time service, and compares the node's clock with the API servers on other nodes |
| [`CPUThrottling`](#cputhrottling) | Reads how often containers with a CPU limit had to wait for it, in the infrastructure namespaces |
| [`NodeNetwork`](#nodenetwork) | Sends small and large packets to the agents on the other nodes |
| [`StaleConntrack`](#staleconntrack) | Finds UDP connection tracking entries that still send a Service's packets to a pod that is gone |
| [`AgentChecks`](#agentchecks) | Asks the agent which of its own checks have no answer on the node: a probe or a plugin that cannot read what it needs, or an expression that fails |
| [`ServiceProxy`](#serviceproxy) | Connects to the API through its Service address and directly, to see whether kube-proxy, or what replaces it, works on the node |
| [`HostLocalIPAM`](#hostlocalipam) | Reads the pod addresses that the host-local plugin gave out (Flannel, kindnet, bridge) |
| [`Certificates`](#certificates) | Reads when the certificates of the kubelet, the control plane and etcd on the node expire |
| [`APIServerReadyz`](#apiserverreadyz) | Asks the node's own API server whether it is ready |
| [`APIServerFlowControl`](#apiserverflowcontrol) | Reads how many requests the node's own API server turned away because it was too busy |
| [`APIServerStorage`](#apiserverstorage) | Reads how large the objects are that the node's own API server stores |
| [`Etcd`](#etcd) | Asks the node's own etcd member for its health and numbers |

## HTTP

Sends a GET to a URL from the node.

`ok` is true when: the status is 200 to 299.

Parameters, under `spec.source.node`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `url` | string | **required** | http or https; the certificate must be one the agent's image trusts |

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `statusCode` | int | 0 without an answer |
| `body` | string | the first 256 bytes |

```yaml
source:
  type: Node
  node:
    probe: HTTP
    url: http://127.0.0.1:9100/metrics
faultWhen: "!result.ok"
```

## TCP

Opens a TCP connection from the node and closes it.

`ok` is true when: it opened.

Parameters, under `spec.source.node`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `address` | string | **required** | host:port |

```yaml
source:
  type: Node
  node:
    probe: TCP
    address: 127.0.0.1:22
faultWhen: "!result.ok"
```

## DNS

Looks up a name from the node.

`ok` is true when: the name has at least one address.

Parameters, under `spec.source.node`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `dnsName` | string | **required** | the name |
| `dnsServer` | string | - | host:port of the server to ask; without it the node's own resolver |

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `addresses` | list of strings | what the name resolved to |

```yaml
source:
  type: Node
  node:
    probe: DNS
    dnsName: registry.example.com
faultWhen: "!result.ok"
```

## SystemdUnit

Reads the state of a systemd service. It can look at any service; the action RestartSystemdUnit restarts only a few.

`ok` is true when: the unit is loaded and active.

Parameters, under `spec.source.node`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `unit` | string | **required** | the name, ending in .service |

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `loadState` | string | such as loaded or not-found |
| `activeState` | string | such as active, failed or activating |
| `subState` | string | such as running or dead |

```yaml
source:
  type: Node
  node:
    probe: SystemdUnit
    unit: chrony.service
faultWhen: "!result.ok"
```

Built-in rules that use it: [`cni-ovn-vswitchd-down`](../../charts/kur8io/rules/cni/ovn-kubernetes.yaml), [`cni-ovn-ovsdb-down`](../../charts/kur8io/rules/cni/ovn-kubernetes.yaml).

## KubeletHealthz

Asks the kubelet's health page on the node.

`ok` is true when: it answers ok.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `statusCode` | int | 0 without an answer |
| `body` | string | the first 256 bytes |

```yaml
source:
  type: Node
  node:
    probe: KubeletHealthz
faultWhen: "!result.ok"
```

Built-in rules that use it: [`node-kubelet-healthz`](../../charts/kur8io/rules/node/kubelet.yaml).

## ContainerRuntime

Asks containerd or CRI-O for its state.

`ok` is true when: the runtime says that it is ready.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `socket` | string | the socket it was asked on |
| `runtimeName` | string | such as containerd |
| `runtimeVersion` | string | its version |
| `runtimeReady` | bool | the runtime is ready |
| `networkReady` | bool | the runtime has a working CNI setup; ok does not depend on it |

```yaml
source:
  type: Node
  node:
    probe: ContainerRuntime
faultWhen: "!result.ok"
```

Built-in rules that use it: [`node-container-runtime`](../../charts/kur8io/rules/node/runtime.yaml).

## CNIConfig

Reads the CNI configuration that the container runtime uses.

`ok` is true when: the file in use can be read and names a plugin.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `dir` | string | the folder |
| `files` | list of strings | the configuration files in it; the first is in use |
| `name` | string | the network's name |
| `plugins` | list of strings | the types of the plugins, such as cilium-cni |

```yaml
source:
  type: Node
  node:
    probe: CNIConfig
faultWhen: "!result.ok"
```

## Memory

Reads the node's memory and how long programs wait for it.

`ok` is true when: the memory could be read; it says nothing about how much is left.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `memTotalBytes` | int | all memory |
| `memAvailableBytes` | int | what programs can still get |
| `availablePercent` | double | the same in percent |
| `pressureAvailable` | bool | the kernel measures memory pressure; without it the numbers below are 0 |
| `pressureSomeAvg10` | double | percent of the last 10 seconds in which some program waited for memory |
| `pressureSomeAvg60` | double | the same for the last minute |
| `pressureFullAvg10` | double | percent of the last 10 seconds in which every program waited |
| `pressureFullAvg60` | double | the same for the last minute |

```yaml
source:
  type: Node
  node:
    probe: Memory
faultWhen: result.availablePercent < 5.0
```

Built-in rules that use it: [`node-memory-exhausted`](../../charts/kur8io/rules/node/memory.yaml).

## NodeFilesystems

Asks the kubelet how full its own disk and the disk with the images are.

`ok` is true when: the kubelet answered.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `node` | map | the kubelet's disk: capacityBytes, availableBytes, usedPercent, inodes, inodesUsedPercent and fullInSeconds (-1 when it is not filling up) |
| `image` | map | the disk with the images, the same fields |
| `shared` | bool | both are the same disk |
| `journalBytes` | int | the size of the systemd journal |
| `largestLogs` | list of strings | the pods with the most logs |

- When the probe fails the fields are missing, and the check is an error: the incident stays as it is.

```yaml
source:
  type: Node
  node:
    probe: NodeFilesystems
    timeout: 10s
faultWhen: has(result.node) && result.node.usedPercent > 85.0
```

Built-in rules that use it: [`capacity-image-filesystem-filling`](../../charts/kur8io/rules/capacity/disk.yaml), [`capacity-node-filesystem-filling`](../../charts/kur8io/rules/capacity/disk.yaml).

## VolumeStats

Asks the kubelet how full the volume claims on the node are.

`ok` is true when: the kubelet answered.

Targets: each `PersistentVolumeClaim` it names.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `pods` | list of strings | the pods on this node that use it |
| `capacityBytes` | int | its size |
| `usedBytes` | int | used space |
| `availableBytes` | int | free space |
| `usedPercent` | double | of used plus free, as df counts |
| `inodes` | int | its inodes, 0 when unknown |
| `inodesUsed` | int | those in use |
| `inodesUsedPercent` | double | the same in percent |
| `fullInSeconds` | int | when it is full at the speed of the last 30 to 60 minutes; -1 when it is not filling up |

- Kubelets refresh these numbers about once a minute.

```yaml
source:
  type: Node
  node:
    probe: VolumeStats
    timeout: 10s
faultWhen: result.usedPercent > 90.0
```

Built-in rules that use it: [`storage-volume-nearly-full`](../../charts/kur8io/rules/storage/capacity.yaml).

## VolumeMounts

Finds volumes whose filesystem failed: it turned read-only, or ext4 has counted errors.

`ok` is true when: no volume has failed.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `volumes` | int | how many volumes the node has |
| `failed` | list of maps | the first 20 that failed: mountPoint, source, fsType, podUID, volume, reason (read-only or errors), errors (how many), firstError (when) |
| `failedCount` | int | how many failed |

```yaml
source:
  type: Node
  node:
    probe: VolumeMounts
faultWhen: "!result.ok"
```

Built-in rules that use it: [`storage-volume-filesystem-error`](../../charts/kur8io/rules/storage/filesystem.yaml).

## ContainerLogs

Adds up the log files of each pod on the node.

`ok` is true when: the log folder could be read.

Targets: each `Pod` it names.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `bytes` | int | all logs of the pod |
| `container` | string | the container with the most |
| `containerBytes` | int | its logs |

```yaml
source:
  type: Node
  node:
    probe: ContainerLogs
    timeout: 10s
faultWhen: result.bytes > 2147483648
```

Built-in rules that use it: [`capacity-container-logs-large`](../../charts/kur8io/rules/capacity/disk.yaml).

## KernelLimits

Reads how much of the kernel's limits the node uses.

`ok` is true when: the limits could be read.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `limits` | list of maps | one for each of conntrack, files, processes, inotify-instances and inotify-watches: name, used, max, usedPercent, sysctl (what raises it), proposed (twice the present value) |

- When the probe fails the fields are missing, and the check is an error: the incident stays as it is.
- Both inotify limits are only 0% or 100%: the probe tries whether one more can be opened.

```yaml
source:
  type: Node
  node:
    probe: KernelLimits
faultWhen: has(result.limits) && result.limits.exists(l, l.usedPercent >= 90.0)
```

Built-in rules that use it: [`capacity-kernel-limit-near`](../../charts/kur8io/rules/capacity/kernel.yaml).

## TimeSync

Finds the time service, and compares the node's clock with the API servers on other nodes.

`ok` is true when: systemd answered; it says nothing about the clock.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `unit` | string | the time service, such as chrony.service; empty without one |
| `unitState` | string | such as active |
| `synchronized` | bool | the kernel says that the clock is synchronized; not every service tells it |
| `servers` | int | how many API servers were compared |
| `offsetSeconds` | double | how far the clock is ahead, to about a second; 0 without a server |

- When the probe fails the fields are missing, and the check is an error: the incident stays as it is.

```yaml
source:
  type: Node
  node:
    probe: TimeSync
faultWhen: has(result.servers) && result.servers > 0 && (result.offsetSeconds > 5.0 || result.offsetSeconds < -5.0)
```

Built-in rules that use it: [`capacity-clock-not-synchronized`](../../charts/kur8io/rules/capacity/kernel.yaml).

## CPUThrottling

Reads how often containers with a CPU limit had to wait for it, in the infrastructure namespaces.

`ok` is true when: the containers could be listed.

Targets: each `Pod` it names.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `container` | string | the container that waited most |
| `throttledPercent` | double | percent of the time slices in which it had to wait |
| `limitMillicores` | int | its CPU limit |
| `usedMillicores` | int | what it used |

- The first run has nothing to compare with. It gives 0%.

```yaml
source:
  type: Node
  node:
    probe: CPUThrottling
faultWhen: result.throttledPercent > 50.0
```

Built-in rules that use it: [`capacity-infra-cpu-throttled`](../../charts/kur8io/rules/capacity/sizing.yaml).

## NodeNetwork

Sends small and large packets to the agents on the other nodes.

`ok` is true when: the test ran and every node answered with small and large packets.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `peers` | list of maps | one for each other node that is Ready: node, address, state (ok, silent, noAgent or mtu), heard (its own packets arrive here), mtu (what the link allows), pathMtu (the largest that arrived) |
| `port` | int | the UDP port the agents use |

- When the probe fails the fields are missing, and the check is an error: the incident stays as it is.
- Turned off with agent.nodeNetworkPort: 0 in the Helm values.

```yaml
source:
  type: Node
  node:
    probe: NodeNetwork
    timeout: 20s
faultWhen: has(result.peers) && result.peers.exists(p, p.state == 'silent')
```

Built-in rules that use it: [`networking-node-unreachable`](../../charts/kur8io/rules/networking/node-network.yaml), [`networking-node-mtu`](../../charts/kur8io/rules/networking/node-network.yaml), [`networking-node-test-blocked`](../../charts/kur8io/rules/networking/node-network.yaml).

## StaleConntrack

Finds UDP connection tracking entries that still send a Service's packets to a pod that is gone.

`ok` is true when: there are no such entries, or the probe is turned off.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `stale` | int | how many entries |
| `entries` | list of strings | the Service, the old address and the number of entries |

- When the probe fails the fields are missing, and the check is an error: the incident stays as it is.
- Turned off with agent.staleConntrack: false in the Helm values.

```yaml
source:
  type: Node
  node:
    probe: StaleConntrack
faultWhen: has(result.stale) && result.stale > 0
```

Built-in rules that use it: [`networking-conntrack-stale`](../../charts/kur8io/rules/networking/services.yaml).

## AgentChecks

Asks the agent which of its own checks have no answer on the node: a probe or a plugin that cannot read what it needs, or an expression that fails.

`ok` is true when: every check had an answer in its last run.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `unanswered` | list of maps | one for each check without: check (its name), seconds (since the first run without), message |

- A plugin that does not run on the node, or does not answer at all, is left out: it may not be meant for this node.

```yaml
source:
  type: Node
  node:
    probe: AgentChecks
faultWhen: result.unanswered.exists(c, c.seconds > 900)
```

Built-in rules that use it: [`kuratio-agent-no-answer`](../../charts/kur8io/rules/kuratio/kuratio.yaml).

## ServiceProxy

Connects to the API through its Service address and directly, to see whether kube-proxy, or what replaces it, works on the node.

`ok` is true when: the Service address took a connection.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `service` | string | the Service address |
| `endpoint` | string | the API server that answered directly |
| `endpointReachable` | bool | one did; if not, the API is down and not the proxy |

```yaml
source:
  type: Node
  node:
    probe: ServiceProxy
faultWhen: "!result.ok && result.endpointReachable"
```

Built-in rules that use it: [`kube-proxy-service-unreachable`](../../charts/kur8io/rules/kube-proxy/service-proxy.yaml).

## HostLocalIPAM

Reads the pod addresses that the host-local plugin gave out (Flannel, kindnet, bridge).

`ok` is true when: the files could be read.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `networks` | list of maps | name, dir, allocated, capacity (0 when unknown), usedPercent, stale |
| `allocated` | int | addresses in use, all networks |
| `capacity` | int | addresses there are |
| `maxUsedPercent` | double | of the fullest network |
| `fullest` | string | its name |
| `staleChecked` | bool | the container runtime answered, so stale is known |
| `stale` | int | addresses of no pod, older than 10 minutes |
| `staleIPs` | list of strings | the first of them |

```yaml
source:
  type: Node
  node:
    probe: HostLocalIPAM
faultWhen: result.maxUsedPercent > 90.0
```

Built-in rules that use it: [`cni-host-local-stale`](../../charts/kur8io/rules/cni/host-local.yaml), [`cni-host-local-exhausted`](../../charts/kur8io/rules/cni/host-local.yaml).

## Certificates

Reads when the certificates of the kubelet, the control plane and etcd on the node expire.

`ok` is true when: the folders could be read; it says nothing about the dates.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `certificates` | list of maps | path, subject, notAfter, daysLeft; the one that expires first comes first |
| `soonest` | string | path of the first |
| `minDaysLeft` | double | its days left, below 0 when expired; 36500 without certificates |
| `unreadable` | list of strings | files that hold no certificate |

```yaml
source:
  type: Node
  node:
    probe: Certificates
faultWhen: result.minDaysLeft < 14.0
```

Built-in rules that use it: [`node-certificates-expiring`](../../charts/kur8io/rules/node/certificates.yaml).

## APIServerReadyz

Asks the node's own API server whether it is ready.

`ok` is true when: the status is 200.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `url` | string | what was asked |
| `statusCode` | int | 0 without an answer |
| `failedChecks` | list of strings | the parts that are not ready |
| `container` | string | when it is not ready: `running`, `exited`, `not started` (mostly the image) or `no pod` (no usable manifest); empty when the container runtime does not say |
| `lastExit` | string | how and when the API server's container last ended |
| `lastLog` | string | the last error in that container's log, or its last line; at most 512 bytes |

- Only useful on control-plane nodes: select them with nodeSelector.
- `container`, `lastExit` and `lastLog` are for kubeadm: on k3s the API server has no container.

```yaml
source:
  type: Node
  node:
    probe: APIServerReadyz
    nodeSelector:
      matchLabels:
        node-role.kubernetes.io/control-plane: "true"
faultWhen: "!result.ok"
```

Built-in rules that use it: [`control-plane-apiserver-not-ready`](../../charts/kur8io/rules/control-plane/apiserver.yaml).

## APIServerFlowControl

Reads how many requests the node's own API server turned away because it was too busy.

`ok` is true when: the status is 200.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `url` | string | what was asked |
| `statusCode` | int | 0 without an answer |
| `sampled` | bool | false on the first run and after the API server restarted; the numbers are 0 then |
| `intervalSeconds` | double | since the last run |
| `rejectedPerMinute` | double | requests turned away |
| `rejectedByLevel` | map | the same for each priority level |
| `busiestLevel` | string | the level with the most |

- Only useful on control-plane nodes: select them with nodeSelector.

```yaml
source:
  type: Node
  node:
    probe: APIServerFlowControl
    nodeSelector:
      matchLabels:
        node-role.kubernetes.io/control-plane: "true"
faultWhen: result.rejectedPerMinute > 10.0
```

Built-in rules that use it: [`control-plane-apiserver-throttling`](../../charts/kur8io/rules/control-plane/flowcontrol.yaml).

## APIServerStorage

Reads how large the objects are that the node's own API server stores.

`ok` is true when: the status is 200.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `url` | string | what was asked |
| `statusCode` | int | 0 without an answer |
| `known` | bool | false before Kubernetes 1.34, which does not tell |
| `totalBytes` | int | all objects |
| `largest` | list of maps | the 5 largest kinds: resource, bytes, objects (-1 when unknown) |
| `memTotalBytes` | int | the node's memory, 0 when unknown |

- Only useful on control-plane nodes: select them with nodeSelector.

```yaml
source:
  type: Node
  node:
    probe: APIServerStorage
    nodeSelector:
      matchLabels:
        node-role.kubernetes.io/control-plane: "true"
faultWhen: result.totalBytes > 1073741824
```

Built-in rules that use it: [`control-plane-stored-objects-large`](../../charts/kur8io/rules/control-plane/stored-objects.yaml).

## Etcd

Asks the node's own etcd member for its health and numbers.

`ok` is true when: the member says that it is healthy.

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `member` | bool | the node's files show a member (kubeadm); on k3s always false |
| `healthy` | bool | the member says so |
| `reason` | string | why not, such as RAFT NO LEADER |
| `nospace` | bool | etcd is full and refuses writes |
| `hasLeader` | bool | the member knows a leader |
| `isLeader` | bool | it is the leader |
| `dbSizeBytes` | int | the size of the database file |
| `dbSizeInUseBytes` | int | the part in use |
| `quotaBytes` | int | how large it may be |
| `quotaPercent` | int | size in percent of that |
| `freePercent` | int | the part of the file that a defragmentation gives back |
| `sampled` | bool | false on the first run and after a restart; the disk numbers are 0 then |
| `walFsyncs` | int | writes to disk since the last run |
| `walFsyncP99Ms` | double | how long the slowest 1% of them took at least, roughly, in milliseconds |
| `backendCommitP99Ms` | double | the same for commits to the database |

- Select the nodes with a member: on k3s by the label node-role.kubernetes.io/etcd, as in the example. On kubeadm use node-role.kubernetes.io/control-plane, with an empty value, and test result.member.

```yaml
source:
  type: Node
  node:
    probe: Etcd
    nodeSelector:
      matchLabels:
        node-role.kubernetes.io/etcd: "true"
faultWhen: "!result.ok"
```

Built-in rules that use it: [`etcd-member-unhealthy`](../../charts/kur8io/rules/etcd/etcd.yaml), [`etcd-db-near-quota`](../../charts/kur8io/rules/etcd/etcd.yaml), [`etcd-nospace`](../../charts/kur8io/rules/etcd/etcd.yaml), [`etcd-slow-disk`](../../charts/kur8io/rules/etcd/slow-disk.yaml).
