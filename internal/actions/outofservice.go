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
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/fence"
)

// Fence proves that a node's watchdog has reset it (fence.Tracker).
type Fence interface {
	Prove(ctx context.Context, node *corev1.Node) fence.Proof
}

// freshNode reads the incident's node from the API server and the status of
// its Ready condition.
func (e *Executor) freshNode(ctx context.Context, req Request) (*corev1.Node, corev1.ConditionStatus, error) {
	if req.NodeName == "" {
		return nil, "", errors.New("the incident has no node")
	}
	node := &corev1.Node{}
	if err := e.Reader.Get(ctx, client.ObjectKey{Name: req.NodeName}, node); err != nil {
		return nil, "", fmt.Errorf("reading node %s: %w", req.NodeName, err)
	}
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return node, c.Status, nil
		}
	}
	return node, "", nil
}

// setTaints writes the node's taints, unless the node changed since it was
// read: then it may be back.
func (e *Executor) setTaints(ctx context.Context, node *corev1.Node, taints []corev1.Taint, dry bool) error {
	base := node.DeepCopy()
	node.Spec.Taints = taints
	if err := e.Client.Patch(ctx, node, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}),
		&client.PatchOptions{DryRun: dryRun(dry)}); err != nil {
		return fmt.Errorf("changing the taints of node %s: %w", node.Name, err)
	}
	return nil
}

// markNodeOutOfService sets the out-of-service taint on a node that is proven
// to be off. With the proof Watchdog it is not done until that is certain.
func (e *Executor) markNodeOutOfService(ctx context.Context, req Request) (Result, error) {
	p := req.Action.MarkNodeOutOfService
	if p == nil {
		return Result{}, errors.New("markNodeOutOfService parameters are missing")
	}
	node, ready, err := e.freshNode(ctx, req)
	if err != nil {
		return Result{}, err
	}
	switch {
	case ready == corev1.ConditionTrue:
		return Result{Done: true, Message: "node " + node.Name + " is Ready again"}, nil
	case ready != corev1.ConditionUnknown:
		return Result{}, fmt.Errorf("node %s is not off: its kubelet reports that it is not ready", node.Name)
	case slices.ContainsFunc(node.Spec.Taints, func(t corev1.Taint) bool { return t.Key == corev1.TaintNodeOutOfService }):
		return Result{Done: true, Message: "node " + node.Name + " already has the out-of-service taint"}, nil
	}

	why := "a human approved it as switched off"
	switch p.Proof {
	case kur8iov1alpha1.ProofApproval:
		if !req.Approved && !req.DryRun {
			return Result{}, fmt.Errorf("nobody has confirmed that node %s is off", node.Name)
		}
	case kur8iov1alpha1.ProofWatchdog:
		if e.Fence == nil {
			return Result{}, errors.New("fencing is turned off (chart value agent.fencing)")
		}
		proof := e.Fence.Prove(ctx, node)
		why = proof.Why
		switch {
		case proof.Dead:
		case req.DryRun:
			return Result{Done: true, Message: "dry run: not proven yet that node " + node.Name + " is off: " + why}, nil
		case proof.Never:
			return Result{}, fmt.Errorf("it cannot be proven that node %s is off: %s", node.Name, why)
		default:
			return Result{Message: "waiting for proof that node " + node.Name + " is off: " + why}, nil
		}
	default:
		return Result{}, fmt.Errorf("unknown proof %q", p.Proof)
	}

	now := metav1.NewTime(req.Now)
	if err := e.setTaints(ctx, node, append(slices.Clone(node.Spec.Taints), corev1.Taint{
		Key: corev1.TaintNodeOutOfService, Value: kur8iov1alpha1.OutOfServiceTaintValue,
		Effect: corev1.TaintEffectNoExecute, TimeAdded: &now,
	}), req.DryRun); err != nil {
		return Result{}, err
	}
	return Result{Done: true, Message: fmt.Sprintf("%smarked node %s as out of service: %s", prefix(req.DryRun), node.Name, why)}, nil
}

// removeOutOfServiceTaint takes Kuratio's own out-of-service taint from a node
// that is Ready.
func (e *Executor) removeOutOfServiceTaint(ctx context.Context, req Request) (Result, error) {
	node, ready, err := e.freshNode(ctx, req)
	if err != nil {
		return Result{}, err
	}
	if ready != corev1.ConditionTrue {
		return Result{}, fmt.Errorf("node %s is not Ready", node.Name)
	}
	left := slices.DeleteFunc(slices.Clone(node.Spec.Taints), func(t corev1.Taint) bool {
		return t.Key == corev1.TaintNodeOutOfService && t.Value == kur8iov1alpha1.OutOfServiceTaintValue
	})
	if len(left) == len(node.Spec.Taints) {
		return Result{Done: true, Message: "node " + node.Name + " does not have Kuratio's out-of-service taint"}, nil
	}
	if err := e.setTaints(ctx, node, left, req.DryRun); err != nil {
		return Result{}, err
	}
	return Result{Done: true, Message: prefix(req.DryRun) + "removed the out-of-service taint from node " + node.Name}, nil
}
