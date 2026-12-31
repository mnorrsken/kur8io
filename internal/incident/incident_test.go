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

package incident

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	checkName = "kubelet-healthz"
	worker1   = "worker-1"
	worker2   = "worker-2"
)

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func target(name string) kur8iov1alpha1.Target {
	return kur8iov1alpha1.Target{Kind: "Node", Name: name}
}

func TestFingerprint(t *testing.T) {
	a := Fingerprint(checkName, target(worker1))
	if a != Fingerprint(checkName, target(worker1)) {
		t.Fatal("fingerprint is not stable")
	}
	if len(a) != 16 {
		t.Fatalf("fingerprint %q is %d characters, want 16", a, len(a))
	}
	others := []string{
		Fingerprint(checkName, target("worker-2")),
		Fingerprint("other-check", target(worker1)),
		Fingerprint(checkName, kur8iov1alpha1.Target{Kind: "Pod", Name: worker1}),
		// Fields are separated, so moving text between them changes the hash.
		Fingerprint(checkName, kur8iov1alpha1.Target{Kind: "Node", Namespace: "worker", Name: "-1"}),
	}
	for _, o := range others {
		if o == a {
			t.Fatalf("different input gave the same fingerprint %s", a)
		}
	}
}

func TestName(t *testing.T) {
	fp := Fingerprint("c", target("n"))
	if got := Name(checkName, fp); got != "kubelet-healthz-"+fp {
		t.Fatalf("Name = %q", got)
	}
	long := strings.Repeat("a", 253)
	if got := Name(long, fp); len(got) != 253 || !strings.HasSuffix(got, "-"+fp) {
		t.Fatalf("Name of a long check is %d characters: %q", len(got), got)
	}
}

func TestSetPhase(t *testing.T) {
	var st kur8iov1alpha1.IncidentStatus
	if !SetPhase(&st, t0, kur8iov1alpha1.IncidentDetected, "x") {
		t.Fatal("first SetPhase reported no change")
	}
	if SetPhase(&st, t0, kur8iov1alpha1.IncidentDetected, "again") {
		t.Fatal("same phase reported a change")
	}
	for i := range 60 {
		phase := kur8iov1alpha1.IncidentResolved
		if i%2 == 0 {
			phase = kur8iov1alpha1.IncidentDetected
		}
		SetPhase(&st, t0.Add(time.Duration(i)*time.Minute), phase, "")
	}
	if len(st.History) != maxHistory {
		t.Fatalf("history has %d entries, want %d", len(st.History), maxHistory)
	}
	if last := st.History[len(st.History)-1]; !last.Time.Time.Equal(t0.Add(59 * time.Minute)) {
		t.Fatalf("newest entry is %s, want the last one added", last.Time)
	}
}

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := kur8iov1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&kur8iov1alpha1.KuratioIncident{}).
		WithObjects(objs...).Build()
}

func check() *kur8iov1alpha1.KuratioCheck {
	return &kur8iov1alpha1.KuratioCheck{
		Name: checkName,
		Spec: kur8iov1alpha1.CheckSpec{Domain: "node"},
	}
}

func get(t *testing.T, c client.Client, node string) *kur8iov1alpha1.KuratioIncident {
	t.Helper()
	var inc kur8iov1alpha1.KuratioIncident
	key := client.ObjectKey{Name: Name(checkName, Fingerprint(checkName, target(node)))}
	if err := c.Get(context.Background(), key, &inc); err != nil {
		return nil
	}
	return &inc
}

func TestApply(t *testing.T) {
	ctx := context.Background()
	c := newClient(t)
	chk := check()
	evidence := []kur8iov1alpha1.EvidenceEntry{{Name: "error", Value: "connection refused"}}

	// A fault creates an incident; a healthy target creates nothing.
	err := Apply(ctx, c, t0, chk, []Observation{
		{Target: target(worker1), NodeName: worker1, Fault: true, Evidence: evidence},
		{Target: target("worker-2"), NodeName: "worker-2"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	inc := get(t, c, worker1)
	if inc == nil {
		t.Fatal("no incident for the faulty target")
	}
	if inc.Spec.CheckRef != checkName || inc.Spec.NodeName != worker1 || inc.Spec.Domain != "node" {
		t.Fatalf("spec = %+v", inc.Spec)
	}
	if inc.Labels[LabelCheck] != checkName || inc.Labels[LabelFingerprint] != inc.Spec.Fingerprint {
		t.Fatalf("labels = %v", inc.Labels)
	}
	st := inc.Status
	if !st.FaultPresent || st.Phase != kur8iov1alpha1.IncidentDetected || len(st.History) != 1 ||
		st.Evidence[0].Value != "connection refused" || !st.FirstSeenTime.Time.Equal(t0) {
		t.Fatalf("status = %+v", st)
	}
	if get(t, c, "worker-2") != nil {
		t.Fatal("incident created for a healthy target")
	}

	// Still faulty a minute later: same incident, first seen unchanged.
	t1 := t0.Add(time.Minute)
	if err := Apply(ctx, c, t1, chk, []Observation{{Target: target(worker1), Fault: true}}, true); err != nil {
		t.Fatal(err)
	}
	inc = get(t, c, worker1)
	if !inc.Status.FirstSeenTime.Time.Equal(t0) || !inc.Status.LastSeenTime.Time.Equal(t1) ||
		!inc.Status.FaultSince.Time.Equal(t0) {
		t.Fatalf("times: first %s last %s since %s", inc.Status.FirstSeenTime, inc.Status.LastSeenTime, inc.Status.FaultSince)
	}

	// An evaluation error leaves the incident alone, even in a complete run.
	t2 := t0.Add(2 * time.Minute)
	if err := Apply(ctx, c, t2, chk, []Observation{{Target: target(worker1), Err: errors.New("boom")}}, true); err != nil {
		t.Fatal(err)
	}
	if inc = get(t, c, worker1); !inc.Status.FaultPresent || !inc.Status.LastCheckedTime.Time.Equal(t1) {
		t.Fatalf("error changed the incident: %+v", inc.Status)
	}

	// The fault is gone: marked not present, phase left to the reconciler.
	t3 := t0.Add(3 * time.Minute)
	if err := Apply(ctx, c, t3, chk, []Observation{{Target: target(worker1)}}, true); err != nil {
		t.Fatal(err)
	}
	inc = get(t, c, worker1)
	if inc.Status.FaultPresent || !inc.Status.LastCheckedTime.Time.Equal(t3) || inc.Status.Phase != kur8iov1alpha1.IncidentDetected ||
		inc.Status.FaultSince != nil {
		t.Fatalf("status after the fault cleared = %+v", inc.Status)
	}

	// The fault comes back: a new run starts, first seen stays.
	t4 := t0.Add(4 * time.Minute)
	if err := Apply(ctx, c, t4, chk, []Observation{{Target: target(worker1), Fault: true}}, true); err != nil {
		t.Fatal(err)
	}
	inc = get(t, c, worker1)
	if !inc.Status.FaultSince.Time.Equal(t4) || !inc.Status.FirstSeenTime.Time.Equal(t0) {
		t.Fatalf("after the fault came back: since %s first %s", inc.Status.FaultSince, inc.Status.FirstSeenTime)
	}
}

// The severity on an incident is that of the check when it last saw the fault.
func TestApplySeverity(t *testing.T) {
	ctx := context.Background()
	c := newClient(t)
	steps := []struct {
		name     string
		severity kur8iov1alpha1.Severity
		fault    bool
		want     kur8iov1alpha1.Severity
	}{
		{"a check from before the field", "", true, kur8iov1alpha1.SeverityWarning},
		{"changed while the fault is there", kur8iov1alpha1.SeverityCritical, true, kur8iov1alpha1.SeverityCritical},
		// The resolved notice must match the alert that was sent.
		{"changed when the fault is gone", kur8iov1alpha1.SeverityInfo, false, kur8iov1alpha1.SeverityCritical},
		{"the fault is back", kur8iov1alpha1.SeverityInfo, true, kur8iov1alpha1.SeverityInfo},
	}
	for i, s := range steps {
		chk := check()
		chk.Spec.Severity = s.severity
		obs := []Observation{{Target: target(worker1), NodeName: worker1, Fault: s.fault}}
		if err := Apply(ctx, c, t0.Add(time.Duration(i)*time.Minute), chk, obs, true); err != nil {
			t.Fatal(err)
		}
		if got := get(t, c, worker1).Status.Severity; got != s.want {
			t.Errorf("%s: severity = %q, want %q", s.name, got, s.want)
		}
	}
}

func TestApplyTargetGone(t *testing.T) {
	ctx := context.Background()
	c := newClient(t)
	chk := check()
	if err := Apply(ctx, c, t0, chk, []Observation{{Target: target(worker1), Fault: true}}, true); err != nil {
		t.Fatal(err)
	}

	// A partial run does not mark missing targets.
	if err := Apply(ctx, c, t0.Add(time.Minute), chk, nil, false); err != nil {
		t.Fatal(err)
	}
	if !get(t, c, worker1).Status.FaultPresent {
		t.Fatal("partial run marked a missing target as healthy")
	}

	// A complete run without the target marks it not present.
	if err := Apply(ctx, c, t0.Add(2*time.Minute), chk, nil, true); err != nil {
		t.Fatal(err)
	}
	if get(t, c, worker1).Status.FaultPresent {
		t.Fatal("complete run left a deleted target's fault present")
	}
}

func TestApplySkipsResolvedHealthy(t *testing.T) {
	ctx := context.Background()
	inc := &kur8iov1alpha1.KuratioIncident{
		Name:   Name(checkName, Fingerprint(checkName, target(worker1))),
		Labels: map[string]string{LabelCheck: checkName},
		Spec:   kur8iov1alpha1.IncidentSpec{Fingerprint: Fingerprint(checkName, target(worker1))},
		Status: kur8iov1alpha1.IncidentStatus{
			Phase:           kur8iov1alpha1.IncidentResolved,
			LastCheckedTime: &metav1.Time{Time: t0},
		},
	}
	c := newClient(t, inc)
	if err := Apply(ctx, c, t0.Add(time.Hour), check(), []Observation{{Target: target(worker1)}}, true); err != nil {
		t.Fatal(err)
	}
	if got := get(t, c, worker1); !got.Status.LastCheckedTime.Time.Equal(t0) {
		t.Fatal("a healthy, resolved incident was written to")
	}
}

func TestApplyMaintenance(t *testing.T) {
	ctx := context.Background()
	pol := &kur8iov1alpha1.KuratioPolicy{Name: kur8iov1alpha1.PolicyName, Status: kur8iov1alpha1.PolicyStatus{
		Maintenance: []kur8iov1alpha1.NodeMaintenance{{Node: worker1, Reason: kur8iov1alpha1.MaintenanceCordoned}}}}
	fp := Fingerprint(checkName, target(worker1))
	resolved := &kur8iov1alpha1.KuratioIncident{
		Name:   Name(checkName, fp),
		Labels: map[string]string{LabelCheck: checkName},
		Spec:   kur8iov1alpha1.IncidentSpec{Fingerprint: fp, NodeName: worker1},
		Status: kur8iov1alpha1.IncidentStatus{Phase: kur8iov1alpha1.IncidentResolved},
	}
	fault := func(node string) Observation { return Observation{Target: target(node), NodeName: node, Fault: true} }

	// A node in maintenance gets no incident; another node does.
	c := newClient(t, pol)
	if err := Apply(ctx, c, t0, check(), []Observation{fault(worker1), fault("worker-2")}, false); err != nil {
		t.Fatal(err)
	}
	if get(t, c, worker1) != nil {
		t.Fatal("incident opened on a node in maintenance")
	}
	if get(t, c, "worker-2") == nil {
		t.Fatal("no incident on the node not in maintenance")
	}

	// Nor is a resolved one reopened.
	c = newClient(t, pol, resolved.DeepCopy())
	if err := Apply(ctx, c, t0, check(), []Observation{fault(worker1)}, false); err != nil {
		t.Fatal(err)
	}
	if inc := get(t, c, worker1); inc.Status.FaultPresent {
		t.Fatal("resolved incident reopened on a node in maintenance")
	}

	// An incident whose fault is present stays up to date.
	open := resolved.DeepCopy()
	open.Status = kur8iov1alpha1.IncidentStatus{Phase: kur8iov1alpha1.IncidentDetected, FaultPresent: true}
	c = newClient(t, pol, open)
	if err := Apply(ctx, c, t0, check(), []Observation{fault(worker1)}, false); err != nil {
		t.Fatal(err)
	}
	if inc := get(t, c, worker1); inc.Status.LastSeenTime == nil || !inc.Status.LastSeenTime.Time.Equal(t0) {
		t.Fatalf("open incident not updated: %+v", inc.Status)
	}
}

// TestApplyOnNode: a claim seen full on two nodes in turn is an incident
// per node, and each node's run resolves only its own.
func TestApplyOnNode(t *testing.T) {
	ctx := context.Background()
	c := newClient(t)
	chk := check()
	pvc := kur8iov1alpha1.Target{Kind: "PersistentVolumeClaim", Namespace: "app", Name: "data"}
	list := func() []kur8iov1alpha1.KuratioIncident {
		t.Helper()
		var l kur8iov1alpha1.KuratioIncidentList
		if err := c.List(ctx, &l); err != nil {
			t.Fatal(err)
		}
		return l.Items
	}
	for _, node := range []string{worker1, worker2} {
		if err := ApplyOnNode(ctx, c, t0, chk, []Observation{{Target: pvc, NodeName: node, Fault: true}}, node,
			true); err != nil {
			t.Fatal(err)
		}
	}
	if l := list(); len(l) != 2 || l[0].Name == l[1].Name || l[0].Spec.Target != pvc {
		t.Fatalf("incidents %+v; want one per node", l)
	}
	// worker-1 no longer has the claim: its run resolves its incident only.
	if err := ApplyOnNode(ctx, c, t0.Add(time.Minute), chk, nil, worker1, true); err != nil {
		t.Fatal(err)
	}
	for _, inc := range list() {
		if inc.Status.FaultPresent != (inc.Spec.NodeName == worker2) {
			t.Errorf("incident on %s: fault present %v", inc.Spec.NodeName, inc.Status.FaultPresent)
		}
	}
	// The node as target keeps Apply's fingerprint.
	if err := ApplyOnNode(ctx, c, t0, chk, []Observation{{Target: target(worker1), NodeName: worker1, Fault: true}},
		worker1, false); err != nil {
		t.Fatal(err)
	}
	if inc := get(t, c, worker1); inc == nil || inc.Spec.Fingerprint != Fingerprint(checkName, target(worker1)) {
		t.Fatalf("node incident %+v", inc)
	}
}

// TestApplySince: the agent knows since when it sees a fault that it could
// not write before. The check's for still counts from the write.
func TestApplySince(t *testing.T) {
	ctx := context.Background()
	c := newClient(t)
	run := func(at time.Time, fault bool, since time.Time) *kur8iov1alpha1.IncidentStatus {
		t.Helper()
		err := Apply(ctx, c, at, check(), []Observation{
			{Target: target(worker1), NodeName: worker1, Fault: fault, Since: since}}, false)
		if err != nil {
			t.Fatal(err)
		}
		return &get(t, c, worker1).Status
	}
	began := t0.Add(-20 * time.Minute)
	if st := run(t0, true, began); !st.FaultSince.Time.Equal(t0) || st.FaultStartTime == nil || !st.FaultStartTime.Time.Equal(began) {
		t.Fatalf("faultSince %v, faultStartTime %v", st.FaultSince, st.FaultStartTime)
	}
	if st := run(t0.Add(time.Minute), false, time.Time{}); st.FaultStartTime != nil {
		t.Fatalf("faultStartTime %v after the fault", st.FaultStartTime)
	}
	// The time one run takes is no delay.
	if st := run(t0.Add(time.Hour), true, t0.Add(time.Hour-time.Second)); st.FaultStartTime != nil {
		t.Fatalf("faultStartTime %v for a fault written at once", st.FaultStartTime)
	}
}
