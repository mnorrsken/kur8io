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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ActionType is one of the typed action primitives. There is no primitive
// that runs a free-form command.
// +kubebuilder:validation:Enum=RestartPod;RolloutRestart;RestartSystemdUnit;Cordon;Drain;FreeMemory;RebootNode;RestartStaticPod;EtcdDefragment;ApproveKubeletServingCSR;RestartServicePods;ReleaseStaleIPs;Plugin;DeleteVolumeAttachment;RestartProvisioner;ExpandPVC;RemoveUnusedImages;VacuumJournal;RemoveFailedPods;RestartTimeSync;FlushStaleConntrack;MarkNodeOutOfService;RemoveOutOfServiceTaint
type ActionType string

const (
	ActionRestartPod         ActionType = "RestartPod"
	ActionRolloutRestart     ActionType = "RolloutRestart"
	ActionRestartSystemdUnit ActionType = "RestartSystemdUnit"
	ActionCordon             ActionType = "Cordon"
	ActionDrain              ActionType = "Drain"
	// ActionFreeMemory kills the pods that use the most memory on the
	// incident's node, through the node agent.
	ActionFreeMemory ActionType = "FreeMemory"
	// ActionRebootNode reboots the incident's node, through the node agent.
	ActionRebootNode ActionType = "RebootNode"
	// ActionRestartStaticPod restarts a control-plane static pod on the
	// incident's node, through the node agent.
	ActionRestartStaticPod ActionType = "RestartStaticPod"
	// ActionEtcdDefragment defragments the etcd member on the incident's
	// node, through the node agent.
	ActionEtcdDefragment ActionType = "EtcdDefragment"
	// ActionApproveKubeletServingCSR approves the incident's target, a
	// kubelet serving CertificateSigningRequest, when its node made it for
	// its own names only. It needs risk high.
	ActionApproveKubeletServingCSR ActionType = "ApproveKubeletServingCSR"
	// ActionRestartServicePods deletes, one at a time, the pods behind the
	// Service that the incident's target names: the target itself when it
	// is a Service, or an APIService's spec.service. Their controller makes
	// new ones.
	ActionRestartServicePods ActionType = "RestartServicePods"
	// ActionReleaseStaleIPs releases, through the node agent, the host-local
	// IPAM allocations on the incident's node that belong to no pod sandbox
	// and are older than 10 minutes.
	ActionReleaseStaleIPs ActionType = "ReleaseStaleIPs"
	// ActionPlugin runs an action of a plugin: through the node agent on the
	// incident's node, or in the controller for a plugin with scope Cluster.
	ActionPlugin ActionType = "Plugin"
	// ActionDeleteVolumeAttachment deletes the incident's target, a
	// VolumeAttachment, when the Node it names no longer exists, so the
	// volume can attach elsewhere. It never removes a finalizer: one that
	// is already being deleted is refused.
	ActionDeleteVolumeAttachment ActionType = "DeleteVolumeAttachment"
	// ActionRestartProvisioner restarts the leader pod of the external
	// provisioner that the incident's target, a Pending
	// PersistentVolumeClaim, waits on: the holder of the provisioner's
	// leader-election Lease. A claim that is bound needs nothing.
	ActionRestartProvisioner ActionType = "RestartProvisioner"
	// ActionExpandPVC grows the incident's target, a bound
	// PersistentVolumeClaim, by half its size (at least 1Gi), and waits
	// until the volume has grown. It stops at the claim's cap: its max-size
	// annotation, or else the Policy's spec.volumeExpansion.maxSize. Its
	// StorageClass must allow expansion, and a claim with the annotation
	// kur8io.nlforge.se/expand: "false" is never grown.
	ActionExpandPVC ActionType = "ExpandPVC"
	// ActionRemoveUnusedImages removes, through the node agent and the
	// container runtime, images on the incident's node that no container
	// has used for a while, largest first, until the images' filesystem is
	// below a target. Pinned images are never removed.
	ActionRemoveUnusedImages ActionType = "RemoveUnusedImages"
	// ActionVacuumJournal deletes, through the node agent, the oldest
	// archived files of the systemd journal on the incident's node, as
	// journalctl --vacuum-size does. The files journald writes to and those
	// of the last 24 hours stay.
	ActionVacuumJournal ActionType = "VacuumJournal"
	// ActionRemoveFailedPods deletes the objects of pods in phase Failed
	// that a ReplicaSet owns, in every namespace: what an eviction or a
	// node shutdown leaves behind. The ReplicaSet has made new pods long
	// ago. Pods of Jobs, and pods without an owner, are left alone.
	ActionRemoveFailedPods ActionType = "RemoveFailedPods"
	// ActionRestartTimeSync restarts, through the node agent, the time
	// synchronization service of the incident's node: the one of chrony,
	// systemd-timesyncd, ntpd and the like that is enabled there.
	ActionRestartTimeSync ActionType = "RestartTimeSync"
	// ActionFlushStaleConntrack deletes, through the node agent, the UDP
	// connection tracking entries that send a Service's packets to a pod
	// that is no longer one of its endpoints. The agent looks for them again
	// first.
	ActionFlushStaleConntrack ActionType = "FlushStaleConntrack"
	// ActionMarkNodeOutOfService gives the incident's node the taint
	// node.kubernetes.io/out-of-service. Kubernetes then deletes its pods and
	// detaches its volumes without waiting for the node, so the pods start on
	// other nodes. The node must be off: one that still runs would write to
	// the volumes too. Its proof says how that is known.
	ActionMarkNodeOutOfService ActionType = "MarkNodeOutOfService"
	// ActionRemoveOutOfServiceTaint takes the taint of MarkNodeOutOfService
	// from the incident's node once that is Ready again. It leaves one that
	// somebody else set.
	ActionRemoveOutOfServiceTaint ActionType = "RemoveOutOfServiceTaint"
)

const (
	// OutOfServiceTaintValue is the value of the taint
	// node.kubernetes.io/out-of-service when MarkNodeOutOfService set it.
	OutOfServiceTaintValue = "kur8io"
)

// Action is one typed action and its parameters. Only the parameters of the
// chosen type may be set.
// +kubebuilder:validation:XValidation:rule="!has(self.restartPod) || self.type == 'RestartPod'",message="restartPod is only allowed for type RestartPod"
// +kubebuilder:validation:XValidation:rule="(self.type == 'RolloutRestart') == has(self.rolloutRestart)",message="rolloutRestart is required for type RolloutRestart and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="(self.type == 'RestartSystemdUnit') == has(self.restartSystemdUnit)",message="restartSystemdUnit is required for type RestartSystemdUnit and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="!has(self.drain) || self.type == 'Drain'",message="drain is only allowed for type Drain"
// +kubebuilder:validation:XValidation:rule="!has(self.freeMemory) || self.type == 'FreeMemory'",message="freeMemory is only allowed for type FreeMemory"
// +kubebuilder:validation:XValidation:rule="(self.type == 'RestartStaticPod') == has(self.restartStaticPod)",message="restartStaticPod is required for type RestartStaticPod and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="(self.type == 'Plugin') == has(self.plugin)",message="plugin is required for type Plugin and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="!has(self.expandPVC) || self.type == 'ExpandPVC'",message="expandPVC is only allowed for type ExpandPVC"
// +kubebuilder:validation:XValidation:rule="!has(self.removeUnusedImages) || self.type == 'RemoveUnusedImages'",message="removeUnusedImages is only allowed for type RemoveUnusedImages"
// +kubebuilder:validation:XValidation:rule="!has(self.vacuumJournal) || self.type == 'VacuumJournal'",message="vacuumJournal is only allowed for type VacuumJournal"
// +kubebuilder:validation:XValidation:rule="!has(self.removeFailedPods) || self.type == 'RemoveFailedPods'",message="removeFailedPods is only allowed for type RemoveFailedPods"
// +kubebuilder:validation:XValidation:rule="(self.type == 'MarkNodeOutOfService') == has(self.markNodeOutOfService)",message="markNodeOutOfService is required for type MarkNodeOutOfService and not allowed otherwise"
type Action struct {
	// type of the action.
	// +required
	Type ActionType `json:"type"`

	// restartPod deletes pods so their controller recreates them. Without
	// it, the incident's target pod is restarted.
	// +optional
	RestartPod *RestartPodAction `json:"restartPod,omitempty"`

	// rolloutRestart restarts a workload the way kubectl rollout restart does.
	// +optional
	RolloutRestart *RolloutRestartAction `json:"rolloutRestart,omitempty"`

	// restartSystemdUnit restarts a unit on the incident's node through the
	// node agent. The agent refuses units outside its allowlist.
	// +optional
	RestartSystemdUnit *RestartSystemdUnitAction `json:"restartSystemdUnit,omitempty"`

	// drain evicts the pods on the incident's node. Drain cordons first.
	// +optional
	Drain *DrainAction `json:"drain,omitempty"`

	// freeMemory tunes FreeMemory: the node agent kills the pods using the
	// most memory on the incident's node, BestEffort before Burstable.
	// Guaranteed pods, static pods, kube-system and Kuratio's own pods are
	// never touched. Their controllers or the kubelet start them again.
	// +optional
	FreeMemory *FreeMemoryAction `json:"freeMemory,omitempty"`

	// restartStaticPod restarts a control-plane component that the kubelet
	// runs from a manifest (kubeadm): the node agent stops its container
	// through the container runtime and the kubelet starts it again. Deleting
	// a static pod's mirror pod does not restart it.
	// +optional
	RestartStaticPod *RestartStaticPodAction `json:"restartStaticPod,omitempty"`
	// plugin names a plugin action. The node agent calls it on the incident's
	// node, only if the Policy's spec.plugins lists the plugin and the
	// action, and only if the plugin supports dry run for it. The step's
	// risk is the higher of the runbook's and the one the plugin declares.
	// +optional
	Plugin *PluginAction `json:"plugin,omitempty"`

	// expandPVC tunes ExpandPVC.
	// +optional
	ExpandPVC *ExpandPVCAction `json:"expandPVC,omitempty"`

	// removeUnusedImages tunes RemoveUnusedImages.
	// +optional
	RemoveUnusedImages *RemoveUnusedImagesAction `json:"removeUnusedImages,omitempty"`

	// vacuumJournal tunes VacuumJournal.
	// +optional
	VacuumJournal *VacuumJournalAction `json:"vacuumJournal,omitempty"`

	// removeFailedPods tunes RemoveFailedPods.
	// +optional
	RemoveFailedPods *RemoveFailedPodsAction `json:"removeFailedPods,omitempty"`

	// markNodeOutOfService says how MarkNodeOutOfService knows that the node
	// is off.
	// +optional
	MarkNodeOutOfService *MarkNodeOutOfServiceAction `json:"markNodeOutOfService,omitempty"`
}

// OutOfServiceProof is how it is known that a node is off.
// +kubebuilder:validation:Enum=Approval;Watchdog
type OutOfServiceProof string

const (
	// ProofApproval: a human says so by approving the Remediation. The
	// runbook needs risk high, and the Policy's autoApprove does not count.
	ProofApproval OutOfServiceProof = "Approval"
	// ProofWatchdog: the node's watchdog has reset it. The step waits until
	// that is certain. It needs fencing (chart value agent.fencing).
	ProofWatchdog OutOfServiceProof = "Watchdog"
)

// MarkNodeOutOfServiceAction tunes a MarkNodeOutOfService step.
type MarkNodeOutOfServiceAction struct {
	// proof that the node is off: Approval (a human who approves the
	// Remediation says so; risk high, and autoApprove does not count) or
	// Watchdog (the step waits until the node's watchdog has reset it for
	// certain, and fails when that cannot be known).
	// +required
	Proof OutOfServiceProof `json:"proof"`
}

// RemoveFailedPodsAction tunes a RemoveFailedPods step.
type RemoveFailedPodsAction struct {
	// olderThan is how long ago a pod must have failed.
	// +optional
	// +kubebuilder:default="1h"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m') && duration(self) <= duration('720h')",message="olderThan must be between 1m and 720h"
	OlderThan metav1.Duration `json:"olderThan,omitzero"`
}

// RemoveUnusedImagesAction tunes a RemoveUnusedImages step.
type RemoveUnusedImagesAction struct {
	// unusedFor is how long no container, running or stopped, may have used
	// an image. The node agent counts while it runs: after a restart of the
	// agent the count begins again.
	// +optional
	// +kubebuilder:default="24h"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m') && duration(self) <= duration('720h')",message="unusedFor must be between 1m and 720h"
	UnusedFor metav1.Duration `json:"unusedFor,omitzero"`

	// targetPercent is how full the images' filesystem may be when the step
	// stops removing.
	// +optional
	// +kubebuilder:default=65
	// +kubebuilder:validation:Minimum=10
	// +kubebuilder:validation:Maximum=95
	TargetPercent int32 `json:"targetPercent,omitempty"`
}

// VacuumJournalAction tunes a VacuumJournal step.
type VacuumJournalAction struct {
	// maxMiB is how large the journal may be, in MiB, when the step stops
	// deleting.
	// +optional
	// +kubebuilder:default=500
	// +kubebuilder:validation:Minimum=50
	MaxMiB int32 `json:"maxMiB,omitempty"`
}

// ExpandPVCAction tunes an ExpandPVC step.
type ExpandPVCAction struct {
	// pastCap grows a claim that has reached its cap, or has none, by one
	// step past it. Such a runbook should have risk high, so a human
	// approves each step. A claim that another tool manages (GitOps, an
	// owner) is never grown past its max-size annotation.
	// +optional
	PastCap bool `json:"pastCap,omitempty"`
}

// PluginAction is an action of a plugin and its parameters.
type PluginAction struct {
	// plugin to call.
	// +required
	Plugin PluginName `json:"plugin"`
	// action of the plugin to run.
	// +required
	Action PluginCall `json:"action"`
	// scope is Node (the node agent on the incident's node calls the
	// plugin) or Cluster (the controller does, on its own node).
	// +optional
	// +kubebuilder:default=Node
	Scope PluginScope `json:"scope,omitempty"`
	// params for the action, as the plugin describes them.
	// +optional
	Params PluginParams `json:"params,omitempty"`
}

// StaticPodComponent is a control-plane component RestartStaticPod may
// restart. For etcd that is the node's own member; the safety gate lets it
// run only while the other members keep quorum.
// +kubebuilder:validation:Enum=kube-apiserver;kube-controller-manager;kube-scheduler;etcd
type StaticPodComponent string

// RestartStaticPodAction names the component to restart.
type RestartStaticPodAction struct {
	// component is the static pod's component label, as kubeadm sets it.
	// +required
	Component StaticPodComponent `json:"component"`
}

// FreeMemoryAction tunes a FreeMemory step.
type FreeMemoryAction struct {
	// maxPods is how many pods one step may kill, largest first.
	// +optional
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=5
	MaxPods int32 `json:"maxPods,omitempty"`

	// excludeNamespaces are left alone besides kube-system and Kuratio's
	// own namespace.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=63
	ExcludeNamespaces []string `json:"excludeNamespaces,omitempty"`
}

// RestartPodAction selects the pods to restart.
type RestartPodAction struct {
	// namespace of the pods.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace"`

	// labelSelector selects the pods.
	// +required
	LabelSelector metav1.LabelSelector `json:"labelSelector"`

	// onIncidentNode limits the pods to the incident's node. Pods are
	// restarted one at a time.
	// +optional
	// +kubebuilder:default=true
	OnIncidentNode *bool `json:"onIncidentNode,omitempty"`

	// targetOnly restarts only the incident's target, which must be a Pod in
	// namespace that labelSelector matches. Other matching pods, such as a
	// healthy replica on the same node, are left alone.
	// +optional
	TargetOnly bool `json:"targetOnly,omitempty"`
}

// WorkloadKind is a kind that supports a rollout restart.
// +kubebuilder:validation:Enum=Deployment;DaemonSet;StatefulSet
type WorkloadKind string

// RolloutRestartAction names the workload to restart.
type RolloutRestartAction struct {
	// kind of the workload.
	// +required
	Kind WorkloadKind `json:"kind"`

	// namespace of the workload.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace"`

	// name of the workload.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// RestartSystemdUnitAction names the unit to restart.
type RestartSystemdUnitAction struct {
	// unit to restart.
	// +required
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9@._-]{1,250}\.service$`
	Unit string `json:"unit"`
}

// DrainAction tunes a drain.
type DrainAction struct {
	// timeout for the whole drain.
	// +optional
	// +kubebuilder:default="10m"
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s') && duration(self) <= duration('2h')",message="timeout must be more than 0s and at most 2h"
	Timeout metav1.Duration `json:"timeout,omitzero"`

	// deleteEmptyDirData allows evicting pods that use emptyDir volumes.
	// +optional
	DeleteEmptyDirData bool `json:"deleteEmptyDirData,omitempty"`
}

// Step is one action in a runbook.
type Step struct {
	// name of the step, unique in the runbook.
	// +required
	Name RuleName `json:"name"`

	// action to run.
	// +required
	Action Action `json:"action"`

	// preconditions must all be true right before the step runs, or the
	// remediation stops. They see `incident`, `target`, `targetObject` (the
	// live target if it is a Pod or Node, else an empty map) and
	// `nodeIncidents` (the other incidents on the incident's node whose fault
	// is present: name, checkRef, domain, phase).
	// +optional
	// +kubebuilder:validation:MaxItems=8
	Preconditions []CELExpression `json:"preconditions,omitempty"`

	// timeout of the step.
	// +optional
	// +kubebuilder:default="5m"
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s') && duration(self) <= duration('2h')",message="timeout must be more than 0s and at most 2h"
	Timeout metav1.Duration `json:"timeout,omitzero"`
}

// Diagnosis says which incidents a runbook applies to. When two runbooks with
// different diagnoses match one incident, the incident is Undiagnosed.
type Diagnosis struct {
	// name of the diagnosis, such as kubelet-unresponsive.
	// +required
	Name RuleName `json:"name"`

	// checks are the names of the Checks whose incidents this diagnosis can
	// explain.
	// +required
	// +listType=set
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=253
	Checks []string `json:"checks"`

	// when narrows the match. It sees `incident` and `evidence`, a map of
	// the incident's evidence. Empty means every incident of the checks.
	// +optional
	When CELExpression `json:"when,omitempty"`
}

// Verification says how to confirm that a remediation worked: the incident's
// check runs again and must pass.
type Verification struct {
	// delay before the first verification run.
	// +optional
	// +kubebuilder:default="30s"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('0s') && duration(self) <= duration('1h')",message="delay must be between 0s and 1h"
	Delay metav1.Duration `json:"delay,omitzero"`

	// retries after the first failed verification run, one check interval
	// apart. When all fail, the incident is Undiagnosed.
	// +optional
	// +kubebuilder:default=3
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=10
	Retries int32 `json:"retries,omitempty"`
}

// RunbookSpec maps a diagnosis to ordered actions.
// +kubebuilder:validation:XValidation:rule="self.risk == 'high' || self.steps.all(s, !(s.action.type in ['Cordon', 'Drain']))",message="a runbook with a Cordon or Drain step must have risk high"
// +kubebuilder:validation:XValidation:rule="self.risk == 'high' || self.steps.all(s, s.action.type != 'RebootNode')",message="a runbook with a RebootNode step must have risk high"
// +kubebuilder:validation:XValidation:rule="self.risk == 'high' || self.steps.all(s, s.action.type != 'ApproveKubeletServingCSR')",message="a runbook with an ApproveKubeletServingCSR step must have risk high"
// +kubebuilder:validation:XValidation:rule="self.risk == 'high' || self.steps.all(s, !has(s.action.markNodeOutOfService) || s.action.markNodeOutOfService.proof != 'Approval')",message="a runbook with a MarkNodeOutOfService step whose proof is Approval must have risk high"
// +kubebuilder:validation:XValidation:rule="!has(self.offline) || !self.offline || self.steps.all(s, s.action.type in ['RestartSystemdUnit', 'RestartStaticPod', 'FreeMemory', 'RebootNode'])",message="an offline runbook may only have node-side steps: RestartSystemdUnit, RestartStaticPod, FreeMemory and RebootNode (not EtcdDefragment: offline, nothing keeps the members to one at a time)"
// +kubebuilder:validation:XValidation:rule="!has(self.offline) || !self.offline || self.risk == 'low' || (has(self.lastResort) && self.lastResort)",message="an offline runbook must have risk low unless it is a last resort"
type RunbookSpec struct {
	// description says in plain words what this runbook does, and what people
	// notice of it. It is shown to humans, above all to those who approve it;
	// Kuratio never uses it to decide anything.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Description string `json:"description,omitempty"`

	// domain this runbook belongs to. The Policy sets the mode per domain.
	// +required
	Domain Domain `json:"domain"`

	// diagnosis this runbook fixes.
	// +required
	Diagnosis Diagnosis `json:"diagnosis"`

	// risk of the runbook. High-risk runbooks need approval in every mode.
	// +required
	Risk Risk `json:"risk"`

	// steps run in order. A failed step stops the remediation.
	// +required
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=16
	Steps []Step `json:"steps"`

	// verification after the last step.
	// +optional
	// +kubebuilder:default={}
	Verification Verification `json:"verification,omitzero"`

	// cooldown is the least time between two runs of this runbook, or of
	// another one with the same actions, on the same target.
	// +optional
	// +kubebuilder:default="30m"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m') && duration(self) <= duration('168h')",message="cooldown must be between 1m and 168h"
	Cooldown metav1.Duration `json:"cooldown,omitzero"`

	// offline lets the node agent run this runbook from its cached copy
	// while it cannot reach any API server: only on its own node, only with
	// the domain in enforce in its cached Policy, and only after 5 minutes
	// without the API. Its steps must be node-side (RestartSystemdUnit,
	// FreeMemory, RebootNode), and it must be low risk unless it is a last
	// resort.
	// +optional
	Offline bool `json:"offline,omitempty"`

	// lastResort makes this runbook the next step after another runbook for
	// the same fault failed: it is never chosen first, and it does not
	// count as a second match. With the API up it runs like any runbook
	// (high risk waits for approval). Offline, the agent may run a
	// high-risk last resort without approval, on its own node only.
	// +optional
	LastResort bool `json:"lastResort,omitempty"`
}

// Breaker is the circuit-breaker state of this runbook for one target.
type Breaker struct {
	// target key, kind/namespace/name.
	// +required
	// +kubebuilder:validation:MaxLength=400
	Target string `json:"target"`

	// failures counts failed verifications in a row.
	// +required
	Failures int32 `json:"failures"`

	// open is true when the runbook is disabled for this target.
	// +optional
	Open bool `json:"open,omitempty"`

	// lastFailureTime is the time of the last failed verification.
	// +optional
	LastFailureTime *metav1.Time `json:"lastFailureTime,omitempty"`
}

// RunbookStatus defines the observed state of Runbook.
type RunbookStatus struct {
	// observedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// breakers holds circuit-breaker state per target. A target with no
	// entry has no failures.
	// +optional
	// +listType=map
	// +listMapKey=target
	// +kubebuilder:validation:MaxItems=256
	Breakers []Breaker `json:"breakers,omitempty"`

	// conditions: Ready is True when the spec is valid and every CEL
	// expression compiles.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Domain",type=string,JSONPath=`.spec.domain`
// +kubebuilder:printcolumn:name="Diagnosis",type=string,JSONPath=`.spec.diagnosis.name`
// +kubebuilder:printcolumn:name="Risk",type=string,JSONPath=`.spec.risk`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// KuratioRunbook maps a diagnosis to ordered actions with preconditions, risk level,
// verification and cooldown.
type KuratioRunbook struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Runbook
	// +required
	Spec RunbookSpec `json:"spec"`

	// status defines the observed state of Runbook
	// +optional
	Status RunbookStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// KuratioRunbookList contains a list of KuratioRunbook
type KuratioRunbookList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []KuratioRunbook `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &KuratioRunbook{}, &KuratioRunbookList{})
		return nil
	})
}
