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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
)

const (
	imageDiskCheck = "capacity-image-filesystem-filling"
	nodeDiskCheck  = "capacity-node-filesystem-filling"
	logsCheck      = "capacity-container-logs-large"
	capacityDomain = "capacity"
	keyUsedPercent = "usedPercent"
	keyContainer   = "container"
	keyTransition  = "lastTransitionTime"
	pressureCheck  = "capacity-node-pressure"
	stormCheck     = "capacity-eviction-storm"
	leftoverCheck  = "capacity-failed-pods-left"
	kernelCheck    = "capacity-kernel-limit-near"
	clockCheck     = "capacity-clock-not-synchronized"
)

var _ = Describe("The capacity rules", func() {
	ctx := context.Background()
	disk := func(used, inodes float64, fullIn int64) map[string]any {
		return map[string]any{"capacityBytes": int64(100 << 30), "availableBytes": int64((100 - used) / 100 * (100 << 30)),
			keyUsedPercent: used, "inodes": int64(1000), "inodesUsedPercent": inodes, "fullInSeconds": fullIn}
	}
	disks := func(shared bool, node, image map[string]any) map[string]any {
		return map[string]any{"ok": true, keyError: "", "shared": shared, keyNode: node, keyImage: image,
			"journalBytes": int64(700 << 20), "largestLogs": []string{"app/web-1 120Mi"}}
	}
	fine := disk(50, 10, -1)
	conntrack := func(used float64) map[string]any {
		return map[string]any{"limits": []any{
			map[string]any{keyName: "files", "used": int64(1), "max": int64(1000), keyUsedPercent: 0.1, "sysctl": "fs.file-max",
				"proposed": int64(2000)},
			map[string]any{keyName: "conntrack", "used": int64(used), "max": int64(100), keyUsedPercent: used,
				"sysctl": "net.netfilter.nf_conntrack_max", "proposed": int64(200)}}}
	}
	clock := func(unit, state string, offset float64) map[string]any {
		return map[string]any{"unit": unit, "unitState": state, "synchronized": true, "servers": int64(2),
			"offsetSeconds": offset}
	}

	DescribeTable("see their fault",
		func(check string, result map[string]any, want bool) {
			checks, _ := loadRules()
			i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == check })
			Expect(i).To(BeNumerically(">=", 0))
			vars := map[string]any{varResult: result, varNode: map[string]any{}, varMaintenance: []string{}}
			got, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(checks[i].Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			for _, ev := range checks[i].Spec.Evidence {
				_, err := newEngine().EvalEvidence(ctx, engine.KindCheckNode, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			}
		},
		Entry("images' disk 80% full", imageDiskCheck, disks(false, fine, disk(80, 10, -1)), true),
		Entry("images' disk 79% full, not growing", imageDiskCheck, disks(false, fine, disk(79, 10, -1)), false),
		Entry("images' disk out of inodes", imageDiskCheck, disks(false, fine, disk(20, 90, -1)), true),
		Entry("images' disk full in two hours", imageDiskCheck, disks(false, fine, disk(70, 10, 7200)), true),
		Entry("images' disk full in two days", imageDiskCheck, disks(false, fine, disk(75, 10, 2*86400)), false),
		Entry("images' disk half empty, growing fast", imageDiskCheck, disks(false, fine, disk(60, 10, 7200)), false),
		Entry("one disk: the node check has it", imageDiskCheck, disks(true, disk(90, 10, -1), disk(90, 10, -1)), false),
		Entry("the node's own disk is full", imageDiskCheck, disks(false, disk(90, 10, -1), fine), false),
		Entry("one disk 90% full", nodeDiskCheck, disks(true, disk(90, 10, -1), disk(90, 10, -1)), true),
		Entry("node's disk full in two hours", nodeDiskCheck, disks(false, disk(70, 10, 7200), fine), true),
		Entry("node's disk out of inodes", nodeDiskCheck, disks(false, disk(20, 95, -1), fine), true),
		Entry("node's disk fine, the images' full", nodeDiskCheck, disks(false, fine, disk(90, 10, -1)), false),
		Entry("a pod with 2Gi of logs", logsCheck,
			map[string]any{"bytes": int64(2 << 30), keyContainer: "nginx", "containerBytes": int64(1 << 30)}, true),
		Entry("a pod with 100Mi of logs", logsCheck,
			map[string]any{"bytes": int64(100 << 20), keyContainer: "nginx", "containerBytes": int64(50 << 20)}, false),
		Entry("conntrack 80% full", kernelCheck, conntrack(80), true),
		Entry("conntrack 79% full", kernelCheck, conntrack(79), false),
		Entry("clock service runs", clockCheck, clock("chrony.service", "active", 0.4), false),
		Entry("clock service stopped", clockCheck, clock("chrony.service", "inactive", 0), true),
		Entry("clock ahead", clockCheck, clock("chrony.service", "active", 6), true),
		Entry("clock behind, no service", clockCheck, clock("", "", -6), true),
		Entry("no service, clock right", clockCheck, clock("", "", 1), false),
	)

	evictedPods := func(n int, ago time.Duration, owner string) []any {
		out := make([]any, 0, n)
		for i := range n {
			at := testT0.Add(-ago).Format(time.RFC3339)
			out = append(out, map[string]any{
				keyMetadata: map[string]any{keyNamespace: "shop", keyName: fmt.Sprintf("web-%d", i),
					"creationTimestamp": testT0.Add(-240 * time.Hour).Format(time.RFC3339),
					"ownerReferences":   []any{map[string]any{keyKind: owner, "controller": true}}},
				keySpec: map[string]any{keyNodeName: "w1"},
				// Without DisruptionTarget: a pod evicted for its own limit does
				// not get it.
				podStatus: map[string]any{keyPhase: "Failed", keyReason: "Evicted", keyConditions: []any{
					map[string]any{keyType: "Initialized", podStatus: string(corev1.ConditionTrue),
						keyTransition: testT0.Add(-240 * time.Hour).Format(time.RFC3339)},
					map[string]any{keyType: "Ready", podStatus: string(corev1.ConditionFalse), keyTransition: at}}}})
		}
		return out
	}
	DescribeTable("see pods that failed, over the whole cluster",
		func(check string, pods []any, want bool) {
			checks, _ := loadRules()
			i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == check })
			Expect(i).To(BeNumerically(">=", 0))
			items := make([]unstructured.Unstructured, len(pods))
			for i := range pods {
				items[i].Object = pods[i].(map[string]any)
			}
			objects, err := where(ctx, newEngine(), checks[i].Spec.Source.Kubernetes.Aggregate, items, testT0, map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			vars := map[string]any{"objects": objects, keyNow: testT0}
			got, err := newEngine().EvalBool(ctx, engine.KindCheckAggregate, string(checks[i].Spec.FaultWhen), vars)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
			for _, ev := range checks[i].Spec.Evidence {
				_, err := newEngine().EvalEvidence(ctx, engine.KindCheckAggregate, string(ev.Expression), vars)
				Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			}
		},
		Entry("ten evictions in 10 minutes", stormCheck, evictedPods(10, 10*time.Minute, replicaSet), true),
		Entry("nine evictions", stormCheck, evictedPods(9, 10*time.Minute, replicaSet), false),
		Entry("ten evictions yesterday", stormCheck, evictedPods(10, 24*time.Hour, replicaSet), false),
		Entry("no failed pod", stormCheck, []any{}, false),
		Entry("ten leftovers of yesterday", leftoverCheck, evictedPods(10, 24*time.Hour, replicaSet), true),
		Entry("ten recent ones", leftoverCheck, evictedPods(10, time.Hour, replicaSet), false),
		Entry("failed pods of a Job", leftoverCheck, evictedPods(50, 24*time.Hour, "Job"), false),
		// The engine's limits hold with as many pods as a check reads.
		Entry("5000 leftovers", leftoverCheck, evictedPods(DefaultMaxObjects, 24*time.Hour, replicaSet), true),
		Entry("5000 evictions", stormCheck, evictedPods(DefaultMaxObjects, 10*time.Minute, replicaSet), true),
	)

	n := 0
	DescribeTable("pick the runbook by what is on the disk",
		func(check, holdsImages, journalMiB, want string) {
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
			n++
			inc := faultyIncidentIn(ctx, capacityDomain, fmt.Sprintf("capacity-case-%d", n), check, testT0)
			inc.Status.Evidence = nil
			if check == clockCheck {
				inc.Status.Evidence = []kur8iov1alpha1.EvidenceEntry{{Name: "service", Value: holdsImages}}
			} else if holdsImages != "" {
				inc.Status.Evidence = []kur8iov1alpha1.EvidenceEntry{{Name: "holds-images", Value: holdsImages},
					{Name: "journal-mib", Value: journalMiB}}
			}
			Expect(k8sClient.Status().Update(ctx, inc)).To(Succeed())
			ir := &IncidentReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), Engine: newEngine(),
				Clock: clocktesting.NewFakePassiveClock(testT0.Add(time.Hour))}
			_, err := ir.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(inc), inc)).To(Succeed())
			if want == "" {
				Expect(inc.Status.UndiagnosedReason).To(Equal(kur8iov1alpha1.UndiagnosedNoMatch), "history: %v", inc.Status.History)
				return
			}
			Expect(inc.Status.Diagnosis).NotTo(BeNil(), "history: %v", inc.Status.History)
			Expect(inc.Status.Diagnosis.RunbookRef).To(Equal(want))
		},
		Entry("images' own disk", imageDiskCheck, "", "", "capacity-remove-unused-images"),
		Entry("one disk for all", nodeDiskCheck, "yes", "20", "capacity-free-node-disk"),
		Entry("node's own disk, large journal", nodeDiskCheck, "no", "2048", "capacity-vacuum-journal"),
		Entry("node's own disk, small journal: a human looks", nodeDiskCheck, "no", "500", ""),
		Entry("large logs: a human looks", logsCheck, "", "", ""),
		Entry("pressure: a human looks", pressureCheck, "", "", ""),
		Entry("eviction storm: a human looks", stormCheck, "", "", ""),
		Entry("kernel limit: a human looks", kernelCheck, "", "", ""),
		Entry("clock service", clockCheck, "chrony.service", "", "capacity-restart-time-sync"),
		Entry("clock off without a service: a human looks", clockCheck, "none", "", ""),
		Entry("leftover failed pods", leftoverCheck, "", "", "capacity-remove-failed-pods"),
	)
})
