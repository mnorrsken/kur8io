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
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

const (
	// NodeCheckReportInterval is how often a node agent writes its report
	// when nothing changed.
	NodeCheckReportInterval = 5 * time.Minute

	// NodeCheckReportMaxAge is the age at which a report says nothing about
	// the node any more: its agent missed several writes.
	NodeCheckReportMaxAge = 15 * time.Minute

	// MaxNodeCheckResults is how many checks one report can hold.
	MaxNodeCheckResults = 500
)

// NodeCheckResult is what one check last saw on the node.
type NodeCheckResult struct {
	// name of the Check.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// result of the last run: Fault if any target on the node has the fault,
	// also before the check's `for` has passed; Error if the run could not
	// tell.
	// +required
	Result CheckResult `json:"result"`

	// lastTransitionTime is when the result last changed.
	// +required
	LastTransitionTime metav1.Time `json:"lastTransitionTime"`

	// message is why the run, or one of its targets, had no answer. It can
	// be a few minutes old.
	// +optional
	// +kubebuilder:validation:MaxLength=256
	Message string `json:"message,omitempty"`
}

// NodeCheckReportStatus is what the node agent reports.
type NodeCheckReportStatus struct {
	// reportTime is when the agent wrote the report. It does so when a result
	// changes, and else every 5 minutes. A report older than 15 minutes says
	// nothing about the node now.
	// +optional
	ReportTime *metav1.Time `json:"reportTime,omitempty"`

	// checkCount is how many checks have a result on the node.
	// +optional
	CheckCount int32 `json:"checkCount"`

	// faultCount is how many of them see a fault.
	// +optional
	FaultCount int32 `json:"faultCount"`

	// errorCount is how many of them have no answer.
	// +optional
	ErrorCount int32 `json:"errorCount"`

	// checks that run on the node, by name. One that does not run there, or
	// has not run yet, is not listed.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=500
	Checks []NodeCheckResult `json:"checks,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Checks",type=integer,JSONPath=`.status.checkCount`
// +kubebuilder:printcolumn:name="Faults",type=integer,JSONPath=`.status.faultCount`
// +kubebuilder:printcolumn:name="Errors",type=integer,JSONPath=`.status.errorCount`
// +kubebuilder:printcolumn:name="Reported",type=date,JSONPath=`.status.reportTime`

// KuratioNodeCheckReport says what the checks that a node agent runs last saw on its
// node. It has the name of the node and is deleted with it. It is a record
// for humans: Kuratio decides nothing by it, that is what Incidents are for.
type KuratioNodeCheckReport struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// status is the report. There is no spec: nobody asks for a report.
	// +optional
	Status NodeCheckReportStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// KuratioNodeCheckReportList contains a list of KuratioNodeCheckReport
type KuratioNodeCheckReportList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []KuratioNodeCheckReport `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &KuratioNodeCheckReport{}, &KuratioNodeCheckReportList{})
		return nil
	})
}
