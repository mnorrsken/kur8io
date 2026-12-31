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
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// changeCheck changes a check for one test and puts it back afterwards.
func changeCheck(t *testing.T, name string, change func(*kur8iov1alpha1.CheckSpec)) {
	t.Helper()
	ctx := context.Background()
	var c kur8iov1alpha1.KuratioCheck
	if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &c); err != nil {
		t.Fatal(err)
	}
	was := c.DeepCopy()
	change(&c.Spec)
	// A patch: the controller writes the status all the time, and an update
	// would conflict with that.
	if err := env.Client.Patch(ctx, &c, client.MergeFrom(was)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &c); err == nil {
			base := c.DeepCopy()
			c.Spec = was.Spec
			_ = env.Client.Patch(ctx, &c, client.MergeFrom(base))
		}
	})
}

// changeRunbook changes a runbook for one test and puts it back afterwards.
func changeRunbook(t *testing.T, name string, change func(*kur8iov1alpha1.RunbookSpec)) {
	t.Helper()
	ctx := context.Background()
	var rb kur8iov1alpha1.KuratioRunbook
	if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &rb); err != nil {
		t.Fatal(err)
	}
	was := rb.DeepCopy()
	change(&rb.Spec)
	// A patch, as in changeCheck.
	if err := env.Client.Patch(ctx, &rb, client.MergeFrom(was)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Client.Get(ctx, client.ObjectKey{Name: name}, &rb); err == nil {
			base := rb.DeepCopy()
			rb.Spec = was.Spec
			_ = env.Client.Patch(ctx, &rb, client.MergeFrom(base))
		}
	})
}

// TestCapacityEvictions: pods write more to their emptyDir than it may hold.
// The kubelet evicts them, their ReplicaSet makes new ones, and those are
// evicted too. Kuratio reports the storm. Once it is over it deletes the
// failed pods the ReplicaSet left behind, but not a Job's. The rule's 70
// minutes and the runbook's hour are a minute here.
func TestCapacityEvictions(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	const name, storm, left = "kur8io-fault-evict", "capacity-eviction-storm", "capacity-failed-pods-left"
	labels := map[string]string{"app": name}
	limit := resource.MustParse("5Mi")
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: appsv1.DeploymentSpec{Replicas: new(int32(5)), Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{
				TerminationGracePeriodSeconds: new(int64(0)),
				Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &limit}}}},
				Containers: []corev1.Container{{Name: "writer", Image: "busybox:1.37",
					Command:      []string{"sh", "-c", "dd if=/dev/zero of=/data/f bs=1M count=20; sleep 3600"},
					VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}}}},
			}}},
	}
	if err := env.Client.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, d, client.PropagationPolicy(metav1.DeletePropagationForeground)) })
	job := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name + "-bare", Namespace: "default"},
		Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "fail",
			Image: "busybox:1.37", Command: []string{"false"}}}},
	}
	if err := env.Client.Create(ctx, job); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, job) })

	failed := func() int {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace("default"), client.MatchingLabels(labels)); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, p := range pods.Items {
			if p.Status.Phase == corev1.PodFailed {
				n++
			}
		}
		return n
	}
	eventually(t, "eviction storm reported", 10*time.Minute, func() (bool, string) {
		inc := incidentForTarget(ctx, storm, "kube-system")
		if inc == nil {
			return false, fmt.Sprintf("no incident yet, %d failed pods", failed())
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed, string(inc.Status.Phase)
	})

	// The storm ends; what is left is old after a minute.
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(d), d); err != nil {
		t.Fatal(err)
	}
	d.Spec.Replicas = new(int32(0))
	if err := env.Client.Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	changeRunbook(t, "capacity-remove-failed-pods", func(s *kur8iov1alpha1.RunbookSpec) {
		s.Steps[0].Action.RemoveFailedPods.OlderThan = metav1.Duration{Duration: time.Minute}
	})
	start := time.Now()
	changeCheck(t, left, func(s *kur8iov1alpha1.CheckSpec) {
		where := &s.Source.Kubernetes.Aggregate.Where
		*where = kur8iov1alpha1.CELExpression(strings.ReplaceAll(string(*where), "70m", "90s"))
		s.Interval = metav1.Duration{Duration: 15 * time.Second}
	})
	waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, left, "kube-system") },
		start, 8*time.Minute)
	if n := failed(); n >= 10 {
		t.Errorf("%d failed pods left", n)
	}
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(job), job); err != nil {
		t.Errorf("the failed pod without a ReplicaSet: %v", err)
	}
}

// TestCapacityNodePressure: a node reports MemoryPressure and does not get
// rid of it. Kuratio reports it and leaves the node alone. A soft eviction
// limit no node can keep makes the pressure; its grace period keeps the
// kubelet from evicting anything.
func TestCapacityNodePressure(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	node := env.Cluster + "-worker"
	defer dump(t)
	const check, config = "capacity-node-pressure", "/var/lib/kubelet/config.yaml"
	changeCheck(t, check, func(s *kur8iov1alpha1.CheckSpec) {
		s.For, s.Interval = metav1.Duration{Duration: 30 * time.Second}, metav1.Duration{Duration: 15 * time.Second}
	})
	nodeExec(t, node, "sh", "-c", fmt.Sprintf(`cp %[1]s %[1]s.fault && printf 'evictionSoft:\n  memory.available: "99.99%%%%"\n`+
		`evictionSoftGracePeriod:\n  memory.available: 2h0m0s\n' >> %[1]s && systemctl restart kubelet`, config))
	t.Cleanup(func() {
		_, _ = onNode(node, "sh", "-c", fmt.Sprintf("mv %[1]s.fault %[1]s && systemctl restart kubelet", config))
	})
	eventually(t, "pressure reported", 5*time.Minute, func() (bool, string) {
		inc := incidentFor(ctx, check, node)
		if inc == nil {
			return false, "no incident yet"
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed && strings.Contains(fmt.Sprint(inc.Status.Evidence),
			"MemoryPressure"), fmt.Sprintf("%s %v", inc.Status.Phase, inc.Status.Evidence)
	})
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: node}, &n); err != nil || n.Spec.Unschedulable {
		t.Fatalf("node cordoned %v, %v", n.Spec.Unschedulable, err)
	}
}
