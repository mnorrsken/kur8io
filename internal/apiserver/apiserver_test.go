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
*/package apiserver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestParse(t *testing.T) {
	local := []string{"127.0.0.1:6443", "127.0.0.1:6444"}
	tests := []struct {
		in      string
		want    []string
		wantErr bool
	}{
		{in: "", want: nil},
		{in: "local", want: local},
		{in: "local, 10.0.0.1:6443", want: append(slices.Clone(local), "10.0.0.1:6443")},
		{in: "10.0.0.1:6443,local,127.0.0.1:6443", want: []string{"10.0.0.1:6443", "127.0.0.1:6443", "127.0.0.1:6444"}},
		{in: "[fd00::1]:6443", want: []string{"[fd00::1]:6443"}},
		{in: "10.0.0.1", wantErr: true},
		{in: "10.0.0.1:", wantErr: true},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in, local)
		if (err != nil) != tt.wantErr || !slices.Equal(got, tt.want) {
			t.Errorf("Parse(%q) = %v, %v; want %v, error %v", tt.in, got, err, tt.want, tt.wantErr)
		}
	}
}

// closedAddr is an address where nothing listens.
func closedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func TestDialerOrder(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	down := closedAddr(t)
	ctx := context.Background()

	d := &Dialer{Endpoints: []string{down, l.Addr().String()}, Timeout: time.Second}
	conn, err := d.DialContext(ctx, "tcp", "ignored:443")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if d.Current() != l.Addr().String() {
		t.Fatalf("Current = %q", d.Current())
	}

	d = &Dialer{Endpoints: []string{down, closedAddr(t)}, Timeout: time.Second}
	if _, err := d.DialContext(ctx, "tcp", "ignored:443"); err == nil ||
		!strings.Contains(err.Error(), "no API server endpoint answers") || !strings.Contains(err.Error(), down) {
		t.Fatalf("err = %v", err)
	}
	if _, err := (&Dialer{}).DialContext(ctx, "tcp", "x:1"); err == nil {
		t.Fatal("an empty dialer connected")
	}
}

// TestDialerHungServer: the first API server is frozen. It takes connections
// and says nothing.
func TestDialerHungServer(t *testing.T) {
	hung, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hung.Close() }()
	srv, _ := tlsServer(t)
	first, second := hung.Addr().String(), strings.TrimPrefix(srv.URL, "https://")
	d := &Dialer{Endpoints: []string{first, second}, Timeout: time.Second}
	// handshake returns the endpoint it got, and whether TLS worked.
	handshake := func() (string, bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := d.DialContext(ctx, "tcp", "ignored:443")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		ep := d.Current()
		if ep == first {
			_ = conn.SetDeadline(time.Now().Add(100 * time.Millisecond))
		}
		err = tls.Client(conn, &tls.Config{InsecureSkipVerify: true}).HandshakeContext(ctx) //nolint:gosec // A test server.
		return ep, err == nil
	}
	if ep, ok := handshake(); ep != first || ok {
		t.Fatalf("first connection to %s, ok %t", ep, ok)
	}
	for range 2 {
		if ep, ok := handshake(); ep != second || !ok {
			t.Fatalf("after silence: %s, ok %t; want %s", ep, ok, second)
		}
	}
	// It gets another try later: the endpoints are in order of preference.
	d.mu.Lock()
	d.silent[first] = time.Now().Add(-time.Second)
	d.mu.Unlock()
	if ep, _ := handshake(); ep != first {
		t.Fatalf("a minute later: %s; want %s", ep, first)
	}
	// With every endpoint silent, all are still tried, in order.
	d.heard(second, false)
	if got := d.order(); !slices.Equal(got, []string{first, second}) {
		t.Fatalf("all silent: %v", got)
	}
	d.heard(first, true)
	if got := d.order(); got[0] != first {
		t.Fatalf("after an answer: %v", got)
	}
}

const svc = "10.96.0.1:443"

func TestHostPort(t *testing.T) {
	for in, want := range map[string]string{
		"https://10.96.0.1:443": svc,
		"https://10.96.0.1":     svc,
		"https://[fd00::1]":     "[fd00::1]:443",
		"":                      "",
	} {
		if got := HostPort(in); got != want {
			t.Errorf("HostPort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDialerLearned(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	down := closedAddr(t)

	// Learned endpoints come after the configured ones, without duplicates.
	d := &Dialer{Endpoints: []string{down}, Fallback: svc, Timeout: time.Second}
	d.SetLearned([]string{down, l.Addr().String()})
	if got := d.all(); !slices.Equal(got, []string{down, l.Addr().String(), svc}) {
		t.Fatalf("all = %v", got)
	}
	// Direct leaves out the Service.
	if got := d.Direct(); !slices.Equal(got, []string{down, l.Addr().String()}) {
		t.Fatalf("Direct = %v", got)
	}
	conn, err := d.DialContext(context.Background(), "tcp", "ignored:443")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if d.Current() != l.Addr().String() {
		t.Fatalf("Current = %q", d.Current())
	}
}

// tlsServer serves /version with a certificate for ServerName only, signed by
// a CA it returns in PEM.
func tlsServer(t *testing.T) (*httptest.Server, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "apiserver"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{ServerName}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage: x509.KeyUsageDigitalSignature}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"37","gitVersion":"v1.37.3+k3s1"}`))
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

func TestConfig(t *testing.T) {
	srv, caPEM := tlsServer(t)
	addr := strings.TrimPrefix(srv.URL, "https://")
	base := &rest.Config{Host: "https://10.43.0.1:443", BearerToken: "token",
		CAData: caPEM}

	d := &Dialer{Endpoints: []string{closedAddr(t), addr}, Timeout: time.Second}
	cfg := Config(base, d)
	if base.Host != "https://10.43.0.1:443" || base.Dial != nil {
		t.Fatal("Config changed its input")
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	v, err := cs.Discovery().ServerVersion()
	if err != nil {
		t.Fatalf("through the dialer: %v", err)
	}
	if v.GitVersion != "v1.37.3+k3s1" || d.Current() != addr {
		t.Fatalf("version %q via %q", v.GitVersion, d.Current())
	}

	// The certificate is checked: one for another name is refused.
	other := rest.CopyConfig(cfg)
	other.ServerName = "example.com"
	cs, _ = kubernetes.NewForConfig(other)
	if _, err := cs.Discovery().ServerVersion(); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("a wrong server name was accepted: %v", err)
	}
}
