/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package catalog

import (
	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	low  = kur8iov1alpha1.RiskLow
	high = kur8iov1alpha1.RiskHigh

	theNode = "The incident's node."
)

func action(name kur8iov1alpha1.ActionType, runsIn Runner, risk kur8iov1alpha1.Risk, params string, a Action) Action {
	a.Name, a.RunsIn, a.Risk = string(name), runsIn, risk
	a.Example = "action:\n  type: " + a.Name + "\n" + params
	return a
}

func actions() []Action {
	return []Action{
		action(kur8iov1alpha1.ActionRestartPod, Controller, low, `  restartPod:
    namespace: kube-system
    labelSelector:
      matchLabels:
        k8s-app: cilium
`, Action{
			Description: "Deletes pods one at a time, so that their controller makes new ones.",
			Target:      "Without parameters the incident's target, a Pod. With them the pods that match.",
			Params: []Param{
				{Name: "restartPod.namespace", Type: tString, Required: true, Description: "of the pods"},
				{Name: "restartPod.labelSelector", Type: tSelector, Required: true, Description: "which pods; it cannot be empty"},
				{Name: "restartPod.onIncidentNode", Type: tBool, Default: "true", Description: "only pods on the incident's node"},
				{Name: "restartPod.targetOnly", Type: tBool, Description: "only the incident's target, if it matches"},
			},
			Limits: []string{
				"Refuses pods without a controller, since nothing would start them again.",
				"At most 50 pods in one step.",
			},
		}),
		action(kur8iov1alpha1.ActionRestartServicePods, Controller, low, "", Action{
			Description: "Deletes the pods behind a Service, one at a time.",
			Target:      "A Service, or an APIService that names one.",
			Limits:      []string{"Refuses pods without a controller.", "At most 50 pods in one step."},
		}),
		action(kur8iov1alpha1.ActionRolloutRestart, Controller, low, `  rolloutRestart:
    kind: Deployment
    namespace: kube-system
    name: coredns
`, Action{
			Description: "Does what kubectl rollout restart does.",
			Target:      "The workload in the parameters.",
			Params: []Param{
				{Name: "rolloutRestart.kind", Type: tString, Required: true, Description: "Deployment, DaemonSet or StatefulSet"},
				{Name: "rolloutRestart.namespace", Type: tString, Required: true, Description: "of the workload"},
				{Name: "rolloutRestart.name", Type: tString, Required: true, Description: "of the workload"},
			},
			Limits: []string{"Refuses a workload that a GitOps tool or an operator manages, since it changes the object."},
		}),
		action(kur8iov1alpha1.ActionRemoveFailedPods, Controller, low, "  removeFailedPods:\n    olderThan: 2h\n", Action{
			Description: "Deletes failed pods that a ReplicaSet has already replaced, in all namespaces.",
			Target:      "All such pods in the cluster.",
			Params: []Param{{Name: "removeFailedPods.olderThan", Type: tDuration, Default: "1h",
				Description: "how long ago they failed, 1m to 720h"}},
			Limits: []string{"Leaves pods of Jobs and pods without an owner alone.", "At most 200 pods in one step."},
		}),
		action(kur8iov1alpha1.ActionCordon, Controller, high, "", Action{
			Description: "Marks the node unschedulable, so that it gets no new pods.",
			Target:      theNode,
			Limits:      []string{"Nothing takes the cordon away again: you do that."},
		}),
		action(kur8iov1alpha1.ActionDrain, Controller, high, "  drain:\n    timeout: 15m\n", Action{
			Description: "Cordons the node and evicts its pods.",
			Target:      theNode,
			Params: []Param{
				{Name: "drain.timeout", Type: tDuration, Default: "10m", Description: "for the whole drain, at most 2h"},
				{Name: "drain.deleteEmptyDirData", Type: tBool, Description: "also evict pods with emptyDir volumes, whose data is lost"},
			},
			Limits: []string{
				"PodDisruptionBudgets hold.",
				"Refuses when a pod has no controller, or has emptyDir data and deleteEmptyDirData is not set.",
			},
		}),
		action(kur8iov1alpha1.ActionMarkNodeOutOfService, Controller, high, "  markNodeOutOfService:\n    proof: Approval\n", Action{
			Description: "Sets the taint node.kubernetes.io/out-of-service on a node that is off. Kubernetes then deletes its " +
				"pods and detaches its volumes at once, so that they can start on other nodes.",
			Target: theNode,
			Params: []Param{{Name: "markNodeOutOfService.proof", Type: tString, Required: true,
				Description: "how it is known that the node is off. Approval: a human says so by approving, and autoApprove does not count. " +
					"Watchdog: the step waits until the node's watchdog has reset it for certain (agent.fencing in the Helm values)"}},
			Limits: []string{
				"A node that still runs could damage its volumes. Approve only when the machine is off.",
				"Only while the API server knows nothing about the node (Ready is Unknown).",
				"With Watchdog the risk may be low. The step fails when the proof is not possible.",
				"A control-plane node only while the others keep quorum.",
			},
		}),
		action(kur8iov1alpha1.ActionRemoveOutOfServiceTaint, Controller, low, "", Action{
			Description: "Takes the taint of MarkNodeOutOfService away from a node that is back.",
			Target:      theNode,
			Limits:      []string{"Only while the node is Ready.", "Only the taint that Kuratio set, not one of Medik8s or of a human."},
		}),
		action(kur8iov1alpha1.ActionApproveKubeletServingCSR, Controller, high, "", Action{
			Description: "Approves a kubelet's request for its serving certificate.",
			Target:      "The CertificateSigningRequest.",
			Limits:      []string{"Only if the node itself made it, for its own names and addresses."},
		}),
		action(kur8iov1alpha1.ActionDeleteVolumeAttachment, Controller, low, "", Action{
			Description: "Deletes a VolumeAttachment so that the volume can attach to another node.",
			Target:      "The VolumeAttachment.",
			Limits: []string{
				"Only when its Node no longer exists.",
				"Never removes a finalizer.",
			},
		}),
		action(kur8iov1alpha1.ActionRestartProvisioner, Controller, low, "", Action{
			Description: "Restarts the pod of the storage driver that should make a volume and does not answer.",
			Target:      "The PersistentVolumeClaim that waits.",
			Limits:      []string{"Only a provisioner with leader election: it restarts the leader."},
		}),
		action(kur8iov1alpha1.ActionExpandPVC, Controller, low, "", Action{
			Description: "Makes a volume claim half as large again, at least 1Gi, and waits until it has grown.",
			Target:      "The PersistentVolumeClaim.",
			Params: []Param{{Name: "expandPVC.pastCap", Type: tBool,
				Description: "one step past the cap, or without a cap; give such a runbook risk high"}},
			Limits: []string{
				"Stops at the claim's max-size annotation, or else at the Policy's volumeExpansion.maxSize. Without either " +
					"it grows only with pastCap.",
				"A claim that GitOps manages grows only with the max-size annotation, and never past it.",
				"The StorageClass must allow it. A claim can opt out with the annotation kur8io.nlforge.se/expand: \"false\".",
			},
		}),
		action(kur8iov1alpha1.ActionRestartSystemdUnit, Agent, low, "  restartSystemdUnit:\n    unit: containerd.service\n", Action{
			Description: "Restarts a systemd service.",
			Target:      theNode,
			Offline:     true,
			Params: []Param{{Name: "restartSystemdUnit.unit", Type: tString, Required: true,
				Description: "kubelet.service, containerd.service or crio.service; on k3s k3s.service or k3s-agent.service"}},
			Limits: []string{"Refuses any other unit. This list is fixed."},
		}),
		action(kur8iov1alpha1.ActionRestartStaticPod, Agent, low, "  restartStaticPod:\n    component: kube-scheduler\n", Action{
			Description: "Stops a control-plane container on the node, and the kubelet starts it again.",
			Target:      theNode,
			Offline:     true,
			Params: []Param{{Name: "restartStaticPod.component", Type: tString, Required: true,
				Description: "kube-apiserver, kube-controller-manager, kube-scheduler or etcd"}},
			Limits: []string{"kubeadm only: on k3s these run inside k3s, so restart k3s.service."},
		}),
		action(kur8iov1alpha1.ActionFreeMemory, Agent, low, "  freeMemory:\n    maxPods: 2\n    excludeNamespaces: [databases]\n", Action{
			Description: "Kills the pods that use the most memory. They start again by themselves.",
			Target:      theNode,
			Offline:     true,
			Params: []Param{
				{Name: "freeMemory.maxPods", Type: tInt, Default: "1", Description: "how many, 1 to 5"},
				{Name: "freeMemory.excludeNamespaces", Type: tStrings, Description: "namespaces to leave alone"},
			},
			Limits: []string{"Never touches Guaranteed pods, static pods, kube-system and Kuratio's own pods. BestEffort " +
				"pods go before Burstable ones."},
		}),
		action(kur8iov1alpha1.ActionRebootNode, Agent, high, "", Action{
			Description: "Reboots the node.",
			Target:      theNode,
			Offline:     true,
			Limits:      []string{"Offline only in a runbook with lastResort: true."},
		}),
		action(kur8iov1alpha1.ActionEtcdDefragment, Agent, low, "", Action{
			Description: "Defragments the node's etcd member, which gives free space in its file back to the disk.",
			Target:      theNode,
			Limits: []string{
				"One member at a time, and only while the others keep quorum: the member does not answer meanwhile.",
				"Refuses when the member reports errors or knows no leader.",
			},
		}),
		action(kur8iov1alpha1.ActionRemoveUnusedImages, Agent, low, "  removeUnusedImages:\n    unusedFor: 48h\n    targetPercent: 70\n", Action{
			Description: "Removes container images that nothing uses, the largest first, until the disk has room.",
			Target:      theNode,
			Params: []Param{
				{Name: "removeUnusedImages.unusedFor", Type: tDuration, Default: "24h",
					Description: "how long no container may have used the image, 1m to 720h; the count starts again when the agent restarts"},
				{Name: "removeUnusedImages.targetPercent", Type: tInt, Default: "65", Description: "stop when the disk is this full, 10 to 95"},
			},
			Limits: []string{"Never removes pinned images."},
		}),
		action(kur8iov1alpha1.ActionVacuumJournal, Agent, low, "  vacuumJournal:\n    maxMiB: 1000\n", Action{
			Description: "Deletes the oldest files of the systemd journal.",
			Target:      theNode,
			Params: []Param{{Name: "vacuumJournal.maxMiB", Type: tInt, Default: "500",
				Description: "stop when the journal is this small, at least 50"}},
			Limits: []string{"Keeps the last 24 hours and the files in use."},
		}),
		action(kur8iov1alpha1.ActionRestartTimeSync, Agent, low, "", Action{
			Description: "Restarts the node's time service, such as chrony or systemd-timesyncd.",
			Target:      theNode,
			Limits:      []string{"Only a service that is enabled on the node."},
		}),
		action(kur8iov1alpha1.ActionReleaseStaleIPs, Agent, low, "", Action{
			Description: "Gives back pod addresses that belong to no pod (host-local plugin: Flannel, kindnet, bridge).",
			Target:      theNode,
			Limits: []string{
				"Only addresses older than 10 minutes.",
				"Refuses when the container runtime lists no pods at all.",
			},
		}),
		action(kur8iov1alpha1.ActionFlushStaleConntrack, Agent, low, "", Action{
			Description: "Deletes UDP connection tracking entries that send a Service's packets to a pod that is gone.",
			Target:      theNode,
			Limits:      []string{"UDP only.", "Needs agent.staleConntrack in the Helm values, which is on by default."},
		}),
		action(kur8iov1alpha1.ActionPlugin, Agent, low, `  plugin:
    plugin: ceph
    action: RestartDaemon
    scope: Cluster
`, Action{
			Description: "Runs an action of a plugin. With scope Cluster the controller calls it instead of the agent.",
			Target:      "What the plugin says.",
			Params: []Param{
				{Name: "plugin.plugin", Type: tString, Required: true, Description: "the plugin's name"},
				{Name: "plugin.action", Type: tString, Required: true, Description: "one of its actions"},
				{Name: "plugin.scope", Type: tString, Default: "Node", Description: "Node or Cluster, as the plugin runs"},
				{Name: "plugin.params", Type: tMap, Description: "the action's own parameters, all text"},
			},
			Limits: []string{
				"The Policy must list the plugin and the action in spec.plugins.",
				"The plugin says how risky the action is. It can raise the runbook's risk, never lower it.",
			},
		}),
	}
}
