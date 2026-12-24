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
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/fence"
)

type fakeFence struct{ proof fence.Proof }

func (f fakeFence) Prove(context.Context, *corev1.Node) fence.Proof { return f.proof }

const (
	taintKey = corev1.TaintNodeOutOfService
	approval = kur8iov1alpha1.ProofApproval
	dog      = kur8iov1alpha1.ProofWatchdog
)

func taintedNode(ready corev1.ConditionStatus, taints ...corev1.Taint) *corev1.Node {
	n := &corev1.Node{Name: node1, Spec: corev1.NodeSpec{Taints: append([]corev1.Taint{
		{Key: "node.kubernetes.io/unreachable", Effect: corev1.TaintEffectNoExecute}}, taints...)}}
	if ready != "" {
		n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}}
	}
	return n
}

func taintsOf(t *testing.T, c client.Client) (out []string) {
	t.Helper()
	var n corev1.Node
	if err := c.Get(t.Context(), client.ObjectKey{Name: node1}, &n); err != nil {
		t.Fatal(err)
	}
	for _, x := range n.Spec.Taints {
		out = append(out, strings.TrimPrefix(x.Key, "node.kubernetes.io/")+"="+x.Value)
	}
	return out
}

func TestMarkNodeOutOfService(t *testing.T) {
	const marked = "out-of-service=kur8io"
	medik8s := corev1.Taint{Key: taintKey, Value: "nodeshutdown", Effect: corev1.TaintEffectNoExecute}
	off := fakeFence{fence.Proof{Dead: true, Why: "reset"}}
	for _, tt := range []struct {
		name  string
		node  *corev1.Node
		proof kur8iov1alpha1.OutOfServiceProof
		fence Fence
		// approved and dry are of the Remediation.
		approved, dry bool
		done, marked  bool
		message, err  string
	}{
		{name: "approved", node: taintedNode("Unknown"), proof: approval, approved: true, done: true, marked: true, message: "a human approved"},
		{name: "nobody approved", node: taintedNode("Unknown"), proof: approval, fence: off, err: "nobody has confirmed"},
		{name: "approved, dry run", node: taintedNode("Unknown"), proof: approval, dry: true, done: true, message: "dry run: marked"},
		{name: "proven", node: taintedNode("Unknown"), proof: dog, fence: off, done: true, marked: true, message: "reset"},
		{name: "proven, dry run", node: taintedNode("Unknown"), proof: dog, fence: off, dry: true, done: true, message: "dry run: marked"},
		{name: "an approval is not the watchdog's proof", node: taintedNode("Unknown"), proof: dog, approved: true,
			fence: fakeFence{fence.Proof{Why: "silent for 1m"}}, message: "waiting for proof that node worker-1 is off: silent for 1m"},
		{name: "never proven", node: taintedNode("Unknown"), proof: dog, fence: fakeFence{fence.Proof{Never: true, Why: "no Lease"}}, err: "no Lease"},
		{name: "not proven, dry run", node: taintedNode("Unknown"), proof: dog, dry: true,
			fence: fakeFence{fence.Proof{Why: "x"}}, done: true, message: "dry run: not proven yet"},
		{name: "fencing is off", node: taintedNode("Unknown"), proof: dog, approved: true, err: "fencing is turned off"},
		{name: "the node is back", node: taintedNode("True"), proof: approval, approved: true, done: true, message: "Ready again"},
		{name: "the kubelet reports a fault", node: taintedNode("False"), proof: approval, approved: true, err: "is not off"},
		{name: "no Ready condition", node: taintedNode(""), proof: dog, fence: off, err: "is not off"},
		{name: "Medik8s was first", node: taintedNode("Unknown", medik8s), proof: approval, approved: true, done: true, message: "already has"},
		{name: "no proof named", node: taintedNode("Unknown"), approved: true, fence: off, err: "unknown proof"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, c := newExecutor(t, tt.node)
			e.Fence = tt.fence
			before := taintsOf(t, c)
			res, err := e.Run(t.Context(), Request{NodeName: node1, DryRun: tt.dry, Approved: tt.approved, Now: t0, Started: t0,
				Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionMarkNodeOutOfService,
					MarkNodeOutOfService: &kur8iov1alpha1.MarkNodeOutOfServiceAction{Proof: tt.proof}}})
			if (err != nil) != (tt.err != "") || (err != nil && !strings.Contains(err.Error(), tt.err)) {
				t.Fatalf("err = %v, want %q", err, tt.err)
			}
			if res.Done != tt.done || !strings.Contains(res.Message, tt.message) {
				t.Fatalf("got %+v", res)
			}
			want := before
			if tt.marked {
				want = append(want, marked)
			}
			if got := taintsOf(t, c); !slices.Equal(got, want) {
				t.Fatalf("taints %v, want %v", got, want)
			}
		})
	}
}

// changing changes the node after each read, as a kubelet that comes back.
type changing struct {
	client.Reader
	c client.Client
}

func (r changing) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.Reader.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	n := obj.DeepCopyObject().(*corev1.Node)
	n.Labels = map[string]string{"back": "true"}
	return r.c.Update(ctx, n)
}

func TestMarkNodeThatComesBack(t *testing.T) {
	e, c := newExecutor(t, taintedNode("Unknown"))
	e.Reader = changing{e.Reader, c}
	_, err := e.Run(t.Context(), Request{NodeName: node1, Approved: true, Now: t0, Started: t0,
		Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionMarkNodeOutOfService,
			MarkNodeOutOfService: &kur8iov1alpha1.MarkNodeOutOfServiceAction{Proof: kur8iov1alpha1.ProofApproval}}})
	if err == nil || len(taintsOf(t, c)) != 1 {
		t.Fatalf("err = %v, taints %v", err, taintsOf(t, c))
	}
}

func TestRemoveOutOfServiceTaint(t *testing.T) {
	own := corev1.Taint{Key: taintKey, Value: kur8iov1alpha1.OutOfServiceTaintValue, Effect: corev1.TaintEffectNoExecute}
	other := corev1.Taint{Key: taintKey, Value: "nodeshutdown", Effect: corev1.TaintEffectNoExecute}
	for _, tt := range []struct {
		name string
		node *corev1.Node
		dry  bool
		left int
		err  bool
	}{
		{"back", taintedNode("True", own), false, 1, false},
		{"dry run", taintedNode("True", own), true, 2, false},
		{"set by another", taintedNode("True", other), false, 2, false},
		{"no taint", taintedNode("True"), false, 1, false},
		{"still away", taintedNode("Unknown", own), false, 2, true},
		{"not ready", taintedNode("False", own), false, 2, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, c := newExecutor(t, tt.node)
			res, err := e.Run(t.Context(), Request{NodeName: node1, DryRun: tt.dry, Now: t0, Started: t0.Add(-time.Second),
				Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRemoveOutOfServiceTaint}})
			if (err != nil) != tt.err || res.Done == tt.err {
				t.Fatalf("%+v, %v", res, err)
			}
			if got := taintsOf(t, c); len(got) != tt.left {
				t.Fatalf("taints %v", got)
			}
		})
	}
}
