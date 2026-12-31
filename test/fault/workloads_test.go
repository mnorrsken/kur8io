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
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/workloads"
)

// The tests of Kuratio Workloads. They run at the same time, each in
// namespaces of its own, because most rules wait 5 or 10 minutes.
const (
	// topologyWorkloads is a kind cluster with only Kuratio Workloads.
	topologyWorkloads = "workloads"
	// topologyWorkloadsOKD is the same on the OKD lab, with real Routes.
	topologyWorkloadsOKD = "workloads-okd"

	workloadsNamespace = "kur8io-workloads"
	workloadsRepair    = "kur8io-workloads-repair"
)

func onWorkloads() bool {
	return env.Topology == topologyWorkloads || env.Topology == topologyWorkloadsOKD
}

// setupWorkloads installs its chart from the working tree, in mode suggest.
func setupWorkloads(cfg *rest.Config, root string) error {
	s, err := workloads.Scheme()
	if err != nil {
		return err
	}
	env.Config = cfg
	if env.Client, err = client.New(cfg, client.Options{Scheme: s}); err != nil {
		return err
	}
	apply := []string{"--context", env.Context, "apply", "--server-side", "--force-conflicts",
		"-f", filepath.Join(root, "charts", "kur8io-workloads", "crds")}
	if env.Topology == topologyWorkloads {
		apply = append(apply, "-f", filepath.Join(root, "internal", "workloads", "testdata", "route-crd.yaml"))
	}
	if out, err := run("kubectl", apply...); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	repo, tag, _ := strings.Cut(env.Image, ":")
	if out, err := run("helm", "--kube-context", env.Context, "upgrade", "--install", "kur8io-workloads",
		filepath.Join(root, "charts", "kur8io-workloads"), "-n", workloadsNamespace, "--create-namespace", "--wait", "--timeout", "5m",
		"--set", "image.repository="+repo+",image.tag="+tag+",image.pullPolicy=Never",
		"--set", "manager.logLevel=debug,platform.mode=suggest,platform.maxActionsPerHour=100"); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// team makes a namespace, and has it join if joined.
func team(t *testing.T, name string, joined bool) string {
	t.Helper()
	if !onWorkloads() {
		t.Skipf("needs the %s topology; this run is %s", topologyWorkloads, env.Topology)
	}
	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "fault-" + name + "-"}}
	if err := env.Client.Create(ctx, ns); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		dumpWorkloads(t, ns.Name)
		if err := env.Client.Delete(ctx, ns); err != nil {
			t.Logf("deleting namespace %s: %v", ns.Name, err)
		}
	})
	if joined {
		pol := &kur8iov1alpha1.Policy{Namespace: ns.Name, Name: workloadsv1alpha1.TeamPolicyName}
		pol.Spec.DefaultMode = kur8iov1alpha1.ModeSuggest
		if err := env.Client.Create(ctx, pol); err != nil {
			t.Fatal(err)
		}
	}
	return ns.Name
}

func dumpWorkloads(t *testing.T, ns string) {
	t.Helper()
	if !t.Failed() {
		return
	}
	out, _ := run("kubectl", "--context", env.Context, "-n", workloadsNamespace, "logs", "deployment/kur8io-workloads", "--tail=80")
	t.Logf("logs:\n%s", out)
	out, _ = run("kubectl", "--context", env.Context, "-n", ns, "get",
		"pods,events,incidents.workloads.kur8io.nlforge.se,remediations.workloads.kur8io.nlforge.se,policies.workloads.kur8io.nlforge.se", "-o", "yaml")
	t.Logf("objects:\n%s", out)
}

// workloadIncident finds the incident of a check in a namespace.
func workloadIncident(check, ns string) func() *kur8iov1alpha1.Incident {
	return func() *kur8iov1alpha1.Incident {
		var list kur8iov1alpha1.IncidentList
		if err := env.Client.List(context.Background(), &list, client.InNamespace(ns)); err != nil {
			return nil
		}
		for i := range list.Items {
			if list.Items[i].Spec.CheckRef == check {
				return &list.Items[i]
			}
		}
		return nil
	}
}

// evidenceSays fails the test when the incident does not say want.
func evidenceSays(t *testing.T, inc *kur8iov1alpha1.Incident, want string) {
	t.Helper()
	if got := fmt.Sprint(inc.Status.Evidence); !strings.Contains(got, want) {
		t.Errorf("evidence %s; want %q in it", got, want)
	}
}

// says is why a remediation is where it is.
func says(rem kur8iov1alpha1.Remediation) string {
	var out []string
	for _, c := range rem.Status.Conditions {
		out = append(out, c.Message)
	}
	return strings.Join(out, "; ")
}

func deployment(ns, name string, replicas int32, c corev1.Container) *appsv1.Deployment {
	labels := map[string]string{"app": name}
	c.Name = "main"
	if c.Image == "" {
		c.Image = "busybox:1.37"
	}
	grace := int64(1)
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: appsv1.DeploymentSpec{
		Replicas: &replicas, Selector: &metav1.LabelSelector{MatchLabels: labels},
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels},
			Spec: corev1.PodSpec{TerminationGracePeriodSeconds: &grace, Containers: []corev1.Container{c}}}}}
}

func create(t *testing.T, o client.Object) {
	t.Helper()
	if err := env.Client.Create(context.Background(), o); err != nil {
		t.Fatal(err)
	}
}

// as is a client with the rights of one of OpenShift's and Kubernetes' own
// project roles in a namespace, and no others.
func as(t *testing.T, ns, role string) client.Client {
	t.Helper()
	user := role + "@" + ns
	create(t, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "team-" + role},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role},
		Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user}}})
	cfg := rest.CopyConfig(env.Config)
	cfg.Impersonate = rest.ImpersonationConfig{UserName: user, Groups: []string{"system:authenticated"}}
	c, err := client.New(cfg, client.Options{Scheme: env.Client.Scheme(), Mapper: env.Client.RESTMapper()})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// One of two replicas hangs. Kuratio may repair only after an admin of the
// project has given it the right, and only when somebody with edit approves.
func TestWorkloadPodNotReady(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ns := team(t, "hang", true)
	other := team(t, "hang-other", true)
	probe := &corev1.Probe{PeriodSeconds: 2, FailureThreshold: 1,
		Exec: &corev1.ExecAction{Command: []string{"test", "!", "-e", "/tmp/hangs"}}}
	d := deployment(ns, "web", 2, corev1.Container{Command: []string{"sleep", "infinity"}, ReadinessProbe: probe})
	create(t, d)
	ready := func() (out []corev1.Pod) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace(ns)); err != nil {
			t.Fatal(err)
		}
		for _, p := range pods.Items {
			if p.DeletionTimestamp == nil && slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
				return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
			}) {
				out = append(out, p)
			}
		}
		return out
	}
	eventually(t, "two pods ready", 3*time.Minute, func() (bool, string) { n := len(ready()); return n == 2, fmt.Sprint(n) })
	pods := ready()
	hangs, works := pods[0], pods[1]
	if out, err := run("kubectl", "--context", env.Context, "-n", ns, "exec", hangs.Name, "--", "touch", "/tmp/hangs"); err != nil {
		t.Fatalf("breaking the pod: %v: %s", err, out)
	}
	start := time.Now()

	find := workloadIncident("workload-pod-not-ready", ns)
	var rem kur8iov1alpha1.Remediation
	eventually(t, "remediation waits", 14*time.Minute, func() (bool, string) {
		inc := find()
		if inc == nil || inc.Status.RemediationRef == "" {
			return false, "none yet"
		}
		if inc.Spec.Target.Name != hangs.Name {
			t.Fatalf("incident about %+v; want pod %s", inc.Spec.Target, hangs.Name)
		}
		if err := env.Client.Get(ctx, client.ObjectKey{Namespace: ns, Name: inc.Status.RemediationRef}, &rem); err != nil {
			return false, err.Error()
		}
		return rem.Status.Phase == kur8iov1alpha1.RemediationAwaitingApproval,
			fmt.Sprintf("%s %q after %s", rem.Status.Phase, says(rem), time.Since(start).Round(time.Second))
	})

	approve := client.RawPatch("application/merge-patch+json", []byte(`{"spec":{"approval":"Approved"}}`))
	for who, c := range map[string]client.Client{"view": as(t, ns, "view"), "edit of another project": as(t, other, "edit")} {
		if err := c.Patch(ctx, rem.DeepCopy(), approve); !apierrors.IsForbidden(err) {
			t.Fatalf("%s approves: %v; want forbidden", who, err)
		}
	}
	if err := as(t, ns, "edit").Patch(ctx, rem.DeepCopy(), approve); err != nil {
		t.Fatalf("edit approves: %v", err)
	}
	// Approved, but nobody gave the right to delete pods.
	time.Sleep(time.Minute)
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(&hangs), &corev1.Pod{}); err != nil {
		t.Fatalf("the pod without the right to repair: %v", err)
	}
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(&rem), &rem); err != nil || !strings.Contains(says(rem), "no right to repair") {
		t.Fatalf("remediation says %s %q (%v); want that the right is missing", rem.Status.Phase, says(rem), err)
	}
	if err := as(t, ns, "admin").Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "kur8io-repair"},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: workloadsRepair},
		Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: workloadsNamespace, Name: "kur8io-workloads"}}}); err != nil {
		t.Fatalf("the project's admin gives the right to repair: %v", err)
	}
	eventually(t, "resolved", 10*time.Minute, func() (bool, string) {
		inc := find()
		if inc == nil {
			t.Fatal("the incident is gone")
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentResolved, string(inc.Status.Phase)
	})
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(&hangs), &corev1.Pod{}); !apierrors.IsNotFound(err) {
		t.Errorf("the pod that hangs: %v; want it gone", err)
	}
	var still corev1.Pod
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(&works), &still); err != nil || still.UID != works.UID {
		t.Errorf("the pod that works was touched: %v", err)
	}
	if n := len(ready()); n != 2 {
		t.Errorf("%d pods ready; want 2", n)
	}
}

// The same fault in a namespace without a Policy gives no incident.
func TestWorkloadCrashLoop(t *testing.T) {
	t.Parallel()
	ns, out := team(t, "crash", true), team(t, "crash-out", false)
	for _, n := range []string{out, ns} {
		create(t, deployment(n, "web", 1, corev1.Container{Command: []string{"sh", "-c", "exit 3"}}))
	}
	inc := waitUndiagnosed(t, workloadIncident("workload-crash-loop", ns), time.Now(), 12*time.Minute)
	evidenceSays(t, inc, "exit 3")
	time.Sleep(2 * time.Minute)
	if inc := workloadIncident("workload-crash-loop", out)(); inc != nil {
		t.Errorf("incident %s in a namespace that did not join", inc.Name)
	}
}

func TestWorkloadImagePull(t *testing.T) {
	t.Parallel()
	ns := team(t, "image", true)
	create(t, deployment(ns, "web", 1, corev1.Container{Image: "none.invalid/web:1"}))
	inc := waitUndiagnosed(t, workloadIncident("workload-image-pull", ns), time.Now(), 12*time.Minute)
	evidenceSays(t, inc, "none.invalid/web:1")
}

func TestWorkloadPodUnschedulable(t *testing.T) {
	t.Parallel()
	ns := team(t, "place", true)
	d := deployment(ns, "web", 1, corev1.Container{Command: []string{"sleep", "infinity"}})
	d.Spec.Template.Spec.NodeSelector = map[string]string{"kur8io-fault": "none"}
	create(t, d)
	inc := waitUndiagnosed(t, workloadIncident("workload-pod-unschedulable", ns), time.Now(), 15*time.Minute)
	evidenceSays(t, inc, "nodes are available")
}

func TestWorkloadPodStuckDeleting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ns := team(t, "deleting", true)
	const finalizer = "example.com/kur8io-fault"
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "stuck", Finalizers: []string{finalizer}},
		Spec: deployment(ns, "stuck", 1, corev1.Container{Command: []string{"sleep", "infinity"}}).Spec.Template.Spec}
	create(t, pod)
	free := func() {
		_ = env.Client.Patch(ctx, pod.DeepCopy(), client.RawPatch("application/merge-patch+json", []byte(`{"metadata":{"finalizers":null}}`)))
	}
	t.Cleanup(free)
	if err := env.Client.Delete(ctx, pod); err != nil {
		t.Fatal(err)
	}
	find := workloadIncident("workload-pod-stuck-deleting", ns)
	evidenceSays(t, waitUndiagnosed(t, find, time.Now(), 14*time.Minute), finalizer)
	free()
	waitCleared(t, find, 4*time.Minute)
}

func TestWorkloadRolloutStuck(t *testing.T) {
	t.Parallel()
	ns := team(t, "rollout", true)
	d := deployment(ns, "web", 1, corev1.Container{Command: []string{"sleep", "infinity"},
		ReadinessProbe: &corev1.Probe{Exec: &corev1.ExecAction{Command: []string{"false"}}}})
	deadline := int32(30)
	d.Spec.ProgressDeadlineSeconds = &deadline
	create(t, d)
	inc := waitUndiagnosed(t, workloadIncident("workload-rollout-stuck", ns), time.Now(), 6*time.Minute)
	evidenceSays(t, inc, "available 0")
}

func TestWorkloadJobFailed(t *testing.T) {
	t.Parallel()
	ns := team(t, "job", true)
	pod := deployment(ns, "import", 1, corev1.Container{Command: []string{"false"}}).Spec.Template
	pod.Spec.RestartPolicy = corev1.RestartPolicyNever
	retries := int32(0)
	create(t, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "import"},
		Spec: batchv1.JobSpec{BackoffLimit: &retries, Template: pod}})
	inc := waitUndiagnosed(t, workloadIncident("workload-job-failed", ns), time.Now(), 6*time.Minute)
	evidenceSays(t, inc, "BackoffLimitExceeded")
}

func TestWorkloadQuotaBlocksPods(t *testing.T) {
	t.Parallel()
	ns := team(t, "quota", true)
	if out, err := run("kubectl", "--context", env.Context, "-n", ns, "create", "quota", "small", "--hard=pods=0"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	create(t, deployment(ns, "web", 1, corev1.Container{Command: []string{"sleep", "infinity"}}))
	inc := waitUndiagnosed(t, workloadIncident("workload-quota-blocks-pods", ns), time.Now(), 12*time.Minute)
	evidenceSays(t, inc, "exceeded quota: small")
}

// Two namespaces want the same host. On kind no router looks at Routes, so
// the test writes what it would.
func TestWorkloadRouteNotAdmitted(t *testing.T) {
	t.Parallel()
	first, ns := team(t, "route-first", true), team(t, "route", true)
	status := func(ns, condition string) {
		t.Helper()
		if out, err := run("kubectl", "--context", env.Context, "-n", ns, "patch", "route", "web", "--subresource=status", "--type=merge",
			"-p", `{"status":{"ingress":[{"routerName":"default","conditions":[`+condition+`]}]}}`); err != nil {
			t.Fatalf("writing the Route's status: %v: %s", err, out)
		}
	}
	for _, n := range []string{first, ns} {
		route := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "route.openshift.io/v1", "kind": "Route",
			"metadata": map[string]any{"namespace": n, "name": "web"},
			"spec":     map[string]any{"host": "fault.example.com", "to": map[string]any{"kind": "Service", "name": "web"}}}}
		create(t, route)
		time.Sleep(3 * time.Second)
	}
	if env.Topology == topologyWorkloads {
		status(first, `{"type":"Admitted","status":"True"}`)
		status(ns, `{"type":"Admitted","status":"False","reason":"HostAlreadyClaimed","message":"another namespace has it"}`)
	}
	inc := waitUndiagnosed(t, workloadIncident("workload-route-not-admitted", ns), time.Now(), 10*time.Minute)
	evidenceSays(t, inc, "fault.example.com")
	if inc := workloadIncident("workload-route-not-admitted", first)(); inc != nil {
		t.Errorf("incident %s about the Route that the router took", inc.Name)
	}
}
