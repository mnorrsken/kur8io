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

package actions

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"strings"
	"testing"

	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const nodeIP = "10.0.0.11"

func csrNode() *corev1.Node {
	return &corev1.Node{Name: node1, Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{
		{Type: corev1.NodeInternalIP, Address: nodeIP}, {Type: corev1.NodeHostName, Address: node1},
	}}}
}

// servingCSR is the CSR a kubelet makes for its serving certificate, with
// tmpl changed by mut first.
func servingCSR(t *testing.T, mut func(*x509.CertificateRequest, *certificatesv1.CertificateSigningRequest)) *certificatesv1.CertificateSigningRequest {
	t.Helper()
	tmpl := &x509.CertificateRequest{
		Subject:     pkix.Name{CommonName: nodeUserPrefix + node1, Organization: []string{nodesGroup}},
		DNSNames:    []string{node1},
		IPAddresses: []net.IP{net.ParseIP(nodeIP)},
	}
	csr := &certificatesv1.CertificateSigningRequest{
		Name: "csr-1",
		Spec: certificatesv1.CertificateSigningRequestSpec{
			SignerName: certificatesv1.KubeletServingSignerName,
			Username:   nodeUserPrefix + node1,
			Groups:     []string{nodesGroup, "system:authenticated"},
			Usages: []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature, certificatesv1.UsageKeyEncipherment,
				certificatesv1.UsageServerAuth},
		},
	}
	if mut != nil {
		mut(tmpl, csr)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		t.Fatal(err)
	}
	csr.Spec.Request = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
	return csr
}

func TestValidKubeletServingCSR(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*x509.CertificateRequest, *certificatesv1.CertificateSigningRequest)
		want string
	}{
		{"the node's own names", nil, ""},
		{"another signer", func(_ *x509.CertificateRequest, c *certificatesv1.CertificateSigningRequest) {
			c.Spec.SignerName = certificatesv1.KubeAPIServerClientKubeletSignerName
		}, "signer is"},
		{"made by another node", func(_ *x509.CertificateRequest, c *certificatesv1.CertificateSigningRequest) {
			c.Spec.Username = nodeUserPrefix + node2
		}, "made by"},
		{"made by a user", func(_ *x509.CertificateRequest, c *certificatesv1.CertificateSigningRequest) {
			c.Spec.Username = "alice"
		}, "made by"},
		{"not in system:nodes", func(_ *x509.CertificateRequest, c *certificatesv1.CertificateSigningRequest) {
			c.Spec.Groups = []string{"system:authenticated"}
		}, "not in group"},
		{"client auth", func(_ *x509.CertificateRequest, c *certificatesv1.CertificateSigningRequest) {
			c.Spec.Usages = append(c.Spec.Usages, certificatesv1.UsageClientAuth)
		}, `usage "client auth"`},
		{"no server auth", func(_ *x509.CertificateRequest, c *certificatesv1.CertificateSigningRequest) {
			c.Spec.Usages = []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature}
		}, "server auth"},
		{"subject of another node", func(r *x509.CertificateRequest, _ *certificatesv1.CertificateSigningRequest) {
			r.Subject.CommonName = nodeUserPrefix + node2
		}, "subject"},
		{"extra subject field", func(r *x509.CertificateRequest, _ *certificatesv1.CertificateSigningRequest) {
			r.Subject.OrganizationalUnit = []string{"ops"}
		}, "subject"},
		{"a foreign DNS name", func(r *x509.CertificateRequest, _ *certificatesv1.CertificateSigningRequest) {
			r.DNSNames = append(r.DNSNames, "kubernetes.default.svc")
		}, `DNS name "kubernetes.default.svc"`},
		{"a foreign IP", func(r *x509.CertificateRequest, _ *certificatesv1.CertificateSigningRequest) {
			r.IPAddresses = append(r.IPAddresses, net.ParseIP("10.96.0.1"))
		}, "IP address 10.96.0.1"},
		{"an email name", func(r *x509.CertificateRequest, _ *certificatesv1.CertificateSigningRequest) {
			r.EmailAddresses = []string{"root@example.com"}
		}, "email"},
		{"no names", func(r *x509.CertificateRequest, _ *certificatesv1.CertificateSigningRequest) {
			r.DNSNames, r.IPAddresses = nil, nil
		}, "no DNS name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidKubeletServingCSR(servingCSR(t, tc.mut), csrNode())
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err = %v; want %q", err, tc.want)
			}
		})
	}

	csr := servingCSR(t, nil)
	csr.Spec.Request = []byte("not pem")
	if err := ValidKubeletServingCSR(csr, csrNode()); err == nil || !strings.Contains(err.Error(), "PEM") {
		t.Fatalf("err = %v", err)
	}
}

func TestApproveKubeletServingCSR(t *testing.T) {
	ctx := context.Background()
	csr := servingCSR(t, nil)
	e, c := newExecutor(t, csr, csrNode())
	req := Request{Action: kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionApproveKubeletServingCSR},
		Target: kur8iov1alpha1.Target{Kind: KindCSR, Name: csr.Name}, NodeName: node1, Now: t0, Started: t0}

	res, err := e.Run(ctx, req)
	if err != nil || !res.Done || !strings.Contains(res.Message, "approved CSR csr-1 of node "+node1) {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	var got certificatesv1.CertificateSigningRequest
	if err := c.Get(ctx, client.ObjectKeyFromObject(csr), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Status.Conditions) != 1 || got.Status.Conditions[0].Type != certificatesv1.CertificateApproved ||
		got.Status.Conditions[0].Reason != ApprovedReason {
		t.Fatalf("conditions = %+v", got.Status.Conditions)
	}

	// Approved already: nothing to do.
	res, err = e.Run(ctx, req)
	if err != nil || !res.Done || !strings.Contains(res.Message, "already approved") {
		t.Fatalf("res = %+v, err = %v", res, err)
	}

	// A CSR that breaks a rule is refused and left as it is.
	bad := servingCSR(t, func(r *x509.CertificateRequest, _ *certificatesv1.CertificateSigningRequest) {
		r.DNSNames = append(r.DNSNames, "evil.example.com")
	})
	bad.Name = "csr-2"
	if err := c.Create(ctx, bad); err != nil {
		t.Fatal(err)
	}
	req.Target.Name = bad.Name
	if _, err := e.Run(ctx, req); err == nil || !strings.Contains(err.Error(), "refusing CSR csr-2") {
		t.Fatalf("err = %v", err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(bad), &got); err != nil || len(got.Status.Conditions) != 0 {
		t.Fatalf("conditions = %+v, err = %v", got.Status.Conditions, err)
	}

	// Only a CSR target.
	req.Target = kur8iov1alpha1.Target{Kind: KindService, Name: node1}
	if _, err := e.Run(ctx, req); err == nil || !strings.Contains(err.Error(), "not a "+KindCSR) {
		t.Fatalf("err = %v", err)
	}
}
