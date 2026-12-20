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

const proxyCheck = "kube-proxy-service-unreachable"

// serviceCode is the HTTP status the kubernetes Service's ClusterIP gives
// from a node, through the node's kube-proxy rules: "000" without an answer,
// "" when the node could not be asked (on k3s an SSH session can be reset
// right after the rules change).
func serviceCode(ctx context.Context, node string) (string, string) {
	var svc corev1.Service
	if err := env.Client.Get(ctx, client.ObjectKey{Namespace: "default", Name: "kubernetes"}, &svc); err != nil {
		return "", err.Error()
	}
	out, _ := onNode(node, "curl", "-sk", "--max-time", "3", "-o", "/dev/null", "-w", "%{http_code}",
		"https://"+svc.Spec.ClusterIP+":443/readyz")
	out = strings.TrimSpace(out)
	if len(out) != 3 || strings.Trim(out, "0123456789") != "" {
		return "", "could not ask " + node + ": " + out
	}
	return out, svc.Spec.ClusterIP + " answered " + out
}

// serviceAnswers waits until the Service answers from node (want true) or
// stops answering (want false).
func serviceAnswers(ctx context.Context, t *testing.T, node string, want bool, timeout time.Duration) {
	t.Helper()
	what := "the Service answers from " + node
	if !want {
		what = "the Service stops answering from " + node
	}
	eventually(t, what, timeout, func() (bool, string) {
		code, msg := serviceCode(ctx, node)
		return code != "" && (code != "000") == want, msg
	})
}

// TestKubeProxyRulesFlushed: kube-proxy's service rules on a worker are
// flushed. kube-proxy in iptables mode writes only what changes, so it does
// not put them back, and the node cannot reach any Service. Kuratio must
// restart kube-proxy on that node (kind: its pod; k3s: k3s-agent), which
// writes the rules again.
func TestKubeProxyRulesFlushed(t *testing.T) {
	ctx := context.Background()
	node, runbook := env.Cluster+"-worker", "kube-proxy-restart-pod"
	if env.Topology == topologyK3s {
		node, runbook = k3sAgentNode(t), "kube-proxy-restart-k3s-agent"
	} else {
		needTopology(t, "basic")
	}
	defer dump(t)
	// kube-proxy writes all its rules again once an hour, which would end the
	// fault before Kuratio acts. Restart it first, so that is an hour away.
	restartKubeProxy(node)
	serviceAnswers(ctx, t, node, true, 2*time.Minute)

	nodeExec(t, node, "iptables", "-t", "nat", "-F", "KUBE-SERVICES")
	flushed := time.Now()
	t.Cleanup(func() {
		if code, _ := serviceCode(ctx, node); code != "" && code != "000" {
			return
		}
		restartKubeProxy(node)
	})
	serviceAnswers(ctx, t, node, false, 30*time.Second)

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.Incident { return incidentFor(ctx, proxyCheck, node) },
		flushed, 6*time.Minute)
	if rem.Spec.RunbookRef != runbook {
		t.Fatalf("runbook %s ran; want %s", rem.Spec.RunbookRef, runbook)
	}
	serviceAnswers(ctx, t, node, true, time.Minute)
}

// restartKubeProxy restarts kube-proxy on a node: its container on kind (the
// kubelet starts it again), k3s-agent on k3s.
func restartKubeProxy(node string) {
	if env.Topology == topologyK3s {
		_, _ = onNode(node, "systemctl", "restart", "k3s-agent")
		return
	}
	_, _ = onNode(node, "sh", "-c", "crictl stop $(crictl ps --name kube-proxy -q)")
}
