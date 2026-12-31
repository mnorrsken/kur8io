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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const csrCheck = "node-kubelet-csr-pending"

// requestServingCert makes a kubelet serving CSR named name with the node's
// own credentials, for the node's name and InternalIP plus extra DNS names.
func requestServingCert(ctx context.Context, t *testing.T, node, name string, extra ...string) {
	t.Helper()
	var n corev1.Node
	if err := env.Client.Get(ctx, client.ObjectKey{Name: node}, &n); err != nil {
		t.Fatal(err)
	}
	var ips []net.IP
	for _, a := range n.Status.Addresses {
		if a.Type == corev1.NodeInternalIP {
			ips = append(ips, net.ParseIP(a.Address))
		}
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:     pkix.Name{CommonName: "system:node:" + node, Organization: []string{"system:nodes"}},
		DNSNames:    append([]string{node}, extra...),
		IPAddresses: ips,
	}, key)
	if err != nil {
		t.Fatal(err)
	}
	csr := certificatesv1.CertificateSigningRequest{
		TypeMeta:   metav1.TypeMeta{APIVersion: "certificates.k8s.io/v1", Kind: "CertificateSigningRequest"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: certificatesv1.CertificateSigningRequestSpec{
			Request:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}),
			SignerName: certificatesv1.KubeletServingSignerName,
			Usages: []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature, certificatesv1.UsageKeyEncipherment,
				certificatesv1.UsageServerAuth},
		},
	}
	data, err := yaml.Marshal(&csr)
	if err != nil {
		t.Fatal(err)
	}
	file := "/root/" + name + ".yaml"
	nodeExec(t, node, "sh", "-c", "echo "+base64.StdEncoding.EncodeToString(data)+" | base64 -d > "+file+
		" && kubectl --kubeconfig /etc/kubernetes/kubelet.conf create -f "+file)
	t.Cleanup(func() {
		_ = env.Client.Delete(ctx, &certificatesv1.CertificateSigningRequest{ObjectMeta: metav1.ObjectMeta{Name: name}})
	})
}

// awaitingApproval waits for the remediation of the incident find returns to
// wait for approval, checks that runbook made it, and returns it.
func awaitingApproval(ctx context.Context, t *testing.T, find func() *kur8iov1alpha1.KuratioIncident, runbook string,
	since time.Time, timeout time.Duration) *kur8iov1alpha1.KuratioRemediation {
	t.Helper()
	var rem kur8iov1alpha1.KuratioRemediation
	eventually(t, "remediation awaits approval", timeout, func() (bool, string) {
		inc := find()
		if inc == nil {
			return false, "no incident yet"
		}
		if inc.Status.RemediationRef == "" {
			return false, "incident " + string(inc.Status.Phase)
		}
		if err := env.Client.Get(ctx, client.ObjectKey{Name: inc.Status.RemediationRef}, &rem); err != nil {
			return false, err.Error()
		}
		return rem.Status.Phase == kur8iov1alpha1.RemediationAwaitingApproval,
			fmt.Sprintf("%s %s after %s", rem.Name, rem.Status.Phase, time.Since(since).Round(time.Second))
	})
	// Not the remediation's: that may be of another incident, whose runbook
	// does the same.
	if d := find().Status.Diagnosis; d == nil || d.RunbookRef != runbook {
		t.Fatalf("diagnosis %+v; want runbook %s", d, runbook)
	}
	return &rem
}

// csrAwaitingApproval is awaitingApproval for a CSR's incident.
func csrAwaitingApproval(ctx context.Context, t *testing.T, csr string, since time.Time) *kur8iov1alpha1.KuratioRemediation {
	t.Helper()
	return awaitingApproval(ctx, t, func() *kur8iov1alpha1.KuratioIncident { return incidentForTarget(ctx, csrCheck, csr) },
		"node-approve-kubelet-serving-csr", since, 9*time.Minute)
}

// approve approves a remediation, as a human does.
func approve(ctx context.Context, t *testing.T, rem *kur8iov1alpha1.KuratioRemediation) {
	t.Helper()
	if err := env.Client.Get(ctx, client.ObjectKeyFromObject(rem), rem); err != nil {
		t.Fatal(err)
	}
	rem.Spec.Approval = kur8iov1alpha1.ApprovalApproved
	if err := env.Client.Update(ctx, rem); err != nil {
		t.Fatal(err)
	}
}

// remediationEnds waits for a remediation to reach a final phase.
func remediationEnds(ctx context.Context, t *testing.T, rem *kur8iov1alpha1.KuratioRemediation) kur8iov1alpha1.RemediationPhase {
	t.Helper()
	eventually(t, rem.Name+" ends", 15*time.Minute, func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(rem), rem); err != nil {
			return false, err.Error()
		}
		switch rem.Status.Phase {
		case kur8iov1alpha1.RemediationSucceeded, kur8iov1alpha1.RemediationFailed, kur8iov1alpha1.RemediationRejected,
			kur8iov1alpha1.RemediationSkipped:
			return true, fmt.Sprintf("%s: %+v", rem.Status.Phase, rem.Status.Steps)
		}
		return false, string(rem.Status.Phase)
	})
	return rem.Status.Phase
}

// TestKubeletServingCSRWaiting makes two kubelet serving CSRs with a
// worker's own credentials: one for the worker's own names, which Kuratio
// approves once its remediation is approved, and one with a foreign name,
// which it refuses.
func TestKubeletServingCSRWaiting(t *testing.T) {
	needTopology(t, "basic")
	ctx := context.Background()
	defer dump(t)
	worker := env.Cluster + "-worker"
	requestServingCert(ctx, t, worker, "kur8io-fault-own")
	requestServingCert(ctx, t, worker, "kur8io-fault-foreign", "kubernetes.default.svc")
	made := time.Now()

	own := csrAwaitingApproval(ctx, t, "kur8io-fault-own", made)
	foreign := csrAwaitingApproval(ctx, t, "kur8io-fault-foreign", made)
	approve(ctx, t, own)
	approve(ctx, t, foreign)

	if phase := remediationEnds(ctx, t, own); phase != kur8iov1alpha1.RemediationSucceeded {
		t.Fatalf("own CSR's remediation %s: %+v", phase, own.Status.Steps)
	}
	var csr certificatesv1.CertificateSigningRequest
	eventually(t, "own CSR signed", 2*time.Minute, func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKey{Name: "kur8io-fault-own"}, &csr); err != nil {
			return false, err.Error()
		}
		return len(csr.Status.Certificate) > 0, fmt.Sprintf("conditions %+v", csr.Status.Conditions)
	})

	if phase := remediationEnds(ctx, t, foreign); phase != kur8iov1alpha1.RemediationFailed {
		t.Fatalf("foreign CSR's remediation %s; want Failed", phase)
	}
	if msg := foreign.Status.Steps[0].Message; !strings.Contains(msg, `DNS name "kubernetes.default.svc"`) {
		t.Fatalf("step message %q", msg)
	}
	if err := env.Client.Get(ctx, client.ObjectKey{Name: "kur8io-fault-foreign"}, &csr); err != nil {
		t.Fatal(err)
	}
	if len(csr.Status.Conditions) != 0 {
		t.Fatalf("foreign CSR has conditions %+v", csr.Status.Conditions)
	}
}
