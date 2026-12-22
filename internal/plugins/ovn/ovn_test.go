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

package ovn

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mnorrsken/kur8io/pkg/plugin/plugintest"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
	pb "github.com/mnorrsken/kur8io/pkg/plugin/v1alpha1"
)

// The fixtures are the two metrics pages of a healthy OKD 5.0 node (one
// control plane), with only the lines about the metrics the probe reads and
// some of their neighbours.
func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// set replaces a metric's value in a page; an empty value removes the metric.
func set(t *testing.T, page, metric, value string) string {
	t.Helper()
	re := regexp.MustCompile(`(?m)^` + metric + ` .*$`)
	if !re.MatchString(page) {
		t.Fatalf("the fixture has no %s", metric)
	}
	if value == "" {
		return regexp.MustCompile(`(?m)^(# (HELP|TYPE) )?`+metric+` .*\n`).ReplaceAllString(page, "")
	}
	return re.ReplaceAllString(page, metric+" "+value)
}

func serve(t *testing.T, body string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// fixtureNorthbound is the fixture's northbound timestamp.
const fixtureNorthbound = 1797905830

// at is 10 seconds after ovnkube's last write.
var at = time.Unix(fixtureNorthbound+10, 0)

func TestNodeHealth(t *testing.T) {
	cases := map[string]struct {
		// ovnkube and ovn edit the two pages.
		ovnkube, ovn func(t *testing.T, page string) string
		now          time.Time
		problems     []any
		errContains  string
		values       map[string]any
		// probeErr: the probe cannot tell, so it is an error and no fault.
		probeErr string
	}{
		"healthy": {values: map[string]any{"reachable": true, "nbAgeSeconds": 10.0, "sbLagSeconds": 0.0,
			"controllerConnected": true, "northdStatus": "active"}},
		"the clock went back": {now: at.Add(-time.Hour)},
		"ovnkube hung long ago": {now: at.Add(5 * time.Minute), problems: []any{partNorthbound},
			errContains: "310 seconds ago"},
		"just under the limit": {now: at.Add(110 * time.Second)},
		"last write failed": {
			ovnkube:  func(t *testing.T, p string) string { return set(t, p, metricNorthbound, "0") },
			problems: []any{partNorthbound}, errContains: "cannot write",
			values: map[string]any{"nbAgeSeconds": 0.0, "sbLagSeconds": 0.0}},
		"northd does not copy": {
			ovnkube:  func(t *testing.T, p string) string { return set(t, p, metricSouthbound, "1.7e+09") },
			problems: []any{partNorthd}, errContains: "behind the northbound"},
		"northd does not answer": {
			ovn:      func(t *testing.T, p string) string { return set(t, p, metricNorthd, "-1") },
			problems: []any{partNorthd}, errContains: "northd is unknown",
			values: map[string]any{"northdStatus": "unknown"}},
		"northd paused": {
			ovn:      func(t *testing.T, p string) string { return set(t, p, metricNorthd, "2") },
			problems: []any{partNorthd}, errContains: "northd is paused"},
		"ovn-controller not connected": {
			ovn:      func(t *testing.T, p string) string { return set(t, p, metricConnected, "0") },
			problems: []any{partController}, errContains: "ovn-controller is not connected",
			values: map[string]any{"controllerConnected": false}},
		"two at once": {
			ovn: func(t *testing.T, p string) string {
				return set(t, set(t, p, metricConnected, "0"), metricNorthd, "-1")
			},
			problems: []any{partNorthd, partController}, errContains: "; "},
		"northbound metric missing": {
			ovnkube:  func(t *testing.T, p string) string { return set(t, p, metricNorthbound, "") },
			probeErr: metricNorthbound},
		"southbound metric missing": {
			ovnkube:  func(t *testing.T, p string) string { return set(t, p, metricSouthbound, "") },
			probeErr: metricSouthbound},
		"connection metric missing, northd broken": {
			ovn: func(t *testing.T, p string) string {
				return set(t, set(t, p, metricConnected, ""), metricNorthd, "-1")
			},
			probeErr: metricConnected},
		"northd metric missing": {
			ovn:      func(t *testing.T, p string) string { return set(t, p, metricNorthd, "") },
			probeErr: metricNorthd},
		"not a number": {
			ovnkube:  func(t *testing.T, p string) string { return set(t, p, metricNorthbound, "NaN") },
			probeErr: "NaN"},
		"not metrics": {
			ovnkube:  func(*testing.T, string) string { return "<html>hello</html>" },
			probeErr: "reading the metrics"},
		"empty page": {
			ovn:      func(*testing.T, string) string { return "" },
			probeErr: metricConnected},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ovnkube, daemons := fixture(t, "ovnkube.txt"), fixture(t, "ovn.txt")
			if tc.ovnkube != nil {
				ovnkube = tc.ovnkube(t, ovnkube)
			}
			if tc.ovn != nil {
				daemons = tc.ovn(t, daemons)
			}
			now := at
			if !tc.now.IsZero() {
				now = tc.now
			}
			p := &Plugin{OVNKubeAddress: serve(t, ovnkube), OVNAddress: serve(t, daemons),
				Now: func() time.Time { return now }}
			// Through the plugin's socket, as the agent sees it.
			_, c := plugintest.Serve(t, p.SDK("test"))
			resp, err := c.Probe(context.Background(), &pb.ProbeRequest{Probe: "NodeHealth"})
			if tc.probeErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.probeErr) {
					t.Fatalf("error %v; want one with %q", err, tc.probeErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if resp.GetOk() != (len(tc.problems) == 0) || !strings.Contains(resp.GetError(), tc.errContains) {
				t.Fatalf("ok %v, error %q", resp.GetOk(), resp.GetError())
			}
			v := resp.GetValues().AsMap()
			if tc.problems == nil {
				tc.problems = []any{}
			}
			if !reflect.DeepEqual(v["problems"], tc.problems) {
				t.Errorf("problems %v; want %v", v["problems"], tc.problems)
			}
			for k, want := range tc.values {
				if v[k] != want {
					t.Errorf("%s = %v; want %v", k, v[k], want)
				}
			}
		})
	}
}

// On a real node a frozen northd or ovn-controller hangs the second page,
// while the first one still answers.
func TestNodeHealthDaemonHung(t *testing.T) {
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer hung.Close()
	defer close(release)
	page := fixture(t, "ovnkube.txt")
	for name, tc := range map[string]struct {
		page     string
		problems []string
	}{
		"at first":                 {page, []string{partDaemons}},
		"northd falls behind":      {set(t, page, metricSouthbound, "1.7e+09"), []string{partNorthd, partDaemons}},
		"and ovnkube cannot write": {set(t, page, metricNorthbound, "0"), []string{partNorthbound, partDaemons}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			start := time.Now()
			p := &Plugin{OVNKubeAddress: serve(t, tc.page), OVNAddress: strings.TrimPrefix(hung.URL, "http://"),
				Now: func() time.Time { return at }}
			res, err := p.nodeHealth(ctx, sdk.ProbeRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if res.OK || res.Values["reachable"] != true || res.Values["northdStatus"] != "unknown" ||
				res.Values["controllerConnected"] != false || !reflect.DeepEqual(res.Values["problems"], tc.problems) {
				t.Errorf("result %+v", res)
			}
			if d := time.Since(start); d > 1500*time.Millisecond {
				t.Errorf("took %s: the answer must come well before the caller's deadline", d)
			}
		})
	}
	// A first page that says nothing is unknown, whatever the second does.
	p := &Plugin{OVNKubeAddress: serve(t, set(t, page, metricNorthbound, "")), OVNAddress: strings.TrimPrefix(hung.URL, "http://")}
	if res, err := p.nodeHealth(context.Background(), sdk.ProbeRequest{}); err == nil {
		t.Errorf("result %+v; want an error", res)
	}
}

// ovnkube not answering is the fault the probe is for, whichever way it does
// not: refused, an HTTP error, or hung with the connection taken.
func TestNodeHealthNoAnswer(t *testing.T) {
	gone := httptest.NewServer(nil)
	gone.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer broken.Close()
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer hung.Close()
	defer close(release)
	addr := func(s *httptest.Server) string { return strings.TrimPrefix(s.URL, "http://") }

	for name, p := range map[string]*Plugin{
		"refused":    {OVNKubeAddress: addr(gone), OVNAddress: addr(gone)},
		"HTTP error": {OVNKubeAddress: addr(broken), OVNAddress: addr(broken)},
		"hung":       {OVNKubeAddress: addr(hung), OVNAddress: addr(hung)},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			start := time.Now()
			res, err := p.nodeHealth(ctx, sdk.ProbeRequest{})
			if err != nil {
				t.Fatal(err)
			}
			if res.OK || res.Values["reachable"] != false || !reflect.DeepEqual(res.Values["problems"], []string{partOVNKube}) {
				t.Errorf("result %+v", res)
			}
			if d := time.Since(start); d > 1500*time.Millisecond {
				t.Errorf("took %s: the answer must come well before the caller's deadline", d)
			}
		})
	}
}
