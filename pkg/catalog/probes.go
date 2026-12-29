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
	"strings"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Notes that several probes share.
const (
	noteControlPlane = "Only useful on control-plane nodes: select them with nodeSelector."
	noteNoFields     = "When the probe fails the fields are missing, and the check is an error: the incident stays as it is."
	noteFirstRun     = "The first run has nothing to compare with."
)

// quote makes an expression a YAML value: one that starts with ! needs quotes.
func quote(expr string) string {
	if strings.HasPrefix(expr, "!") {
		return `"` + expr + `"`
	}
	return expr
}

// nodeProbe is a probe of the agent. params and when are the example's extra
// lines under node, and its faultWhen.
func nodeProbe(name kur8iov1alpha1.NodeProbe, params, when string, p Probe) Probe {
	p.Name, p.RunsIn = string(name), Agent
	p.Example = "source:\n  type: Node\n  node:\n    probe: " + p.Name + "\n" + params + "faultWhen: " + quote(when) + "\n"
	return p
}

const onControlPlane = "    nodeSelector:\n      matchLabels:\n        node-role.kubernetes.io/control-plane: \"true\"\n"

func nodeProbes() []Probe {
	filesystem := "capacityBytes, availableBytes, usedPercent, inodes, inodesUsedPercent and fullInSeconds " +
		"(-1 when it is not filling up)"
	return []Probe{
		nodeProbe(kur8iov1alpha1.ProbeHTTP, "    url: http://127.0.0.1:9100/metrics\n", "!result.ok", Probe{
			Description: "Sends a GET to a URL from the node.",
			OK:          "the status is 200 to 299",
			Params:      []Param{{Name: "url", Type: tString, Required: true, Description: "http or https; the certificate must be one the agent's image trusts"}},
			Results: []Field{
				{"statusCode", tInt, "0 without an answer"},
				{"body", tString, "the first 256 bytes"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeTCP, "    address: 127.0.0.1:22\n", "!result.ok", Probe{
			Description: "Opens a TCP connection from the node and closes it.",
			OK:          "it opened",
			Params:      []Param{{Name: "address", Type: tString, Required: true, Description: "host:port"}},
		}),
		nodeProbe(kur8iov1alpha1.ProbeDNS, "    dnsName: registry.example.com\n", "!result.ok", Probe{
			Description: "Looks up a name from the node.",
			OK:          "the name has at least one address",
			Params: []Param{
				{Name: "dnsName", Type: tString, Required: true, Description: "the name"},
				{Name: "dnsServer", Type: tString, Description: "host:port of the server to ask; without it the node's own resolver"},
			},
			Results: []Field{{"addresses", tStrings, "what the name resolved to"}},
		}),
		nodeProbe(kur8iov1alpha1.ProbeSystemdUnit, "    unit: chrony.service\n", "!result.ok", Probe{
			Description: "Reads the state of a systemd service. It can look at any service; the action " +
				"RestartSystemdUnit restarts only a few.",
			OK:     "the unit is loaded and active",
			Params: []Param{{Name: "unit", Type: tString, Required: true, Description: "the name, ending in .service"}},
			Results: []Field{
				{"loadState", tString, "such as loaded or not-found"},
				{"activeState", tString, "such as active, failed or activating"},
				{"subState", tString, "such as running or dead"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeKubeletHealthz, "", "!result.ok", Probe{
			Description: "Asks the kubelet's health page on the node.",
			OK:          "it answers ok",
			Results: []Field{
				{"statusCode", tInt, "0 without an answer"},
				{"body", tString, "the first 256 bytes"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeContainerRuntime, "", "!result.ok", Probe{
			Description: "Asks containerd or CRI-O for its state.",
			OK:          "the runtime says that it is ready",
			Results: []Field{
				{"socket", tString, "the socket it was asked on"},
				{"runtimeName", tString, "such as containerd"},
				{"runtimeVersion", tString, "its version"},
				{"runtimeReady", tBool, "the runtime is ready"},
				{"networkReady", tBool, "the runtime has a working CNI setup; ok does not depend on it"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeCNIConfig, "", "!result.ok", Probe{
			Description: "Reads the CNI configuration that the container runtime uses.",
			OK:          "the file in use can be read and names a plugin",
			Results: []Field{
				{"dir", tString, "the folder"},
				{"files", tStrings, "the configuration files in it; the first is in use"},
				{"name", tString, "the network's name"},
				{"plugins", tStrings, "the types of the plugins, such as cilium-cni"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeMemory, "", "result.availablePercent < 5.0", Probe{
			Description: "Reads the node's memory and how long programs wait for it.",
			OK:          "the memory could be read; it says nothing about how much is left",
			Results: []Field{
				{"memTotalBytes", tInt, "all memory"},
				{"memAvailableBytes", tInt, "what programs can still get"},
				{"availablePercent", tDouble, "the same in percent"},
				{"pressureAvailable", tBool, "the kernel measures memory pressure; without it the numbers below are 0"},
				{"pressureSomeAvg10", tDouble, "percent of the last 10 seconds in which some program waited for memory"},
				{"pressureSomeAvg60", tDouble, "the same for the last minute"},
				{"pressureFullAvg10", tDouble, "percent of the last 10 seconds in which every program waited"},
				{"pressureFullAvg60", tDouble, "the same for the last minute"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeNodeFilesystems, "    timeout: 10s\n",
			"has(result.node) && result.node.usedPercent > 85.0", Probe{
				Description: "Asks the kubelet how full its own disk and the disk with the images are.",
				OK:          "the kubelet answered",
				Results: []Field{
					{"node", tMap, "the kubelet's disk: " + filesystem},
					{"image", tMap, "the disk with the images, the same fields"},
					{"shared", tBool, "both are the same disk"},
					{"journalBytes", tInt, "the size of the systemd journal"},
					{"largestLogs", tStrings, "the pods with the most logs"},
				},
				Notes: []string{noteNoFields},
			}),
		nodeProbe(kur8iov1alpha1.ProbeVolumeStats, "    timeout: 10s\n", "result.usedPercent > 90.0", Probe{
			Description: "Asks the kubelet how full the volume claims on the node are.",
			OK:          "the kubelet answered",
			Targets:     "PersistentVolumeClaim",
			Results: []Field{
				{"pods", tStrings, "the pods on this node that use it"},
				{"capacityBytes", tInt, "its size"},
				{"usedBytes", tInt, "used space"},
				{"availableBytes", tInt, "free space"},
				{"usedPercent", tDouble, "of used plus free, as df counts"},
				{"inodes", tInt, "its inodes, 0 when unknown"},
				{"inodesUsed", tInt, "those in use"},
				{"inodesUsedPercent", tDouble, "the same in percent"},
				{"fullInSeconds", tInt, "when it is full at the speed of the last 30 to 60 minutes; -1 when it is not filling up"},
			},
			Notes: []string{"Kubelets refresh these numbers about once a minute."},
		}),
		nodeProbe(kur8iov1alpha1.ProbeVolumeMounts, "", "!result.ok", Probe{
			Description: "Finds volumes whose filesystem failed: it turned read-only, or ext4 has counted errors.",
			OK:          "no volume has failed",
			Results: []Field{
				{"volumes", tInt, "how many volumes the node has"},
				{"failed", tList, "the first 20 that failed: mountPoint, source, fsType, podUID, volume, reason (read-only " +
					"or errors), errors (how many), firstError (when)"},
				{"failedCount", tInt, "how many failed"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeContainerLogs, "    timeout: 10s\n", "result.bytes > 2147483648", Probe{
			Description: "Adds up the log files of each pod on the node.",
			OK:          "the log folder could be read",
			Targets:     "Pod",
			Results: []Field{
				{"bytes", tInt, "all logs of the pod"},
				{"container", tString, "the container with the most"},
				{"containerBytes", tInt, "its logs"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeKernelLimits, "",
			"has(result.limits) && result.limits.exists(l, l.usedPercent >= 90.0)", Probe{
				Description: "Reads how much of the kernel's limits the node uses.",
				OK:          "the limits could be read",
				Results: []Field{{"limits", tList, "one for each of conntrack, files, processes, inotify-instances and " +
					"inotify-watches: name, used, max, usedPercent, sysctl (what raises it), proposed (twice the present value)"}},
				Notes: []string{
					noteNoFields,
					"Both inotify limits are only 0% or 100%: the probe tries whether one more can be opened.",
				},
			}),
		nodeProbe(kur8iov1alpha1.ProbeTimeSync, "",
			"has(result.servers) && result.servers > 0 && (result.offsetSeconds > 5.0 || result.offsetSeconds < -5.0)", Probe{
				Description: "Finds the time service, and compares the node's clock with the API servers on other nodes.",
				OK:          "systemd answered; it says nothing about the clock",
				Results: []Field{
					{"unit", tString, "the time service, such as chrony.service; empty without one"},
					{"unitState", tString, "such as active"},
					{"synchronized", tBool, "the kernel says that the clock is synchronized; not every service tells it"},
					{"servers", tInt, "how many API servers were compared"},
					{"offsetSeconds", tDouble, "how far the clock is ahead, to about a second; 0 without a server"},
				},
				Notes: []string{noteNoFields},
			}),
		nodeProbe(kur8iov1alpha1.ProbeCPUThrottling, "", "result.throttledPercent > 50.0", Probe{
			Description: "Reads how often containers with a CPU limit had to wait for it, in the infrastructure namespaces.",
			OK:          "the containers could be listed",
			Targets:     "Pod",
			Results: []Field{
				{"container", tString, "the container that waited most"},
				{"throttledPercent", tDouble, "percent of the time slices in which it had to wait"},
				{"limitMillicores", tInt, "its CPU limit"},
				{"usedMillicores", tInt, "what it used"},
			},
			Notes: []string{noteFirstRun + " It gives 0%."},
		}),
		nodeProbe(kur8iov1alpha1.ProbeNodeNetwork, "    timeout: 20s\n",
			"has(result.peers) && result.peers.exists(p, p.state == 'silent')", Probe{
				Description: "Sends small and large packets to the agents on the other nodes.",
				OK:          "the test ran and every node answered with small and large packets",
				Results: []Field{
					{"peers", tList, "one for each other node that is Ready: node, address, state (ok, silent, noAgent or " +
						"mtu), heard (its own packets arrive here), mtu (what the link allows), pathMtu (the largest that arrived)"},
					{"port", tInt, "the UDP port the agents use"},
				},
				Notes: []string{noteNoFields, "Turned off with agent.nodeNetworkPort: 0 in the Helm values."},
			}),
		nodeProbe(kur8iov1alpha1.ProbeStaleConntrack, "", "has(result.stale) && result.stale > 0", Probe{
			Description: "Finds UDP connection tracking entries that still send a Service's packets to a pod that is gone.",
			OK:          "there are no such entries, or the probe is turned off",
			Results: []Field{
				{"stale", tInt, "how many entries"},
				{"entries", tStrings, "the Service, the old address and the number of entries"},
			},
			Notes: []string{noteNoFields, "Turned off with agent.staleConntrack: false in the Helm values."},
		}),
		nodeProbe(kur8iov1alpha1.ProbeAgentChecks, "", "result.unanswered.exists(c, c.seconds > 900)", Probe{
			Description: "Asks the agent which of its own checks have no answer on the node: a probe or a plugin that cannot " +
				"read what it needs, or an expression that fails.",
			OK: "every check had an answer in its last run",
			Results: []Field{
				{"unanswered", tList, "one for each check without: check (its name), seconds (since the first run without), message"},
			},
			Notes: []string{"A plugin that does not run on the node, or does not answer at all, is left out: it may not be meant " +
				"for this node."},
		}),
		nodeProbe(kur8iov1alpha1.ProbeServiceProxy, "", "!result.ok && result.endpointReachable", Probe{
			Description: "Connects to the API through its Service address and directly, to see whether kube-proxy, or what " +
				"replaces it, works on the node.",
			OK: "the Service address took a connection",
			Results: []Field{
				{"service", tString, "the Service address"},
				{"endpoint", tString, "the API server that answered directly"},
				{"endpointReachable", tBool, "one did; if not, the API is down and not the proxy"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeHostLocalIPAM, "", "result.maxUsedPercent > 90.0", Probe{
			Description: "Reads the pod addresses that the host-local plugin gave out (Flannel, kindnet, bridge).",
			OK:          "the files could be read",
			Results: []Field{
				{"networks", tList, "name, dir, allocated, capacity (0 when unknown), usedPercent, stale"},
				{"allocated", tInt, "addresses in use, all networks"},
				{"capacity", tInt, "addresses there are"},
				{"maxUsedPercent", tDouble, "of the fullest network"},
				{"fullest", tString, "its name"},
				{"staleChecked", tBool, "the container runtime answered, so stale is known"},
				{"stale", tInt, "addresses of no pod, older than 10 minutes"},
				{"staleIPs", tStrings, "the first of them"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeCertificates, "", "result.minDaysLeft < 14.0", Probe{
			Description: "Reads when the certificates of the kubelet, the control plane and etcd on the node expire.",
			OK:          "the folders could be read; it says nothing about the dates",
			Results: []Field{
				{"certificates", tList, "path, subject, notAfter, daysLeft; the one that expires first comes first"},
				{"soonest", tString, "path of the first"},
				{"minDaysLeft", tDouble, "its days left, below 0 when expired; 36500 without certificates"},
				{"unreadable", tStrings, "files that hold no certificate"},
			},
		}),
		nodeProbe(kur8iov1alpha1.ProbeAPIServerReadyz, onControlPlane, "!result.ok", Probe{
			Description: "Asks the node's own API server whether it is ready.",
			OK:          "the status is 200",
			Results: []Field{
				{"url", tString, "what was asked"},
				{"statusCode", tInt, "0 without an answer"},
				{"failedChecks", tStrings, "the parts that are not ready"},
				{"container", tString, "when it is not ready: `running`, `exited`, `not started` (mostly the image) or `no pod` (no usable manifest); " +
					"empty when the container runtime does not say"},
				{"lastExit", tString, "how and when the API server's container last ended"},
				{"lastLog", tString, "the last error in that container's log, or its last line; at most 512 bytes"},
			},
			Notes: []string{noteControlPlane, "`container`, `lastExit` and `lastLog` are for kubeadm: on k3s the API server has no container."},
		}),
		nodeProbe(kur8iov1alpha1.ProbeAPIServerFlowControl, onControlPlane, "result.rejectedPerMinute > 10.0", Probe{
			Description: "Reads how many requests the node's own API server turned away because it was too busy.",
			OK:          "the status is 200",
			Results: []Field{
				{"url", tString, "what was asked"},
				{"statusCode", tInt, "0 without an answer"},
				{"sampled", tBool, "false on the first run and after the API server restarted; the numbers are 0 then"},
				{"intervalSeconds", tDouble, "since the last run"},
				{"rejectedPerMinute", tDouble, "requests turned away"},
				{"rejectedByLevel", tMap, "the same for each priority level"},
				{"busiestLevel", tString, "the level with the most"},
			},
			Notes: []string{noteControlPlane},
		}),
		nodeProbe(kur8iov1alpha1.ProbeAPIServerStorage, onControlPlane, "result.totalBytes > 1073741824", Probe{
			Description: "Reads how large the objects are that the node's own API server stores.",
			OK:          "the status is 200",
			Results: []Field{
				{"url", tString, "what was asked"},
				{"statusCode", tInt, "0 without an answer"},
				{"known", tBool, "false before Kubernetes 1.34, which does not tell"},
				{"totalBytes", tInt, "all objects"},
				{"largest", tList, "the 5 largest kinds: resource, bytes, objects (-1 when unknown)"},
				{"memTotalBytes", tInt, "the node's memory, 0 when unknown"},
			},
			Notes: []string{noteControlPlane},
		}),
		nodeProbe(kur8iov1alpha1.ProbeEtcd, "    nodeSelector:\n      matchLabels:\n        node-role.kubernetes.io/etcd: \"true\"\n",
			"!result.ok", Probe{
				Description: "Asks the node's own etcd member for its health and numbers.",
				OK:          "the member says that it is healthy",
				Results: []Field{
					{"member", tBool, "the node's files show a member (kubeadm); on k3s always false"},
					{"healthy", tBool, "the member says so"},
					{"reason", tString, "why not, such as RAFT NO LEADER"},
					{"nospace", tBool, "etcd is full and refuses writes"},
					{"hasLeader", tBool, "the member knows a leader"},
					{"isLeader", tBool, "it is the leader"},
					{"dbSizeBytes", tInt, "the size of the database file"},
					{"dbSizeInUseBytes", tInt, "the part in use"},
					{"quotaBytes", tInt, "how large it may be"},
					{"quotaPercent", tInt, "size in percent of that"},
					{"freePercent", tInt, "the part of the file that a defragmentation gives back"},
					{"sampled", tBool, "false on the first run and after a restart; the disk numbers are 0 then"},
					{"walFsyncs", tInt, "writes to disk since the last run"},
					{"walFsyncP99Ms", tDouble, "how long the slowest 1% of them took at least, roughly, in milliseconds"},
					{"backendCommitP99Ms", tDouble, "the same for commits to the database"},
				},
				Notes: []string{"Select the nodes with a member: on k3s by the label node-role.kubernetes.io/etcd, as in the example. " +
					"On kubeadm use node-role.kubernetes.io/control-plane, with an empty value, and test result.member."},
			}),
	}
}
