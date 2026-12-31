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
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	dnsAnswerCheck   = "dns-coredns-not-answering"
	dnsUpstreamCheck = "dns-upstream-failing"
)

// readyCoreDNS returns one ready CoreDNS pod, all CoreDNS pods, and the
// names of the others by UID.
func readyCoreDNS(ctx context.Context, t *testing.T) (*corev1.Pod, []corev1.Pod, map[types.UID]string) {
	t.Helper()
	var list corev1.PodList
	if err := env.Client.List(ctx, &list, client.InNamespace("kube-system"),
		client.MatchingLabels{"k8s-app": "kube-dns"}); err != nil {
		t.Fatal(err)
	}
	var victim *corev1.Pod
	others := map[types.UID]string{}
	for i := range list.Items {
		p := &list.Items[i]
		if victim == nil && podReady(p) {
			victim = p
			continue
		}
		others[p.UID] = p.Name
	}
	if victim == nil {
		t.Fatalf("no ready CoreDNS pod among %d", len(list.Items))
	}
	return victim, list.Items, others
}

// inPodNetwork runs an iptables command inside a pod's network namespace,
// from its node. It fails rather than fall back to the node's own namespace.
func inPodNetwork(pod *corev1.Pod, iptables string) (string, error) {
	crictl := "crictl"
	if env.Topology == topologyK3s {
		crictl = "k3s crictl"
	}
	cmd := fmt.Sprintf("id=$(%[1]s pods --name %[2]s -q | head -1) && "+
		"pid=$(%[1]s inspectp -o go-template --template '{{.info.pid}}' $id) && "+
		"[ \"$pid\" -gt 1 ] && [ \"$(readlink /proc/$pid/ns/net)\" != \"$(readlink /proc/1/ns/net)\" ] && "+
		"nsenter -t $pid -n %[3]s", crictl, pod.Name, iptables)
	return onNode(pod.Spec.NodeName, "sh", "-c", cmd)
}

// TestCoreDNSNotAnswering: one CoreDNS pod stays ready but drops every DNS
// query over UDP, while TCP to its port 53 still opens. The controller,
// asking each pod directly, must delete that pod and no other.
func TestCoreDNSNotAnswering(t *testing.T) {
	if env.Topology != "basic" && env.Topology != topologyK3s {
		t.Skipf("runs on the basic and k3s topologies; this run is %s", env.Topology)
	}
	ctx := context.Background()
	defer dump(t)

	victim, pods, others := readyCoreDNS(ctx, t)
	t.Logf("dropping DNS over UDP to %s on %s; leaving %v", victim.Name, victim.Spec.NodeName, others)
	if out, err := inPodNetwork(victim, "iptables -I INPUT -p udp --dport 53 -j DROP"); err != nil {
		t.Fatalf("blocking: %v: %s", err, out)
	}
	stopped := time.Now()
	t.Cleanup(func() {
		var p corev1.Pod
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(victim), &p); err == nil && p.UID == victim.UID {
			_, _ = inPodNetwork(victim, "iptables -D INPUT -p udp --dport 53 -j DROP")
		}
	})

	find := func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, dnsAnswerCheck, victim.Name) }
	rem := waitRemediated(ctx, t, find, stopped, 6*time.Minute)
	if rem.Spec.RunbookRef != "dns-restart-coredns-not-answering" {
		t.Fatalf("runbook %s ran; want dns-restart-coredns-not-answering", rem.Spec.RunbookRef)
	}
	if inc := find(); inc != nil {
		t.Logf("evidence: %v", inc.Status.Evidence)
	}
	var old corev1.Pod
	err := env.Client.Get(ctx, client.ObjectKeyFromObject(victim), &old)
	if !apierrors.IsNotFound(err) && old.UID == victim.UID && old.DeletionTimestamp == nil {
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
			if podReady(p) && p.UID != victim.UID {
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

// TestCoreDNSUpstreamFailing: one CoreDNS pod cannot send queries out, so
// it answers cluster names but SERVFAIL for the rest. That is detect only:
// the incident must end Undiagnosed, with no remediation, and clear once
// the upstream is back.
func TestCoreDNSUpstreamFailing(t *testing.T) {
	if env.Topology != "basic" && env.Topology != topologyK3s {
		t.Skipf("runs on the basic and k3s topologies; this run is %s", env.Topology)
	}
	ctx := context.Background()
	defer dump(t)

	victim, _, _ := readyCoreDNS(ctx, t)
	t.Logf("blocking outgoing DNS from %s on %s", victim.Name, victim.Spec.NodeName)
	rules := []string{"OUTPUT -p udp --dport 53 -j DROP", "OUTPUT -p tcp --dport 53 -j DROP"}
	unblock := func() {
		for _, r := range rules {
			_, _ = inPodNetwork(victim, "iptables -D "+r)
		}
	}
	t.Cleanup(unblock)
	for _, r := range rules {
		if out, err := inPodNetwork(victim, "iptables -I "+r); err != nil {
			t.Fatalf("blocking: %v: %s", err, out)
		}
	}
	stopped := time.Now()

	find := func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, dnsUpstreamCheck, victim.Name) }
	var inc *kur8iov1alpha1.KuratioIncident
	eventually(t, "incident Undiagnosed", 6*time.Minute, func() (bool, string) {
		inc = find()
		if inc == nil {
			return false, "no incident yet"
		}
		if inc.Status.RemediationRef != "" {
			t.Fatalf("remediation %s for a detect-only rule", inc.Status.RemediationRef)
		}
		return inc.Status.Phase == kur8iov1alpha1.IncidentUndiagnosed,
			fmt.Sprintf("%s after %s", inc.Status.Phase, time.Since(stopped).Round(time.Second))
	})
	if inc.Status.UndiagnosedReason != kur8iov1alpha1.UndiagnosedNoMatch {
		t.Fatalf("undiagnosed reason %s; want %s", inc.Status.UndiagnosedReason, kur8iov1alpha1.UndiagnosedNoMatch)
	}
	t.Logf("evidence: %v", inc.Status.Evidence)

	unblock()
	eventually(t, "fault cleared", 3*time.Minute, func() (bool, string) {
		inc = find()
		if inc == nil {
			return false, "incident gone"
		}
		return !inc.Status.FaultPresent, fmt.Sprintf("fault present %v", inc.Status.FaultPresent)
	})
}
