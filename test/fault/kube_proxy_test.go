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

// TestKubeProxyRulesFlushed: kube-proxy's rules for the kubernetes Service on
// a worker are flushed. kube-proxy in iptables mode writes only what changes,
// so it does not put them back, and the node cannot reach the API through the
// Service. Kuratio must restart kube-proxy on that node (kind: its pod; k3s:
// k3s-agent), which writes the rules again. The test flushes the Service's own
// chain, not KUBE-SERVICES: kube-proxy writes that one on every sync, which
// any endpoint change in the cluster starts.
func TestKubeProxyRulesFlushed(t *testing.T) {
	ctx := context.Background()
	node, runbook := env.Cluster+"-worker", "kube-proxy-restart-pod"
	if env.Topology == topologyK3s {
		node, runbook = k3sAgentNode(t), "kube-proxy-restart-k3s-agent"
	} else {
		needTopology(t, "basic")
	}
	defer dump(t)
	flushed := breakServiceRules(ctx, t, node)

	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, proxyCheck, node) },
		flushed, 6*time.Minute)
	if rem.Spec.RunbookRef != runbook {
		t.Fatalf("runbook %s ran; want %s", rem.Spec.RunbookRef, runbook)
	}
	serviceAnswers(ctx, t, node, true, time.Minute)
}

// breakServiceRules flushes kube-proxy's rules for the kubernetes Service
// on node, so the node cannot reach it, and returns when. kube-proxy writes
// all its rules again once an hour, which would end the fault early, so it
// is restarted first. A kube-proxy that starts while the API server is not
// ready writes all its rules once it is, which would end the fault too, so
// the API has to be ready for a while before that. The cleanup restarts
// kube-proxy again if it still fails.
func breakServiceRules(ctx context.Context, t *testing.T, node string) time.Time {
	t.Helper()
	apiSettled(ctx, t, node)
	restartKubeProxy(t, node)
	serviceAnswers(ctx, t, node, true, time.Minute)
	chain := strings.TrimSpace(nodeExec(t, node, "sh", "-c",
		"iptables -t nat -S KUBE-SERVICES | grep 'default/kubernetes:https cluster IP' | grep -o 'KUBE-SVC-[A-Z0-9]*'"))
	nodeExec(t, node, "iptables", "-t", "nat", "-F", chain)
	flushed := time.Now()
	t.Cleanup(func() {
		if code, _ := serviceCode(ctx, node); code != "" && code != "000" {
			return
		}
		restartKubeProxy(t, node)
	})
	serviceAnswers(ctx, t, node, false, 30*time.Second)
	return flushed
}

// apiSettled waits until the API server has been ready for 30 seconds, as
// seen from node through the Service: an earlier test may have restarted it
// or its etcd.
func apiSettled(ctx context.Context, t *testing.T, node string) {
	t.Helper()
	var since time.Time
	eventually(t, "the API is ready for 30s", 5*time.Minute, func() (bool, string) {
		code, msg := serviceCode(ctx, node)
		// Without credentials k3s answers 401.
		if code != "200" && code != "401" {
			since = time.Time{}
			return false, msg
		}
		if since.IsZero() {
			since = time.Now()
		}
		return time.Since(since) >= 30*time.Second, msg
	})
}

// restartKubeProxy restarts kube-proxy on a node: its container on kind (the
// kubelet starts it again), k3s-agent or k3s on k3s. It waits until the new
// kube-proxy has written its rules: its healthz answers 200 only after that.
func restartKubeProxy(t *testing.T, node string) {
	t.Helper()
	old := ""
	switch env.Topology {
	case topologyK3sHA:
		_, _ = onNode(node, "systemctl", "restart", "k3s")
	case topologyK3s:
		_, _ = onNode(node, "systemctl", "restart", "k3s-agent")
	default:
		old, _ = onNode(node, "crictl", "ps", "--name", "kube-proxy", "-q")
		old = strings.TrimSpace(old)
		_, _ = onNode(node, "crictl", "stop", old)
	}
	eventually(t, "kube-proxy restarted and synced on "+node, 2*time.Minute, func() (bool, string) {
		if !onK3s() {
			id, _ := onNode(node, "crictl", "ps", "--name", "kube-proxy", "-q")
			if id = strings.TrimSpace(id); id == "" || id == old {
				return false, "the old container still runs or none yet"
			}
		}
		out, err := onNode(node, "curl", "-s", "-o", "/dev/null", "-w", "%{http_code}", "http://127.0.0.1:10256/healthz")
		return err == nil && strings.TrimSpace(out) == "200", "healthz " + strings.TrimSpace(out)
	})
}
