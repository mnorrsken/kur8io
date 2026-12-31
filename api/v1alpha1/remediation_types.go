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

// Approval is a human decision on a remediation.
// +kubebuilder:validation:Enum=Approved;Rejected
type Approval string

const (
	ApprovalApproved Approval = "Approved"
	ApprovalRejected Approval = "Rejected"
)

// RemediationSpec is one planned run of a runbook. The controller creates it;
// afterwards only approval may be set, once.
// +kubebuilder:validation:XValidation:rule="has(self.nodeName) == has(oldSelf.nodeName) && (!has(self.nodeName) || self.nodeName == oldSelf.nodeName)",message="nodeName is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.dryRun) == has(oldSelf.dryRun) && (!has(self.dryRun) || self.dryRun == oldSelf.dryRun)",message="dryRun is immutable"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.approval) || (has(self.approval) && self.approval == oldSelf.approval)",message="approval can be set once and not changed"
type RemediationSpec struct {
	// incidentRef is the name of the Incident this remediation was made for.
	// It is verified by that incident's check. status.incidents lists the
	// others that wait for the same repair.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="incidentRef is immutable"
	IncidentRef string `json:"incidentRef"`

	// runbookRef is the name of the Runbook to run.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="runbookRef is immutable"
	RunbookRef string `json:"runbookRef"`

	// runbookGeneration pins the runbook version. If the runbook changes
	// before the remediation runs, the remediation is skipped.
	// +required
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="runbookGeneration is immutable"
	RunbookGeneration int64 `json:"runbookGeneration"`

	// risk copied from the runbook when the remediation was created.
	// +required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="risk is immutable"
	Risk Risk `json:"risk"`

	// target of the remediation, copied from the incident.
	// +required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="target is immutable"
	Target Target `json:"target"`

	// nodeName is the node whose agent runs the node-local steps. Agents
	// watch only remediations with their own node name.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	NodeName string `json:"nodeName,omitempty"`

	// dryRun reports what each step would do without doing it.
	// +optional
	DryRun bool `json:"dryRun,omitempty"`

	// approval is set by a human when the remediation waits for approval.
	// Who set it is recorded in the object's managed fields and in an Event.
	// +optional
	Approval Approval `json:"approval,omitempty"`
}

// RemediationPhase is where a remediation is.
// +kubebuilder:validation:Enum=Pending;AwaitingApproval;Running;Verifying;Succeeded;Failed;Rejected;Skipped
type RemediationPhase string

const (
	RemediationPending          RemediationPhase = "Pending"
	RemediationAwaitingApproval RemediationPhase = "AwaitingApproval"
	RemediationRunning          RemediationPhase = "Running"
	RemediationVerifying        RemediationPhase = "Verifying"
	RemediationSucceeded        RemediationPhase = "Succeeded"
	RemediationFailed           RemediationPhase = "Failed"
	RemediationRejected         RemediationPhase = "Rejected"
	RemediationSkipped          RemediationPhase = "Skipped"
)

// StepPhase is where one step is.
// +kubebuilder:validation:Enum=Pending;Running;Succeeded;Failed;Skipped
type StepPhase string

const (
	StepPending   StepPhase = "Pending"
	StepRunning   StepPhase = "Running"
	StepSucceeded StepPhase = "Succeeded"
	StepFailed    StepPhase = "Failed"
	StepSkipped   StepPhase = "Skipped"
)

// StepStatus is the outcome of one step.
type StepStatus struct {
	// name of the step in the runbook.
	// +required
	Name RuleName `json:"name"`

	// phase of the step.
	// +required
	Phase StepPhase `json:"phase"`

	// startTime is when the step started.
	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`

	// completionTime is when the step ended.
	// +optional
	CompletionTime *metav1.Time `json:"completionTime,omitempty"`

	// message says what the step did, or in a dry run what it would do.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	Message string `json:"message,omitempty"`
}

// RemediationStatus defines the observed state of Remediation.
type RemediationStatus struct {
	// phase of the remediation.
	// +optional
	Phase RemediationPhase `json:"phase,omitempty"`

	// incidents are the names of the incidents that wait for this repair: the
	// one in spec.incidentRef first, then those that joined it because their
	// runbook does the same on the same target. Each is checked on its own
	// after the repair. For humans, and for the soak of their domains. It never
	// decides what runs.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=32
	// +kubebuilder:validation:items:MaxLength=253
	Incidents []string `json:"incidents,omitempty"`

	// steps in runbook order.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Steps []StepStatus `json:"steps,omitempty"`

	// verificationAttempts counts verification runs so far.
	// +optional
	VerificationAttempts int32 `json:"verificationAttempts,omitempty"`

	// lastVerificationTime is the time of the check observation that the
	// last verification run counted, so each observation counts once.
	// +optional
	LastVerificationTime *metav1.Time `json:"lastVerificationTime,omitempty"`

	// startTime is when the first step started.
	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`

	// completionTime is when the remediation reached a final phase.
	// +optional
	CompletionTime *metav1.Time `json:"completionTime,omitempty"`

	// conditions represent the current state of the Remediation.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:selectablefield:JSONPath=`.spec.nodeName`
// +kubebuilder:printcolumn:name="Incident",type=string,JSONPath=`.spec.incidentRef`
// +kubebuilder:printcolumn:name="Runbook",type=string,JSONPath=`.spec.runbookRef`
// +kubebuilder:printcolumn:name="Risk",type=string,JSONPath=`.spec.risk`
// +kubebuilder:printcolumn:name="Node",type=string,JSONPath=`.spec.nodeName`
// +kubebuilder:printcolumn:name="Approval",type=string,JSONPath=`.spec.approval`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// KuratioRemediation is one execution of a runbook. It waits for approval when the
// policy or the runbook's risk requires it.
type KuratioRemediation struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Remediation
	// +required
	Spec RemediationSpec `json:"spec"`

	// status defines the observed state of Remediation
	// +optional
	Status RemediationStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// KuratioRemediationList contains a list of KuratioRemediation
type KuratioRemediationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []KuratioRemediation `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &KuratioRemediation{}, &KuratioRemediationList{})
		return nil
	})
}
