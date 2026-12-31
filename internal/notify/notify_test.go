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
*/package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	nodeName = "bender"
	noMatch  = "no runbook matches"
)

var since = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

func testIncident() *kur8iov1alpha1.KuratioIncident {
	first := metav1.NewTime(since.Add(-time.Hour))
	return &kur8iov1alpha1.KuratioIncident{
		Name: "kubelet-healthz-abc",
		Spec: kur8iov1alpha1.IncidentSpec{
			Domain: "node", CheckRef: "kubelet-healthz", NodeName: nodeName,
			Target: kur8iov1alpha1.Target{Kind: "Node", Name: nodeName},
		},
		Status: kur8iov1alpha1.IncidentStatus{
			Phase: kur8iov1alpha1.IncidentUndiagnosed, UndiagnosedReason: kur8iov1alpha1.UndiagnosedNoMatch,
			FirstSeenTime: &first,
			Evidence:      []kur8iov1alpha1.EvidenceEntry{{Name: "error", Value: "status 503"}},
			History:       []kur8iov1alpha1.HistoryEntry{{Time: metav1.NewTime(since), Phase: kur8iov1alpha1.IncidentUndiagnosed, Message: noMatch}},
			Bundle:        &kur8iov1alpha1.EvidenceBundle{CollectedTime: metav1.NewTime(since), Runbooks: []string{"restart-kubelet"}},
		},
	}
}

type recorder struct {
	mu     sync.Mutex
	paths  []string
	bodies [][]byte
	status int
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, req.URL.Path)
	r.bodies = append(r.bodies, body)
	if req.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	if r.status != 0 {
		w.WriteHeader(r.status)
	}
}

func TestWebhook(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	s := &Sender{Client: srv.Client()}
	ctx := context.Background()
	inc := testIncident()

	if err := s.Webhook(ctx, srv.URL+"/hooks/secret-token", Notice{Status: StatusUndiagnosed, Incident: inc, Since: since}); err != nil {
		t.Fatal(err)
	}
	var p Payload
	if err := json.Unmarshal(rec.bodies[0], &p); err != nil {
		t.Fatal(err)
	}
	if p.Status != StatusUndiagnosed || p.Reason != "NoMatch" || p.Message != noMatch ||
		p.Bundle == nil || p.Bundle.Runbooks[0] != "restart-kubelet" || !p.Since.Equal(since) ||
		p.Evidence[0].Value != "status 503" || !strings.Contains(p.Command, inc.Name) {
		t.Fatalf("payload = %+v", p)
	}

	// The resolved notice carries no bundle.
	inc.Status.Phase = kur8iov1alpha1.IncidentResolved
	if err := s.Webhook(ctx, srv.URL, Notice{Status: StatusResolved, Incident: inc, Since: since}); err != nil {
		t.Fatal(err)
	}
	p = Payload{}
	_ = json.Unmarshal(rec.bodies[1], &p)
	if p.Status != StatusResolved || p.Bundle != nil {
		t.Fatalf("resolved payload = %+v", p)
	}

	// Errors do not show the path, which may hold a token.
	rec.status = http.StatusBadGateway
	err := s.Webhook(ctx, srv.URL+"/hooks/secret-token", Notice{Status: StatusUndiagnosed, Incident: inc, Since: since})
	if err == nil || !strings.Contains(err.Error(), "status 502") || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("err = %v", err)
	}
	srv.Close()
	err = s.Webhook(ctx, srv.URL+"/hooks/secret-token", Notice{Status: StatusUndiagnosed, Incident: inc, Since: since})
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("err = %v", err)
	}
	if err := s.Webhook(ctx, "ftp://x/y", Notice{Incident: inc}); err == nil {
		t.Fatal("an ftp URL was accepted")
	}
}

func TestAlert(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	s := &Sender{Client: srv.Client()}
	inc := testIncident()
	ends := since.Add(4 * time.Minute)
	if err := s.Alert(context.Background(), srv.URL+"/", Notice{Status: StatusUndiagnosed, Incident: inc, Since: since}, ends); err != nil {
		t.Fatal(err)
	}
	if rec.paths[0] != "/api/v2/alerts" {
		t.Fatalf("path = %s", rec.paths[0])
	}
	var alerts []alert
	if err := json.Unmarshal(rec.bodies[0], &alerts); err != nil {
		t.Fatal(err)
	}
	a := alerts[0]
	if len(alerts) != 1 || a.Labels["alertname"] != AlertName || a.Labels["incident"] != inc.Name ||
		a.Labels["node"] != nodeName || a.Labels["reason"] != "NoMatch" || !a.StartsAt.Equal(since) ||
		!a.EndsAt.Equal(ends) || a.Annotations["description"] != noMatch {
		t.Fatalf("alert = %+v", a)
	}
	if _, ok := a.Labels["target_namespace"]; ok {
		t.Fatal("cluster-scoped target got a namespace label")
	}
	if _, ok := a.Labels["namespace"]; ok || !strings.Contains(a.Annotations["command"], "kuratioincident.kur8io.nlforge.se "+inc.Name+" -o") {
		t.Fatalf("alert = %+v", a)
	}

	// Kuratio Workloads: the namespace routes the alert to the team.
	inc.Namespace = "shop"
	if err := s.Alert(context.Background(), srv.URL, Notice{Status: StatusUndiagnosed, Incident: inc, Since: since}, ends); err != nil {
		t.Fatal(err)
	}
	alerts = nil
	if err := json.Unmarshal(rec.bodies[1], &alerts); err != nil {
		t.Fatal(err)
	}
	if a := alerts[0]; a.Labels["namespace"] != "shop" ||
		!strings.Contains(a.Annotations["command"], "kuratioappincident.workloads.kur8io.nlforge.se "+inc.Name+" -n shop") {
		t.Fatalf("alert = %+v", a)
	}
}

// One name for all severities would let the usual inhibition rules of
// Alertmanager mute every warning while one critical alert fires.
func TestAlertSeverity(t *testing.T) {
	for _, tt := range []struct {
		severity    kur8iov1alpha1.Severity
		remediation string
		label       kur8iov1alpha1.Severity
		alert       string
	}{
		{"", "", kur8iov1alpha1.SeverityWarning, "KuratioUndiagnosed"},
		{kur8iov1alpha1.SeverityWarning, "", kur8iov1alpha1.SeverityWarning, "KuratioUndiagnosed"},
		{kur8iov1alpha1.SeverityCritical, "", kur8iov1alpha1.SeverityCritical, "KuratioUndiagnosedCritical"},
		{kur8iov1alpha1.SeverityInfo, "", kur8iov1alpha1.SeverityInfo, "KuratioUndiagnosedInfo"},
		{"", "fix-1", kur8iov1alpha1.SeverityWarning, "KuratioRemediationHeld"},
		{kur8iov1alpha1.SeverityCritical, "fix-1", kur8iov1alpha1.SeverityCritical, "KuratioRemediationHeldCritical"},
	} {
		t.Run(tt.alert+"/"+string(tt.severity), func(t *testing.T) {
			rec := &recorder{}
			srv := httptest.NewServer(rec)
			defer srv.Close()
			inc := testIncident()
			inc.Status.Severity = tt.severity
			n := Notice{Status: StatusUndiagnosed, Incident: inc, Since: since, Remediation: tt.remediation}
			if err := (&Sender{Client: srv.Client()}).Alert(context.Background(), srv.URL, n, since); err != nil {
				t.Fatal(err)
			}
			var alerts []alert
			if err := json.Unmarshal(rec.bodies[0], &alerts); err != nil {
				t.Fatal(err)
			}
			if l := alerts[0].Labels; l["severity"] != string(tt.label) || l["alertname"] != tt.alert {
				t.Errorf("labels = %v, want severity %s, alertname %s", l, tt.label, tt.alert)
			}
			if p := NewPayload(n); p.Severity != tt.label {
				t.Errorf("webhook severity = %q, want %q", p.Severity, tt.label)
			}
		})
	}
}

func TestGroup(t *testing.T) {
	const name = "g-1"
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	n := Notice{Status: StatusUndiagnosed, Incident: testIncident(), Since: since}
	if p := NewPayload(n); p.Group != "" {
		t.Fatalf("group %q without one", p.Group)
	}
	s := &Sender{Client: srv.Client()}
	for _, group := range []string{"", name} {
		n.Group = group
		if err := s.Alert(context.Background(), srv.URL, n, since); err != nil {
			t.Fatal(err)
		}
	}
	var without, with []alert
	if err := errors.Join(json.Unmarshal(rec.bodies[0], &without), json.Unmarshal(rec.bodies[1], &with)); err != nil {
		t.Fatal(err)
	}
	if _, ok := without[0].Labels["group"]; ok || with[0].Labels["group"] != name || NewPayload(n).Group != name {
		t.Fatalf("labels %v and %v", without[0].Labels, with[0].Labels)
	}
}

// The descriptions of the rules are in the webhook's body and in annotations:
// a changed text must not make another alert, as a label would.
func TestDescriptions(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	s := &Sender{Client: srv.Client()}
	n := Notice{Status: StatusHeld, Incident: testIncident(), Since: since, Remediation: "rem", Message: "no quorum"}
	send := func(n Notice) alert {
		t.Helper()
		if err := s.Alert(context.Background(), srv.URL, n, since); err != nil {
			t.Fatal(err)
		}
		var a []alert
		if err := json.Unmarshal(rec.bodies[len(rec.bodies)-1], &a); err != nil {
			t.Fatal(err)
		}
		return a[0]
	}
	without := send(n)
	n.CheckDescription, n.RunbookDescription = "The kubelet does not answer.", "Restarts the kubelet."
	with := send(n)
	if !maps.Equal(with.Labels, without.Labels) {
		t.Errorf("labels = %v, without descriptions %v", with.Labels, without.Labels)
	}
	if a := with.Annotations; a["check_description"] != n.CheckDescription || a["runbook_description"] != n.RunbookDescription ||
		a["description"] != n.Message {
		t.Errorf("annotations = %v", a)
	}
	if a := without.Annotations; len(a) != 3 {
		t.Errorf("annotations of rules without a description = %v", a)
	}
	if p := NewPayload(n); p.CheckDescription != n.CheckDescription || p.RunbookDescription != n.RunbookDescription {
		t.Errorf("payload = %+v", p)
	}
}

func TestServiceDialer(t *testing.T) {
	rec := &recorder{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	host, portStr, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	port, _ := strconv.Atoi(portStr)

	s := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(s)
	web := "web"
	ready, notReady := true, false
	target := int32(port)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		&corev1.Service{Name: "alertmanager", Namespace: "monitoring",
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: web, Port: 9093}}}},
		&discoveryv1.EndpointSlice{
			Name: "alertmanager-1", Namespace: "monitoring",
			Labels:      map[string]string{discoveryv1.LabelServiceName: "alertmanager"},
			AddressType: discoveryv1.AddressTypeIPv4,
			Ports:       []discoveryv1.EndpointPort{{Name: &web, Port: &target}},
			Endpoints: []discoveryv1.Endpoint{
				{Addresses: []string{"192.0.2.1"}, Conditions: discoveryv1.EndpointConditions{Ready: &notReady}},
				{Addresses: []string{host}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}},
			},
		},
	).Build()

	sender := &Sender{Client: NewHTTPClient(c)}
	inc := testIncident()
	for _, u := range []string{"http://alertmanager.monitoring.svc:9093", "http://alertmanager.monitoring.svc.cluster.local:9093/"} {
		if err := sender.Alert(context.Background(), u, Notice{Incident: inc, Since: since}, since); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
	}
	if len(rec.paths) != 2 {
		t.Fatalf("%d posts arrived", len(rec.paths))
	}

	d := &ServiceDialer{Reader: c, Timeout: time.Second}
	addrs, err := d.endpoints(context.Background(), "monitoring", "alertmanager", "9093")
	if err != nil || len(addrs) != 1 || addrs[0] != net.JoinHostPort(host, portStr) {
		t.Fatalf("endpoints = %v, %v; want only the ready one", addrs, err)
	}
	for _, tt := range []struct{ addr, err string }{
		{"alertmanager.monitoring.svc:80", "no TCP port 80"},
		{"missing.monitoring.svc:9093", "reading service"},
	} {
		if _, err := d.DialContext(context.Background(), "tcp", tt.addr); err == nil || !strings.Contains(err.Error(), tt.err) {
			t.Errorf("%s: err = %v", tt.addr, err)
		}
	}
	// A plain host:port is dialed directly.
	conn, err := d.DialContext(context.Background(), "tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if IsServiceHost("example.com") || IsServiceHost("a.b.svc.example.com") || !IsServiceHost("a.b.svc") {
		t.Fatal("IsServiceHost")
	}
}
