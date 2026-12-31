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

// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=wlincident
// +kubebuilder:printcolumn:name="Severity",type=string,JSONPath=`.status.severity`
// +kubebuilder:printcolumn:name="Kind",type=string,JSONPath=`.spec.target.kind`
// +kubebuilder:printcolumn:name="Target",type=string,JSONPath=`.spec.target.name`
// +kubebuilder:printcolumn:name="Fault",type=boolean,JSONPath=`.status.faultPresent`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Diagnosis",type=string,JSONPath=`.status.diagnosis.name`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="!has(self.spec.nodeName)",message="an incident of a workload has no node"

// KuratioAppIncident is one detected fault in its own namespace: evidence, diagnosis
// and state history. Kuratio makes it.
type KuratioAppIncident struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Incident
	// +required
	Spec kur8iov1alpha1.IncidentSpec `json:"spec"`

	// status defines the observed state of Incident
	// +optional
	Status kur8iov1alpha1.IncidentStatus `json:"status,omitzero"`
}

// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=wlremediation
// +kubebuilder:printcolumn:name="Incident",type=string,JSONPath=`.spec.incidentRef`
// +kubebuilder:printcolumn:name="Runbook",type=string,JSONPath=`.spec.runbookRef`
// +kubebuilder:printcolumn:name="Risk",type=string,JSONPath=`.spec.risk`
// +kubebuilder:printcolumn:name="Approval",type=string,JSONPath=`.spec.approval`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="!has(self.spec.nodeName)",message="a remediation of a workload has no node"

// KuratioAppRemediation is one execution of a runbook, in the namespace of its target.
// Kuratio makes it. It waits for approval when the policy or the runbook's
// risk requires it: who may patch it may approve it.
type KuratioAppRemediation struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Remediation
	// +required
	Spec kur8iov1alpha1.RemediationSpec `json:"spec"`

	// status defines the observed state of Remediation
	// +optional
	Status kur8iov1alpha1.RemediationStatus `json:"status,omitzero"`
}
