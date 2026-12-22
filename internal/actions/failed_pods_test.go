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

package actions

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

func TestRemoveFailedPods(t *testing.T) {
	ctx := context.Background()
	failed := func(ago time.Duration) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			p.CreationTimestamp = metav1.NewTime(t0.Add(-48 * time.Hour))
			p.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Conditions: []corev1.PodCondition{
				{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(t0.Add(-ago))}}}
		}
	}
	old := failed(2 * time.Hour)
	rs := controller("ReplicaSet")
	build := func(pods ...*corev1.Pod) (*Executor, client.Client) {
		t.Helper()
		s := runtime.NewScheme()
		if err := clientgoscheme.AddToScheme(s); err != nil {
			t.Fatal(err)
		}
		b := fake.NewClientBuilder().WithScheme(s).WithIndex(&corev1.Pod{}, "status.phase", func(o client.Object) []string {
			return []string{string(o.(*corev1.Pod).Status.Phase)}
		})
		for _, p := range pods {
			b = b.WithObjects(p)
		}
		c := b.Build()
		return &Executor{Client: c, Reader: c}, c
	}
	left := func(c client.Client) []string {
		t.Helper()
		var list corev1.PodList
		if err := c.List(ctx, &list); err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(list.Items))
		for _, p := range list.Items {
			names = append(names, p.Name)
		}
		slices.Sort(names)
		return names
	}
	req := Request{Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRemoveFailedPods}, Now: t0, Started: t0}

	finished := pod("finished-late", node1, rs, old)
	finished.Status.ContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(t0.Add(-time.Minute))}}}}
	e, c := build(pod("evicted", node1, rs, old), pod("recent", node1, rs, failed(30*time.Minute)), finished,
		pod("running", node1, rs), pod("job", node1, controller("Job"), old), pod("bare", node1, nil, old),
		pod("daemon", node1, controller("DaemonSet"), old),
		pod("succeeded", node1, rs, old, func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }))
	req.DryRun = true
	res, err := e.Run(ctx, req)
	if err != nil || !res.Done || res.Message != "dry run: would delete 1 failed pods: kube-system/evicted" || len(left(c)) != 8 {
		t.Fatalf("dry run: %+v %v, left %v", res, err, left(c))
	}
	req.DryRun = false
	if res, err = e.Run(ctx, req); err != nil || !res.Done {
		t.Fatalf("%+v %v", res, err)
	}
	if got := strings.Join(left(c), " "); got != "bare daemon finished-late job recent running succeeded" {
		t.Fatalf("left: %s", got)
	}
	if res, err = e.Run(ctx, req); err != nil || !res.Done || !strings.Contains(res.Message, "no failed pod") {
		t.Fatalf("nothing left: %+v %v", res, err)
	}

	// More than one step deletes: the oldest go first.
	many := make([]*corev1.Pod, 0, MaxFailedPods+2)
	for i := range MaxFailedPods + 2 {
		many = append(many, pod(fmt.Sprintf("p%03d", i), node1, rs, failed(2*time.Hour+time.Duration(i)*time.Minute)))
	}
	e, c = build(many...)
	if res, err = e.Run(ctx, req); err != nil || !strings.Contains(res.Message, "2 left for the next run") {
		t.Fatalf("%+v %v", res, err)
	}
	if got := strings.Join(left(c), " "); got != "p000 p001" {
		t.Fatalf("left: %s", got)
	}
}
