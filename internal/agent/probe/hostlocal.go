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
	"fmt"
	"math"
	"path/filepath"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	"github.com/mnorrsken/kur8io/internal/agent/hostlocal"
)

// maxListed caps the stale addresses listed in a result.
const maxListed = 10

// hostLocalIPAM reports how full each host-local network on the node is,
// and which allocations belong to no sandbox. Results:
//
//	networks        list    name, dir, allocated, capacity (0: unknown),
//	                        usedPercent, stale
//	allocated       int     over all networks
//	capacity        int     over the networks whose capacity is known
//	maxUsedPercent  double  of the fullest network
//	fullest         string  its name
//	staleChecked    bool    the container runtime answered, so stale is known
//	stale           int     allocations of no sandbox, older than 10 minutes
//	staleIPs        list    the first of them, "ip (network)"
func hostLocalIPAM(ctx context.Context, env *Env, now time.Time, r Result) {
	nets, err := hostlocal.Discover(env.HostRoot, env.Distro.CNIConfDirs)
	if err != nil {
		r.fail(err)
	}
	sandboxes, sbErr := criSandboxIDs(ctx, env)
	r["staleChecked"] = sbErr == nil
	list := make([]any, 0, len(nets))
	allocated, capacity, stale := 0, 0, 0
	maxUsed, fullest := 0.0, ""
	staleIPs := []any{}
	for _, n := range nets {
		used := 0.0
		if n.Capacity > 0 {
			used = math.Round(float64(len(n.Allocations))*1000/float64(n.Capacity)) / 10
			capacity += n.Capacity
		}
		if used > maxUsed || fullest == "" {
			maxUsed, fullest = used, n.Name
		}
		allocated += len(n.Allocations)
		nStale := 0
		if sbErr == nil {
			s := hostlocal.Stale(n, sandboxes, now)
			nStale = len(s)
			for _, a := range s {
				if len(staleIPs) < maxListed {
					staleIPs = append(staleIPs, fmt.Sprintf("%s (%s)", a.IP, n.Name))
				}
			}
		}
		stale += nStale
		list = append(list, map[string]any{fieldName: n.Name, "dir": n.Dir, "allocated": len(n.Allocations),
			"capacity": n.Capacity, fieldUsedPercent: used, "stale": nStale})
	}
	r["networks"], r["allocated"], r["capacity"] = list, allocated, capacity
	r["maxUsedPercent"], r["fullest"] = maxUsed, fullest
	r["stale"], r["staleIPs"] = stale, staleIPs
}

// criSandboxIDs lists the IDs of all pod sandboxes on the node.
func criSandboxIDs(ctx context.Context, env *Env) (map[string]bool, error) {
	if env.Sandboxes != nil {
		return env.Sandboxes(ctx)
	}
	conn, err := dialCRI(env)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	return hostlocal.Sandboxes(ctx, runtimeapi.NewRuntimeServiceClient(conn))
}

// dialCRI connects to the container runtime.
func dialCRI(env *Env) (*grpc.ClientConn, error) {
	sock := firstExisting(env.HostRoot, env.Distro.CRISockets)
	if sock == "" {
		return nil, fmt.Errorf("no CRI socket")
	}
	return grpc.NewClient("unix://"+filepath.Join(env.HostRoot, sock),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
}
