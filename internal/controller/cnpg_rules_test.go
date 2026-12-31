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
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/plugins/cnpg"
)

const (
	cnpgReplicaCheck = "database-cnpg-replica-broken"
	domainDatabase   = "database"
	cnpgStuck        = "not-streaming"
	keyEvidence      = "evidence"
)

var _ = Describe("The CloudNativePG rules", func() {
	ctx := context.Background()
	find := func(name string) *kur8iov1alpha1.KuratioCheck {
		GinkgoHelper()
		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == name })
		Expect(i).To(BeNumerically(">=", 0), name)
		return checks[i]
	}
	vars := func(result map[string]any) map[string]any {
		return map[string]any{varResult: result, varNode: map[string]any{}, varMaintenance: []string{}}
	}
	evidenceOf := func(chk *kur8iov1alpha1.KuratioCheck, result map[string]any) map[string]string {
		GinkgoHelper()
		out := map[string]string{}
		for _, ev := range chk.Spec.Evidence {
			v, err := newEngine().EvalEvidence(ctx, engine.KindCheckNode, string(ev.Expression), vars(result))
			Expect(err).NotTo(HaveOccurred(), "evidence %s", ev.Name)
			out[string(ev.Name)] = v
		}
		return out
	}
	replica := func(state, reason, unsafe string) map[string]any {
		return map[string]any{"cluster": "pg", "broken": true, stateKey: state, keyReason: reason, "detail": "x",
			"safe": unsafe == "", "unsafeReason": unsafe, "waiting": ""}
	}

	DescribeTable("pick at most one repair", func(result map[string]any, want string) {
		chk := find(cnpgReplicaCheck)
		fault, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), vars(result))
		Expect(err).NotTo(HaveOccurred())
		Expect(fault).To(BeTrue())
		_, runbooks := loadRules()
		var got []string
		for _, rb := range runbooks {
			if rb.Spec.Domain != domainDatabase {
				continue
			}
			ok, err := newEngine().EvalBool(ctx, engine.KindDiagnosis, string(rb.Spec.Diagnosis.When),
				map[string]any{keyIncident: map[string]any{}, keyEvidence: evidenceOf(chk, result), "expansion": map[string]any{}})
			Expect(err).NotTo(HaveOccurred())
			if ok {
				got = append(got, strings.TrimPrefix(rb.Name, "database-cnpg-"))
			}
		}
		Expect(strings.Join(got, ",")).To(Equal(want))
	},
		Entry("stuck", replica(cnpgStuck, "", ""), "restart-replica"),
		Entry("crashing for an unknown reason", replica("crashing", "", ""), ""),
		Entry("starting", replica("starting", "", ""), ""),
		Entry("unreachable", replica("unreachable", "", ""), ""),
		Entry("damaged", replica("crashing", cnpg.ClassDamaged, ""), "recreate-damaged-replica"),
		Entry("outdated", replica(cnpgStuck, cnpg.ClassOutdated, ""), "recreate-outdated-replica"),
		Entry("diverged", replica("diverged", cnpg.ClassDiverged, ""), "recreate-diverged-replica"),
		Entry("stuck, not safe", replica(cnpgStuck, "", "a switchover"), ""),
		Entry("damaged, not safe", replica("crashing", cnpg.ClassDamaged, "the primary is not steady"), ""),
	)

	It("neither open nor end an incident of a replica nobody can judge", func() {
		_, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(find(cnpgReplicaCheck).Spec.FaultWhen),
			vars(map[string]any{"cluster": "pg", "detail": "the primary gives no answer"}))
		Expect(err).To(HaveOccurred())
	})

	It("delete data only with approval, and for the reason that was approved", func() {
		_, runbooks := loadRules()
		n := 0
		for _, rb := range runbooks {
			if rb.Spec.Domain != domainDatabase {
				continue
			}
			for _, s := range rb.Spec.Steps {
				if string(s.Action.Plugin.Action) != cnpg.ActionRecreateReplica {
					Expect(rb.Spec.Risk).To(Equal(kur8iov1alpha1.RiskLow))
					continue
				}
				n++
				Expect(rb.Spec.Risk).To(Equal(kur8iov1alpha1.RiskHigh))
				Expect(rb.Name).To(Equal("database-cnpg-recreate-" + string(s.Action.Plugin.Params[cnpg.ParamReason]) + "-replica"))
			}
		}
		Expect(n).To(Equal(3))
	})

	DescribeTable("judge a cluster", func(check, key string, value any, want bool) {
		// Numbers are doubles after gRPC.
		result := map[string]any{keyPhase: "Cluster in healthy state", "phaseReason": "", "blocked": false, "primary": "pg-1",
			"primaryProblem": "", "instances": 3.0, "readyInstances": 3.0, "archivingProblem": "", "backupProblem": ""}
		if key != "" {
			result[key] = value
		}
		chk := find("database-cnpg-" + check)
		got, err := newEngine().EvalBool(ctx, engine.KindCheckNode, string(chk.Spec.FaultWhen), vars(result))
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(want))
		for _, v := range evidenceOf(chk, result) {
			Expect(v).NotTo(ContainSubstring("error"))
		}
	},
		Entry("has a primary", "no-primary", "", nil, false),
		Entry("no primary", "no-primary", "primaryProblem", "the primary pg-1 is not ready", true),
		Entry("not blocked", "blocked", "", nil, false),
		Entry("blocked", "blocked", "blocked", true, true),
		Entry("all ready", "instances-missing", "", nil, false),
		Entry("one missing", "instances-missing", "readyInstances", 2.0, true),
		Entry("archives", "archiving-failing", "", nil, false),
		Entry("does not archive", "archiving-failing", "archivingProblem", "x", true),
		Entry("backs up", "backup-failed", "", nil, false),
		Entry("does not back up", "backup-failed", "backupProblem", "x", true),
	)
})

// The plugin's ValidatingAdmissionPolicy, rendered with helm, as the API
// server enforces it.
var _ = Describe("CloudNativePG plugin admission policy", func() {
	const user = "system:serviceaccount:kur8io-system:kur8io-plugin-cnpg"
	ctx := context.Background()

	It("lets the plugin only mark or delete a replica's pod", func() {
		helm, err := exec.LookPath("helm")
		if err != nil {
			Skip("helm is not installed")
		}
		out, err := exec.Command(helm, "template", "kur8io", filepath.Join("..", "..", "charts", "kur8io"),
			"--namespace", "kur8io-system", "--set", "plugins.cnpg.enabled=true",
			"--show-only", "templates/plugin-cnpg.yaml").Output()
		Expect(err).NotTo(HaveOccurred())
		dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), 4096)
		for {
			var u unstructured.Unstructured
			if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
				break
			} else {
				Expect(err).NotTo(HaveOccurred())
			}
			if !strings.HasPrefix(u.GetKind(), "ValidatingAdmission") {
				continue
			}
			Expect(k8sClient.Create(ctx, &u)).To(Succeed())
			DeferCleanup(k8sClient.Delete, ctx, &u)
		}
		// RBAC as the chart grants it is not under test here.
		crb := &rbacv1.ClusterRoleBinding{
			Name:     "admission-test-cnpg",
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
			Subjects: []rbacv1.Subject{{Kind: rbacv1.UserKind, APIGroup: rbacv1.GroupName, Name: user}},
		}
		create(ctx, crb)
		DeferCleanup(k8sClient.Delete, ctx, crb)
		c := rest.CopyConfig(cfg)
		c.Impersonate = rest.ImpersonationConfig{UserName: user}
		plugin, err := client.New(c, client.Options{Scheme: k8sClient.Scheme()})
		Expect(err).NotTo(HaveOccurred())

		pod := func(name, role string) *corev1.Pod {
			p := &corev1.Pod{Name: name, Namespace: metav1.NamespaceDefault, Annotations: map[string]string{"a": "b"},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres", Image: "postgres"}}}}
			if role != "" {
				p.Labels = map[string]string{"cnpg.io/podRole": "instance", "cnpg.io/instanceRole": role}
			}
			create(ctx, p)
			DeferCleanup(func() { _ = k8sClient.Delete(ctx, p, client.GracePeriodSeconds(0)) })
			return p
		}
		replica, primary, other := pod("cnpg-replica", "replica"), pod("cnpg-primary", "primary"), pod("cnpg-other", "")
		patch := func(p *corev1.Pod, body string) error {
			return plugin.Patch(ctx, p.DeepCopy(), client.RawPatch("application/merge-patch+json", []byte(body)))
		}
		const mark = `{"metadata":{"annotations":{"alpha.cnpg.io/unrecoverable":"true"}}}`

		By("a primary and other pods are refused")
		Eventually(func() error {
			return plugin.Delete(ctx, other.DeepCopy(), client.DryRunAll)
		}).WithTimeout(30 * time.Second).Should(MatchError(ContainSubstring("may only touch the pods of CloudNativePG replicas")))
		for _, p := range []*corev1.Pod{primary, other} {
			Expect(patch(p, mark)).To(MatchError(ContainSubstring("may only touch")))
			Expect(plugin.Delete(ctx, p.DeepCopy())).To(MatchError(ContainSubstring("may only touch")))
		}

		By("of a replica only the mark may change")
		for _, body := range []string{
			`{"spec":{"containers":[{"name":"postgres","image":"evil"}]}}`,
			`{"metadata":{"labels":{"x":"y"}}}`,
			`{"metadata":{"annotations":{"x":"y"}}}`,
			`{"metadata":{"annotations":{"a":"c"}}}`,
			`{"metadata":{"annotations":{"a":null}}}`,
			`{"metadata":{"finalizers":["x.example.com/y"]}}`,
		} {
			Expect(patch(replica, body)).To(MatchError(ContainSubstring("may only change the annotation")), body)
		}
		Expect(patch(replica, mark)).To(Succeed())
		Expect(patch(replica, `{"metadata":{"annotations":{"alpha.cnpg.io/unrecoverable":null}}}`)).To(Succeed())
		Expect(plugin.Delete(ctx, replica.DeepCopy())).To(Succeed())

		By("others are not limited")
		Expect(k8sClient.Patch(ctx, other.DeepCopy(), client.RawPatch("application/merge-patch+json",
			[]byte(`{"metadata":{"labels":{"x":"y"}}}`)))).To(Succeed())
	})
})
