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
*/ // Package distro hides how a Kubernetes distribution lays out a node: where
// the container runtime's socket and the CNI configuration are, and which
// systemd units the agent may restart.
package distro

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// Names of the supported distributions.
const (
	Kubeadm = "kubeadm"
	K3s     = "k3s"
	// Auto detects the distribution from the Node object.
	Auto = "auto"
)

// Distribution is what the agent needs to know about one distribution. Paths
// are paths on the host.
type Distribution struct {
	Name string
	// CRISockets are tried in order.
	CRISockets []string
	// CNIConfDirs are tried in order; the first that holds a configuration
	// is the one in use.
	CNIConfDirs []string
	// Units the agent may restart. There is no free-text unit name.
	Units []string
	// APIEndpoints are the API server endpoints on the node itself, tried
	// in order. On a node without an API server none of them answers.
	APIEndpoints []string
	// StaticPods are the control-plane components the agent may restart
	// as static pods. There is no free-text name.
	StaticPods []string
	// Etcd is the node's own etcd member, if the distribution runs one on
	// control-plane nodes.
	Etcd Etcd
	// CertDirs hold the node's certificates for the Certificates probe. Only
	// the folders themselves are read, not their subfolders, and only the
	// .crt and .pem files in them.
	CertDirs []string
	// KubeletServingCerts are the files that may hold the kubelet's serving
	// certificate. The agent trusts the kubelet's API only with a
	// certificate found in one of them.
	KubeletServingCerts []string
}

// Etcd is where the node's own etcd member listens and the client
// certificate the agent uses for it. Paths are on the host.
type Etcd struct {
	// MetricsURL serves /health and /metrics over plain HTTP, on the node
	// only.
	MetricsURL string
	// Endpoint is the client endpoint (TLS).
	Endpoint string
	// CA, Cert and Key are the CA bundle and a client certificate the
	// member accepts. Only these files are read, never a CA key.
	CA, Cert, Key string
	// MemberFile exists only on a node that runs a member; empty when the
	// files cannot tell (k3s: the node label node-role.kubernetes.io/etcd
	// does).
	MemberFile string
}

var all = map[string]Distribution{
	Kubeadm: {
		Name:        Kubeadm,
		CRISockets:  []string{"/run/containerd/containerd.sock", "/run/crio/crio.sock"},
		CNIConfDirs: []string{"/etc/cni/net.d"},
		Units:       []string{"kubelet.service", "containerd.service", "crio.service"},
		// The API server on control-plane nodes. Workers have none: they
		// need the control-plane endpoints from the chart.
		APIEndpoints: []string{"127.0.0.1:6443"},
		StaticPods:   []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler", "etcd"},
		// Stacked etcd, as kubeadm sets it up; the healthcheck client is
		// kubeadm's certificate for exactly this kind of caller.
		Etcd: Etcd{
			MetricsURL: "http://127.0.0.1:2381",
			Endpoint:   "127.0.0.1:2379",
			CA:         "/etc/kubernetes/pki/etcd/ca.crt",
			Cert:       "/etc/kubernetes/pki/etcd/healthcheck-client.crt",
			Key:        "/etc/kubernetes/pki/etcd/healthcheck-client.key",
			MemberFile: "/etc/kubernetes/pki/etcd/server.crt",
		},
		// The control plane's certificates, and the kubelet's. The
		// kubeconfigs in /etc/kubernetes embed certificates made with
		// those in pki, so they are not read (they also hold keys).
		CertDirs: []string{"/etc/kubernetes/pki", "/etc/kubernetes/pki/etcd", "/var/lib/kubelet/pki"},
		// Self-signed by the kubelet, or from a CSR with serverTLSBootstrap.
		KubeletServingCerts: []string{"/var/lib/kubelet/pki/kubelet-server-current.pem",
			"/var/lib/kubelet/pki/kubelet.crt"},
	},
	K3s: {
		Name:       K3s,
		CRISockets: []string{"/run/k3s/containerd/containerd.sock"},
		// Without flannel (Cilium, Calico), k3s reads /etc/cni/net.d; with
		// flannel, its own directory.
		CNIConfDirs: []string{"/etc/cni/net.d", "/var/lib/rancher/k3s/agent/etc/cni/net.d"},
		// The kubelet and containerd run inside k3s.
		Units: []string{"k3s.service", "k3s-agent.service"},
		// Servers listen on 6443. Agents run a load balancer on 6444 that
		// forwards to all servers.
		APIEndpoints: []string{"127.0.0.1:6443", "127.0.0.1:6444"},
		// The control plane runs inside k3s: no static pods.
		// Embedded etcd (cluster-init) runs inside k3s too.
		Etcd: Etcd{
			MetricsURL: "http://127.0.0.1:2381",
			Endpoint:   "127.0.0.1:2379",
			CA:         "/var/lib/rancher/k3s/server/tls/etcd/server-ca.crt",
			Cert:       "/var/lib/rancher/k3s/server/tls/etcd/client.crt",
			Key:        "/var/lib/rancher/k3s/server/tls/etcd/client.key",
		},
		// A server's certificates, and every node's kubelet and kube-proxy
		// certificates.
		CertDirs: []string{"/var/lib/rancher/k3s/server/tls", "/var/lib/rancher/k3s/server/tls/etcd",
			"/var/lib/rancher/k3s/agent"},
		KubeletServingCerts: []string{"/var/lib/rancher/k3s/agent/serving-kubelet.crt"},
	},
}

// Get returns a distribution by name.
func Get(name string) (Distribution, error) {
	d, ok := all[name]
	if !ok {
		return Distribution{}, fmt.Errorf("unknown distribution %q, want %s or %s", name, Kubeadm, K3s)
	}
	return d, nil
}

// Detect names the distribution a node runs: k3s marks its kubelet version
// with "+k3s"; everything else is treated as kubeadm.
func Detect(node *corev1.Node) string {
	if strings.Contains(node.Status.NodeInfo.KubeletVersion, "+k3s") {
		return K3s
	}
	return Kubeadm
}

// DetectHost names the distribution from the host's files, for when no Node
// is known yet: k3s keeps its runtime state in /run/k3s. hostRoot is where
// the host's / is mounted.
func DetectHost(hostRoot string) string {
	if fi, err := os.Stat(filepath.Join(hostRoot, "run", "k3s")); err == nil && fi.IsDir() {
		return K3s
	}
	return Kubeadm
}

// Allowed reports whether the agent may restart a unit.
func (d Distribution) Allowed(unit string) bool {
	return slices.Contains(d.Units, unit)
}
