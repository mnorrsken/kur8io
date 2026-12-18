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
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"

	certificatesv1 "k8s.io/api/certificates/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// KindCSR is the target kind ApproveKubeletServingCSR acts on.
const KindCSR = "CertificateSigningRequest"

const (
	nodeUserPrefix = "system:node:"
	nodesGroup     = "system:nodes"
	// ApprovedReason is the reason on the Approved condition Kuratio sets.
	ApprovedReason = "KuratioApproved"
)

// approveKubeletServingCSR approves the incident's CSR when it is a kubelet
// serving certificate request that its own node made for its own names.
func (e *Executor) approveKubeletServingCSR(ctx context.Context, req Request) (Result, error) {
	if req.Target.Kind != KindCSR {
		return Result{}, fmt.Errorf("the incident's target is a %s, not a %s", req.Target.Kind, KindCSR)
	}
	var csr certificatesv1.CertificateSigningRequest
	if err := e.Reader.Get(ctx, client.ObjectKey{Name: req.Target.Name}, &csr); err != nil {
		return Result{}, fmt.Errorf("reading CSR %s: %w", req.Target.Name, err)
	}
	for _, c := range csr.Status.Conditions {
		switch c.Type {
		case certificatesv1.CertificateApproved:
			return Result{Done: true, Message: "CSR " + csr.Name + " is already approved"}, nil
		case certificatesv1.CertificateDenied, certificatesv1.CertificateFailed:
			return Result{}, fmt.Errorf("CSR %s is %s", csr.Name, c.Type)
		}
	}
	node := strings.TrimPrefix(csr.Spec.Username, nodeUserPrefix)
	if node == csr.Spec.Username || node == "" {
		return Result{}, fmt.Errorf("CSR %s was made by %q, not by a node", csr.Name, csr.Spec.Username)
	}
	var n corev1.Node
	if err := e.Reader.Get(ctx, client.ObjectKey{Name: node}, &n); err != nil {
		return Result{}, fmt.Errorf("reading node %s: %w", node, err)
	}
	if err := ValidKubeletServingCSR(&csr, &n); err != nil {
		return Result{}, fmt.Errorf("refusing CSR %s: %w", csr.Name, err)
	}
	csr.Status.Conditions = append(csr.Status.Conditions, certificatesv1.CertificateSigningRequestCondition{
		Type:           certificatesv1.CertificateApproved,
		Status:         corev1.ConditionTrue,
		Reason:         ApprovedReason,
		Message:        "approved by Kuratio: a kubelet serving certificate for the node's own names",
		LastUpdateTime: metav1.NewTime(req.Now),
	})
	if err := e.Client.SubResource("approval").Update(ctx, &csr,
		&client.SubResourceUpdateOptions{DryRun: dryRun(req.DryRun)}); err != nil {
		return Result{}, fmt.Errorf("approving CSR %s: %w", csr.Name, err)
	}
	return Result{Done: true, Message: fmt.Sprintf("%sapproved CSR %s of node %s", prefix(req.DryRun), csr.Name, node)}, nil
}

// ValidKubeletServingCSR checks the rules a kubelet serving CSR must meet to
// be approved: the kubelet-serving signer; made by the node it names, as a
// member of system:nodes; subject system:node:<node> in organization
// system:nodes and nothing else; only DNS names and IP addresses that the
// Node object has; and server auth with no usage beyond what a serving
// certificate needs.
func ValidKubeletServingCSR(csr *certificatesv1.CertificateSigningRequest, n *corev1.Node) error {
	if csr.Spec.SignerName != certificatesv1.KubeletServingSignerName {
		return fmt.Errorf("signer is %s, not %s", csr.Spec.SignerName, certificatesv1.KubeletServingSignerName)
	}
	user := nodeUserPrefix + n.Name
	if csr.Spec.Username != user {
		return fmt.Errorf("made by %q, not by %s", csr.Spec.Username, user)
	}
	if !slices.Contains(csr.Spec.Groups, nodesGroup) {
		return fmt.Errorf("its maker is not in group %s", nodesGroup)
	}
	allowed := []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature, certificatesv1.UsageKeyEncipherment,
		certificatesv1.UsageServerAuth}
	if !slices.Contains(csr.Spec.Usages, certificatesv1.UsageServerAuth) {
		return errors.New("it does not ask for server auth")
	}
	for _, u := range csr.Spec.Usages {
		if !slices.Contains(allowed, u) {
			return fmt.Errorf("it asks for usage %q", u)
		}
	}
	block, _ := pem.Decode(csr.Spec.Request)
	if block == nil || block.Type != "CERTIFICATE REQUEST" {
		return errors.New("the request is not a PEM certificate request")
	}
	x, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		return fmt.Errorf("parsing the request: %w", err)
	}
	if err := x.CheckSignature(); err != nil {
		return fmt.Errorf("the request's signature: %w", err)
	}
	s := x.Subject
	if s.CommonName != user || !slices.Equal(s.Organization, []string{nodesGroup}) ||
		len(s.OrganizationalUnit)+len(s.Country)+len(s.Province)+len(s.Locality)+len(s.StreetAddress)+
			len(s.PostalCode)+len(s.SerialNumber) > 0 {
		return fmt.Errorf("subject is %q; want CN=%s, O=%s and nothing else", s.String(), user, nodesGroup)
	}
	if len(x.EmailAddresses) > 0 || len(x.URIs) > 0 {
		return errors.New("it asks for email or URI names")
	}
	if len(x.DNSNames)+len(x.IPAddresses) == 0 {
		return errors.New("it asks for no DNS name and no IP address")
	}
	names := []string{n.Name}
	var ips []string
	for _, a := range n.Status.Addresses {
		switch a.Type {
		case corev1.NodeHostName, corev1.NodeInternalDNS, corev1.NodeExternalDNS:
			names = append(names, a.Address)
		case corev1.NodeInternalIP, corev1.NodeExternalIP:
			ips = append(ips, a.Address)
		}
	}
	for _, d := range x.DNSNames {
		if !slices.Contains(names, d) {
			return fmt.Errorf("DNS name %q is not one of node %s's names %v", d, n.Name, names)
		}
	}
	for _, ip := range x.IPAddresses {
		if !slices.Contains(ips, ip.String()) {
			return fmt.Errorf("IP address %s is not one of node %s's addresses %v", ip, n.Name, ips)
		}
	}
	return nil
}
