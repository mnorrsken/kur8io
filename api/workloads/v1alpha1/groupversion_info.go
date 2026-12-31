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

// Package v1alpha1 is the API of Kuratio Workloads, for the teams' own
// workloads: Checks, Runbooks, Incidents, Remediations and Policies in the
// namespaces where things happen.
//
// The types here only make the CRDs. They are a part of the types of Kuratio
// for the cluster, with the same field names, and leave out what makes no
// sense for a team: nodes, plugins, other namespaces. So Kuratio Workloads runs
// the cluster version's reconcilers on the cluster version's Go types;
// AddToScheme registers those under this group. A test proves that every
// object the CRDs accept reads into them without loss.
// +groupName=workloads.kur8io.nlforge.se
package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// GroupVersion is the API group and version of Kuratio Workloads.
var GroupVersion = schema.GroupVersion{Group: "workloads.kur8io.nlforge.se", Version: "v1alpha1"}

// AddToScheme registers the Go types of Kuratio for the cluster under this
// group, with the names of the kinds here. A scheme can have only one of the
// two groups.
func AddToScheme(s *runtime.Scheme) error {
	metav1.AddToGroupVersion(s, GroupVersion)
	for kind, obj := range map[string]runtime.Object{
		"KuratioAppCheck":       &kur8iov1alpha1.KuratioCheck{},
		"KuratioAppRunbook":     &kur8iov1alpha1.KuratioRunbook{},
		"KuratioAppIncident":    &kur8iov1alpha1.KuratioIncident{},
		"KuratioAppRemediation": &kur8iov1alpha1.KuratioRemediation{},
		"KuratioAppPolicy":      &kur8iov1alpha1.KuratioPolicy{},

		"KuratioAppCheckList":       &kur8iov1alpha1.KuratioCheckList{},
		"KuratioAppRunbookList":     &kur8iov1alpha1.KuratioRunbookList{},
		"KuratioAppIncidentList":    &kur8iov1alpha1.KuratioIncidentList{},
		"KuratioAppRemediationList": &kur8iov1alpha1.KuratioRemediationList{},
		"KuratioAppPolicyList":      &kur8iov1alpha1.KuratioPolicyList{},
	} {
		s.AddKnownTypeWithName(GroupVersion.WithKind(kind), obj)
	}
	return nil
}
