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
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	node1 = "worker-1"
	node2 = "worker-2"
	ns    = "kube-system"
)

// allRestarted is the message of the round that finds nothing left to do.
const allRestarted = "all matching pods restarted"

var t0 = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

func controller(kind string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: "owner", UID: "u", Controller: new(true)}}
}

func pod(name, nodeName string, owners []metav1.OwnerReference, mut ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		Name: name, Namespace: ns, Labels: map[string]string{"app": "dns"}, OwnerReferences: owners,
		Spec:   corev1.PodSpec{NodeName: nodeName},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	for _, m := range mut {
		m(p)
	}
	return p
}

func newExecutor(t *testing.T, objs ...client.Object) (*Executor, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithIndex(&corev1.Pod{}, "spec.nodeName", func(o client.Object) []string {
			return []string{o.(*corev1.Pod).Spec.NodeName}
		}).Build()
	return &Executor{Client: c, Reader: c}, c
}

func exists(t *testing.T, c client.Client, obj client.Object) bool {
	t.Helper()
	err := c.Get(context.Background(), client.ObjectKeyFromObject(obj), obj)
	return err == nil
}

func restartPod(onNode *bool) kur8iov1alpha1.Action {
	return kur8iov1alpha1.Action{
		Type: kur8iov1alpha1.ActionRestartPod,
		RestartPod: &kur8iov1alpha1.RestartPodAction{
			Namespace:      ns,
			LabelSelector:  metav1.LabelSelector{MatchLabels: map[string]string{"app": "dns"}},
			OnIncidentNode: onNode,
		},
	}
}

const (
	kindPod      = "Pod"
	deletedB     = "deleted pod b; 0 left to restart"
	noController = "has no controller"
)

func restartTarget() kur8iov1alpha1.Action {
	a := restartPod(nil)
	a.RestartPod.TargetOnly = true
	return a
}

func TestRestartPod(t *testing.T) {
	ctx := context.Background()
	rs := controller("ReplicaSet")
	terminating := func(p *corev1.Pod) {
		p.DeletionTimestamp = &metav1.Time{Time: t0}
		p.Finalizers = []string{"test/hold"}
	}
	tests := []struct {
		name   string
		pods   []*corev1.Pod
		action kur8iov1alpha1.Action
		node   string
		target kur8iov1alpha1.Target
		dryRun bool
		// rounds are the messages of each call, the last one Done.
		rounds  []string
		wantErr string
		kept    []string
	}{
		{
			name:   "restarts the matching pods on the incident node, one per round",
			pods:   []*corev1.Pod{pod("a", node1, rs), pod("b", node1, rs), pod("c", node2, rs)},
			action: restartPod(nil),
			node:   node1,
			rounds: []string{"deleted pod a; 1 left to restart", deletedB, allRestarted},
			kept:   []string{"c"},
		},
		{
			name:   "restarts on every node when onIncidentNode is false",
			pods:   []*corev1.Pod{pod("a", node1, rs), pod("c", node2, rs)},
			action: restartPod(new(false)),
			rounds: []string{"deleted pod a; 1 left to restart", "deleted pod c; 0 left to restart", allRestarted},
		},
		{
			name:   "waits while a pod is terminating",
			pods:   []*corev1.Pod{pod("x", node1, rs, terminating), pod("a", node1, rs)},
			action: restartPod(nil),
			node:   node1,
			rounds: []string{"waiting for pod x to go; 1 left to restart"},
			kept:   []string{"a", "x"},
		},
		{
			name:   "dry run deletes nothing and is done in one round",
			pods:   []*corev1.Pod{pod("a", node1, rs), pod("b", node1, rs)},
			action: restartPod(nil),
			node:   node1,
			dryRun: true,
			rounds: []string{"dry run: would delete pods a, b"},
			kept:   []string{"a", "b"},
		},
		{
			name:    "refuses a pod without a controller",
			pods:    []*corev1.Pod{pod("a", node1, nil)},
			action:  restartPod(nil),
			node:    node1,
			wantErr: noController,
		},
		{
			name:    "fails when nothing matches",
			pods:    []*corev1.Pod{pod("c", node2, rs)},
			action:  restartPod(nil),
			node:    node1,
			wantErr: "no pod matches",
		},
		{
			name:   "targetOnly restarts the incident's pod and no other",
			pods:   []*corev1.Pod{pod("a", node1, rs), pod("b", node1, rs)},
			action: restartTarget(),
			node:   node1,
			target: kur8iov1alpha1.Target{Kind: kindPod, Namespace: ns, Name: "b"},
			rounds: []string{deletedB, allRestarted},
			kept:   []string{"a"},
		},
		{
			name:    "targetOnly refuses a target the selector does not match",
			pods:    []*corev1.Pod{pod("a", node1, rs), pod("z", node1, rs, func(p *corev1.Pod) { p.Labels = nil })},
			action:  restartTarget(),
			node:    node1,
			target:  kur8iov1alpha1.Target{Kind: kindPod, Namespace: ns, Name: "z"},
			wantErr: "no pod matches",
			kept:    []string{"a", "z"},
		},
		{
			name:    "targetOnly refuses a target that is not a pod",
			pods:    []*corev1.Pod{pod("a", node1, rs)},
			action:  restartTarget(),
			node:    node1,
			target:  kur8iov1alpha1.Target{Kind: "Node", Name: node1},
			wantErr: "needs a Pod target",
		},
		{
			name:   "without parameters restarts the target pod, in any namespace",
			pods:   []*corev1.Pod{pod("a", node1, rs), pod("b", node1, rs, func(p *corev1.Pod) { p.Labels = nil })},
			action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartPod},
			node:   node1,
			target: kur8iov1alpha1.Target{Kind: kindPod, Namespace: ns, Name: "b"},
			rounds: []string{deletedB, allRestarted},
			kept:   []string{"a"},
		},
		{
			name:    "without parameters refuses a target pod without a controller",
			pods:    []*corev1.Pod{pod("a", node1, nil)},
			action:  kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartPod},
			target:  kur8iov1alpha1.Target{Kind: kindPod, Namespace: ns, Name: "a"},
			wantErr: noController,
			kept:    []string{"a"},
		},
		{
			name:    "without parameters needs a Pod target",
			action:  kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartPod},
			target:  kur8iov1alpha1.Target{Kind: "Node", Name: node1},
			wantErr: "needs a Pod target",
		},
		{
			name:    "needs a node when onIncidentNode is set",
			action:  restartPod(nil),
			wantErr: "has no node",
		},
		{
			name: "refuses an empty selector",
			action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartPod,
				RestartPod: &kur8iov1alpha1.RestartPodAction{Namespace: ns, OnIncidentNode: new(false)}},
			wantErr: "labelSelector is empty",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			objs := make([]client.Object, len(tt.pods))
			for i, p := range tt.pods {
				objs[i] = p
			}
			e, c := newExecutor(t, objs...)
			started := t0.Add(time.Hour)
			req := Request{Action: tt.action, Target: tt.target, NodeName: tt.node, DryRun: tt.dryRun, Now: started, Started: started}
			for i, want := range tt.rounds {
				res, err := e.Run(ctx, req)
				if err != nil {
					t.Fatalf("round %d: %v", i, err)
				}
				if res.Message != want {
					t.Fatalf("round %d: message %q, want %q", i, res.Message, want)
				}
				last := i == len(tt.rounds)-1
				if res.Done != (last && !strings.HasPrefix(want, "waiting")) {
					t.Fatalf("round %d: done = %v", i, res.Done)
				}
				req.Now = req.Now.Add(5 * time.Second)
			}
			if tt.wantErr != "" {
				_, err := e.Run(ctx, req)
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			for _, p := range tt.pods {
				kept := exists(t, c, p.DeepCopy())
				if want := slices.Contains(tt.kept, p.Name); kept != want {
					t.Errorf("pod %s kept = %v, want %v", p.Name, kept, want)
				}
			}
		})
	}
}

func TestRolloutRestart(t *testing.T) {
	ctx := context.Background()
	dep := &appsv1.Deployment{Name: "coredns", Namespace: ns}
	action := kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRolloutRestart,
		RolloutRestart: &kur8iov1alpha1.RolloutRestartAction{Kind: "Deployment", Namespace: ns, Name: "coredns"}}

	e, c := newExecutor(t, dep.DeepCopy())
	if _, err := e.Run(ctx, Request{Action: action, Now: t0, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	var got appsv1.Deployment
	if err := c.Get(ctx, client.ObjectKeyFromObject(dep), &got); err != nil {
		t.Fatal(err)
	}
	if v := got.Spec.Template.Annotations[RestartedAtAnnotation]; v != "" {
		t.Fatalf("dry run set %s = %s", RestartedAtAnnotation, v)
	}
	if _, err := e.Run(ctx, Request{Action: action, Now: t0}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(dep), &got); err != nil {
		t.Fatal(err)
	}
	if v := got.Spec.Template.Annotations[RestartedAtAnnotation]; v != "2026-12-14T12:00:00Z" {
		t.Fatalf("%s = %q", RestartedAtAnnotation, v)
	}
	action.RolloutRestart.Name = "missing"
	if _, err := e.Run(ctx, Request{Action: action, Now: t0}); err == nil {
		t.Fatal("restarting a missing deployment succeeded")
	}
}

func TestCordon(t *testing.T) {
	ctx := context.Background()
	n := &corev1.Node{Name: node1}
	e, c := newExecutor(t, n)
	cordon := kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionCordon}

	if _, err := e.Run(ctx, Request{Action: cordon, NodeName: node1, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if exists(t, c, n); n.Spec.Unschedulable {
		t.Fatal("dry run cordoned the node")
	}
	res, err := e.Run(ctx, Request{Action: cordon, NodeName: node1})
	if err != nil || !res.Done {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	if exists(t, c, n); !n.Spec.Unschedulable {
		t.Fatal("node is not cordoned")
	}
	if res, _ := e.Run(ctx, Request{Action: cordon, NodeName: node1}); !strings.Contains(res.Message, "already") {
		t.Fatalf("second cordon: %q", res.Message)
	}
	if _, err := e.Run(ctx, Request{Action: cordon}); err == nil {
		t.Fatal("cordon without a node succeeded")
	}
}

func TestDrain(t *testing.T) {
	ctx := context.Background()
	drain := kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionDrain, Drain: &kur8iov1alpha1.DrainAction{}}
	n := func() *corev1.Node { return &corev1.Node{Name: node1} }
	emptyDir := func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "tmp", EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	}

	t.Run("evicts controller pods and leaves the rest", func(t *testing.T) {
		app := pod("app", node1, controller("ReplicaSet"))
		ds := pod("ds", node1, controller("DaemonSet"))
		mirror := pod("mirror", node1, nil, func(p *corev1.Pod) { p.Annotations = map[string]string{corev1.MirrorPodAnnotationKey: "x"} })
		done := pod("done", node1, nil, func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded })
		other := pod("other", node2, controller("ReplicaSet"))
		e, c := newExecutor(t, n(), app, ds, mirror, done, other)

		res, err := e.Run(ctx, Request{Action: drain, NodeName: node1})
		if err != nil {
			t.Fatal(err)
		}
		if res.Done {
			t.Fatal("first round reported done while pods were still listed")
		}
		if exists(t, c, app.DeepCopy()) {
			t.Fatal("app pod was not evicted")
		}
		for _, p := range []*corev1.Pod{ds, mirror, done, other} {
			if !exists(t, c, p.DeepCopy()) {
				t.Errorf("pod %s was evicted", p.Name)
			}
		}
		node := n()
		if exists(t, c, node); !node.Spec.Unschedulable {
			t.Fatal("node is not cordoned")
		}
		if res, err = e.Run(ctx, Request{Action: drain, NodeName: node1}); err != nil || !res.Done {
			t.Fatalf("second round = %+v, %v", res, err)
		}
	})

	// The fake client ignores dry run on evictions, so that pods stay is
	// tested against a real API server in the controller suite.
	t.Run("dry run does not cordon and is done in one round", func(t *testing.T) {
		e, c := newExecutor(t, n(), pod("app", node1, controller("ReplicaSet")))
		res, err := e.Run(ctx, Request{Action: drain, NodeName: node1, DryRun: true})
		if err != nil || !res.Done || !strings.Contains(res.Message, "would evict 1 pods") {
			t.Fatalf("Run = %+v, %v", res, err)
		}
		if node := n(); exists(t, c, node) && node.Spec.Unschedulable {
			t.Fatal("dry run cordoned the node")
		}
	})

	refusals := []struct {
		name    string
		pod     *corev1.Pod
		wantErr string
	}{
		{"pod without controller", pod("bare", node1, nil), "has no controller"},
		{"emptyDir data", pod("cache", node1, controller("ReplicaSet"), emptyDir), "emptyDir"},
	}
	for _, tt := range refusals {
		t.Run("refuses "+tt.name, func(t *testing.T) {
			e, _ := newExecutor(t, n(), tt.pod)
			_, err := e.Run(ctx, Request{Action: drain, NodeName: node1})
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}

	t.Run("deleteEmptyDirData allows emptyDir pods", func(t *testing.T) {
		e, _ := newExecutor(t, n(), pod("cache", node1, controller("ReplicaSet"), emptyDir))
		a := drain
		a.Drain = &kur8iov1alpha1.DrainAction{DeleteEmptyDirData: true}
		if _, err := e.Run(ctx, Request{Action: a, NodeName: node1}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNodeSide(t *testing.T) {
	e, _ := newExecutor(t)
	_, err := e.Run(context.Background(), Request{Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartSystemdUnit}})
	if !errors.Is(err, ErrNodeSide) {
		t.Fatalf("err = %v, want ErrNodeSide", err)
	}
	if !NodeSide(kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartSystemdUnit}) ||
		NodeSide(kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionDrain}) {
		t.Fatal("NodeSide is wrong")
	}
	plugin := func(scope kur8iov1alpha1.PluginScope) kur8iov1alpha1.Action {
		return kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionPlugin,
			Plugin: &kur8iov1alpha1.PluginAction{Plugin: "p", Action: "A", Scope: scope}}
	}
	if !NodeSide(plugin(kur8iov1alpha1.PluginScopeNode)) || !NodeSide(plugin("")) ||
		NodeSide(plugin(kur8iov1alpha1.PluginScopeCluster)) {
		t.Fatal("NodeSide is wrong for plugin actions")
	}
}

func TestControlPlaneComponent(t *testing.T) {
	tests := []struct {
		ns     string
		labels map[string]string
		want   bool
	}{
		{metav1.NamespaceSystem, map[string]string{"tier": "control-plane", "component": "kube-apiserver"}, true},
		{metav1.NamespaceSystem, map[string]string{"component": "etcd"}, true},
		{metav1.NamespaceSystem, map[string]string{"k8s-app": "kube-dns"}, false},
		{"default", map[string]string{"tier": "control-plane"}, false},
	}
	for _, tt := range tests {
		if got := ControlPlaneComponent(tt.ns, tt.labels); got != tt.want {
			t.Errorf("ControlPlaneComponent(%s, %v) = %v, want %v", tt.ns, tt.labels, got, tt.want)
		}
	}
}
