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
// +kubebuilder:validation:Enum=Kubernetes;Node;Endpoints;Admission;Plugin;NetworkPolicy;Webhooks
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
	// SourceAdmission checks run in the controller: it creates small
	// objects with dry run in its own namespace, so the admission webhooks
	// see them and nothing is stored.
	SourceAdmission SourceType = "Admission"
	// SourcePlugin checks call a probe of a plugin: the node agent on the
	// selected nodes, on its own node, or the controller for a plugin with
	// scope Cluster.
	SourcePlugin SourceType = "Plugin"
	// SourceNetworkPolicy checks run in the controller: it reads the
	// NetworkPolicies and works out whether they let through traffic that
	// the cluster needs.
	SourceNetworkPolicy SourceType = "NetworkPolicy"
	// SourceWebhooks checks run in the controller: it connects to the
	// Service of every webhook the API server calls.
	SourceWebhooks SourceType = "Webhooks"
)

// NetworkFlow is traffic that the cluster needs.
// +kubebuilder:validation:Enum=DNS;API;DNSServer
type NetworkFlow string

const (
	// FlowDNS is from the pods in the infrastructure namespaces to the
	// cluster's DNS server.
	FlowDNS NetworkFlow = "DNS"
	// FlowAPI is from those pods, if they have a token of their own
	// ServiceAccount, to the API servers.
	FlowAPI NetworkFlow = "API"
	// FlowDNSServer is from every pod in the cluster into the DNS server.
	FlowDNSServer NetworkFlow = "DNSServer"
)

// AdmissionKind is a kind an Admission source creates with dry run.
// +kubebuilder:validation:Enum=Pod;ConfigMap
type AdmissionKind string

const (
	AdmissionPod       AdmissionKind = "Pod"
	AdmissionConfigMap AdmissionKind = "ConfigMap"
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
// +kubebuilder:validation:Enum=KubeletHealthz;ContainerRuntime;CNIConfig;SystemdUnit;HTTP;TCP;DNS;Memory;APIServerReadyz;Etcd;ServiceProxy;Certificates;APIServerFlowControl;HostLocalIPAM;VolumeMounts;VolumeStats;NodeFilesystems;ContainerLogs;KernelLimits;TimeSync;CPUThrottling;NodeNetwork;StaleConntrack;APIServerStorage;AgentChecks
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
	// ProbeCertificates reads the expiry of the node's certificates: the
	// control plane's, etcd's and the kubelet's.
	ProbeCertificates NodeProbe = "Certificates"
	// ProbeAPIServerFlowControl reads the node's own API server's /metrics:
	// the requests API Priority and Fairness rejected since the last run.
	ProbeAPIServerFlowControl NodeProbe = "APIServerFlowControl"
	// ProbeHostLocalIPAM reads the IP allocations of the host-local IPAM
	// plugin (Flannel, kindnet, bridge) on the node: how full each range
	// is, and which allocations belong to no pod sandbox.
	ProbeHostLocalIPAM NodeProbe = "HostLocalIPAM"
	// ProbeVolumeMounts reads the node's mount table: the kubelet's volume
	// mounts whose filesystem failed (now read-only under a read-write
	// mount, or ext4 with errors counted since its last fsck).
	ProbeVolumeMounts NodeProbe = "VolumeMounts"
	// ProbeVolumeStats asks the node's kubelet how full the node's
	// PersistentVolumeClaims are, and names each claim as a target of its
	// own.
	ProbeVolumeStats NodeProbe = "VolumeStats"
	// ProbeNodeFilesystems asks the node's kubelet how full its own
	// filesystem and the images' are, and reads how large the systemd
	// journal is.
	ProbeNodeFilesystems NodeProbe = "NodeFilesystems"
	// ProbeContainerLogs reads how large the log files of the node's pods
	// are, and names each pod as a target of its own.
	ProbeContainerLogs NodeProbe = "ContainerLogs"
	// ProbeKernelLimits reads how much of the node's connection tracking
	// table, open files, processes and inotify instances is used.
	ProbeKernelLimits NodeProbe = "KernelLimits"
	// ProbeTimeSync finds the node's time synchronization service, and
	// compares the node's clock with those of the API servers on other
	// nodes.
	ProbeTimeSync NodeProbe = "TimeSync"
	// ProbeCPUThrottling reads how often the containers of the
	// infrastructure namespaces on the node had to wait because of their
	// CPU limit, and names each of their pods as a target of its own.
	ProbeCPUThrottling NodeProbe = "CPUThrottling"
	// ProbeNodeNetwork sends packets, small and as large as the link
	// allows, to the agents of the other nodes over the nodes' own network.
	ProbeNodeNetwork NodeProbe = "NodeNetwork"
	// ProbeStaleConntrack looks in the node's connection tracking table for
	// UDP entries that still send a Service's packets to a pod that is gone.
	ProbeStaleConntrack NodeProbe = "StaleConntrack"
	// ProbeAPIServerStorage reads the node's own API server's /metrics: how
	// large the stored objects of each resource are.
	ProbeAPIServerStorage NodeProbe = "APIServerStorage"
	// ProbeAgentChecks asks the agent itself which of its checks have no
	// answer on the node, and since when.
	ProbeAgentChecks NodeProbe = "AgentChecks"
)

// CheckSource says what a check observes.
// +kubebuilder:validation:XValidation:rule="[has(self.kubernetes), has(self.node), has(self.endpoints), has(self.admission), has(self.plugin), has(self.networkPolicy), has(self.webhooks)].filter(x, x).size() == 1 && (self.type == 'Kubernetes' ? has(self.kubernetes) : self.type == 'Node' ? has(self.node) : self.type == 'Endpoints' ? has(self.endpoints) : self.type == 'Admission' ? has(self.admission) : self.type == 'NetworkPolicy' ? has(self.networkPolicy) : self.type == 'Webhooks' ? has(self.webhooks) : has(self.plugin))",message="set kubernetes for type Kubernetes, node for type Node, endpoints for type Endpoints, admission for type Admission, networkPolicy for type NetworkPolicy, webhooks for type Webhooks and plugin for type Plugin, and only that one"
type CheckSource struct {
	// type is Kubernetes (the controller reads API objects), Node (the node
	// agent runs a probe), Endpoints (the controller probes a Service's
	// endpoints), Admission (the controller sends dry-run creates through
	// the admission webhooks), NetworkPolicy (the controller evaluates the
	// NetworkPolicies), Webhooks (the controller connects to the webhooks'
	// Services) or Plugin (the node agent calls a plugin's probe).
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

	// admission selects the kinds the controller creates with dry run. Each
	// webhook call that fails is a target of its own: the webhook's Service,
	// or its configuration when it is called by URL.
	// +optional
	Admission *AdmissionSource `json:"admission,omitempty"`

	// networkPolicy selects the traffic that the NetworkPolicies must let
	// through. A policy that does not is the target of any incident.
	// +optional
	NetworkPolicy *NetworkPolicySource `json:"networkPolicy,omitempty"`

	// webhooks has the controller connect to the Service of every admission
	// webhook and every conversion webhook of a CustomResourceDefinition.
	// The Service is the target of any incident, or the configuration that
	// names it when the Service does not exist.
	// +optional
	Webhooks *WebhooksSource `json:"webhooks,omitempty"`

	// plugin selects the plugin probe to call. With scope Node the node
	// agent calls it and the node is the target of any incident; with scope
	// Cluster the controller calls it and the probe names the targets.
	// +optional
	Plugin *PluginSource `json:"plugin,omitempty"`
}

// PluginSource is a probe of a plugin, called over the plugin's Unix socket.
// The plugin must be listed in the Policy's spec.plugins, or the run is an
// error. The result is `result` in CEL, shaped like a node probe's: ok,
// error and latencyMs, plus the fields the probe returns. A plugin that is
// missing, crashes or times out gives an error, which neither opens nor
// closes an incident.
//
// With scope Node, the node agent on each selected node calls the plugin on
// its own node, and the node is the target. With scope Cluster, the
// controller leader calls it on the node it runs on. Such a probe may return
// `targets`, a list of maps with kind, namespace (optional), name and node
// (optional): each item is judged on its own, as `result` together with ok,
// error and latencyMs, and is the target of any incident, on its node if it
// has one. Targets the probe no longer lists are resolved. Without
// `targets` the whole result is judged once, with the target kind Plugin
// and the plugin's name.
// +kubebuilder:validation:XValidation:rule="!has(self.scope) || self.scope == 'Node' || !has(self.nodeSelector)",message="nodeSelector is for scope Node only"
type PluginSource struct {
	// plugin to call.
	// +required
	Plugin PluginName `json:"plugin"`
	// probe of the plugin to run.
	// +required
	Probe PluginCall `json:"probe"`
	// scope is Node (the node agent calls the plugin) or Cluster (the
	// controller does).
	// +optional
	// +kubebuilder:default=Node
	Scope PluginScope `json:"scope,omitempty"`
	// params for the probe, as the plugin describes them.
	// +optional
	Params PluginParams `json:"params,omitempty"`
	// nodeSelector limits the nodes that run the probe. Empty means every node.
	// +optional
	NodeSelector *metav1.LabelSelector `json:"nodeSelector,omitempty"`
	// timeout of one call.
	// +optional
	// +kubebuilder:default="10s"
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s') && duration(self) <= duration('60s')",message="timeout must be more than 0s and at most 60s"
	Timeout metav1.Duration `json:"timeout,omitzero"`
}

// AdmissionSource makes the controller create one small object of each kind,
// with dry run, in its own namespace, on every run. The API server sends
// them through the admission webhooks as it would a real create, and stores
// nothing. A webhook that cannot be called (no endpoints, a timeout, a TLS
// error) fails the create when its failurePolicy is Fail: such a webhook
// blocks every create it matches, in every namespace it matches. Webhooks
// whose namespaceSelector leaves out the controller's namespace are not
// seen. A webhook that answers, even with a denial, works.
//
// The result of each failed call is `result` in CEL:
//
//	kind               string  the kind that was created, such as Pod
//	webhook            string  the webhook's name
//	configuration      string  its configuration's name, empty if not found
//	configurationKind  string  ValidatingWebhookConfiguration or
//	                           MutatingWebhookConfiguration
//	service            string  namespace/name of its Service, empty when it
//	                           is called by URL
//	ok                 bool    false
//	error              string  the API server's error
type AdmissionSource struct {
	// kinds to create.
	// +required
	// +listType=set
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=2
	Kinds []AdmissionKind `json:"kinds"`
}

// NetworkPolicySource is traffic that the cluster needs. The controller reads
// the NetworkPolicies and works out whether they allow it; it sends no
// packets. When several policies together block a pod, the target is the one
// that selects all pods of its namespace, or else the first by name. Pods that
// a policy selects by label and allows no outgoing traffic at all are left out:
// that is on purpose. Nothing is reported where Cilium's or Calico's own
// policies, or cluster-wide ones, could allow the traffic after all.
//
// Each policy to blame is `result` in CEL:
//
//	flow      string  DNS, API or DNSServer
//	policies  list    the names of all policies that limit the pods
//	pods      list    namespace/name of the blocked pods, 10 at most
//	podCount  int     how many there are
type NetworkPolicySource struct {
	// flow to look at.
	// +required
	Flow NetworkFlow `json:"flow"`
}

// WebhooksSource is every webhook that the API server calls through a
// Service: those of the ValidatingWebhookConfigurations and
// MutatingWebhookConfigurations, and the conversion webhooks of the
// CustomResourceDefinitions. The controller opens a TLS connection to the
// Service, as the API server does, and checks its certificate against the
// webhook's caBundle. It sends no request. Webhooks called by URL are left out.
//
// Each Service, or configuration whose Service is gone, is `result` in CEL:
//
//	service         string  namespace/name
//	configurations  list    what names it, as kind/name; when it does not
//	                        work, only those it does not work for
//	webhooks        list    the names of these webhooks, 10 at most
//	failClosed      bool    a request fails when one of these webhooks does:
//	                        failurePolicy Fail, or a conversion
//	stage           string  what is wrong: service (it or its port does not
//	                        exist), endpoints (none is ready), connect, tls
//	                        (no TLS answer) or certificate; empty when ok
//	ok              bool    the webhook answers with a certificate that its
//	                        caBundle trusts, or has no caBundle
//	error           string  what went wrong
type WebhooksSource struct {
	// timeout of the connection to one Service.
	// +optional
	// +kubebuilder:default="10s"
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1s') && duration(self) <= duration('30s')",message="timeout must be between 1s and 30s"
	Timeout metav1.Duration `json:"timeout,omitzero"`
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

// RelatedObjects selects objects a check compares its own with. The
// controller needs read access to them, like to the check's own.
// +kubebuilder:validation:XValidation:rule="!has(self.infraNamespaces) || !self.infraNamespaces || !has(self.namespace)",message="infraNamespaces and namespace exclude each other"
type RelatedObjects struct {
	// name the expressions use: related.<name>.
	// +required
	// +kubebuilder:validation:MaxLength=31
	// +kubebuilder:validation:Pattern=`^[a-z][a-zA-Z0-9]*$`
	Name string `json:"name"`

	// apiVersion of the objects.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	APIVersion string `json:"apiVersion"`

	// kind of the objects.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Kind string `json:"kind"`

	// namespace limits the objects to one namespace.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace,omitempty"`

	// infraNamespaces limits the objects to the infrastructure namespaces.
	// +optional
	InfraNamespaces bool `json:"infraNamespaces,omitempty"`

	// labelSelector limits the objects by label.
	// +optional
	LabelSelector *metav1.LabelSelector `json:"labelSelector,omitempty"`
}

// KubernetesSource selects API objects. The controller needs read access to
// them; the chart grants it per domain.
// +kubebuilder:validation:XValidation:rule="!has(self.involvedObject) || !self.involvedObject || (self.apiVersion == 'v1' && self.kind == 'Event' && !has(self.aggregate))",message="involvedObject needs apiVersion v1, kind Event and no aggregate"
// +kubebuilder:validation:XValidation:rule="!has(self.getInvolvedObject) || !self.getInvolvedObject || (has(self.involvedObject) && self.involvedObject)",message="getInvolvedObject needs involvedObject"
// +kubebuilder:validation:XValidation:rule="!has(self.infraNamespaces) || !self.infraNamespaces || !has(self.namespace)",message="infraNamespaces and namespace exclude each other"
// +kubebuilder:validation:XValidation:rule="!has(self.related) || !has(self.aggregate)",message="related and aggregate exclude each other"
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

	// infraNamespaces limits the objects to the infrastructure namespaces:
	// kube-system, Kuratio's own and the Policy's spec.infraNamespaces.
	// +optional
	InfraNamespaces bool `json:"infraNamespaces,omitempty"`

	// optional says that the kind belongs to an add-on, such as MetalLB, that
	// need not be installed. Without it the check passes, instead of being
	// reported as invalid.
	// +optional
	Optional bool `json:"optional,omitempty"`

	// related are objects of other kinds that faultWhen, nodeName and the
	// evidence compare the object with. They see them as related.<name>, a
	// list. A kind the API server does not serve has no entry: test it with
	// 'name' in related. When a list has more objects than a check reads,
	// the run is an error, since what is missing cannot be told.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=4
	Related []RelatedObjects `json:"related,omitempty"`

	// labelSelector limits the objects by label.
	// +optional
	LabelSelector *metav1.LabelSelector `json:"labelSelector,omitempty"`

	// nodeName is a CEL expression on object (and now) that names the node
	// an incident belongs to, for runbooks with node-side steps, such as the
	// node of a Lease's holder. Empty uses the Node's own name or a Pod's
	// spec.nodeName; other kinds then have no node. An empty result means no
	// node. With aggregate it sees objects instead of object.
	// +optional
	NodeName CELExpression `json:"nodeName,omitempty"`

	// fieldSelector limits the objects by field, such as status.phase=Pending
	// for Pods. Only the fields the API server supports for the kind work.
	// +optional
	// +kubebuilder:validation:MaxLength=1024
	FieldSelector string `json:"fieldSelector,omitempty"`

	// aggregate evaluates faultWhen and the evidence once per run over every
	// matching object, which they see as the list `objects`, instead of once
	// per object. The incident's target is the object aggregate names: a
	// fault that shows in many objects, such as Pods the scheduler never
	// looked at, gets one incident instead of one per object.
	// +optional
	Aggregate *AggregateTarget `json:"aggregate,omitempty"`
	// involvedObject makes an Event's involvedObject the incident's target,
	// instead of the Event: every Event about one object, such as a Pod,
	// counts toward one incident, a fault when any of them is. Its node is
	// a Pod's node, or the node in source.host. Only for kind Event in v1.
	// +optional
	InvolvedObject bool `json:"involvedObject,omitempty"`
	// getInvolvedObject has the controller read the live object each Event
	// is about, which faultWhen, the evidence and nodeName see as
	// `involved`: an empty map when it is gone or is another object of the
	// same name (another UID). For a fault the Event does not show alone,
	// such as "the Pod is a CSI driver's and is still not ready", without
	// listing every Pod. At most MaxInvolvedObjects objects per run, those
	// of the most recent Events first; more makes the run partial, so
	// incidents of the others stay as they are. Needs involvedObject, and
	// read access to the objects' kinds.
	// +optional
	GetInvolvedObject bool `json:"getInvolvedObject,omitempty"`
}

// MaxInvolvedObjects is how many objects a getInvolvedObject check reads in
// one run.
const MaxInvolvedObjects = 100

// AggregateTarget is the target of an aggregating check's incident.
type AggregateTarget struct {
	// apiVersion of the target, such as coordination.k8s.io/v1.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	APIVersion string `json:"apiVersion"`

	Target `json:",inline"`

	// where keeps an object out of `objects` unless it is true for it. It
	// is a CEL expression that sees the object as `object`, and `now`,
	// `nodeNames`, `cordonedNodes` and `infraNamespaces`. It is evaluated
	// once per object, so the engine's limits hold for each object: put
	// here what is tested on each object, or a list with thousands of them
	// takes faultWhen past its limits.
	// +optional
	Where CELExpression `json:"where,omitempty"`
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

// VariableName is the name of a variable of a Check, a CEL identifier.
// +kubebuilder:validation:Pattern=`^[a-zA-Z][a-zA-Z0-9]*$`
// +kubebuilder:validation:MaxLength=63
type VariableName string

// CheckVariable gives a name to a value that the check's expressions share.
type CheckVariable struct {
	// name of the variable: another expression reads it as variables.<name>.
	// +required
	Name VariableName `json:"name"`

	// expression returns the value, of any type. It sees what the check's
	// faultWhen sees, and the variables before it in the list.
	// +required
	Expression CELExpression `json:"expression"`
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
	// description says in plain words what is wrong when this check finds its
	// fault, and what that means. It is shown to humans on the pages and in the
	// notices; Kuratio never uses it to decide anything.
	// +optional
	// +kubebuilder:validation:MaxLength=500
	Description string `json:"description,omitempty"`

	// domain this check belongs to. The Policy sets the mode per domain.
	// +required
	Domain Domain `json:"domain"`

	// severity says how bad the fault is: critical when something is down or
	// data is at risk, warning when it works with less safety or will break
	// soon, info when there is no hurry. It is copied to the incident and its
	// notices, and changes nothing about what Kuratio may do.
	// +optional
	// +kubebuilder:default=warning
	Severity Severity `json:"severity,omitempty"`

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

	// variables are values that faultWhen, nodeName and evidence share, read
	// as variables.<name>. One is worked out when an expression first reads
	// it, and once per target and run. An error in it is an error in the
	// expression that reads it.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	Variables []CheckVariable `json:"variables,omitempty"`

	// faultWhen is true when the fault is present. For a Kubernetes source it
	// sees `object`, the API object, `now`, `nodeNames`, the names of the
	// Nodes that exist, `cordonedNodes`, those marked unschedulable, and
	// `infraNamespaces`, the infrastructure namespaces, and `related`, the
	// source's related objects; with aggregate, `objects`,
	// all of them, and `now`. For a Node source it sees `result`, the probe
	// result, `node`, the Node object, and `maintenanceNodes`, the names of
	// the nodes in maintenance (Policy status.maintenance); a Plugin source
	// the same. For an Endpoints, Admission, NetworkPolicy
	// or Webhooks source it sees `result`.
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

	// lastRunTime is when the check last ran. Empty for a check that the node
	// agents run: see the NodeCheckReport of each node.
	// +optional
	LastRunTime *metav1.Time `json:"lastRunTime,omitempty"`

	// lastResult is the outcome of the last run, summed over all targets:
	// Fault if any target is faulty. For a check that the node agents run it
	// is summed over the nodes, a minute or two late, and empty while no node
	// has reported a result in the last 15 minutes.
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
// +kubebuilder:printcolumn:name="Severity",type=string,JSONPath=`.spec.severity`
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=`.spec.source.type`
// +kubebuilder:printcolumn:name="Interval",type=string,JSONPath=`.spec.interval`
// +kubebuilder:printcolumn:name="Result",type=string,JSONPath=`.status.lastResult`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// KuratioCheck says what to observe, from which source, and how often.
type KuratioCheck struct {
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

// KuratioCheckList contains a list of KuratioCheck
type KuratioCheckList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []KuratioCheck `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &KuratioCheck{}, &KuratioCheckList{})
		return nil
	})
}
