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

// plugin fills in what its probes and actions have in common.
func plugin(name string, scope kur8iov1alpha1.PluginScope, description string, probes []Probe, actions []Action) Plugin {
	runsIn, extra := Agent, ""
	if scope == kur8iov1alpha1.PluginScopeCluster {
		runsIn, extra = Controller, "    scope: Cluster\n"
	}
	for i := range probes {
		p := &probes[i]
		p.RunsIn = runsIn
		// Until here Example holds the example's faultWhen.
		p.Example = "source:\n  type: Plugin\n  plugin:\n    plugin: " + name + "\n    probe: " + p.Name + "\n" + extra +
			"faultWhen: " + quote(p.Example) + "\n"
	}
	for i := range actions {
		a := &actions[i]
		a.RunsIn = runsIn
		params := ""
		for _, p := range a.Params {
			// Until here Example holds the value of the parameter.
			params += "      " + p.Name + ": " + a.Example + "\n"
		}
		if params != "" {
			params = "    params:\n" + params
		}
		a.Example = "action:\n  type: Plugin\n  plugin:\n    plugin: " + name + "\n    action: " + a.Name + "\n" + extra + params
	}
	return Plugin{Name: name, Scope: scope, Description: description, Probes: probes, Actions: actions}
}

func plugins() []Plugin {
	const (
		node    = kur8iov1alpha1.PluginScopeNode
		cluster = kur8iov1alpha1.PluginScopeCluster
		notOK   = "!result.ok"
	)
	return []Plugin{
		plugin("cilium", node, "Asks the Cilium agent on each node.", []Probe{
			{
				Name: "AgentHealth", Example: notOK,
				Description: "The state of the node's Cilium agent.",
				OK:          "it answers, and its state and its connection to Kubernetes are Ok",
				Results: []Field{
					{"reachable", tBool, "the agent answers"},
					{"state", tString, "such as Ok, Warning or Failure"},
					{"message", tString, "what the agent says about it"},
					{"kubernetesState", tString, "its connection to the API"},
					{"kvstoreState", tString, "its connection to the key-value store, if it uses one"},
					{"healthState", tString, "of cilium-health"},
					{"cniFileState", tString, "of the CNI configuration it writes"},
					{"failingControllers", tInt, "background jobs that fail"},
					{"failingControllerNames", tStrings, "their names"},
					{"ipamUsed", tInt, "pod addresses in use"},
					{"ipamCapacity", tInt, "pod addresses of the node"},
					{"ipamUsedPercent", tDouble, "the same in percent"},
				},
			},
			{
				Name: "NodeConnectivity", Example: "result.reachable && result.unreachableNodes > 0",
				Description: "What cilium-health last saw of the other nodes.",
				OK:          "every node, and a pod address on it, answered",
				Results: []Field{
					{"reachable", tBool, "cilium-health answers"},
					{"nodes", tInt, "the nodes it knows"},
					{"unreachableNodes", tInt, "nodes that did not answer"},
					{"unreachableNodeNames", tStrings, "their names"},
					{"unreachableEndpoints", tInt, "nodes whose pod address did not answer"},
					{"unreachableEndpointNames", tStrings, "their names"},
					{"ageSeconds", tInt, "how old the answer is"},
				},
			},
			{
				Name: "EndpointRegeneration", Example: "result.failing > 0",
				Description: "Whether the agent can write the network rules of the node's pods into the kernel.",
				OK:          "no pod's last try failed",
				Results: []Field{
					{"reachable", tBool, "the agent answers"},
					{"endpoints", tInt, "the pods on the node"},
					{"failing", tInt, "how many failed"},
					{"failingNames", tStrings, "their names"},
					{"messages", tStrings, "the agent's errors"},
					{"mapFull", tBool, "a failure is about a full policy map"},
				},
			},
			{
				Name: "MapPressure", Example: "result.metrics && result.maxPercent >= 95.0",
				Description: "How full Cilium's BPF maps are. Needs Cilium's Prometheus metrics.",
				OK:          "every map is below 90%",
				Results: []Field{
					{"metrics", tBool, "false when Cilium's metrics are turned off"},
					{"fullest", tString, "the fullest map"},
					{"maxPercent", tDouble, "how full it is"},
					{"fullMaps", tStrings, "the maps at 90% or more"},
				},
			},
		}, nil),
		plugin("flannel", node, "Looks at Flannel's files, interface and routes on each node.", []Probe{{
			Name: "Backend", Example: notOK,
			Description: "Flannel's subnet file, its interface and a route to the pods of each other node.",
			OK:          "all of them are there and fit together",
			Results: []Field{
				{"subnetFile", tBool, "Flannel's subnet file is there"},
				{"network", tString, "the pods' network"},
				{"subnet", tString, "the node's part of it"},
				{"mtu", tInt, "the MTU in the file"},
				{"backend", tString, "such as vxlan"},
				{"interface", tString, "such as flannel.1; empty for a backend without one"},
				{"interfaceUp", tBool, "it is up"},
				{"interfaceMTU", tInt, "its MTU"},
				{"mtuMismatch", tBool, "it is not the one in the file"},
				{"routesChecked", tBool, "the routes were looked at"},
				{"peers", tInt, "pod ranges of other nodes"},
				{"missingRoutes", tStrings, "nodes without a route"},
				{"nodesError", tString, "why the Nodes could not be read"},
			},
		}}, nil),
		plugin("ovn", node, "Reads OVN-Kubernetes' metrics and database on each node, and asks Multus.", []Probe{
			{
				Name: "NodeHealth", Example: notOK,
				Description: "The node's OVN daemons.",
				OK:          "ovnkube answers and writes, northd is active, and ovn-controller is connected",
				Results: []Field{
					{"reachable", tBool, "ovnkube answers"},
					{"nbAgeSeconds", tInt, "since ovnkube last wrote to the northbound database"},
					{"sbLagSeconds", tInt, "how far the southbound database is behind"},
					{"controllerConnected", tBool, "ovn-controller is connected to its database"},
					{"northdStatus", tString, "active, paused or unknown"},
					{"problems", tStrings, "the parts that do not work"},
				},
			},
			{
				Name: "EgressIP", Example: notOK,
				Description: "Whether OVN on the node has what the EgressIPs need.",
				OK:          "nothing is missing",
				Results: []Field{
					{"checked", tInt, "how much was compared"},
					{"podCount", tInt, "pods that something is missing for"},
					{"pods", tStrings, "the first of them"},
					{"egressIPs", tStrings, "the EgressIPs"},
					{"missing", tStrings, "what is missing"},
					{"nodeAddressCount", tInt, "pods whose traffic leaves with the node's address"},
				},
			},
			{
				Name: "LogicalPorts", Example: "result.missingCount > 0",
				Description: "Whether OVN on the node has a port for each running pod, and none for a pod that is gone.",
				OK:          "both are so",
				Results: []Field{
					{"checked", tInt, "how much was compared"},
					{"missingCount", tInt, "pods without a port"},
					{"missing", tStrings, "the first of them"},
					{"staleCount", tInt, "ports of pods that are gone"},
					{"stale", tStrings, "the first of them"},
				},
			},
			{
				Name: "Multus", Example: notOK,
				Description: "Whether the node's Multus daemon answers. New pods wait for it.",
				OK:          "it answers, or the node has none",
				Results:     []Field{{"installed", tBool, "the node has a Multus socket"}},
			},
		}, nil),
		plugin("ceph", cluster, "Reads the state of a Ceph cluster that Rook runs.", []Probe{
			{
				Name: "Health", Example: "result.health == 'HEALTH_ERR'", Targets: "CephCluster",
				Description: "What Ceph says about itself.",
				OK:          "it says HEALTH_OK",
				Results: []Field{
					{"health", tString, "HEALTH_OK, HEALTH_WARN or HEALTH_ERR"},
					{"checks", tStrings, "the names of its active health checks"},
					{"messages", tStrings, "what they say"},
				},
			},
			{
				Name: "Daemons", Example: "!result.up", Targets: "Deployment",
				Description: "The OSDs that are down, the monitors out of quorum, and those that keep crashing.",
				OK:          "there are none",
				Results: []Field{
					{"node", tString, "the node of its pod"},
					{"daemon", tString, "such as osd.3"},
					{"type", tString, "osd or mon"},
					{"up", tBool, "Ceph has it up"},
					{"flapping", tBool, "it is up only for a moment between two crashes"},
					{"in", tBool, "an OSD that holds data"},
					{"pod", tString, "its pod"},
					{"podState", tString, "what its container does"},
					{"crashed", tBool, "its container has crashed"},
					{"safe", tBool, "Ceph can do without it"},
					{"unsafeReason", tString, "why not"},
				},
			},
			{
				Name: "Pools", Example: "result.percentUsed > 85.0", Targets: "CephPool",
				Description: "Every pool: how full it is, and its placement groups.",
				OK:          "Ceph's numbers could be read",
				Results: []Field{
					{"percentUsed", tDouble, "how full it is"},
					{"pgTotal", tInt, "placement groups"},
					{"pgActive", tInt, "those that serve data"},
					{"pgStale", tInt, "those that no OSD reports"},
					{"pgClean", tInt, "those with all copies"},
					{"pgUndersized", tInt, "those with too few copies"},
					{"pgDegraded", tInt, "those with copies that are behind"},
				},
			},
		}, []Action{{
			Name: "RestartDaemon", Risk: low,
			Description: "Deletes the pod of an OSD or monitor that has crashed.",
			Target:      "The daemon's Deployment, as the probe Daemons names it.",
			Limits:      []string{"Only while Ceph has the daemon down and all data stays available without it, and for a monitor while the others keep quorum."},
		}}),
		plugin("cnpg", cluster, "Looks at PostgreSQL clusters that CloudNativePG runs.", []Probe{
			{
				Name: "Replicas", Example: "has(result.broken) && result.broken", Targets: "Pod",
				Description: "The replicas that get no WAL from their primary and do not catch up.",
				OK:          "there are none",
				Results: []Field{
					{"node", tString, "the pod's node"},
					{"cluster", tString, "its Cluster"},
					{"broken", tBool, "always true when it is there"},
					{"state", tString, "such as crashing or not-streaming"},
					{"reason", tString, "why its data is of no use: damaged, outdated, diverged or empty; empty text when it still may be"},
					{"detail", tString, "what was seen, such as a line of its log"},
					{"safe", tBool, "the primary and the cluster allow a repair"},
					{"unsafeReason", tString, "why not"},
					{"waiting", tString, "other broken replicas of the cluster that have to wait"},
				},
				Notes: []string{"For a replica that the plugin does not judge there are only cluster and node, with unknown or later. Test with has(result.broken)."},
			},
			{
				Name: "Clusters", Example: "result.primaryProblem != ''", Targets: "Cluster",
				Description: "Every Cluster that is not hibernated.",
				OK:          "the Clusters could be read",
				Results: []Field{
					{"phase", tString, "as CloudNativePG calls it"},
					{"phaseReason", tString, "why"},
					{"blocked", tBool, "it needs a human"},
					{"primary", tString, "the pod of the primary"},
					{"primaryProblem", tString, "what is wrong with it, empty when nothing"},
					{"instances", tInt, "how many there should be"},
					{"readyInstances", tInt, "how many are ready"},
					{"archivingProblem", tString, "why WAL archiving fails, empty when it does not"},
					{"backupProblem", tString, "why the last backup failed, empty when it did not"},
				},
			},
		}, []Action{
			{
				Name: "RestartReplica", Risk: low,
				Description: "Deletes the pod of a replica that gets no WAL. Its volumes stay.",
				Target:      "The replica's Pod.",
				Limits:      []string{"Never a primary, and only while the primary is healthy."},
			},
			{
				Name: "RecreateReplica", Risk: high, Example: "damaged",
				Description: "Has the CloudNativePG operator delete the replica with its volumes and copy the primary again.",
				Target:      "The replica's Pod.",
				Params: []Param{{Name: "reason", Type: tString, Required: true,
					Description: "damaged, outdated or diverged: what must be wrong with the data"}},
				Limits: []string{
					"Never a primary, and only while the primary is healthy.",
					"Only if the plugin finds the same reason again right before.",
				},
			},
		}),
	}
}
