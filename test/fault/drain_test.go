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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// budget makes a PodDisruptionBudget and waits until it is counted.
func budget(t *testing.T, ns, name string, spec policyv1.PodDisruptionBudgetSpec) {
	t.Helper()
	ctx := context.Background()
	b := &policyv1.PodDisruptionBudget{Name: name, Namespace: ns, Spec: spec}
	if err := env.Client.Create(ctx, b); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, b) })
	eventually(t, "budget "+name+" counted", 2*time.Minute, func() (bool, string) {
		err := env.Client.Get(ctx, client.ObjectKeyFromObject(b), b)
		// The generation stays 0 on one whose pods cannot be counted.
		return err == nil && len(b.Status.Conditions) > 0,
			fmt.Sprintf("%v %+v", err, b.Status)
	})
}

// evicts says whether the API server would evict the pod, without doing it.
func evicts(t *testing.T, p *corev1.Pod) error {
	t.Helper()
	cs, err := kubernetes.NewForConfig(env.Config)
	if err != nil {
		t.Fatal(err)
	}
	return cs.PolicyV1().Evictions(p.Namespace).Evict(context.Background(), &policyv1.Eviction{
		Name: p.Name, Namespace: p.Namespace,
		DeleteOptions: &metav1.DeleteOptions{DryRun: []string{metav1.DryRunAll}}})
}

// TestNodeDrainBlocked: on a cordoned worker run a pod whose budget wants
// it healthy, a pod with two budgets, and one that may go. Kuratio reports
// the first two, the ones that the API server does not evict either.
func TestNodeDrainBlocked(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	const check, only, twice, free = "node-drain-blocked", "kur8io-fault-only", "kur8io-fault-twice", "kur8io-fault-free"
	node := env.Cluster + "-worker2"
	one, none := intstr.FromInt32(1), intstr.FromInt32(0)
	pods := map[string]*corev1.Pod{}
	for _, name := range []string{only, twice, free} {
		d := busybox(t, "default", name, 1, corev1.ResourceRequirements{}, "sleep", "3600")
		base := d.DeepCopy()
		d.Spec.Template.Spec.NodeSelector = map[string]string{corev1.LabelHostname: node}
		if err := env.Client.Patch(ctx, d, client.MergeFrom(base)); err != nil {
			t.Fatal(err)
		}
		eventually(t, name+" runs on "+node, 3*time.Minute, func() (bool, string) {
			all := deploymentPods(ctx, d)
			if len(all) != 1 || all[0].Spec.NodeName != node || all[0].Status.Phase != corev1.PodRunning {
				return false, fmt.Sprintf("%d pods", len(all))
			}
			pods[name] = &all[0]
			return true, ""
		})
	}
	selector := func(name string) *metav1.LabelSelector {
		return &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
			{Key: "app", Operator: metav1.LabelSelectorOpIn, Values: []string{name}}}}
	}
	budget(t, "default", only, policyv1.PodDisruptionBudgetSpec{MinAvailable: &one, Selector: selector(only)})
	budget(t, "default", twice+"-a", policyv1.PodDisruptionBudgetSpec{MinAvailable: &none, Selector: selector(twice)})
	budget(t, "default", twice+"-b", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one, Selector: selector(twice)})
	budget(t, "default", free, policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one, Selector: selector(free)})
	for name, blocked := range map[string]bool{only: true, twice: true, free: false} {
		if err := evicts(t, pods[name]); (err != nil) != blocked {
			t.Fatalf("evicting %s: %v", name, err)
		}
	}

	quickCheck(t, check)
	time.Sleep(45 * time.Second)
	if inc := incidentIn(t, check, "default", "kur8io-fault-"); inc != nil {
		t.Fatalf("reported with no node cordoned: %v", inc.Status.Evidence)
	}
	setUnschedulable(ctx, t, node, true)
	t.Cleanup(func() { setUnschedulable(context.Background(), t, node, false) })
	reported(t, check, "default", only, only+" wants 1 healthy, has 1", 3*time.Minute)
	reported(t, check, "default", twice, "more than one budget", 3*time.Minute)
	if inc := incidentIn(t, check, "default", free); inc != nil {
		t.Fatalf("a pod that can go was reported: %v", inc.Status.Evidence)
	}
	for name, p := range pods {
		if replaced(ctx, p) {
			t.Errorf("pod %s is gone", name)
		}
	}
}

// TestCapacityPDBBroken: in an infrastructure namespace, one budget covers a
// DaemonSet, which the API server cannot count with maxUnavailable, and two
// budgets cover the same pod.
func TestCapacityPDBBroken(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	const ns, check = "kur8io-fault-budgets", "capacity-pdb-broken"
	infraNamespace(t, ns)
	quickCheck(t, check)
	one := intstr.FromInt32(1)
	labels := map[string]string{"app": "on-each-node"}
	ds := &appsv1.DaemonSet{Name: "on-each-node", Namespace: ns, Spec: appsv1.DaemonSetSpec{
		Selector: &metav1.LabelSelector{MatchLabels: labels},
		Template: corev1.PodTemplateSpec{Labels: labels, Spec: corev1.PodSpec{TerminationGracePeriodSeconds: new(int64(0)),
			Containers: []corev1.Container{{Name: "main", Image: "busybox:1.37", Command: []string{"sleep", "3600"}}}}}}}
	if err := env.Client.Create(ctx, ds); err != nil {
		t.Fatal(err)
	}
	web := busybox(t, ns, "web", 2, corev1.ResourceRequirements{}, "sleep", "3600")
	eventually(t, "the pods run", 3*time.Minute, func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(ds), ds); err != nil {
			return false, err.Error()
		}
		err := env.Client.Get(ctx, client.ObjectKeyFromObject(web), web)
		return ds.Status.NumberReady >= 2 && web.Status.ReadyReplicas == 2, fmt.Sprint(ds.Status.NumberReady, web.Status.ReadyReplicas, err)
	})
	budget(t, ns, "on-each-node", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one, Selector: ds.Spec.Selector})
	budget(t, ns, "web-chart", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one, Selector: web.Spec.Selector})
	budget(t, ns, "web-mine", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one, Selector: web.Spec.Selector})
	if err := evicts(t, &deploymentPods(ctx, web)[0]); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Fatalf("evicting a pod with two budgets: %v", err)
	}
	reported(t, check, ns, "on-each-node", "scale", 5*time.Minute)
	reported(t, check, ns, "web-mine", "web-chart", 5*time.Minute)
	if inc := incidentIn(t, check, ns, "web-chart"); inc != nil {
		t.Fatalf("both budgets were reported: %v", inc.Status.Evidence)
	}
}
