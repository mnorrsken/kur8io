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

const (
	// TeamPolicyName is the name of the Policy that a namespace joins with.
	TeamPolicyName = "default"
	// PlatformPolicyName is the name of the Policy in Kuratio's own namespace.
	PlatformPolicyName = "platform"
	// ConditionCanRepair on the Policy of a namespace is True when a
	// RoleBinding there lets Kuratio repair.
	ConditionCanRepair = "CanRepair"
)

// RateLimits cap how often Kuratio acts.
type RateLimits struct {
	// maxActionsPerHour caps remediations started per hour: in the namespace
	// (6 if unset), or in the Policy named platform over all namespaces
	// together (30 if unset).
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	MaxActionsPerHour int32 `json:"maxActionsPerHour,omitempty"`

	// backoffBase is the wait after the first failed remediation on a
	// target, 1m if unset. It doubles after each further failure.
	// +optional
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('10s') && duration(self) <= duration('1h')",message="backoffBase must be between 10s and 1h"
	BackoffBase metav1.Duration `json:"backoffBase,omitzero"`

	// backoffMax caps the backoff, 1h if unset.
	// +optional
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m') && duration(self) <= duration('168h')",message="backoffMax must be between 1m and 168h"
	BackoffMax metav1.Duration `json:"backoffMax,omitzero"`

	// circuitBreakerFailures is how many failed remediations in a row disable
	// a runbook for a target, 3 if unset. To enable it again, delete the
	// failed Remediations.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10
	CircuitBreakerFailures int32 `json:"circuitBreakerFailures,omitempty"`
}

// PolicySpec sets modes, limits and windows for one namespace, or in the
// Policy named platform the most that all of them may.
type PolicySpec struct {
	// defaultMode applies to every domain not listed in domains.
	// +optional
	// +kubebuilder:default=observe
	DefaultMode kur8iov1alpha1.Mode `json:"defaultMode,omitempty"`

	// domains sets the mode per domain.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Domains []kur8iov1alpha1.DomainPolicy `json:"domains,omitempty"`

	// soakPeriod is how long a domain must run in suggest, with no
	// remediation failed or rejected, before enforce takes effect. Until then
	// a domain set to enforce acts as suggest. 168h if unset; 0s turns the
	// soak off.
	// +optional
	SoakPeriod *metav1.Duration `json:"soakPeriod,omitempty"`

	// incidentRetention is how long a resolved incident is kept, 720h if
	// unset. Then it is deleted with its remediations. 0s keeps all.
	// +optional
	// +kubebuilder:validation:XValidation:rule="duration(self) == duration('0s') || duration(self) >= duration('168h')",message="incidentRetention must be 0s or at least 168h"
	IncidentRetention *metav1.Duration `json:"incidentRetention,omitempty"`

	// paused stops all repairs. Incidents are still recorded.
	// +optional
	Paused bool `json:"paused,omitempty"`

	// rateLimits cap how often Kuratio acts.
	// +optional
	RateLimits RateLimits `json:"rateLimits,omitzero"`

	// maintenanceWindows are recurring periods with no repairs.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	MaintenanceWindows []kur8iov1alpha1.MaintenanceWindow `json:"maintenanceWindows,omitempty"`

	// notification says where Undiagnosed incidents of all namespaces are
	// announced. Only in the Policy named platform.
	// +optional
	Notification *kur8iov1alpha1.Notification `json:"notification,omitempty"`
}

// PolicyStatus defines the observed state of Policy.
type PolicyStatus struct {
	// observedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions: Ready is True when the spec is valid and the Policy is in a
	// namespace where it counts. CanRepair is True when Kuratio has the right
	// to repair in this namespace.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// domains shows the soak of every domain set to suggest or enforce.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=129
	// +optional
	Domains []kur8iov1alpha1.DomainStatus `json:"domains,omitempty"`
}

// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=wlpolicy
// +kubebuilder:validation:XValidation:rule="self.metadata.name in ['default', 'platform']",message="the Policy of a namespace must be named default; the one of the whole cluster, in Kuratio's own namespace, platform"
// +kubebuilder:validation:XValidation:rule="self.metadata.name == 'platform' || !has(self.spec.notification)",message="only the Policy named platform has notification"
// +kubebuilder:validation:XValidation:rule="self.metadata.name != 'platform' || !(has(self.spec.soakPeriod) || has(self.spec.incidentRetention) || (has(self.spec.rateLimits) && (has(self.spec.rateLimits.backoffBase) || has(self.spec.rateLimits.backoffMax) || has(self.spec.rateLimits.circuitBreakerFailures))))",message="soakPeriod, incidentRetention, backoffBase, backoffMax and circuitBreakerFailures are for the Policy of a namespace, not for platform"
// +kubebuilder:printcolumn:name="Default",type=string,JSONPath=`.spec.defaultMode`
// +kubebuilder:printcolumn:name="Paused",type=boolean,JSONPath=`.spec.paused`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Can Repair",type=string,JSONPath=`.status.conditions[?(@.type=="CanRepair")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Policy turns Kuratio on in its namespace and sets the mode per domain, the
// limits and the maintenance windows there. It is named default. Without it
// Kuratio does not look at the namespace, and deleting it deletes the
// namespace's incidents.
//
// The Policy named platform, in Kuratio's own namespace, is the most that the
// others may: the lower mode of the two counts. Without it every namespace is
// in observe mode.
type KuratioAppPolicy struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Policy
	// +optional
	Spec PolicySpec `json:"spec,omitzero"`

	// status defines the observed state of Policy
	// +optional
	Status PolicyStatus `json:"status,omitzero"`
}
