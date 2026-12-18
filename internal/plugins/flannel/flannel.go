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

// Package flannel is the Flannel plugin: it checks the node's Flannel
// state, which is the same for a Flannel DaemonSet and for the Flannel
// built into k3s.
package flannel

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// Name of the plugin.
const Name = "flannel"

const (
	subnetEnv = "/run/flannel/subnet.env"
	// annotationBackend is the backend Flannel records on each node.
	annotationBackend = "flannel.alpha.coreos.com/backend-type"
)

// backendInterface is the interface each backend makes; host-gw makes none.
var backendInterface = map[string]string{"vxlan": "flannel.1", "wireguard": "flannel-wg", "udp": "flannel0"}

// Plugin checks Flannel on one node.
type Plugin struct {
	// Root is where the host's /run, /sys and /proc are; "" in the plugin's
	// pod, which runs on the host network with /run/flannel mounted.
	Root string
	// Nodes lists the cluster's nodes, for the routes to their pod
	// ranges. It may fail when the API is down; the routes are then not
	// checked.
	Nodes func(ctx context.Context) ([]corev1.Node, error)
}

// SDK returns the plugin's description for sdk.Serve.
func (p *Plugin) SDK(version string) *sdk.Plugin {
	return &sdk.Plugin{Name: Name, Version: version, Probes: []sdk.Probe{{
		Name: "Backend",
		Description: "Flannel's subnet file, its interface (up, MTU) and a route to each other node's pod range. " +
			"Values: subnetFile, network, subnet, mtu, backend, interface, interfaceUp, interfaceMTU, mtuMismatch, " +
			"routesChecked, peers, missingRoutes (node names), nodesError.",
		Run: p.backend,
	}}}
}

func (p *Plugin) path(s string) string { return filepath.Join(p.Root, s) }

func (p *Plugin) backend(ctx context.Context, req sdk.ProbeRequest) (sdk.Result, error) {
	v := map[string]any{"subnetFile": false, "network": "", "subnet": "", "mtu": 0, "backend": "",
		"interface": "", "interfaceUp": false, "interfaceMTU": 0, "mtuMismatch": false,
		"routesChecked": false, "peers": 0, "missingRoutes": []string{}, "nodesError": ""}
	var problems []string

	env, err := readEnv(p.path(subnetEnv))
	if err != nil {
		problems = append(problems, fmt.Sprintf("no subnet file: %v", err))
	} else {
		v["subnetFile"], v["network"], v["subnet"] = true, env["FLANNEL_NETWORK"], env["FLANNEL_SUBNET"]
		v["mtu"], _ = strconv.Atoi(env["FLANNEL_MTU"])
	}

	var nodes []corev1.Node
	if p.Nodes != nil {
		nodes, err = p.Nodes(ctx)
		if err != nil {
			v["nodesError"] = err.Error()
		}
	}
	backend := ""
	if i := slices.IndexFunc(nodes, func(n corev1.Node) bool { return n.Name == req.Node }); i >= 0 {
		backend = nodes[i].Annotations[annotationBackend]
	}
	if backend == "" {
		// Without the API, guess from the interfaces present.
		for b, ifc := range backendInterface {
			if _, err := os.Stat(p.path(filepath.Join("/sys/class/net", ifc))); err == nil {
				backend = b
			}
		}
	}
	v["backend"] = backend

	if ifc := backendInterface[backend]; ifc != "" {
		v["interface"] = ifc
		up, mtu, err := link(p.path("/sys/class/net"), ifc)
		v["interfaceUp"], v["interfaceMTU"] = up, mtu
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("interface %s: %v", ifc, err))
		case !up:
			problems = append(problems, fmt.Sprintf("interface %s is down", ifc))
		}
		if m, ok := v["mtu"].(int); ok && m > 0 && mtu > 0 && m != mtu {
			v["mtuMismatch"] = true
			problems = append(problems, fmt.Sprintf("interface %s has MTU %d, Flannel's subnet file says %d", ifc, mtu, m))
		}
	}

	if len(nodes) > 0 {
		routes, err := readRoutes(p.path("/proc/net/route"))
		if err != nil {
			problems = append(problems, fmt.Sprintf("reading routes: %v", err))
		} else {
			v["routesChecked"] = true
			missing := []string{}
			peers := 0
			for _, n := range nodes {
				if n.Name == req.Node {
					continue
				}
				for _, c := range podCIDRs(&n) {
					pfx, err := netip.ParsePrefix(c)
					if err != nil || !pfx.Addr().Is4() {
						continue
					}
					peers++
					if !routes[pfx.Masked()] {
						missing = append(missing, n.Name)
					}
				}
			}
			v["peers"], v["missingRoutes"] = peers, missing
			if len(missing) > 0 {
				problems = append(problems, "no route to the pods of "+strings.Join(missing, ", "))
			}
		}
	}
	return sdk.Result{OK: len(problems) == 0, Error: strings.Join(problems, "; "), Values: v}, nil
}

func podCIDRs(n *corev1.Node) []string {
	if len(n.Spec.PodCIDRs) > 0 {
		return n.Spec.PodCIDRs
	}
	if n.Spec.PodCIDR != "" {
		return []string{n.Spec.PodCIDR}
	}
	return nil
}

func readEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, val, ok := strings.Cut(sc.Text(), "="); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(val)
		}
	}
	return out, sc.Err()
}

// link reads an interface's state from sysfs: up is the IFF_UP flag
// (operstate of a VXLAN device is often "unknown").
func link(sysNet, name string) (up bool, mtu int, err error) {
	flags, err := os.ReadFile(filepath.Join(sysNet, name, "flags"))
	if err != nil {
		return false, 0, fmt.Errorf("not found: %w", err)
	}
	f, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(string(flags)), "0x"), 16, 32)
	if err != nil {
		return false, 0, err
	}
	m, err := os.ReadFile(filepath.Join(sysNet, name, "mtu"))
	if err == nil {
		mtu, _ = strconv.Atoi(strings.TrimSpace(string(m)))
	}
	return f&1 == 1, mtu, nil
}

// readRoutes returns the IPv4 destinations of /proc/net/route.
func readRoutes(path string) (map[netip.Prefix]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := map[netip.Prefix]bool{}
	sc := bufio.NewScanner(f)
	sc.Scan() // header
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 8 {
			continue
		}
		dst, err1 := hexAddr(fs[1])
		mask, err2 := hexAddr(fs[7])
		if err1 != nil || err2 != nil {
			continue
		}
		bits := 0
		for _, b := range mask.As4() {
			for b&0x80 != 0 {
				bits++
				b <<= 1
			}
		}
		out[netip.PrefixFrom(dst, bits).Masked()] = true
	}
	return out, sc.Err()
}

// hexAddr decodes an address of /proc/net/route: 8 hex digits in the host's
// byte order, little-endian on every platform Kubernetes runs on.
func hexAddr(s string) (netip.Addr, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 4 {
		return netip.Addr{}, fmt.Errorf("bad address %q", s)
	}
	var a [4]byte
	binary.BigEndian.PutUint32(a[:], binary.LittleEndian.Uint32(b))
	return netip.AddrFrom4(a), nil
}
