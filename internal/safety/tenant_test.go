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

package safety

import (
	"slices"
	"strings"
	"testing"
	"time"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

func TestCheckTenant(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	restart := []StepTarget{{Action: kur8iov1alpha1.ActionRestartPod}}
	ok := func() Input {
		return Input{Now: now, Target: kur8iov1alpha1.Target{Kind: "Pod", Namespace: "shop", Name: "web"}, Steps: restart,
			Tenant: &Tenant{Namespace: "shop", CanRepair: true, PlatformLimit: 2, PlatformStarts: []time.Time{now.Add(-time.Minute)}}}
	}
	for name, c := range map[string]struct {
		mut     func(*Input)
		reason  Reason
		outcome Outcome
		retry   time.Time
	}{
		"all is well":             {func(*Input) {}, "", Proceed, time.Time{}},
		"Kuratio for the cluster": {func(in *Input) { in.Tenant, in.Target.Namespace = nil, "kube-system" }, "", Proceed, time.Time{}},
		"another namespace":       {func(in *Input) { in.Target.Namespace = "bank" }, ReasonOtherNamespace, Refuse, time.Time{}},
		"no namespace":            {func(in *Input) { in.Target.Namespace, in.Tenant.Namespace = "", "" }, ReasonOtherNamespace, Refuse, time.Time{}},
		"another action": {func(in *Input) { in.Steps = []StepTarget{{Action: kur8iov1alpha1.ActionRolloutRestart}} },
			ReasonOtherNamespace, Refuse, time.Time{}},
		"no RoleBinding":      {func(in *Input) { in.Tenant.CanRepair = false }, ReasonNoRight, Wait, time.Time{}},
		"another one running": {func(in *Input) { in.Tenant.Active = "r" }, ReasonNamespaceBusy, Wait, time.Time{}},
		"the platform's limit": {func(in *Input) {
			in.Tenant.PlatformStarts = []time.Time{now.Add(-time.Minute), now.Add(-50 * time.Minute)}
		}, ReasonPlatformLimit, Wait, now.Add(10 * time.Minute)},
		"starts over an hour ago": {func(in *Input) {
			in.Tenant.PlatformStarts = []time.Time{now.Add(-time.Hour), now.Add(-2 * time.Hour)}
		}, "", Proceed, time.Time{}},
	} {
		in := ok()
		c.mut(&in)
		v := combine(checkTenant(in))
		if v.Outcome != c.outcome || !v.RetryAt.Equal(c.retry) {
			t.Errorf("%s: %+v", name, v)
		}
		if c.reason != "" && !slices.ContainsFunc(v.Findings, func(f Finding) bool { return f.Reason == c.reason }) {
			t.Errorf("%s: no %s in %+v", name, c.reason, v.Findings)
		}
		for _, f := range v.Findings {
			if f.Reason == ReasonPlatformLimit && strings.ContainsAny(f.Message, "0123456789") {
				t.Errorf("%s tells about other namespaces: %s", name, f.Message)
			}
		}
	}
}
