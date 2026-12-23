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
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestAPIServerStorage(t *testing.T) {
	cert, caPEM := apiServerCert(t)
	sa := t.TempDir()
	if err := os.WriteFile(filepath.Join(sa, "ca.crt"), caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	proc := t.TempDir()
	if err := os.WriteFile(filepath.Join(proc, "meminfo"), []byte("MemTotal: 2048 kB\nMemAvailable: 1024 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const mib = 1 << 20
	size := func(resource string, bytes, objects int64) map[string]any {
		return map[string]any{"resource": resource, "bytes": bytes, "objects": objects}
	}
	for _, tc := range []struct {
		name, metrics string
		known         bool
		total         int64
		largest       []any
	}{
		{name: "sizes and counts", metrics: `# HELP apiserver_resource_size_estimate_bytes [ALPHA] Estimated size
apiserver_resource_size_estimate_bytes{group="",resource="configmaps"} 2.097152e+06
apiserver_resource_size_estimate_bytes{group="aquasecurity.github.io",resource="sbomreports"} 3.145728e+08
apiserver_resource_size_estimate_bytes{group="",resource="secrets"} -1
apiserver_resource_objects{group="",resource="configmaps"} 12
apiserver_resource_objects{group="aquasecurity.github.io",resource="sbomreports"} 461
apiserver_storage_objects{resource="pods"} 7
`, known: true, total: 302 * mib, largest: []any{
			size("sbomreports.aquasecurity.github.io", 300*mib, 461),
			size("configmaps", 2*mib, 12)}},
		{name: "sizes without counts", metrics: `apiserver_resource_size_estimate_bytes{group="",resource="pods"} 1048576
`, known: true, total: mib, largest: []any{size("pods", mib, -1)}},
		{name: "an older API server", metrics: "apiserver_storage_objects{resource=\"pods\"} 7\n", largest: []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.metrics))
			}))
			srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
			srv.StartTLS()
			defer srv.Close()
			r := emptyResult()
			apiServerStorage(context.Background(), &Env{APIServerURL: srv.URL, ServiceAccountDir: sa, ProcRoot: proc}, r)
			if r["ok"] != true || r["memTotalBytes"] != int64(2*mib) || r["known"] != tc.known || r["totalBytes"] != tc.total || !reflect.DeepEqual(r["largest"], tc.largest) {
				t.Fatalf("got %v", r)
			}
		})
	}
}
