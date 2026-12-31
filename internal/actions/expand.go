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
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/safety"
)

// minExpandStep is the least one ExpandPVC step adds.
var minExpandStep = resource.MustParse("1Gi")

// Expansion is what ExpandPVC would do to a claim now.
type Expansion struct {
	// Size is the claim's capacity.
	Size resource.Quantity
	// Cap is the claim's max-size annotation, or the Policy's maxSize;
	// nil without either.
	Cap *resource.Quantity
	// WithinCap is true when the claim can grow without passing its cap,
	// to Next.
	WithinCap bool
	Next      resource.Quantity
	// PastCap is true when the claim is at its cap, or has none, and may
	// grow past it with approval, to Past.
	PastCap bool
	Past    resource.Quantity
	// Reason says why the claim cannot grow, or not within its cap.
	Reason string
}

// Vars is the expansion as the CEL variable `expansion` of diagnosis.when.
func (x Expansion) Vars() map[string]any {
	c := ""
	if x.Cap != nil {
		c = x.Cap.String()
	}
	return map[string]any{
		"size": x.Size.String(), "cap": c, "withinCap": x.WithinCap, "next": x.Next.String(),
		"pastCap": x.PastCap, "past": x.Past.String(), "reason": x.Reason,
	}
}

// PlanExpansion says how far a claim may grow. One step adds half its size,
// at least 1Gi; within the cap it stops at the cap. A claim cannot grow
// when it opted out, is not bound, is already being resized, or its
// StorageClass does not allow expansion. A claim that GitOps or an owner
// manages grows only with the max-size annotation, and never past it.
func PlanExpansion(ctx context.Context, r client.Reader, policy *kur8iov1alpha1.KuratioPolicy,
	pvc *corev1.PersistentVolumeClaim) (Expansion, error) {
	var x Expansion
	no := func(format string, a ...any) (Expansion, error) {
		x.WithinCap, x.PastCap, x.Reason = false, false, fmt.Sprintf(format, a...)
		return x, nil
	}
	name := pvc.Namespace + "/" + pvc.Name
	size, ok := pvc.Status.Capacity[corev1.ResourceStorage]
	if pvc.Status.Phase != corev1.ClaimBound || !ok {
		return no("claim %s is not bound", name)
	}
	x.Size = size
	if strings.EqualFold(pvc.Annotations[kur8iov1alpha1.ExpandAnnotation], "false") {
		return no("claim %s has %s: \"false\"", name, kur8iov1alpha1.ExpandAnnotation)
	}
	if req, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; ok && req.Cmp(size) > 0 {
		return no("claim %s is already being resized to %s", name, req.String())
	}
	if c := pvc.Spec.StorageClassName; c == nil || *c == "" {
		return no("claim %s has no StorageClass", name)
	}
	var sc storagev1.StorageClass
	if err := r.Get(ctx, client.ObjectKey{Name: *pvc.Spec.StorageClassName}, &sc); err != nil {
		if apierrors.IsNotFound(err) {
			return no("the StorageClass %s of claim %s does not exist", *pvc.Spec.StorageClassName, name)
		}
		return x, fmt.Errorf("reading StorageClass %s: %w", *pvc.Spec.StorageClassName, err)
	}
	if sc.AllowVolumeExpansion == nil || !*sc.AllowVolumeExpansion {
		return no("the StorageClass %s of claim %s does not allow expansion", sc.Name, name)
	}
	managed := safety.ManagedBy(&pvc.ObjectMeta)
	if s, ok := pvc.Annotations[kur8iov1alpha1.MaxSizeAnnotation]; ok {
		q, err := resource.ParseQuantity(s)
		if err != nil || q.Sign() <= 0 {
			return no("the %s annotation of claim %s is not a size: %q", kur8iov1alpha1.MaxSizeAnnotation, name, s)
		}
		x.Cap = &q
	} else if managed != "" {
		return no("claim %s is managed by %s; it is grown only with the %s annotation",
			name, managed, kur8iov1alpha1.MaxSizeAnnotation)
	} else if policy != nil && policy.Spec.VolumeExpansion.MaxSize != nil && policy.Spec.VolumeExpansion.MaxSize.Sign() > 0 {
		q := policy.Spec.VolumeExpansion.MaxSize.DeepCopy()
		x.Cap = &q
	}

	step := resource.NewQuantity(size.Value()/2, resource.BinarySI)
	if step.Cmp(minExpandStep) < 0 {
		step = &minExpandStep
	}
	x.Past = size.DeepCopy()
	x.Past.Add(*step)
	x.Past = *resource.NewQuantity(x.Past.Value(), resource.BinarySI)
	switch {
	case x.Cap != nil && size.Cmp(*x.Cap) < 0:
		x.WithinCap, x.Next = true, x.Past
		if x.Next.Cmp(*x.Cap) > 0 {
			x.Next = x.Cap.DeepCopy()
		}
		return x, nil
	case x.Cap != nil:
		x.Reason = fmt.Sprintf("claim %s is at its cap %s", name, x.Cap.String())
	default:
		x.Reason = fmt.Sprintf("claim %s has no cap: neither the %s annotation nor the Policy's volumeExpansion.maxSize",
			name, kur8iov1alpha1.MaxSizeAnnotation)
	}
	if managed != "" {
		x.Reason += fmt.Sprintf("; it is managed by %s, so it is not grown past it", managed)
		return x, nil
	}
	x.PastCap = true
	return x, nil
}

// expandPVC grows the target claim by one step, then waits until its
// capacity has reached the new size. The first round plans and writes;
// later rounds only wait. With pastCap it grows a claim at its cap (or
// with none) one step past it.
func (e *Executor) expandPVC(ctx context.Context, req Request) (Result, error) {
	t := req.Target
	if t.Kind != KindPVC {
		return Result{}, fmt.Errorf("the incident's target is a %s; ExpandPVC needs a PersistentVolumeClaim", t.Kind)
	}
	name := t.Namespace + "/" + t.Name
	var pvc corev1.PersistentVolumeClaim
	if err := e.Reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: t.Name}, &pvc); err != nil {
		if apierrors.IsNotFound(err) {
			return Result{}, fmt.Errorf("claim %s is gone", name)
		}
		return Result{}, fmt.Errorf("reading claim %s: %w", name, err)
	}
	if !req.Now.Equal(req.Started) {
		return expandProgress(&pvc, req.DryRun), nil
	}

	x, err := PlanExpansion(ctx, e.Reader, req.Policy, &pvc)
	if err != nil {
		return Result{}, err
	}
	pastCap := req.Action.ExpandPVC != nil && req.Action.ExpandPVC.PastCap
	to := x.Next
	switch {
	case pastCap && !x.PastCap:
		if x.WithinCap {
			return Result{}, fmt.Errorf("claim %s is below its cap %s; it grows without approval", name, x.Cap.String())
		}
		return Result{}, fmt.Errorf("claim %s cannot grow: %s", name, x.Reason)
	case pastCap:
		to = x.Past
	case !x.WithinCap:
		return Result{}, fmt.Errorf("claim %s cannot grow within its cap: %s", name, x.Reason)
	}
	// The resourceVersion makes the write fail if the claim changed since
	// it was planned.
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": pvc.ResourceVersion},
		"spec":     map[string]any{"resources": map[string]any{"requests": map[string]any{"storage": to.String()}}},
	})
	if err != nil {
		return Result{}, err
	}
	if err := e.Client.Patch(ctx, &pvc, client.RawPatch(types.MergePatchType, patch),
		&client.PatchOptions{DryRun: dryRun(req.DryRun)}); err != nil {
		return Result{}, fmt.Errorf("growing claim %s to %s: %w", name, to.String(), err)
	}
	msg := fmt.Sprintf("%sgrowing claim %s from %s to %s", prefix(req.DryRun), name, x.Size.String(), to.String())
	if pastCap {
		msg += ", past its cap"
	}
	return Result{Done: req.DryRun, Message: msg}, nil
}

// expandProgress is done when the claim's capacity has reached its request.
// The filesystem of some drivers grows only when a pod mounts the claim
// again; until then the step waits, and times out.
func expandProgress(pvc *corev1.PersistentVolumeClaim, dry bool) Result {
	name := pvc.Namespace + "/" + pvc.Name
	want := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	got := pvc.Status.Capacity[corev1.ResourceStorage]
	if dry || got.Cmp(want) >= 0 {
		return Result{Done: true, Message: fmt.Sprintf("claim %s has %s", name, got.String())}
	}
	var msg strings.Builder
	fmt.Fprintf(&msg, "claim %s has %s of %s", name, got.String(), want.String())
	for _, c := range pvc.Status.Conditions {
		if c.Status == corev1.ConditionTrue {
			fmt.Fprintf(&msg, "; %s", c.Type)
			if c.Message != "" {
				msg.WriteString(": " + c.Message)
			}
		}
	}
	return Result{Message: msg.String()}
}
