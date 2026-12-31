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

package workloads

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"
)

const (
	group      = "workloads.kur8io.nlforge.se"
	deployment = "Deployment"
)

func roles(t *testing.T, args ...string) map[string][]rbacv1.PolicyRule {
	t.Helper()
	out := map[string][]rbacv1.PolicyRule{}
	for _, u := range chart(t, args...) {
		if u.GetKind() != "ClusterRole" && u.GetKind() != "Role" {
			continue
		}
		var r rbacv1.ClusterRole
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &r); err != nil {
			t.Fatal(err)
		}
		out[u.GetKind()+"/"+strings.TrimPrefix(u.GetName(), own)] = r.Rules
	}
	return out
}

// What the ServiceAccount may in all namespaces: read, but never Secrets or
// ConfigMaps, and write only Kuratio's own objects and Events.
func TestControllerRights(t *testing.T) {
	r := roles(t, "--set", "metrics.enabled=true")
	rules := r["ClusterRole/"]
	if len(rules) == 0 {
		t.Fatal("the controller has no ClusterRole")
	}
	read := []string{"get", "list", "watch"}
	for _, rule := range rules {
		for _, res := range rule.Resources {
			if slices.Contains([]string{"secrets", "configmaps", "*", "pods/log", "pods/exec"}, res) {
				t.Errorf("may use %s: %v", res, rule.Verbs)
			}
		}
		for _, v := range rule.Verbs {
			ownKind := slices.Equal(rule.APIGroups, []string{group})
			event := slices.Equal(rule.APIGroups, []string{"events.k8s.io"}) && slices.Equal(rule.Resources, []string{"events"})
			if !slices.Contains(read, v) && !ownKind && !event || v == "*" {
				t.Errorf("may %s %v of %v", v, rule.Resources, rule.APIGroups)
			}
		}
		if slices.Contains(rule.APIGroups, "*") || len(rule.NonResourceURLs) > 0 {
			t.Errorf("may too much: %+v", rule)
		}
	}
	if rep := r["ClusterRole/-repair"]; len(rep) != 1 || !slices.Equal(rep[0].Resources, []string{"pods"}) || !slices.Equal(rep[0].Verbs, []string{"delete"}) {
		t.Errorf("the role for repairs: %+v", rep)
	}
	for _, u := range chart(t) {
		if name, _, _ := unstructured.NestedString(u.Object, "roleRef", "name"); name == own+"-repair" {
			t.Errorf("%s %s gives the right to repair", u.GetKind(), u.GetName())
		}
	}
}

// The UI has every team's objects, so it may only read them, and nothing else.
// Without a login it would show them to everybody.
func TestUIRights(t *testing.T) {
	r := roles(t, "--set", "ui.enabled=true,ui.route.host=ui.example.com")
	for role, want := range map[string][]string{
		"ClusterRole/-ui": {"kuratioappincidents", "kuratioappremediations", "kuratioapppolicies"},
		"Role/-ui":        {"kuratioappchecks", "kuratioapprunbooks"},
	} {
		if got := r[role]; len(got) != 1 || !slices.Equal(got[0].APIGroups, []string{group}) || !slices.Equal(got[0].Resources, want) ||
			!slices.Equal(got[0].Verbs, []string{"get", "list", "watch"}) {
			t.Errorf("%s = %+v", role, got)
		}
	}
	client := false
	for _, u := range chart(t, "--set", "ui.enabled=true,ui.route.host=ui.example.com") {
		switch u.GetKind() {
		case "OAuthClient":
			uris, _, _ := unstructured.NestedStringSlice(u.Object, "redirectURIs")
			client = slices.Equal(uris, []string{"https://ui.example.com/auth/callback"}) && u.Object["secret"] != ""
		case deployment:
			pod, _, _ := unstructured.NestedMap(u.Object, "spec", "template", "spec", "securityContext")
			if _, fixed := pod["runAsUser"]; fixed {
				t.Errorf("%s has a fixed user ID, which OpenShift refuses", u.GetName())
			}
		}
	}
	if !client {
		t.Error("no OAuthClient for exactly this host")
	}
}

func TestUINeedsALogin(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	for _, set := range []string{"ui.auth.openshift.enabled=false", "ui.auth.oidc.enabled=true", "ui.route.host=", "ui.route.enabled=false",
		"ui.route.enabled=false,ui.ingress.enabled=true"} {
		if out, err := exec.Command(helm, "template", own, "../../charts/kur8io-workloads", "--set", "ui.enabled=true,ui.route.host=ui.example.com",
			"--set", set).CombinedOutput(); err == nil {
			t.Errorf("%s: rendered\n%s", set, out)
		}
	}
}

// The provider sends people back to the host that they opened: that of the Route,
// or else of the Ingress, unless redirectURL says another.
func TestUICallback(t *testing.T) {
	oidc := "ui.enabled=true,ui.auth.openshift.enabled=false,ui.auth.oidc.enabled=true,ui.auth.oidc.issuerURL=https://idp.example.com," +
		"ui.auth.oidc.clientID=c,ui.auth.oidc.clientSecret=s,ui.route.host=route.example.com"
	ingress := ",ui.route.enabled=false,ui.ingress.enabled=true,ui.ingress.hosts[0].host=in.example.com," +
		"ui.ingress.hosts[0].paths[0].path=/,ui.ingress.hosts[0].paths[0].pathType=Prefix"
	for set, want := range map[string]string{
		oidc:           "https://route.example.com/auth/callback",
		oidc + ingress: "https://in.example.com/auth/callback",
		oidc + ingress + ",ui.auth.oidc.redirectURL=https://x.example.com/auth/callback":                  "https://x.example.com/auth/callback",
		oidc + ",ui.route.enabled=false,ui.auth.oidc.redirectURL=https://proxy.example.com/auth/callback": "https://proxy.example.com/auth/callback",
	} {
		got := ""
		for _, u := range chart(t, "--set", set) {
			if u.GetKind() != deployment || u.GetName() != own+"-ui" {
				continue
			}
			cs, _, _ := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers")
			envs, _, _ := unstructured.NestedSlice(cs[0].(map[string]any), "env")
			for _, e := range envs {
				if e := e.(map[string]any); e["name"] == "OIDC_REDIRECT_URL" {
					got, _ = e["value"].(string)
				}
			}
		}
		if got != want {
			t.Errorf("%s: callback %q, want %q", set, got, want)
		}
	}
}

// Both charts have the same keys for the same things, and these are the only
// differences.
func TestSameKeysAsTheClusterChart(t *testing.T) {
	onlyCluster := []string{"agent", "apiServer", "manager.hostNetwork", "manager.priorityClassName", "plugins",
		"podSecurityContext.runAsGroup", "podSecurityContext.runAsUser", "policyPack",
		// Everybody signs in with their own rights there, and may approve.
		"ui.auth.oidc.approvals", "ui.auth.oidc.editing"}
	onlyWorkloads := []string{"extraReadRules", "manager.apiQPS", "platform", "ui.auth.openshift", "ui.route"}

	values := func(chart string) map[string]any {
		raw, err := os.ReadFile(filepath.Join("../../charts", chart, "values.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := yaml.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	var missing func(in, from map[string]any, path string) []string
	missing = func(in, from map[string]any, path string) (out []string) {
		for k, v := range in {
			other, ok := from[k]
			if !ok {
				out = append(out, path+k)
				continue
			}
			a, isMap := v.(map[string]any)
			b, isMapToo := other.(map[string]any)
			if isMap != isMapToo {
				t.Errorf("%s%s is not of the same type in both charts", path, k)
			}
			out = append(out, missing(a, b, path+k+".")...)
		}
		slices.Sort(out)
		return out
	}
	cluster, teams := values("kur8io"), values(own)
	if got := missing(cluster, teams, ""); !slices.Equal(got, onlyCluster) {
		t.Errorf("only in the chart kur8io: %v, want %v", got, onlyCluster)
	}
	if got := missing(teams, cluster, ""); !slices.Equal(got, onlyWorkloads) {
		t.Errorf("only in the chart %s: %v, want %v", own, got, onlyWorkloads)
	}
}

// What people get with the roles view, edit and admin.
func TestTeamRights(t *testing.T) {
	r := roles(t)
	for role, want := range map[string]string{
		"ClusterRole/-view":  "get list watch",
		"ClusterRole/-edit":  "patch update",
		"ClusterRole/-admin": "create delete patch update",
		"Role/-rules":        "get list watch",
	} {
		var verbs []string
		for _, rule := range r[role] {
			verbs = append(verbs, rule.Verbs...)
			if !slices.Equal(rule.APIGroups, []string{group}) {
				t.Errorf("%s is about %v", role, rule.APIGroups)
			}
			for _, res := range rule.Resources {
				if strings.Contains(res, "/") || res == "*" {
					t.Errorf("%s has %s", role, res)
				}
				// Who can make a Remediation or an Incident can have Kuratio
				// restart any pod in the namespace, or hide what it found.
				if slices.Contains(rule.Verbs, "create") && res != "kuratioapppolicies" {
					t.Errorf("%s may create %s", role, res)
				}
			}
		}
		slices.Sort(verbs)
		if got := strings.Join(slices.Compact(verbs), " "); got != want {
			t.Errorf("%s may %q, want %q", role, got, want)
		}
	}
}

// `make helm-sync` copies the CRDs.
func TestChartCRDs(t *testing.T) {
	files, err := filepath.Glob("../../config/crd/workloads/*.yaml")
	if err != nil || len(files) != 5 {
		t.Fatalf("CRDs: %v, %v", files, err)
	}
	for _, f := range files {
		a, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join("../../charts/kur8io-workloads/crds", filepath.Base(f)))
		if err != nil || string(a) != string(b) {
			t.Errorf("%s in the chart is old, run make helm-sync (%v)", filepath.Base(f), err)
		}
	}
}
