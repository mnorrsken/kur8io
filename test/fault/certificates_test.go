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
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const certCheck = "node-certificates-expiring"

// TestCertificatesExpiringKubeadm puts a certificate that expires in 10
// days in a worker's /etc/kubernetes/pki. kubeadm is detect only: the
// incident is Undiagnosed and names the file.
func TestCertificatesExpiringKubeadm(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	worker := env.Cluster + "-worker"
	const file = "/etc/kubernetes/pki/kur8io-fault-test.crt"
	_, cert, _ := serverCert(t) // valid for a day
	nodeExec(t, worker, "sh", "-c", "echo "+base64.StdEncoding.EncodeToString(cert)+" | base64 -d > "+file)
	t.Cleanup(func() { _, _ = onNode(worker, "rm", "-f", file) })
	since := time.Now()

	// The check runs every 10 minutes.
	inc := waitUndiagnosed(t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, certCheck, worker) }, since,
		12*time.Minute)
	if got := evidence(inc, "soonest"); got != file {
		t.Fatalf("soonest %q; want %s", got, file)
	}
	if got := evidence(inc, "days-left"); got != "0" {
		t.Fatalf("days-left %q", got)
	}
}

// TestCertificatesExpiringK3s makes the k3s server sign certificates for 20
// days and restarts the agent, so its kubelet and kube-proxy certificates
// expire within 30 days. With the server back to its default, the approved
// remediation restarts k3s-agent, which gets new certificates.
func TestCertificatesExpiringK3s(t *testing.T) {
	needTopology(t, topologyK3s)
	ctx := context.Background()
	defer dump(t)
	server, agent := env.ControlPlanes[0], k3sAgentNode(t)
	const dropIn = "/etc/systemd/system/k3s.service.d/kur8io-fault-test.conf"
	restore := func() {
		_, _ = onNode(server, "sh", "-c", "test -f "+dropIn+" && rm "+dropIn+" && systemctl daemon-reload && systemctl restart k3s")
	}
	t.Cleanup(restore)
	nodeExec(t, server, "sh", "-c", "mkdir -p /etc/systemd/system/k3s.service.d && printf '[Service]\\nEnvironment=CATTLE_NEW_SIGNED_CERT_EXPIRATION_DAYS=20\\n' > "+
		dropIn+" && systemctl daemon-reload && systemctl restart k3s")
	eventually(t, server+" ready", 5*time.Minute, func() (bool, string) {
		return nodeReady(ctx, server), readyWord(nodeReady(ctx, server))
	})
	nodeExec(t, agent, "systemctl", "restart", "k3s-agent")
	days := func() int {
		out := nodeExec(t, agent, "openssl", "x509", "-noout", "-enddate", "-in", "/var/lib/rancher/k3s/agent/client-kubelet.crt")
		end, err := time.Parse("Jan _2 15:04:05 2006 MST", strings.TrimPrefix(strings.TrimSpace(out), "notAfter="))
		if err != nil {
			t.Fatalf("%q: %v", out, err)
		}
		return int(time.Until(end).Hours() / 24)
	}
	if d := days(); d > 25 {
		t.Fatalf("the agent's kubelet certificate has %d days left; k3s did not sign it for 20", d)
	}
	since := time.Now()

	shortCooldown(t, "node-renew-k3s-agent-certificates")
	rem := awaitingApproval(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, certCheck, agent) },
		"node-renew-k3s-agent-certificates", since, 12*time.Minute)
	if inc := incidentFor(ctx, certCheck, agent); !strings.Contains(evidence(inc, "expiring"), "client-kubelet.crt") {
		t.Fatalf("expiring %q", evidence(inc, "expiring"))
	}
	// The server signs for its default again; then a human approves.
	restore()
	eventually(t, server+" ready", 5*time.Minute, func() (bool, string) {
		return nodeReady(ctx, server), readyWord(nodeReady(ctx, server))
	})
	approve(ctx, t, rem)
	if phase := remediationEnds(ctx, t, rem); phase != kur8iov1alpha1.RemediationSucceeded {
		t.Fatalf("remediation %s: %+v %v", phase, rem.Status.Steps, rem.Status.Conditions)
	}
	if d := days(); d < 300 {
		t.Fatalf("after the restart the kubelet certificate has %s days left", strconv.Itoa(d))
	}
}
