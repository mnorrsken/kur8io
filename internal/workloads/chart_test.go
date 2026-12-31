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
)

const group = "workloads.kur8io.nlforge.se"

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
	r := roles(t, "--set", "ui.enabled=true,ui.host=ui.example.com")
	for role, want := range map[string][]string{
		"ClusterRole/-ui": {"incidents", "remediations", "policies"},
		"Role/-ui":        {"checks", "runbooks"},
	} {
		if got := r[role]; len(got) != 1 || !slices.Equal(got[0].APIGroups, []string{group}) || !slices.Equal(got[0].Resources, want) ||
			!slices.Equal(got[0].Verbs, []string{"get", "list", "watch"}) {
			t.Errorf("%s = %+v", role, got)
		}
	}
	client := false
	for _, u := range chart(t, "--set", "ui.enabled=true,ui.host=ui.example.com") {
		switch u.GetKind() {
		case "OAuthClient":
			uris, _, _ := unstructured.NestedStringSlice(u.Object, "redirectURIs")
			client = slices.Equal(uris, []string{"https://ui.example.com/auth/callback"}) && u.Object["secret"] != ""
		case "Deployment":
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
	for _, set := range []string{"ui.auth.openshift.enabled=false", "ui.auth.oidc.enabled=true", "ui.host="} {
		if out, err := exec.Command(helm, "template", own, "../../charts/kur8io-workloads", "--set", "ui.enabled=true,ui.host=ui.example.com",
			"--set", set).CombinedOutput(); err == nil {
			t.Errorf("%s: rendered\n%s", set, out)
		}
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
				if slices.Contains(rule.Verbs, "create") && res != "policies" {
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
