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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// PolicyName is the only allowed name of the Policy object.
const PolicyName = "cluster"

// DomainPolicy sets the mode of one domain.
type DomainPolicy struct {
	// name of the domain.
	// +required
	Name Domain `json:"name"`

	// mode of the domain.
	// +required
	Mode Mode `json:"mode"`
}

// RateLimits cap how often Kuratio acts.
type RateLimits struct {
	// maxActionsPerHour caps remediations started per hour, across the
	// cluster.
	// +optional
	// +kubebuilder:default=6
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	MaxActionsPerHour int32 `json:"maxActionsPerHour,omitempty"`

	// backoffBase is the wait after the first failed remediation on a
	// target. It doubles after each further failure.
	// +optional
	// +kubebuilder:default="1m"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('10s') && duration(self) <= duration('1h')",message="backoffBase must be between 10s and 1h"
	BackoffBase metav1.Duration `json:"backoffBase,omitzero"`

	// backoffMax caps the backoff.
	// +optional
	// +kubebuilder:default="1h"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m') && duration(self) <= duration('168h')",message="backoffMax must be between 1m and 168h"
	BackoffMax metav1.Duration `json:"backoffMax,omitzero"`

	// circuitBreakerFailures is how many failed verifications in a row
	// disable a runbook for a target.
	// +optional
	// +kubebuilder:default=3
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10
	CircuitBreakerFailures int32 `json:"circuitBreakerFailures,omitempty"`
}

// MaintenanceWindow is a recurring period with no actions.
type MaintenanceWindow struct {
	// name of the window.
	// +required
	Name RuleName `json:"name"`

	// schedule is a five-field cron expression, in UTC, for the start of
	// each window.
	// +required
	// +kubebuilder:validation:MinLength=9
	// +kubebuilder:validation:MaxLength=128
	Schedule string `json:"schedule"`

	// duration of each window.
	// +required
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m') && duration(self) <= duration('168h')",message="duration must be between 1m and 168h"
	Duration metav1.Duration `json:"duration"`
}

// Exclusions are objects Kuratio never acts on. It still records incidents.
type Exclusions struct {
	// nodeSelector excludes matching nodes.
	// +optional
	NodeSelector *metav1.LabelSelector `json:"nodeSelector,omitempty"`

	// namespaces excluded by name.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=63
	Namespaces []string `json:"namespaces,omitempty"`
}

// SecretKeyRef points at one key of a Secret in Kuratio's namespace.
type SecretKeyRef struct {
	// name of the Secret.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// key in the Secret.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Key string `json:"key"`
}

// Notification says where Undiagnosed incidents are announced.
type Notification struct {
	// webhookURL is read from a Secret, since webhook URLs often carry a
	// token. Kuratio POSTs a JSON summary to it.
	// +optional
	WebhookURL *SecretKeyRef `json:"webhookURL,omitempty"`

	// alertmanagerURL is the base URL of an Alertmanager to post alerts to.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="isURL(self) && url(self).getScheme() in ['http', 'https']",message="alertmanagerURL must be an http or https URL"
	AlertmanagerURL string `json:"alertmanagerURL,omitempty"`
}

// PolicySpec sets modes, limits, windows and exclusions for the cluster.
type PolicySpec struct {
	// defaultMode applies to every domain not listed in domains.
	// +optional
	// +kubebuilder:default=observe
	DefaultMode Mode `json:"defaultMode,omitempty"`

	// domains sets the mode per domain.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Domains []DomainPolicy `json:"domains,omitempty"`

	// soakPeriod is how long a domain must run in suggest, with no
	// remediation failed or rejected, before enforce takes effect. Until
	// then a domain set to enforce acts as suggest. 0s turns the soak off.
	// +optional
	// +kubebuilder:default="168h"
	SoakPeriod *metav1.Duration `json:"soakPeriod,omitempty"`

	// autoApprove names high-risk runbooks that run without approval in a
	// domain in enforce; "*" names them all. Unset, every high-risk runbook
	// waits for a human. All other limits still hold: blast radius, quorum,
	// rate limits, cooldown, circuit breaker, pause and exclusions. A runbook
	// with a MarkNodeOutOfService step whose proof is Approval always waits:
	// only a human can know that the node is off.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=253
	// +kubebuilder:validation:items:Pattern=`^(\*|[a-z0-9]([-a-z0-9.]*[a-z0-9])?)$`
	AutoApprove []string `json:"autoApprove,omitempty"`

	// settlePeriod is how long a node that became Ready again stays in
	// maintenance (status.maintenance), while its pods start after a reboot.
	// 0s turns it off: then only a cordoned node is in maintenance.
	// +optional
	// +kubebuilder:default="5m"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('0s') && duration(self) <= duration('1h')",message="settlePeriod must be between 0s and 1h"
	SettlePeriod *metav1.Duration `json:"settlePeriod,omitempty"`

	// incidentRetention is how long a resolved incident is kept, counted from
	// when it was resolved or the fault was last seen, whichever is later.
	// Then it is deleted with its remediations. Open and Undiagnosed incidents
	// are never deleted. 0s keeps all. The least is 168h, the longest cooldown
	// and backoff: both are counted from the remediations. An IncidentGroup is
	// kept as long after its last fault ended.
	// +optional
	// +kubebuilder:default="720h"
	// +kubebuilder:validation:XValidation:rule="duration(self) == duration('0s') || duration(self) >= duration('168h')",message="incidentRetention must be 0s or at least 168h"
	IncidentRetention *metav1.Duration `json:"incidentRetention,omitempty"`

	// paused stops all actions in the cluster. Incidents are still recorded.
	// +optional
	Paused bool `json:"paused,omitempty"`

	// rateLimits cap how often Kuratio acts.
	// +optional
	// +kubebuilder:default={}
	RateLimits RateLimits `json:"rateLimits,omitzero"`

	// maintenanceWindows are recurring periods with no actions.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	MaintenanceWindows []MaintenanceWindow `json:"maintenanceWindows,omitempty"`

	// exclusions are objects Kuratio never acts on.
	// +optional
	Exclusions Exclusions `json:"exclusions,omitzero"`

	// notification says where Undiagnosed incidents are announced.
	// +optional
	Notification Notification `json:"notification,omitzero"`
	// plugins the node agents may call. A plugin's socket that is not
	// listed is ignored, and only the listed actions of a plugin can run.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	Plugins []PluginPolicy `json:"plugins,omitempty"`

	// volumeExpansion limits how far ExpandPVC grows claims.
	// +optional
	VolumeExpansion VolumeExpansion `json:"volumeExpansion,omitzero"`

	// infraNamespaces are namespaces with infrastructure workloads, such as
	// rook-ceph or an ingress controller's. The rules about resource limits
	// and quotas look at these, and always at kube-system and Kuratio's own
	// namespace.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	InfraNamespaces []string `json:"infraNamespaces,omitempty"`
}

// VolumeExpansion limits how far ExpandPVC grows PersistentVolumeClaims.
type VolumeExpansion struct {
	// maxSize is the size a claim may be grown to without approval, unless
	// its max-size annotation (kur8io.nlforge.se/max-size) sets its own.
	// Unset, only claims with the annotation are grown.
	// +optional
	MaxSize *resource.Quantity `json:"maxSize,omitempty"`
}

// PluginPolicy lets the node agents call one plugin.
type PluginPolicy struct {
	// name of the plugin.
	// +required
	Name PluginName `json:"name"`
	// actions of the plugin that runbooks may run. Its probes need no
	// listing: they only read.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=32
	Actions []PluginCall `json:"actions,omitempty"`
}

// PluginStatus is what a node agent found on its node for one plugin.
type PluginStatus struct {
	// name of the plugin.
	// +required
	Name PluginName `json:"name"`
	// node the agent or controller runs on.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Node string `json:"node"`
	// scope is Node for a plugin the node agent found, Cluster for one a
	// controller replica found.
	// +optional
	Scope PluginScope `json:"scope,omitempty"`
	// version the plugin reports.
	// +optional
	// +kubebuilder:validation:MaxLength=64
	Version string `json:"version,omitempty"`
	// apiVersion of the plugin interface the plugin speaks.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	APIVersion string `json:"apiVersion,omitempty"`
	// probes the plugin offers.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=32
	Probes []PluginCall `json:"probes,omitempty"`
	// actions the plugin offers.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=32
	Actions []PluginActionStatus `json:"actions,omitempty"`
	// error says why the agent does not use the plugin, such as an
	// interface version it does not know or a plugin not in spec.plugins.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Error string `json:"error,omitempty"`
}

// PluginActionStatus is one action a plugin offers.
type PluginActionStatus struct {
	// name of the action.
	// +required
	Name PluginCall `json:"name"`
	// risk the plugin declares: the least risk of a step that runs it.
	// +required
	Risk Risk `json:"risk"`
	// dryRun is true when the action supports dry run. The agent refuses
	// an action without it.
	// +optional
	DryRun bool `json:"dryRun,omitempty"`
}

// PolicyStatus defines the observed state of Policy.
type PolicyStatus struct {
	// observedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions: Ready is True when the spec is valid, including the cron
	// schedules and the referenced Secret.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// domains shows the soak of every domain set to suggest or enforce.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=65
	// +optional
	Domains []DomainStatus `json:"domains,omitempty"`
	// plugins lists what each node agent found, one entry per plugin and
	// node, and the cluster plugins each controller replica found. Each
	// agent writes its own node's node plugins, each controller replica its
	// node's cluster plugins.
	// +listType=map
	// +listMapKey=name
	// +listMapKey=node
	// +kubebuilder:validation:MaxItems=4096
	// +optional
	Plugins []PluginStatus `json:"plugins,omitempty"`

	// maintenance lists the nodes in maintenance: cordoned, or Ready again
	// for less than settlePeriod (back from a reboot). Kuratio opens no new
	// incident on them, and node checks can leave them out (CEL variable
	// maintenanceNodes). The controller writes it.
	// +listType=map
	// +listMapKey=node
	// +kubebuilder:validation:MaxItems=4096
	// +optional
	Maintenance []NodeMaintenance `json:"maintenance,omitempty"`
}

// MaintenanceReason says why a node is in maintenance.
// +kubebuilder:validation:Enum=Cordoned;Settling
type MaintenanceReason string

const (
	// MaintenanceCordoned is a node marked unschedulable, as kubectl drain
	// and kubectl cordon do.
	MaintenanceCordoned MaintenanceReason = "Cordoned"
	// MaintenanceSettling is a node that became Ready less than
	// settlePeriod ago, while its pods start again.
	MaintenanceSettling MaintenanceReason = "Settling"
)

// NodeMaintenance is one node in maintenance.
type NodeMaintenance struct {
	// node is the node's name.
	// +required
	// +kubebuilder:validation:MaxLength=253
	Node string `json:"node"`

	// reason is Cordoned or Settling.
	// +required
	Reason MaintenanceReason `json:"reason"`

	// untilTime is when a Settling node leaves maintenance.
	// +optional
	UntilTime *metav1.Time `json:"untilTime,omitempty"`
}

// DomainStatus is the soak of one domain.
type DomainStatus struct {
	// name of the domain, or "*" for the domains that defaultMode covers.
	// +required
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// mode in effect. A domain set to enforce is in suggest until its soak
	// is over.
	// +required
	Mode Mode `json:"mode"`

	// sinceTime is when the domain left observe.
	// +required
	SinceTime metav1.Time `json:"sinceTime"`

	// lastProblemTime is when the last remediation in the domain failed or
	// was rejected during the soak. The soak counts from it.
	// +optional
	LastProblemTime *metav1.Time `json:"lastProblemTime,omitempty"`

	// lastProblem names that remediation.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	LastProblem string `json:"lastProblem,omitempty"`

	// enforceTime is when enforce took effect.
	// +optional
	EnforceTime *metav1.Time `json:"enforceTime,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'cluster'",message="the Policy must be named cluster"
// +kubebuilder:printcolumn:name="Default",type=string,JSONPath=`.spec.defaultMode`
// +kubebuilder:printcolumn:name="Paused",type=boolean,JSONPath=`.spec.paused`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// KuratioPolicy sets the mode per domain, rate limits, maintenance windows and
// exclusions. There is one, named cluster. Without it every domain is in
// observe mode.
type KuratioPolicy struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Policy
	// +required
	Spec PolicySpec `json:"spec"`

	// status defines the observed state of Policy
	// +optional
	Status PolicyStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// KuratioPolicyList contains a list of KuratioPolicy
type KuratioPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []KuratioPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &KuratioPolicy{}, &KuratioPolicyList{})
		return nil
	})
}
