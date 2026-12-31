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
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	claimNS   = "app"
	claimName = "data"
	classExp  = "expandable"
	classNone = "fixed"
	size10    = "10Gi"
	size15    = "15Gi"
	size20    = "20Gi"
)

func classes() []client.Object {
	return []client.Object{
		&storagev1.StorageClass{Name: classExp, Provisioner: provisioner, AllowVolumeExpansion: new(true)},
		&storagev1.StorageClass{Name: classNone, Provisioner: provisioner},
	}
}

// boundClaim is a bound claim of size in StorageClass expandable.
func boundClaim(size string, change func(*corev1.PersistentVolumeClaim)) *corev1.PersistentVolumeClaim {
	q := resource.MustParse(size)
	pvc := &corev1.PersistentVolumeClaim{
		Namespace: claimNS, Name: claimName, Annotations: map[string]string{}, Labels: map[string]string{},
		Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: new(classExp),
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: q}}},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound,
			Capacity: corev1.ResourceList{corev1.ResourceStorage: q}},
	}
	if change != nil {
		change(pvc)
	}
	return pvc
}

func capPolicy(size string) *kur8iov1alpha1.KuratioPolicy {
	q := resource.MustParse(size)
	return &kur8iov1alpha1.KuratioPolicy{Spec: kur8iov1alpha1.PolicySpec{
		VolumeExpansion: kur8iov1alpha1.VolumeExpansion{MaxSize: &q}}}
}

func TestPlanExpansion(t *testing.T) {
	annotate := func(k, v string) func(*corev1.PersistentVolumeClaim) {
		return func(p *corev1.PersistentVolumeClaim) { p.Annotations[k] = v }
	}
	argo := func(p *corev1.PersistentVolumeClaim) { p.Labels["argocd.argoproj.io/instance"] = "db" }
	both := func(fs ...func(*corev1.PersistentVolumeClaim)) func(*corev1.PersistentVolumeClaim) {
		return func(p *corev1.PersistentVolumeClaim) {
			for _, f := range fs {
				f(p)
			}
		}
	}
	for _, c := range []struct {
		name      string
		policy    *kur8iov1alpha1.KuratioPolicy
		pvc       *corev1.PersistentVolumeClaim
		within    bool
		next      string
		pastCap   bool
		past      string
		reasonHas string
	}{
		{"no cap: only with approval", nil, boundClaim(size10, nil), false, "0", true, size15, "has no cap"},
		{"half its size", capPolicy(size20), boundClaim(size10, nil), true, size15, false, size15, ""},
		{"stops at the cap", capPolicy("12Gi"), boundClaim(size10, nil), true, "12Gi", false, size15, ""},
		{"at least 1Gi", capPolicy(size10), boundClaim("1Gi", nil), true, "2Gi", false, "2Gi", ""},
		{"at the cap", capPolicy(size10), boundClaim(size10, nil), false, "0", true, size15, "at its cap 10Gi"},
		{"annotation before policy", capPolicy(size10),
			boundClaim(size10, annotate(kur8iov1alpha1.MaxSizeAnnotation, "100Gi")), true, size15, false, size15, ""},
		{"opted out", capPolicy(size20), boundClaim(size10, annotate(kur8iov1alpha1.ExpandAnnotation, "false")),
			false, "0", false, "0", "expand"},
		{"class does not allow it", capPolicy(size20),
			boundClaim(size10, func(p *corev1.PersistentVolumeClaim) { p.Spec.StorageClassName = new(classNone) }),
			false, "0", false, "0", "does not allow expansion"},
		{"being resized", capPolicy(size20), boundClaim(size10, func(p *corev1.PersistentVolumeClaim) {
			p.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse(size15)
		}), false, "0", false, "0", "already being resized"},
		{"not bound", capPolicy(size20), boundClaim(size10, func(p *corev1.PersistentVolumeClaim) {
			p.Status.Phase = corev1.ClaimPending
		}), false, "0", false, "0", "not bound"},
		{"GitOps without max-size", capPolicy(size20), boundClaim(size10, argo), false, "0", false, "0",
			"managed by Argo CD"},
		{"GitOps with max-size", nil, boundClaim(size10, both(argo, annotate(kur8iov1alpha1.MaxSizeAnnotation, size20))),
			true, size15, false, size15, ""},
		{"GitOps at max-size", nil, boundClaim(size20, both(argo, annotate(kur8iov1alpha1.MaxSizeAnnotation, size20))),
			false, "0", false, "30Gi", "not grown past it"},
		{"max-size not a size", nil, boundClaim(size10, annotate(kur8iov1alpha1.MaxSizeAnnotation, "lots")),
			false, "0", false, "0", "not a size"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _ := newStorageExecutor(t, classes()...)
			x, err := PlanExpansion(context.Background(), e.Reader, c.policy, c.pvc)
			if err != nil {
				t.Fatal(err)
			}
			if x.WithinCap != c.within || x.Next.String() != c.next || x.PastCap != c.pastCap ||
				x.Past.String() != c.past || !strings.Contains(x.Reason, c.reasonHas) {
				t.Errorf("got %+v (next %s, past %s)", x, x.Next.String(), x.Past.String())
			}
		})
	}
}

func TestExpandPVC(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	target := kur8iov1alpha1.Target{Kind: KindPVC, Namespace: claimNS, Name: claimName}
	req := func(pastCap, dry bool, now time.Time) Request {
		a := kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionExpandPVC}
		if pastCap {
			a.ExpandPVC = &kur8iov1alpha1.ExpandPVCAction{PastCap: true}
		}
		return Request{Action: a, Target: target, DryRun: dry, Now: now, Started: t0, Policy: capPolicy(size20)}
	}
	get := func(t *testing.T, c client.Client) *corev1.PersistentVolumeClaim {
		t.Helper()
		var p corev1.PersistentVolumeClaim
		if err := c.Get(ctx, client.ObjectKey{Namespace: claimNS, Name: claimName}, &p); err != nil {
			t.Fatal(err)
		}
		return &p
	}

	t.Run("grows and waits for the volume", func(t *testing.T) {
		e, c := newStorageExecutor(t, append(classes(), boundClaim(size10, nil))...)
		res, err := e.Run(ctx, req(false, false, t0))
		if err != nil || res.Done || !strings.Contains(res.Message, "from 10Gi to 15Gi") {
			t.Fatalf("first round: %+v %v", res, err)
		}
		p := get(t, c)
		if q := p.Spec.Resources.Requests[corev1.ResourceStorage]; q.String() != size15 {
			t.Fatalf("request %s", q.String())
		}
		if res, err = e.Run(ctx, req(false, false, t0.Add(time.Minute))); err != nil || res.Done {
			t.Fatalf("before the resize: %+v %v", res, err)
		}
		p.Status.Capacity[corev1.ResourceStorage] = resource.MustParse(size15)
		if err := c.Status().Update(ctx, p); err != nil {
			t.Fatal(err)
		}
		if res, err = e.Run(ctx, req(false, false, t0.Add(2*time.Minute))); err != nil || !res.Done {
			t.Fatalf("after the resize: %+v %v", res, err)
		}
	})
	t.Run("dry run writes nothing", func(t *testing.T) {
		e, c := newStorageExecutor(t, append(classes(), boundClaim(size10, nil))...)
		res, err := e.Run(ctx, req(false, true, t0))
		if err != nil || !res.Done || !strings.HasPrefix(res.Message, "dry run: ") {
			t.Fatalf("%+v %v", res, err)
		}
		if q := get(t, c).Spec.Resources.Requests[corev1.ResourceStorage]; q.String() != size10 {
			t.Fatalf("request %s", q.String())
		}
	})
	t.Run("at the cap only past it", func(t *testing.T) {
		e, c := newStorageExecutor(t, append(classes(), boundClaim(size20, nil))...)
		if _, err := e.Run(ctx, req(false, false, t0)); err == nil || !strings.Contains(err.Error(), "at its cap") {
			t.Fatalf("within the cap: %v", err)
		}
		if res, err := e.Run(ctx, req(true, false, t0)); err != nil || !strings.Contains(res.Message, "past its cap") {
			t.Fatalf("past the cap: %+v %v", res, err)
		}
		if q := get(t, c).Spec.Resources.Requests[corev1.ResourceStorage]; q.String() != "30Gi" {
			t.Fatalf("request %s", q.String())
		}
	})
	t.Run("below the cap not past it", func(t *testing.T) {
		e, _ := newStorageExecutor(t, append(classes(), boundClaim(size10, nil))...)
		if _, err := e.Run(ctx, req(true, false, t0)); err == nil || !strings.Contains(err.Error(), "below its cap") {
			t.Fatalf("%v", err)
		}
	})
}
