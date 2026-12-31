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

package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clocktesting "k8s.io/utils/clock/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/incident"
)

// webhookCert makes a self-signed serving certificate for host.
func webhookCert(host string, notAfter time.Time) (tls.Certificate, []byte) {
	GinkgoHelper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	Expect(err).NotTo(HaveOccurred())
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1),
		Subject: pkix.Name{CommonName: host}, DNSNames: []string{host}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-48 * time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
		&x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}}, &key.PublicKey, key)
	Expect(err).NotTo(HaveOccurred())
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

var _ = Describe("Webhooks checks", func() {
	const ns = "webhook-backends"
	ctx := context.Background()

	It("connect to each webhook's Service and check its certificate", func() {
		host := func(svc string) string { return svc + "." + ns + ".svc" }
		good, goodCA := webhookCert(host("good"), time.Now().Add(time.Hour))
		mutual, mutualCA := webhookCert(host("mutual"), time.Now().Add(time.Hour))
		expired, expiredCA := webhookCert(host("expired"), time.Now().Add(-time.Hour))
		_, otherCA := webhookCert(host("good"), time.Now().Add(time.Hour))

		n := &corev1.Namespace{Name: ns}
		Expect(k8sClient.Create(ctx, n)).To(Succeed())
		yes, no := true, false
		// What listens at each Service's address. A frozen server takes the
		// connection, and says nothing.
		addresses := map[string]string{}
		serve := func(svc string, conf *tls.Config) {
			GinkgoHelper()
			l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(l.Close)
			addresses[svc] = l.Addr().String()
			if conf == nil {
				return
			}
			go func() {
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					_ = tls.Server(c, conf).HandshakeContext(ctx)
					_ = c.Close()
				}
			}()
		}
		serve("good", &tls.Config{Certificates: []tls.Certificate{good}})
		serve("mutual", &tls.Config{Certificates: []tls.Certificate{mutual}, ClientAuth: tls.RequireAnyClientCert,
			MaxVersion: tls.VersionTLS12})
		serve("expired", &tls.Config{Certificates: []tls.Certificate{expired}})
		serve("frozen", nil)
		byIP := map[string]string{}
		for _, svc := range []string{"good", "mutual", "expired", "frozen", "refused", "empty"} {
			s := &corev1.Service{Name: svc, Namespace: ns, Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{{Name: "https", Port: 443}}}}
			Expect(k8sClient.Create(ctx, s)).To(Succeed())
			DeferCleanup(k8sClient.Delete, ctx, s)
			byIP[net.JoinHostPort(s.Spec.ClusterIP, "443")] = svc
			name, port, ready := "https", int32(8443), &yes
			if svc == "empty" {
				ready = &no
			}
			slice := &discoveryv1.EndpointSlice{Name: svc, Namespace: ns,
				Labels:      map[string]string{discoveryv1.LabelServiceName: svc},
				AddressType: discoveryv1.AddressTypeIPv4, Ports: []discoveryv1.EndpointPort{{Name: &name, Port: &port}},
				Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"10.244.0.9"}, Conditions: discoveryv1.EndpointConditions{Ready: ready}}}}
			Expect(k8sClient.Create(ctx, slice)).To(Succeed())
			DeferCleanup(k8sClient.Delete, ctx, slice)
		}

		// The rules match a resource that does not exist, so envtest's API
		// server never calls these.
		none := admissionregistrationv1.SideEffectClassNone
		config := func(name string, policy admissionregistrationv1.FailurePolicyType, svc string, port *int32, ca []byte) {
			vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{
				Name: "webhooks-" + name,
				Webhooks: []admissionregistrationv1.ValidatingWebhook{{
					Name: name + ".example.com", SideEffects: &none, FailurePolicy: &policy, AdmissionReviewVersions: []string{"v1"},
					ClientConfig: admissionregistrationv1.WebhookClientConfig{CABundle: ca,
						Service: &admissionregistrationv1.ServiceReference{Namespace: ns, Name: svc, Port: port}},
					Rules: []admissionregistrationv1.RuleWithOperations{{
						Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create},
						APIGroups:  []string{"example.com"}, APIVersions: []string{"v1"}, Resources: []string{"nothings"},
					}},
				}},
			}
			Expect(k8sClient.Create(ctx, vwc)).To(Succeed())
			DeferCleanup(k8sClient.Delete, ctx, vwc)
		}
		fail, ignore := admissionregistrationv1.Fail, admissionregistrationv1.Ignore
		config("good", fail, "good", nil, goodCA)
		config("no-ca", fail, "good", nil, nil)
		config("mutual", fail, "mutual", nil, mutualCA)
		config("expired", ignore, "expired", nil, expiredCA)
		config("frozen", fail, "frozen", nil, goodCA)
		config("refused", fail, "refused", nil, goodCA)
		config("empty", fail, "empty", nil, goodCA)
		config("gone", fail, "gone", nil, goodCA)
		port := int32(9443)
		config("port", ignore, "good", &port, goodCA)
		url := "https://webhook.example.com/validate"
		byURL := &admissionregistrationv1.MutatingWebhookConfiguration{Name: "webhooks-url",
			Webhooks: []admissionregistrationv1.MutatingWebhook{{Name: "url.example.com", SideEffects: &none,
				AdmissionReviewVersions: []string{"v1"}, ClientConfig: admissionregistrationv1.WebhookClientConfig{URL: &url}}}}
		Expect(k8sClient.Create(ctx, byURL)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, byURL)

		// A leftover of a removed product: only its CRD is still there.
		crd := &unstructured.Unstructured{}
		Expect(crd.UnmarshalJSON([]byte(`{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition",
			"metadata":{"name":"leftovers.webhooks.example.com"},
			"spec":{"group":"webhooks.example.com","scope":"Namespaced",
				"names":{"plural":"leftovers","singular":"leftover","kind":"Leftover","listKind":"LeftoverList"},
				"versions":[{"name":"v1","served":true,"storage":true,"schema":{"openAPIV3Schema":{"type":"object"}}}],
				"conversion":{"strategy":"Webhook","webhook":{"conversionReviewVersions":["v1"],
					"clientConfig":{"service":{"namespace":"` + ns + `","name":"webhook-service"}}}}}}`))).To(Succeed())
		Expect(k8sClient.Create(ctx, crd)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, crd)

		checks, _ := loadRules()
		i := slices.IndexFunc(checks, func(c *kur8iov1alpha1.KuratioCheck) bool { return c.Name == "api-machinery-webhook-broken" })
		Expect(i).To(BeNumerically(">=", 0))
		c := checks[i]
		c.Name, c.Spec.For = "webhooks-broken", metav1.Duration{}
		c.Spec.Source.Webhooks.Timeout = dur(time.Second)
		Expect(k8sClient.Create(ctx, c)).To(Succeed())
		DeferCleanup(k8sClient.Delete, ctx, c)
		clk := clocktesting.NewFakePassiveClock(testT0)
		r := &CheckReconciler{Client: k8sClient, Scheme: k8sClient.Scheme(), APIReader: k8sClient,
			RESTMapper: k8sClient.RESTMapper(), Engine: newEngine(), Clock: clk,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				addr, listens := addresses[byIP[address]]
				if !listens {
					return nil, errors.New("connection refused")
				}
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			}}
		run := func() map[string]map[string]string {
			GinkgoHelper()
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(c)})
			Expect(err).NotTo(HaveOccurred())
			clk.SetTime(clk.Now().Add(10 * time.Minute))
			var list kur8iov1alpha1.KuratioIncidentList
			Expect(k8sClient.List(ctx, &list, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
			out := map[string]map[string]string{}
			for i := range list.Items {
				inc := &list.Items[i]
				if !inc.Status.FaultPresent {
					continue
				}
				ev := map[string]string{}
				for _, e := range inc.Status.Evidence {
					ev[string(e.Name)] = e.Value
				}
				out[strings.TrimPrefix(inc.Spec.Target.Kind+"/"+inc.Spec.Target.Namespace+"/"+inc.Spec.Target.Name, "/")] = ev
			}
			return out
		}
		DeferCleanup(func() {
			Expect(k8sClient.DeleteAllOf(ctx, &kur8iov1alpha1.KuratioIncident{}, client.MatchingLabels{incident.LabelCheck: c.Name})).To(Succeed())
		})

		got := run()
		keys := make([]string, 0, len(got))
		for k := range got {
			keys = append(keys, k)
		}
		// Not "good", "mutual" (it wants a client certificate, so it
		// answers) or the one without a caBundle.
		Expect(keys).To(ConsistOf(
			"Service/"+ns+"/expired", "Service/"+ns+"/frozen", "Service/"+ns+"/refused", "Service/"+ns+"/empty",
			"ValidatingWebhookConfiguration//webhooks-gone", "ValidatingWebhookConfiguration//webhooks-port",
			"CustomResourceDefinition//leftovers.webhooks.example.com"))
		Expect(got["Service/"+ns+"/expired"]["error"]).To(ContainSubstring("expired"))
		Expect(got["Service/"+ns+"/expired"]["effect"]).To(ContainSubstring("go on without it"))
		Expect(got["Service/"+ns+"/expired"]["look-at"]).To(ContainSubstring("caBundle"))
		Expect(got["Service/"+ns+"/frozen"]["error"]).To(ContainSubstring("no TLS answer"))
		Expect(got["Service/"+ns+"/refused"]["error"]).To(ContainSubstring("refused"))
		Expect(got["Service/"+ns+"/empty"]["error"]).To(ContainSubstring("no ready endpoint"))
		Expect(got["ValidatingWebhookConfiguration//webhooks-gone"]).To(SatisfyAll(
			HaveKeyWithValue("webhooks", "gone.example.com"), HaveKeyWithValue("service", ns+"/gone"),
			HaveKeyWithValue("effect", "every request that the webhook matches fails")))
		Expect(got["ValidatingWebhookConfiguration//webhooks-port"]["error"]).To(ContainSubstring("no port 9443"))
		Expect(got["CustomResourceDefinition//leftovers.webhooks.example.com"]).To(SatisfyAll(
			HaveKeyWithValue("effect", ContainSubstring("converted")), HaveKeyWithValue("look-at", ContainSubstring("removed"))))

		By("a second webhook of a Service with another caBundle: only that one is named")
		config("other-ca", fail, "good", nil, otherCA)
		Expect(run()["Service/"+ns+"/good"]).To(SatisfyAll(
			HaveKeyWithValue("configurations", "ValidatingWebhookConfiguration/webhooks-other-ca"),
			HaveKeyWithValue("webhooks", "other-ca.example.com")))

		By("the webhook answers again: its fault clears")
		fixed, fixedCA := webhookCert(host("frozen"), time.Now().Add(time.Hour))
		serve("frozen", &tls.Config{Certificates: []tls.Certificate{fixed}})
		var vwc admissionregistrationv1.ValidatingWebhookConfiguration
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: "webhooks-frozen"}, &vwc)).To(Succeed())
		vwc.Webhooks[0].ClientConfig.CABundle = fixedCA
		Expect(k8sClient.Update(ctx, &vwc)).To(Succeed())
		Expect(run()).NotTo(HaveKey("Service/" + ns + "/frozen"))
	})
})
