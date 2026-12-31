package model

import (
	"runtime/debug"
	"slices"

	"github.com/mnorrsken/kur8io/pkg/catalog"

	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// The kinds of catalog entries.
const (
	KindSource = "Source"
	KindProbe  = "Probe"
	KindAction = "Action"
)

// FromCore is where an entry of Kuratio itself comes from; other entries
// have the plugin's name.
const FromCore = "core"

// Available says whether the cluster can use a plugin's probe or action.
type Available string

const (
	// AvailableYes: the plugin runs, and an action is listed in the Policy.
	AvailableYes Available = "yes"
	// AvailableNoPlugin: no plugin of this name reports to the Policy.
	AvailableNoPlugin Available = "noPlugin"
	// AvailableNotOffered: the plugin runs, but its version lacks this.
	AvailableNotOffered Available = "notOffered"
	// AvailableNotAllowed: the Policy does not list the action.
	AvailableNotAllowed Available = "notAllowed"
)

// CatalogEntry is a source, probe or action that a rule can use.
type CatalogEntry struct {
	Kind        string `json:"kind"`
	From        string `json:"from"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Known is false for one that Kuratio's catalog does not have: of a
	// plugin that does not ship with Kuratio, or of another version. Only
	// what the cluster says about it is filled in.
	Known   bool             `json:"known"`
	RunsIn  []catalog.Runner `json:"runsIn"`
	Target  string           `json:"target,omitempty"`
	OK      string           `json:"ok,omitempty"`
	Risk    string           `json:"risk,omitempty"`
	Offline bool             `json:"offline,omitempty"`
	// ParamsIn is the field of the rule that holds the parameters.
	ParamsIn string          `json:"paramsIn,omitempty"`
	Params   []catalog.Param `json:"params"`
	Results  []catalog.Field `json:"results"`
	Notes    []string        `json:"notes"`
	Example  string          `json:"example,omitempty"`
	// Available is empty for what is part of Kuratio itself.
	Available Available `json:"available,omitempty"`
	// Checks and Runbooks are the cluster's rules that use it.
	Checks   []string `json:"checks"`
	Runbooks []string `json:"runbooks"`
}

// Catalog is what rules can be built from, and what the cluster uses of it.
type Catalog struct {
	// Version of Kuratio that the texts describe. The cluster may run
	// another one.
	Version     string               `json:"version"`
	Entries     []CatalogEntry       `json:"entries"`
	Expressions []catalog.Expression `json:"expressions"`
}

type entryKey struct{ kind, from, name string }

// Catalog lists Kuratio's catalog, plus whatever else the cluster's rules
// and plugins have.
func (s *Snapshot) Catalog() Catalog { return s.catalogOf(catalog.All()) }

// WorkloadsCatalog is Catalog for the shared rules of Kuratio Workloads.
func (s *Snapshot) WorkloadsCatalog() Catalog { return s.catalogOf(catalog.Workloads()) }

func (s *Snapshot) catalogOf(all catalog.Catalog) Catalog {
	b := &catalogBuilder{at: map[entryKey]int{}}
	for _, x := range all.Sources {
		b.add(CatalogEntry{Kind: KindSource, From: FromCore, Name: string(x.Type), Description: x.Description, Known: true,
			RunsIn: x.RunsIn, Target: x.Target, ParamsIn: "spec.source." + x.Field, Params: x.Params, Results: x.Results,
			Example: x.Example})
	}
	for _, x := range all.Probes {
		b.add(probeEntry(FromCore, "spec.source.node", x))
	}
	for _, x := range all.Actions {
		b.add(actionEntry(FromCore, "action", x))
	}
	for _, p := range all.Plugins {
		for _, x := range p.Probes {
			b.add(probeEntry(p.Name, "spec.source.plugin.params", x))
		}
		for _, x := range p.Actions {
			b.add(actionEntry(p.Name, "action.plugin.params", x))
		}
	}
	s.pluginEntries(b)
	s.ruleEntries(b)
	for i := range b.entries {
		e := &b.entries[i]
		slices.Sort(e.Checks)
		slices.Sort(e.Runbooks)
		if e.From != FromCore {
			e.Available = s.available(e)
		}
	}
	return Catalog{Version: kuratioVersion(), Entries: b.entries, Expressions: all.Expressions}
}

func probeEntry(from, paramsIn string, x catalog.Probe) CatalogEntry {
	e := CatalogEntry{Kind: KindProbe, From: from, Name: x.Name, Description: x.Description, Known: true,
		RunsIn: []catalog.Runner{x.RunsIn}, Target: "The node.", OK: x.OK, ParamsIn: paramsIn, Params: x.Params, Notes: x.Notes,
		Example: x.Example}
	e.Results = append(catalog.CommonResults(), x.Results...)
	if x.Targets != "" {
		e.Target = "Each " + x.Targets + " it finds, with an incident of its own."
		e.Results = append(e.Results, catalog.TargetResults()...)
	}
	return e
}

func actionEntry(from, paramsIn string, x catalog.Action) CatalogEntry {
	return CatalogEntry{Kind: KindAction, From: from, Name: x.Name, Description: x.Description, Known: true,
		RunsIn: []catalog.Runner{x.RunsIn}, Target: x.Target, Risk: string(x.Risk), Offline: x.Offline, ParamsIn: paramsIn,
		Params: x.Params, Notes: x.Limits, Example: x.Example}
}

type catalogBuilder struct {
	entries []CatalogEntry
	at      map[entryKey]int
}

func (b *catalogBuilder) add(e CatalogEntry) {
	// Lists are never null in the JSON.
	e.RunsIn, e.Params, e.Results = orEmpty(e.RunsIn), orEmpty(e.Params), orEmpty(e.Results)
	e.Notes, e.Checks, e.Runbooks = orEmpty(e.Notes), orEmpty(e.Checks), orEmpty(e.Runbooks)
	b.at[entryKey{e.Kind, e.From, e.Name}] = len(b.entries)
	b.entries = append(b.entries, e)
}

// get returns an entry, and makes one if the catalog does not have it. The
// pointer is good until the next get or add.
func (b *catalogBuilder) get(kind, from, name string) *CatalogEntry {
	k := entryKey{kind, from, name}
	if _, ok := b.at[k]; !ok {
		b.add(CatalogEntry{Kind: kind, From: from, Name: name})
	}
	return &b.entries[b.at[k]]
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// pluginEntries adds what the cluster's plugins offer and the catalog lacks.
func (s *Snapshot) pluginEntries(b *catalogBuilder) {
	p := s.Policy()
	if p == nil {
		return
	}
	for _, st := range p.Typed.Status.Plugins {
		runsIn := catalog.Agent
		if st.Scope == kv1.PluginScopeCluster {
			runsIn = catalog.Controller
		}
		for _, name := range st.Probes {
			if e := b.get(KindProbe, string(st.Name), string(name)); !e.Known {
				e.RunsIn = []catalog.Runner{runsIn}
			}
		}
		for _, a := range st.Actions {
			if e := b.get(KindAction, string(st.Name), string(a.Name)); !e.Known {
				e.RunsIn, e.Risk = []catalog.Runner{runsIn}, string(a.Risk)
			}
		}
	}
}

// ruleEntries notes which Checks and Runbooks use an entry.
func (s *Snapshot) ruleEntries(b *catalogBuilder) {
	for name, o := range s.Checks {
		src := &o.Typed.Spec.Source
		if src.Type == "" {
			continue
		}
		e := b.get(KindSource, FromCore, string(src.Type))
		e.Checks = append(e.Checks, name)
		if n := src.Node; n != nil {
			e := b.get(KindProbe, FromCore, string(n.Probe))
			e.Checks = append(e.Checks, name)
		}
		if p := src.Plugin; p != nil {
			e := b.get(KindProbe, string(p.Plugin), string(p.Probe))
			e.Checks = append(e.Checks, name)
		}
	}
	for name, o := range s.Runbooks {
		for _, st := range o.Typed.Spec.Steps {
			if st.Action.Type == "" {
				continue
			}
			b.get(KindAction, FromCore, string(st.Action.Type)).addRunbook(name)
			if p := st.Action.Plugin; p != nil {
				b.get(KindAction, string(p.Plugin), string(p.Action)).addRunbook(name)
			}
		}
	}
}

func (e *CatalogEntry) addRunbook(name string) {
	if !slices.Contains(e.Runbooks, name) {
		e.Runbooks = append(e.Runbooks, name)
	}
}

func (s *Snapshot) available(e *CatalogEntry) Available {
	p := s.Policy()
	if p == nil {
		return AvailableNoPlugin
	}
	runs, offered := false, false
	for _, st := range p.Typed.Status.Plugins {
		if string(st.Name) != e.From {
			continue
		}
		runs = true
		if e.Kind == KindProbe {
			offered = offered || slices.Contains(st.Probes, kv1.PluginCall(e.Name))
			continue
		}
		offered = offered || slices.ContainsFunc(st.Actions, func(a kv1.PluginActionStatus) bool { return string(a.Name) == e.Name })
	}
	switch {
	case !runs:
		return AvailableNoPlugin
	case !offered:
		return AvailableNotOffered
	case e.Kind == KindAction && !slices.ContainsFunc(p.Typed.Spec.Plugins, func(x kv1.PluginPolicy) bool {
		return string(x.Name) == e.From && slices.Contains(x.Actions, kv1.PluginCall(e.Name))
	}):
		return AvailableNotAllowed
	}
	return AvailableYes
}

// kuratioVersion is the version of the Kuratio module this program is built
// with.
func kuratioVersion() string {
	const module = "github.com/mnorrsken/kur8io"
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	i := slices.IndexFunc(info.Deps, func(m *debug.Module) bool { return m.Path == module })
	if i < 0 {
		return ""
	}
	return info.Deps[i].Version
}
