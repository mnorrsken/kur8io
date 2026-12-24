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

// Package catalog lists what Checks and Runbooks can be built from: the
// sources, the probes and the actions of Kuratio itself and of the plugins that
// ship with it, with their parameters, results and limits. The pages in
// docs/reference are made from it, and another program can show it, such as
// Kuratio UI.
//
// It is data only and reads nothing. It describes the Kuratio version this
// package comes from. A cluster that runs another version may have more or
// less. Which plugins a cluster runs is in its Policy's status.plugins.
package catalog

import (
	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Runner is the part of Kuratio that runs a check or an action.
type Runner string

const (
	// Controller runs once in the cluster, on a control-plane node.
	Controller Runner = "Controller"
	// Agent runs on every node, and looks at or acts on its own node.
	Agent Runner = "Agent"
)

// Catalog is everything a Check or a Runbook can be built from.
type Catalog struct {
	Sources     []Source     `json:"sources"`
	Probes      []Probe      `json:"probes"`
	Actions     []Action     `json:"actions"`
	Expressions []Expression `json:"expressions"`
	Plugins     []Plugin     `json:"plugins"`
}

// Param is a field that a Check or a Runbook sets.
type Param struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Required    bool   `json:"required,omitempty"`
	// Default is what the API server fills in, or empty.
	Default string `json:"default,omitempty"`
}

// Field is a value that an expression can read.
type Field struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description"`
}

// Source is a type of Check source.
type Source struct {
	Type        kur8iov1alpha1.SourceType `json:"type"`
	RunsIn      []Runner                  `json:"runsIn"`
	Description string                    `json:"description"`
	// Target is what an incident of such a check is about.
	Target string `json:"target"`
	// Field is the part of spec.source that holds the parameters.
	Field  string  `json:"field"`
	Params []Param `json:"params,omitempty"`
	// Results are the fields of the variable result. Those of Node and Plugin
	// sources are on each probe.
	Results []Field `json:"results,omitempty"`
	// Example is the YAML of a Check's source and faultWhen.
	Example string `json:"example"`
}

// Probe is something a Check of source Node or Plugin can ask for.
type Probe struct {
	Name        string `json:"name"`
	RunsIn      Runner `json:"runsIn"`
	Description string `json:"description"`
	// OK says when result.ok is true.
	OK string `json:"ok"`
	// Targets is the kind of the objects the probe names. Each one is judged
	// on its own, as result, and gets its own incident. Empty means that the
	// node is the target.
	Targets string  `json:"targets,omitempty"`
	Params  []Param `json:"params,omitempty"`
	// Results are the fields of result besides ok, error and latencyMs.
	Results []Field `json:"results,omitempty"`
	// Notes are things to know when writing a Check with it.
	Notes []string `json:"notes,omitempty"`
	// Example is the YAML of a Check's source and faultWhen.
	Example string `json:"example"`
}

// Action is something a step of a Runbook can do.
type Action struct {
	Name        string `json:"name"`
	RunsIn      Runner `json:"runsIn"`
	Description string `json:"description"`
	// Target is what the incident must be about, or what the action works on.
	Target string `json:"target"`
	// Risk is the least risk a runbook with this action can have.
	Risk kur8iov1alpha1.Risk `json:"risk"`
	// Offline is true when a runbook with this action may have offline: true.
	Offline bool    `json:"offline,omitempty"`
	Params  []Param `json:"params,omitempty"`
	// Limits are what the action refuses or leaves alone.
	Limits []string `json:"limits,omitempty"`
	// Example is the YAML of a step's action.
	Example string `json:"example"`
}

// Expression is a place where an object holds a CEL expression.
type Expression struct {
	// Where the expression is, such as "Runbook spec.diagnosis.when".
	Where string `json:"where"`
	// Sources are the Check sources it is about; empty for a Runbook.
	Sources   []kur8iov1alpha1.SourceType `json:"sources,omitempty"`
	Variables []Field                     `json:"variables"`
}

// Plugin is a plugin that ships with Kuratio.
type Plugin struct {
	Name        string                     `json:"name"`
	Description string                     `json:"description"`
	Scope       kur8iov1alpha1.PluginScope `json:"scope"`
	Probes      []Probe                    `json:"probes"`
	Actions     []Action                   `json:"actions,omitempty"`
}

// CommonResults are the fields that every probe's result has.
func CommonResults() []Field {
	return []Field{
		{"ok", "bool", "the probe's own idea of healthy"},
		{"error", "string", "why not; empty when ok"},
		{"latencyMs", "int", "how long the probe took"},
	}
}

// TargetResults are the fields that a result about a target of a probe has
// besides the probe's own.
func TargetResults() []Field {
	return []Field{
		{"kind", "string", "the target's kind"},
		{"namespace", "string", "its namespace, empty without one"},
		{"name", "string", "its name"},
	}
}

// All returns the whole catalog. The caller owns the result.
func All() Catalog {
	return Catalog{Sources: sources(), Probes: nodeProbes(), Actions: actions(), Expressions: expressions(),
		Plugins: plugins()}
}
