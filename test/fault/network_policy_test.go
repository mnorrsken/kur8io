//go:build fault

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

package fault

import (
	"strings"
	"testing"
	"time"
)

// TestNetworkPolicyBlocksDNS puts a "deny all" policy on an infrastructure
// namespace. kind's network enforces policies, so the test also sees that the
// pod's lookups really fail, and work again when a second policy allows DNS.
func TestNetworkPolicyBlocksDNS(t *testing.T) {
	needTopology(t, "basic")
	defer dump(t)
	for _, c := range []string{"networking-policy-blocks-dns", "networking-policy-blocks-api", "networking-policy-blocks-dns-server"} {
		quickCheck(t, c)
	}
	const ns = "kur8io-fault-netpol"
	infraNamespace(t, ns)
	apply(t, `
apiVersion: v1
kind: ServiceAccount
metadata: {name: operator, namespace: `+ns+`}
---
apiVersion: v1
kind: Pod
metadata: {name: operator, namespace: `+ns+`}
spec:
  serviceAccountName: operator
  terminationGracePeriodSeconds: 1
  containers: [{name: c, image: "busybox:1.37", command: [sleep, infinity]}]
`)
	node := func() string {
		for _, n := range []string{env.Cluster + "-worker", env.Cluster + "-worker2", env.Cluster + "-control-plane"} {
			if out, _ := onNode(n, "crictl", "ps", "--label", "io.kubernetes.pod.namespace="+ns, "-q"); strings.TrimSpace(out) != "" {
				return n
			}
		}
		return ""
	}
	lookup := func(want bool) {
		t.Helper()
		eventually(t, "a DNS lookup in the pod", 3*time.Minute, func() (bool, string) {
			n := node()
			if n == "" {
				return false, "the container does not run yet"
			}
			id, _ := onNode(n, "crictl", "ps", "--label", "io.kubernetes.pod.namespace="+ns, "-q")
			out, err := onNode(n, "crictl", "exec", strings.TrimSpace(id),
				"timeout", "3", "nslookup", "kubernetes.default.svc.cluster.local")
			return (err == nil) == want, out
		})
	}
	lookup(true)
	apply(t, `
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: deny-all, namespace: `+ns+`}
spec: {podSelector: {}, policyTypes: [Ingress, Egress]}
`)
	lookup(false)
	reported(t, "networking-policy-blocks-dns", ns, "deny-all", ns+"/operator", 3*time.Minute)
	reported(t, "networking-policy-blocks-api", ns, "deny-all", ns+"/operator", 3*time.Minute)
	apply(t, `
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: allow-dns, namespace: `+ns+`}
spec:
  podSelector: {}
  policyTypes: [Egress]
  egress: [{to: [{namespaceSelector: {}, podSelector: {matchLabels: {k8s-app: kube-dns}}}], ports: [{port: 53, protocol: UDP}, {port: 53}]}]
`)
	lookup(true)
	cleared(t, "networking-policy-blocks-dns")

	// The server's side: CoreDNS lets in only its own namespace.
	apply(t, `
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: fault-dns-in, namespace: kube-system}
spec: {podSelector: {matchLabels: {k8s-app: kube-dns}}, policyTypes: [Ingress], ingress: [{from: [{podSelector: {}}]}]}
`)
	lookup(false)
	reported(t, "networking-policy-blocks-dns-server", "kube-system", "fault-dns-in", ns+"/operator", 3*time.Minute)
}
