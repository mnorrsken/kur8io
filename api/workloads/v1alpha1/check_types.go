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

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// SourceType says what a check reads. There is one: API objects.
// +kubebuilder:validation:Enum=Kubernetes
type SourceType string

// CheckSource says what a check observes.
type CheckSource struct {
	// type is Kubernetes: Kuratio reads API objects.
	// +required
	Type SourceType `json:"type"`

	// kubernetes selects the API objects to evaluate. Each matching object is
	// evaluated on its own and is the target of any incident.
	// +required
	Kubernetes *KubernetesSource `json:"kubernetes,omitempty"`
}

// KubernetesSource selects API objects in the namespace that is looked at.
// Kuratio needs read access to them; its chart grants it per kind.
// +kubebuilder:validation:XValidation:rule="!has(self.involvedObject) || !self.involvedObject || (self.apiVersion == 'v1' && self.kind == 'Event')",message="involvedObject needs apiVersion v1 and kind Event"
// +kubebuilder:validation:XValidation:rule="!has(self.getInvolvedObject) || !self.getInvolvedObject || (has(self.involvedObject) && self.involvedObject)",message="getInvolvedObject needs involvedObject"
type KubernetesSource struct {
	// apiVersion of the objects, such as v1 or apps/v1.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	APIVersion string `json:"apiVersion"`

	// kind of the objects. It must be a namespaced kind.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Kind string `json:"kind"`

	// optional says that the kind need not be served, such as OpenShift's
	// Route. Without it the check passes, instead of being reported as
	// invalid.
	// +optional
	Optional bool `json:"optional,omitempty"`

	// related are objects of other kinds, in the same namespace, that
	// faultWhen and the evidence compare the object with. They see them as
	// related.<name>, a list. A kind the API server does not serve has no
	// entry: test it with 'name' in related.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=4
	Related []RelatedObjects `json:"related,omitempty"`

	// labelSelector limits the objects by label.
	// +optional
	LabelSelector *metav1.LabelSelector `json:"labelSelector,omitempty"`

	// fieldSelector limits the objects by field, such as status.phase=Pending
	// for Pods. Only the fields the API server supports for the kind work.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	FieldSelector string `json:"fieldSelector,omitempty"`

	// involvedObject makes an Event's involvedObject the incident's target,
	// instead of the Event: every Event about one object counts toward one
	// incident. Only for kind Event in v1.
	// +optional
	InvolvedObject bool `json:"involvedObject,omitempty"`

	// getInvolvedObject has Kuratio read the live object each Event is about,
	// which faultWhen and the evidence see as `involved`: an empty map when it
	// is gone. At most 100 objects per namespace and run, those of the most
	// recent Events first. Needs involvedObject.
	// +optional
	GetInvolvedObject bool `json:"getInvolvedObject,omitempty"`
}

// RelatedObjects selects objects, in the same namespace, that a check
// compares its own with.
type RelatedObjects struct {
	// name the expressions use: related.<name>.
	// +required
	// +kubebuilder:validation:MaxLength=31
	// +kubebuilder:validation:Pattern=`^[a-z][a-zA-Z0-9]*$`
	Name string `json:"name"`

	// apiVersion of the objects.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	APIVersion string `json:"apiVersion"`

	// kind of the objects.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Kind string `json:"kind"`

	// labelSelector limits the objects by label.
	// +optional
	LabelSelector *metav1.LabelSelector `json:"labelSelector,omitempty"`
}

// CheckSpec defines what to observe and how often.
type CheckSpec struct {
	// description says in plain words what is wrong when this check finds its
	// fault, and what that means. It is shown to humans on the pages and in the
	// notices; Kuratio never uses it to decide anything.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Description string `json:"description,omitempty"`

	// domain this check belongs to. The Policy sets the mode per domain.
	// +required
	Domain kur8iov1alpha1.Domain `json:"domain"`

	// severity says how bad the fault is: critical when something is down,
	// warning when it works with less safety or will break soon, info when
	// there is no hurry. It changes nothing about what Kuratio may do.
	// +optional
	// +kubebuilder:default=warning
	Severity kur8iov1alpha1.Severity `json:"severity,omitempty"`

	// source of the observation.
	// +required
	Source CheckSource `json:"source"`

	// interval between runs.
	// +optional
	// +kubebuilder:default="1m"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('30s') && duration(self) <= duration('24h')",message="interval must be between 30s and 24h"
	Interval metav1.Duration `json:"interval,omitzero"`

	// for is how long the fault must last before the incident is diagnosed
	// and acted on, like a Prometheus alert's `for`.
	// +optional
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('0s') && duration(self) <= duration('1h')",message="for must be between 0s and 1h"
	For metav1.Duration `json:"for,omitzero"`

	// variables are values that faultWhen and evidence share, read as
	// variables.<name>.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Variables []kur8iov1alpha1.CheckVariable `json:"variables,omitempty"`

	// faultWhen is true when the fault is present. It sees `object`, the API
	// object, `now`, `related`, the source's related objects, and `involved`,
	// the object an Event is about.
	// +required
	FaultWhen kur8iov1alpha1.CELExpression `json:"faultWhen"`

	// evidence copied into the incident when faultWhen is true.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Evidence []kur8iov1alpha1.EvidenceRule `json:"evidence,omitempty"`
}

// CheckStatus defines the observed state of Check. It says nothing about a
// team: everybody who may read the rules can see it.
type CheckStatus struct {
	// observedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// lastRunTime is when the check last ran.
	// +optional
	LastRunTime *metav1.Time `json:"lastRunTime,omitempty"`

	// conditions: Ready is True when the spec is valid and every CEL
	// expression compiles. Answering is False when the last run failed in one
	// or more namespaces.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=wlcheck
// +kubebuilder:printcolumn:name="Domain",type=string,JSONPath=`.spec.domain`
// +kubebuilder:printcolumn:name="Severity",type=string,JSONPath=`.spec.severity`
// +kubebuilder:printcolumn:name="Interval",type=string,JSONPath=`.spec.interval`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// KuratioAppCheck says what to observe in a namespace, and how often. One in Kuratio's
// own namespace counts for every namespace that has a Policy. One in another
// namespace is not used yet.
type KuratioAppCheck struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Check
	// +required
	Spec CheckSpec `json:"spec"`

	// status defines the observed state of Check
	// +optional
	Status CheckStatus `json:"status,omitzero"`
}
