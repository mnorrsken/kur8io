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

// ActionType is one of the typed actions. There is none that runs a command.
// +kubebuilder:validation:Enum=RestartPod
type ActionType string

// ActionRestartPod deletes the incident's target, a Pod that a controller
// makes again.
const ActionRestartPod ActionType = "RestartPod"

// Action is one typed action. It has no parameters: it acts on the incident's
// target, so it cannot name an object in another namespace.
type Action struct {
	// type of the action. RestartPod deletes the pod that is the incident's
	// target, if a controller makes it again.
	// +required
	Type ActionType `json:"type"`
}

// Step is one action in a runbook.
type Step struct {
	// name of the step, unique in the runbook.
	// +required
	Name kur8iov1alpha1.RuleName `json:"name"`

	// action to run.
	// +required
	Action Action `json:"action"`

	// preconditions must all be true right before the step runs, or it is
	// skipped. They see `incident`, `target` and `targetObject`, the live
	// target if it is a Pod.
	// +optional
	// +kubebuilder:validation:MaxItems=8
	Preconditions []kur8iov1alpha1.CELExpression `json:"preconditions,omitempty"`

	// timeout of the step.
	// +optional
	// +kubebuilder:default="5m"
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s') && duration(self) <= duration('2h')",message="timeout must be more than 0s and at most 2h"
	Timeout metav1.Duration `json:"timeout,omitzero"`
}

// RunbookSpec maps a diagnosis to ordered actions.
type RunbookSpec struct {
	// description says in plain words what this runbook does, and what people
	// notice of it. It is shown to humans, above all to those who approve it;
	// Kuratio never uses it to decide anything.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Description string `json:"description,omitempty"`

	// domain this runbook belongs to. The Policy sets the mode per domain.
	// +required
	Domain kur8iov1alpha1.Domain `json:"domain"`

	// diagnosis this runbook fixes.
	// +required
	Diagnosis kur8iov1alpha1.Diagnosis `json:"diagnosis"`

	// risk of the runbook. High-risk runbooks need approval in every mode.
	// +required
	Risk kur8iov1alpha1.Risk `json:"risk"`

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
	Verification kur8iov1alpha1.Verification `json:"verification,omitzero"`

	// cooldown is the least time between two runs of this runbook, or of
	// another one with the same actions, on the same target.
	// +optional
	// +kubebuilder:default="30m"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m') && duration(self) <= duration('168h')",message="cooldown must be between 1m and 168h"
	Cooldown metav1.Duration `json:"cooldown,omitzero"`
}

// RunbookStatus defines the observed state of Runbook. It says nothing about
// a team: everybody who may read the rules can see it. The circuit breaker is
// counted from the Remediations in the team's namespace.
type RunbookStatus struct {
	// observedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions: Ready is True when the spec is valid and every CEL
	// expression compiles.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=wlrunbook
// +kubebuilder:printcolumn:name="Domain",type=string,JSONPath=`.spec.domain`
// +kubebuilder:printcolumn:name="Diagnosis",type=string,JSONPath=`.spec.diagnosis.name`
// +kubebuilder:printcolumn:name="Risk",type=string,JSONPath=`.spec.risk`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// KuratioAppRunbook maps a diagnosis to ordered actions. One in Kuratio's own namespace
// counts for every namespace that has a Policy. One in another namespace is
// not used yet.
type KuratioAppRunbook struct {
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
