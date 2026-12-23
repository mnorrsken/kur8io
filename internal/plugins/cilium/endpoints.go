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

package cilium

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

const (
	// fullPercent is where Cilium's documentation says to act on a map.
	fullPercent = 90
	// metricPressure is the used part of a map, 0 to 1. A policy map that
	// needs more entries than it has goes above 1.
	metricPressure = "cilium_bpf_map_pressure"
	labelMap       = "map_name"
	// recoverySuffix ends the name of the controller that tries a failed
	// regeneration again.
	recoverySuffix = "-regeneration-recovery"
	// podPrefix starts the name of the one that has the pod's name.
	podPrefix = "resolve-labels-"
)

type endpoint struct {
	ID     int `json:"id"`
	Status struct {
		Controllers []struct {
			Name   string `json:"name"`
			Status struct {
				ConsecutiveFailures int `json:"consecutive-failure-count"`
			} `json:"status"`
		} `json:"controllers"`
		Log []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"log"`
		Networking struct {
			Addressing []struct {
				IPv4 string `json:"ipv4"`
				IPv6 string `json:"ipv6"`
			} `json:"addressing"`
		} `json:"networking"`
	} `json:"status"`
}

// name is the endpoint's pod, or its address when the agent does not say
// which pod it is.
func (e *endpoint) name() string {
	for _, c := range e.Status.Controllers {
		if pod, ok := strings.CutPrefix(c.Name, podPrefix); ok && strings.Contains(pod, "/") {
			return pod
		}
	}
	for _, a := range e.Status.Networking.Addressing {
		if ip := cmp.Or(a.IPv4, a.IPv6); ip != "" {
			return ip
		}
	}
	return fmt.Sprintf("endpoint %d", e.ID)
}

// failing says that the last tries to regenerate the endpoint failed: Cilium
// counts them in a controller that tries again until it works.
func (e *endpoint) failing() bool {
	for _, c := range e.Status.Controllers {
		if strings.HasSuffix(c.Name, recoverySuffix) && c.Status.ConsecutiveFailures > 0 {
			return true
		}
	}
	return false
}

func (p *Plugin) endpointRegeneration(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	v := map[string]any{keyReachable: false, "endpoints": 0, "failing": 0, "failingNames": []string{}, "messages": []string{},
		"mapFull": false}
	var list []endpoint
	if err := get(ctx, p.APISocket, "/v1/endpoint", &list); err != nil {
		// AgentHealth is the probe for an agent that does not answer.
		return sdk.Result{OK: false, Error: "the Cilium agent does not answer: " + err.Error(), Values: v}, nil
	}
	names, messages := []string{}, []string{}
	for i := range list {
		e := &list[i]
		if !e.failing() {
			continue
		}
		names = append(names, e.name())
		for _, l := range e.Status.Log {
			if l.Code == "Failure" {
				messages = append(messages, l.Message)
			}
		}
	}
	slices.Sort(names)
	slices.Sort(messages)
	messages = slices.Compact(messages)
	v[keyReachable], v["endpoints"], v["failing"] = true, len(list), len(names)
	v["failingNames"], v["messages"] = names[:min(len(names), maxListed)], messages[:min(len(messages), maxListed)]
	v["mapFull"] = slices.ContainsFunc(messages, func(m string) bool { return strings.Contains(m, "policymap") })
	res := sdk.Result{OK: len(names) == 0, Values: v}
	if len(names) > 0 {
		res.Error = fmt.Sprintf("%d endpoints without their latest rules: %s", len(names), strings.Join(messages, "; "))
	}
	return res, nil
}

// pressure reads how full each map is from the agent's metrics.
func (p *Plugin) pressure(ctx context.Context) ([]*dto.Metric, error) {
	wait := maxWait
	if dl, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(dl)/2)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+p.MetricsAddress+"/metrics", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the metrics answered %s", resp.Status)
	}
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("reading the metrics: %w", err)
	}
	return families[metricPressure].GetMetric(), nil
}

func (p *Plugin) mapPressure(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	v := map[string]any{"metrics": false, "fullest": "", "maxPercent": 0.0, "fullMaps": []string{}}
	maps, err := p.pressure(ctx)
	if err != nil {
		return sdk.Result{OK: false, Error: err.Error(), Values: v}, nil
	}
	v["metrics"] = true
	fullest, full := 0.0, []string{}
	for _, m := range maps {
		name := ""
		for _, l := range m.GetLabel() {
			if l.GetName() == labelMap {
				name = l.GetValue()
			}
		}
		percent := math.Round(m.GetGauge().GetValue()*1000) / 10
		if percent > fullest {
			fullest, v["fullest"], v["maxPercent"] = percent, name, percent
		}
		if percent >= fullPercent {
			full = append(full, fmt.Sprintf("%s: %g%%", name, percent))
		}
	}
	slices.Sort(full)
	v["fullMaps"] = full[:min(len(full), maxListed)]
	res := sdk.Result{OK: len(full) == 0, Values: v}
	if len(full) > 0 {
		res.Error = "maps nearly full: " + strings.Join(full, ", ")
	}
	return res, nil
}
