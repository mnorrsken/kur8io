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
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const corednsCheck = "dns-coredns-not-ready"

// TestCoreDNSStuckNotReady: one CoreDNS pod keeps running but its readiness
// port is blocked inside its network namespace, so it never turns ready
// again while its liveness probe passes and the kubelet leaves it alone.
// After the check's for, Kuratio must delete that pod and no other; its
// Deployment makes a new one, which is ready.
func TestCoreDNSStuckNotReady(t *testing.T) {
	if env.Topology != "basic" && env.Topology != topologyK3s {
		t.Skipf("runs on the basic and k3s topologies; this run is %s", env.Topology)
	}
	ctx := context.Background()
	defer dump(t)

	// The safety gate holds any action on a control-plane node while
	// quorum cannot spare it, and these clusters have one control plane:
	// CoreDNS must run on workers for Kuratio to restart it here.
	pods := corednsOnWorkers(ctx, t)
	var victim *corev1.Pod
	others := map[types.UID]string{}
	for i := range pods {
		p := &pods[i]
		if victim == nil && podReady(p) {
			victim = p
			continue
		}
		others[p.UID] = p.Name
	}
	if victim == nil {
		t.Fatalf("no ready CoreDNS pod among %d", len(pods))
	}
	t.Logf("blocking readiness of %s on %s; leaving %v", victim.Name, victim.Spec.NodeName, others)

	crictl := "crictl"
	if env.Topology == topologyK3s {
		crictl = "k3s crictl"
	}
	// The sandbox's process is in the pod's network namespace. Fail rather
	// than fall back to the node's own namespace if it cannot be found.
	block := fmt.Sprintf("id=$(%[1]s pods --name %[2]s -q | head -1) && "+
		"pid=$(%[1]s inspectp -o go-template --template '{{.info.pid}}' $id) && "+
		"[ \"$pid\" -gt 1 ] && [ \"$(readlink /proc/$pid/ns/net)\" != \"$(readlink /proc/1/ns/net)\" ] && "+
		"nsenter -t $pid -n iptables -I INPUT -p tcp --dport 8181 -j DROP", crictl, victim.Name)
	nodeExec(t, victim.Spec.NodeName, "sh", "-c", block)
	stopped := time.Now()

	eventually(t, "pod not ready", 2*time.Minute, func() (bool, string) {
		var p corev1.Pod
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(victim), &p); err != nil {
			return false, err.Error()
		}
		return !podReady(&p), readyWord(podReady(&p))
	})

	find := func() *kur8iov1alpha1.Incident { return incidentForTarget(ctx, corednsCheck, victim.Name) }
	rem := waitRemediated(ctx, t, find, stopped, 8*time.Minute)
	if rem.Spec.RunbookRef != "dns-restart-coredns-pod" {
		t.Fatalf("runbook %s ran; want dns-restart-coredns-pod", rem.Spec.RunbookRef)
	}
	var old corev1.Pod
	err := env.Client.Get(ctx, client.ObjectKeyFromObject(victim), &old)
	if !apierrors.IsNotFound(err) && old.UID == victim.UID {
		t.Fatalf("pod %s is still there", victim.Name)
	}
	eventually(t, "CoreDNS ready again", 3*time.Minute, func() (bool, string) {
		var now corev1.PodList
		if err := env.Client.List(ctx, &now, client.InNamespace("kube-system"),
			client.MatchingLabels{"k8s-app": "kube-dns"}); err != nil {
			return false, err.Error()
		}
		ready, kept := 0, 0
		var names []string
		for i := range now.Items {
			p := &now.Items[i]
			names = append(names, p.Name)
			if podReady(p) {
				ready++
			}
			if _, ok := others[p.UID]; ok {
				kept++
			}
		}
		if kept != len(others) {
			t.Fatalf("Kuratio restarted a CoreDNS pod other than %s: now %v", victim.Name, names)
		}
		return ready == len(pods), fmt.Sprintf("%d of %d ready: %s", ready, len(pods), strings.Join(names, ", "))
	})
}

// corednsOnWorkers keeps CoreDNS off the control-plane nodes, through its
// Deployment's node affinity, and returns its pods once they all run on
// workers and are ready.
func corednsOnWorkers(ctx context.Context, t *testing.T) []corev1.Pod {
	t.Helper()
	var dep appsv1.Deployment
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: "kube-system", Name: "coredns"}, &dep); err != nil {
		t.Fatal(err)
	}
	dep.Spec.Template.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: "node-role.kubernetes.io/control-plane", Operator: corev1.NodeSelectorOpDoesNotExist,
			}},
		}}},
	}}
	if err := env.Client.Update(ctx, &dep); err != nil {
		t.Fatal(err)
	}
	want := int(*dep.Spec.Replicas)
	var pods corev1.PodList
	eventually(t, "CoreDNS on workers", 4*time.Minute, func() (bool, string) {
		if err := env.Client.List(ctx, &pods, client.InNamespace("kube-system"),
			client.MatchingLabels{"k8s-app": "kube-dns"}); err != nil {
			return false, err.Error()
		}
		var where []string
		ok := len(pods.Items) == want
		for i := range pods.Items {
			p := &pods.Items[i]
			where = append(where, p.Name+"@"+p.Spec.NodeName)
			if !podReady(p) || p.DeletionTimestamp != nil || slices.Contains(env.ControlPlanes, p.Spec.NodeName) {
				ok = false
			}
		}
		return ok, strings.Join(where, ", ")
	})
	return pods.Items
}

// podReady reports a pod's Ready condition.
func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// incidentForTarget returns the incident of a check on a target, by name.
func incidentForTarget(ctx context.Context, check, name string) *kur8iov1alpha1.Incident {
	var list kur8iov1alpha1.IncidentList
	if err := env.Client.List(ctx, &list); err != nil {
		return nil
	}
	for i := range list.Items {
		if list.Items[i].Spec.CheckRef == check && list.Items[i].Spec.Target.Name == name {
			return &list.Items[i]
		}
	}
	return nil
}
