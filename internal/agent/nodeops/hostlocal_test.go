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

package nodeops

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/mnorrsken/kur8io/internal/agent/distro"
)

func TestReleaseStaleIPs(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	old := time.Now().Add(-time.Hour)
	put := func(path, data string) {
		t.Helper()
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(p, old, old)
	}
	put("etc/cni/net.d/10-bridge.conf", `{"name":"br","type":"bridge","ipam":{"type":"host-local","subnet":"10.1.0.0/24"}}`)
	put("var/lib/cni/networks/br/10.1.0.2", "live\r\neth0")
	put("var/lib/cni/networks/br/10.1.0.3", "gone\r\neth0")
	kubeadm, _ := distro.Get(distro.Kubeadm)
	rt := &fakeRuntime{}
	o := &Ops{HostRoot: root, Distro: kubeadm,
		Runtime: func(context.Context) (runtimeapi.RuntimeServiceClient, func(), error) { return rt, func() {}, nil }}

	// A runtime with no sandbox at all is not trusted.
	if _, err := o.ReleaseStaleIPs(ctx, time.Now(), false); err == nil {
		t.Fatal("released with an empty sandbox list")
	}
	rt.pods = []*runtimeapi.PodSandbox{{Id: "live"}}
	msg, err := o.ReleaseStaleIPs(ctx, time.Now(), true)
	if err != nil || !strings.Contains(msg, "would release 1") || !strings.Contains(msg, "10.1.0.3") {
		t.Fatalf("dry run: %q %v", msg, err)
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/cni/networks/br/10.1.0.3")); err != nil {
		t.Fatal("the dry run released it")
	}
	msg, err = o.ReleaseStaleIPs(ctx, time.Now(), false)
	if err != nil || !strings.Contains(msg, "released 1") {
		t.Fatalf("release: %q %v", msg, err)
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/cni/networks/br/10.1.0.3")); !os.IsNotExist(err) {
		t.Fatal("not released")
	}
	if _, err := os.Stat(filepath.Join(root, "var/lib/cni/networks/br/10.1.0.2")); err != nil {
		t.Fatal("released a live one")
	}
}
