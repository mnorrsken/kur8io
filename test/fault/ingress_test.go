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
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	gatewayCheck     = "networking-gateway-not-programmed"
	routeCheck       = "networking-route-not-programmed"
	certificateCheck = "networking-certificate-not-renewed"
)

// TestIngressControllerHung freezes Traefik, whose liveness probe waits long
// on the fault cluster. Kuratio restarts the pod.
func TestIngressControllerHung(t *testing.T) {
	needTopology(t, topologyNetworking)
	ctx := context.Background()
	defer dump(t)
	quickCheck(t, "networking-ingress-controller-not-ready")
	var pods corev1.PodList
	if err := env.Client.List(ctx, &pods, client.InNamespace("traefik"), client.MatchingLabels{"app.kubernetes.io/name": "traefik"}); err != nil ||
		len(pods.Items) != 1 {
		t.Fatalf("%d Traefik pods: %v", len(pods.Items), err)
	}
	old := &pods.Items[0]

	freeze(t, old.Spec.NodeName, "traefik")
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.KuratioIncident {
		return incidentIn(t, "networking-ingress-controller-not-ready", "traefik", old.Name)
	}, time.Now(), 8*time.Minute)
	if rem.Spec.RunbookRef != "networking-restart-ingress-controller" || !replaced(ctx, old) {
		t.Fatalf("runbook %s ran; the old pod is gone: %t", rem.Spec.RunbookRef, replaced(ctx, old))
	}
}

// TestGatewayNotProgrammed: a Gateway whose TLS Secret is missing, one whose
// class nobody serves, and a route to a Service that is not there. Each is
// reported with the reason; a Gateway and a route that work are not.
func TestGatewayNotProgrammed(t *testing.T) {
	needTopology(t, topologyNetworking)
	defer dump(t)
	quickCheck(t, gatewayCheck)
	quickCheck(t, routeCheck)
	const ns = "default"
	apply(t, `
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: gw-works, namespace: default}
spec: {gatewayClassName: traefik, listeners: [{name: web, port: 8000, protocol: HTTP}]}
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: gw-no-secret, namespace: default}
spec:
  gatewayClassName: traefik
  listeners: [{name: secure, port: 8443, protocol: HTTPS, hostname: a.example.com, tls: {certificateRefs: [{name: not-there}]}}]
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: gw-no-class, namespace: default}
spec: {gatewayClassName: nobody, listeners: [{name: web, port: 8000, protocol: HTTP}]}
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: route-works, namespace: default}
spec: {parentRefs: [{name: gw-works}], rules: [{backendRefs: [{name: kubernetes, port: 443}]}]}
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: route-no-service, namespace: default}
spec: {parentRefs: [{name: gw-works}], rules: [{backendRefs: [{name: not-there, port: 80}]}]}
`)
	reported(t, gatewayCheck, ns, "gw-no-secret", "secure ", 4*time.Minute)
	reported(t, gatewayCheck, ns, "gw-no-class", "nobody", 4*time.Minute)
	reported(t, routeCheck, ns, "route-no-service", "ResolvedRefs", 4*time.Minute)
	for check, name := range map[string]string{gatewayCheck: "gw-works", routeCheck: "route-works"} {
		if inc := incidentIn(t, check, ns, name); inc != nil {
			t.Errorf("%s about %s, which works: %v", check, name, inc.Status.Evidence)
		}
	}
}

// TestCertificateNotRenewed: a certificate whose issuer is missing, and one
// that is past its renewal time because cert-manager does not run.
func TestCertificateNotRenewed(t *testing.T) {
	needTopology(t, topologyNetworking)
	ctx := context.Background()
	defer dump(t)
	const ns = "default"
	certificate := func(name, issuer string) string {
		return fmt.Sprintf(`
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: %s, namespace: default}
spec: {secretName: %s, dnsNames: [%s.example.com], issuerRef: {name: %s}}
---`, name, name, name, issuer)
	}
	apply(t, `
apiVersion: cert-manager.io/v1
kind: Issuer
metadata: {name: fault-self-signed, namespace: default}
spec: {selfSigned: {}}
---`+certificate("cert-works", "fault-self-signed"))
	cert := &unstructured.Unstructured{}
	cert.SetAPIVersion("cert-manager.io/v1")
	cert.SetKind("Certificate")
	key := client.ObjectKey{Namespace: ns, Name: "cert-works"}
	eventually(t, "the good certificate is issued", 2*time.Minute, func() (bool, string) {
		err := env.Client.Get(ctx, key, cert)
		at, _, _ := unstructured.NestedString(cert.Object, "status", "renewalTime")
		return err == nil && at != "", fmt.Sprint(at, err)
	})
	quickCheck(t, certificateCheck)
	apply(t, certificate("cert-no-issuer", "not-there"))
	reported(t, certificateCheck, ns, "cert-no-issuer", "Issuer/not-there", 5*time.Minute)
	if inc := incidentIn(t, certificateCheck, ns, "cert-works"); inc != nil {
		t.Fatalf("incident about a certificate that is fine: %v", inc.Status.Evidence)
	}

	scale := func(replicas int32) {
		var d appsv1.Deployment
		if err := env.Client.Get(ctx, client.ObjectKey{Namespace: "cert-manager", Name: "cert-manager"}, &d); err != nil {
			t.Fatal(err)
		}
		d.Spec.Replicas = &replicas
		if err := env.Client.Update(ctx, &d); err != nil {
			t.Fatal(err)
		}
	}
	scale(0)
	t.Cleanup(func() { scale(1) })
	eventually(t, "cert-manager is gone", 2*time.Minute, func() (bool, string) {
		var pods corev1.PodList
		err := env.Client.List(ctx, &pods, client.InNamespace("cert-manager"), client.MatchingLabels{"app.kubernetes.io/component": "controller"})
		return err == nil && len(pods.Items) == 0, fmt.Sprint(len(pods.Items), err)
	})
	if err := env.Client.Get(ctx, key, cert); err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	_ = unstructured.SetNestedField(cert.Object, due, "status", "renewalTime")
	if err := env.Client.Status().Update(ctx, cert); err != nil {
		t.Fatal(err)
	}
	reported(t, certificateCheck, ns, "cert-works", due, 4*time.Minute)
}
