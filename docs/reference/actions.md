<!-- Made by `make reference` from pkg/catalog. Do not edit. -->

# Actions

What a step of a `KuratioRunbook` can do. There is no action that runs a command or a script. How to write a runbook is
in [Write your own checks and runbooks](../write-rules.md).

**Least risk** `high` means that the runbook must have `risk: high`. **Offline** means that the runbook may have
`offline: true`, so that the agent can run it [while the API is down](../../README.md#when-the-api-is-down).

| Action | Runs in | Least risk | Offline | What it does |
| --- | --- | --- | --- | --- |
| [`RestartPod`](#restartpod) | Controller | low | - | Deletes pods one at a time, so that their controller makes new ones |
| [`RestartServicePods`](#restartservicepods) | Controller | low | - | Deletes the pods behind a Service, one at a time |
| [`RolloutRestart`](#rolloutrestart) | Controller | low | - | Does what kubectl rollout restart does |
| [`RemoveFailedPods`](#removefailedpods) | Controller | low | - | Deletes failed pods that a ReplicaSet has already replaced, in all namespaces |
| [`Cordon`](#cordon) | Controller | high | - | Marks the node unschedulable, so that it gets no new pods |
| [`Drain`](#drain) | Controller | high | - | Cordons the node and evicts its pods |
| [`MarkNodeOutOfService`](#marknodeoutofservice) | Controller | high | - | Sets the taint node.kubernetes.io/out-of-service on a node that is off |
| [`RemoveOutOfServiceTaint`](#removeoutofservicetaint) | Controller | low | - | Takes the taint of MarkNodeOutOfService away from a node that is back |
| [`ApproveKubeletServingCSR`](#approvekubeletservingcsr) | Controller | high | - | Approves a kubelet's request for its serving certificate |
| [`DeleteVolumeAttachment`](#deletevolumeattachment) | Controller | low | - | Deletes a VolumeAttachment so that the volume can attach to another node |
| [`RestartProvisioner`](#restartprovisioner) | Controller | low | - | Restarts the pod of the storage driver that should make a volume and does not answer |
| [`ExpandPVC`](#expandpvc) | Controller | low | - | Makes a volume claim half as large again, at least 1Gi, and waits until it has grown |
| [`RestartSystemdUnit`](#restartsystemdunit) | Agent | low | yes | Restarts a systemd service |
| [`RestartStaticPod`](#restartstaticpod) | Agent | low | yes | Stops a control-plane container on the node, and the kubelet starts it again |
| [`FreeMemory`](#freememory) | Agent | low | yes | Kills the pods that use the most memory |
| [`RebootNode`](#rebootnode) | Agent | high | yes | Reboots the node |
| [`EtcdDefragment`](#etcddefragment) | Agent | low | - | Defragments the node's etcd member, which gives free space in its file back to the disk |
| [`RemoveUnusedImages`](#removeunusedimages) | Agent | low | - | Removes container images that nothing uses, the largest first, until the disk has room |
| [`VacuumJournal`](#vacuumjournal) | Agent | low | - | Deletes the oldest files of the systemd journal |
| [`RestartTimeSync`](#restarttimesync) | Agent | low | - | Restarts the node's time service, such as chrony or systemd-timesyncd |
| [`ReleaseStaleIPs`](#releasestaleips) | Agent | low | - | Gives back pod addresses that belong to no pod (host-local plugin: Flannel, kindnet, bridge) |
| [`FlushStaleConntrack`](#flushstaleconntrack) | Agent | low | - | Deletes UDP connection tracking entries that send a Service's packets to a pod that is gone |
| [`Plugin`](#plugin) | Agent | low | - | Runs an action of a plugin |

## RestartPod

Deletes pods one at a time, so that their controller makes new ones.

Works on: without parameters the incident's target, a Pod. With them the pods that match. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `restartPod.namespace` | string | **required** | of the pods |
| `restartPod.labelSelector` | label selector | **required** | which pods; it cannot be empty |
| `restartPod.onIncidentNode` | bool | `true` | only pods on the incident's node |
| `restartPod.targetOnly` | bool | - | only the incident's target, if it matches |

- Refuses pods without a controller, since nothing would start them again.
- At most 50 pods in one step.

```yaml
action:
  type: RestartPod
  restartPod:
    namespace: kube-system
    labelSelector:
      matchLabels:
        k8s-app: cilium
```

Built-in rules that use it: [`cni-restart-cilium-not-ready`](../../charts/kur8io/rules/cni/cilium.yaml), [`cni-restart-cilium-operator`](../../charts/kur8io/rules/cni/cilium.yaml), [`cni-restart-cilium-agent`](../../charts/kur8io/rules/cni/cilium.yaml), [`cni-restart-flannel-not-ready`](../../charts/kur8io/rules/cni/flannel.yaml), [`cni-restart-multus`](../../charts/kur8io/rules/cni/multus.yaml) and 21 more.

## RestartServicePods

Deletes the pods behind a Service, one at a time.

Works on: a Service, or an APIService that names one. Least risk: `low`.

- Refuses pods without a controller.
- At most 50 pods in one step.

```yaml
action:
  type: RestartServicePods
```

Built-in rules that use it: [`api-machinery-restart-apiservice-pods`](../../charts/kur8io/rules/api-machinery/apiservice.yaml), [`api-machinery-restart-webhook-pods`](../../charts/kur8io/rules/api-machinery/webhooks.yaml).

## RolloutRestart

Does what kubectl rollout restart does.

Works on: the workload in the parameters. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `rolloutRestart.kind` | string | **required** | Deployment, DaemonSet or StatefulSet |
| `rolloutRestart.namespace` | string | **required** | of the workload |
| `rolloutRestart.name` | string | **required** | of the workload |

- Refuses a workload that a GitOps tool or an operator manages, since it changes the object.

```yaml
action:
  type: RolloutRestart
  rolloutRestart:
    kind: Deployment
    namespace: kube-system
    name: coredns
```

## RemoveFailedPods

Deletes failed pods that a ReplicaSet has already replaced, in all namespaces.

Works on: all such pods in the cluster. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `removeFailedPods.olderThan` | duration | `1h` | how long ago they failed, 1m to 720h |

- Leaves pods of Jobs and pods without an owner alone.
- At most 200 pods in one step.

```yaml
action:
  type: RemoveFailedPods
  removeFailedPods:
    olderThan: 2h
```

Built-in rules that use it: [`capacity-remove-failed-pods`](../../charts/kur8io/rules/capacity/pressure.yaml).

## Cordon

Marks the node unschedulable, so that it gets no new pods.

Works on: the incident's node. Least risk: `high`.

- Nothing takes the cordon away again: you do that.

```yaml
action:
  type: Cordon
```

## Drain

Cordons the node and evicts its pods.

Works on: the incident's node. Least risk: `high`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `drain.timeout` | duration | `10m` | for the whole drain, at most 2h |
| `drain.deleteEmptyDirData` | bool | - | also evict pods with emptyDir volumes, whose data is lost |

- PodDisruptionBudgets hold.
- Refuses when a pod has no controller, or has emptyDir data and deleteEmptyDirData is not set.

```yaml
action:
  type: Drain
  drain:
    timeout: 15m
```

## MarkNodeOutOfService

Sets the taint node.kubernetes.io/out-of-service on a node that is off. Kubernetes then deletes its pods and detaches its volumes at once, so that they can start on other nodes.

Works on: the incident's node. Least risk: `high`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `markNodeOutOfService.proof` | string | **required** | how it is known that the node is off. Approval: a human says so by approving, and autoApprove does not count. Watchdog: the step waits until the node's watchdog has reset it for certain (agent.fencing in the Helm values) |

- A node that still runs could damage its volumes. Approve only when the machine is off.
- Only while the API server knows nothing about the node (Ready is Unknown).
- With Watchdog the risk may be low. The step fails when the proof is not possible.
- A control-plane node only while the others keep quorum.

```yaml
action:
  type: MarkNodeOutOfService
  markNodeOutOfService:
    proof: Approval
```

Built-in rules that use it: [`node-mark-fenced`](../../charts/kur8io/rules/node/unreachable.yaml), [`node-mark-out-of-service`](../../charts/kur8io/rules/node/unreachable.yaml), [`node-mark-out-of-service-unproven`](../../charts/kur8io/rules/node/unreachable.yaml).

## RemoveOutOfServiceTaint

Takes the taint of MarkNodeOutOfService away from a node that is back.

Works on: the incident's node. Least risk: `low`.

- Only while the node is Ready.
- Only the taint that Kuratio set, not one of Medik8s or of a human.

```yaml
action:
  type: RemoveOutOfServiceTaint
```

Built-in rules that use it: [`node-remove-out-of-service`](../../charts/kur8io/rules/node/unreachable.yaml).

## ApproveKubeletServingCSR

Approves a kubelet's request for its serving certificate.

Works on: the CertificateSigningRequest. Least risk: `high`.

- Only if the node itself made it, for its own names and addresses.

```yaml
action:
  type: ApproveKubeletServingCSR
```

Built-in rules that use it: [`node-approve-kubelet-serving-csr`](../../charts/kur8io/rules/node/kubelet-csr.yaml).

## DeleteVolumeAttachment

Deletes a VolumeAttachment so that the volume can attach to another node.

Works on: the VolumeAttachment. Least risk: `low`.

- Only when its Node no longer exists.
- Never removes a finalizer.

```yaml
action:
  type: DeleteVolumeAttachment
```

Built-in rules that use it: [`storage-delete-stale-volumeattachment`](../../charts/kur8io/rules/storage/attach.yaml).

## RestartProvisioner

Restarts the pod of the storage driver that should make a volume and does not answer.

Works on: the PersistentVolumeClaim that waits. Least risk: `low`.

- Only a provisioner with leader election: it restarts the leader.

```yaml
action:
  type: RestartProvisioner
```

Built-in rules that use it: [`storage-restart-provisioner`](../../charts/kur8io/rules/storage/provisioning.yaml).

## ExpandPVC

Makes a volume claim half as large again, at least 1Gi, and waits until it has grown.

Works on: the PersistentVolumeClaim. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `expandPVC.pastCap` | bool | - | one step past the cap, or without a cap; give such a runbook risk high |

- Stops at the claim's max-size annotation, or else at the Policy's volumeExpansion.maxSize. Without either it grows only with pastCap.
- A claim that GitOps manages grows only with the max-size annotation, and never past it.
- The StorageClass must allow it. A claim can opt out with the annotation kur8io.nlforge.se/expand: "false".

```yaml
action:
  type: ExpandPVC
```

Built-in rules that use it: [`storage-expand-pvc`](../../charts/kur8io/rules/storage/capacity.yaml), [`storage-expand-pvc-past-cap`](../../charts/kur8io/rules/storage/capacity.yaml).

## RestartSystemdUnit

Restarts a systemd service.

Works on: the incident's node. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `restartSystemdUnit.unit` | string | **required** | kubelet.service, containerd.service or crio.service; on k3s k3s.service or k3s-agent.service |

- Refuses any other unit. This list is fixed.

```yaml
action:
  type: RestartSystemdUnit
  restartSystemdUnit:
    unit: containerd.service
```

Built-in rules that use it: [`cni-restart-k3s-agent`](../../charts/kur8io/rules/cni/node-network.yaml), [`cni-restart-k3s-server`](../../charts/kur8io/rules/cni/node-network.yaml), [`etcd-restart-k3s-server`](../../charts/kur8io/rules/etcd/etcd.yaml), [`kube-proxy-restart-k3s-agent`](../../charts/kur8io/rules/kube-proxy/service-proxy.yaml), [`kube-proxy-restart-k3s-server`](../../charts/kur8io/rules/kube-proxy/service-proxy.yaml) and 7 more.

## RestartStaticPod

Stops a control-plane container on the node, and the kubelet starts it again.

Works on: the incident's node. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `restartStaticPod.component` | string | **required** | kube-apiserver, kube-controller-manager, kube-scheduler or etcd |

- kubeadm only: on k3s these run inside k3s, so restart k3s.service.

```yaml
action:
  type: RestartStaticPod
  restartStaticPod:
    component: kube-scheduler
```

Built-in rules that use it: [`control-plane-restart-apiserver`](../../charts/kur8io/rules/control-plane/apiserver.yaml), [`control-plane-restart-scheduler`](../../charts/kur8io/rules/control-plane/leader.yaml), [`control-plane-restart-controller-manager`](../../charts/kur8io/rules/control-plane/leader.yaml), [`etcd-restart-member`](../../charts/kur8io/rules/etcd/etcd.yaml).

## FreeMemory

Kills the pods that use the most memory. They start again by themselves.

Works on: the incident's node. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `freeMemory.maxPods` | int | `1` | how many, 1 to 5 |
| `freeMemory.excludeNamespaces` | list of strings | - | namespaces to leave alone |

- Never touches Guaranteed pods, static pods, kube-system and Kuratio's own pods. BestEffort pods go before Burstable ones.

```yaml
action:
  type: FreeMemory
  freeMemory:
    maxPods: 2
    excludeNamespaces: [databases]
```

Built-in rules that use it: [`node-free-memory`](../../charts/kur8io/rules/node/memory.yaml).

## RebootNode

Reboots the node.

Works on: the incident's node. Least risk: `high`.

- Offline only in a runbook with lastResort: true.

```yaml
action:
  type: RebootNode
```

Built-in rules that use it: [`cni-reboot-node`](../../charts/kur8io/rules/cni/node-network.yaml), [`node-reboot-memory`](../../charts/kur8io/rules/node/memory.yaml).

## EtcdDefragment

Defragments the node's etcd member, which gives free space in its file back to the disk.

Works on: the incident's node. Least risk: `low`.

- One member at a time, and only while the others keep quorum: the member does not answer meanwhile.
- Refuses when the member reports errors or knows no leader.

```yaml
action:
  type: EtcdDefragment
```

Built-in rules that use it: [`etcd-defragment`](../../charts/kur8io/rules/etcd/etcd.yaml).

## RemoveUnusedImages

Removes container images that nothing uses, the largest first, until the disk has room.

Works on: the incident's node. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `removeUnusedImages.unusedFor` | duration | `24h` | how long no container may have used the image, 1m to 720h; the count starts again when the agent restarts |
| `removeUnusedImages.targetPercent` | int | `65` | stop when the disk is this full, 10 to 95 |

- Never removes pinned images.

```yaml
action:
  type: RemoveUnusedImages
  removeUnusedImages:
    unusedFor: 48h
    targetPercent: 70
```

Built-in rules that use it: [`capacity-remove-unused-images`](../../charts/kur8io/rules/capacity/disk.yaml), [`capacity-free-node-disk`](../../charts/kur8io/rules/capacity/disk.yaml).

## VacuumJournal

Deletes the oldest files of the systemd journal.

Works on: the incident's node. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `vacuumJournal.maxMiB` | int | `500` | stop when the journal is this small, at least 50 |

- Keeps the last 24 hours and the files in use.

```yaml
action:
  type: VacuumJournal
  vacuumJournal:
    maxMiB: 1000
```

Built-in rules that use it: [`capacity-free-node-disk`](../../charts/kur8io/rules/capacity/disk.yaml), [`capacity-vacuum-journal`](../../charts/kur8io/rules/capacity/disk.yaml).

## RestartTimeSync

Restarts the node's time service, such as chrony or systemd-timesyncd.

Works on: the incident's node. Least risk: `low`.

- Only a service that is enabled on the node.

```yaml
action:
  type: RestartTimeSync
```

Built-in rules that use it: [`capacity-restart-time-sync`](../../charts/kur8io/rules/capacity/kernel.yaml).

## ReleaseStaleIPs

Gives back pod addresses that belong to no pod (host-local plugin: Flannel, kindnet, bridge).

Works on: the incident's node. Least risk: `low`.

- Only addresses older than 10 minutes.
- Refuses when the container runtime lists no pods at all.

```yaml
action:
  type: ReleaseStaleIPs
```

Built-in rules that use it: [`cni-release-stale-ips`](../../charts/kur8io/rules/cni/host-local.yaml).

## FlushStaleConntrack

Deletes UDP connection tracking entries that send a Service's packets to a pod that is gone.

Works on: the incident's node. Least risk: `low`.

- UDP only.
- Needs agent.staleConntrack in the Helm values, which is on by default.

```yaml
action:
  type: FlushStaleConntrack
```

Built-in rules that use it: [`networking-flush-stale-conntrack`](../../charts/kur8io/rules/networking/services.yaml).

## Plugin

Runs an action of a plugin. With scope Cluster the controller calls it instead of the agent.

Works on: what the plugin says. Least risk: `low`.

Parameters, under `action`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `plugin.plugin` | string | **required** | the plugin's name |
| `plugin.action` | string | **required** | one of its actions |
| `plugin.scope` | string | `Node` | Node or Cluster, as the plugin runs |
| `plugin.params` | map | - | the action's own parameters, all text |

- The Policy must list the plugin and the action in spec.plugins.
- The plugin says how risky the action is. It can raise the runbook's risk, never lower it.

```yaml
action:
  type: Plugin
  plugin:
    plugin: ceph
    action: RestartDaemon
    scope: Cluster
```
