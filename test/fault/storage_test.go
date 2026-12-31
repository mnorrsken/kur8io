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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// The storage rules (charts/kur8io/rules/storage) on kind with the CSI
// hostpath driver (testdata/csi-hostpath.yaml), installed by the first
// test that needs it, on one worker.

const (
	csiNamespace     = "kur8io-csi"
	csiPluginPod     = "csi-hostpathplugin-0"
	csiDriverName    = "hostpath.csi.k8s.io"
	csiStorageClass  = "kur8io-hostpath"
	testFinalizer    = "kur8io.nlforge.se/fault-test"
	storageNamespace = metav1.NamespaceDefault
)

var (
	csiOnce sync.Once
	csiNode string
	csiErr  error
)

// needCSI installs the CSI hostpath driver once and returns its node.
func needCSI(ctx context.Context, t *testing.T) string {
	t.Helper()
	needTopology(t, "basic")
	csiOnce.Do(func() { csiNode, csiErr = installCSI(ctx, t) })
	if csiErr != nil {
		t.Fatalf("installing the CSI hostpath driver: %v", csiErr)
	}
	return csiNode
}

func installCSI(ctx context.Context, t *testing.T) (string, error) {
	node := workerNode(ctx, t)
	data, err := os.ReadFile("testdata/csi-hostpath.yaml")
	if err != nil {
		return "", err
	}
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(bytes.ReplaceAll(data, []byte("NODE"), []byte(node))), 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return "", err
		}
		if len(u.Object) == 0 {
			continue
		}
		if err := env.Client.Patch(ctx, u, client.Apply, client.FieldOwner("kur8io-fault"), client.ForceOwnership); err != nil {
			return "", fmt.Errorf("applying %s %s: %w", u.GetKind(), u.GetName(), err)
		}
	}
	deadline := time.Now().Add(5 * time.Minute)
	for {
		var pod corev1.Pod
		var csiNode storagev1.CSINode
		ready, registered := false, false
		if err := env.Client.Get(ctx, client.ObjectKey{Namespace: csiNamespace, Name: csiPluginPod}, &pod); err == nil {
			ready = podReady(&pod)
		}
		if err := env.Client.Get(ctx, client.ObjectKey{Name: node}, &csiNode); err == nil {
			for _, d := range csiNode.Spec.Drivers {
				registered = registered || d.Name == csiDriverName
			}
		}
		if ready && registered {
			t.Logf("CSI hostpath driver ready on %s", node)
			return node, nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("not ready after 5 minutes: pod ready %v, registered %v", ready, registered)
		}
		time.Sleep(5 * time.Second)
	}
}

// claim makes a PersistentVolumeClaim of size in class, deleted at the end
// of the test.
func claim(ctx context.Context, t *testing.T, name, class, size string) *corev1.PersistentVolumeClaim {
	t.Helper()
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: storageNamespace},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: ptr.To(class),
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)}},
		},
	}
	if err := env.Client.Create(ctx, pvc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(context.Background(), pvc) })
	return pvc
}

// volumeDeployment makes a one-pod Deployment on node that mounts claim.
func volumeDeployment(ctx context.Context, t *testing.T, name, node, claim string) *appsv1.Deployment {
	t.Helper()
	labels := map[string]string{"app": name}
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: storageNamespace},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To[int32](1),
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			// Recreate: the old pod must go before the new one mounts.
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					NodeSelector: map[string]string{corev1.LabelHostname: node},
					Containers: []corev1.Container{{Name: "pause", Image: "registry.k8s.io/pause:3.10",
						VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}}}},
					Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}},
				},
			},
		},
	}
	if err := env.Client.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = env.Client.Delete(context.Background(), d, client.PropagationPolicy(metav1.DeletePropagationForeground))
	})
	return d
}

// deploymentPods lists the pods of d.
func deploymentPods(ctx context.Context, d *appsv1.Deployment) []corev1.Pod {
	var pods corev1.PodList
	if err := env.Client.List(ctx, &pods, client.InNamespace(d.Namespace),
		client.MatchingLabels(d.Spec.Selector.MatchLabels)); err != nil {
		return nil
	}
	return pods.Items
}

// removeFinalizer takes the test's finalizer off obj, if it is still there.
func removeFinalizer(ctx context.Context, obj client.Object) {
	patch := []byte(`{"metadata":{"finalizers":null}}`)
	_ = env.Client.Patch(ctx, obj, client.RawPatch(types.MergePatchType, patch))
}

// TestStorageVolumeAttachmentNodeGone: a VolumeAttachment names a node that
// does not exist. After 10 minutes Kuratio deletes it. Its attacher is one
// no driver serves, so nothing else touches it.
func TestStorageVolumeAttachmentNodeGone(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	va := &storagev1.VolumeAttachment{
		ObjectMeta: metav1.ObjectMeta{Name: "kur8io-fault-node-gone"},
		Spec: storagev1.VolumeAttachmentSpec{Attacher: "fault.kur8io.example", NodeName: "kur8io-fault-gone-node",
			Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: ptr.To("kur8io-fault-pv")}},
	}
	if err := env.Client.Create(ctx, va); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(context.Background(), va) })
	created := time.Now()

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, vaGoneCheck, va.Name) },
		created, 15*time.Minute)
	if rem.Spec.RunbookRef != "storage-delete-stale-volumeattachment" {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	eventually(t, "VolumeAttachment gone", time.Minute, func() (bool, string) {
		err := env.Client.Get(ctx, client.ObjectKeyFromObject(va), &storagev1.VolumeAttachment{})
		return err != nil, fmt.Sprintf("%v", err)
	})
}

// TestStorageVolumeAttachmentDetachStuck: a VolumeAttachment is deleted but
// a finalizer holds it. After 10 minutes it is reported; nobody removes the
// finalizer but the test.
func TestStorageVolumeAttachmentDetachStuck(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	va := &storagev1.VolumeAttachment{
		ObjectMeta: metav1.ObjectMeta{Name: "kur8io-fault-detach-stuck", Finalizers: []string{testFinalizer}},
		Spec: storagev1.VolumeAttachmentSpec{Attacher: "fault.kur8io.example", NodeName: workerNode(ctx, t),
			Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: ptr.To("kur8io-fault-pv")}},
	}
	if err := env.Client.Create(ctx, va); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeFinalizer(context.Background(), va) })
	if err := env.Client.Delete(ctx, va); err != nil {
		t.Fatal(err)
	}
	deleted := time.Now()
	inc := waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, vaStuckCheck, va.Name) },
		deleted, 14*time.Minute)
	if !hasEvidence(inc, "finalizers", testFinalizer) {
		t.Fatalf("evidence %v does not name the finalizer", inc.Status.Evidence)
	}
}

// TestStorageStuckTerminating: a claim and a volume are deleted but held by
// a finalizer. The rules wait an hour; the test runs copies of them that
// wait a minute.
func TestStorageStuckTerminating(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "kur8io-fault-terminating", Namespace: storageNamespace,
			Finalizers: []string{testFinalizer}},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: ptr.To("kur8io-fault-none"),
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Mi")}},
		},
	}
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "kur8io-fault-terminating", Finalizers: []string{testFinalizer}},
		Spec: corev1.PersistentVolumeSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: "kur8io-fault-none",
			Capacity:         corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Mi")},
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/tmp/kur8io-fault"}},
		},
	}
	for _, obj := range []client.Object{pvc, pv} {
		if err := env.Client.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { removeFinalizer(context.Background(), obj) })
		if err := env.Client.Delete(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	deleted := time.Now()
	for _, c := range []struct{ check, target string }{{pvcStuckCheck, pvc.Name}, {pvStuckCheck, pv.Name}} {
		name := quickCopy(ctx, t, c.check)
		inc := waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, name, c.target) },
			deleted, 5*time.Minute)
		if !hasEvidence(inc, "finalizers", testFinalizer) {
			t.Fatalf("evidence %v does not name the finalizer", inc.Status.Evidence)
		}
	}
}

// TestStorageVolumeDeleteFailing: a volume of a claim that is gone should be
// deleted, but nobody can. One that is to be kept is no fault.
func TestStorageVolumeDeleteFailing(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	const check, driver = "storage-pv-delete-failing", "gone.kur8io-fault.example.com"
	quickCheck(t, check)
	volume := func(name string, policy corev1.PersistentVolumeReclaimPolicy) {
		pv := &corev1.PersistentVolume{
			ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{"pv.kubernetes.io/provisioned-by": driver}},
			Spec: corev1.PersistentVolumeSpec{
				AccessModes:                   []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				StorageClassName:              "kur8io-fault-none",
				PersistentVolumeReclaimPolicy: policy,
				Capacity:                      corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Mi")},
				ClaimRef: &corev1.ObjectReference{Kind: "PersistentVolumeClaim", APIVersion: "v1", Namespace: storageNamespace,
					Name: "kur8io-fault-gone", UID: "00000000-0000-0000-0000-000000000001"},
				PersistentVolumeSource: corev1.PersistentVolumeSource{
					CSI: &corev1.CSIPersistentVolumeSource{Driver: driver, VolumeHandle: name}},
			},
		}
		if err := env.Client.Create(ctx, pv); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.Client.Delete(ctx, pv) })
		eventually(t, name+" released", 2*time.Minute, func() (bool, string) {
			err := env.Client.Get(ctx, client.ObjectKeyFromObject(pv), pv)
			return pv.Status.Phase == corev1.VolumeReleased || pv.Status.Phase == corev1.VolumeFailed, fmt.Sprint(pv.Status.Phase, err)
		})
	}
	volume("kur8io-fault-keep", corev1.PersistentVolumeReclaimRetain)
	volume("kur8io-fault-remove", corev1.PersistentVolumeReclaimDelete)
	reported(t, check, "", "kur8io-fault-remove", driver, 3*time.Minute)
	if inc := incidentIn(t, check, "", "kur8io-fault-keep"); inc != nil {
		t.Fatalf("a volume with the policy Retain was reported: %v", inc.Status.Evidence)
	}
}

// quickCopy installs a copy of a check that waits a minute where the check
// waits an hour, deleted with its incidents at the end of the test.
func quickCopy(ctx context.Context, t *testing.T, check string) string {
	t.Helper()
	var orig kur8iov1alpha1.KuratioCheck
	if err := env.Client.Get(ctx, client.ObjectKey{Name: check}, &orig); err != nil {
		t.Fatal(err)
	}
	expr := string(orig.Spec.FaultWhen)
	if !strings.Contains(expr, "duration('1h')") {
		t.Fatalf("check %s waits no hour: %s", check, expr)
	}
	c := &kur8iov1alpha1.KuratioCheck{Name: check + "-quick", Spec: *orig.Spec.DeepCopy()}
	c.Spec.FaultWhen = kur8iov1alpha1.CELExpression(strings.ReplaceAll(expr, "duration('1h')", "duration('1m')"))
	c.Spec.Interval = metav1.Duration{Duration: 30 * time.Second}
	if err := env.Client.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_ = env.Client.Delete(ctx, c)
		_ = env.Client.DeleteAllOf(ctx, &kur8iov1alpha1.KuratioIncident{}, client.MatchingLabels{"kur8io.nlforge.se/check": c.Name})
	})
	return c.Name
}

func hasEvidence(inc *kur8iov1alpha1.KuratioIncident, name, contains string) bool {
	for _, e := range inc.Status.Evidence {
		if string(e.Name) == name && strings.Contains(e.Value, contains) {
			return true
		}
	}
	return false
}

// TestStorageProvisioningFailed: a claim asks for more than the hostpath
// driver gives (1 TiB at most). The provisioner answers with an error;
// after 10 minutes it is reported.
func TestStorageProvisioningFailed(t *testing.T) {
	ctx := context.Background()
	needCSI(ctx, t)
	defer dump(t)
	pvc := claim(ctx, t, "kur8io-fault-too-big", csiStorageClass, "2Ti")
	created := time.Now()
	waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, pvcFailedCheck, pvc.Name) },
		created, 15*time.Minute)
}

// TestStorageProvisionerHung: the provisioner hangs (SIGSTOP) while a claim
// waits. After 10 minutes Kuratio restarts the provisioner's leader pod,
// and the claim is bound.
func TestStorageProvisionerHung(t *testing.T) {
	ctx := context.Background()
	node := needCSI(ctx, t)
	defer dump(t)
	freeze(t, node, "csi-provisioner")
	frozen := time.Now()
	pvc := claim(ctx, t, "kur8io-fault-waiting", csiStorageClass, "1Mi")

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, pvcWaitingCheck, pvc.Name) },
		frozen, 18*time.Minute)
	if rem.Spec.RunbookRef != "storage-restart-provisioner" {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	eventually(t, "claim bound", 3*time.Minute, func() (bool, string) {
		var got corev1.PersistentVolumeClaim
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(pvc), &got); err != nil {
			return false, err.Error()
		}
		return got.Status.Phase == corev1.ClaimBound, string(got.Status.Phase)
	})
	waitPluginReady(ctx, t)
}

// TestStorageAttachFailing: the attacher hangs (SIGSTOP), so a new pod's
// volume never attaches. After 10 minutes it is reported.
func TestStorageAttachFailing(t *testing.T) {
	ctx := context.Background()
	node := needCSI(ctx, t)
	defer dump(t)
	freeze(t, node, "csi-attacher")
	frozen := time.Now()
	pvc := claim(ctx, t, "kur8io-fault-attach", csiStorageClass, "1Mi")
	d := volumeDeployment(ctx, t, "kur8io-fault-attach", node, pvc.Name)
	var pod string
	eventually(t, "pod scheduled", 2*time.Minute, func() (bool, string) {
		pods := deploymentPods(ctx, d)
		if len(pods) == 0 {
			return false, "no pod"
		}
		pod = pods[0].Name
		return true, pod
	})
	inc := waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, attachCheck, pod) },
		frozen, 16*time.Minute)
	if !hasEvidence(inc, "message", "attach") {
		t.Fatalf("evidence %v", inc.Status.Evidence)
	}
}

// TestStorageDriverHung: the hostpath plugin hangs (SIGSTOP). Its pod goes
// not ready, and after 5 minutes Kuratio restarts it. A pod that needs a
// mount meanwhile cannot mount (FailedMount); Kuratio does not recreate it
// while the driver's incident is open, and it starts once the driver is
// back.
func TestStorageDriverHung(t *testing.T) {
	ctx := context.Background()
	node := needCSI(ctx, t)
	defer dump(t)
	pvc := claim(ctx, t, "kur8io-fault-mount", csiStorageClass, "1Mi")
	d := volumeDeployment(ctx, t, "kur8io-fault-mount", node, pvc.Name)
	eventually(t, "pod running", 3*time.Minute, func() (bool, string) {
		pods := deploymentPods(ctx, d)
		return len(pods) == 1 && pods[0].Status.Phase == corev1.PodRunning, fmt.Sprintf("%d pods", len(pods))
	})
	var plugin corev1.Pod
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: csiNamespace, Name: csiPluginPod}, &plugin); err != nil {
		t.Fatal(err)
	}

	freeze(t, node, "hostpathplugin")
	frozen := time.Now()
	// The replacement pod needs a new mount, which hangs.
	old := deploymentPods(ctx, d)[0]
	if err := env.Client.Delete(ctx, &old, client.GracePeriodSeconds(0)); err != nil {
		t.Fatal(err)
	}

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, csiDriverCheck, csiPluginPod) },
		frozen, 12*time.Minute)
	if rem.Spec.RunbookRef != "storage-restart-csi-driver-pod" {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	eventually(t, "plugin pod replaced", 3*time.Minute, func() (bool, string) {
		var p corev1.Pod
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(&plugin), &p); err != nil {
			return false, err.Error()
		}
		return p.UID != plugin.UID, string(p.UID)
	})
	waitPluginReady(ctx, t)

	var podName string
	eventually(t, "new pod running", 6*time.Minute, func() (bool, string) {
		for _, p := range deploymentPods(ctx, d) {
			if p.UID != old.UID && p.DeletionTimestamp == nil {
				podName = p.Name
				return p.Status.Phase == corev1.PodRunning, string(p.Status.Phase)
			}
		}
		return false, "no new pod"
	})
	mount := incidentForTarget(ctx, mountCheck, podName)
	if mount == nil {
		t.Logf("pod %s mounted before its FailedMount incident opened", podName)
		return
	}
	if mount.Spec.NodeName != node {
		t.Fatalf("mount incident %s on node %q; want %s", mount.Name, mount.Spec.NodeName, node)
	}
	// A recreation, if one was tried, did not delete the pod while the
	// driver was down: its precondition skipped it.
	if ref := mount.Status.RemediationRef; ref != "" {
		var r kur8iov1alpha1.KuratioRemediation
		if err := env.Client.Get(ctx, client.ObjectKey{Name: ref}, &r); err != nil {
			t.Fatal(err)
		}
		for _, s := range r.Status.Steps {
			if s.Phase != kur8iov1alpha1.StepSkipped && s.StartTime != nil && s.StartTime.Time.Before(rem.Status.CompletionTime.Time) {
				t.Fatalf("pod recreated while the driver incident was open: %+v", s)
			}
		}
	}
	t.Logf("pod %s on %s is running; mount incident %s", podName, node, mount.Name)
}

// TestStorageDriverNotRegistered: a pod mounts a volume of a CSI driver
// that is registered on no node (a CSIDriver object with no driver behind
// it, no attach, so the kubelet goes straight to the mount). It is
// reported, and the mount rule does not recreate the pod meanwhile.
func TestStorageDriverNotRegistered(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	node := workerNode(ctx, t)
	const driver, name = "fault.kur8io.example", "kur8io-fault-unregistered"
	drv := &storagev1.CSIDriver{ObjectMeta: metav1.ObjectMeta{Name: driver},
		Spec: storagev1.CSIDriverSpec{AttachRequired: ptr.To(false)}}
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.PersistentVolumeSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: "kur8io-fault-none",
			Capacity:         corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Mi")},
			ClaimRef:         &corev1.ObjectReference{Namespace: storageNamespace, Name: name},
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{Driver: driver, VolumeHandle: name}},
		},
	}
	for _, obj := range []client.Object{drv, pv} {
		if err := env.Client.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.Client.Delete(context.Background(), obj) })
	}
	pvc := claim(ctx, t, name, "kur8io-fault-none", "1Mi")
	d := volumeDeployment(ctx, t, name, node, pvc.Name)
	started := time.Now()
	var pod corev1.Pod
	eventually(t, "pod created", 2*time.Minute, func() (bool, string) {
		pods := deploymentPods(ctx, d)
		if len(pods) == 0 {
			return false, "no pod"
		}
		pod = pods[0]
		return true, pod.Name
	})
	inc := waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, unregisteredCheck, pod.Name) },
		started, 12*time.Minute)
	if inc.Spec.NodeName != node || !hasEvidence(inc, "message", driver) {
		t.Fatalf("incident on node %q with evidence %v; want %s and the driver", inc.Spec.NodeName, inc.Status.Evidence, node)
	}
	// The mount rule's incident opens after 10 minutes; its recreation is
	// skipped, and the pod is the same.
	eventually(t, "mount incident", 8*time.Minute, func() (bool, string) {
		return incidentForTarget(ctx, mountCheck, pod.Name) != nil, "none"
	})
	time.Sleep(2 * time.Minute)
	if ref := incidentForTarget(ctx, mountCheck, pod.Name).Status.RemediationRef; ref != "" {
		var r kur8iov1alpha1.KuratioRemediation
		if err := env.Client.Get(ctx, client.ObjectKey{Name: ref}, &r); err != nil {
			t.Fatal(err)
		}
		for _, s := range r.Status.Steps {
			if s.Phase == kur8iov1alpha1.StepRunning || s.Phase == kur8iov1alpha1.StepSucceeded {
				t.Fatalf("pod recreated while its driver was not registered: %+v", s)
			}
		}
	}
	var now corev1.Pod
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(&pod), &now); err != nil || now.UID != pod.UID {
		t.Fatalf("pod %s was replaced: %v", pod.Name, err)
	}
}

// TestStorageDriverCrashLooping: a CSI controller pod (the csi-provisioner
// image, with a flag it does not know) exits at once and crash-loops. It is
// reported, detect only; the not-ready check leaves it alone, so it is not
// restarted.
func TestStorageDriverCrashLooping(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	const name = "kur8io-fault-csi-crash"
	labels := map[string]string{"app": name}
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: storageNamespace},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr.To[int32](1),
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "csi-provisioner",
					Image: "registry.k8s.io/sig-storage/csi-provisioner:v6.4.1", Args: []string{"--kur8io-fault"}}}},
			},
		},
	}
	if err := env.Client.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = env.Client.Delete(context.Background(), d, client.PropagationPolicy(metav1.DeletePropagationForeground))
	})
	started := time.Now()
	var pod corev1.Pod
	eventually(t, "pod created", 2*time.Minute, func() (bool, string) {
		pods := deploymentPods(ctx, d)
		if len(pods) == 0 {
			return false, "no pod"
		}
		pod = pods[0]
		return true, pod.Name
	})
	inc := waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, csiCrashCheck, pod.Name) },
		started, 12*time.Minute)
	if !hasEvidence(inc, "last-exit", "exit") {
		t.Fatalf("evidence %v has no last exit", inc.Status.Evidence)
	}
	if other := incidentForTarget(ctx, csiDriverCheck, pod.Name); other != nil {
		t.Fatalf("the not-ready check opened %s for a crash loop", other.Name)
	}
	var now corev1.Pod
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(&pod), &now); err != nil || now.UID != pod.UID {
		t.Fatalf("pod %s was replaced: %v", pod.Name, err)
	}
}

// TestStorageVolumeFilesystemError: a pod's local volume is an ext4
// filesystem on a loop device of a worker, mounted with errors=remount-ro.
// The test remounts it with ext4's abort option, which goes through ext4's
// error handler: the filesystem shuts down under the running pod (Linux
// 6.6 and later; read-only before) and counts the error. Kuratio reports it
// on the node, detect only, and names the pod and the volume. (kind mounts
// /sys read-only in its nodes, so ext4's sysfs trigger_fs_error is out of
// reach.)
func TestStorageVolumeFilesystemError(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	node := workerNode(ctx, t)
	const name, dir, img = "kur8io-fault-fs-error", "/mnt/kur8io-fault-fs", "/var/lib/kur8io-fault-fs.img"
	dev := nodeExec(t, node, "sh", "-c", fmt.Sprintf("truncate -s 64M %[1]s && mkfs.ext4 -q -F %[1]s && "+
		"d=$(losetup -f --show %[1]s) && mkdir -p %[2]s && mount -o errors=remount-ro $d %[2]s && echo $d", img, dir))
	t.Cleanup(func() {
		_, _ = onNode(node, "sh", "-c", fmt.Sprintf("umount %s; losetup -d %s; rm -f %s", dir, dev, img))
	})

	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: corev1.PersistentVolumeSpec{
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			StorageClassName: name,
			Capacity:         corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("32Mi")},
			ClaimRef:         &corev1.ObjectReference{Namespace: storageNamespace, Name: name},
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				Local: &corev1.LocalVolumeSource{Path: dir}},
			NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{
					Key: corev1.LabelHostname, Operator: corev1.NodeSelectorOpIn, Values: []string{node}}}}}}},
		},
	}
	if err := env.Client.Create(ctx, pv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(context.Background(), pv) })
	pvc := claim(ctx, t, name, name, "32Mi")
	d := volumeDeployment(ctx, t, name, node, pvc.Name)
	var pod corev1.Pod
	eventually(t, "pod running", 3*time.Minute, func() (bool, string) {
		pods := deploymentPods(ctx, d)
		if len(pods) != 1 {
			return false, fmt.Sprintf("%d pods", len(pods))
		}
		pod = pods[0]
		return pod.Status.Phase == corev1.PodRunning, string(pod.Status.Phase)
	})
	if inc := incidentFor(ctx, filesystemCheck, node); inc != nil && inc.Status.FaultPresent {
		t.Fatalf("incident %s before the fault", inc.Name)
	}

	nodeExec(t, node, "mount", "-o", "remount,abort", dir)
	broken := time.Now()
	if out := nodeExec(t, node, "cat", "/sys/fs/ext4/"+strings.TrimPrefix(dev, "/dev/")+"/errors_count"); out == "0" {
		t.Fatal("ext4 counted no error")
	}
	inc := waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, filesystemCheck, node) },
		broken, 4*time.Minute)
	if !hasEvidence(inc, "volumes", "pod "+string(pod.UID)+" volume "+name) {
		t.Fatalf("evidence %v does not name pod %s and volume %s", inc.Status.Evidence, pod.UID, name)
	}
}

// TestStorageVolumeNearlyFull: a claim with max-size 2Gi fills up. Kuratio
// grows it to 2Gi; once it is full again at its cap, it asks a human to
// grow it past. The hostpath driver keeps a volume as a plain folder of the
// node's disk, so the test mounts a 64M filesystem over the folder before a
// pod uses it, and grows that filesystem when the claim grows (the driver's
// part of an expansion).
func TestStorageVolumeNearlyFull(t *testing.T) {
	ctx := context.Background()
	node := needCSI(ctx, t)
	defer dump(t)
	const name, img = "kur8io-fault-full", "/var/lib/kur8io-fault-full.img"
	pvc := claim(ctx, t, name, csiStorageClass, "1Gi")
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:"2Gi"}}}`, kur8iov1alpha1.MaxSizeAnnotation)
	if err := env.Client.Patch(ctx, pvc, client.RawPatch(types.MergePatchType, patch)); err != nil {
		t.Fatal(err)
	}
	var pv corev1.PersistentVolume
	eventually(t, "claim bound", 2*time.Minute, func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(pvc), pvc); err != nil {
			return false, err.Error()
		}
		if pvc.Spec.VolumeName == "" {
			return false, string(pvc.Status.Phase)
		}
		err := env.Client.Get(ctx, client.ObjectKey{Name: pvc.Spec.VolumeName}, &pv)
		return err == nil && pv.Spec.CSI != nil, fmt.Sprint(err)
	})
	dir := "/var/lib/csi-hostpath-data/" + pv.Spec.CSI.VolumeHandle
	dev := nodeExec(t, node, "sh", "-c", fmt.Sprintf("truncate -s 64M %[1]s && mkfs.ext4 -q -F %[1]s && "+
		"d=$(losetup -f --show %[1]s) && mount $d %[2]s && echo $d", img, dir))
	t.Cleanup(func() {
		_, _ = onNode(node, "sh", "-c", fmt.Sprintf("umount %s; losetup -d %s; rm -f %s", dir, dev, img))
	})
	d := volumeDeployment(ctx, t, name, node, pvc.Name)
	eventually(t, "pod running", 3*time.Minute, func() (bool, string) {
		pods := deploymentPods(ctx, d)
		return len(pods) == 1 && pods[0].Status.Phase == corev1.PodRunning, fmt.Sprintf("%d pods", len(pods))
	})
	// Leave 2M free: about 96% used.
	fill := func(file string) {
		t.Helper()
		nodeExec(t, node, "sh", "-c", fmt.Sprintf(
			"a=$(df --output=avail -B1M %[1]s | tail -1) && dd if=/dev/zero of=%[1]s/%[2]s bs=1M count=$((a-2)) 2>&1 && sync",
			dir, file))
		t.Logf("filled: %s", nodeExec(t, node, "df", "-h", dir))
	}
	fill("fill-1")
	full := time.Now()
	find := func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, capacityCheck, name) }

	eventually(t, "claim grown to its cap", 12*time.Minute, func() (bool, string) {
		if inc := find(); inc != nil && inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed {
			t.Fatalf("incident is Undiagnosed: %s %v", inc.Status.UndiagnosedReason, inc.Status.History)
		}
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(pvc), pvc); err != nil {
			return false, err.Error()
		}
		q := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
		return q.String() == "2Gi", q.String()
	})
	// The driver's part: the volume's filesystem grows.
	nodeExec(t, node, "sh", "-c", fmt.Sprintf("truncate -s 256M %[1]s && losetup -c %[2]s && resize2fs %[2]s 2>&1",
		img, dev))
	rem := waitRemediated(ctx, t, find, full, 8*time.Minute)
	if rem.Spec.RunbookRef != "storage-expand-pvc" {
		t.Fatalf("runbook %s ran", rem.Spec.RunbookRef)
	}
	eventually(t, "incident resolved", 5*time.Minute, func() (bool, string) {
		inc := find()
		return inc != nil && inc.Status.Phase == kur8iov1alpha1.IncidentResolved, fmt.Sprint(inc != nil)
	})

	// Full again, at its cap: growing it past waits for approval.
	fill("fill-2")
	again := time.Now()
	eventually(t, "past-cap remediation awaiting approval", 10*time.Minute, func() (bool, string) {
		inc := find()
		if inc == nil || inc.Status.RemediationRef == "" || inc.Status.RemediationRef == rem.Name {
			return false, "no new remediation"
		}
		var r kur8iov1alpha1.KuratioRemediation
		if err := env.Client.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &r); err != nil {
			return false, err.Error()
		}
		if r.Spec.RunbookRef != "storage-expand-pvc-past-cap" {
			t.Fatalf("runbook %s chosen at the cap", r.Spec.RunbookRef)
		}
		return r.Status.Phase == kur8iov1alpha1.RemediationAwaitingApproval,
			fmt.Sprintf("%s %s after %s", r.Name, r.Status.Phase, time.Since(again).Round(time.Second))
	})
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(pvc), pvc); err != nil {
		t.Fatal(err)
	}
	if q := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; q.String() != "2Gi" {
		t.Fatalf("claim grew to %s without approval", q.String())
	}
}

// waitPluginReady waits for the hostpath plugin pod to be ready again.
func waitPluginReady(ctx context.Context, t *testing.T) {
	t.Helper()
	eventually(t, "CSI plugin ready", 3*time.Minute, func() (bool, string) {
		var p corev1.Pod
		if err := env.Client.Get(ctx, client.ObjectKey{Namespace: csiNamespace, Name: csiPluginPod}, &p); err != nil {
			return false, err.Error()
		}
		return podReady(&p), string(p.Status.Phase)
	})
}

// The storage checks under test.
const (
	csiDriverCheck    = "storage-csi-driver-pod-not-ready"
	csiCrashCheck     = "storage-csi-driver-pod-crash-looping"
	filesystemCheck   = "storage-volume-filesystem-error"
	mountCheck        = "storage-mount-failing"
	capacityCheck     = "storage-volume-nearly-full"
	unregisteredCheck = "storage-csi-driver-not-registered"
	attachCheck       = "storage-attach-failing"
	vaGoneCheck       = "storage-volumeattachment-node-gone"
	vaStuckCheck      = "storage-volumeattachment-detach-stuck"
	pvcWaitingCheck   = "storage-pvc-waiting-for-provisioner"
	pvcFailedCheck    = "storage-pvc-provisioning-failed"
	pvcStuckCheck     = "storage-pvc-stuck-terminating"
	pvStuckCheck      = "storage-pv-stuck-terminating"
)
