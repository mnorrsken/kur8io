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

package probe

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
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// apiServerCert is a self-signed certificate for "kubernetes", as the
// cluster CA would sign it.
func apiServerCert(t *testing.T) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kube-apiserver"},
		DNSNames: []string{"kubernetes"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestAPIServerReadyz(t *testing.T) {
	cert, caPEM := apiServerCert(t)
	ready := true
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer agent-token":
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
		case r.URL.Path != "/readyz" || !r.URL.Query().Has("verbose"):
			http.NotFound(w, r)
		case ready:
			_, _ = w.Write([]byte("[+]ping ok\n[+]etcd ok\nreadyz check passed\n"))
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("[+]ping ok\n[-]etcd failed: reason withheld\n" +
				"[-]etcd-readiness failed: reason withheld\nreadyz check failed\n"))
		}
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	defer srv.Close()

	sa := t.TempDir()
	if err := os.WriteFile(filepath.Join(sa, "ca.crt"), caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sa, "token"), []byte("agent-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeAPIServerReadyz}
	env := &Env{APIServerURL: srv.URL, ServiceAccountDir: sa}

	r := Run(context.Background(), env, src)
	if r["ok"] != true || r["statusCode"] != int64(200) {
		t.Fatalf("ready: %v", r)
	}
	ready = false
	r = Run(context.Background(), env, src)
	if r["ok"] != false || r["statusCode"] != int64(500) ||
		!slices.Equal(r["failedChecks"].([]string), []string{"etcd", "etcd-readiness"}) ||
		r["error"] != "status 500, failed: etcd, etcd-readiness" {
		t.Fatalf("not ready: %v", r)
	}

	// Another CA: the server is not trusted.
	_, otherCA := apiServerCert(t)
	if err := os.WriteFile(filepath.Join(sa, "ca.crt"), otherCA, 0o600); err != nil {
		t.Fatal(err)
	}
	if r = Run(context.Background(), env, src); r["ok"] != false || r["statusCode"] != int64(0) {
		t.Fatalf("untrusted server: %v", r)
	}

	// Nothing listening: no answer.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	env.APIServerURL = "https://" + addr
	if r = Run(context.Background(), env, src); r["ok"] != false || r["statusCode"] != int64(0) {
		t.Fatalf("no server: %v", r)
	}
}
