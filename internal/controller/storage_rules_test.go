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

package controller

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/actions"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/plugins/ceph"
)

const (
	csiDriverCheck   = "storage-csi-driver-pod-not-ready"
	mountCheck       = "storage-mount-failing"
	unregisteredChk  = "storage-csi-driver-not-registered"
	vaGoneCheck      = "storage-volumeattachment-node-gone"
	vaStuckCheck     = "storage-volumeattachment-detach-stuck"
	pvcWaitingCheck  = "storage-pvc-waiting-for-provisioner"
	pvcFailedCheck   = "storage-pvc-provisioning-failed"
	pvcStuckCheck    = "storage-pvc-stuck-terminating"
	pvStuckCheck     = "storage-pv-stuck-terminating"
	attachCheck      = "storage-attach-failing"
	keyLastTimestamp = "lastTimestamp"
	keyDeletion      = "deletionTimestamp"
	registrarImage   = "registry.k8s.io/sig-storage/csi-node-driver-registrar:v2.13.0"
	keyState         = "state"
	keyIncident      = "incident"
	keyNodeName      = "nodeName"
	keySource        = "source"
	crashLoopBackOff = "CrashLoopBackOff"
	keyInvolved      = "involved"
	keyImage         = "image"
	keyTerminated    = "terminated"
	keyExitCode      = "exitCode"
	kindEvent        = "Event"
	componentKubelet = "kubelet"
	varNode          = "node"
	keyErrors        = "errors"
	csiCrashCheck    = "storage-csi-driver-pod-crash-looping"
	provisionerImage = "registry.k8s.io/sig-storage/csi-provisioner:v5.2.0"
	keyRestartCount  = "restartCount"
	varMaintenance   = "maintenanceNodes"
	claimData        = "data"
	capSize          = "20Gi"
)

// ago is testT0 minus d, as the API server writes times.
func ago(d time.Duration) string { return testT0.Add(-d).Format(time.RFC3339) }

var _ = Describe("Built-in storage rules", func() {
	ctx := context.Background()

	DescribeTable("see their fault",
		func(check string, input any, want bool) {
			checks, _ := loadRules()
			var chk *kur8iov1alpha1.Check
			for _, c := range checks {
				if c.Name == check {
					chk = c
				}
			}
			Expect(chk).NotTo(BeNil())
			vars := map[string]any{keyNow: testT0, "nodeNames": []string{"w1", "w2"}, keyInvolved: map[string]any{}}
			switch in := input.(type) {
			case aboutPod:
				vars[keyObject], vars[keyInvolved] = in.event, in.pod
			case map[string]any:
				vars[keyObject] = in
			}
			got, err := newEngine().EvalBool(ctx, engine.KindCheckKubernetes, string(chk.Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			if !want {
				return
			}
			for _, ev := range chk.Spec.Evidence {
				_, err := newEngine().EvalEvidence(ctx, engine.KindCheckKubernetes, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			}
		},
		Entry("a CSI node pod not ready for 10 minutes", csiDriverCheck,
			aboutPod{unhealthy(time.Minute), csiPod(registrarImage, 10*time.Minute, false)}, true),
		Entry("a CSI pod not ready for 2 minutes", csiDriverCheck,
			aboutPod{unhealthy(time.Minute), csiPod(registrarImage, 2*time.Minute, false)}, false),
		Entry("a CSI pod whose last failed probe is old", csiDriverCheck,
			aboutPod{unhealthy(20 * time.Minute), csiPod(registrarImage, 30*time.Minute, false)}, false),
		Entry("a pod without a CSI sidecar", csiDriverCheck,
			aboutPod{unhealthy(time.Minute), csiPod("nginx:1", 10*time.Minute, false)}, false),
		Entry("a CSI pod that is gone", csiDriverCheck, aboutPod{unhealthy(time.Minute), map[string]any{}}, false),
		Entry("a CSI pod not ready in a crash loop: the other check", csiDriverCheck,
			aboutPod{unhealthy(time.Minute), csiPod(provisionerImage, 10*time.Minute, true)}, false),
		Entry("a CSI controller pod in a crash loop", csiCrashCheck,
			aboutPod{backOff(time.Minute), csiPod(provisionerImage, 10*time.Minute, true)}, true),
		Entry("a CSI pod between two restarts of a crash loop", csiCrashCheck,
			aboutPod{backOff(time.Minute), csiPod(provisionerImage, 10*time.Minute, false)}, true),
		Entry("a CSI pod back from a crash loop", csiCrashCheck,
			aboutPod{backOff(20 * time.Minute), csiPod(provisionerImage, 10*time.Minute, false)}, false),
		Entry("a CSI pod not ready between two restarts: the other check", csiDriverCheck, aboutPod{unhealthy(time.Minute),
			func() map[string]any {
				p := csiPod(provisionerImage, 10*time.Minute, false)
				cs := p[podStatus].(map[string]any)[keyContainerStatuses].([]any)[0].(map[string]any)
				cs["lastState"].(map[string]any)[keyTerminated].(map[string]any)["finishedAt"] = ago(2 * time.Minute)
				return p
			}()}, false),
		Entry("a CSI pod that cannot pull its image", csiCrashCheck, aboutPod{func() map[string]any {
			ev := backOff(time.Minute)
			ev[keyMessage] = "Back-off pulling image \"x\""
			return ev
		}(), csiPod(provisionerImage, 10*time.Minute, true)}, false),
		Entry("a recent FailedMount", mountCheck, recentEvent(time.Minute), true),
		Entry("an old FailedMount", mountCheck, recentEvent(10*time.Minute), false),
		Entry("a recent FailedMount of a driver not registered", unregisteredChk, notRegisteredEvent(time.Minute), true),
		Entry("an old FailedMount of a driver not registered", unregisteredChk, notRegisteredEvent(10*time.Minute), false),
		Entry("a recent FailedMount for another cause", unregisteredChk, recentEvent(time.Minute), false),
		Entry("a recent FailedAttachVolume", attachCheck, recentEvent(time.Minute), true),
		Entry("a VolumeAttachment of a gone node", vaGoneCheck, volumeAttachment("gone-1", 0), true),
		Entry("a VolumeAttachment of a node that exists", vaGoneCheck, volumeAttachment("w1", 0), false),
		Entry("a VolumeAttachment of a gone node, being deleted", vaGoneCheck, volumeAttachment("gone-1", time.Minute), false),
		Entry("a VolumeAttachment deleted 20 minutes ago", vaStuckCheck, volumeAttachment("w1", 20*time.Minute), true),
		Entry("a VolumeAttachment deleted 5 minutes ago", vaStuckCheck, volumeAttachment("w1", 5*time.Minute), false),
		Entry("a VolumeAttachment not deleted", vaStuckCheck, volumeAttachment("w1", 0), false),
		Entry("a claim waiting 20 minutes, still", pvcWaitingCheck, waitingEvent(20*time.Minute, time.Minute), true),
		Entry("a claim waiting 5 minutes", pvcWaitingCheck, waitingEvent(5*time.Minute, time.Minute), false),
		Entry("a claim no longer waiting", pvcWaitingCheck, waitingEvent(20*time.Minute, 5*time.Minute), false),
		Entry("a recent ProvisioningFailed", pvcFailedCheck, recentEvent(time.Minute), true),
		Entry("a claim deleted 2 hours ago", pvcStuckCheck, deleted(2*time.Hour), true),
		Entry("a claim deleted 10 minutes ago", pvcStuckCheck, deleted(10*time.Minute), false),
		Entry("a claim not deleted", pvcStuckCheck, deleted(0), false),
		Entry("a volume deleted 2 hours ago", pvStuckCheck, deleted(2*time.Hour), true),
		Entry("a volume deleted 10 minutes ago", pvStuckCheck, deleted(10*time.Minute), false),
	)

	It("sees a volume whose filesystem failed, from the VolumeMounts probe", func() {
		checks, _ := loadRules()
		var chk *kur8iov1alpha1.Check
		for _, c := range checks {
			if c.Name == "storage-volume-filesystem-error" {
				chk = c
			}
		}
		Expect(chk).NotTo(BeNil())
		Expect(chk.Spec.Source.Node.Probe).To(Equal(kur8iov1alpha1.ProbeVolumeMounts))
		result := func(list ...any) map[string]any {
			return map[string]any{"ok": len(list) == 0, keyError: "", "volumes": int64(3), "failed": list,
				"failedCount": int64(len(list))}
		}
		vars := func(r map[string]any) map[string]any {
			return map[string]any{varResult: r, varNode: map[string]any{}, varMaintenance: []string{}}
		}
		got, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), vars(result()))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeFalse())
		// The probe failing to read the mount table is no failed volume.
		failed := result()
		failed["ok"] = false
		got, err = newEngine().EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), vars(failed))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeFalse())

		r := result(map[string]any{"mountPoint": "/var/lib/kubelet/pods/u1/volumes/kubernetes.io~csi/pvc-1/mount",
			keySource: "/dev/rbd0", "fsType": "ext4", "podUID": "u1", "volume": "pvc-1", keyReason: keyErrors,
			keyErrors: int64(2), "firstError": "2026-12-20T12:00:00Z"},
			map[string]any{"mountPoint": "/var/lib/kubelet/plugins/kubernetes.io/csi/x/abc/globalmount",
				keySource: "/dev/rbd1", "fsType": "btrfs", "podUID": "", "volume": "", keyReason: "read-only",
				keyErrors: int64(0), "firstError": ""})
		got, err = newEngine().EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), vars(r))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(BeTrue())
		evidence := map[string]string{}
		for _, ev := range chk.Spec.Evidence {
			evidence[string(ev.Name)], err = newEngine().EvalEvidence(ctx, engine.KindCheckNode, string(ev.Expression), vars(r))
			Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
		}
		Expect(evidence["volumes"]).To(Equal("pod u1 volume pvc-1 (ext4 on /dev/rbd0, errors: 2, the first at " +
			"2026-12-20T12:00:00Z), staging (btrfs on /dev/rbd1, read-only)"))
	})

	It("repairs only what the decisions allow", func() {
		_, runbooks := loadRules()
		byCheck := map[string]*kur8iov1alpha1.Runbook{}
		for _, rb := range runbooks {
			if rb.Spec.Domain != "storage" {
				continue
			}
			// Growing a claim past its cap waits for a human.
			if rb.Name == "storage-expand-pvc-past-cap" {
				Expect(rb.Spec.Risk).To(Equal(kur8iov1alpha1.RiskHigh))
				Expect(rb.Spec.Steps[0].Action.ExpandPVC.PastCap).To(BeTrue())
				continue
			}
			Expect(rb.Spec.Risk).To(Equal(kur8iov1alpha1.RiskLow), "runbook %s", rb.Name)
			for _, c := range rb.Spec.Diagnosis.Checks {
				byCheck[c] = rb
			}
		}
		Expect(byCheck).To(HaveLen(6))
		restart := byCheck["storage-ceph-daemon-down"].Spec.Steps[0].Action
		Expect(restart.Type).To(Equal(kur8iov1alpha1.ActionPlugin))
		Expect(restart.Plugin.Scope).To(Equal(kur8iov1alpha1.PluginScopeCluster))
		Expect(string(restart.Plugin.Action)).To(Equal(ceph.ActionRestartDaemon))
		Expect(byCheck["storage-volume-nearly-full"].Spec.Steps[0].Action.ExpandPVC).To(BeNil())
		Expect(byCheck[csiDriverCheck].Spec.Steps[0].Action.Type).To(Equal(kur8iov1alpha1.ActionRestartPod))
		Expect(byCheck[mountCheck].Spec.Steps[0].Action.Type).To(Equal(kur8iov1alpha1.ActionRestartPod))
		Expect(byCheck[vaGoneCheck].Spec.Steps[0].Action.Type).To(Equal(kur8iov1alpha1.ActionDeleteVolumeAttachment))
		Expect(byCheck[pvcWaitingCheck].Spec.Steps[0].Action.Type).To(Equal(kur8iov1alpha1.ActionRestartProvisioner))

		By("a driver pod in a crash loop is not restarted")
		when := string(byCheck[csiDriverCheck].Spec.Diagnosis.When)
		for crash, want := range map[string]bool{"false": true, valueTrue: false} {
			got, err := newEngine().EvalBool(ctx, engine.KindDiagnosis, when, map[string]any{
				keyIncident: map[string]any{}, "evidence": map[string]string{"crash-loop": crash}})
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want), "crash-loop %s", crash)
		}
	})
})

// aboutPod is an Event and the live pod it is about, for getInvolvedObject
// checks.
type aboutPod struct{ event, pod map[string]any }

// unhealthy is a failed readiness probe's Event, last sent age ago.
func unhealthy(age time.Duration) map[string]any {
	return map[string]any{keyMetadata: map[string]any{keyName: "ev"}, keyLastTimestamp: ago(age),
		keyMessage: "Readiness probe failed: HTTP probe failed with statuscode: 500"}
}

// backOff is a crash loop's Event, last sent age ago.
func backOff(age time.Duration) map[string]any {
	return map[string]any{keyMetadata: map[string]any{keyName: "ev"}, keyLastTimestamp: ago(age),
		keyMessage: "Back-off restarting failed container c in pod csi-node-abc_csi(1234)"}
}

// csiPod is a running pod with one container of image, not ready for
// notReady, its container in a crash loop or running.
func csiPod(image string, notReady time.Duration, crashLoop bool) map[string]any {
	state := map[string]any{keyRunning: map[string]any{"startedAt": ago(time.Hour)}}
	if crashLoop {
		state = map[string]any{"waiting": map[string]any{keyReason: crashLoopBackOff}}
	}
	return map[string]any{
		keyMetadata: map[string]any{keyName: "csi-node-abc", keyNamespace: "csi"},
		keySpec:     map[string]any{keyNodeName: "w1", "containers": []any{map[string]any{keyName: "c", keyImage: image}}},
		podStatus: map[string]any{"phase": "Running",
			keyConditions: []any{map[string]any{keyType: "Ready", podStatus: "False", "lastTransitionTime": ago(notReady)}},
			keyContainerStatuses: []any{map[string]any{keyName: "c", "ready": false, keyRestartCount: int64(4),
				keyState: state, "lastState": map[string]any{keyTerminated: map[string]any{keyReason: "Error",
					keyExitCode: int64(1)}}}}},
	}
}

// recentEvent is an Event a kubelet last sent age ago.
func recentEvent(age time.Duration) map[string]any {
	return map[string]any{keyMetadata: map[string]any{keyName: "ev"}, keyLastTimestamp: ago(age),
		keyMessage: "MountVolume.SetUp failed", keySource: map[string]any{"host": "w1"}}
}

// notRegisteredEvent is a FailedMount Event, sent age ago, for a driver
// the kubelet does not know.
func notRegisteredEvent(age time.Duration) map[string]any {
	ev := recentEvent(age)
	ev[keyMessage] = "MountVolume.MountDevice failed for volume \"pv-1\" : kubernetes.io/csi: attacher.MountDevice " +
		"failed to create newCsiDriverClient: driver name fault.example not found in the list of registered CSI drivers"
	return ev
}

// waitingEvent is an ExternalProvisioning Event first sent first ago and
// last sent last ago.
func waitingEvent(first, last time.Duration) map[string]any {
	return map[string]any{keyMetadata: map[string]any{keyName: "ev"}, "firstTimestamp": ago(first),
		keyLastTimestamp: ago(last), keyMessage: "Waiting for a volume to be created"}
}

// volumeAttachment names node; deletedAgo above zero marks it deleted then.
func volumeAttachment(node string, deletedAgo time.Duration) map[string]any {
	md := map[string]any{keyName: "csi-abc"}
	if deletedAgo > 0 {
		md[keyDeletion] = ago(deletedAgo)
		md["finalizers"] = []any{"external-attacher/hostpath-csi-k8s-io"}
	}
	return map[string]any{keyMetadata: md, keySpec: map[string]any{keyNodeName: node,
		"attacher": "hostpath.csi.k8s.io", "source": map[string]any{"persistentVolumeName": "pv-1"}}}
}

// deleted is a claim or volume deleted since ago; zero means not deleted.
func deleted(since time.Duration) map[string]any {
	md := map[string]any{keyName: "data", "finalizers": []any{"kubernetes.io/pvc-protection"}}
	if since > 0 {
		md[keyDeletion] = ago(since)
	}
	return map[string]any{keyMetadata: md, keySpec: map[string]any{
		"claimRef": map[string]any{keyNamespace: "app", keyName: "data"}}}
}

var _ = Describe("The volume capacity rule", func() {
	const capacityCheck = "storage-volume-nearly-full"
	var ctx context.Context
	BeforeEach(func() { ctx = context.Background() })

	It("sees a claim that is nearly full or fills within a day", func() {
		checks, _ := loadRules()
		var chk *kur8iov1alpha1.Check
		for _, c := range checks {
			if c.Name == capacityCheck {
				chk = c
			}
		}
		Expect(chk).NotTo(BeNil())
		Expect(chk.Spec.Source.Node.Probe).To(Equal(kur8iov1alpha1.ProbeVolumeStats))
		claim := func(used, inodes float64, fullIn int64) map[string]any {
			return map[string]any{"ok": true, keyError: "", keyKind: actions.KindPVC, keyNamespace: "app", fieldName: claimData,
				"pods": []string{"db-0"}, "capacityBytes": int64(10 << 30), "usedBytes": int64(used / 100 * (10 << 30)),
				"availableBytes": int64((100 - used) / 100 * (10 << 30)), "inodes": int64(1000),
				"inodesUsed": int64(inodes * 10), "usedPercent": used, "inodesUsedPercent": inodes, "fullInSeconds": fullIn}
		}
		for _, c := range []struct {
			result map[string]any
			fault  bool
		}{
			{claim(50, 10, -1), false},
			{claim(91, 10, -1), true},
			{claim(10, 95, -1), true},
			{claim(60, 10, 3600), true},
			{claim(40, 10, 3600), false},    // a nearly empty claim that grows fast
			{claim(60, 10, 3*86400), false}, // fills in three days
		} {
			vars := map[string]any{varResult: c.result, varNode: map[string]any{}, varMaintenance: []string{}}
			got, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(c.fault), "%v", c.result)
			if !got {
				continue
			}
			for _, ev := range chk.Spec.Evidence {
				_, err := newEngine().EvalEvidence(ctx, engine.KindCheckNode, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			}
		}
		vars := map[string]any{varResult: claim(91, 10, 5400), varNode: map[string]any{}, varMaintenance: []string{}}
		got, err := newEngine().EvalEvidence(ctx, engine.KindCheckNode, string(chk.Spec.Evidence[2].Expression), vars)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal("1h 30m"))
	})

	claimCase := 0
	DescribeTable("picks the runbook by the claim's cap",
		func(size string, annotations, labels map[string]string, want string) {
			checks, runbooks := loadRules()
			rr := &RunbookReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine()}
			for _, c := range checks {
				create(ctx, c)
			}
			for _, rb := range runbooks {
				create(ctx, rb)
				_, err := rr.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(rb)})
				Expect(err).NotTo(HaveOccurred())
			}
			claimCase++
			class := fmt.Sprintf("capacity-%d", claimCase)
			create(ctx, &storagev1.StorageClass{Name: class, Provisioner: "hostpath.csi.k8s.io",
				AllowVolumeExpansion: new(true)})
			q := resource.MustParse(size)
			pvc := &corev1.PersistentVolumeClaim{Namespace: metav1.NamespaceDefault, Name: class,
				Annotations: annotations, Labels: labels,
				Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: new(class),
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					Resources:   corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: q}}}}
			create(ctx, pvc)
			pvc.Status = corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound,
				Capacity: corev1.ResourceList{corev1.ResourceStorage: q}}
			Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())

			inc := validIncident(class)
			inc.Spec.CheckRef, inc.Spec.Domain = capacityCheck, "storage"
			inc.Spec.Target = kur8iov1alpha1.Target{Kind: actions.KindPVC, Namespace: pvc.Namespace, Name: pvc.Name}
			create(ctx, inc)
			t := metav1.NewTime(testT0)
			inc.Status = kur8iov1alpha1.IncidentStatus{Phase: kur8iov1alpha1.IncidentDetected, FaultPresent: true,
				FirstSeenTime: &t, FaultSince: &t, LastSeenTime: &t, LastCheckedTime: &t,
				History: []kur8iov1alpha1.HistoryEntry{{Time: t, Phase: kur8iov1alpha1.IncidentDetected}}}
			Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())

			ir := &IncidentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine(),
				Clock: clocktesting.NewFakePassiveClock(testT0.Add(time.Hour))}
			_, err := ir.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
			if want == "" {
				Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedNoMatch), "history: %v", inc.Status.History)
				h := inc.Status.History
				Expect(h[len(h)-1].Message).To(ContainSubstring("claim default/"+class), "the reason it cannot grow")
				return
			}
			Expect(inc.Status.Diagnosis).NotTo(BeNil(), "history: %v", inc.Status.History)
			Expect(inc.Status.Diagnosis.RunbookRef).To(Equal(want))
		},
		Entry("below its max-size", "10Gi", map[string]string{kur8iov1alpha1.MaxSizeAnnotation: capSize}, nil,
			"storage-expand-pvc"),
		Entry("at its max-size", capSize, map[string]string{kur8iov1alpha1.MaxSizeAnnotation: capSize}, nil,
			"storage-expand-pvc-past-cap"),
		Entry("no cap at all", "10Gi", nil, nil, "storage-expand-pvc-past-cap"),
		Entry("opted out", "10Gi", map[string]string{kur8iov1alpha1.ExpandAnnotation: strconv.FormatBool(false)}, nil, ""),
		Entry("Argo CD without max-size", "10Gi", nil, map[string]string{"argocd.argoproj.io/instance": "db"}, ""),
		Entry("Argo CD with max-size", "10Gi", map[string]string{kur8iov1alpha1.MaxSizeAnnotation: capSize},
			map[string]string{"argocd.argoproj.io/instance": "db"}, "storage-expand-pvc"),
	)
})

var _ = Describe("The Ceph rules", func() {
	const (
		healthCheck = "storage-ceph-health"
		daemonCheck = "storage-ceph-daemon-down"
		fullCheck   = "storage-ceph-pool-near-full"
		pgsCheck    = "storage-ceph-pgs-stuck"
	)
	ctx := context.Background()
	// The probes' results as the plugin gives them, after gRPC: numbers are
	// doubles.
	health := func(h string) map[string]any {
		return map[string]any{"health": h, "checks": []any{"OSD_DOWN"}, "messages": []any{"HEALTH_WARN OSD_DOWN: 1 osds down"}}
	}
	daemon := func(crashed bool, unsafe string) map[string]any {
		return map[string]any{evDaemon: "osd.0", "type": "osd", "up": false, "flapping": false, "in": true, "pod": "rook-ceph-osd-0-x",
			"podState": crashLoopBackOff, "crashed": crashed, "safe": unsafe == "", "unsafeReason": unsafe}
	}
	pool := func(used, active, clean, undersized float64) map[string]any {
		return map[string]any{"percentUsed": used, "pgTotal": 32.0, "pgActive": active, "pgStale": 0.0, "pgClean": clean,
			"pgUndersized": undersized, "pgDegraded": undersized}
	}
	find := func(name string) *kur8iov1alpha1.Check {
		GinkgoHelper()
		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.Check) bool { return c.Name == name })
		Expect(i).To(BeNumerically(">=", 0))
		return checks[i]
	}
	evaluate := func(chk *kur8iov1alpha1.Check, result map[string]any, maintenance ...string) (bool, map[string]string) {
		GinkgoHelper()
		vars := map[string]any{varResult: result, varNode: map[string]any{}, varMaintenance: append([]string{}, maintenance...)}
		got, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), vars)
		Expect(err).NotTo(HaveOccurred())
		evidence := map[string]string{}
		for _, ev := range chk.Spec.Evidence {
			evidence[string(ev.Name)], err = newEngine().EvalEvidence(ctx, engine.KindCheckNode, string(ev.Expression), vars)
			Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
		}
		return got, evidence
	}

	stale := pool(10, 32, 32, 0)
	stale["pgStale"] = 3.0

	DescribeTable("judge", func(check string, result map[string]any, maintenance []string, want bool) {
		got, _ := evaluate(find(check), result, maintenance...)
		Expect(got).To(Equal(want))
	},
		Entry("healthy", healthCheck, health("HEALTH_OK"), nil, false),
		Entry("a warning", healthCheck, health("HEALTH_WARN"), nil, true),
		Entry("a warning while a node is in maintenance", healthCheck, health("HEALTH_WARN"), []string{"w1"}, false),
		Entry("an error while a node is in maintenance", healthCheck, health("HEALTH_ERR"), []string{"w1"}, true),
		Entry("a pool with room", fullCheck, pool(79, 32, 32, 0), nil, false),
		Entry("a pool nearly full", fullCheck, pool(80, 32, 32, 0), nil, true),
		Entry("all groups clean", pgsCheck, pool(10, 32, 32, 0), nil, false),
		Entry("groups that only move", pgsCheck, pool(10, 32, 20, 0), nil, false),
		Entry("groups with too few copies", pgsCheck, pool(10, 32, 20, 12), nil, true),
		Entry("groups with too few copies in maintenance", pgsCheck, pool(10, 32, 20, 12), []string{"w1"}, false),
		Entry("groups no OSD reports in maintenance", pgsCheck, stale, []string{"w1"}, true),
		Entry("groups that do not serve in maintenance", pgsCheck, pool(10, 31, 20, 12), []string{"w1"}, true),
	)

	It("report a daemon that is up only between crashes", func() {
		result := daemon(true, "")
		result["up"], result["flapping"] = true, true
		fault, _ := evaluate(find(daemonCheck), result)
		Expect(fault).To(BeTrue())
		result["flapping"] = false
		fault, _ = evaluate(find(daemonCheck), result)
		Expect(fault).To(BeFalse())
	})

	It("restart a daemon only when it crashed and Ceph does without it", func() {
		_, runbooks := loadRules()
		i := slices.IndexFunc(runbooks, func(rb *kur8iov1alpha1.Runbook) bool { return rb.Name == "storage-ceph-restart-daemon" })
		Expect(i).To(BeNumerically(">=", 0))
		for _, c := range []struct {
			result map[string]any
			want   bool
		}{
			{daemon(true, ""), true},
			{daemon(false, ""), false},
			{daemon(true, "pool rbd has 31 of 32 placement groups active"), false},
		} {
			fault, evidence := evaluate(find(daemonCheck), c.result)
			Expect(fault).To(BeTrue())
			got, err := newEngine().EvalBool(ctx, engine.KindDiagnosis, string(runbooks[i].Spec.Diagnosis.When),
				map[string]any{keyIncident: map[string]any{}, "evidence": evidence, "expansion": map[string]any{}})
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(c.want), "%v", evidence)
		}
	})
})
