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
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// maxCertFile is the largest file the Certificates probe reads.
const maxCertFile = 1 << 20

// rotatedCert matches the dated files the kubelet keeps after it rotates a
// certificate (kubelet-client-2026-01-02-03-04-05.pem); only the -current
// one is in use.
var rotatedCert = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}-\d{2}-\d{2}-\d{2}\.pem$`)

// certificates reads the certificates in the distribution's CertDirs: the
// .crt and .pem files directly in each folder, the first certificate of
// each file (a bundle's leaf). Folders that do not exist are skipped. It
// adds:
//
//	certificates  list of {path string, subject string, notAfter string
//	              (RFC 3339), daysLeft double}, soonest first
//	soonest       path of the one that expires first, empty if none
//	minDaysLeft   double, its days left (negative once expired); 36500
//	              without certificates
//	unreadable    list of string, files that hold no certificate that parses
//
// ok is false only when a folder that exists cannot be read.
func certificates(env *Env, now time.Time, r Result) {
	type cert struct {
		path, subject string
		notAfter      time.Time
	}
	var certs []cert
	unreadable := []string{}
	for _, dir := range env.Distro.CertDirs {
		entries, err := os.ReadDir(filepath.Join(env.HostRoot, dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			r.fail(err)
			continue
		}
		for _, e := range entries {
			name := e.Name()
			ext := path.Ext(name)
			if (ext != ".crt" && ext != ".pem") || e.IsDir() || rotatedCert.MatchString(name) {
				continue
			}
			p := path.Join(dir, name)
			c, err := readCert(filepath.Join(env.HostRoot, p))
			if err != nil {
				unreadable = append(unreadable, p)
				continue
			}
			certs = append(certs, cert{path: p, subject: c.Subject.String(), notAfter: c.NotAfter})
		}
	}
	slices.SortFunc(certs, func(a, b cert) int {
		if c := a.notAfter.Compare(b.notAfter); c != 0 {
			return c
		}
		return strings.Compare(a.path, b.path)
	})
	list := make([]any, 0, len(certs))
	for _, c := range certs {
		list = append(list, map[string]any{"path": c.path, "subject": c.subject,
			"notAfter": c.notAfter.UTC().Format(time.RFC3339), "daysLeft": daysLeft(c.notAfter, now)})
	}
	r["certificates"], r["unreadable"] = list, unreadable
	r["soonest"], r["minDaysLeft"] = "", 36500.0
	if len(certs) > 0 {
		r["soonest"], r["minDaysLeft"] = certs[0].path, daysLeft(certs[0].notAfter, now)
	}
}

func daysLeft(notAfter, now time.Time) float64 {
	return float64(notAfter.Sub(now).Round(time.Minute)) / float64(24*time.Hour)
}

// readCert returns the first certificate in a PEM file. Other blocks, such
// as a key in the kubelet's combined .pem, are skipped unparsed.
func readCert(name string) (*x509.Certificate, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	rest, err := io.ReadAll(io.LimitReader(f, maxCertFile))
	if err != nil {
		return nil, err
	}
	for {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			return nil, fmt.Errorf("%s: no certificate", name)
		}
		if b.Type == "CERTIFICATE" {
			return x509.ParseCertificate(b.Bytes)
		}
	}
}
