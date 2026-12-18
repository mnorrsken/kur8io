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
	"os"
	"path/filepath"
	"testing"
	"time"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
)

func TestHostLocalIPAM(t *testing.T) {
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
	put("etc/cni/net.d/10-bridge.conf", `{"name":"br","type":"bridge","ipam":{"type":"host-local","ranges":[[{"subnet":"10.1.0.0/30"}]]}}`)
	put("var/lib/cni/networks/br/10.1.0.2", "gone\r\neth0")
	kubeadm, _ := distro.Get(distro.Kubeadm)
	env := &Env{HostRoot: root, Distro: kubeadm,
		Sandboxes: func(context.Context) (map[string]bool, error) { return map[string]bool{"live": true}, nil }}
	r := Run(context.Background(), env, &kur8iov1alpha1.NodeSource{Probe: kur8iov1alpha1.ProbeHostLocalIPAM})
	// A /30 holds one address after the network, gateway and broadcast.
	if r["ok"] != true || r["capacity"] != 1 || r["allocated"] != 1 || r["maxUsedPercent"] != 100.0 ||
		r["stale"] != 1 || r["staleChecked"] != true || r["fullest"] != "br" {
		t.Fatalf("result: %v", r)
	}
}
