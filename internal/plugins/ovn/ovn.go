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

// Package ovn is the OVN-Kubernetes plugin. It reads the metrics that
// ovnkube-node serves on its node's loopback address and says whether the
// node's OVN daemons work. It also compares what the API says about pods and
// EgressIPs with what the node's northbound database has. It reads only.
package ovn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// Name of the plugin.
const Name = "ovn"

const (
	// DefaultOVNKubeAddress is where OpenShift's ovnkube-controller serves
	// its own metrics, over plain HTTP on the node's loopback address.
	DefaultOVNKubeAddress = "127.0.0.1:29103"
	// DefaultOVNAddress is where it serves the metrics of the OVN daemons.
	DefaultOVNAddress = "127.0.0.1:29105"
	// maxBody caps an answer; a page is some 100 KiB.
	maxBody = 8 << 20
	// maxWait is how long ovnkube has to answer.
	maxWait = 5 * time.Second
	// maxAge is how old the timestamp in the northbound database, and how far
	// behind the southbound one, may be. ovnkube writes it every 30 seconds.
	// OpenShift's own alerts use the same two minutes.
	maxAge = 120
)

// The metrics the probe reads.
const (
	metricNorthbound = "ovnkube_controller_nb_e2e_timestamp"
	metricSouthbound = "ovnkube_controller_sb_e2e_timestamp"
	metricConnected  = "ovn_controller_southbound_database_connected"
	metricNorthd     = "ovn_northd_status"
)

// The parts of OVN-Kubernetes the probe names in problems.
const (
	partOVNKube    = "ovnkube"
	partNorthbound = "northbound"
	partNorthd     = "northd"
	partController = "ovn-controller"
	// partDaemons: the page about the OVN daemons does not answer. ovnkube
	// asks each daemon while it serves that page, so one that hangs, northd
	// or ovn-controller, hangs the page.
	partDaemons = "ovn-daemons"
)

const northdActive = "active"

// Plugin looks at OVN-Kubernetes on one node.
type Plugin struct {
	// OVNKubeAddress and OVNAddress are host:port.
	OVNKubeAddress, OVNAddress string
	// Node is the node's name.
	Node string
	// Northbound is the socket of the node's northbound database.
	Northbound string
	// MultusSocket is the socket of the node's Multus daemon.
	MultusSocket string
	// Kube and Dynamic are nil without API access; only NodeHealth works then.
	Kube    kubernetes.Interface
	Dynamic dynamic.Interface
	// Recheck is how long after a difference between the API and the database
	// both are read again.
	Recheck time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// SDK returns the plugin's description for sdk.Serve.
func (p *Plugin) SDK(version string) *sdk.Plugin {
	return &sdk.Plugin{Name: Name, Version: version, Probes: []sdk.Probe{{
		Name: "NodeHealth",
		Description: "The node's OVN daemons, as ovnkube-node's metrics report them: ok when ovnkube answers and " +
			"writes to the northbound database, northd is active and copies to the southbound database, and " +
			"ovn-controller is connected to it. Values: reachable, nbAgeSeconds, sbLagSeconds, " +
			"controllerConnected, northdStatus, problems.",
		Run: p.nodeHealth,
	}, {
		Name: "EgressIP",
		Description: "Whether the node's northbound database has what the assigned EgressIPs need: a policy for each pod " +
			"on this node, and an address translation for each pod that leaves through this node. Values: checked, " +
			"podCount, pods, egressIPs, missing, nodeAddressCount (pods whose traffic leaves with the node's address).",
		Run: p.egressIPProbe,
	}, {
		Name: "LogicalPorts",
		Description: "Whether the node's northbound database has a port for each running pod on this node, and none for " +
			"a pod that is gone. Values: checked, missingCount, missing, staleCount, stale.",
		Run: p.ports,
	}, {
		Name: "Multus",
		Description: "Whether the node's Multus daemon answers on its socket. New pods wait for it. Values: installed; " +
			"false when the node has no such socket.",
		Run: p.multus,
	}}}
}

func (p *Plugin) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// errNoAnswer marks a page that ovnkube did not serve: refused, hung or an
// HTTP error. That is the fault the probe is for. A page that came but does
// not say what the probe needs is not one.
var errNoAnswer = errors.New("does not answer")

type page map[string]*dto.MetricFamily

// get reads the metrics page at addr. A hung ovnkube accepts the connection
// and never answers; wait bounds that.
func get(ctx context.Context, addr string, wait time.Duration) (page, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	c := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/metrics", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoAnswer, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s answered %s", errNoAnswer, addr, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNoAnswer, err)
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("reading the metrics of %s: %w", addr, err)
	}
	return families, nil
}

// gauge returns the value of a metric without labels. A page without it is
// an error: a metric that a new OVN version renamed says nothing about the
// node, and must not restart anything.
func (f page) gauge(name string) (float64, error) {
	m := f[name].GetMetric()
	if len(m) != 1 || m[0].Gauge == nil {
		return 0, fmt.Errorf("ovnkube-node does not report %s", name)
	}
	v := m[0].GetGauge().GetValue()
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("ovnkube-node reports %v for %s", v, name)
	}
	return v, nil
}

// northdName names ovn_northd_status; -1 is a northd that did not answer.
func northdName(v float64) string {
	switch v {
	case 0:
		return "standby"
	case 1:
		return northdActive
	case 2:
		return "paused"
	}
	return "unknown"
}

func (p *Plugin) nodeHealth(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	v := map[string]any{"reachable": false, "nbAgeSeconds": 0, "sbLagSeconds": 0, "controllerConnected": false,
		"northdStatus": "unknown", "problems": []string{}}
	// Both pages within half the time the caller has left, so a page that
	// hangs is still "not ok" instead of the caller's deadline.
	wait := maxWait
	if dl, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(dl)/4)
	}
	own, err := get(ctx, p.OVNKubeAddress, wait)
	if errors.Is(err, errNoAnswer) {
		v["problems"] = []string{partOVNKube}
		return sdk.Result{OK: false, Error: "ovnkube-node " + err.Error(), Values: v}, nil
	}
	if err != nil {
		return sdk.Result{}, err
	}
	v["reachable"] = true
	nb, err1 := own.gauge(metricNorthbound)
	sb, err2 := own.gauge(metricSouthbound)
	if err := errors.Join(err1, err2); err != nil {
		return sdk.Result{}, err
	}
	daemons, hung := get(ctx, p.OVNAddress, wait)
	if hung != nil && !errors.Is(hung, errNoAnswer) {
		return sdk.Result{}, hung
	}
	var connected, northd float64
	if hung == nil {
		var err1, err2 error
		connected, err1 = daemons.gauge(metricConnected)
		northd, err2 = daemons.gauge(metricNorthd)
		if err := errors.Join(err1, err2); err != nil {
			return sdk.Result{}, err
		}
		v["controllerConnected"], v["northdStatus"] = connected == 1, northdName(northd)
	}

	parts, problems := []string{}, []string{}
	add := func(part, format string, args ...any) {
		parts = append(parts, part)
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	// ovnkube reports 0 when its last write failed, and before its first.
	age, lag := 0, 0
	if nb > 0 {
		age, lag = int(float64(p.now().Unix())-nb), int(nb-sb)
	}
	v["nbAgeSeconds"], v["sbLagSeconds"] = age, lag
	switch {
	case nb <= 0:
		add(partNorthbound, "ovnkube cannot write to the northbound database")
	case age > maxAge:
		add(partNorthbound, "ovnkube last wrote to the northbound database %d seconds ago", age)
	}
	switch s := northdName(northd); {
	case hung == nil && s != northdActive:
		add(partNorthd, "northd is %s", s)
	case lag > maxAge:
		add(partNorthd, "the southbound database is %d seconds behind the northbound one", lag)
	}
	if hung != nil {
		add(partDaemons, "the metrics of the OVN daemons: ovnkube %v; northd or ovn-controller may hang", hung)
	} else if connected != 1 {
		add(partController, "ovn-controller is not connected to the southbound database")
	}
	v["problems"] = parts
	return sdk.Result{OK: len(problems) == 0, Error: strings.Join(problems, "; "), Values: v}, nil
}
