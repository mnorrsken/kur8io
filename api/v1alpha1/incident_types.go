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

// IncidentSpec identifies one fault. The controller sets it when it creates
// the incident and it never changes.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="spec is immutable"
type IncidentSpec struct {
	// fingerprint is a stable hash of check and target. One open incident
	// exists per fingerprint; a reopened fault reuses it.
	// +required
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{16,64}$`
	Fingerprint string `json:"fingerprint"`

	// checkRef is the name of the Check that detected the fault.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	CheckRef string `json:"checkRef"`

	// domain of the check.
	// +required
	Domain Domain `json:"domain"`

	// target is the faulty object.
	// +required
	Target Target `json:"target"`

	// nodeName is the node the fault is on, when it is on one node.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	NodeName string `json:"nodeName,omitempty"`
}

// IncidentPhase is where an incident is in detect, diagnose, remediate,
// verify.
// +kubebuilder:validation:Enum=Detected;Diagnosed;Remediating;Verifying;Resolved;Undiagnosed
type IncidentPhase string

const (
	IncidentDetected    IncidentPhase = "Detected"
	IncidentDiagnosed   IncidentPhase = "Diagnosed"
	IncidentRemediating IncidentPhase = "Remediating"
	IncidentVerifying   IncidentPhase = "Verifying"
	IncidentResolved    IncidentPhase = "Resolved"
	IncidentUndiagnosed IncidentPhase = "Undiagnosed"
)

// UndiagnosedReason says why an incident needs a human.
// +kubebuilder:validation:Enum=NoMatch;Conflict;VerificationFailed;Reopened
type UndiagnosedReason string

const (
	// UndiagnosedNoMatch: no diagnosis matches the evidence.
	UndiagnosedNoMatch UndiagnosedReason = "NoMatch"
	// UndiagnosedConflict: two diagnoses match and disagree.
	UndiagnosedConflict UndiagnosedReason = "Conflict"
	// UndiagnosedVerificationFailed: a runbook ran and verification failed
	// after its retries.
	UndiagnosedVerificationFailed UndiagnosedReason = "VerificationFailed"
	// UndiagnosedReopened: the incident keeps reopening after verified fixes.
	UndiagnosedReopened UndiagnosedReason = "Reopened"
)

// EvidenceEntry is one value captured by a check's evidence rule. Values are
// redacted before they are stored.
type EvidenceEntry struct {
	// name of the evidence rule.
	// +required
	Name RuleName `json:"name"`

	// value captured, cut to 1024 bytes.
	// +required
	// +kubebuilder:validation:MaxLength=1024
	Value string `json:"value"`
}

// EvidenceBundle is what a human gets when an incident is Undiagnosed: the
// state around the fault at the time, redacted and bounded. It is collected
// once per Undiagnosed episode and kept after the incident resolves.
type EvidenceBundle struct {
	// collectedTime is when the bundle was collected.
	// +required
	CollectedTime metav1.Time `json:"collectedTime"`

	// target is the target object's metadata and status as JSON, redacted
	// and cut to 8192 bytes. Spec and data are left out.
	// +optional
	// +kubebuilder:validation:MaxLength=8192
	Target string `json:"target,omitempty"`

	// events are the newest Events about the target, newest first.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=20
	Events []BundleEvent `json:"events,omitempty"`

	// runbooks are the runbooks of the incident's domain that name its check.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=253
	Runbooks []string `json:"runbooks,omitempty"`

	// errors met while collecting, such as a target that no longer exists.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:items:MaxLength=512
	Errors []string `json:"errors,omitempty"`
}

// BundleEvent is one Kubernetes Event in an evidence bundle.
type BundleEvent struct {
	// time the event was last seen.
	// +optional
	Time metav1.Time `json:"time,omitzero"`

	// type is Normal or Warning.
	// +optional
	// +kubebuilder:validation:MaxLength=32
	Type string `json:"type,omitempty"`

	// reason of the event.
	// +optional
	// +kubebuilder:validation:MaxLength=128
	Reason string `json:"reason,omitempty"`

	// message of the event, redacted and cut to 512 bytes.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	Message string `json:"message,omitempty"`

	// count of occurrences.
	// +optional
	Count int32 `json:"count,omitempty"`

	// source is the component that reported the event.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Source string `json:"source,omitempty"`
}

// IncidentGroupRef places one episode of a fault in a group.
type IncidentGroupRef struct {
	// name of the IncidentGroup. The object exists once the group has a
	// second incident.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// faultSince is the episode this is about: the incident's faultSince
	// then. A fault that comes back gets a new place.
	// +required
	FaultSince metav1.Time `json:"faultSince"`

	// startTime is when the fault began, as far as Kuratio can tell.
	// +required
	StartTime metav1.Time `json:"startTime"`
}

// NotificationStatus records the notices sent for one Undiagnosed episode.
type NotificationStatus struct {
	// since is when the Undiagnosed episode began, or when the held
	// remediation was created.
	// +required
	Since metav1.Time `json:"since"`

	// remediation is set when the notice is about this remediation, held by
	// the safety gate for too long, instead of the incident being
	// Undiagnosed.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Remediation string `json:"remediation,omitempty"`

	// group is the name of the incident's group when the first notice was
	// sent. All later ones carry the same.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	Group string `json:"group,omitempty"`

	// severity is set for a notice about a held remediation: the highest of
	// the incidents that waited for it when the first notice was sent. All
	// later ones carry the same.
	// +optional
	Severity Severity `json:"severity,omitempty"`

	// endTime is when Kuratio first saw that the reason for the notice was
	// over. Kuratio stops trying to send the resolved notice an hour later.
	// +optional
	EndTime *metav1.Time `json:"endTime,omitempty"`

	// webhookSentTime is when the webhook accepted the notice.
	// +optional
	WebhookSentTime *metav1.Time `json:"webhookSentTime,omitempty"`

	// alertSentTime is when the alert was last posted to Alertmanager. It is
	// posted again every minute while the incident is Undiagnosed.
	// +optional
	AlertSentTime *metav1.Time `json:"alertSentTime,omitempty"`

	// lastError is the last delivery error, empty after a success.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	LastError string `json:"lastError,omitempty"`
}

// DiagnosisResult is the diagnosis the controller settled on.
type DiagnosisResult struct {
	// name of the diagnosis.
	// +required
	Name RuleName `json:"name"`

	// runbookRef is the name of the Runbook that carries the diagnosis.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	RunbookRef string `json:"runbookRef"`
}

// HistoryEntry records one phase change.
type HistoryEntry struct {
	// time of the change.
	// +required
	Time metav1.Time `json:"time"`

	// phase entered.
	// +required
	Phase IncidentPhase `json:"phase"`

	// message says why.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	Message string `json:"message,omitempty"`
}

// IncidentStatus defines the observed state of Incident.
type IncidentStatus struct {
	// phase of the incident.
	// +optional
	Phase IncidentPhase `json:"phase,omitempty"`

	// undiagnosedReason is set when phase is Undiagnosed.
	// +optional
	UndiagnosedReason UndiagnosedReason `json:"undiagnosedReason,omitempty"`

	// faultPresent is the latest observation: true when the check last saw
	// the fault on the target.
	// +optional
	FaultPresent bool `json:"faultPresent,omitempty"`

	// severity of the check when it last saw the fault. Empty on an incident
	// from before checks had one.
	// +optional
	Severity Severity `json:"severity,omitempty"`

	// lastCheckedTime is when the check last looked at the target, fault or
	// not. Verification waits for an observation after the fix.
	// +optional
	LastCheckedTime *metav1.Time `json:"lastCheckedTime,omitempty"`

	// diagnosis is set once a single diagnosis matches.
	// +optional
	Diagnosis *DiagnosisResult `json:"diagnosis,omitempty"`

	// remediationRef is the name of the Remediation for the current episode
	// of the fault. One remediation per episode; a reopened fault gets a new
	// one. It may have been made for another incident, when that one's runbook
	// does the same on the same target.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	RemediationRef string `json:"remediationRef,omitempty"`

	// evidence from the detecting check, redacted and bounded.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Evidence []EvidenceEntry `json:"evidence,omitempty"`

	// firstSeenTime is when the fault was first detected.
	// +optional
	FirstSeenTime *metav1.Time `json:"firstSeenTime,omitempty"`

	// faultSince is when the current run of observations that see the fault
	// began. It is cleared when a run does not see it. The check's `for`
	// counts from here.
	// +optional
	FaultSince *metav1.Time `json:"faultSince,omitempty"`

	// faultStartTime is set when the node agent saw the fault before
	// faultSince: the API was away, or the node was in maintenance. The
	// check's `for` does not count from here.
	// +optional
	FaultStartTime *metav1.Time `json:"faultStartTime,omitempty"`

	// group is the place of the latest episode of the fault among the faults
	// that began at about the same time. For humans only.
	// +optional
	Group *IncidentGroupRef `json:"group,omitempty"`

	// lastSeenTime is when the check last saw the fault.
	// +optional
	LastSeenTime *metav1.Time `json:"lastSeenTime,omitempty"`

	// resolvedTime is when verification last passed.
	// +optional
	ResolvedTime *metav1.Time `json:"resolvedTime,omitempty"`

	// reopenCount counts how often in a row the fault came back soon after a
	// verified fix. It resets when a fix holds. When it reaches the limit, the
	// incident is Undiagnosed with reason Reopened.
	// +optional
	ReopenCount int32 `json:"reopenCount,omitempty"`

	// history of phase changes, newest last. Older entries are dropped.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=50
	History []HistoryEntry `json:"history,omitempty"`

	// bundle is the evidence bundle of the latest Undiagnosed episode.
	// +optional
	Bundle *EvidenceBundle `json:"bundle,omitempty"`

	// notification tracks the notices of the current Undiagnosed episode. It
	// is cleared once the notices that the incident is over are delivered.
	// +optional
	Notification *NotificationStatus `json:"notification,omitempty"`

	// conditions represent the current state of the Incident.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Severity",type=string,JSONPath=`.status.severity`
// +kubebuilder:printcolumn:name="Domain",type=string,JSONPath=`.spec.domain`
// +kubebuilder:printcolumn:name="Check",type=string,JSONPath=`.spec.checkRef`
// +kubebuilder:printcolumn:name="Kind",type=string,JSONPath=`.spec.target.kind`
// +kubebuilder:printcolumn:name="Target",type=string,JSONPath=`.spec.target.name`
// +kubebuilder:printcolumn:name="Fault",type=boolean,JSONPath=`.status.faultPresent`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Diagnosis",type=string,JSONPath=`.status.diagnosis.name`
// +kubebuilder:printcolumn:name="Group",type=string,JSONPath=`.status.group.name`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// KuratioIncident is one detected fault: evidence, diagnosis and state history.
type KuratioIncident struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Incident
	// +required
	Spec IncidentSpec `json:"spec"`

	// status defines the observed state of Incident
	// +optional
	Status IncidentStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// KuratioIncidentList contains a list of KuratioIncident
type KuratioIncidentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []KuratioIncident `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &KuratioIncident{}, &KuratioIncidentList{})
		return nil
	})
}
