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
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const unscheduledCheck = "control-plane-pods-not-scheduled"

// TestPodsNotScheduled stops the scheduler and makes three pods. One
// incident, on the scheduler's Lease, counts them.
func TestPodsNotScheduled(t *testing.T) {
	ctx := context.Background()
	defer dump(t)
	cp := env.ControlPlanes[0]
	var start, stop func()
	switch env.Topology {
	case "basic":
		manifest := "/etc/kubernetes/manifests/kube-scheduler.yaml"
		backup := "/root/kube-scheduler.yaml.stopped"
		stop = func() { nodeExec(t, cp, "mv", manifest, backup) }
		start = func() { _, _ = onNode(cp, "sh", "-c", "test -f "+backup+" && mv "+backup+" "+manifest) }
	case topologyK3s:
		dropIn := "/etc/rancher/k3s/config.yaml.d/kur8io-fault-test.yaml"
		stop = func() {
			nodeExec(t, cp, "sh", "-c", "mkdir -p /etc/rancher/k3s/config.yaml.d && echo 'disable-scheduler: true' > "+
				dropIn+" && systemctl restart k3s")
		}
		start = func() { _, _ = onNode(cp, "sh", "-c", "test -f "+dropIn+" && rm "+dropIn+" && systemctl restart k3s") }
	default:
		t.Skipf("runs on the basic and k3s topologies; this run is %s", env.Topology)
	}

	const ns = "kur8io-fault-unscheduled"
	if err := env.Client.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		start()
		eventually(t, "kube-scheduler leads again", 5*time.Minute, func() (bool, string) {
			return leaseFresh(ctx, "kube-scheduler")
		})
		_ = env.Client.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	})
	stop()
	stopped := time.Now()
	eventually(t, "API answers", 3*time.Minute, func() (bool, string) {
		err := env.Client.List(ctx, &corev1.NodeList{})
		return err == nil, fmt.Sprint(err)
	})
	for i := range 3 {
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: fmt.Sprintf("waiting-%d", i)},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "pause", Image: "registry.k8s.io/pause:3.10"}}},
		}
		if err := env.Client.Create(ctx, pod); err != nil {
			t.Fatal(err)
		}
	}

	find := func() *kur8iov1alpha1.KuratioIncident {
		return incidentForTarget(ctx, unscheduledCheck, "kube-scheduler")
	}
	inc := waitUndiagnosed(t, find, stopped, 8*time.Minute)
	if n, err := strconv.Atoi(evidence(inc, "pods")); err != nil || n < 3 {
		t.Fatalf("pods evidence %q; want at least 3", evidence(inc, "pods"))
	}
	if !strings.Contains(evidence(inc, "names"), ns+"/waiting-") {
		t.Fatalf("names evidence %q", evidence(inc, "names"))
	}
	var incs kur8iov1alpha1.KuratioIncidentList
	if err := env.Client.List(ctx, &incs, client.MatchingLabels{"kur8io.nlforge.se/check": unscheduledCheck}); err != nil {
		t.Fatal(err)
	}
	if len(incs.Items) != 1 {
		t.Fatalf("%d incidents for the check; want one for all pods", len(incs.Items))
	}

	start()
	eventually(t, "pods scheduled", 5*time.Minute, func() (bool, string) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace(ns)); err != nil {
			return false, err.Error()
		}
		for _, p := range pods.Items {
			if p.Spec.NodeName == "" {
				return false, p.Name + " has no node"
			}
		}
		return true, "all on a node"
	})
	waitCleared(t, find, 3*time.Minute)
}
