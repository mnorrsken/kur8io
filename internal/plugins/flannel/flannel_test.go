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

package flannel

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// routes is /proc/net/route with a default route, the local pod range on
// cni0 and node b's pod range 10.42.1.0/24 on flannel.1.
const routes = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0114A8C0	0003	0	0	100	00000000	0	0	0
cni0	00002A0A	00000000	0001	0	0	0	00FFFFFF	0	0	0
flannel.1	00012A0A	00012A0A	0043	0	0	0	00FFFFFF	0	0	0
`

func node(name, cidr string) corev1.Node {
	return corev1.Node{Name: name, Annotations: map[string]string{annotationBackend: "vxlan"},
		Spec: corev1.NodeSpec{PodCIDR: cidr}}
}

func fakeHost(t *testing.T, flags, mtu string) string {
	t.Helper()
	root := t.TempDir()
	for path, data := range map[string]string{
		subnetEnv:                        "FLANNEL_NETWORK=10.42.0.0/16\nFLANNEL_SUBNET=10.42.0.1/24\nFLANNEL_MTU=1450\n",
		"/sys/class/net/flannel.1/flags": flags,
		"/sys/class/net/flannel.1/mtu":   mtu,
		"/proc/net/route":                routes,
	} {
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestBackend(t *testing.T) {
	ctx := context.Background()
	two := func(context.Context) ([]corev1.Node, error) {
		return []corev1.Node{node("a", "10.42.0.0/24"), node("b", "10.42.1.0/24")}, nil
	}
	three := func(context.Context) ([]corev1.Node, error) {
		return []corev1.Node{node("a", "10.42.0.0/24"), node("b", "10.42.1.0/24"), node("c", "10.42.2.0/24")}, nil
	}
	down := func(context.Context) ([]corev1.Node, error) { return nil, errors.New("no API") }
	for _, tt := range []struct {
		name       string
		flags, mtu string
		nodes      func(context.Context) ([]corev1.Node, error)
		ok         bool
		wantErr    string
	}{
		{"healthy", "0x1003", "1450", two, true, ""},
		{"interface down", "0x1002", "1450", two, false, "is down"},
		{"MTU differs", "0x1003", "1400", two, false, "MTU 1400"},
		{"route missing", "0x1003", "1450", three, false, "no route to the pods of c"},
		{"API down: interface still checked", "0x1002", "1450", down, false, "is down"},
	} {
		p := &Plugin{Root: fakeHost(t, tt.flags, tt.mtu), Nodes: tt.nodes}
		res, err := p.backend(ctx, sdk.ProbeRequest{Node: "a"})
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if res.OK != tt.ok || !strings.Contains(res.Error, tt.wantErr) {
			t.Errorf("%s: ok %v error %q", tt.name, res.OK, res.Error)
		}
		if res.Values["backend"] != "vxlan" {
			t.Errorf("%s: backend %v", tt.name, res.Values["backend"])
		}
	}
}
