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

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// These tests need three k3s servers (make test-fault-k3s-ha): Kuratio never
// restarts the only one. Each breaks a server in the way one runbook is for,
// approves that runbook's remediation and checks that k3s.service was
// restarted then, not before, and that it helped. They leave the first server
// alone: the tests reach the API through it.

// k3sServer returns a server for a test, once all of them are well: a
// restart waits for the others. All runbooks that restart k3s share a
// cooldown, and an earlier test may have run one of them, so it is made short.
func k3sServer(ctx context.Context, t *testing.T, i int) string {
	t.Helper()
	needTopology(t, topologyK3sHA)
	for _, rb := range []string{"node-restart-k3s-server", "etcd-restart-k3s-server", "cni-restart-k3s-server",
		"kube-proxy-restart-k3s-server", "node-renew-k3s-server-certificates"} {
		shortCooldown(t, rb)
	}
	eventually(t, "all servers are well", 5*time.Minute, func() (bool, string) {
		for _, n := range env.ControlPlanes {
			if !nodeReady(ctx, n) {
				return false, n + " is not ready"
			}
			if inc := incidentFor(ctx, "etcd-member-unhealthy", n); inc != nil && inc.Status.FaultPresent {
				return false, "etcd on " + n + " is not healthy"
			}
		}
		return true, ""
	})
	return env.ControlPlanes[i]
}

// k3sPID is the main process of k3s.service on a node.
func k3sPID(t *testing.T, node string) string {
	t.Helper()
	return nodeExec(t, node, "systemctl", "show", "-p", "MainPID", "--value", "k3s")
}

// k3sRestarted waits for check's incident on node to ask for approval of
// runbook, approves it, and checks that it restarted k3s and succeeded.
func k3sRestarted(ctx context.Context, t *testing.T, node, check, runbook string, since time.Time) {
	t.Helper()
	pid := k3sPID(t, node)
	rem := awaitingApproval(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentFor(ctx, check, node) },
		runbook, since, 6*time.Minute)
	time.Sleep(20 * time.Second)
	if got := k3sPID(t, node); got != pid {
		t.Fatalf("k3s on %s was restarted without approval: PID %s, was %s", node, got, pid)
	}
	approve(ctx, t, rem)
	if phase := remediationEnds(ctx, t, rem); phase != kur8iov1alpha1.RemediationSucceeded {
		t.Fatalf("remediation %s: %+v %v", phase, rem.Status.Steps, rem.Status.Conditions)
	}
	if got := k3sPID(t, node); got == pid || got == "0" {
		t.Fatalf("k3s on %s was not restarted: PID %s, was %s", node, got, pid)
	}
	eventually(t, node+" ready", 3*time.Minute, func() (bool, string) {
		ready := nodeReady(ctx, node)
		return ready, readyWord(ready)
	})
}

// TestK3sServerStopped stops k3s on a server. The kubelet, the container
// runtime and etcd each give an incident, and the runbook of each restarts
// k3s: a human approves once, k3s restarts once, and each check says whether
// that fixed its own fault. A fourth incident, of a check that always sees a
// fault, shares the repair too and goes to a human after it.
func TestK3sServerStopped(t *testing.T) {
	ctx := context.Background()
	node := k3sServer(ctx, t, 1)
	defer dump(t)
	const stays = "test-shared-stays"
	checks := map[string]string{kubeletCheck: "node-restart-k3s-server", runtimeCheck: "node-restart-k3s-server",
		"etcd-member-unhealthy": "etcd-restart-k3s-server", stays: stays}

	began := time.Now()
	nodeExec(t, node, "systemctl", "stop", "k3s")
	t.Cleanup(func() { _, _ = onNode(node, "systemctl", "start", "k3s") })
	chk := &kur8iov1alpha1.KuratioCheck{Name: stays, Spec: kur8iov1alpha1.CheckSpec{
		Domain: "node", Interval: metav1.Duration{Duration: 10 * time.Second},
		Source: kur8iov1alpha1.CheckSource{Type: kur8iov1alpha1.SourceNode, Node: &kur8iov1alpha1.NodeSource{
			Probe:        kur8iov1alpha1.ProbeKubeletHealthz,
			NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{corev1.LabelHostname: node}}}},
		FaultWhen: "true",
	}}
	rb := &kur8iov1alpha1.KuratioRunbook{Name: stays, Spec: kur8iov1alpha1.RunbookSpec{
		Domain:    "node",
		Diagnosis: kur8iov1alpha1.Diagnosis{Name: "stays", Checks: []string{stays}},
		Risk:      kur8iov1alpha1.RiskHigh,
		Steps: []kur8iov1alpha1.Step{{Name: "restart", Action: kur8iov1alpha1.Action{
			Type:               kur8iov1alpha1.ActionRestartSystemdUnit,
			RestartSystemdUnit: &kur8iov1alpha1.RestartSystemdUnitAction{Unit: "k3s.service"}}}},
	}}
	// First a real incident gets the remediation, then the fourth joins it.
	eventually(t, "a remediation", 6*time.Minute, func() (bool, string) {
		for check := range checks {
			if inc := incidentFor(ctx, check, node); inc != nil && inc.Status.FaultPresent && inc.Status.RemediationRef != "" {
				return true, inc.Status.RemediationRef
			}
		}
		return false, "none yet"
	})
	for _, o := range []client.Object{rb, chk} {
		if err := env.Client.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = env.Client.Delete(ctx, o) })
	}

	var rem kur8iov1alpha1.KuratioRemediation
	var names []string
	eventually(t, "one remediation for all", 6*time.Minute, func() (bool, string) {
		names = nil
		ref := ""
		for check, runbook := range checks {
			inc := incidentFor(ctx, check, node)
			if inc == nil || !inc.Status.FaultPresent || inc.Status.RemediationRef == "" {
				return false, check + " has no remediation yet"
			}
			if d := inc.Status.Diagnosis; d == nil || d.RunbookRef != runbook {
				t.Fatalf("%s: diagnosis %+v; want runbook %s", check, d, runbook)
			}
			if ref != "" && ref != inc.Status.RemediationRef {
				t.Fatalf("%s has %s, another one %s", check, inc.Status.RemediationRef, ref)
			}
			ref = inc.Status.RemediationRef
			names = append(names, inc.Name)
		}
		if err := env.Client.Get(ctx, client.ObjectKey{Name: ref}, &rem); err != nil {
			return false, err.Error()
		}
		return rem.Status.Phase == kur8iov1alpha1.RemediationAwaitingApproval && !slices.ContainsFunc(names, func(n string) bool {
				return !slices.Contains(rem.Status.Incidents, n)
			}),
			fmt.Sprintf("%s %s for %v", ref, rem.Status.Phase, rem.Status.Incidents)
	})
	approve(ctx, t, &rem)
	if phase := remediationEnds(ctx, t, &rem); phase != kur8iov1alpha1.RemediationSucceeded {
		t.Fatalf("remediation %s: %+v %v", phase, rem.Status.Steps, rem.Status.Conditions)
	}
	pid := k3sPID(t, node)
	if pid == "0" {
		t.Fatal("k3s was not started")
	}
	eventually(t, "each incident ends by its own check", 5*time.Minute, func() (bool, string) {
		for check := range checks {
			want := kur8iov1alpha1.IncidentResolved
			if check == stays {
				want = kur8iov1alpha1.IncidentUndiagnosed
			}
			inc := incidentFor(ctx, check, node)
			if inc == nil || inc.Status.Phase != want {
				return false, fmt.Sprintf("%s: %+v", check, inc)
			}
			t.Logf("%s: %s", check, inc.Status.History[len(inc.Status.History)-1].Message)
		}
		return true, "all"
	})
	if got := k3sPID(t, node); got != pid {
		t.Errorf("k3s was restarted again: PID %s, was %s", got, pid)
	}
	var list kur8iov1alpha1.KuratioRemediationList
	if err := env.Client.List(ctx, &list); err != nil {
		t.Fatal(err)
	}
	for _, o := range list.Items {
		// Others do something else, such as marking a node that is down for long.
		restarts := o.Spec.RunbookRef == stays || strings.HasSuffix(o.Spec.RunbookRef, "-restart-k3s-server")
		if o.Name != rem.Name && restarts && o.Spec.NodeName == node && o.CreationTimestamp.After(began) {
			t.Errorf("%s was made too, for %s: %s", o.Name, o.Spec.IncidentRef, o.Status.Phase)
		}
	}
}

// TestK3sServerHung freezes k3s on a server: its kubelet, API server and etcd
// member stop answering at once. The kubelet's incident repairs it.
func TestK3sServerHung(t *testing.T) {
	ctx := context.Background()
	node := k3sServer(ctx, t, 1)
	defer dump(t)
	freeze(t, node, "k3s-server")
	k3sRestarted(ctx, t, node, kubeletCheck, "node-restart-k3s-server", time.Now())
}

// TestK3sServerEtcdDown is the same fault on another server, repaired
// through etcd's incident.
func TestK3sServerEtcdDown(t *testing.T) {
	ctx := context.Background()
	node := k3sServer(ctx, t, 2)
	defer dump(t)
	freeze(t, node, "k3s-server")
	k3sRestarted(ctx, t, node, "etcd-member-unhealthy", "etcd-restart-k3s-server", time.Now())
}

// TestK3sServerRulesFlushed: the rules of the kubernetes Service are gone on
// a server.
func TestK3sServerRulesFlushed(t *testing.T) {
	ctx := context.Background()
	node := k3sServer(ctx, t, 1)
	defer dump(t)
	flushed := breakServiceRules(ctx, t, node)
	k3sRestarted(ctx, t, node, proxyCheck, "kube-proxy-restart-k3s-server", flushed)
	serviceAnswers(ctx, t, node, true, time.Minute)
}

// TestK3sServerFlannelConfigRemoved: the Flannel configuration that k3s
// writes at its start is gone on a server.
func TestK3sServerFlannelConfigRemoved(t *testing.T) {
	ctx := context.Background()
	node := k3sServer(ctx, t, 2)
	defer dump(t)
	const conf = "/var/lib/rancher/k3s/agent/etc/cni/net.d/10-flannel.conflist"
	nodeExec(t, node, "rm", conf)
	t.Cleanup(func() { _, _ = onNode(node, "sh", "-c", "[ -e "+conf+" ] || systemctl restart k3s") })
	k3sRestarted(ctx, t, node, networkCheck, "cni-restart-k3s-server", time.Now())
	nodeExec(t, node, "test", "-s", conf)
}

// TestK3sServerCertificatesExpiring: a server signed its kubelet's
// certificate for 20 days. The restart makes a new one, for a year again.
func TestK3sServerCertificatesExpiring(t *testing.T) {
	ctx := context.Background()
	node := k3sServer(ctx, t, 1)
	defer dump(t)
	const dropIn = "/etc/systemd/system/k3s.service.d/kur8io-fault-test.conf"
	unset := func() { _, _ = onNode(node, "sh", "-c", "rm -f "+dropIn+" && systemctl daemon-reload") }
	t.Cleanup(unset)
	nodeExec(t, node, "sh", "-c", "mkdir -p ${0%/*} && "+
		"printf '[Service]\\nEnvironment=CATTLE_NEW_SIGNED_CERT_EXPIRATION_DAYS=20\\n' > $0 && "+
		"systemctl daemon-reload && systemctl restart k3s", dropIn)
	unset()
	days := func() int {
		out := nodeExec(t, node, "openssl", "x509", "-noout", "-enddate", "-in", "/var/lib/rancher/k3s/agent/client-kubelet.crt")
		end, err := time.Parse("Jan _2 15:04:05 2006 MST", strings.TrimPrefix(out, "notAfter="))
		if err != nil {
			t.Fatalf("%q: %v", out, err)
		}
		return int(time.Until(end).Hours() / 24)
	}
	if d := days(); d > 25 {
		t.Fatalf("the kubelet certificate has %d days left; k3s did not sign it for 20", d)
	}
	k3sServer(ctx, t, 1)
	// The check runs every 10 minutes.
	changeCheck(t, certCheck, func(s *kur8iov1alpha1.CheckSpec) {
		s.Interval = metav1.Duration{Duration: 30 * time.Second}
	})
	k3sRestarted(ctx, t, node, certCheck, "node-renew-k3s-server-certificates", time.Now())
	if d := days(); d < 300 {
		t.Fatalf("after the restart the kubelet certificate has %d days left", d)
	}
}
