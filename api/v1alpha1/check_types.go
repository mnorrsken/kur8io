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

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// SourceType says who runs a check.
// +kubebuilder:validation:Enum=Kubernetes;Node;Endpoints
type SourceType string

const (
	// SourceKubernetes checks read API objects and run in the controller.
	SourceKubernetes SourceType = "Kubernetes"
	// SourceNode checks run in the node agent on the selected nodes.
	SourceNode SourceType = "Node"
	// SourceEndpoints checks run in the controller: it probes each ready
	// endpoint of a Service directly, by its own address, not through the
	// Service's ClusterIP and kube-proxy.
	SourceEndpoints SourceType = "Endpoints"
)

// EndpointProbe is a probe the controller runs against one endpoint.
// +kubebuilder:validation:Enum=DNS
type EndpointProbe string

const (
	// EndpointProbeDNS sends a DNS query for each of dnsNames to the
	// endpoint, and opens a TCP connection to the same port.
	EndpointProbeDNS EndpointProbe = "DNS"
)

// NodeProbe is a typed probe the node agent runs on the host network.
// +kubebuilder:validation:Enum=KubeletHealthz;ContainerRuntime;CNIConfig;SystemdUnit;HTTP;TCP;DNS;Memory;APIServerReadyz;Etcd;ServiceProxy
type NodeProbe string

const (
	ProbeKubeletHealthz   NodeProbe = "KubeletHealthz"
	ProbeContainerRuntime NodeProbe = "ContainerRuntime"
	ProbeCNIConfig        NodeProbe = "CNIConfig"
	ProbeSystemdUnit      NodeProbe = "SystemdUnit"
	ProbeHTTP             NodeProbe = "HTTP"
	ProbeTCP              NodeProbe = "TCP"
	ProbeDNS              NodeProbe = "DNS"
	// ProbeMemory reads the node's available memory and memory pressure.
	ProbeMemory NodeProbe = "Memory"
	// ProbeAPIServerReadyz asks the node's own API server for /readyz,
	// trusting the cluster CA and sending the agent's token.
	ProbeAPIServerReadyz NodeProbe = "APIServerReadyz"
	// ProbeEtcd reads the node's own etcd member's /health and /metrics.
	ProbeEtcd NodeProbe = "Etcd"
	// ProbeServiceProxy connects to the kubernetes Service's ClusterIP from
	// the node, and to the API servers directly.
	ProbeServiceProxy NodeProbe = "ServiceProxy"
)

// CheckSource says what a check observes.
// +kubebuilder:validation:XValidation:rule="self.type == 'Kubernetes' ? has(self.kubernetes) && !has(self.node) && !has(self.endpoints) : self.type == 'Node' ? has(self.node) && !has(self.kubernetes) && !has(self.endpoints) : has(self.endpoints) && !has(self.kubernetes) && !has(self.node)",message="set kubernetes for type Kubernetes, node for type Node and endpoints for type Endpoints, and only that one"
type CheckSource struct {
	// type is Kubernetes (the controller reads API objects), Node (the node
	// agent runs a probe) or Endpoints (the controller probes a Service's
	// endpoints).
	// +required
	Type SourceType `json:"type"`

	// kubernetes selects the API objects to evaluate. Each matching object is
	// evaluated on its own and is the target of any incident.
	// +optional
	Kubernetes *KubernetesSource `json:"kubernetes,omitempty"`

	// node selects the probe the node agent runs. The node is the target of
	// any incident.
	// +optional
	Node *NodeSource `json:"node,omitempty"`

	// endpoints selects the Service whose endpoints the controller probes.
	// Each ready endpoint is probed on its own; its Pod is the target of any
	// incident.
	// +optional
	Endpoints *EndpointsSource `json:"endpoints,omitempty"`
}

// EndpointsSource is a Service whose ready endpoints the controller probes
// one by one, from its own node. The probe result is `result` in CEL:
//
//	address    string  the endpoint probed, host:port
//	pod, node  string  the endpoint's Pod and node, empty if unknown
//	reachable  bool    a TCP connection to the port opened
//	lookups    list    one per dnsNames entry, in order: name, answered
//	                   (any DNS reply came back), rcode (such as NOERROR,
//	                   NXDOMAIN, SERVFAIL; empty without a reply), answers
//	                   (the number of answer records), ok (NOERROR with an
//	                   answer) and error
//	ok         bool    every lookup is ok
//	error      string  the first error, if any
//
// +kubebuilder:validation:XValidation:rule="self.probe != 'DNS' || has(self.dnsNames)",message="dnsNames is required for probe DNS"
type EndpointsSource struct {
	// namespace of the Service.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace"`

	// name of the Service.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// port is the name of the port in the Service's EndpointSlices, such as
	// dns. A UDP port gets the DNS queries over UDP, a TCP port over TCP.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=15
	Port string `json:"port"`

	// probe to run against each endpoint.
	// +required
	Probe EndpointProbe `json:"probe"`

	// dnsNames are the fully qualified names to query (type A), each ending
	// in a dot; "." is the root.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=4
	// +kubebuilder:validation:items:MaxLength=254
	// +kubebuilder:validation:items:Pattern=`^(\.|([a-zA-Z0-9_]([a-zA-Z0-9_-]{0,61}[a-zA-Z0-9_])?\.)+)$`
	DNSNames []string `json:"dnsNames,omitempty"`

	// timeout of each query and of the TCP connection.
	// +optional
	// +kubebuilder:default="2s"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('100ms') && duration(self) <= duration('10s')",message="timeout must be between 100ms and 10s"
	Timeout metav1.Duration `json:"timeout,omitzero"`
}

// KubernetesSource selects API objects. The controller needs read access to
// them; the chart grants it per domain.
type KubernetesSource struct {
	// apiVersion of the objects, such as v1 or apiregistration.k8s.io/v1.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	APIVersion string `json:"apiVersion"`

	// kind of the objects.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Kind string `json:"kind"`

	// namespace limits the objects to one namespace. Empty means all
	// namespaces, or a cluster-scoped kind.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace,omitempty"`

	// labelSelector limits the objects by label.
	// +optional
	LabelSelector *metav1.LabelSelector `json:"labelSelector,omitempty"`

	// nodeName is a CEL expression on object (and now) that names the node
	// an incident belongs to, for runbooks with node-side steps, such as the
	// node of a Lease's holder. Empty uses the Node's own name or a Pod's
	// spec.nodeName; other kinds then have no node. An empty result means no
	// node.
	// +optional
	NodeName CELExpression `json:"nodeName,omitempty"`
}

// NodeSource is a node probe and its parameters. Only the parameters of the
// chosen probe may be set.
// +kubebuilder:validation:XValidation:rule="(self.probe == 'SystemdUnit') == has(self.unit)",message="unit is required for probe SystemdUnit and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="(self.probe == 'HTTP') == has(self.url)",message="url is required for probe HTTP and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="(self.probe == 'TCP') == has(self.address)",message="address is required for probe TCP and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="(self.probe == 'DNS') == has(self.dnsName)",message="dnsName is required for probe DNS and not allowed otherwise"
// +kubebuilder:validation:XValidation:rule="!has(self.dnsServer) || self.probe == 'DNS'",message="dnsServer is only allowed for probe DNS"
type NodeSource struct {
	// probe to run.
	// +required
	Probe NodeProbe `json:"probe"`

	// nodeSelector limits the nodes that run the probe. Empty means every node.
	// +optional
	NodeSelector *metav1.LabelSelector `json:"nodeSelector,omitempty"`

	// unit is the systemd unit for probe SystemdUnit.
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9@._-]{1,250}\.service$`
	Unit string `json:"unit,omitempty"`

	// url for probe HTTP. Only GET is sent.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:XValidation:rule="isURL(self) && url(self).getScheme() in ['http', 'https']",message="url must be an http or https URL"
	URL string `json:"url,omitempty"`

	// address is host:port for probe TCP.
	// +optional
	// +kubebuilder:validation:MinLength=3
	// +kubebuilder:validation:MaxLength=261
	Address string `json:"address,omitempty"`

	// dnsName is the name to resolve for probe DNS.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	DNSName string `json:"dnsName,omitempty"`

	// dnsServer is the server to ask, as host:port. Empty means the node's
	// resolver.
	// +optional
	// +kubebuilder:validation:MinLength=3
	// +kubebuilder:validation:MaxLength=261
	DNSServer string `json:"dnsServer,omitempty"`

	// timeout of one probe run.
	// +optional
	// +kubebuilder:default="5s"
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s') && duration(self) <= duration('60s')",message="timeout must be more than 0s and at most 60s"
	Timeout metav1.Duration `json:"timeout,omitzero"`
}

// EvidenceRule extracts one value into an incident's evidence.
type EvidenceRule struct {
	// name of the evidence entry.
	// +required
	Name RuleName `json:"name"`

	// expression returns the value. It sees the same variables as the
	// check's faultWhen and its result is converted to a string.
	// +required
	Expression CELExpression `json:"expression"`
}

// CheckSpec defines what to observe, from which source, and how often.
type CheckSpec struct {
	// domain this check belongs to. The Policy sets the mode per domain.
	// +required
	Domain Domain `json:"domain"`

	// source of the observation.
	// +required
	Source CheckSource `json:"source"`

	// interval between runs.
	// +optional
	// +kubebuilder:default="30s"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('5s') && duration(self) <= duration('24h')",message="interval must be between 5s and 24h"
	Interval metav1.Duration `json:"interval,omitzero"`

	// for is how long the fault must last before the incident is diagnosed
	// and acted on, like a Prometheus alert's `for`. A fault that clears
	// sooner only records the incident. Kuratio acts on the first run after
	// this time has passed. Zero acts on the first run that sees the fault.
	// +optional
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('0s') && duration(self) <= duration('1h')",message="for must be between 0s and 1h"
	For metav1.Duration `json:"for,omitzero"`

	// faultWhen is true when the fault is present. For a Kubernetes source it
	// sees `object`, the API object. For a Node source it sees `result`, the
	// probe result, and `node`, the Node object.
	// +required
	FaultWhen CELExpression `json:"faultWhen"`

	// evidence copied into the incident when faultWhen is true.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Evidence []EvidenceRule `json:"evidence,omitempty"`
}

// CheckResult is the outcome of the last run.
// +kubebuilder:validation:Enum=Pass;Fault;Error
type CheckResult string

const (
	CheckPass  CheckResult = "Pass"
	CheckFault CheckResult = "Fault"
	CheckError CheckResult = "Error"
)

// CheckStatus defines the observed state of Check.
type CheckStatus struct {
	// observedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// lastRunTime is when the check last ran.
	// +optional
	LastRunTime *metav1.Time `json:"lastRunTime,omitempty"`

	// lastResult is the outcome of the last run, summed over all targets:
	// Fault if any target is faulty.
	// +optional
	LastResult CheckResult `json:"lastResult,omitempty"`

	// conditions: Ready is True when the spec is valid and every CEL
	// expression compiles.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Domain",type=string,JSONPath=`.spec.domain`
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=`.spec.source.type`
// +kubebuilder:printcolumn:name="Interval",type=string,JSONPath=`.spec.interval`
// +kubebuilder:printcolumn:name="Result",type=string,JSONPath=`.status.lastResult`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Check says what to observe, from which source, and how often.
type Check struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Check
	// +required
	Spec CheckSpec `json:"spec"`

	// status defines the observed state of Check
	// +optional
	Status CheckStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// CheckList contains a list of Check
type CheckList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Check `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Check{}, &CheckList{})
		return nil
	})
}
