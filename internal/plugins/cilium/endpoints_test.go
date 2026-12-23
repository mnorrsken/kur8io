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
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// The answers are cut from Cilium 1.20.6 on kind, with a policy of 300
// addresses and room for 256.
const (
	goodEndpoint = `{"id":2539,"status":{"controllers":[{"name":"endpoint-2539-regeneration-recovery","status":{}},` +
		`{"name":"resolve-labels-kube-system/coredns-x","status":{"success-count":1}}],"log":[{"code":"OK","message":"Policy Map changes applied"}],` +
		`"networking":{"addressing":[{"ipv4":"10.244.0.14"}]}}}`
	badEndpoint = `{"id":2927,"status":{"controllers":[{"name":"endpoint-2927-regeneration-recovery","status":{"consecutive-failure-count":5}}POD],` +
		`"log":[{"code":"Failure","message":"Error regenerating endpoint: MESSAGE"}],"networking":{"addressing":[{"ipv4":"10.244.0.15"}]}}}`
	mapMessage = "policymap synchronization failed: syncRealizedPolicyMap failed"
	podOfBad   = `,{"name":"resolve-labels-default/victim","status":{}}`
)

func bad(message, pod string) string {
	return strings.NewReplacer("MESSAGE", message, "POD", pod).Replace(badEndpoint)
}

func TestEndpointRegeneration(t *testing.T) {
	for name, tt := range map[string]struct {
		endpoints []string
		names     []string
		mapFull   bool
	}{
		"all good":                      {[]string{goodEndpoint}, nil, false},
		"no endpoints":                  {nil, nil, false},
		"a full policy map":             {[]string{goodEndpoint, bad(mapMessage, podOfBad)}, []string{"default/victim"}, true},
		"another failure, no pod":       {[]string{bad("compilation failed", "")}, []string{"10.244.0.15"}, false},
		"another controller is failing": {[]string{strings.Replace(goodEndpoint, `{"success-count":1}`, `{"consecutive-failure-count":3}`, 1)}, nil, false},
	} {
		p := &Plugin{APISocket: serve(t, "/v1/endpoint", []byte("["+strings.Join(tt.endpoints, ",")+"]"))}
		res, err := p.endpointRegeneration(t.Context(), sdk.ProbeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if res.OK != (len(tt.names) == 0) || res.Values["reachable"] != true || res.Values["endpoints"] != len(tt.endpoints) ||
			res.Values["mapFull"] != tt.mapFull || !slices.Equal(res.Values["failingNames"].([]string), tt.names) {
			t.Errorf("%s: %+v", name, res)
		}
	}
	p := &Plugin{APISocket: t.TempDir() + "/none.sock"}
	if res, err := p.endpointRegeneration(t.Context(), sdk.ProbeRequest{}); err != nil || res.OK || res.Values["reachable"] != false {
		t.Errorf("no agent: %+v, %v", res, err)
	}
}

func TestMapPressure(t *testing.T) {
	page := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("# TYPE cilium_bpf_map_pressure gauge\n" + page))
	}))
	defer srv.Close()
	p := &Plugin{MetricsAddress: strings.TrimPrefix(srv.URL, "http://")}
	for name, tt := range map[string]struct {
		page    string
		ok      bool
		fullest string
		max     float64
		full    []string
	}{
		"nearly empty": {`cilium_bpf_map_pressure{map_name="lxc"} 4.57e-05
cilium_bpf_map_pressure{map_name="ct4_global"} 0.42
`, true, "ct4_global", 42, nil},
		"over the edge": {`cilium_bpf_map_pressure{map_name="cilium_policy_v3_*"} 1.19140625
cilium_bpf_map_pressure{map_name="ct4_global"} 0.9
cilium_bpf_map_pressure{map_name="lxc"} 0.899
`, false, "cilium_policy_v3_*", 119.1, []string{"cilium_policy_v3_*: 119.1%", "ct4_global: 90%"}},
		"no such metric": {"cilium_version 1\n", true, "", 0, nil},
	} {
		page = tt.page
		res, err := p.mapPressure(t.Context(), sdk.ProbeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if res.OK != tt.ok || res.Values["metrics"] != true || res.Values["fullest"] != tt.fullest || res.Values["maxPercent"] != tt.max ||
			!slices.Equal(res.Values["fullMaps"].([]string), tt.full) {
			t.Errorf("%s: %+v", name, res)
		}
	}
	srv.Close()
	if res, err := p.mapPressure(t.Context(), sdk.ProbeRequest{}); err != nil || res.OK || res.Values["metrics"] != false {
		t.Errorf("metrics turned off: %+v, %v", res, err)
	}
}
