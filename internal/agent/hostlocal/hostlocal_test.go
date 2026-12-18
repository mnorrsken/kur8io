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

package hostlocal

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func write(t *testing.T, path, data string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCapacity(t *testing.T) {
	for _, tt := range []struct {
		name string
		ipam ipamConf
		want int
	}{
		{"subnet /24", ipamConf{Subnet: "10.42.1.0/24"}, 253},
		{"flannel subnet with host bits", ipamConf{Subnet: "10.42.1.1/24"}, 253},
		{"range", ipamConf{Ranges: [][]struct {
			Subnet     string `json:"subnet"`
			RangeStart string `json:"rangeStart"`
			RangeEnd   string `json:"rangeEnd"`
			Gateway    string `json:"gateway"`
		}{{{Subnet: "10.0.0.0/24", RangeStart: "10.0.0.10", RangeEnd: "10.0.0.19"}}}}, 10},
		{"bad", ipamConf{Subnet: "x"}, 0},
	} {
		if got := capacity(&tt.ipam); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestDiscoverAndRelease(t *testing.T) {
	root := t.TempDir()
	now := time.Now()
	old := now.Add(-time.Hour)
	// kindnet: ptp with host-local in its own dataDir; ignored is the
	// second directory, since the first has a configuration.
	write(t, filepath.Join(root, "etc/cni/net.d/10-kindnet.conflist"), `{"name":"kindnet","plugins":[
		{"type":"ptp","ipam":{"type":"host-local","dataDir":"/run/cni-ipam-state","ranges":[[{"subnet":"10.244.1.0/24"}]]}},
		{"type":"portmap"}]}`, time.Time{})
	write(t, filepath.Join(root, "other/10-flannel.conflist"), `{"name":"cbr0","plugins":[{"type":"flannel"}]}`, time.Time{})
	dir := filepath.Join(root, "run/cni-ipam-state/kindnet")
	write(t, filepath.Join(dir, "10.244.1.2"), "live\r\neth0", old)
	write(t, filepath.Join(dir, "10.244.1.3"), "gone\r\neth0", old)
	write(t, filepath.Join(dir, "10.244.1.4"), "new", now)
	write(t, filepath.Join(dir, "last_reserved_ip.0"), "10.244.1.4", now)

	nets, err := Discover(root, []string{"/etc/cni/net.d", "/other"})
	if err != nil {
		t.Fatal(err)
	}
	if len(nets) != 1 || nets[0].Name != "kindnet" || nets[0].Capacity != 253 || len(nets[0].Allocations) != 3 {
		t.Fatalf("networks: %+v", nets)
	}
	stale := Stale(nets[0], map[string]bool{"live": true}, now)
	if len(stale) != 1 || stale[0].IP != "10.244.1.3" || stale[0].ContainerID != "gone" {
		t.Fatalf("stale: %+v", stale)
	}
	if err := Release(stale[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale[0].Path); !os.IsNotExist(err) {
		t.Fatalf("still there: %v", err)
	}
	// An address handed out again in the meantime is kept.
	write(t, stale[0].Path, "other", old)
	if err := Release(stale[0]); err == nil {
		t.Fatal("released an address that belongs to another container now")
	}
}

func TestDiscoverFlannel(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "etc/cni/net.d/10-flannel.conflist"), `{"name":"cbr0","plugins":[{"type":"flannel"},{"type":"portmap"}]}`, time.Time{})
	write(t, filepath.Join(root, FlannelSubnetEnv), "FLANNEL_NETWORK=10.42.0.0/16\nFLANNEL_SUBNET=10.42.1.1/24\n", time.Time{})
	write(t, filepath.Join(root, DefaultDataDir, "cbr0/10.42.1.5"), "abc\r\neth0", time.Time{})
	nets, err := Discover(root, []string{"/etc/cni/net.d"})
	if err != nil {
		t.Fatal(err)
	}
	if len(nets) != 1 || nets[0].Dir != "/var/lib/cni/networks/cbr0" || nets[0].Capacity != 253 || len(nets[0].Allocations) != 1 {
		t.Fatalf("networks: %+v", nets)
	}
}
