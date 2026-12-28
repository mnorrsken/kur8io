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
	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	tString     = "string"
	tBool       = "bool"
	tInt        = "int"
	tDouble     = "double"
	tStrings    = "list of strings"
	tList       = "list of maps"
	tMap        = "map"
	tDuration   = "duration"
	tSelector   = "label selector"
	tExpression = "expression"
)

func sources() []Source {
	return []Source{
		{
			Type: kur8iov1alpha1.SourceKubernetes, RunsIn: []Runner{Controller}, Field: "kubernetes",
			Description: "Reads API objects of one kind, Events too. Most checks need nothing else.",
			Target: "The object. With aggregate one object that you name, with involvedObject the one the Event " +
				"is about.",
			Params: []Param{
				{Name: "apiVersion", Type: tString, Required: true, Description: "of the objects, such as v1 or apps/v1"},
				{Name: "kind", Type: tString, Required: true, Description: "of the objects"},
				{Name: "namespace", Type: tString, Description: "only this namespace; without it all of them"},
				{Name: "infraNamespaces", Type: tBool, Description: "only the infrastructure namespaces: kube-system, " +
					"Kuratio's own and the Policy's infraNamespaces"},
				{Name: "labelSelector", Type: tSelector, Description: "only objects with these labels"},
				{Name: "fieldSelector", Type: tString, Description: "only objects with these fields, such as " +
					"status.phase=Pending; only fields that the API server supports for the kind"},
				{Name: "optional", Type: tBool, Description: "the kind belongs to an add-on: without it the check " +
					"passes instead of being invalid"},
				{Name: "nodeName", Type: tExpression, Description: "names the node the incident belongs to, for runbooks " +
					"that act on a node; a Node and a Pod need none"},
				{Name: "related", Type: tList, Description: "up to 4 other kinds to compare with, each with name, " +
					"apiVersion, kind, and as you need namespace, infraNamespaces and labelSelector; expressions see " +
					"them as related.<name>"},
				{Name: "aggregate", Type: tMap, Description: "judge all objects together, as objects, and make one " +
					"incident about the object named here with apiVersion, kind, name and namespace; where, an " +
					"expression on object, picks which objects count"},
				{Name: "involvedObject", Type: tBool, Description: "for kind Event: the incident is about the object " +
					"that the Event is about"},
				{Name: "getInvolvedObject", Type: tBool, Description: "with involvedObject: also read that object, as " +
					"involved; at most 100 of them in one run"},
			},
			Example: `source:
  type: Kubernetes
  kubernetes:
    apiVersion: apps/v1
    kind: DaemonSet
    infraNamespaces: true
faultWhen: >-
  has(object.status.numberUnavailable) && object.status.numberUnavailable > 0
`,
		},
		{
			Type: kur8iov1alpha1.SourceNode, RunsIn: []Runner{Agent}, Field: "node",
			Description: "Runs one of the node probes, on every node or on those you select.",
			Target:      "The node, unless the probe names objects on it.",
			Params: []Param{
				{Name: "probe", Type: tString, Required: true, Description: "one of the node probes"},
				{Name: "nodeSelector", Type: tSelector, Description: "only nodes with these labels"},
				{Name: "timeout", Type: tDuration, Default: "5s", Description: "of one run, at most 60s"},
			},
			Example: `source:
  type: Node
  node:
    probe: KubeletHealthz
faultWhen: "!result.ok"
`,
		},
		{
			Type: kur8iov1alpha1.SourceEndpoints, RunsIn: []Runner{Controller}, Field: "endpoints",
			Description: "Asks each ready pod of a Service directly, past the Service's address and kube-proxy. " +
				"DNS is the only question so far.",
			Target: "The pod.",
			Params: []Param{
				{Name: "namespace", Type: tString, Required: true, Description: "of the Service"},
				{Name: "name", Type: tString, Required: true, Description: "of the Service"},
				{Name: "port", Type: tString, Required: true, Description: "name of the port in the EndpointSlices, such as dns"},
				{Name: "probe", Type: tString, Required: true, Description: "DNS"},
				{Name: "dnsNames", Type: tStrings, Description: "1 to 4 full names to look up, each with a dot at the " +
					"end; required for DNS"},
				{Name: "timeout", Type: tDuration, Default: "2s", Description: "of each question and connection, 100ms to 10s"},
			},
			Results: []Field{
				{"address", tString, "the pod's address, host:port"},
				{"pod", tString, "its name, empty if unknown"},
				{"node", tString, "its node, empty if unknown"},
				{"reachable", tBool, "a TCP connection to the port opened"},
				{"lookups", tList, "one for each of dnsNames: name, answered (any reply came), rcode (such as NOERROR), " +
					"answers (how many), ok, error"},
				{"ok", tBool, "every name was found"},
				{"error", tString, "the first error"},
			},
			Example: `source:
  type: Endpoints
  endpoints:
    namespace: kube-system
    name: kube-dns
    port: dns
    probe: DNS
    dnsNames: [kubernetes.default.svc.cluster.local.]
faultWhen: "!result.ok"
`,
		},
		{
			Type: kur8iov1alpha1.SourceAdmission, RunsIn: []Runner{Controller}, Field: "admission",
			Description: "Creates small objects as a dry run in Kuratio's own namespace, to find webhooks that " +
				"cannot be called and so block creates. Nothing is stored.",
			Target: "The webhook's Service, or its configuration when it is called by URL.",
			Params: []Param{
				{Name: "kinds", Type: tStrings, Required: true, Description: "what to create: Pod, ConfigMap or both"},
			},
			Results: []Field{
				{"kind", tString, "what was created"},
				{"webhook", tString, "the webhook's name"},
				{"configuration", tString, "its configuration, empty if not found"},
				{"configurationKind", tString, "ValidatingWebhookConfiguration or MutatingWebhookConfiguration"},
				{"service", tString, "namespace/name of its Service, empty when it is called by URL"},
				{"ok", tBool, "always false: only calls that failed are judged"},
				{"error", tString, "the API server's error"},
			},
			Example: `source:
  type: Admission
  admission:
    kinds: [Pod]
faultWhen: "!result.ok"
`,
		},
		{
			Type: kur8iov1alpha1.SourceNetworkPolicy, RunsIn: []Runner{Controller}, Field: "networkPolicy",
			Description: "Reads the NetworkPolicies and works out whether they block traffic that the cluster needs. " +
				"It sends no packets.",
			Target: "The policy that blocks.",
			Params: []Param{
				{Name: "flow", Type: tString, Required: true, Description: "DNS (infrastructure pods to the DNS server), " +
					"API (infrastructure pods with a token to the API servers) or DNSServer (every pod into the DNS server)"},
			},
			Results: []Field{
				{"flow", tString, "the flow of the check"},
				{"policies", tStrings, "all policies that limit these pods"},
				{"pods", tStrings, "the blocked pods, 10 at most"},
				{"podCount", tInt, "how many there are"},
			},
			Example: `source:
  type: NetworkPolicy
  networkPolicy:
    flow: DNS
faultWhen: result.podCount > 0
`,
		},
		{
			Type: kur8iov1alpha1.SourceWebhooks, RunsIn: []Runner{Controller}, Field: "webhooks",
			Description: "Connects to the Service of every admission webhook and conversion webhook, and checks the " +
				"certificate. It sends no request.",
			Target: "The Service, or the configuration that names it when it does not exist.",
			Params: []Param{
				{Name: "timeout", Type: tDuration, Default: "10s", Description: "of the connection to one Service, 1s to 30s"},
			},
			Results: []Field{
				{"service", tString, "namespace/name"},
				{"configurations", tStrings, "what names it, as kind/name"},
				{"webhooks", tStrings, "the names of these webhooks, 10 at most"},
				{"failClosed", tBool, "requests fail when one of them does"},
				{"stage", tString, "what is wrong: service, endpoints, connect, tls or certificate; empty when ok"},
				{"ok", tBool, "it answers with a certificate that fits"},
				{"error", tString, "what went wrong"},
			},
			Example: `source:
  type: Webhooks
  webhooks: {}
faultWhen: "!result.ok && result.failClosed"
`,
		},
		{
			Type: kur8iov1alpha1.SourcePlugin, RunsIn: []Runner{Agent, Controller}, Field: "plugin",
			Description: "Asks a plugin. The Policy must list the plugin in spec.plugins.",
			Target:      "What the probe names. Without that the node, or with scope Cluster the plugin.",
			Params: []Param{
				{Name: "plugin", Type: tString, Required: true, Description: "the plugin's name"},
				{Name: "probe", Type: tString, Required: true, Description: "one of its probes"},
				{Name: "scope", Type: tString, Default: "Node", Description: "Node (the agent on each node asks) or " +
					"Cluster (the controller asks); it must be the scope that the plugin runs with"},
				{Name: "params", Type: tMap, Description: "the probe's own parameters, all text"},
				{Name: "nodeSelector", Type: tSelector, Description: "only nodes with these labels; for scope Node"},
				{Name: "timeout", Type: tDuration, Default: "10s", Description: "of one call, at most 60s"},
			},
			Example: `source:
  type: Plugin
  plugin:
    plugin: cilium
    probe: AgentHealth
faultWhen: "!result.ok"
`,
		},
	}
}

func expressions() []Expression {
	result := Field{"result", tMap, "what the source or the probe found"}
	own := Field{"variables", tMap, "the check's own spec.variables, each as variables.<name>"}
	cluster := []Field{
		{"object", tMap, "the API object"},
		{"now", "timestamp", "when the check runs"},
		{"nodeNames", tStrings, "the Nodes that exist"},
		{"cordonedNodes", tStrings, "the Nodes that are cordoned"},
		{"infraNamespaces", tStrings, "the infrastructure namespaces"},
		{"related", tMap, "a list of objects for each name in the source's related; a kind that the cluster does not " +
			"have is missing, so test with 'name' in related"},
		{"involved", tMap, "with getInvolvedObject the object the Event is about, empty when it is gone"},
		own,
	}
	incident := Field{"incident", tMap, "the Incident object, with spec and status"}
	return []Expression{
		{
			Where:     "Check faultWhen and evidence",
			Sources:   []kur8iov1alpha1.SourceType{kur8iov1alpha1.SourceKubernetes},
			Variables: cluster,
		},
		{
			Where:   "Check faultWhen and evidence, with aggregate",
			Sources: []kur8iov1alpha1.SourceType{kur8iov1alpha1.SourceKubernetes},
			Variables: []Field{
				{"objects", tList, "all objects, or those that aggregate.where is true for"},
				{"now", "timestamp", "when the check runs"},
				own,
			},
		},
		{
			Where:   "Check faultWhen and evidence",
			Sources: []kur8iov1alpha1.SourceType{kur8iov1alpha1.SourceNode, kur8iov1alpha1.SourcePlugin},
			Variables: []Field{
				result,
				{"node", tMap, "the Node object; with a plugin of scope Cluster only metadata.name"},
				{"maintenanceNodes", tStrings, "the nodes in maintenance"},
				own,
			},
		},
		{
			Where: "Check faultWhen and evidence",
			Sources: []kur8iov1alpha1.SourceType{kur8iov1alpha1.SourceEndpoints, kur8iov1alpha1.SourceAdmission,
				kur8iov1alpha1.SourceNetworkPolicy, kur8iov1alpha1.SourceWebhooks},
			Variables: []Field{result, own},
		},
		{
			Where: "Runbook diagnosis.when",
			Variables: []Field{
				incident,
				{"evidence", tMap, "the incident's evidence by name; every value is text"},
				{"expansion", tMap, "for a volume claim what ExpandPVC would do: size, cap, withinCap, next, pastCap, past, " +
					"reason; empty for other targets"},
			},
		},
		{
			Where: "Runbook step preconditions",
			Variables: []Field{
				incident,
				{"target", tMap, "the incident's target: kind, namespace, name"},
				{"targetObject", tMap, "the target as it is now if it is a Pod or a Node, else empty"},
				{"nodeIncidents", tList, "other incidents on the same node whose fault is present: name, checkRef, " +
					"domain, phase"},
			},
		},
	}
}
