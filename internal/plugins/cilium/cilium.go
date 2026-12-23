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

// Package cilium is the Cilium plugin: it asks the Cilium agent on its node,
// over the agent's own Unix sockets, how it is and whether it reaches the
// other nodes. It reads only.
package cilium

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// Name of the plugin.
const Name = "cilium"

const (
	// DefaultAPISocket is the Cilium agent's API.
	DefaultAPISocket = "/var/run/cilium/cilium.sock"
	// DefaultHealthSocket is cilium-health's API.
	DefaultHealthSocket = "/var/run/cilium/health.sock"
	// DefaultMetricsAddress is the port of Cilium's chart, which serves it on
	// the host's network with prometheus.enabled.
	DefaultMetricsAddress = "127.0.0.1:9962"
	// maxBody caps an answer; a status with many controllers is some 100 KiB.
	maxBody = 4 << 20
	// maxListed caps the names listed in a value.
	maxListed = 10
	// maxWait is how long the agent has to answer.
	maxWait = 5 * time.Second
	stateOK = "Ok"
	// keyReachable is the value that says whether the agent answered.
	keyReachable = "reachable"
)

// Plugin asks one node's Cilium agent.
type Plugin struct {
	APISocket, HealthSocket string
	// MetricsAddress is where the agent serves its Prometheus metrics,
	// host:port.
	MetricsAddress string
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// SDK returns the plugin's description for sdk.Serve.
func (p *Plugin) SDK(version string) *sdk.Plugin {
	return &sdk.Plugin{Name: Name, Version: version, Probes: []sdk.Probe{
		{
			Name: "AgentHealth",
			Description: "The Cilium agent's status: ok when it answers on its socket and its state and the " +
				"Kubernetes connection are Ok. Values: reachable, state, message, kubernetesState, kvstoreState, " +
				"healthState, cniFileState, failingControllers, failingControllerNames, ipamUsed, ipamCapacity, " +
				"ipamUsedPercent.",
			Run: p.agentHealth,
		},
		{
			Name: "NodeConnectivity",
			Description: "cilium-health's last probe of the other nodes: ok when every node and every node's " +
				"health endpoint (a pod address) answered. Values: reachable, nodes, unreachableNodes, " +
				"unreachableNodeNames, unreachableEndpoints, unreachableEndpointNames, ageSeconds.",
			Run: p.nodeConnectivity,
		},
		{
			Name: "EndpointRegeneration",
			Description: "Whether the agent can write the network rules of the node's pods into the kernel: ok when " +
				"no endpoint's last try failed. Values: reachable, endpoints, failing, failingNames, messages, mapFull " +
				"(a failure is about the policy map).",
			Run: p.endpointRegeneration,
		},
		{
			Name: "MapPressure",
			Description: "How full Cilium's BPF maps are, from the agent's Prometheus metrics: ok below 90%. Values: " +
				"metrics (false when they are turned off), fullest, maxPercent, fullMaps.",
			Run: p.mapPressure,
		},
	}}
}

func (p *Plugin) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// get GETs path from the HTTP API on a Unix socket into v. A hung agent
// accepts the connection and never answers: get gives up at half the time
// the caller has left (at most maxWait), so the probe still answers "not
// ok" instead of running into the caller's deadline.
func get(ctx context.Context, socket, path string, v any) error {
	wait := maxWait
	if dl, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(dl)/2)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	c := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
	defer c.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s: %s", path, resp.Status, strings.TrimSpace(string(body[:min(len(body), 256)])))
	}
	return json.Unmarshal(body, v)
}

type state struct {
	State string `json:"state"`
	Msg   string `json:"msg"`
}

type statusResponse struct {
	Cilium     *state `json:"cilium"`
	Kubernetes *state `json:"kubernetes"`
	Kvstore    *state `json:"kvstore"`
	CNIFile    *state `json:"cni-file"`
	Cluster    *struct {
		CiliumHealth *state `json:"ciliumHealth"`
	} `json:"cluster"`
	Controllers []struct {
		Name   string `json:"name"`
		Status struct {
			ConsecutiveFailures int    `json:"consecutive-failure-count"`
			LastFailureMsg      string `json:"last-failure-msg"`
		} `json:"status"`
	} `json:"controllers"`
	IPAM *struct {
		Status string `json:"status"`
	} `json:"ipam"`
}

func stateOf(s *state) string {
	if s == nil {
		return ""
	}
	return s.State
}

// ipamRE reads "IPv4: 2/254 allocated from 10.244.1.0/24, ".
var ipamRE = regexp.MustCompile(`IPv4: (\d+)/(\d+) allocated`)

func (p *Plugin) agentHealth(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	v := map[string]any{keyReachable: false, "state": "", "message": "", "kubernetesState": "", "kvstoreState": "",
		"healthState": "", "cniFileState": "", "failingControllers": 0, "failingControllerNames": []string{},
		"ipamUsed": 0, "ipamCapacity": 0, "ipamUsedPercent": 0.0}
	var st statusResponse
	if err := get(ctx, p.APISocket, "/v1/healthz", &st); err != nil {
		// The agent not answering is the fault this probe is for.
		return sdk.Result{OK: false, Error: "the Cilium agent does not answer: " + err.Error(), Values: v}, nil
	}
	v[keyReachable] = true
	if st.Cilium != nil {
		v["state"], v["message"] = st.Cilium.State, st.Cilium.Msg
	}
	v["kubernetesState"], v["kvstoreState"], v["cniFileState"] = stateOf(st.Kubernetes), stateOf(st.Kvstore), stateOf(st.CNIFile)
	if st.Cluster != nil {
		v["healthState"] = stateOf(st.Cluster.CiliumHealth)
	}
	failing := []string{}
	for _, c := range st.Controllers {
		if c.Status.ConsecutiveFailures > 0 {
			failing = append(failing, c.Name)
		}
	}
	slices.Sort(failing)
	v["failingControllers"] = len(failing)
	v["failingControllerNames"] = failing[:min(len(failing), maxListed)]
	if st.IPAM != nil {
		if m := ipamRE.FindStringSubmatch(st.IPAM.Status); m != nil {
			used, _ := strconv.Atoi(m[1])
			capacity, _ := strconv.Atoi(m[2])
			v["ipamUsed"], v["ipamCapacity"] = used, capacity
			if capacity > 0 {
				v["ipamUsedPercent"] = math.Round(float64(used)*1000/float64(capacity)) / 10
			}
		}
	}
	var problems []string
	if s := stateOf(st.Cilium); s != stateOK {
		problems = append(problems, fmt.Sprintf("Cilium state %s: %s", s, v["message"]))
	}
	if s := stateOf(st.Kubernetes); s != stateOK && s != "Disabled" {
		problems = append(problems, fmt.Sprintf("Kubernetes connection %s: %s", s, st.Kubernetes.Msg))
	}
	return sdk.Result{OK: len(problems) == 0, Error: strings.Join(problems, "; "), Values: v}, nil
}

// pathStatus is one probed address; Status holds the error of a failed
// probe and is empty when it answered.
type pathStatus struct {
	LastProbed time.Time `json:"lastProbed"`
	Status     string    `json:"status"`
}

type address struct {
	IP   string      `json:"ip"`
	HTTP *pathStatus `json:"http"`
	ICMP *pathStatus `json:"icmp"`
}

type healthResponse struct {
	Local struct {
		Name string `json:"name"`
	} `json:"local"`
	Nodes []struct {
		Name string `json:"name"`
		Host *struct {
			Primary *address `json:"primary-address"`
		} `json:"host"`
		HealthEndpoint *struct {
			Primary *address `json:"primary-address"`
		} `json:"health-endpoint"`
	} `json:"nodes"`
}

// failed returns the error of a probed address, "" if it answered or was
// not probed.
func failed(a *address, last *time.Time) string {
	if a == nil {
		return ""
	}
	for _, s := range []*pathStatus{a.ICMP, a.HTTP} {
		if s == nil {
			continue
		}
		if s.LastProbed.After(*last) {
			*last = s.LastProbed
		}
		if s.Status != "" {
			return s.Status
		}
	}
	return ""
}

func (p *Plugin) nodeConnectivity(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	v := map[string]any{keyReachable: false, "nodes": 0, "unreachableNodes": 0, "unreachableNodeNames": []string{},
		"unreachableEndpoints": 0, "unreachableEndpointNames": []string{}, "ageSeconds": 0}
	var st healthResponse
	if err := get(ctx, p.HealthSocket, "/v1beta/status", &st); err != nil {
		return sdk.Result{OK: false, Error: "cilium-health does not answer: " + err.Error(), Values: v}, nil
	}
	v[keyReachable] = true
	var last time.Time
	nodes, endpoints, problems := []string{}, []string{}, []string{}
	count := 0
	for _, n := range st.Nodes {
		if n.Name == st.Local.Name {
			continue
		}
		count++
		if n.Host != nil {
			if e := failed(n.Host.Primary, &last); e != "" {
				nodes = append(nodes, n.Name)
				problems = append(problems, fmt.Sprintf("node %s: %s", n.Name, e))
			}
		}
		if n.HealthEndpoint != nil {
			if e := failed(n.HealthEndpoint.Primary, &last); e != "" {
				endpoints = append(endpoints, n.Name)
				problems = append(problems, fmt.Sprintf("pods on %s: %s", n.Name, e))
			}
		}
	}
	slices.Sort(nodes)
	slices.Sort(endpoints)
	v["nodes"] = count
	v["unreachableNodes"], v["unreachableNodeNames"] = len(nodes), nodes[:min(len(nodes), maxListed)]
	v["unreachableEndpoints"], v["unreachableEndpointNames"] = len(endpoints), endpoints[:min(len(endpoints), maxListed)]
	if !last.IsZero() {
		v["ageSeconds"] = int(p.now().Sub(last).Seconds())
	}
	return sdk.Result{OK: len(problems) == 0, Error: strings.Join(problems[:min(len(problems), maxListed)], "; "), Values: v}, nil
}
