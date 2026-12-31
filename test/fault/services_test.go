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
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// TestStaleConntrack puts entries into a worker's connection tracking table
// while kube-proxy is frozen and cannot clean up: one that sends DNS packets
// to a pod address that is gone, and others that look like it. Kuratio
// deletes that one only.
func TestStaleConntrack(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, "networking-conntrack-stale")
	node := env.Cluster + "-worker"
	var dns corev1.Service
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: "kube-system", Name: "kube-dns"}, &dns); err != nil {
		t.Fatal(err)
	}
	var pods corev1.PodList
	if err := env.Client.List(ctx, &pods, client.InNamespace("kube-system"), client.MatchingLabels{"k8s-app": "kube-dns"}); err != nil ||
		len(pods.Items) == 0 {
		t.Fatalf("CoreDNS pods: %v", err)
	}
	const gone, from = "10.244.9.99", "10.244.9.9"
	insert := func(proto, service, backend, port string) {
		t.Helper()
		args := []string{"conntrack", "-I", "-p", proto, "-s", from, "-d", service, "--sport", port, "--dport", "53",
			"-r", backend, "-q", from, "--reply-port-src", "53", "--reply-port-dst", port, "-t", "1800"}
		if proto == "tcp" {
			args = append(args, "--state", "ESTABLISHED")
		}
		nodeExec(t, node, args...)
		t.Cleanup(func() { _, _ = onNode(node, "conntrack", "-D", "-s", from) })
	}
	freeze(t, node, "kube-proxy")
	insert("udp", dns.Spec.ClusterIP, gone, "41001")
	insert("udp", dns.Spec.ClusterIP, pods.Items[0].Status.PodIP, "41002")
	insert("udp", "10.96.200.200", gone, "41003")
	insert("tcp", dns.Spec.ClusterIP, gone, "41004")
	left := func() string { return nodeExec(t, node, "conntrack", "-L", "-s", from) }
	if out := left(); strings.Count(out, "src="+from+" ") != 4 {
		t.Fatalf("the entries are not there: %s", out)
	}

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, "networking-conntrack-stale", node) },
		time.Now(), 6*time.Minute)
	if msg := rem.Status.Steps[0].Message; rem.Spec.RunbookRef != "networking-flush-stale-conntrack" ||
		!strings.Contains(msg, "deleted 1 entries: kube-system/kube-dns") || !strings.Contains(msg, gone) {
		t.Fatalf("runbook %s: %s", rem.Spec.RunbookRef, msg)
	}
	out := left()
	for _, port := range []string{"41002", "41003", "41004"} {
		if !strings.Contains(out, "sport="+port) {
			t.Errorf("the entry of port %s is gone too: %s", port, out)
		}
	}
	if strings.Contains(out, "sport=41001") {
		t.Errorf("the stale entry is still there: %s", out)
	}
}

// TestEndpointSliceController turns the EndpointSlice controller off. A new
// Service in an infrastructure namespace gets no endpoints, and a pod that is
// deleted stays one. Kuratio reports both.
func TestEndpointSliceController(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, "networking-endpoints-missing")
	quickCheck(t, "networking-endpoints-stale")
	const ns = "kur8io-fault-endpoints"
	infraNamespace(t, ns)
	service := func(name string) string {
		return `
apiVersion: v1
kind: Service
metadata: {name: ` + name + `, namespace: ` + ns + `}
spec: {selector: {app: sleeper}, ports: [{port: 80}]}
---`
	}
	apply(t, service("before")+`
apiVersion: apps/v1
kind: Deployment
metadata: {name: sleeper, namespace: `+ns+`}
spec:
  selector: {matchLabels: {app: sleeper}}
  template:
    metadata: {labels: {app: sleeper}}
    spec:
      terminationGracePeriodSeconds: 1
      containers: [{name: c, image: "busybox:1.37", command: [sleep, infinity]}]
`)
	pod := func() (*corev1.Pod, string) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{"app": "sleeper"}); err != nil {
			return nil, err.Error()
		}
		for i, p := range pods.Items {
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue && p.DeletionTimestamp == nil {
					return &pods.Items[i], p.Name
				}
			}
		}
		return nil, "no ready pod"
	}
	eventually(t, "the pod is ready", 3*time.Minute, func() (bool, string) { p, msg := pod(); return p != nil, msg })
	time.Sleep(10 * time.Second) // For its EndpointSlice.

	const manifest, backup = "/etc/kubernetes/manifests/kube-controller-manager.yaml", "/root/kube-controller-manager.yaml.orig"
	cp := env.ControlPlanes[0]
	nodeExec(t, cp, "cp", manifest, backup)
	t.Cleanup(func() {
		_, _ = onNode(cp, "cp", backup, manifest)
		eventually(t, "the controller-manager leads again", 4*time.Minute, func() (bool, string) {
			return leaseFresh(ctx, "kube-controller-manager")
		})
	})
	running := func() string {
		out, _ := onNode(cp, "crictl", "ps", "--name", "kube-controller-manager", "--state", "running", "-q")
		return strings.TrimSpace(out)
	}
	was := running()
	nodeExec(t, cp, "sed", "-i", "s/--controllers=.*/&,-endpointslice-controller/", manifest)
	eventually(t, "a controller-manager without the EndpointSlice controller", 4*time.Minute, func() (bool, string) {
		id := running()
		ok, msg := leaseFresh(ctx, "kube-controller-manager")
		return id != "" && id != was && ok, msg
	})

	old, _ := pod()
	apply(t, service("after"))
	if err := env.Client.Delete(ctx, old); err != nil {
		t.Fatal(err)
	}
	reported(t, "networking-endpoints-missing", ns, "after", "app=sleeper", 5*time.Minute)
	reported(t, "networking-endpoints-stale", ns, "before-", old.Name, 5*time.Minute)
}
