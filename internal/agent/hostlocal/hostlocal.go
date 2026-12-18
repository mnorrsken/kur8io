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

// Package hostlocal reads and releases the IP allocations of the CNI
// host-local IPAM plugin, which Flannel, kindnet and the bridge plugin use.
// host-local keeps one file per allocated address, named by the address,
// in <dataDir>/<network>; the file holds the container (sandbox) ID. When
// a sandbox goes away without the CNI DEL call, its file stays and the
// address is never handed out again.
package hostlocal

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
)

const (
	// DefaultDataDir is host-local's default dataDir.
	DefaultDataDir = "/var/lib/cni/networks"
	// FlannelSubnetEnv is where Flannel writes the node's subnet.
	FlannelSubnetEnv = "/run/flannel/subnet.env"
	// MinAge is how old an allocation must be before it can be stale: a
	// sandbox being created has its address before the runtime lists it.
	MinAge = 10 * time.Minute
	// maxConfBytes caps a CNI configuration file.
	maxConfBytes = 1 << 20
)

// Network is one host-local network on the node.
type Network struct {
	Name string
	// Dir holds the allocation files, without the host root.
	Dir string
	// Capacity is how many addresses the ranges hold, 0 if unknown.
	Capacity    int
	Allocations []Allocation
}

// Allocation is one allocated address.
type Allocation struct {
	IP          string
	ContainerID string
	// Path of the file, with the host root.
	Path    string
	ModTime time.Time
}

type ipamConf struct {
	Type    string `json:"type"`
	DataDir string `json:"dataDir"`
	Subnet  string `json:"subnet"`
	Ranges  [][]struct {
		Subnet     string `json:"subnet"`
		RangeStart string `json:"rangeStart"`
		RangeEnd   string `json:"rangeEnd"`
		Gateway    string `json:"gateway"`
	} `json:"ranges"`
}

type pluginConf struct {
	Type string    `json:"type"`
	IPAM *ipamConf `json:"ipam"`
}

type netConf struct {
	Name    string       `json:"name"`
	Type    string       `json:"type"`
	IPAM    *ipamConf    `json:"ipam"`
	Plugins []pluginConf `json:"plugins"`
}

// Discover finds the host-local networks in the first CNI configuration
// directory that has a configuration, like the runtime does, and reads
// their allocations. root is the host's root ("" or /host).
func Discover(root string, confDirs []string) ([]Network, error) {
	var nets []Network
	for _, d := range confDirs {
		entries, err := os.ReadDir(filepath.Join(root, d))
		if err != nil {
			continue
		}
		found := false
		for _, e := range entries {
			ext := filepath.Ext(e.Name())
			if e.IsDir() || (ext != ".conf" && ext != ".conflist" && ext != ".json") {
				continue
			}
			n, ok, err := fromConf(root, filepath.Join(root, d, e.Name()))
			if err != nil || !ok {
				continue
			}
			found = true
			if !slices.ContainsFunc(nets, func(x Network) bool { return x.Dir == n.Dir }) {
				nets = append(nets, n)
			}
		}
		if found {
			break
		}
	}
	var errs []error
	for i := range nets {
		a, err := readAllocations(filepath.Join(root, nets[i].Dir))
		if err != nil {
			errs = append(errs, err)
		}
		nets[i].Allocations = a
	}
	return nets, errors.Join(errs...)
}

func fromConf(root, path string) (Network, bool, error) {
	data, err := readLimited(path, maxConfBytes)
	if err != nil {
		return Network{}, false, err
	}
	var c netConf
	if err := json.Unmarshal(data, &c); err != nil || c.Name == "" {
		return Network{}, false, err
	}
	ipams := []*ipamConf{c.IPAM}
	flannel := c.Type == "flannel"
	for _, p := range c.Plugins {
		ipams = append(ipams, p.IPAM)
		flannel = flannel || p.Type == "flannel"
	}
	for _, ip := range ipams {
		if ip == nil || ip.Type != "host-local" {
			continue
		}
		dir := cmpOr(ip.DataDir, DefaultDataDir)
		return Network{Name: c.Name, Dir: filepath.Join(dir, c.Name), Capacity: capacity(ip)}, true, nil
	}
	if flannel {
		// Flannel hands host-local a range made from its subnet file, with
		// the default dataDir.
		n := Network{Name: c.Name, Dir: filepath.Join(DefaultDataDir, c.Name)}
		if subnet := flannelSubnet(root); subnet != "" {
			n.Capacity = capacity(&ipamConf{Subnet: subnet})
		}
		return n, true, nil
	}
	return Network{}, false, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func flannelSubnet(root string) string {
	f, err := os.Open(filepath.Join(root, FlannelSubnetEnv))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "FLANNEL_SUBNET="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// capacity counts the addresses host-local can hand out: each range from
// rangeStart (default: the second address) to rangeEnd (default: the one
// before the broadcast address), without the gateway (default: the second
// address).
func capacity(ip *ipamConf) int {
	type rng struct{ subnet, start, end, gw string }
	var rs []rng
	if ip.Subnet != "" {
		rs = append(rs, rng{subnet: ip.Subnet})
	}
	for _, set := range ip.Ranges {
		for _, r := range set {
			rs = append(rs, rng{r.Subnet, r.RangeStart, r.RangeEnd, r.Gateway})
		}
	}
	total := 0
	for _, r := range rs {
		pfx, err := netip.ParsePrefix(r.subnet)
		if err != nil {
			return 0
		}
		pfx = pfx.Masked()
		first := pfx.Addr().Next()
		last := lastAddr(pfx)
		if pfx.Addr().Is4() {
			last = last.Prev()
		}
		if a, err := netip.ParseAddr(r.start); err == nil {
			first = a
		}
		if a, err := netip.ParseAddr(r.end); err == nil {
			last = a
		}
		n := count(first, last)
		gw := pfx.Addr().Next()
		if a, err := netip.ParseAddr(r.gw); err == nil {
			gw = a
		}
		if n > 0 && gw.Compare(first) >= 0 && gw.Compare(last) <= 0 {
			n--
		}
		total += n
	}
	return total
}

func lastAddr(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	bits := p.Bits()
	for i := range b {
		for j := range 8 {
			if i*8+j >= bits {
				b[i] |= 0x80 >> j
			}
		}
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

// count is last-first+1, capped at a million (an IPv6 /64 is not a pool
// that fills up).
func count(first, last netip.Addr) int {
	if !first.IsValid() || !last.IsValid() || last.Less(first) {
		return 0
	}
	d := new(big.Int).Sub(new(big.Int).SetBytes(last.AsSlice()), new(big.Int).SetBytes(first.AsSlice()))
	d.Add(d, big.NewInt(1))
	if d.Cmp(big.NewInt(1<<20)) > 0 {
		return 1 << 20
	}
	return int(d.Int64())
}

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, limit)
	n, err := f.Read(buf)
	if err != nil && n == 0 {
		return nil, err
	}
	return buf[:n], nil
}

func readAllocations(dir string) ([]Allocation, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Allocation
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if _, err := netip.ParseAddr(e.Name()); err != nil {
			// lock, last_reserved_ip.0
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		data, err := readLimited(path, 512)
		if err != nil {
			continue
		}
		id, _, _ := strings.Cut(strings.ReplaceAll(string(data), "\r", ""), "\n")
		out = append(out, Allocation{IP: e.Name(), ContainerID: strings.TrimSpace(id), Path: path, ModTime: info.ModTime()})
	}
	return out, nil
}

// Sandboxes returns the IDs of every pod sandbox the runtime has, in any
// state.
func Sandboxes(ctx context.Context, rs runtimeapi.RuntimeServiceClient) (map[string]bool, error) {
	resp, err := rs.ListPodSandbox(ctx, &runtimeapi.ListPodSandboxRequest{})
	if err != nil {
		return nil, fmt.Errorf("CRI ListPodSandbox: %w", err)
	}
	out := make(map[string]bool, len(resp.GetItems()))
	for _, it := range resp.GetItems() {
		out[it.GetId()] = true
	}
	return out, nil
}

// Stale returns the allocations whose sandbox the runtime does not have and
// that are older than MinAge.
func Stale(n Network, sandboxes map[string]bool, now time.Time) []Allocation {
	var out []Allocation
	for _, a := range n.Allocations {
		if a.ContainerID != "" && !sandboxes[a.ContainerID] && now.Sub(a.ModTime) >= MinAge {
			out = append(out, a)
		}
	}
	return out
}

// Release removes one allocation file under host-local's own lock, and
// only if it still names the same container.
func Release(a Allocation) error {
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(a.Path), "lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("opening the lock: %w", err)
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("locking: %w", err)
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	data, err := readLimited(a.Path, 512)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	id, _, _ := strings.Cut(strings.ReplaceAll(string(data), "\r", ""), "\n")
	if strings.TrimSpace(id) != a.ContainerID {
		return fmt.Errorf("%s now belongs to %s", a.IP, strings.TrimSpace(id))
	}
	return os.Remove(a.Path)
}
