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
	"errors"
	"fmt"

	"github.com/mnorrsken/kur8io/internal/agent/mesh"
)

// nodeNetwork tests the network to the other nodes:
//
//	peers  list of {node, address, state, heard, mtu, pathMtu}, one per
//	       node tested: the nodes that are Ready, at most mesh.MaxPeers.
//	       state is ok, silent (nothing comes back), noAgent (the node is
//	       there, but no agent answers) or mtu (large packets are lost).
//	       heard: the node's own packets arrive here. mtu is what this
//	       node's link and route allow, pathMtu the largest that arrived.
//	port   int, the UDP port of the agents
//
// Without peers nothing was tested: the probe is turned off, or the agent
// does not know the nodes yet.
func nodeNetwork(ctx context.Context, env *Env, r Result) {
	if env.Mesh == nil {
		return
	}
	results, ok := env.Mesh.Test(ctx)
	if !ok {
		r.fail(errors.New("the other nodes are not known yet, or the test took too long"))
		return
	}
	peers := make([]any, 0, len(results))
	bad := 0
	for _, p := range results {
		if p.State == mesh.StateSilent || p.State == mesh.StateMTU {
			bad++
		}
		peers = append(peers, map[string]any{"node": p.Node, "address": p.Addr.String(), "state": string(p.State),
			"heard": p.Heard, "mtu": int64(p.MTU), "pathMtu": int64(p.PathMTU)})
	}
	r["peers"], r["port"] = peers, int64(env.Mesh.Port)
	if bad > 0 {
		r.fail(fmt.Errorf("the way to %d of %d nodes has a fault", bad, len(results)))
	}
}
