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
	"net"
	"time"
)

// serviceDialTimeout bounds each connection attempt of the ServiceProxy
// probe, so the service and an endpoint both fit in the probe's timeout.
const serviceDialTimeout = 3 * time.Second

// serviceProxy connects from the node to the kubernetes Service's ClusterIP,
// which only works through the node's service proxy (kube-proxy's rules),
// and then directly to the API servers behind it. It adds:
//
//	service            string  the ClusterIP address tried
//	endpoint           string  the API server that answered directly
//	endpointReachable  bool    an API server answered directly
//
// ok means the ClusterIP accepted a connection. Not ok while an endpoint is
// reachable means the node's service proxy is broken; not ok with no
// endpoint means the API servers are down, which is not the proxy's fault.
func serviceProxy(ctx context.Context, env *Env, r Result) {
	r["service"], r["endpoint"], r["endpointReachable"] = env.ServiceAddress, "", false
	var eps []string
	if env.DirectEndpoints != nil {
		eps = env.DirectEndpoints()
	}
	for _, ep := range eps {
		if dialOnce(ctx, ep) == nil {
			r["endpoint"], r["endpointReachable"] = ep, true
			break
		}
	}
	if env.ServiceAddress == "" {
		r.fail(errors.New("no Service address: the agent is not running in a pod"))
		return
	}
	if err := dialOnce(ctx, env.ServiceAddress); err != nil {
		r.fail(fmt.Errorf("the kubernetes Service %s: %w", env.ServiceAddress, err))
	}
}

func dialOnce(ctx context.Context, address string) error {
	ctx, cancel := context.WithTimeout(ctx, serviceDialTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}
