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

// GroupedIncident is one incident of a group, as it was in this group. The
// Incident itself may since have seen another fault.
type GroupedIncident struct {
	// name of the Incident.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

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

	// nodeName is the node the fault was on, when it was on one node.
	// +optional
	// +kubebuilder:validation:MaxLength=253
	NodeName string `json:"nodeName,omitempty"`

	// severity is the worst the incident had in this group.
	// +optional
	Severity Severity `json:"severity,omitempty"`

	// startTime is when the fault was first seen.
	// +required
	StartTime metav1.Time `json:"startTime"`

	// endTime is when the fault was seen to be gone. Empty while it lasts.
	// +optional
	EndTime *metav1.Time `json:"endTime,omitempty"`
}

// IncidentGroupStatus is what Kuratio knows about the group.
type IncidentGroupStatus struct {
	// startTime is when the first fault of the group was seen.
	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`

	// lastStartTime is when the latest fault of the group was first seen.
	// +optional
	LastStartTime *metav1.Time `json:"lastStartTime,omitempty"`

	// endTime is when the last fault of the group was gone. Empty while one
	// lasts.
	// +optional
	EndTime *metav1.Time `json:"endTime,omitempty"`

	// severity is the worst of the incidents.
	// +optional
	Severity Severity `json:"severity,omitempty"`

	// incidentCount is how many incidents the group has. It is higher than
	// the length of incidents when there are more than that list can hold.
	// +optional
	IncidentCount int32 `json:"incidentCount,omitempty"`

	// incidents of the group, the one seen first at the top: at most 100.
	// Seen first does not mean that it is the cause.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=100
	Incidents []GroupedIncident `json:"incidents,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Severity",type=string,JSONPath=`.status.severity`
// +kubebuilder:printcolumn:name="Incidents",type=integer,JSONPath=`.status.incidentCount`
// +kubebuilder:printcolumn:name="First seen",type=string,JSONPath=`.status.incidents[0].checkRef`
// +kubebuilder:printcolumn:name="Target",type=string,JSONPath=`.status.incidents[0].target.name`
// +kubebuilder:printcolumn:name="Start",type=string,JSONPath=`.status.startTime`
// +kubebuilder:printcolumn:name="End",type=string,JSONPath=`.status.endTime`

// KuratioIncidentGroup lists incidents whose faults began at about the same time,
// so they may have one cause. It is a record for humans, written by the
// controller: nothing Kuratio does depends on it.
type KuratioIncidentGroup struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// status is the group. There is no spec: nobody asks for a group.
	// +optional
	Status IncidentGroupStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// KuratioIncidentGroupList contains a list of KuratioIncidentGroup
type KuratioIncidentGroupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []KuratioIncidentGroup `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &KuratioIncidentGroup{}, &KuratioIncidentGroupList{})
		return nil
	})
}
