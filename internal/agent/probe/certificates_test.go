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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/internal/agent/distro"
)

// writeCert writes a self-signed certificate that expires at notAfter, and
// its key after it when withKey, like the kubelet's combined .pem.
func writeCert(t *testing.T, name, cn string, notAfter time.Time, withKey bool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: notAfter.Add(-365 * 24 * time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if withKey {
		kd, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		data = append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), data...)
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCertificates(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	pki := filepath.Join(root, "etc", "kubernetes", "pki")
	kubelet := filepath.Join(root, "var", "lib", "kubelet", "pki")
	writeCert(t, filepath.Join(pki, "apiserver.crt"), "kube-apiserver", now.Add(20*24*time.Hour), false)
	writeCert(t, filepath.Join(pki, "ca.crt"), "kubernetes", now.Add(9*365*24*time.Hour), false)
	// A key, a subfolder and a file that is no certificate are not read.
	if err := os.WriteFile(filepath.Join(pki, "apiserver.key"), []byte("not read"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCert(t, filepath.Join(pki, "sub", "old.crt"), "old", now.Add(-time.Hour), false)
	if err := os.WriteFile(filepath.Join(pki, "broken.crt"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeCert(t, filepath.Join(kubelet, "kubelet-client-current.pem"), "system:node:w1", now.Add(300*24*time.Hour), true)
	// The kubelet keeps old rotated files: not in use.
	writeCert(t, filepath.Join(kubelet, "kubelet-client-2025-01-02-03-04-05.pem"), "system:node:w1", now.Add(-24*time.Hour), true)

	env := &Env{HostRoot: root, Distro: distro.Distribution{
		CertDirs: []string{"/etc/kubernetes/pki", "/var/lib/kubelet/pki", "/missing"}}}
	r := emptyResult()
	certificates(env, now, r)
	if r["ok"] != true {
		t.Fatalf("not ok: %v", r["error"])
	}
	if r["soonest"] != "/etc/kubernetes/pki/apiserver.crt" || r["minDaysLeft"] != 20.0 {
		t.Fatalf("soonest %v, %v days", r["soonest"], r["minDaysLeft"])
	}
	list := r["certificates"].([]any)
	if len(list) != 3 {
		t.Fatalf("certificates %v", list)
	}
	if c := list[1].(map[string]any); c["path"] != "/var/lib/kubelet/pki/kubelet-client-current.pem" ||
		c["subject"] != "CN=system:node:w1" || c["daysLeft"] != 300.0 {
		t.Fatalf("kubelet certificate %v", c)
	}
	if u := r["unreadable"].([]string); len(u) != 1 || u[0] != "/etc/kubernetes/pki/broken.crt" {
		t.Fatalf("unreadable %v", u)
	}

	r = emptyResult()
	certificates(&Env{HostRoot: root}, now, r)
	if r["soonest"] != "" || r["minDaysLeft"] != 36500.0 || len(r["certificates"].([]any)) != 0 {
		t.Fatalf("no folders: %v", r)
	}
}

// emptyResult is what Run starts a probe with.
func emptyResult() Result { return Result{"ok": true, "error": ""} }
