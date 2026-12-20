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

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	vaName      = "csi-abc"
	goneNode    = "gone-1"
	provisioner = "hostpath.csi.k8s.io"
	csiNS       = "csi"
)

// newStorageExecutor is newExecutor with the field indexes the storage
// actions list by.
func newStorageExecutor(t *testing.T, objs ...client.Object) (*Executor, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithIndex(&corev1.Pod{}, "spec.nodeName", func(o client.Object) []string {
			return []string{o.(*corev1.Pod).Spec.NodeName}
		}).
		WithIndex(&coordinationv1.Lease{}, "metadata.name", func(o client.Object) []string { return []string{o.GetName()} }).
		WithIndex(&corev1.Event{}, "involvedObject.uid", func(o client.Object) []string {
			return []string{string(o.(*corev1.Event).InvolvedObject.UID)}
		}).Build()
	return &Executor{Client: c, Reader: c}, c
}

func volumeAttachment(node string) *storagev1.VolumeAttachment {
	return &storagev1.VolumeAttachment{
		Name: vaName,
		Spec: storagev1.VolumeAttachmentSpec{Attacher: provisioner, NodeName: node,
			Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: new("pv-1")}},
	}
}

func TestDeleteVolumeAttachment(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	req := func(dry bool) Request {
		return Request{Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionDeleteVolumeAttachment},
			Target: kur8iov1alpha1.Target{Kind: KindVolumeAttachment, Name: vaName}, DryRun: dry, Now: now, Started: now}
	}

	t.Run("refused while the node exists", func(t *testing.T) {
		e, c := newStorageExecutor(t, volumeAttachment("w1"), &corev1.Node{Name: "w1"})
		if _, err := e.Run(ctx, req(false)); err == nil || !strings.Contains(err.Error(), "is not stale") {
			t.Fatalf("err = %v", err)
		}
		if !exists(t, c, volumeAttachment("w1")) {
			t.Fatal("deleted")
		}
	})
	t.Run("dry run keeps it", func(t *testing.T) {
		e, c := newStorageExecutor(t, volumeAttachment(goneNode))
		res, err := e.Run(ctx, req(true))
		if err != nil || !res.Done || !strings.HasPrefix(res.Message, "dry run") || !exists(t, c, volumeAttachment(goneNode)) {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
	})
	t.Run("deleted when the node is gone", func(t *testing.T) {
		e, c := newStorageExecutor(t, volumeAttachment(goneNode))
		res, err := e.Run(ctx, req(false))
		if err != nil || !res.Done || exists(t, c, volumeAttachment(goneNode)) {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		if !strings.Contains(res.Message, "volume pv-1") {
			t.Fatalf("message: %s", res.Message)
		}
		if res, err := e.Run(ctx, req(false)); err != nil || !res.Done {
			t.Fatalf("again: %+v %v", res, err)
		}
	})
	t.Run("one being deleted is refused", func(t *testing.T) {
		va := volumeAttachment(goneNode)
		va.Finalizers = []string{"external-attacher/" + provisioner}
		e, c := newStorageExecutor(t, va)
		if err := c.Delete(ctx, va); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Run(ctx, req(false)); err == nil || !strings.Contains(err.Error(), "for a human") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("other targets are refused", func(t *testing.T) {
		e, _ := newStorageExecutor(t)
		r := req(false)
		r.Target.Kind = "Pod"
		if _, err := e.Run(ctx, r); err == nil {
			t.Fatal("no error")
		}
	})
}

func TestProvisionerLease(t *testing.T) {
	for in, want := range map[string]string{
		"rook-ceph.rbd.csi.ceph.com": "rook-ceph-rbd-csi-ceph-com",
		"example.com/nfs":            "example-com-nfs",
		"csi.":                       "csi-X",
	} {
		if got := ProvisionerLease(in); got != want {
			t.Errorf("ProvisionerLease(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRestartProvisioner(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now().Truncate(time.Second)
	owner := []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "rs", UID: "rs-1",
		Controller: new(true)}}
	claim := func(phase corev1.PersistentVolumeClaimPhase) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{Name: "data", Namespace: ns, UID: "pvc-1",
			Annotations: map[string]string{annStorageProvisioner: provisioner},
			Status:      corev1.PersistentVolumeClaimStatus{Phase: phase}}
	}
	lease := func(holder string) *coordinationv1.Lease {
		return &coordinationv1.Lease{Name: ProvisionerLease(provisioner), Namespace: csiNS,
			Spec: coordinationv1.LeaseSpec{HolderIdentity: new(holder)}}
	}
	pod := func(name, node, image string) *corev1.Pod {
		return &corev1.Pod{Name: name, Namespace: csiNS, OwnerReferences: owner,
			CreationTimestamp: metav1.NewTime(t0.Add(-time.Hour)),
			Spec:              corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Image: image}}}}
	}
	req := Request{Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionRestartProvisioner},
		Target: kur8iov1alpha1.Target{Kind: KindPVC, Namespace: ns, Name: "data"}, Now: t0, Started: t0}

	t.Run("bound claim needs nothing", func(t *testing.T) {
		e, _ := newStorageExecutor(t, claim(corev1.ClaimBound))
		if res, err := e.Run(ctx, req); err != nil || !res.Done || !strings.Contains(res.Message, "nothing to do") {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
	})
	t.Run("restarts the pod that holds the lease", func(t *testing.T) {
		leader := pod("ctrl-0", "w1", "registry.k8s.io/sig-storage/csi-provisioner:v5")
		e, c := newStorageExecutor(t, claim(corev1.ClaimPending), lease("ctrl-0"), leader,
			pod("ctrl-1", "w2", "registry.k8s.io/sig-storage/csi-provisioner:v5"))
		res, err := e.Run(ctx, req)
		if err != nil || res.Done || exists(t, c, leader) {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		later := req
		later.Now = t0.Add(10 * time.Second)
		if res, err := e.Run(ctx, later); err != nil || !res.Done {
			t.Fatalf("second round: %+v %v", res, err)
		}
	})
	t.Run("a holder named after its node: the provisioner pod there", func(t *testing.T) {
		leader := pod("nfs-ctrl-x", "cp1", "registry.k8s.io/sig-storage/csi-provisioner:v5")
		other := pod("other", "cp1", "nginx")
		e, c := newStorageExecutor(t, claim(corev1.ClaimPending), lease("cp1"), leader, other)
		if _, err := e.Run(ctx, req); err != nil || exists(t, c, leader) || !exists(t, c, other) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("refused when the provisioner answers with errors", func(t *testing.T) {
		ev := &corev1.Event{Name: "ev", Namespace: ns, Reason: "ProvisioningFailed",
			Message: "pool full", InvolvedObject: corev1.ObjectReference{UID: "pvc-1"},
			LastTimestamp: metav1.NewTime(t0.Add(-time.Minute))}
		e, _ := newStorageExecutor(t, claim(corev1.ClaimPending), lease("ctrl-0"),
			pod("ctrl-0", "w1", "csi-provisioner"), ev)
		if _, err := e.Run(ctx, req); err == nil || !strings.Contains(err.Error(), "pool full") {
			t.Fatalf("err = %v", err)
		}
		// After the restart, an error from the new leader does not fail
		// the step: the pod there now started after the step, so it is
		// done.
		later := req
		later.Started = t0.Add(-2 * time.Hour)
		if res, err := e.Run(ctx, later); err != nil || !res.Done {
			t.Fatalf("later round: %+v %v", res, err)
		}
	})
	t.Run("no lease is refused", func(t *testing.T) {
		e, _ := newStorageExecutor(t, claim(corev1.ClaimPending))
		if _, err := e.Run(ctx, req); err == nil || !strings.Contains(err.Error(), "leader election") {
			t.Fatalf("err = %v", err)
		}
	})
}
