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
// every mode.
// +kubebuilder:validation:Enum=low;high
type Risk string

const (
	RiskLow  Risk = "low"
	RiskHigh Risk = "high"
)

// CELExpression is a CEL expression. The controller compiles it and reports
// compile errors in the owning object's Ready condition.
// +kubebuilder:validation:MinLength=1
// +kubebuilder:validation:MaxLength=2048
type CELExpression string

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
)

// PauseAnnotation on a Node, a Namespace or the Policy stops all actions on
// that scope when set to "true".
const PauseAnnotation = "kur8io.nlforge.se/pause"
