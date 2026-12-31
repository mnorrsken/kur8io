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

package tenancy

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

const own = "kur8io-workloads"

func policy(namespace, name string, def kur8iov1alpha1.Mode, domains ...kur8iov1alpha1.DomainPolicy) *kur8iov1alpha1.KuratioPolicy {
	return &kur8iov1alpha1.KuratioPolicy{Name: name, Namespace: namespace,
		Spec: kur8iov1alpha1.PolicySpec{DefaultMode: def, Domains: domains}}
}

func TestJoined(t *testing.T) {
	now := metav1.Now()
	deleted := policy("shop", "default", "")
	deleted.DeletionTimestamp = &now
	for name, c := range map[string]struct {
		p    *kur8iov1alpha1.KuratioPolicy
		want bool
	}{
		"a team's":                 {policy("shop", "default", ""), true},
		"a name that starts alike": {policy("openshifters", "default", ""), true},
		"none":                     {nil, false},
		"another name":             {policy("shop", "platform", ""), false},
		"being deleted":            {deleted, false},
		"cluster-scoped":           {policy("", "default", ""), false},
		"Kuratio's own":            {policy(own, "default", ""), false},
		"default":                  {policy("default", "default", ""), false},
		"kube-system":              {policy("kube-system", "default", ""), false},
		"kube-public":              {policy("kube-public", "default", ""), false},
		"openshift":                {policy("openshift", "default", ""), false},
		"openshift-etcd":           {policy("openshift-etcd", "default", ""), false},
	} {
		if got := Joined(c.p, own); got != c.want {
			t.Errorf("%s: joined %v, want %v", name, got, c.want)
		}
	}
}

// The mode of any domain is never more than either Policy says.
func TestEffectiveIsNeverMore(t *testing.T) {
	const observe, suggest, enforce = kur8iov1alpha1.ModeObserve, kur8iov1alpha1.ModeSuggest, kur8iov1alpha1.ModeEnforce
	modes := []kur8iov1alpha1.Mode{"", observe, suggest, enforce, "unknown"}
	set := func(name string, m kur8iov1alpha1.Mode) []kur8iov1alpha1.DomainPolicy {
		if m == "" {
			return nil
		}
		return []kur8iov1alpha1.DomainPolicy{{Name: kur8iov1alpha1.Domain(name), Mode: m}}
	}
	for _, platformDefault := range modes {
		for _, platformDomain := range modes {
			for _, teamDefault := range modes {
				for _, teamDomain := range modes {
					platform := policy(own, "platform", platformDefault, set("a", platformDomain)...)
					team := policy("shop", "default", teamDefault, set("b", teamDomain)...)
					team.Spec.SoakPeriod = &metav1.Duration{}
					eff := Effective(platform, team)
					for _, d := range []kur8iov1alpha1.Domain{"a", "b", "c"} {
						want := min(rank(decision.SpecMode(platform, d)), rank(decision.SpecMode(team, d)))
						if got := rank(decision.ModeFor(eff, d)); got != want {
							t.Fatalf("platform %q/a=%q, team %q/b=%q: domain %s has rank %d, want %d",
								platformDefault, platformDomain, teamDefault, teamDomain, d, got, want)
						}
					}
				}
			}
		}
	}
}

func TestEffective(t *testing.T) {
	team := policy("shop", "default", kur8iov1alpha1.ModeEnforce)
	team.Spec.AutoApprove = []string{"*"}
	team.Spec.Notification.AlertmanagerURL = "http://team.example.com"
	team.Spec.MaintenanceWindows = []kur8iov1alpha1.MaintenanceWindow{{Name: "team", Schedule: "0 1 * * *", Duration: metav1.Duration{Duration: time.Hour}}}
	team.Spec.RateLimits.MaxActionsPerHour = 5

	if Effective(policy(own, "platform", kur8iov1alpha1.ModeEnforce), nil) != nil {
		t.Error("a namespace without a Policy has one")
	}
	eff := Effective(nil, team)
	if eff.Spec.DefaultMode != kur8iov1alpha1.ModeObserve || eff.Spec.Notification.AlertmanagerURL != "" {
		t.Errorf("without a platform Policy: %+v", eff.Spec)
	}

	platform := policy(own, "platform", kur8iov1alpha1.ModeEnforce)
	platform.Spec.Notification.AlertmanagerURL = "http://platform.example.com"
	platform.Spec.MaintenanceWindows = []kur8iov1alpha1.MaintenanceWindow{{Name: "platform", Schedule: "0 2 * * *", Duration: metav1.Duration{Duration: time.Hour}}}
	platform.Spec.RateLimits.MaxActionsPerHour = 50
	eff = Effective(platform, team)
	if len(eff.Spec.AutoApprove) != 0 {
		t.Error("a team can approve in advance")
	}
	if a := eff.Spec.Notification.AlertmanagerURL; a != "http://platform.example.com" {
		t.Errorf("notices go to %s", a)
	}
	if len(eff.Spec.MaintenanceWindows) != 2 || eff.Spec.RateLimits.MaxActionsPerHour != 5 || eff.Spec.Paused {
		t.Errorf("effective: %+v", eff.Spec)
	}
	if PlatformActionsPerHour(platform) != 50 || PlatformActionsPerHour(nil) != DefaultPlatformActionsPerHour {
		t.Error("the platform's limit")
	}
	platform.Annotations = map[string]string{kur8iov1alpha1.PauseAnnotation: "true"}
	if !Effective(platform, team).Spec.Paused {
		t.Error("the platform's pause does not count")
	}
	if len(team.Spec.AutoApprove) != 1 {
		t.Error("the team's Policy was changed")
	}
}
