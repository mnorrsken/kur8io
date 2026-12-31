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

package workloads

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/clock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/controller"
	"github.com/mnorrsken/kur8io/internal/safety"
)

const (
	checkNotReady = "workload-pod-not-ready"
	platformNS    = "openshift-team"
	shopNS        = "team-shop"
	bankNS        = "team-bank"
	container     = "app"
	image         = "registry.example.com/app:1"
	kindPod       = "Pod"
	enforceArg    = "platform.mode=enforce"
	enforce       = kur8iov1alpha1.ModeEnforce
)

// replicaSet makes a ReplicaSet of which this many pods are ready.
func (w *world) replicaSet(namespace, name string, ready int32) *appsv1.ReplicaSet {
	w.Helper()
	labels := map[string]string{container: name}
	rs := &appsv1.ReplicaSet{Namespace: namespace, Name: name,
		Spec: appsv1.ReplicaSetSpec{Replicas: new(int32(2)), Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{Labels: labels, Spec: containers()}},
		Status: appsv1.ReplicaSetStatus{Replicas: 2, ReadyReplicas: ready}}
	w.status(rs)
	return rs
}

func containers() corev1.PodSpec {
	return corev1.PodSpec{Containers: []corev1.Container{{Name: container, Image: image}}}
}

func pod(namespace, name string, owner *appsv1.ReplicaSet, status corev1.PodStatus) *corev1.Pod {
	p := &corev1.Pod{Namespace: namespace, Name: name, Spec: containers(), Status: status}
	if owner != nil {
		p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: owner.Name, UID: owner.UID, Controller: new(true)}}
	}
	return p
}

func running(ready corev1.ConditionStatus) corev1.PodStatus {
	return corev1.PodStatus{Phase: corev1.PodRunning,
		Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: ready}},
		ContainerStatuses: []corev1.ContainerStatus{{Name: container, Image: image, Ready: ready == corev1.ConditionTrue,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}
}

// hung makes a pod that hangs while its neighbour works.
func (w *world) hung(namespace string) *corev1.Pod {
	w.Helper()
	p := pod(namespace, "hung-"+namespace, w.replicaSet(namespace, "app-"+namespace, 1), running(corev1.ConditionFalse))
	w.status(p)
	return p
}

// allowRepair makes the RoleBinding that docs/workloads.md tells a team to.
func (w *world) allowRepair(namespace string) {
	w.Helper()
	w.create(&rbacv1.RoleBinding{Namespace: namespace, Name: "kur8io-repair",
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: own + "-repair"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: own, Namespace: own}}})
	// The API server's authorizer needs a moment.
	time.Sleep(500 * time.Millisecond)
}

func progressing(r kur8iov1alpha1.KuratioRemediation) string {
	if c := meta.FindStatusCondition(r.Status.Conditions, kur8iov1alpha1.ConditionProgressing); c != nil {
		return c.Reason + ": " + c.Message
	}
	return ""
}

func (w *world) canRepair(namespace string) metav1.ConditionStatus {
	w.Helper()
	var p kur8iov1alpha1.KuratioPolicy
	if err := admin.Get(w.ctx, client.ObjectKey{Namespace: namespace, Name: workloadsv1alpha1.TeamPolicyName}, &p); err != nil {
		w.Fatal(err)
	}
	if c := meta.FindStatusCondition(p.Status.Conditions, workloadsv1alpha1.ConditionCanRepair); c != nil {
		return c.Status
	}
	return "missing"
}

func TestTeams(t *testing.T) {
	w := install(t, "--set", enforceArg)
	shop := w.team(shopNS, enforce)
	w.team(bankNS, enforce)
	w.team("team-out", "")
	w.team(platformNS, enforce)
	pods := map[string]*corev1.Pod{}
	for _, ns := range []string{shopNS, bankNS, "team-out", platformNS} {
		pods[ns] = w.hung(ns)
	}
	w.allowRepair(bankNS)
	w.allowRepair(platformNS)
	w.run(13 * time.Minute)

	// A namespace without a Policy, and one of the platform, stay empty.
	for _, ns := range []string{"team-out", platformNS} {
		if got := w.incidents(ns, ""); len(got) > 0 || !w.exists(pods[ns]) {
			t.Errorf("%s has incidents %v", ns, got)
		}
	}
	var p kur8iov1alpha1.KuratioPolicy
	if err := admin.Get(w.ctx, client.ObjectKey{Namespace: platformNS, Name: workloadsv1alpha1.TeamPolicyName}, &p); err != nil {
		t.Fatal(err)
	}
	if !meta.IsStatusConditionFalse(p.Status.Conditions, kur8iov1alpha1.ConditionReady) {
		t.Errorf("the Policy in openshift-team does not say that it counts for nothing: %+v", p.Status.Conditions)
	}

	// With the right to repair, Kuratio repairs.
	if rems := w.remediations(bankNS); w.exists(pods[bankNS]) || len(rems) != 1 ||
		rems[0].Status.Phase != kur8iov1alpha1.RemediationSucceeded {
		t.Errorf("the pod of team-bank was not restarted: %+v", rems)
	}
	if got := w.canRepair(bankNS); got != metav1.ConditionTrue {
		t.Errorf("team-bank CanRepair is %s", got)
	}
	// Without it, the repair waits and says why.
	if got := w.incidents(shopNS, checkNotReady); !slices.Equal(got, []string{pods[shopNS].Name}) {
		t.Fatalf("incidents of team-shop: %v", got)
	}
	rems := w.remediations(shopNS)
	if len(rems) != 1 || !w.exists(pods[shopNS]) || !strings.Contains(progressing(rems[0]), string(safety.ReasonNoRight)) {
		t.Fatalf("team-shop has no RoleBinding: %+v", rems)
	}
	if got := w.canRepair(shopNS); got != metav1.ConditionFalse {
		t.Errorf("team-shop CanRepair is %s", got)
	}
	w.allowRepair(shopNS)
	w.run(time.Minute)
	if w.exists(pods[shopNS]) || w.canRepair(shopNS) != metav1.ConditionTrue {
		t.Errorf("the RoleBinding changed nothing: %s", progressing(w.remediations(shopNS)[0]))
	}

	// What a team has goes with its Policy.
	var incs kur8iov1alpha1.KuratioIncidentList
	if err := admin.List(w.ctx, &incs, client.InNamespace(shopNS)); err != nil || len(incs.Items) != 1 {
		t.Fatalf("incidents %d, %v", len(incs.Items), err)
	}
	if o := incs.Items[0].OwnerReferences; len(o) != 1 || o[0].UID != shop.UID {
		t.Errorf("the incident belongs to %+v", o)
	}
	if incs.Items[0].Spec.NodeName != "" {
		t.Error("the incident has a node")
	}

	// Everybody can read the shared objects, so they name no team.
	w.sharedNamesNoTeam()
}

func (w *world) sharedNamesNoTeam() {
	w.Helper()
	var checks kur8iov1alpha1.KuratioCheckList
	var runbooks kur8iov1alpha1.KuratioRunbookList
	var events corev1.EventList
	for _, l := range []client.ObjectList{&checks, &runbooks, &events} {
		if err := admin.List(w.ctx, l, client.InNamespace(own)); err != nil {
			w.Fatal(err)
		}
		b, err := json.Marshal(l)
		if err != nil {
			w.Fatal(err)
		}
		for _, name := range []string{"team-", "hung-"} {
			if strings.Contains(string(b), name) {
				w.Errorf("%T has %q in it: %s", l, name, b)
			}
		}
	}
	for _, c := range checks.Items {
		for _, cond := range []string{kur8iov1alpha1.ConditionReady, kur8iov1alpha1.ConditionAnswering} {
			if !meta.IsStatusConditionTrue(c.Status.Conditions, cond) {
				w.Errorf("check %s: %+v", c.Name, c.Status.Conditions)
			}
		}
	}
	for _, r := range runbooks.Items {
		if !meta.IsStatusConditionTrue(r.Status.Conditions, kur8iov1alpha1.ConditionReady) {
			w.Errorf("runbook %s: %+v", r.Name, r.Status.Conditions)
		}
	}
}

// A new install only records, whatever a team asks for.
func TestPlatformDecides(t *testing.T) {
	w := install(t)
	w.team(shopNS, enforce)
	p := w.hung(shopNS)
	w.allowRepair(shopNS)
	w.run(12 * time.Minute)
	if got := w.incidents(shopNS, checkNotReady); len(got) != 1 {
		t.Fatalf("incidents: %v", got)
	}
	if rems := w.remediations(shopNS); len(rems) > 0 || !w.exists(p) {
		t.Fatalf("a repair in observe mode: %+v", rems)
	}

	var platform kur8iov1alpha1.KuratioPolicy
	key := client.ObjectKey{Namespace: own, Name: workloadsv1alpha1.PlatformPolicyName}
	if err := admin.Get(w.ctx, key, &platform); err != nil {
		t.Fatal(err)
	}
	platform.Spec.DefaultMode = kur8iov1alpha1.ModeSuggest
	if err := admin.Update(w.ctx, &platform); err != nil {
		t.Fatal(err)
	}
	w.run(2 * time.Minute)
	rems := w.remediations(shopNS)
	if len(rems) != 1 || rems[0].Status.Phase != kur8iov1alpha1.RemediationAwaitingApproval || !w.exists(p) {
		t.Fatalf("in suggest mode: %+v", rems)
	}

	// Approved, but the platform's Policy is gone: no repair.
	rems[0].Spec.Approval = kur8iov1alpha1.ApprovalApproved
	if err := admin.Update(w.ctx, &rems[0]); err != nil {
		t.Fatal(err)
	}
	if err := admin.Delete(w.ctx, &platform); err != nil {
		t.Fatal(err)
	}
	w.run(2 * time.Minute)
	if rems = w.remediations(shopNS); !w.exists(p) || rems[0].Status.Phase != kur8iov1alpha1.RemediationSkipped {
		t.Errorf("without a platform Policy: %+v", rems)
	}
}

// When everything looks sick at once, the platform's limit holds the repairs
// of all teams together.
func TestPlatformLimit(t *testing.T) {
	w := install(t, "--set", enforceArg, "--set", "platform.maxActionsPerHour=1")
	pods := make([]*corev1.Pod, 0, 3)
	for _, ns := range []string{shopNS, bankNS, "team-farm"} {
		w.team(ns, enforce)
		pods = append(pods, w.hung(ns))
		w.allowRepair(ns)
	}
	left := func() (n int) {
		for _, p := range pods {
			if w.exists(p) {
				n++
			}
		}
		return n
	}
	w.run(12 * time.Minute)
	if n := left(); n != 2 {
		t.Fatalf("%d of 3 pods are left, want 2", n)
	}
	for _, p := range pods {
		if !w.exists(p) {
			continue
		}
		msg := progressing(w.remediations(p.Namespace)[0])
		if !strings.Contains(msg, string(safety.ReasonPlatformLimit)) || strings.Contains(msg, "team-") {
			t.Errorf("%s: %s", p.Namespace, msg)
		}
	}
	w.run(61 * time.Minute)
	if n := left(); n != 1 {
		t.Errorf("an hour later %d of 3 pods are left, want 1", n)
	}
}

// One repair at a time in a namespace.
func TestOneAtATime(t *testing.T) {
	w := install(t, "--set", enforceArg)
	w.team(shopNS, enforce)
	w.allowRepair(shopNS)
	first := w.hung(shopNS)
	second := pod(shopNS, "hung-2", w.replicaSet(shopNS, "app-2", 1), running(corev1.ConditionFalse))
	w.status(second)
	w.run(10 * time.Minute)
	if w.exists(first) == w.exists(second) {
		t.Errorf("both or none restarted: %v %v", w.exists(first), w.exists(second))
	}
	w.run(5 * time.Minute)
	if w.exists(first) || w.exists(second) {
		t.Error("the second one was never restarted")
	}
}

// A remediation never leaves its namespace, even when somebody with the right
// to makes one that wants to, and Kuratio may repair in both.
func TestOtherNamespace(t *testing.T) {
	w := install(t, "--set", enforceArg)
	w.team(shopNS, enforce)
	w.team(bankNS, kur8iov1alpha1.ModeObserve)
	victim, inc := w.hung(bankNS), w.hung(shopNS)
	w.allowRepair(shopNS)
	w.allowRepair(bankNS)
	w.run(9 * time.Minute)
	var incs kur8iov1alpha1.KuratioIncidentList
	if err := admin.List(w.ctx, &incs, client.InNamespace(shopNS)); err != nil || len(incs.Items) != 1 {
		t.Fatalf("incidents for %s: %d, %v", inc.Name, len(incs.Items), err)
	}
	var rb kur8iov1alpha1.KuratioRunbook
	if err := admin.Get(w.ctx, client.ObjectKey{Namespace: own, Name: "workload-restart-not-ready-pod"}, &rb); err != nil {
		t.Fatal(err)
	}
	for i, target := range []kur8iov1alpha1.Target{
		{Kind: kindPod, Namespace: bankNS, Name: victim.Name},
		{Kind: kindPod, Name: victim.Name},
	} {
		for _, dry := range []bool{false, true} {
			w.create(&kur8iov1alpha1.KuratioRemediation{Namespace: shopNS, Name: fmt.Sprintf("forged-%d-%v", i, dry),
				Spec: kur8iov1alpha1.RemediationSpec{IncidentRef: incs.Items[0].Name, RunbookRef: rb.Name, RunbookGeneration: rb.Generation,
					Risk: kur8iov1alpha1.RiskLow, Target: target, DryRun: dry, Approval: kur8iov1alpha1.ApprovalApproved}})
		}
	}
	w.run(0)
	n := 0
	for _, r := range w.remediations(shopNS) {
		if strings.HasPrefix(r.Name, "forged-") {
			n++
			if r.Status.Phase != kur8iov1alpha1.RemediationSkipped || strings.Contains(progressing(r), victim.Name) {
				t.Errorf("%s: %s, %s", r.Name, r.Status.Phase, progressing(r))
			}
		}
	}
	if n != 4 || !w.exists(victim) {
		t.Errorf("%d remediations; the pod of team-bank exists: %v", n, w.exists(victim))
	}
}

// The breaker is counted from the team's own failed remediations.
func TestBreaker(t *testing.T) {
	w := install(t, "--set", enforceArg)
	w.team(shopNS, enforce)
	w.allowRepair(shopNS)
	p := w.hung(shopNS)
	w.run(8 * time.Minute)
	var incs kur8iov1alpha1.KuratioIncidentList
	if err := admin.List(w.ctx, &incs, client.InNamespace(shopNS)); err != nil || len(incs.Items) != 1 {
		t.Fatalf("incidents: %d, %v", len(incs.Items), err)
	}
	for i := range 3 {
		at := metav1.NewTime(w.clock.Now().Add(-time.Duration(10+i) * time.Hour))
		w.status(&kur8iov1alpha1.KuratioRemediation{Namespace: shopNS, Name: fmt.Sprintf("failed-%d", i),
			Spec: kur8iov1alpha1.RemediationSpec{IncidentRef: incs.Items[0].Name, RunbookRef: "workload-restart-not-ready-pod", RunbookGeneration: 1,
				Risk: kur8iov1alpha1.RiskLow, Target: incs.Items[0].Spec.Target},
			Status: kur8iov1alpha1.RemediationStatus{Phase: kur8iov1alpha1.RemediationFailed, StartTime: &at, CompletionTime: &at}})
	}
	w.run(4 * time.Minute)
	if !w.exists(p) {
		t.Fatal("restarted after three failures in a row")
	}
	if !slices.ContainsFunc(w.remediations(shopNS), func(r kur8iov1alpha1.KuratioRemediation) bool {
		return r.Status.Phase == kur8iov1alpha1.RemediationSkipped && strings.Contains(progressing(r), string(safety.ReasonCircuitOpen))
	}) {
		t.Errorf("no remediation says why: %+v", w.remediations(shopNS))
	}
	w.sharedNamesNoTeam()
}

// Trouble in one namespace says nothing about another one.
func TestTooManyObjects(t *testing.T) {
	w := install(t)
	w.team(shopNS, enforce)
	w.team(bankNS, enforce)
	bad := &batchv1.Job{Namespace: bankNS, Name: "bad", Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: never()}}}
	bad.Status = failedJob(w.clock.Now())
	w.status(bad)
	for i := range 6 {
		w.create(&batchv1.Job{Namespace: shopNS, Name: fmt.Sprintf("job-%d", i),
			Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: never()}}})
	}
	for _, p := range w.parts {
		if p.name == "check" {
			p.controllerPart.(*controller.WorkloadCheckReconciler).MaxObjects = 5
		}
	}
	w.run(0)
	if got := w.incidents(bankNS, "workload-job-failed"); len(got) != 1 {
		t.Errorf("incidents of team-bank: %v", got)
	}
	var c kur8iov1alpha1.KuratioCheck
	if err := admin.Get(w.ctx, client.ObjectKey{Namespace: own, Name: "workload-job-failed"}, &c); err != nil {
		t.Fatal(err)
	}
	cond := meta.FindStatusCondition(c.Status.Conditions, kur8iov1alpha1.ConditionAnswering)
	if cond == nil || cond.Status != metav1.ConditionFalse || !strings.Contains(cond.Message, "1 of 2 namespaces") ||
		strings.Contains(cond.Message, "team-") {
		t.Errorf("the check says %+v", cond)
	}
}

func never() corev1.PodSpec {
	s := containers()
	s.RestartPolicy = corev1.RestartPolicyNever
	return s
}

func failedJob(now time.Time) batchv1.JobStatus {
	at := metav1.NewTime(now)
	cond := func(ty batchv1.JobConditionType) batchv1.JobCondition {
		return batchv1.JobCondition{Type: ty, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "too many failures"}
	}
	return batchv1.JobStatus{StartTime: &at, Failed: 1,
		Conditions: []batchv1.JobCondition{cond(batchv1.JobFailureTarget), cond(batchv1.JobFailed)}}
}

// Each built-in check with what it must find, and what it must leave alone.
func TestRules(t *testing.T) {
	w := install(t)
	const ns = "team-rules"
	w.team(ns, enforce)
	now := metav1.NewTime(w.clock.Now())
	want := map[string][]string{}
	fault := func(check string, o client.Object) {
		want[check] = append(want[check], o.GetName())
		w.status(o)
	}
	fine := func(o client.Object) { w.status(o) }

	works, broken := w.replicaSet(ns, "works", 1), w.replicaSet(ns, "broken", 0)
	fault(checkNotReady, pod(ns, "hangs", works, running(corev1.ConditionFalse)))
	fine(pod(ns, "ready", works, running(corev1.ConditionTrue)))
	fine(pod(ns, "nobody-ready", broken, running(corev1.ConditionFalse)))
	fine(pod(ns, "no-owner", nil, running(corev1.ConditionFalse)))

	waiting := func(phase corev1.PodPhase, reason string) corev1.PodStatus {
		return corev1.PodStatus{Phase: phase, ContainerStatuses: []corev1.ContainerStatus{{Name: container, Image: image,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: "because"}}}}}
	}
	fault("workload-crash-loop", pod(ns, "crashes", works, waiting(corev1.PodRunning, "CrashLoopBackOff")))
	initCrash := waiting(corev1.PodPending, "PodInitializing")
	initCrash.InitContainerStatuses = waiting(corev1.PodPending, "CrashLoopBackOff").ContainerStatuses
	fault("workload-crash-loop", pod(ns, "crashes-init", works, initCrash))
	fault("workload-image-pull", pod(ns, "no-image", works, waiting(corev1.PodPending, "ImagePullBackOff")))
	fine(pod(ns, "starts", works, waiting(corev1.PodPending, "ContainerCreating")))

	fault("workload-pod-unschedulable", pod(ns, "too-big", works, corev1.PodStatus{Phase: corev1.PodPending,
		Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes"}}}))

	stuck := pod(ns, "stuck", works, running(corev1.ConditionTrue))
	stuck.Finalizers = []string{"example.com/never"}
	fault("workload-pod-stuck-deleting", stuck)
	if err := admin.Delete(w.ctx, stuck); err != nil {
		t.Fatal(err)
	}

	deployment := func(name, reason string, status corev1.ConditionStatus) *appsv1.Deployment {
		return &appsv1.Deployment{Namespace: ns, Name: name, Spec: appsv1.DeploymentSpec{Selector: works.Spec.Selector, Template: works.Spec.Template},
			Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentProgressing, Status: status, Reason: reason, Message: "because"}}}}
	}
	fault("workload-rollout-stuck", deployment("stuck", "ProgressDeadlineExceeded", corev1.ConditionFalse))
	fine(deployment("done", "NewReplicaSetAvailable", corev1.ConditionTrue))

	job := func(name string, cron types.UID, status batchv1.JobStatus) *batchv1.Job {
		j := &batchv1.Job{Namespace: ns, Name: name, Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: never()}}, Status: status}
		if cron != "" {
			j.OwnerReferences = []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "CronJob", Name: string(cron), UID: cron}}
		}
		return j
	}
	done := batchv1.JobStatus{StartTime: &now, CompletionTime: &now, Succeeded: 1, Conditions: []batchv1.JobCondition{
		{Type: batchv1.JobSuccessCriteriaMet, Status: corev1.ConditionTrue}, {Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}}
	fault("workload-job-failed", job("failed", "", failedJob(now.Time)))
	fine(job("worked", "", done))
	fine(job("nightly-1", "nightly", failedJob(now.Time)))
	fine(job("hourly-1", "hourly", done))
	time.Sleep(1100 * time.Millisecond) // creationTimestamp counts in seconds
	fine(job("nightly-2", "nightly", done))
	fault("workload-job-failed", job("hourly-2", "hourly", failedJob(now.Time)))

	event := func(name, message string) *corev1.Event {
		return &corev1.Event{Namespace: ns, Name: name, Reason: "FailedCreate", Message: message, Type: corev1.EventTypeWarning,
			LastTimestamp:  metav1.NewTime(w.clock.Now().Add(65 * time.Minute)),
			InvolvedObject: corev1.ObjectReference{APIVersion: "apps/v1", Kind: "ReplicaSet", Namespace: ns, Name: "for-" + name}}
	}
	w.create(event("quota", `pods "x" is forbidden: exceeded quota: small, requested: pods=1, used: pods=2, limited: pods=2`))
	want["workload-quota-blocks-pods"] = []string{"for-quota"}
	w.create(event("other", `pods "x" is forbidden: serviceaccount "y" not found`))

	route := func(name, admitted string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "route.openshift.io/v1", "kind": "Route",
			"metadata": map[string]any{"namespace": ns, "name": name}, "spec": map[string]any{"host": name + ".example.com"},
			"status": map[string]any{"ingress": []any{map[string]any{"routerName": "default", "conditions": []any{
				map[string]any{"type": "Admitted", "status": admitted, "reason": "HostAlreadyClaimed", "message": "taken"}}}}}}}
	}
	fault("workload-route-not-admitted", route("taken", "False"))
	fine(route("ok", "True"))
	w.budgets(ns, fault, fine)
	hints := w.resources(ns, fault, fine)
	maps.Copy(hints, w.restarts(ns, fault, fine))
	// An empty selector covers all pods of the namespace, no selector none.
	w.team(bankNS, kur8iov1alpha1.ModeObserve)
	w.status(&policyv1.PodDisruptionBudget{Namespace: bankNS, Name: "everything",
		Spec:   policyv1.PodDisruptionBudgetSpec{MaxUnavailable: new(intstr.FromInt32(1)), Selector: &metav1.LabelSelector{}},
		Status: policyv1.PodDisruptionBudgetStatus{ExpectedPods: 0}})

	w.run(75 * time.Minute)
	var checks kur8iov1alpha1.KuratioCheckList
	if err := admin.List(w.ctx, &checks, client.InNamespace(own)); err != nil {
		t.Fatal(err)
	}
	for _, c := range checks.Items {
		slices.Sort(want[c.Name])
		if len(want[c.Name]) == 0 {
			t.Errorf("check %s is not tested here", c.Name)
		}
		if got := w.incidents(ns, c.Name); !slices.Equal(got, want[c.Name]) {
			t.Errorf("%s found %v, want %v", c.Name, got, want[c.Name])
		}
	}
	var incs kur8iov1alpha1.KuratioIncidentList
	if err := admin.List(w.ctx, &incs, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	evidence := map[string]string{}
	for _, i := range incs.Items {
		evidence[i.Spec.Target.Name] += fmt.Sprint(i.Status.Evidence)
		for _, e := range i.Status.Evidence {
			if strings.Contains(e.Value, "error:") {
				t.Errorf("%s: evidence %s: %s", i.Spec.CheckRef, e.Name, e.Value)
			}
		}
	}
	for name, want := range hints {
		if !strings.Contains(evidence[name], want) {
			t.Errorf("evidence about %s: %s; want %q in it", name, evidence[name], want)
		}
	}
	if got := w.incidents(bankNS, ""); len(got) > 0 {
		t.Errorf("incidents about a budget for all pods: %v", got)
	}
	w.sharedNamesNoTeam()
}

// budgets makes PodDisruptionBudgets, right and wrong ones.
func (w *world) budgets(ns string, fault func(string, client.Object), fine func(client.Object)) {
	w.Helper()
	budget := func(name string, labels map[string]string, pods, desired int32) *policyv1.PodDisruptionBudget {
		return &policyv1.PodDisruptionBudget{Namespace: ns, Name: name,
			Spec: policyv1.PodDisruptionBudgetSpec{MinAvailable: new(intstr.FromInt32(desired)), Selector: &metav1.LabelSelector{MatchLabels: labels}},
			Status: policyv1.PodDisruptionBudgetStatus{ExpectedPods: pods, CurrentHealthy: pods, DesiredHealthy: desired,
				DisruptionsAllowed: max(0, pods-desired)}}
	}
	app := func(name string) map[string]string { return map[string]string{container: name} }

	fault("workload-pdb-blocks-drain", budget("one-replica", app("one"), 1, 1))
	fault("workload-pdb-blocks-drain", budget("too-many", app("many"), 3, 5))
	fine(budget("right", app("right"), 3, 2))
	// A pod is down now, but the budget is right.
	sick := budget("one-sick", app("sick"), 3, 2)
	sick.Status.CurrentHealthy, sick.Status.DisruptionsAllowed = 2, 0
	fine(sick)
	owned := budget("operators", app("owned"), 1, 1)
	owned.OwnerReferences = []metav1.OwnerReference{{APIVersion: "example.com/v1", Kind: "Database", Name: "db", UID: "db", Controller: new(true)}}
	fine(owned)

	uncounted := budget("uncounted", app("uncounted"), 1, 0)
	uncounted.Status.Conditions = []metav1.Condition{{Type: policyv1.DisruptionAllowedCondition, Status: metav1.ConditionFalse,
		Reason: policyv1.SyncFailedReason, Message: "jobs do not have scale", LastTransitionTime: metav1.NewTime(w.clock.Now())}}
	fault("workload-pdb-broken", uncounted)
	fine(budget("shared-a", app("shared"), 3, 1))
	fault("workload-pdb-broken", budget("shared-b", app("shared"), 3, 1))
	// Kubernetes counts for one of the two only.
	fine(w.deployment(ns, "stale", ""))
	fine(budget("stale-a", app("stale"), 3, 1))
	fault("workload-pdb-broken", budget("stale-b", app("stale"), 0, 0))

	fault("workload-pdb-no-pods", budget("typo", app("wbe"), 0, 1))
	none := budget("no-selector", nil, 0, 1)
	none.Spec.Selector = nil
	fault("workload-pdb-no-pods", none)
	off := w.deployment(ns, "scaled-to-0", "")
	off.Spec.Replicas = new(int32(0))
	fine(off)
	fine(budget("sleeps", app("scaled-to-0"), 0, 1))
	fine(budget("sleeps-too", app("scaled-to-0"), 0, 1))
	alone := pod(ns, "alone", nil, running(corev1.ConditionTrue))
	alone.Labels = app("alone")
	fine(alone)
	fine(budget("no-controller", app("alone"), 0, 0))
}

// deployment asks for this much CPU.
func (w *world) deployment(ns, name, cpu string) *appsv1.Deployment {
	w.Helper()
	labels := map[string]string{container: name}
	d := &appsv1.Deployment{Namespace: ns, Name: name, Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: labels},
		Template: corev1.PodTemplateSpec{Labels: labels, Spec: containers()}}}
	if cpu != "" {
		d.Spec.Template.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)}
	}
	return d
}

// resources makes workloads that ask for right and wrong amounts. It returns
// what the evidence about some of them must say.
func (w *world) resources(ns string, fault func(string, client.Object), fine func(client.Object)) map[string]string {
	w.Helper()
	const memory = corev1.ResourceMemory
	million := w.deployment(ns, "million-cores", "1M")
	fault("workload-wrong-unit-deployment", million)
	fault("workload-wrong-unit-deployment", w.deployment(ns, "hundred-cores", "250"))
	small := w.deployment(ns, "no-memory", "10m")
	small.Spec.Template.Spec.Containers[0].Resources.Limits = corev1.ResourceList{memory: resource.MustParse("512m")}
	fault("workload-wrong-unit-deployment", small)
	right := w.deployment(ns, "right-values", "1500m")
	right.Spec.Template.Spec.Containers[0].Resources.Limits = corev1.ResourceList{memory: resource.MustParse("1M"), corev1.ResourceCPU: resource.MustParse("64")}
	right.Spec.Template.Spec.Containers = append(right.Spec.Template.Spec.Containers, corev1.Container{Name: "zero", Image: image,
		Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{memory: resource.MustParse("0")}}})
	fine(right)

	stateful := func(name string, d *appsv1.Deployment) *appsv1.StatefulSet {
		return &appsv1.StatefulSet{Namespace: ns, Name: name, Spec: appsv1.StatefulSetSpec{Selector: d.Spec.Selector, Template: d.Spec.Template}}
	}
	init := w.deployment(ns, "init", "")
	init.Spec.Template.Spec.InitContainers = []corev1.Container{{Name: "prepare", Image: image,
		Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{memory: resource.MustParse("1m")}}}}
	fault("workload-wrong-unit-statefulset", stateful("init", init))
	cron := &batchv1.CronJob{Namespace: ns, Name: "nightly-million", Spec: batchv1.CronJobSpec{Schedule: "@daily", Suspend: new(true),
		JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: never()}}}}}
	cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Resources = million.Spec.Template.Spec.Containers[0].Resources
	fault("workload-wrong-unit-cronjob", cron)

	// uses makes a pod of an app, and what the metrics API says of it.
	uses := func(app, name, cpu string) {
		w.Helper()
		p := pod(ns, app+"-"+name, nil, running(corev1.ConditionTrue))
		p.Labels = map[string]string{container: app}
		fine(p)
		if cpu != "" {
			m := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "metrics.k8s.io/v1beta1", "kind": "PodMetrics",
				"containers": []any{map[string]any{"name": container, "usage": map[string]any{"cpu": cpu, "memory": "20Mi"}}}}}
			m.SetNamespace(ns)
			m.SetName(p.Name)
			m.SetLabels(p.Labels)
			w.create(m)
		}
	}
	fault("workload-cpu-unused-deployment", w.deployment(ns, "ten-idle", "10"))
	uses("ten-idle", "a", "4123456n")
	uses("ten-idle", "b", "90m")
	uses("ten-idle", "just-started", "")
	fine(w.deployment(ns, "ten-busy", "10"))
	uses("ten-busy", "a", "4m")
	uses("ten-busy", "b", "3")
	fine(w.deployment(ns, "two-quiet", "2"))
	uses("two-quiet", "a", "21m")
	fine(w.deployment(ns, "ten-unknown", "10"))
	uses("ten-unknown", "a", "")
	fine(w.deployment(ns, "one-idle", "1"))
	uses("one-idle", "a", "1m")
	limited := w.deployment(ns, "four-idle", "")
	limited.Spec.Template.Spec.Containers[0].Resources.Limits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")}
	fault("workload-cpu-unused-statefulset", stateful("four-idle", limited))
	uses("four-idle", "a", "0")

	big := pod(ns, "ten-cores", nil, corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{
		{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available: 3 Insufficient cpu."}}})
	big.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10")}
	fault("workload-pod-unschedulable", big)
	return map[string]string{
		"million-cores":   "requests cpu 1M is 1000000 cores, probably 1m",
		"hundred-cores":   "requests cpu 250 is 250 cores, probably 250m",
		"no-memory":       "limits memory 512m is less than 1M, probably 512Mi",
		"init":            "prepare: requests memory 1m is less than 1M, probably 1Mi",
		"nightly-million": "probably 1m",
		"ten-idle":        "asks for 10 cores, uses at most 90m now; if 10m was meant",
		"four-idle":       "asks for 4 cores, uses at most 0m",
		"ten-cores":       "asks for 10 cores; if 10m was meant",
		"one-replica":     "run 2 replicas with maxUnavailable: 1",
		"too-many":        "maxUnavailable: 1",
		"shared-b":        "shared-a",
		"uncounted":       "do not have scale",
		"typo":            "app=wbe",
	}
}

// restarts makes pods whose containers start again and again. It returns what
// the evidence about some of them must say.
func (w *world) restarts(ns string, fault func(string, client.Object), fine func(client.Object)) map[string]string {
	w.Helper()
	const byProbe, often = "workload-probe-restarts", "workload-restarts-often"
	// The checks run at the start and from 72 to 75 minutes later.
	end := w.clock.Now().Add(65 * time.Minute)
	ran := func(d time.Duration, restarts, exit int32, at time.Time) corev1.PodStatus {
		s := running(corev1.ConditionTrue)
		s.StartTime = new(metav1.NewTime(at.Add(-100 * 24 * time.Hour)))
		s.ContainerStatuses[0].RestartCount = restarts
		s.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{ExitCode: exit, Reason: "Error",
			StartedAt: metav1.NewTime(at.Add(-d)), FinishedAt: metav1.NewTime(at)}
		return s
	}
	probe := func(delay, failures int32) *corev1.Probe {
		return &corev1.Probe{InitialDelaySeconds: delay, PeriodSeconds: 10, FailureThreshold: failures, TimeoutSeconds: 1,
			Exec: &corev1.ExecAction{Command: []string{"true"}}}
	}
	java := func(name string, liveness, startup *corev1.Probe, status corev1.PodStatus) *corev1.Pod {
		p := pod(ns, name, nil, status)
		p.Spec.Containers[0].LivenessProbe, p.Spec.Containers[0].StartupProbe = liveness, startup
		return p
	}
	killed := func(p *corev1.Pod, message string, count int32, at time.Time) {
		w.create(&corev1.Event{Namespace: ns, Name: "killing-" + p.Name, Reason: "Killing", Message: message, Type: corev1.EventTypeNormal,
			Count: count, LastTimestamp: metav1.NewTime(at),
			InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: kindPod, Namespace: ns, Name: p.Name, UID: p.UID}})
	}
	const liveness, startup = "Container app failed liveness probe, will be restarted", "Container app failed startup probe, will be restarted"

	slow := java("java-slow", probe(30, 3), nil, ran(75*time.Second, 4, 143, end))
	fault(byProbe, slow)
	killed(slow, liveness, 4, end)
	slower := java("java-slower", probe(0, 3), probe(0, 30), ran(301*time.Second, 2, 143, end))
	fault(byProbe, slower)
	killed(slower, startup, 2, end)
	hangs := java("java-hangs", probe(0, 3), probe(0, 30), ran(200*time.Second, 2, 137, end))
	fault(byProbe, hangs)
	killed(hangs, liveness, 2, end)
	once := java("java-once", probe(0, 3), nil, ran(40*time.Second, 1, 143, end))
	fine(once)
	killed(once, liveness, 1, end)
	before := java("java-before", probe(0, 3), nil, ran(40*time.Second, 2, 143, end.Add(-40*time.Minute)))
	fine(before)
	killed(before, liveness, 5, end.Add(-40*time.Minute))
	stopped := java("java-stopped", nil, nil, running(corev1.ConditionTrue))
	fine(stopped)
	killed(stopped, "Stopping container app", 5, end)

	fault(often, java("half-hourly", nil, nil, ran(29*time.Minute, 3, 1, end)))
	hungry := ran(5*time.Hour, 6, 137, end.Add(-3*time.Hour))
	hungry.StartTime = new(metav1.NewTime(end.Add(-30 * time.Hour)))
	hungry.ContainerStatuses[0].LastTerminationState.Terminated.Reason = "OOMKilled"
	fault(often, java("hungry", nil, nil, hungry))
	fine(java("rarely", nil, nil, ran(5*time.Hour, 6, 1, end.Add(-3*time.Hour))))
	fine(java("twice", nil, nil, ran(29*time.Minute, 2, 1, end)))
	fine(java("quick-job", nil, nil, ran(time.Minute, 3, 0, end)))
	return map[string]string{
		"java-slow":   "still starting: it ran for 75 s, the liveness probe allows 60 s of failures from the start} {proposed add a startupProbe",
		"java-slower": "startupProbe: periodSeconds: 10, failureThreshold: 60 (600 s)",
		"java-hangs":  "find out why it stops answering",
		"half-hourly": "Error exit 1 after 29 min",
		"hungry":      "used more memory than its limit",
	}
}

// The program as it runs: with caches, watches and the chart's rights.
func TestManager(t *testing.T) {
	w := install(t)
	w.team(shopNS, enforce)
	bad := &batchv1.Job{Namespace: shopNS, Name: "bad", Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: never()}}}
	bad.Status = failedJob(time.Now())
	w.status(bad)
	// A team's own check counts for nothing, for now.
	w.create(&kur8iov1alpha1.KuratioCheck{Namespace: shopNS, Name: "own", Spec: kur8iov1alpha1.CheckSpec{Domain: "workloads",
		Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceKubernetes,
			Kubernetes: &kur8iov1alpha1.KubernetesSource{APIVersion: "v1", Kind: kindPod}}, FaultWhen: "true"}})

	cfg := controllerConfig()
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme, Cache: Cache(own), Metrics: metricsserver.Options{BindAddress: "0"},
		LeaderElection: true, LeaderElectionID: "test", LeaderElectionNamespace: own})
	if err != nil {
		t.Fatal(err)
	}
	if err := Setup(mgr, Options{Namespace: own, Clock: clock.RealClock{}, Recorder: mgr.GetEventRecorder("test")}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- mgr.Start(w.ctx) }()
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		// The bundle is the last thing that is written about the incident. Other
		// checks and runbooks may still wait for their first turn.
		var checks kur8iov1alpha1.KuratioCheckList
		var runbooks kur8iov1alpha1.KuratioRunbookList
		var incs kur8iov1alpha1.KuratioIncidentList
		if err := errors.Join(admin.List(w.ctx, &checks, client.InNamespace(own)), admin.List(w.ctx, &runbooks, client.InNamespace(own))); err != nil {
			t.Fatal(err)
		}
		waiting := slices.ContainsFunc(checks.Items, func(c kur8iov1alpha1.KuratioCheck) bool { return len(c.Status.Conditions) == 0 }) ||
			slices.ContainsFunc(runbooks.Items, func(r kur8iov1alpha1.KuratioRunbook) bool { return len(r.Status.Conditions) == 0 })
		if err := admin.List(w.ctx, &incs, client.InNamespace(shopNS)); err != nil {
			t.Fatal(err)
		}
		if !waiting && len(incs.Items) == 1 && incs.Items[0].Status.Bundle != nil {
			if incs.Items[0].Status.Phase != kur8iov1alpha1.IncidentUndiagnosed || len(incs.Items[0].Status.Bundle.Errors) > 0 {
				t.Errorf("incident: %+v", incs.Items[0].Status)
			}
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the manager stopped: %v", err)
		default:
		}
		if time.Now().After(end) {
			t.Fatalf("rules that did not run: %v, or no incident with a bundle: %+v", waiting, incs.Items)
		}
	}
	w.sharedNamesNoTeam()
}
