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

package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	workloadsv1alpha1 "github.com/mnorrsken/kur8io/api/workloads/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/plugins/ceph"
	"github.com/mnorrsken/kur8io/internal/plugins/cilium"
	"github.com/mnorrsken/kur8io/internal/plugins/cnpg"
	"github.com/mnorrsken/kur8io/internal/plugins/flannel"
	"github.com/mnorrsken/kur8io/internal/plugins/ovn"
	"github.com/mnorrsken/kur8io/pkg/decision"
	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// These tests fail when a probe, an action or a parameter is added or changed
// and the catalog is not.

type schema = apiextensionsv1.JSONSchemaProps

// specSchema is the schema of a kind's spec, from the generated CRD.
func specSchema(t *testing.T, plural string) schema {
	t.Helper()
	return crdSpec(t, "bases", "kur8io.nlforge.se_kuratio"+plural+".yaml")
}

func crdSpec(t *testing.T, dir, file string) schema {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "crd", dir, file))
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}
	return crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
}

func enum(t *testing.T, s schema) []string {
	t.Helper()
	out := make([]string, 0, len(s.Enum))
	for _, v := range s.Enum {
		var x string
		if err := json.Unmarshal(v.Raw, &x); err != nil {
			t.Fatal(err)
		}
		out = append(out, x)
	}
	if len(out) == 0 {
		t.Fatal("the schema has no enum here")
	}
	return out
}

func sameSet(t *testing.T, what string, got, want []string) {
	t.Helper()
	got, want = slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n the catalog has %v\n the code has    %v", what, got, want)
	}
}

func names[T any](list []T, name func(T) string) []string {
	out := make([]string, 0, len(list))
	for _, x := range list {
		out = append(out, name(x))
	}
	return out
}

func fieldNames(list []Field) []string { return names(list, func(f Field) string { return f.Name }) }
func paramNames(ps []Param) []string   { return names(ps, func(p Param) string { return p.Name }) }
func probeNames(ps []Probe) []string   { return names(ps, func(p Probe) string { return p.Name }) }
func actionNames(as []Action) []string {
	return names(as, func(a Action) string { return a.Name })
}

// checkParams compares parameters with the object they are fields of. Names in
// conditional are required only sometimes, which the schema's rules say.
func checkParams(t *testing.T, what string, ps []Param, s schema, conditional ...string) {
	t.Helper()
	want := make([]string, 0, len(s.Properties))
	for n := range s.Properties {
		want = append(want, n)
	}
	sameSet(t, "parameters of "+what, paramNames(ps), want)
	for _, p := range ps {
		if required := slices.Contains(s.Required, p.Name); required != p.Required && !slices.Contains(conditional, p.Name) {
			t.Errorf("%s: %s: required is %v in the catalog, %v in the CRD", what, p.Name, p.Required, required)
		}
		def := ""
		if d := s.Properties[p.Name].Default; d != nil {
			def = strings.Trim(string(d.Raw), `"`)
		}
		if def != p.Default {
			t.Errorf("%s: %s: default is %q in the catalog, %q in the CRD", what, p.Name, p.Default, def)
		}
	}
}

func TestSourcesMatchTheCRD(t *testing.T) {
	src := specSchema(t, "checks").Properties["source"]
	sameSet(t, "sources", names(sources(), func(s Source) string { return string(s.Type) }), enum(t, src.Properties["type"]))
	for _, s := range sources() {
		ps := s.Params
		var conditional []string
		if s.Type == kur8iov1alpha1.SourceNode {
			// The rest of its fields are parameters of single probes.
			for _, p := range nodeProbes() {
				ps = append(ps, p.Params...)
				conditional = append(conditional, paramNames(p.Params)...)
			}
		}
		checkParams(t, string(s.Type), ps, src.Properties[s.Field], conditional...)
	}
}

// Kuratio Workloads has less than Kuratio for the cluster, and its catalog must
// not promise more.
func TestWorkloadsMatchesItsCRDs(t *testing.T) {
	c := Workloads()
	check := crdSpec(t, "workloads", "workloads.kur8io.nlforge.se_kuratioappchecks.yaml")
	src := check.Properties["source"]
	sameSet(t, "sources", names(c.Sources, func(s Source) string { return string(s.Type) }), enum(t, src.Properties["type"]))
	fields := append(make([]string, 0, 1+len(c.Sources)), "type")
	for _, s := range c.Sources {
		checkParams(t, string(s.Type), s.Params, src.Properties[s.Field])
		fields = append(fields, s.Field)
		var ex workloadsv1alpha1.CheckSpec
		if err := yaml.UnmarshalStrict([]byte(s.Example), &ex); err != nil {
			t.Errorf("example of %s: %v", s.Type, err)
		}
	}
	sameSet(t, "fields of source", fields, slices.Collect(maps.Keys(src.Properties)))

	runbook := crdSpec(t, "workloads", "workloads.kur8io.nlforge.se_kuratioapprunbooks.yaml")
	step := runbook.Properties["steps"].Items.Schema
	act := step.Properties["action"]
	sameSet(t, "actions", actionNames(c.Actions), enum(t, act.Properties["type"]))
	sameSet(t, "fields of action", []string{"type"}, slices.Collect(maps.Keys(act.Properties)))
	for _, a := range c.Actions {
		if len(a.Params) > 0 {
			t.Errorf("%s has parameters", a.Name)
		}
	}
	if len(c.Probes)+len(c.Plugins) > 0 {
		t.Error("there are no probes and no plugins")
	}

	// The CRDs name what an expression sees in backquotes.
	sees := func(s schema) []string {
		found := regexp.MustCompile("`([a-zA-Z]+)`").FindAllStringSubmatch(s.Description, -1)
		return names(found, func(m []string) string { return m[1] })
	}
	want := map[string][]string{
		"Check faultWhen and evidence": append(sees(check.Properties["faultWhen"]), "variables"),
		"Runbook diagnosis.when":       sees(runbook.Properties["diagnosis"].Properties["when"]),
		"Runbook step preconditions":   sees(step.Properties["preconditions"]),
	}
	if len(c.Expressions) != len(want) {
		t.Errorf("%d expressions, want %d", len(c.Expressions), len(want))
	}
	for _, e := range c.Expressions {
		sameSet(t, "variables of "+e.Where, fieldNames(e.Variables), want[e.Where])
	}
}

func TestNodeProbesMatchTheCRD(t *testing.T) {
	node := specSchema(t, "checks").Properties["source"].Properties["node"]
	sameSet(t, "node probes", probeNames(nodeProbes()), enum(t, node.Properties["probe"]))
}

func TestActionsMatchTheCRD(t *testing.T) {
	spec := specSchema(t, "runbooks")
	act := spec.Properties["steps"].Items.Schema.Properties["action"]
	sameSet(t, "actions", actionNames(actions()), enum(t, act.Properties["type"]))
	seen := []string{"type"}
	for _, a := range actions() {
		if len(a.Params) == 0 {
			continue
		}
		field, _, _ := strings.Cut(a.Params[0].Name, ".")
		seen = append(seen, field)
		ps := slices.Clone(a.Params)
		for i := range ps {
			name, ok := strings.CutPrefix(ps[i].Name, field+".")
			if !ok {
				t.Errorf("%s: parameter %s is not in %s", a.Name, ps[i].Name, field)
			}
			ps[i].Name = name
		}
		checkParams(t, a.Name, ps, act.Properties[field])
	}
	fields := make([]string, 0, len(act.Properties))
	for n := range act.Properties {
		fields = append(fields, n)
	}
	sameSet(t, "fields of action", seen, fields)
}

// The rules of the Runbook CRD say which actions need high risk and which may
// run offline.
func TestRiskAndOfflineMatchTheCRD(t *testing.T) {
	var highRisk, offline []string
	quoted := regexp.MustCompile(`'([A-Z][A-Za-z]+)'`)
	for _, r := range specSchema(t, "runbooks").XValidations {
		var found []string
		for _, m := range quoted.FindAllStringSubmatch(r.Rule, -1) {
			found = append(found, m[1])
		}
		switch {
		case strings.Contains(r.Rule, "markNodeOutOfService"):
			// High only with one of its proofs.
			highRisk = append(highRisk, string(kur8iov1alpha1.ActionMarkNodeOutOfService))
		case strings.HasPrefix(r.Rule, "self.risk == 'high'"):
			highRisk = append(highRisk, found...)
		case strings.Contains(r.Rule, "self.offline") && len(found) > 0:
			offline = append(offline, found...)
		}
	}
	var gotHigh, gotOffline []string
	for _, a := range actions() {
		if a.Risk == kur8iov1alpha1.RiskHigh {
			gotHigh = append(gotHigh, a.Name)
		}
		if a.Offline {
			gotOffline = append(gotOffline, a.Name)
		}
	}
	sameSet(t, "actions that need high risk", gotHigh, highRisk)
	sameSet(t, "actions that may run offline", gotOffline, offline)
}

func TestActionsRunWhereTheCatalogSays(t *testing.T) {
	for _, a := range actions() {
		want := Controller
		if decision.NodeSide(kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionType(a.Name)}) {
			want = Agent
		}
		if a.RunsIn != want {
			t.Errorf("%s runs in the %s, the catalog says %s", a.Name, want, a.RunsIn)
		}
	}
}

// The agent's probes set their results by name.
func TestNodeProbeResultsMatchTheCode(t *testing.T) {
	var code []byte
	files, err := filepath.Glob(filepath.Join("..", "..", "internal", "agent", "probe", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no probe code found: %v", err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		code = append(code, data...)
	}
	known := append(fieldNames(CommonResults()), "targets")
	for _, p := range nodeProbes() {
		for _, f := range p.Results {
			known = append(known, f.Name)
			if !bytes.Contains(code, []byte(`"`+f.Name+`"`)) {
				t.Errorf("%s: no probe sets %s", p.Name, f.Name)
			}
		}
	}
	for _, m := range regexp.MustCompile(`\br\["([A-Za-z0-9]+)"\]`).FindAllSubmatch(code, -1) {
		if name := string(m[1]); !slices.Contains(known, name) {
			t.Errorf("a probe sets %s, which is not in the catalog", name)
		}
	}
}

func TestPluginsMatchTheirCode(t *testing.T) {
	declared := map[string]*sdk.Plugin{}
	for _, p := range []*sdk.Plugin{(&cilium.Plugin{}).SDK(""), (&flannel.Plugin{}).SDK(""), (&ovn.Plugin{}).SDK(""),
		(&ceph.Plugin{}).SDK(""), (&cnpg.Plugin{}).SDK("")} {
		declared[p.Name] = p
	}
	dirs, err := filepath.Glob(filepath.Join("..", "..", "internal", "plugins", "*", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var built []string
	for _, d := range dirs {
		if n := filepath.Base(filepath.Dir(d)); !slices.Contains(built, n) {
			built = append(built, n)
		}
	}
	sameSet(t, "plugins", names(plugins(), func(p Plugin) string { return p.Name }), built)

	for _, p := range plugins() {
		d := declared[p.Name]
		if d == nil {
			t.Errorf("plugin %s is not in this test", p.Name)
			continue
		}
		sameSet(t, p.Name+"'s probes", probeNames(p.Probes), names(d.Probes, func(x sdk.Probe) string { return x.Name }))
		sameSet(t, p.Name+"'s actions", actionNames(p.Actions), names(d.Actions, func(x sdk.Action) string { return x.Name }))
		for i, x := range d.Probes {
			got := p.Probes[i]
			checkPluginParams(t, p.Name+" "+x.Name, got.Params, x.Params)
			listed := values(x.Description)
			if len(listed) == 0 {
				t.Errorf("%s %s: its description names no values", p.Name, x.Name)
			}
			known := fieldNames(got.Results)
			if got.Targets != "" {
				// The node a target names is not always in the description.
				known = slices.DeleteFunc(known, func(s string) bool { return s == "node" && !slices.Contains(listed, s) })
			}
			sameSet(t, p.Name+" "+x.Name+"'s results", known, listed)
		}
		for i, x := range d.Actions {
			got := p.Actions[i]
			checkPluginParams(t, p.Name+" "+x.Name, got.Params, x.Params)
			if (got.Risk == kur8iov1alpha1.RiskLow) != (x.Risk == sdk.RiskLow) {
				t.Errorf("%s %s: risk is %s in the catalog, not in the plugin", p.Name, x.Name, got.Risk)
			}
		}
	}
}

func checkPluginParams(t *testing.T, what string, got []Param, want []sdk.Param) {
	t.Helper()
	line := func(name string, required bool) string { return fmt.Sprintf("%s (required: %v)", name, required) }
	sameSet(t, "parameters of "+what, names(got, func(p Param) string { return line(p.Name, p.Required) }),
		names(want, func(p sdk.Param) string { return line(p.Name, p.Required) }))
}

// values are the names in the "Values: a, b (what it is), c." of a probe's
// description.
func values(description string) []string {
	_, list, ok := strings.Cut(description, "Values: ")
	if !ok {
		return nil
	}
	list = regexp.MustCompile(`\s*\([^)]*\)`).ReplaceAllString(list, "")
	list, _, _ = strings.Cut(list, ".")
	list, _, _ = strings.Cut(list, ";")
	var out []string
	for v := range strings.SplitSeq(list, ",") {
		out = append(out, strings.TrimSpace(v))
	}
	return out
}

// Every field of result that a built-in rule reads must be in the catalog,
// with its own probe or source.
func TestBuiltInRulesUseKnownResults(t *testing.T) {
	results := map[string][]string{}
	common := fieldNames(CommonResults())
	addProbe := func(key string, p Probe) {
		results[key] = append(slices.Clone(common), fieldNames(p.Results)...)
		if p.Targets != "" {
			results[key] = append(results[key], fieldNames(TargetResults())...)
		}
	}
	for _, s := range sources() {
		results[string(s.Type)] = fieldNames(s.Results)
	}
	for _, p := range nodeProbes() {
		addProbe("Node "+p.Name, p)
	}
	for _, pl := range plugins() {
		for _, p := range pl.Probes {
			addProbe(pl.Name+" "+p.Name, p)
		}
	}
	reads, checks := regexp.MustCompile(`\bresult\.([A-Za-z0-9]+)`), 0
	err := filepath.WalkDir(filepath.Join("..", "..", "charts", "kur8io", "rules"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for doc := range bytes.SplitSeq(data, []byte("\n---\n")) {
			var c kur8iov1alpha1.KuratioCheck
			if err := yaml.Unmarshal(doc, &c); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if c.Kind != "KuratioCheck" {
				continue
			}
			checks++
			key := string(c.Spec.Source.Type)
			if n := c.Spec.Source.Node; n != nil {
				key = "Node " + string(n.Probe)
			} else if p := c.Spec.Source.Plugin; p != nil {
				key = string(p.Plugin) + " " + string(p.Probe)
			}
			text := string(c.Spec.FaultWhen)
			for _, v := range c.Spec.Variables {
				text += "\n" + string(v.Expression)
			}
			for _, e := range c.Spec.Evidence {
				text += "\n" + string(e.Expression)
			}
			for _, m := range reads.FindAllStringSubmatch(text, -1) {
				if !slices.Contains(results[key], m[1]) {
					t.Errorf("%s reads result.%s, which the catalog does not have for %s", c.Name, m[1], key)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checks == 0 {
		t.Fatal("no built-in checks found")
	}
}

func TestEntriesAreComplete(t *testing.T) {
	entriesAreComplete(t, All())
	entriesAreComplete(t, Workloads())
}

func entriesAreComplete(t *testing.T, c Catalog) {
	t.Helper()
	filled := func(what string, texts ...string) {
		t.Helper()
		if slices.Contains(texts, "") {
			t.Errorf("%s: a text is empty", what)
		}
	}
	described := func(what string, ps []Param, results []Field) {
		t.Helper()
		for _, p := range ps {
			filled(what+" "+p.Name, p.Name, p.Type, p.Description)
		}
		for _, f := range results {
			filled(what+" "+f.Name, f.Name, f.Type, f.Description)
		}
	}
	for _, s := range c.Sources {
		filled(string(s.Type), s.Description, s.Target, s.Field, s.Example)
		described(string(s.Type), s.Params, s.Results)
	}
	probes, acts := c.Probes, c.Actions
	for _, p := range c.Plugins {
		filled(p.Name, p.Description)
		probes, acts = append(probes, p.Probes...), append(acts, p.Actions...)
	}
	for _, p := range probes {
		filled(p.Name, p.Description, p.OK, p.Example)
		described(p.Name, p.Params, p.Results)
	}
	for _, a := range acts {
		filled(a.Name, a.Description, a.Target, string(a.Risk), a.Example)
		described(a.Name, a.Params, nil)
	}
	for _, e := range c.Expressions {
		filled(e.Where, e.Where)
		described(e.Where, nil, e.Variables)
	}
}
