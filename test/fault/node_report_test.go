//go:build fault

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

package fault

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// TestNodeCheckReport: each agent reports what the checks last saw on its
// node, and the check has the result over all nodes. The check of the test
// breaks nothing: it only says that there is a fault, on one worker.
func TestNodeCheckReport(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	const name = "test-node-report"
	worker := env.Cluster + "-worker"
	defer dump(t)

	var nodes corev1.NodeList
	if err := env.Client.List(ctx, &nodes); err != nil {
		t.Fatal(err)
	}
	report := func(node string) (*kur8iov1alpha1.KuratioNodeCheckReport, error) {
		var r kur8iov1alpha1.KuratioNodeCheckReport
		return &r, env.Client.Get(ctx, client.ObjectKey{Name: node}, &r)
	}
	eventually(t, "a report of every node", 3*time.Minute, func() (bool, string) {
		for _, n := range nodes.Items {
			r, err := report(n.Name)
			if err != nil {
				return false, err.Error()
			}
			if o := r.OwnerReferences; len(o) != 1 || o[0].UID != n.UID {
				t.Fatalf("the report of %s has the owners %+v", n.Name, o)
			}
			if !slices.ContainsFunc(r.Status.Checks, func(c kur8iov1alpha1.NodeCheckResult) bool { return c.Name == kubeletCheck }) {
				return false, n.Name + " has no result of " + kubeletCheck
			}
			t.Logf("%s: %d checks, %d faults, %d errors", n.Name, r.Status.CheckCount, r.Status.FaultCount, r.Status.ErrorCount)
		}
		return true, "all"
	})

	chk := &kur8iov1alpha1.KuratioCheck{Name: name, Spec: kur8iov1alpha1.CheckSpec{
		Domain: "test", Interval: metav1.Duration{Duration: 10 * time.Second}, For: metav1.Duration{Duration: time.Hour},
		Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceNode, Node: &kur8iov1alpha1.NodeSource{
			Probe:        kur8iov1alpha1.ProbeKubeletHealthz,
			NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelHostname: worker}}}},
		FaultWhen: "true",
	}}
	if err := env.Client.Create(ctx, chk); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, chk) })

	expect := func(want kur8iov1alpha1.CheckResult) {
		t.Helper()
		began := time.Now()
		eventually(t, fmt.Sprintf("%q in the report and the check", want), 3*time.Minute, func() (bool, string) {
			var here kur8iov1alpha1.CheckResult
			for _, n := range nodes.Items {
				r, err := report(n.Name)
				if err != nil {
					return false, err.Error()
				}
				for _, c := range r.Status.Checks {
					if c.Name != name {
						continue
					}
					if n.Name != worker {
						t.Fatalf("%s reports a check that does not run there", n.Name)
					}
					here = c.Result
				}
			}
			var c kur8iov1alpha1.KuratioCheck
			if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &c); client.IgnoreNotFound(err) != nil {
				return false, err.Error()
			}
			return here == want && c.Status.LastResult == want, fmt.Sprintf("report %q, check %q", here, c.Status.LastResult)
		})
		t.Logf("%q after %s", want, time.Since(began).Round(time.Second))
	}
	expect(kur8iov1alpha1.CheckFault)
	changeCheck(t, name, func(s *kur8iov1alpha1.CheckSpec) { s.FaultWhen = "false" })
	expect(kur8iov1alpha1.CheckPass)
	changeCheck(t, name, func(s *kur8iov1alpha1.CheckSpec) { s.FaultWhen = "result.nope" })
	expect(kur8iov1alpha1.CheckError)

	// Runs without a change are not written.
	before, err := report(worker)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
	after, err := report(worker)
	if err != nil {
		t.Fatal(err)
	}
	if after.ResourceVersion != before.ResourceVersion && after.Status.ReportTime.Sub(before.Status.ReportTime.Time) < 4*time.Minute {
		t.Errorf("written again without a change: %+v, then %+v", before.Status, after.Status)
	}
}
