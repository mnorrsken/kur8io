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
	policyv1 "k8s.io/api/policy/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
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
		for _, crd := range []string{"route-crd.yaml", "podmetrics-crd.yaml"} {
			apply = append(apply, "-f", filepath.Join(root, "internal", "workloads", "testdata", crd))
		}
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
		pol := &kur8iov1alpha1.KuratioPolicy{Namespace: ns.Name, Name: workloadsv1alpha1.TeamPolicyName}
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
		"pods,events,kuratioappincidents.workloads.kur8io.nlforge.se,kuratioappremediations.workloads.kur8io.nlforge.se,kuratioapppolicies.workloads.kur8io.nlforge.se", "-o", "yaml")
	t.Logf("objects:\n%s", out)
}

// workloadIncident finds the incident of a check in a namespace.
func workloadIncident(check, ns string) func() *kur8iov1alpha1.KuratioIncident {
	return func() *kur8iov1alpha1.KuratioIncident {
		var list kur8iov1alpha1.KuratioIncidentList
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
func evidenceSays(t *testing.T, inc *kur8iov1alpha1.KuratioIncident, want string) {
	t.Helper()
	if got := fmt.Sprint(inc.Status.Evidence); !strings.Contains(got, want) {
		t.Errorf("evidence %s; want %q in it", got, want)
	}
}

// says is why a remediation is where it is.
func says(rem kur8iov1alpha1.KuratioRemediation) string {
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
	var rem kur8iov1alpha1.KuratioRemediation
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

func teamBudget(ns, name, app string, spec policyv1.PodDisruptionBudgetSpec) *policyv1.PodDisruptionBudget {
	spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}}
	return &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: spec}
}

// asks is a container that sleeps and asks for this.
func asks(requests corev1.ResourceList) corev1.Container {
	return corev1.Container{Command: []string{"sleep", "infinity"}, Resources: corev1.ResourceRequirements{Requests: requests}}
}

// Four budgets, one for each mistake, and a right one. The API server has to
// refuse the eviction of a pod that the first three cover, else the rules are
// about nothing.
func TestWorkloadBudgets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ns := team(t, "budget", true)
	one := intstr.FromInt32(1)
	for app, replicas := range map[string]int32{"single": 1, "twice": 2, "right": 2} {
		create(t, deployment(ns, app, replicas, asks(nil)))
	}
	// A Job has no number of replicas that Kubernetes could count from.
	job := deployment(ns, "job", 1, asks(nil)).Spec.Template
	job.Spec.RestartPolicy = corev1.RestartPolicyNever
	create(t, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "job"}, Spec: batchv1.JobSpec{Template: job}})
	for _, b := range []*policyv1.PodDisruptionBudget{
		teamBudget(ns, "single", "single", policyv1.PodDisruptionBudgetSpec{MinAvailable: &one}),
		teamBudget(ns, "job", "job", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one}),
		teamBudget(ns, "twice-a", "twice", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one}),
		teamBudget(ns, "twice-b", "twice", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one}),
		teamBudget(ns, "typo", "rihgt", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one}),
		teamBudget(ns, "right", "right", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one}),
	} {
		create(t, b)
	}
	start := time.Now()
	found := func(check, name string) func() *kur8iov1alpha1.KuratioIncident {
		return func() *kur8iov1alpha1.KuratioIncident {
			var list kur8iov1alpha1.KuratioIncidentList
			if err := env.Client.List(ctx, &list, client.InNamespace(ns)); err != nil {
				return nil
			}
			for i := range list.Items {
				if inc := &list.Items[i]; inc.Spec.CheckRef == check && inc.Spec.Target.Name == name {
					return inc
				}
			}
			return nil
		}
	}
	for _, c := range []struct{ check, budget, says string }{
		{"workload-pdb-blocks-drain", "single", "run 2 replicas"},
		{"workload-pdb-broken", "job", "use minAvailable with a number"},
		{"workload-pdb-broken", "twice-b", "twice-a"},
		{"workload-pdb-no-pods", "typo", "app=rihgt"},
	} {
		evidenceSays(t, waitUndiagnosed(t, found(c.check, c.budget), start, 15*time.Minute), c.says)
	}
	var incs kur8iov1alpha1.KuratioIncidentList
	if err := env.Client.List(ctx, &incs, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	for _, i := range incs.Items {
		if n := i.Spec.Target.Name; n == "right" || n == "twice-a" {
			t.Errorf("%s about the budget %s", i.Spec.CheckRef, n)
		}
	}
	// evict asks for the eviction of one pod of an app, as a drain does.
	evict := func(app string) error {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{"app": app}); err != nil || len(pods.Items) == 0 {
			t.Fatalf("pods of %s: %d, %v", app, len(pods.Items), err)
		}
		return env.Client.SubResource("eviction").Create(ctx, &pods.Items[0], &policyv1.Eviction{})
	}
	for _, app := range []string{"single", "job", "twice"} {
		if err := evict(app); err == nil {
			t.Errorf("a pod of %s could be evicted", app)
		}
	}
	if err := evict("right"); err != nil {
		t.Errorf("evicting a pod with a right budget: %v", err)
	}
}

func TestWorkloadWrongUnit(t *testing.T) {
	t.Parallel()
	ns := team(t, "unit", true)
	million := deployment(ns, "million", 1, asks(corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1M")}))
	create(t, million)
	small := deployment(ns, "small", 1, asks(corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1m")}))
	create(t, &appsv1.StatefulSet{ObjectMeta: small.ObjectMeta,
		Spec: appsv1.StatefulSetSpec{Selector: small.Spec.Selector, Template: small.Spec.Template}})
	nightly := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "nightly"}, Spec: batchv1.CronJobSpec{Schedule: "0 0 1 1 *",
		JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: *million.Spec.Template.DeepCopy()}}}}
	nightly.Spec.JobTemplate.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyNever
	create(t, nightly)
	start := time.Now()
	for check, says := range map[string]string{
		"workload-wrong-unit-deployment":  "cpu 1M is 1000000 cores, probably 1m",
		"workload-wrong-unit-statefulset": "memory 1m is less than 1M, probably 1Mi",
		"workload-wrong-unit-cronjob":     "probably 1m",
	} {
		evidenceSays(t, waitUndiagnosed(t, workloadIncident(check, ns), start, 6*time.Minute), says)
	}
	// The pod fits nowhere, which is what the team sees first.
	waitUndiagnosed(t, workloadIncident("workload-pod-unschedulable", ns), start, 15*time.Minute)
}

// changeSharedCheck changes a built-in check until the test ends, mostly so
// that it waits less.
func changeSharedCheck(t *testing.T, name string, change func(*kur8iov1alpha1.CheckSpec)) {
	t.Helper()
	ctx := context.Background()
	var chk kur8iov1alpha1.KuratioCheck
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: workloadsNamespace, Name: name}, &chk); err != nil {
		t.Fatal(err)
	}
	was := chk.DeepCopy()
	set := func(change func(*kur8iov1alpha1.CheckSpec)) error {
		base := chk.DeepCopy()
		change(&chk.Spec)
		return env.Client.Patch(ctx, &chk, client.MergeFrom(base))
	}
	if err := set(change); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := set(func(s *kur8iov1alpha1.CheckSpec) { *s = was.Spec }); err != nil {
			t.Errorf("setting the check %s back: %v", name, err)
		}
	})
}

// Two whole cores for a container that sleeps. On kind nothing measures the
// pods, so the test writes what metrics-server would. The checks wait an hour;
// here two minutes.
func TestWorkloadCPUUnused(t *testing.T) {
	t.Parallel()
	ns := team(t, "unused", true)
	for _, name := range []string{"workload-cpu-unused-deployment", "workload-cpu-unused-statefulset"} {
		changeSharedCheck(t, name, func(s *kur8iov1alpha1.CheckSpec) {
			s.For, s.Interval = metav1.Duration{Duration: 2 * time.Minute}, metav1.Duration{Duration: time.Minute}
		})
	}
	cores := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")}
	create(t, deployment(ns, "web", 1, asks(cores)))
	db := deployment(ns, "db", 1, asks(cores))
	create(t, &appsv1.StatefulSet{ObjectMeta: db.ObjectMeta,
		Spec: appsv1.StatefulSetSpec{Selector: db.Spec.Selector, Template: db.Spec.Template}})
	if env.Topology == topologyWorkloads {
		for _, app := range []string{"web", "db"} {
			create(t, &unstructured.Unstructured{Object: map[string]any{"apiVersion": "metrics.k8s.io/v1beta1", "kind": "PodMetrics",
				"metadata":   map[string]any{"namespace": ns, "name": app, "labels": map[string]any{"app": app}},
				"containers": []any{map[string]any{"name": "main", "usage": map[string]any{"cpu": "31250n", "memory": "400Ki"}}}}})
		}
	}
	for _, check := range []string{"workload-cpu-unused-deployment", "workload-cpu-unused-statefulset"} {
		evidenceSays(t, waitUndiagnosed(t, workloadIncident(check, ns), time.Now(), 10*time.Minute), "asks for 2 cores, uses at most 0m")
	}
}

// An application that needs 45 seconds to start, with a liveness probe that
// waits 15. It can never start, until it gets what the incident proposes.
func TestWorkloadSlowStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ns := team(t, "slow", true)
	up := corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"test", "-e", "/tmp/up"}}}
	d := deployment(ns, "java", 1, corev1.Container{
		Command:        []string{"sh", "-c", "trap 'exit 143' TERM; sleep 45 & wait $!; touch /tmp/up; sleep infinity & wait $!"},
		ReadinessProbe: &corev1.Probe{ProbeHandler: up, PeriodSeconds: 5},
		LivenessProbe:  &corev1.Probe{ProbeHandler: up, InitialDelaySeconds: 5, PeriodSeconds: 5, FailureThreshold: 2}})
	create(t, d)
	find := workloadIncident("workload-probe-restarts", ns)
	inc := waitUndiagnosed(t, find, time.Now(), 6*time.Minute)
	for _, want := range []string{"failed liveness probe", "still starting", "the liveness probe allows 15 s", "add a startupProbe",
		"periodSeconds: 10, failureThreshold: 30", "asks for none"} {
		evidenceSays(t, inc, want)
	}
	base := d.DeepCopy()
	d.Spec.Template.Spec.Containers[0].StartupProbe = &corev1.Probe{ProbeHandler: up, PeriodSeconds: 10, FailureThreshold: 30}
	if err := env.Client.Patch(ctx, d, client.StrategicMergeFrom(base)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it starts with the proposed startupProbe", 4*time.Minute, func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(d), d); err != nil {
			return false, err.Error()
		}
		s := d.Status
		return s.ObservedGeneration == d.Generation && s.UpdatedReplicas == 1 && s.Replicas == 1 && s.AvailableReplicas == 1, fmt.Sprintf("%+v", s)
	})
	waitCleared(t, find, 4*time.Minute)
}

func TestWorkloadStartupProbe(t *testing.T) {
	t.Parallel()
	ns := team(t, "startup", true)
	create(t, deployment(ns, "java", 1, corev1.Container{Command: []string{"sleep", "infinity"},
		StartupProbe: &corev1.Probe{PeriodSeconds: 5, FailureThreshold: 2,
			ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"false"}}}}}))
	inc := waitUndiagnosed(t, workloadIncident("workload-probe-restarts", ns), time.Now(), 6*time.Minute)
	evidenceSays(t, inc, "failed startup probe")
	evidenceSays(t, inc, "startupProbe: periodSeconds: 10, failureThreshold: 30")
}

// A container that works for a while and then ends. The check wants it to run
// for 5 minutes and waits an hour; here 20 seconds and 2 minutes.
func TestWorkloadRestartsOften(t *testing.T) {
	t.Parallel()
	const check = "workload-restarts-often"
	ns := team(t, "often", true)
	changeSharedCheck(t, check, func(s *kur8iov1alpha1.CheckSpec) {
		s.For, s.Interval = metav1.Duration{Duration: 2 * time.Minute}, metav1.Duration{Duration: time.Minute}
		for i := range s.Variables {
			v := &s.Variables[i]
			v.Expression = kur8iov1alpha1.CELExpression(strings.ReplaceAll(string(v.Expression), "duration('5m')", "duration('20s')"))
		}
	})
	create(t, deployment(ns, "web", 1, corev1.Container{Command: []string{"sh", "-c", "sleep 25; exit 7"}}))
	inc := waitUndiagnosed(t, workloadIncident(check, ns), time.Now(), 12*time.Minute)
	evidenceSays(t, inc, "Error exit 7")
	evidenceSays(t, inc, "ended by itself with an error")
}
