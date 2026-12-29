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
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// DefaultServiceAccountDir is where a pod finds its service account.
const DefaultServiceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// maxReadyzBody bounds the verbose /readyz answer (a few kB).
const maxReadyzBody = 64 << 10

// maxFailedChecks bounds failedChecks in a result.
const maxFailedChecks = 10

// apiServerReadyz asks the node's own API server for /readyz?verbose. It
// trusts the cluster CA and names the server "kubernetes" (in every API
// server certificate), and sends the agent's token, since some distributions
// turn anonymous access off. It adds:
//
//	url           string
//	statusCode    int, 0 without an answer
//	failedChecks  list of string, the checks /readyz reports failed
//
// and, when it is not ready, the fields of staticPod. ok means 200.
func apiServerReadyz(ctx context.Context, env *Env, r Result) {
	r["statusCode"], r["failedChecks"] = int64(0), []string{}
	r["container"], r["lastExit"], r["lastLog"] = "", "", ""
	defer func() {
		if r["ok"] != true {
			staticPod(ctx, env, "kube-apiserver", r)
		}
	}()
	resp, err := apiServerGet(ctx, env, "/readyz?verbose", r)
	if err != nil {
		r.fail(err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	r["statusCode"] = int64(resp.StatusCode)
	failed := failedChecks(io.LimitReader(resp.Body, maxReadyzBody))
	r["failedChecks"] = failed
	if resp.StatusCode != http.StatusOK {
		msg := fmt.Sprintf("status %d", resp.StatusCode)
		if len(failed) > 0 {
			msg += ", failed: " + strings.Join(failed, ", ")
		}
		r.fail(errors.New(msg))
	}
}

// apiServerGet sends a GET for path to the node's own API server, trusting
// the cluster CA, naming the server "kubernetes" (in every API server
// certificate) and sending the agent's token. It sets r["url"].
func apiServerGet(ctx context.Context, env *Env, path string, r Result) (*http.Response, error) {
	base := env.APIServerURL
	if base == "" {
		if len(env.Distro.APIEndpoints) == 0 {
			r["url"] = ""
			return nil, errors.New("the distribution has no local API server endpoint")
		}
		base = "https://" + env.Distro.APIEndpoints[0]
	}
	url := strings.TrimSuffix(base, "/") + path
	r["url"] = url
	dir := env.ServiceAccountDir
	if dir == "" {
		dir = DefaultServiceAccountDir
	}
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return nil, fmt.Errorf("reading the cluster CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the cluster CA holds no certificate")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if tok, err := os.ReadFile(filepath.Join(dir, "token")); err == nil {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	client := &http.Client{Transport: &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{RootCAs: pool, ServerName: "kubernetes", MinVersion: tls.VersionTLS12},
	}}
	return client.Do(req)
}

// failedChecks reads the "[-]name failed: ..." lines of a verbose health
// answer.
func failedChecks(body io.Reader) []string {
	out := []string{}
	sc := bufio.NewScanner(body)
	for sc.Scan() && len(out) < maxFailedChecks {
		rest, ok := strings.CutPrefix(sc.Text(), "[-]")
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(rest, " ")
		out = append(out, name)
	}
	return out
}
