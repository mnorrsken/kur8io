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

// Command reference writes the pages in docs/reference from pkg/catalog and the
// built-in rules. Run it with `make reference`.
package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/catalog"
)

const header = "<!-- Made by `make reference` from pkg/catalog. Do not edit. -->\n\n"

func main() {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	if err := write(root); err != nil {
		fmt.Fprintln(os.Stderr, "reference:", err)
		os.Exit(1)
	}
}

func write(root string) error {
	pages, err := pages(filepath.Join(root, "charts", "kur8io", "rules"))
	if err != nil {
		return err
	}
	for name, text := range pages {
		if err := os.WriteFile(filepath.Join(root, "docs", "reference", name), []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// use is a built-in rule and the file it is in.
type use struct{ rule, file string }

// uses maps "probe/<name>", "source/<type>", "action/<name>",
// "<plugin>/probe/<name>" and "<plugin>/action/<name>" to the built-in rules
// that have it.
type uses map[string][]use

func (u uses) add(key, rule, file string) {
	if x := (use{rule, file}); !slices.Contains(u[key], x) {
		u[key] = append(u[key], x)
	}
}

func readRules(dir string) (uses, error) {
	out := uses{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".yaml" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		for doc := range bytes.SplitSeq(data, []byte("\n---\n")) {
			if err := out.addDoc(doc, filepath.ToSlash(file)); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
		}
		return nil
	})
	return out, err
}

func (u uses) addDoc(doc []byte, file string) error {
	var kind struct{ Kind string }
	if err := yaml.Unmarshal(doc, &kind); err != nil {
		return err
	}
	switch kind.Kind {
	case "KuratioCheck":
		var c kur8iov1alpha1.KuratioCheck
		if err := yaml.Unmarshal(doc, &c); err != nil {
			return err
		}
		src := c.Spec.Source
		switch {
		case src.Node != nil:
			u.add("probe/"+string(src.Node.Probe), c.Name, file)
		case src.Plugin != nil:
			u.add(string(src.Plugin.Plugin)+"/probe/"+string(src.Plugin.Probe), c.Name, file)
		default:
			u.add("source/"+string(src.Type), c.Name, file)
		}
	case "KuratioRunbook":
		var r kur8iov1alpha1.KuratioRunbook
		if err := yaml.Unmarshal(doc, &r); err != nil {
			return err
		}
		for _, s := range r.Spec.Steps {
			if p := s.Action.Plugin; p != nil {
				u.add(string(p.Plugin)+"/action/"+string(p.Action), r.Name, file)
			} else {
				u.add("action/"+string(s.Action.Type), r.Name, file)
			}
		}
	}
	return nil
}

// maxUses is how many built-in rules an entry names.
const maxUses = 5

func (u uses) line(key string) string {
	list := u[key]
	if len(list) == 0 {
		return ""
	}
	var parts []string
	for _, x := range list[:min(len(list), maxUses)] {
		parts = append(parts, fmt.Sprintf("[`%s`](../../charts/kur8io/rules/%s)", x.rule, x.file))
	}
	more := ""
	if n := len(list) - maxUses; n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	return "Built-in rules that use it: " + strings.Join(parts, ", ") + more + ".\n\n"
}

func pages(rules string) (map[string]string, error) {
	u, err := readRules(rules)
	if err != nil {
		return nil, fmt.Errorf("reading the built-in rules: %w", err)
	}
	c := catalog.All()
	return map[string]string{
		"sources.md": sourcesPage(c, u),
		"probes.md":  probesPage(c, u),
		"actions.md": actionsPage(c, u),
		"plugins.md": pluginsPage(c, u),
	}, nil
}

func sourcesPage(c catalog.Catalog, u uses) string {
	var b strings.Builder
	b.WriteString(header + "# Check sources and expression variables\n\n" +
		"What a `KuratioCheck` can look at. How to write one is in [Write your own checks and runbooks](../write-rules.md).\n\n" +
		"| Source | Runs in | What it does |\n| --- | --- | --- |\n")
	for _, s := range c.Sources {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", link(string(s.Type)), runners(s.RunsIn), firstSentence(s.Description))
	}
	b.WriteString("| [Variables](#variables) | | What each expression can read |\n\n")
	for _, s := range c.Sources {
		fmt.Fprintf(&b, "## %s\n\n%s\n\nThe incident is about: %s\n\n", s.Type, s.Description, lowerFirst(s.Target))
		fmt.Fprintf(&b, "Parameters, under `spec.source.%s`:\n\n", s.Field)
		params(&b, s.Params)
		switch {
		case len(s.Results) > 0:
			fields(&b, "Fields of `result`:", s.Results)
		case s.Type == kur8iov1alpha1.SourceNode:
			b.WriteString("The probes and their results are in [Node probes](probes.md).\n\n")
		case s.Type == kur8iov1alpha1.SourcePlugin:
			b.WriteString("The probes and their results are in [Plugins](plugins.md).\n\n")
		}
		example(&b, s.Example)
		b.WriteString(u.line("source/" + string(s.Type)))
	}
	b.WriteString("## Variables\n\n")
	for _, e := range c.Expressions {
		of := make([]string, 0, len(e.Sources))
		for _, s := range e.Sources {
			of = append(of, "`"+string(s)+"`")
		}
		title := e.Where
		if len(of) > 0 {
			title += ", for " + strings.Join(of, ", ")
		}
		fields(&b, "**"+title+"**", e.Variables)
	}
	return end(&b)
}

func probesPage(c catalog.Catalog, u uses) string {
	var b strings.Builder
	b.WriteString(header + "# Node probes\n\n" +
		"What a `KuratioCheck` with source `Node` can ask. The [node agent](../../README.md#how-it-works) runs them on every node,\n" +
		"or on those that `nodeSelector` picks. How to write a check is in\n" +
		"[Write your own checks and runbooks](../write-rules.md).\n\n" + probeIntro() +
		"| Probe | What it does |\n| --- | --- |\n")
	for _, p := range c.Probes {
		fmt.Fprintf(&b, "| %s | %s |\n", link(p.Name), firstSentence(p.Description))
	}
	b.WriteString("\n")
	for _, p := range c.Probes {
		probe(&b, "##", p, "Parameters, under `spec.source.node`:", u.line("probe/"+p.Name))
	}
	return end(&b)
}

func actionsPage(c catalog.Catalog, u uses) string {
	var b strings.Builder
	b.WriteString(header + "# Actions\n\n" +
		"What a step of a `KuratioRunbook` can do. There is no action that runs a command or a script. How to write a runbook is\n" +
		"in [Write your own checks and runbooks](../write-rules.md).\n\n" +
		"**Least risk** `high` means that the runbook must have `risk: high`. **Offline** means that the runbook may have\n" +
		"`offline: true`, so that the agent can run it [while the API is down](../../README.md#when-the-api-is-down).\n\n" +
		"| Action | Runs in | Least risk | Offline | What it does |\n| --- | --- | --- | --- | --- |\n")
	for _, a := range c.Actions {
		off := "-"
		if a.Offline {
			off = "yes"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", link(a.Name), runners([]catalog.Runner{a.RunsIn}), a.Risk, off,
			firstSentence(a.Description))
	}
	b.WriteString("\n")
	for _, a := range c.Actions {
		action(&b, "##", a, "Parameters, under `action`:", u.line("action/"+a.Name))
	}
	return end(&b)
}

func pluginsPage(c catalog.Catalog, u uses) string {
	var b strings.Builder
	b.WriteString(header + "# Plugins\n\n" +
		"The probes and actions of the plugins that ship with Kuratio. A plugin works only when it is turned on in the Helm\n" +
		"values (`plugins.<name>.enabled`) and listed in the Policy's `spec.plugins`, with the actions it may run. What your\n" +
		"cluster runs is in the Policy's status:\n\n" +
		"```sh\nkubectl get kuratiopolicy.kur8io.nlforge.se cluster -o jsonpath='{.status.plugins}' | jq\n```\n\n" +
		"To make one, see [Build a plugin](../plugins.md).\n\n" + probeIntro() +
		"| Plugin | Scope | Probes | Actions |\n| --- | --- | --- | --- |\n")
	for _, p := range c.Plugins {
		ps, as := make([]string, 0, len(p.Probes)), make([]string, 0, len(p.Actions))
		for _, x := range p.Probes {
			ps = append(ps, link(x.Name))
		}
		for _, x := range p.Actions {
			as = append(as, link(x.Name))
		}
		if len(as) == 0 {
			as = []string{"-"}
		}
		fmt.Fprintf(&b, "| %s | `%s` | %s | %s |\n", link(p.Name), p.Scope, strings.Join(ps, ", "), strings.Join(as, ", "))
	}
	b.WriteString("\n")
	for _, p := range c.Plugins {
		fmt.Fprintf(&b, "## %s\n\n%s Scope `%s`.\n\n", p.Name, p.Description, p.Scope)
		for _, x := range p.Probes {
			probe(&b, "###", x, "Parameters, under `spec.source.plugin.params`:", u.line(p.Name+"/probe/"+x.Name))
		}
		for _, x := range p.Actions {
			action(&b, "###", x, "Parameters, under `action.plugin.params`:", u.line(p.Name+"/action/"+x.Name))
		}
	}
	return end(&b)
}

func probeIntro() string {
	var b strings.Builder
	fields(&b, "Every probe has these fields in `result`:", catalog.CommonResults())
	fields(&b, "A probe that names targets is judged once for each of them, and each gets its own incident. `result` is then "+
		"about\nthat one target, and also has:", catalog.TargetResults())
	return b.String()
}

func probe(b *strings.Builder, level string, p catalog.Probe, paramTitle, used string) {
	fmt.Fprintf(b, "%s %s\n\n%s\n\n`ok` is true when: %s.\n\n", level, p.Name, p.Description, p.OK)
	if p.Targets != "" {
		fmt.Fprintf(b, "Targets: each `%s` it names.\n\n", p.Targets)
	}
	if len(p.Params) > 0 {
		b.WriteString(paramTitle + "\n\n")
		params(b, p.Params)
	}
	if len(p.Results) > 0 {
		fields(b, "Fields of `result`:", p.Results)
	}
	bullets(b, p.Notes)
	example(b, p.Example)
	b.WriteString(used)
}

func action(b *strings.Builder, level string, a catalog.Action, paramTitle, used string) {
	fmt.Fprintf(b, "%s %s\n\n%s\n\nWorks on: %s Least risk: `%s`.\n\n", level, a.Name, a.Description, lowerFirst(a.Target), a.Risk)
	if len(a.Params) > 0 {
		b.WriteString(paramTitle + "\n\n")
		params(b, a.Params)
	}
	bullets(b, a.Limits)
	example(b, a.Example)
	b.WriteString(used)
}

func params(b *strings.Builder, ps []catalog.Param) {
	b.WriteString("| Name | Type | Default | Meaning |\n| --- | --- | --- | --- |\n")
	for _, p := range ps {
		def := "-"
		if p.Default != "" {
			def = "`" + p.Default + "`"
		}
		if p.Required {
			def = "**required**"
		}
		fmt.Fprintf(b, "| `%s` | %s | %s | %s |\n", p.Name, p.Type, def, cell(p.Description))
	}
	b.WriteString("\n")
}

func fields(b *strings.Builder, title string, list []catalog.Field) {
	b.WriteString(title + "\n\n| Name | Type | Meaning |\n| --- | --- | --- |\n")
	for _, f := range list {
		fmt.Fprintf(b, "| `%s` | %s | %s |\n", f.Name, f.Type, cell(f.Description))
	}
	b.WriteString("\n")
}

func bullets(b *strings.Builder, lines []string) {
	for _, l := range lines {
		b.WriteString("- " + escape(l) + "\n")
	}
	if len(lines) > 0 {
		b.WriteString("\n")
	}
}

func example(b *strings.Builder, text string) { b.WriteString("```yaml\n" + text + "```\n\n") }

func end(b *strings.Builder) string { return strings.TrimRight(b.String(), "\n") + "\n" }

// escape keeps <name> in a text from being read as HTML.
func escape(s string) string { return strings.ReplaceAll(s, "<", "\\<") }

func cell(s string) string { return strings.ReplaceAll(escape(s), "|", "\\|") }

func link(name string) string { return "[`" + name + "`](#" + strings.ToLower(name) + ")" }

func runners(rs []catalog.Runner) string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, string(r))
	}
	return strings.Join(out, " or ")
}

func firstSentence(s string) string {
	first, _, _ := strings.Cut(s, ". ")
	return cell(strings.TrimSuffix(first, "."))
}

func lowerFirst(s string) string { return strings.ToLower(s[:1]) + s[1:] }
