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

package v1alpha1

// Domain names a group of components that share a mode in the Policy, such as
// "etcd", "cni" or "dns". It is a free string, not an enum, so plugins can add
// domains without an API change.
// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9-]{0,62}$`
type Domain string

// Mode controls what Kuratio may do in a domain.
// observe records incidents only. suggest creates remediations that wait for
// approval. enforce runs low-risk runbooks automatically.
// +kubebuilder:validation:Enum=observe;suggest;enforce
type Mode string

const (
	ModeObserve Mode = "observe"
	ModeSuggest Mode = "suggest"
	ModeEnforce Mode = "enforce"
)

// Risk is the risk level of a runbook. High-risk runbooks need approval in
// every mode, unless the Policy names them in autoApprove.
// +kubebuilder:validation:Enum=low;high
type Risk string

const (
	RiskLow  Risk = "low"
	RiskHigh Risk = "high"
)

// Severity says how bad a fault is. It tells humans what to look at first and
// changes nothing about what Kuratio may do.
// +kubebuilder:validation:Enum=critical;warning;info
type Severity string

const (
	// SeverityCritical: something is down now, or data is at risk.
	SeverityCritical Severity = "critical"
	// SeverityWarning: it works, but with less safety, or will break soon.
	SeverityWarning Severity = "warning"
	// SeverityInfo: good to know, no hurry.
	SeverityInfo Severity = "info"
)

// OrDefault returns s, or warning for objects from before the field existed.
func (s Severity) OrDefault() Severity {
	if s == "" {
		return SeverityWarning
	}
	return s
}

// CELExpression is a CEL expression. The controller compiles it and reports
// compile errors in the owning object's Ready condition.
// +kubebuilder:validation:MinLength=1
// +kubebuilder:validation:MaxLength=2048
type CELExpression string

// PluginName is the name of a plugin: its socket is <name>.sock, in
// /run/kur8io/plugins for a node plugin and /run/kur8io/cluster-plugins for
// a cluster plugin.
// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`
type PluginName string

// PluginCall names a probe or action of a plugin, such as AgentHealth.
// +kubebuilder:validation:Pattern=`^[A-Za-z][A-Za-z0-9]{0,62}$`
type PluginCall string

// PluginParamValue is the value of one parameter of a plugin call.
// +kubebuilder:validation:MaxLength=1024
type PluginParamValue string

// PluginScope says who calls a plugin. Node: the node agent, on its own
// node. Cluster: the controller leader, on the plugin socket of the node it
// runs on (a control-plane node), for a plugin that looks at something
// cluster-wide, such as a storage backend.
// +kubebuilder:validation:Enum=Node;Cluster
type PluginScope string

const (
	// PluginScopeNode plugins are called by the node agent.
	PluginScopeNode PluginScope = "Node"
	// PluginScopeCluster plugins are called by the controller leader.
	PluginScopeCluster PluginScope = "Cluster"
)

// PluginParams are the parameters of a plugin call, as the plugin describes
// them. Keys are parameter names.
// +kubebuilder:validation:MaxProperties=16
type PluginParams map[string]PluginParamValue

// RuleName is the name of a diagnosis or a step, unique within its list.
// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`
type RuleName string

// Target identifies the object an incident or remediation is about.
type Target struct {
	// kind of the target, such as Node, Pod, DaemonSet or APIService.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Kind string `json:"kind"`

	// namespace of the target. Empty for cluster-scoped targets.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace,omitempty"`

	// name of the target.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// Condition types used across kinds.
const (
	// ConditionReady is True when an object's spec is valid and its CEL
	// expressions compile.
	ConditionReady = "Ready"
	// ConditionProgressing on a Remediation explains its phase: True while
	// it moves on, False when it waits or has ended. The reason and message
	// say why.
	ConditionProgressing = "Progressing"
	// ConditionPlugins on a Check with a Plugin source, or a Runbook with
	// plugin steps, is True when a node agent has found the plugin with the
	// probe or action. It does not change Ready: a plugin can start later.
	ConditionPlugins = "Plugins"
	// ConditionAnswering on a Check that the controller runs is False while
	// its runs cannot say whether there is a fault: the reason is NoAnswer,
	// or PluginDown when the plugin itself cannot be reached. The message has
	// the error. A Check that the node agents run has it only while no agent
	// finds its plugin; what fails on one node is in the probe AgentChecks.
	ConditionAnswering = "Answering"
	// ConditionNodeAgent on the Policy is True when Kuratio is installed with
	// the node agent, False when it is turned off. It says nothing about the
	// agent's health on a node. A Kuratio before v0.6.0 does not set it.
	ConditionNodeAgent = "NodeAgent"
)

// PauseAnnotation on a Node, a Namespace or the Policy stops all actions on
// that scope when set to "true".
const PauseAnnotation = "kur8io.nlforge.se/pause"

// MaxSizeAnnotation on a PersistentVolumeClaim is the size ExpandPVC may
// grow it to, such as "100Gi", in place of the Policy's
// spec.volumeExpansion.maxSize. On a claim that GitOps or an owner
// manages, it is also the consent to grow it.
const MaxSizeAnnotation = "kur8io.nlforge.se/max-size"

// ExpandAnnotation set to "false" on a PersistentVolumeClaim stops ExpandPVC
// from growing it.
const ExpandAnnotation = "kur8io.nlforge.se/expand"
