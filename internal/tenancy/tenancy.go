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

// Package tenancy says what counts in a team's namespace in Kuratio
// Workloads: which namespaces can join, and what the platform's Policy and the
// team's give together. The controller and the UI both use it, so they cannot
// disagree. It is pure and reads nothing.
package tenancy

import (
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
)

// DefaultPlatformActionsPerHour caps the remediations of all namespaces
// together when the platform's Policy does not say.
const DefaultPlatformActionsPerHour = 30

// Protected reports whether a namespace can never join: those of Kubernetes
// and OpenShift, and Kuratio's own. The infrastructure is for Kuratio for the
// cluster, with its own safety rules.
func Protected(namespace, own string) bool {
	switch namespace {
	case "", own, metav1.NamespaceDefault, "openshift":
		return true
	}
	return strings.HasPrefix(namespace, "kube-") || strings.HasPrefix(namespace, "openshift-")
}

// Joined reports whether p turns Kuratio on in its namespace.
func Joined(p *kur8iov1alpha1.KuratioPolicy, own string) bool {
	return p != nil && p.Name == workloadsv1alpha1.TeamPolicyName && p.DeletionTimestamp.IsZero() &&
		!Protected(p.Namespace, own)
}

// Effective is the Policy that counts in a team's namespace: the team's, but
// never more than the platform's allows. The lower mode counts for each
// domain, and a pause or a maintenance window of either one. Without a
// platform Policy every domain is in observe mode. It is nil without a team
// Policy.
//
// The domains of both Policies are listed one by one, so the soak in the
// team's status is counted for each of them, and only while the platform lets
// it run.
func Effective(platform, team *kur8iov1alpha1.KuratioPolicy) *kur8iov1alpha1.KuratioPolicy {
	if team == nil {
		return nil
	}
	out := team.DeepCopy()
	s := &out.Spec
	// Only the platform says these. The CRD has no such fields for a team; an
	// object that has them all the same does not count.
	s.AutoApprove, s.Plugins, s.InfraNamespaces = nil, nil, nil
	s.Exclusions, s.VolumeExpansion = kur8iov1alpha1.Exclusions{}, kur8iov1alpha1.VolumeExpansion{}
	s.Notification = kur8iov1alpha1.Notification{}
	out.Status.Plugins, out.Status.Maintenance = nil, nil
	if platform == nil {
		s.DefaultMode, s.Domains = kur8iov1alpha1.ModeObserve, nil
		return out
	}

	s.DefaultMode = lower(team.Spec.DefaultMode, platform.Spec.DefaultMode)
	s.Domains = nil
	for _, d := range slices.Concat(team.Spec.Domains, platform.Spec.Domains) {
		if !slices.ContainsFunc(s.Domains, func(x kur8iov1alpha1.DomainPolicy) bool { return x.Name == d.Name }) {
			s.Domains = append(s.Domains, kur8iov1alpha1.DomainPolicy{Name: d.Name,
				Mode: lower(mode(team, d.Name), mode(platform, d.Name))})
		}
	}
	s.Paused = Paused(platform) || Paused(team)
	s.MaintenanceWindows = slices.Concat(team.Spec.MaintenanceWindows, platform.Spec.MaintenanceWindows)
	s.Notification = platform.Spec.Notification
	return out
}

// Paused reports whether a Policy stops all repairs.
func Paused(p *kur8iov1alpha1.KuratioPolicy) bool {
	return p != nil && (p.Spec.Paused || p.Annotations[kur8iov1alpha1.PauseAnnotation] == "true")
}

// PlatformActionsPerHour is how many remediations may start per hour in all
// namespaces together.
func PlatformActionsPerHour(platform *kur8iov1alpha1.KuratioPolicy) int {
	if platform == nil || platform.Spec.RateLimits.MaxActionsPerHour <= 0 {
		return DefaultPlatformActionsPerHour
	}
	return int(platform.Spec.RateLimits.MaxActionsPerHour)
}

func mode(p *kur8iov1alpha1.KuratioPolicy, d kur8iov1alpha1.Domain) kur8iov1alpha1.Mode {
	for _, x := range p.Spec.Domains {
		if x.Name == d {
			return x.Mode
		}
	}
	return p.Spec.DefaultMode
}

// lower is the mode that may do less. An empty or unknown one is observe.
func lower(a, b kur8iov1alpha1.Mode) kur8iov1alpha1.Mode {
	return [...]kur8iov1alpha1.Mode{kur8iov1alpha1.ModeObserve, kur8iov1alpha1.ModeSuggest,
		kur8iov1alpha1.ModeEnforce}[min(rank(a), rank(b))]
}

func rank(m kur8iov1alpha1.Mode) int {
	switch m {
	case kur8iov1alpha1.ModeEnforce:
		return 2
	case kur8iov1alpha1.ModeSuggest:
		return 1
	}
	return 0
}
