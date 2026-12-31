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
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// quickCheck runs a check often and reports its fault after 15 seconds.
func quickCheck(t *testing.T, name string) {
	t.Helper()
	changeCheck(t, name, func(s *kur8iov1alpha1.CheckSpec) {
		s.For, s.Interval = metav1.Duration{Duration: 15 * time.Second}, metav1.Duration{Duration: 15 * time.Second}
	})
}

// infraNamespace makes a namespace for one test and adds it to the Policy's
// infrastructure namespaces.
func infraNamespace(t *testing.T, name string) {
	t.Helper()
	ctx := context.Background()
	ns := &corev1.Namespace{Name: name}
	if err := env.Client.Create(ctx, ns); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, ns) })
	setInfra := func(namespaces []string) error {
		var p kur8iov1alpha1.KuratioPolicy
		if err := env.Client.Get(ctx, client.ObjectKey{Name: kur8iov1alpha1.PolicyName}, &p); err != nil {
			return err
		}
		base := p.DeepCopy()
		p.Spec.InfraNamespaces = namespaces
		return env.Client.Patch(ctx, &p, client.MergeFrom(base))
	}
	if err := setInfra([]string{name}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = setInfra(nil) })
}

// busybox makes a Deployment of one busybox container.
func busybox(t *testing.T, ns, name string, replicas int32, res corev1.ResourceRequirements,
	command ...string) *appsv1.Deployment {
	t.Helper()
	ctx := context.Background()
	labels := map[string]string{"app": name}
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas, Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{
				TerminationGracePeriodSeconds: new(int64(0)),
				Containers:                    []corev1.Container{{Name: "main", Image: "busybox:1.37", Command: command, Resources: res}},
			}}},
	}
	if err := env.Client.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, d, client.PropagationPolicy(metav1.DeletePropagationForeground)) })
	return d
}

// reported waits until check has an incident that waits for a human, on a
// target in ns whose name starts with prefix, with want in its evidence.
func reported(t *testing.T, check, ns, prefix, want string, timeout time.Duration) {
	t.Helper()
	eventually(t, check+" reported", timeout, func() (bool, string) {
		inc := incidentIn(t, check, ns, prefix)
		if inc == nil {
			return false, "no incident yet"
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed && inc.Status.RemediationRef == "" &&
			strings.Contains(fmt.Sprint(inc.Status.Evidence), want), fmt.Sprintf("%s %v", inc.Status.Phase, inc.Status.Evidence)
	})
}

func incidentIn(t *testing.T, check, ns, prefix string) *kur8iov1alpha1.KuratioIncident {
	t.Helper()
	var list kur8iov1alpha1.KuratioIncidentList
	if err := env.Client.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	for i, inc := range list.Items {
		if inc.Spec.CheckRef == check && inc.Spec.Target.Namespace == ns && strings.HasPrefix(inc.Spec.Target.Name, prefix) {
			return &list.Items[i]
		}
	}
	return nil
}

// TestCapacitySizing: in an infrastructure namespace, one workload runs out
// of its memory limit, one waits for its CPU limit, one asks for more CPU
// than any node has. Kuratio reports each with a proposed value and changes
// none of them. The same OOM kill elsewhere is not reported.
func TestCapacitySizing(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	const ns, oom, slow, big = "kur8io-fault-infra", "eats-memory", "wants-cpu", "too-big"
	infraNamespace(t, ns)
	for _, c := range []string{"capacity-infra-oom-killed", "capacity-infra-cpu-throttled", "capacity-infra-pod-unschedulable"} {
		quickCheck(t, c)
	}
	limits := func(name corev1.ResourceName, q string) corev1.ResourceRequirements {
		return corev1.ResourceRequirements{Limits: corev1.ResourceList{name: resource.MustParse(q)}}
	}
	eat := []string{"tail", "/dev/zero"}
	made := []*appsv1.Deployment{
		busybox(t, ns, oom, 1, limits(corev1.ResourceMemory, "32Mi"), eat...),
		busybox(t, ns, slow, 1, limits(corev1.ResourceCPU, "50m"), "sh", "-c", "while :; do :; done"),
		busybox(t, ns, big, 1, corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("1000")}}, "sleep", "3600"),
	}
	busybox(t, "default", oom, 1, limits(corev1.ResourceMemory, "32Mi"), eat...)

	reported(t, "capacity-infra-pod-unschedulable", ns, big, "cpu 1000000m", 5*time.Minute)
	reported(t, "capacity-infra-cpu-throttled", ns, slow, "CPU limit of main: 75m", 5*time.Minute)
	reported(t, "capacity-infra-oom-killed", ns, oom, "memory limit of main: 48Mi", 8*time.Minute)
	if inc := incidentIn(t, "capacity-infra-oom-killed", "default", oom); inc != nil {
		t.Fatalf("an application was reported: %v", inc.Status.Evidence)
	}
	for _, d := range made {
		was := d.Generation
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(d), d); err != nil {
			t.Fatal(err)
		}
		if d.Generation != was {
			t.Fatalf("Deployment %s was changed", d.Name)
		}
	}
}

// TestCapacityQuotaBlocksPods: a ResourceQuota lets only one of two pods be
// made. Kuratio names the quota and what is missing.
func TestCapacityQuotaBlocksPods(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	const ns = "kur8io-fault-quota"
	infraNamespace(t, ns)
	quickCheck(t, "capacity-infra-quota-blocks-pods")
	q := &corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Name: "small", Namespace: ns},
		Spec: corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{corev1.ResourceRequestsCPU: resource.MustParse("10m")}}}
	if err := env.Client.Create(ctx, q); err != nil {
		t.Fatal(err)
	}
	eventually(t, "quota counted", time.Minute, func() (bool, string) {
		err := env.Client.Get(ctx, client.ObjectKeyFromObject(q), q)
		return err == nil && len(q.Status.Hard) > 0, fmt.Sprint(err)
	})
	busybox(t, ns, "web", 2, corev1.ResourceRequirements{Requests: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("10m")}}, "sleep", "3600")
	reported(t, "capacity-infra-quota-blocks-pods", ns, "web-", "raise ResourceQuota small by up to: requests.cpu=10m",
		5*time.Minute)
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(q), q); err != nil {
		t.Fatal(err)
	}
	if got := q.Spec.Hard[corev1.ResourceRequestsCPU]; got.String() != "10m" {
		t.Fatalf("the quota is now %s", got.String())
	}
}

// TestCapacityPDBBlocksDrain: an application's budget wants its only pod
// healthy. That is reported only once a node is cordoned.
func TestCapacityPDBBlocksDrain(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	const name, check = "kur8io-fault-pdb", "capacity-pdb-blocks-drain"
	quickCheck(t, check)
	d := busybox(t, "default", name, 1, corev1.ResourceRequirements{}, "sleep", "3600")
	one := intstr.FromInt32(1)
	pdb := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: policyv1.PodDisruptionBudgetSpec{MinAvailable: &one, Selector: d.Spec.Selector}}
	if err := env.Client.Create(ctx, pdb); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, pdb) })
	eventually(t, "budget counted", 2*time.Minute, func() (bool, string) {
		err := env.Client.Get(ctx, client.ObjectKeyFromObject(pdb), pdb)
		return err == nil && pdb.Status.ExpectedPods == 1 && pdb.Status.CurrentHealthy == 1, fmt.Sprintf("%v %+v", err, pdb.Status)
	})
	time.Sleep(45 * time.Second)
	if inc := incidentIn(t, check, "default", name); inc != nil {
		t.Fatalf("reported with no node cordoned: %v", inc.Status.Evidence)
	}

	node := env.Cluster + "-worker"
	cordon := func(on bool) error {
		var n corev1.Node
		if err := env.Client.Get(ctx, client.ObjectKey{Name: node}, &n); err != nil {
			return err
		}
		base := n.DeepCopy()
		n.Spec.Unschedulable = on
		return env.Client.Patch(ctx, &n, client.MergeFrom(base))
	}
	t.Cleanup(func() { _ = cordon(false) })
	if err := cordon(true); err != nil {
		t.Fatal(err)
	}
	reported(t, check, "default", name, "minAvailable 1, pods 1", 3*time.Minute)
	if inc := incidentIn(t, check, "default", name); !strings.Contains(fmt.Sprint(inc.Status.Evidence), node) {
		t.Fatalf("the cordoned node is not named: %v", inc.Status.Evidence)
	}
}
