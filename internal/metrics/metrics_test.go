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

package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const domain = "node"

func incident(name string, phase kur8iov1alpha1.IncidentPhase) *kur8iov1alpha1.KuratioIncident {
	return &kur8iov1alpha1.KuratioIncident{
		Name:   name,
		Spec:   kur8iov1alpha1.IncidentSpec{Domain: domain},
		Status: kur8iov1alpha1.IncidentStatus{Phase: phase},
	}
}

func remediation(name string, phase kur8iov1alpha1.RemediationPhase, reason string) *kur8iov1alpha1.KuratioRemediation {
	r := &kur8iov1alpha1.KuratioRemediation{
		Name:   name,
		Status: kur8iov1alpha1.RemediationStatus{Phase: phase},
	}
	if reason != "" {
		r.Status.Conditions = []metav1.Condition{{Type: kur8iov1alpha1.ConditionProgressing,
			Status: metav1.ConditionFalse, Reason: reason}}
	}
	return r
}

func invalidConds() []metav1.Condition {
	return []metav1.Condition{{Type: kur8iov1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: "Invalid"}}
}

func newState(t *testing.T, leader bool, objs ...client.Object) *State {
	t.Helper()
	s := runtime.NewScheme()
	if err := kur8iov1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
	return &State{Reader: c, Leader: func() bool { return leader }}
}

func TestState(t *testing.T) {
	rb := &kur8iov1alpha1.KuratioRunbook{
		Name: "restart-kubelet",
		Status: kur8iov1alpha1.RunbookStatus{
			Breakers:   []kur8iov1alpha1.Breaker{{Target: "Node//a", Open: true}, {Target: "Node//b"}},
			Conditions: invalidConds(),
		},
	}
	policy := &kur8iov1alpha1.KuratioPolicy{
		Name: kur8iov1alpha1.PolicyName,
		Spec: kur8iov1alpha1.PolicySpec{Paused: true},
	}
	objs := []client.Object{
		incident("a", kur8iov1alpha1.IncidentDiagnosed),
		incident("b", kur8iov1alpha1.IncidentDiagnosed),
		incident("c", kur8iov1alpha1.IncidentUndiagnosed),
		remediation("r1", kur8iov1alpha1.RemediationPending, "Cooldown"),
		remediation("r2", kur8iov1alpha1.RemediationRunning, ""),
		remediation("r3", kur8iov1alpha1.RemediationSucceeded, "Succeeded"),
		rb, policy,
	}
	want := `
# HELP kur8io_circuit_breakers_open Open circuit breakers, by runbook.
# TYPE kur8io_circuit_breakers_open gauge
kur8io_circuit_breakers_open{runbook="restart-kubelet"} 1
# HELP kur8io_incidents Incidents by domain and phase.
# TYPE kur8io_incidents gauge
kur8io_incidents{domain="node",phase="Diagnosed"} 2
kur8io_incidents{domain="node",phase="Undiagnosed"} 1
# HELP kur8io_invalid_objects Checks, Runbooks and Policies whose Ready condition is False.
# TYPE kur8io_invalid_objects gauge
kur8io_invalid_objects{kind="Check"} 0
kur8io_invalid_objects{kind="Policy"} 0
kur8io_invalid_objects{kind="Runbook"} 1
# HELP kur8io_paused 1 when the cluster Policy pauses all actions.
# TYPE kur8io_paused gauge
kur8io_paused 1
# HELP kur8io_remediations_active Remediations not yet in a final phase, by phase.
# TYPE kur8io_remediations_active gauge
kur8io_remediations_active{phase="Pending"} 1
kur8io_remediations_active{phase="Running"} 1
# HELP kur8io_remediations_blocked Remediations not yet in a final phase that are waiting, by the reason of their Progressing condition.
# TYPE kur8io_remediations_blocked gauge
kur8io_remediations_blocked{reason="Cooldown"} 1
`
	if err := testutil.CollectAndCompare(newState(t, true, objs...), strings.NewReader(want)); err != nil {
		t.Fatal(err)
	}
}

func TestStateOnlyOnLeader(t *testing.T) {
	if n := testutil.CollectAndCount(newState(t, false, incident("a", kur8iov1alpha1.IncidentDetected))); n != 0 {
		t.Fatalf("a follower reported %d metrics", n)
	}
}
