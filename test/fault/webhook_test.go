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
	"encoding/pem"
	"fmt"
	"math/big"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	serverNamespace = "kur8io-fault-webhook"
	serverName      = "server"
	// serverProcess is the test server's process name, as pkill -x sees it.
	serverProcess  = "faultserver"
	webhookCheck   = "api-machinery-webhook-failing-closed"
	apiServiceName = "v1.kur8io-fault.example.com"
)

// serverCert makes a CA and a serving certificate for the test server's
// Service, and returns the CA, the certificate and the key in PEM.
func serverCert(t *testing.T) (ca, cert, key []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kur8io fault test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host := serverName + "." + serverNamespace + ".svc"
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(2),
		Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
		caTmpl, &k.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

// startServer runs the test server behind a Service and returns its CA. The
// namespace goes at the end of the test.
func startServer(ctx context.Context, t *testing.T) []byte {
	t.Helper()
	ca, cert, key := serverCert(t)
	labels := map[string]string{"app": serverName}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: serverNamespace}}
	objs := []client.Object{
		ns,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: serverName + "-tls", Namespace: serverNamespace},
			Type: corev1.SecretTypeTLS, Data: map[string][]byte{"tls.crt": cert, "tls.key": key}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: serverName, Namespace: serverNamespace},
			Spec: corev1.ServiceSpec{Selector: labels,
				Ports: []corev1.ServicePort{{Port: 443, TargetPort: intstr.FromInt32(8443)}}}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: serverName, Namespace: serverNamespace},
			Spec: appsv1.DeploymentSpec{
				Replicas: new(int32(1)),
				Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: labels},
					Spec: corev1.PodSpec{
						// A frozen process ignores SIGTERM: the kubelet kills
						// it after this.
						TerminationGracePeriodSeconds: new(int64(5)),
						Containers: []corev1.Container{{
							Name: serverName, Image: getenv("FAULT_SERVER_IMG", "kur8io-fault-server:dev"),
							ImagePullPolicy: corev1.PullNever,
							Ports:           []corev1.ContainerPort{{ContainerPort: 8443}},
							// A TCP probe: a frozen process still takes connections
							// (the kernel accepts them), so the pod stays ready and
							// in the endpoints while it does not answer, the fault
							// these tests model. An HTTP probe would take it out of
							// the endpoints, and the APIService would report
							// MissingEndpoints, which goes to a human.
							ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{
								Port: intstr.FromInt32(8443)}}, PeriodSeconds: 2},
							VolumeMounts: []corev1.VolumeMount{{Name: "tls", MountPath: "/tls", ReadOnly: true}},
						}},
						Volumes: []corev1.Volume{{Name: "tls", VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{SecretName: serverName + "-tls"}}}},
					},
				},
			}},
	}
	for _, o := range objs {
		if err := env.Client.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	// Wait until the namespace is gone: the next test makes it again.
	t.Cleanup(func() {
		_ = env.Client.Delete(ctx, ns)
		eventually(t, "test server namespace gone", 3*time.Minute, func() (bool, string) {
			err := env.Client.Get(ctx, client.ObjectKeyFromObject(ns), &corev1.Namespace{})
			return apierrors.IsNotFound(err), fmt.Sprint(err)
		})
	})
	eventually(t, "test server ready", 3*time.Minute, func() (bool, string) {
		var d appsv1.Deployment
		if err := env.Client.Get(ctx, client.ObjectKey{Namespace: serverNamespace, Name: serverName}, &d); err != nil {
			return false, err.Error()
		}
		return d.Status.AvailableReplicas == 1, fmt.Sprintf("%d available", d.Status.AvailableReplicas)
	})
	return ca
}

// freezeServer stops the test server's process on its node, as a process
// that hangs, and lets it go again at the end of the test.
func freezeServer(ctx context.Context, t *testing.T) string {
	t.Helper()
	var pods corev1.PodList
	if err := env.Client.List(ctx, &pods, client.InNamespace(serverNamespace), client.MatchingLabels{"app": serverName}); err != nil ||
		len(pods.Items) != 1 {
		t.Fatalf("server pods: %d, %v", len(pods.Items), err)
	}
	node, uid := pods.Items[0].Spec.NodeName, pods.Items[0].UID
	t.Cleanup(func() { _, _ = onNode(node, "pkill", "-CONT", "-x", serverProcess) })
	nodeExec(t, node, "pkill", "-STOP", "-x", serverProcess)
	t.Logf("froze %s on %s", serverProcess, node)
	return string(uid)
}

// serverReplaced waits for a new, ready server pod in place of the frozen one.
func serverReplaced(ctx context.Context, t *testing.T, frozen string) {
	t.Helper()
	eventually(t, "a new server pod", 3*time.Minute, func() (bool, string) {
		var pods corev1.PodList
		if err := env.Client.List(ctx, &pods, client.InNamespace(serverNamespace), client.MatchingLabels{"app": serverName}); err != nil {
			return false, err.Error()
		}
		for _, p := range pods.Items {
			if string(p.UID) == frozen {
				return false, "the frozen pod is still there"
			}
		}
		return len(pods.Items) == 1, fmt.Sprintf("%d pods", len(pods.Items))
	})
}

// TestWebhookFailingClosed registers a webhook that fails closed for the
// controller's dry-run objects only, and freezes its server: the dry-run
// creates fail, and Kuratio restarts the server's pod.
func TestWebhookFailingClosed(t *testing.T) {
	if env.Topology != "basic" && env.Topology != topologyK3s {
		t.Skip("needs the basic kind topology or the k3s lab")
	}
	ctx := context.Background()
	defer dump(t)
	ca := startServer(ctx, t)
	none := admissionregistrationv1.SideEffectClassNone
	fail := admissionregistrationv1.Fail
	path := "/validate"
	vwc := &admissionregistrationv1.ValidatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: "kur8io-fault-test"},
		Webhooks: []admissionregistrationv1.ValidatingWebhook{{
			Name: "probe.kur8io-fault.example.com",
			ClientConfig: admissionregistrationv1.WebhookClientConfig{CABundle: ca,
				Service: &admissionregistrationv1.ServiceReference{Namespace: serverNamespace, Name: serverName, Path: &path}},
			// Only the controller's dry-run objects: the test blocks
			// nothing else.
			ObjectSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "kur8io-admission-probe"}},
			Rules: []admissionregistrationv1.RuleWithOperations{{
				Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create},
				APIGroups:  []string{""}, APIVersions: []string{"v1"}, Resources: []string{"pods", "configmaps"},
			}},
			FailurePolicy:           &fail,
			SideEffects:             &none,
			TimeoutSeconds:          new(int32(5)),
			AdmissionReviewVersions: []string{"v1"},
		}},
	}
	if err := env.Client.Create(ctx, vwc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, vwc) })
	shortCooldown(t, "api-machinery-restart-webhook-pods")
	// A working webhook is no fault.
	time.Sleep(2 * time.Minute)
	if inc := incidentForTarget(ctx, webhookCheck, serverName); inc != nil && inc.Status.FaultPresent {
		t.Fatalf("incident while the webhook works: %+v", inc.Status)
	}

	frozen := freezeServer(ctx, t)
	stopped := time.Now()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.Incident {
		return incidentForTarget(ctx, webhookCheck, serverName)
	}, stopped, 10*time.Minute)
	if rem.Spec.RunbookRef != "api-machinery-restart-webhook-pods" {
		t.Fatalf("runbook %s", rem.Spec.RunbookRef)
	}
	if inc := incidentForTarget(ctx, webhookCheck, serverName); inc == nil ||
		inc.Spec.Target.Namespace != serverNamespace || evidence(inc, "webhook") != "probe.kur8io-fault.example.com" {
		t.Fatalf("incident %+v", inc)
	}
	serverReplaced(ctx, t, frozen)
}

// TestAPIServiceUnavailable registers an aggregated API served by the test
// server and freezes it: the APIService turns unavailable, and Kuratio
// restarts the server's pod.
func TestAPIServiceUnavailable(t *testing.T) {
	if env.Topology != "basic" && env.Topology != topologyK3s {
		t.Skip("needs the basic kind topology or the k3s lab")
	}
	ctx := context.Background()
	defer dump(t)
	startServer(ctx, t)
	svc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiregistration.k8s.io/v1",
		"kind":       "APIService",
		"metadata":   map[string]any{"name": apiServiceName},
		"spec": map[string]any{
			"group": "kur8io-fault.example.com", "version": "v1",
			"service":               map[string]any{"namespace": serverNamespace, "name": serverName, "port": int64(443)},
			"insecureSkipTLSVerify": true, "groupPriorityMinimum": int64(1000), "versionPriority": int64(15),
		},
	}}
	if err := env.Client.Create(ctx, svc); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Client.Delete(ctx, svc) })
	available := func() (bool, string) {
		if err := env.Client.Get(ctx, client.ObjectKey{Name: apiServiceName}, svc); err != nil {
			return false, err.Error()
		}
		conds, _, _ := unstructured.NestedSlice(svc.Object, "status", "conditions")
		for _, c := range conds {
			if m, ok := c.(map[string]any); ok && m["type"] == "Available" {
				return m["status"] == "True", fmt.Sprintf("%v: %v", m["reason"], m["message"])
			}
		}
		return false, "no Available condition"
	}
	eventually(t, "APIService available", 3*time.Minute, available)
	shortCooldown(t, "api-machinery-restart-apiservice-pods")

	frozen := freezeServer(ctx, t)
	stopped := time.Now()
	rem := waitRemediated(ctx, t, func() *kur8iov1alpha1.Incident {
		return incidentForTarget(ctx, "api-machinery-apiservice-unavailable", apiServiceName)
	}, stopped, 10*time.Minute)
	if rem.Spec.RunbookRef != "api-machinery-restart-apiservice-pods" {
		t.Fatalf("runbook %s", rem.Spec.RunbookRef)
	}
	serverReplaced(ctx, t, frozen)
	eventually(t, "APIService available again", 3*time.Minute, available)
}
