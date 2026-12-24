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

package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
	"github.com/mnorrsken/kur8io/internal/netpol"
)

// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list
// Only to know that they are there: Kuratio does not evaluate them.
// +kubebuilder:rbac:groups=cilium.io,resources=ciliumnetworkpolicies;ciliumclusterwidenetworkpolicies,verbs=list
// +kubebuilder:rbac:groups=policy.networking.k8s.io,resources=clusternetworkpolicies,verbs=list
// +kubebuilder:rbac:groups=crd.projectcalico.org,resources=networkpolicies;globalnetworkpolicies,verbs=list

const (
	// nodeLocalDNS is where NodeLocal DNSCache listens on each node.
	nodeLocalDNS = "169.254.20.10"
	// maxNamed caps the pods named in a result.
	maxNamed = 10
)

// dnsServices are where distributions keep the cluster's DNS server; the
// first that exists counts.
var dnsServices = []client.ObjectKey{
	{Namespace: metav1.NamespaceSystem, Name: "kube-dns"},
	// OKD and OpenShift.
	{Namespace: "openshift-dns", Name: "dns-default"},
}

// otherPolicies are kinds that can allow what a NetworkPolicy does not.
var otherPolicies = []struct {
	gvk        schema.GroupVersionKind
	namespaced bool
}{
	{schema.GroupVersionKind{Group: "cilium.io", Version: "v2", Kind: "CiliumClusterwideNetworkPolicy"}, false},
	{schema.GroupVersionKind{Group: "cilium.io", Version: "v2", Kind: "CiliumNetworkPolicy"}, true},
	{schema.GroupVersionKind{Group: "policy.networking.k8s.io", Version: "v1alpha2", Kind: "ClusterNetworkPolicy"}, false},
	{schema.GroupVersionKind{Group: "crd.projectcalico.org", Version: "v1", Kind: "GlobalNetworkPolicy"}, false},
	{schema.GroupVersionKind{Group: "crd.projectcalico.org", Version: "v1", Kind: "NetworkPolicy"}, true},
}

// blockedPod is a pod whose connection the policies do not allow.
type blockedPod struct {
	name     string
	policies []policyRef
}

// policyRef is a policy to blame.
type policyRef struct {
	kind, namespace, name string
	// all: it selects all pods of its namespace.
	all bool
}

const (
	kindNetworkPolicy  = "NetworkPolicy"
	kindAdminPolicy    = "AdminNetworkPolicy"
	kindBaselinePolicy = "BaselineAdminNetworkPolicy"
)

// tiers are the cluster-wide policies around the NetworkPolicies: the admin
// ones decide before them, the baseline for pods that they do not limit.
type tiers struct {
	admin, baseline []netpol.AdminPolicy
}

func (t tiers) empty() bool { return len(t.admin)+len(t.baseline) == 0 }

// blame returns the policies that keep pod from a connection with other, or
// nothing if they allow it. by are the NetworkPolicies that limit the pod in
// this direction, and allowed is what they say.
func (t tiers) blame(dir networkingv1.PolicyType, pod, other netpol.Peer, port netpol.Port,
	by []*networkingv1.NetworkPolicy, allowed bool) []policyRef {
	verdict, p := netpol.AdminVerdict(t.admin, dir, pod, other, port)
	if verdict == netpol.Denied {
		return []policyRef{{kind: kindAdminPolicy, name: p.Name}}
	}
	if verdict != netpol.NoVerdict {
		return nil
	}
	if len(by) > 0 {
		if allowed {
			return nil
		}
		out := make([]policyRef, len(by))
		for i, p := range by {
			out[i] = policyRef{kind: kindNetworkPolicy, namespace: p.Namespace, name: p.Name, all: selectsAll(p)}
		}
		return out
	}
	if verdict, p = netpol.AdminVerdict(t.baseline, dir, pod, other, port); verdict == netpol.Denied {
		return []policyRef{{kind: kindBaselinePolicy, name: p.Name}}
	}
	return nil
}

// readTiers reads the cluster-wide policies; none where the API server does
// not serve them.
func (r *CheckReconciler) readTiers(ctx context.Context) (tiers, error) {
	var t tiers
	for kind, into := range map[string]*[]netpol.AdminPolicy{kindAdminPolicy: &t.admin, kindBaselinePolicy: &t.baseline} {
		gvk := schema.GroupVersionKind{Group: "policy.networking.k8s.io", Version: "v1alpha1", Kind: kind}
		if _, err := r.RESTMapper.RESTMapping(gvk.GroupKind(), gvk.Version); notServed(err) {
			continue
		} else if err != nil {
			return t, fmt.Errorf("looking for %s: %w", kind, err)
		}
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(gvk.GroupVersion().WithKind(kind + "List"))
		if err := r.APIReader.List(ctx, list); notServed(err) {
			continue
		} else if err != nil {
			return t, fmt.Errorf("listing %s: %w", kind, err)
		}
		for i := range list.Items {
			var p netpol.AdminPolicy
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &p); err != nil {
				return t, fmt.Errorf("reading %s %s: %w", kind, list.Items[i].GetName(), err)
			}
			*into = append(*into, p)
		}
	}
	return t, nil
}

// runNetworkPolicy looks for traffic of the source's flow that no policy
// allows, and writes an observation for each policy to blame.
func (r *CheckReconciler) runNetworkPolicy(ctx context.Context, chk *kur8iov1alpha1.Check,
	now time.Time) (kur8iov1alpha1.CheckResult, error) {
	pol, err := getPolicy(ctx, r.Client)
	if err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	t, err := r.readTiers(ctx)
	if err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	flow := chk.Spec.Source.NetworkPolicy.Flow
	var blocked []blockedPod
	switch flow {
	case kur8iov1alpha1.FlowDNS:
		blocked, err = r.blockedFromDNS(ctx, t, incident.InfraNamespaces(pol, r.Namespace))
	case kur8iov1alpha1.FlowAPI:
		blocked, err = r.blockedFromAPI(ctx, t, incident.InfraNamespaces(pol, r.Namespace))
	case kur8iov1alpha1.FlowDNSServer:
		blocked, err = r.blockedAtDNSServer(ctx, t)
	default:
		err = fmt.Errorf("unknown flow %q", flow)
	}
	if err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	if blocked, err = r.withoutOtherPolicies(ctx, blocked); err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	obs := []incident.Observation{}
	for _, res := range byPolicy(blocked) {
		res.values["flow"] = string(flow)
		o := incident.Observation{Target: res.target}
		judge(ctx, r.Engine, chk, engine.KindCheckNetworkPolicy, map[string]any{varResult: res.values}, &o)
		if o.Err != nil {
			metrics.CheckEvaluationErrors.WithLabelValues(chk.Name).Inc()
		}
		obs = append(obs, o)
	}
	if err := incident.Apply(ctx, r.Client, now, chk, obs, true); err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	return summarize(obs), nil
}

type policyResult struct {
	target kur8iov1alpha1.Target
	values map[string]any
}

// byPolicy makes one result per policy to blame: of those that select a pod
// the one that selects all pods of its namespace, or else the first by name.
func byPolicy(blocked []blockedPod) []policyResult {
	type group struct {
		names, pods []string
	}
	groups := map[policyRef]*group{}
	for _, b := range blocked {
		key := slices.MinFunc(b.policies, func(a, b policyRef) int {
			if a.all != b.all {
				if a.all {
					return -1
				}
				return 1
			}
			return cmp.Compare(a.name, b.name)
		})
		if groups[key] == nil {
			groups[key] = &group{}
		}
		for _, p := range b.policies {
			groups[key].names = append(groups[key].names, p.name)
		}
		groups[key].pods = append(groups[key].pods, b.name)
	}
	out := make([]policyResult, 0, len(groups))
	for key, g := range groups {
		slices.Sort(g.names)
		slices.Sort(g.pods)
		out = append(out, policyResult{
			target: kur8iov1alpha1.Target{Kind: key.kind, Namespace: key.namespace, Name: key.name},
			values: map[string]any{"policies": slices.Compact(g.names), "podCount": int64(len(g.pods)),
				"pods": g.pods[:min(len(g.pods), maxNamed)]},
		})
	}
	slices.SortFunc(out, func(a, b policyResult) int {
		return cmp.Or(cmp.Compare(a.target.Namespace, b.target.Namespace), cmp.Compare(a.target.Name, b.target.Name),
			cmp.Compare(a.target.Kind, b.target.Kind))
	})
	return out
}

func selectsAll(p *networkingv1.NetworkPolicy) bool {
	return len(p.Spec.PodSelector.MatchLabels) == 0 && len(p.Spec.PodSelector.MatchExpressions) == 0
}

// onPodNetwork says whether policies apply to a pod: it runs, with an address
// of its own.
func onPodNetwork(p *corev1.Pod) bool {
	return !p.Spec.HostNetwork && p.DeletionTimestamp == nil && p.Status.Phase == corev1.PodRunning
}

// limited calls each for the pods in the namespaces whose outgoing traffic may
// be limited, with the NetworkPolicies that do so: only for pods that have
// some, or for all if there are cluster-wide policies. A pod that a policy selects by its
// labels and lets connect to nothing at all is left out: that is on purpose.
func (r *CheckReconciler) limited(ctx context.Context, t tiers, namespaces []string,
	each func(netpol.Peer, []*networkingv1.NetworkPolicy)) error {
	for _, ns := range namespaces {
		var policies networkingv1.NetworkPolicyList
		if err := r.APIReader.List(ctx, &policies, client.InNamespace(ns)); err != nil {
			return fmt.Errorf("listing the NetworkPolicies in %s: %w", ns, err)
		}
		if len(policies.Items) == 0 && t.empty() {
			continue
		}
		var namespace corev1.Namespace
		if !t.empty() {
			if err := r.APIReader.Get(ctx, client.ObjectKey{Name: ns}, &namespace); client.IgnoreNotFound(err) != nil {
				return fmt.Errorf("reading namespace %s: %w", ns, err)
			}
		}
		var pods corev1.PodList
		if err := r.APIReader.List(ctx, &pods, client.InNamespace(ns)); err != nil {
			return fmt.Errorf("listing the pods in %s: %w", ns, err)
		}
		for i := range pods.Items {
			pod := &pods.Items[i]
			if !onPodNetwork(pod) {
				continue
			}
			by := netpol.Isolating(policies.Items, pod, networkingv1.PolicyTypeEgress)
			locked := !slices.ContainsFunc(by, func(p *networkingv1.NetworkPolicy) bool { return len(p.Spec.Egress) > 0 }) &&
				slices.ContainsFunc(by, func(p *networkingv1.NetworkPolicy) bool { return !selectsAll(p) })
			if !locked && (len(by) > 0 || !t.empty()) {
				each(netpol.Peer{Pod: pod, Namespace: namespace.Labels}, by)
			}
		}
	}
	return nil
}

func usesClusterDNS(p *corev1.Pod) bool {
	return p.Spec.DNSPolicy == corev1.DNSClusterFirst || p.Spec.DNSPolicy == corev1.DNSClusterFirstWithHostNet ||
		p.Spec.DNSPolicy == ""
}

// dnsServers returns the pods behind the DNS Service and the port they
// listen on. None when the cluster has no such Service.
func (r *CheckReconciler) dnsServers(ctx context.Context) ([]netpol.Peer, netpol.Port, error) {
	port := netpol.Port{Protocol: corev1.ProtocolUDP, Numbers: []int32{53}}
	var svc corev1.Service
	for _, key := range dnsServices {
		err := r.APIReader.Get(ctx, key, &svc)
		if err == nil {
			break
		} else if client.IgnoreNotFound(err) != nil {
			return nil, port, fmt.Errorf("reading the DNS Service: %w", err)
		}
	}
	if len(svc.Spec.Selector) == 0 {
		return nil, port, nil
	}
	for _, p := range svc.Spec.Ports {
		if p.Protocol == corev1.ProtocolUDP && p.TargetPort.IntVal != 0 {
			port.Listen = append(port.Listen, p.TargetPort.IntVal)
		}
	}
	var ns corev1.Namespace
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: svc.Namespace}, &ns); err != nil {
		return nil, port, fmt.Errorf("reading the namespace of the DNS Service: %w", err)
	}
	var pods corev1.PodList
	if err := r.APIReader.List(ctx, &pods, client.InNamespace(svc.Namespace),
		client.MatchingLabelsSelector{Selector: labels.SelectorFromSet(svc.Spec.Selector)}); err != nil {
		return nil, port, fmt.Errorf("listing the DNS pods: %w", err)
	}
	var out []netpol.Peer
	for i := range pods.Items {
		if p := &pods.Items[i]; onPodNetwork(p) {
			ips := addresses(append(svc.Spec.ClusterIPs, svc.Spec.ClusterIP, p.Status.PodIP, nodeLocalDNS)...)
			out = append(out, netpol.Peer{Pod: p, Namespace: ns.Labels, IPs: ips})
			// OKD's Service names the port of its pods.
			for _, sp := range svc.Spec.Ports {
				if n := netpol.NamedPort(p, sp.TargetPort.StrVal, corev1.ProtocolUDP); sp.Protocol == corev1.ProtocolUDP &&
					n != 0 && !slices.Contains(port.Listen, n) {
					port.Listen = append(port.Listen, n)
				}
			}
		}
	}
	if len(port.Listen) == 0 {
		port.Listen = port.Numbers
	}
	port.Numbers = append(port.Numbers, port.Listen...)
	return out, port, nil
}

func addresses(in ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range in {
		if ip, err := netip.ParseAddr(s); err == nil {
			out = append(out, ip)
		}
	}
	return out
}

// blockedFromDNS returns the pods in the namespaces that may not ask any DNS
// server.
func (r *CheckReconciler) blockedFromDNS(ctx context.Context, t tiers, namespaces []string) ([]blockedPod, error) {
	servers, port, err := r.dnsServers(ctx)
	if err != nil || len(servers) == 0 {
		return nil, err
	}
	var out []blockedPod
	err = r.limited(ctx, t, namespaces, func(pod netpol.Peer, by []*networkingv1.NetworkPolicy) {
		if !usesClusterDNS(pod.Pod) {
			return
		}
		// One server that the pod can reach is enough.
		var blame []policyRef
		for _, s := range servers {
			blame = t.blame(networkingv1.PolicyTypeEgress, pod, s, port, by, netpol.EgressAllowed(by, s, port))
			if len(blame) == 0 {
				return
			}
		}
		out = append(out, blockedPod{name: pod.Pod.Namespace + "/" + pod.Pod.Name, policies: blame})
	})
	return out, err
}

// blockedFromAPI returns the pods in the namespaces that use the API but may
// not connect to any API server.
func (r *CheckReconciler) blockedFromAPI(ctx context.Context, t tiers, namespaces []string) ([]blockedPod, error) {
	var svc corev1.Service
	key := client.ObjectKey{Namespace: metav1.NamespaceDefault, Name: "kubernetes"}
	if err := r.APIReader.Get(ctx, key, &svc); err != nil {
		return nil, fmt.Errorf("reading the API's Service: %w", err)
	}
	var list discoveryv1.EndpointSliceList
	if err := r.APIReader.List(ctx, &list, client.InNamespace(key.Namespace),
		client.MatchingLabels{discoveryv1.LabelServiceName: key.Name}); err != nil {
		return nil, fmt.Errorf("listing the API's EndpointSlices: %w", err)
	}
	api, port := netpol.Peer{IPs: addresses(append(svc.Spec.ClusterIPs, svc.Spec.ClusterIP)...)}, netpol.Port{Protocol: corev1.ProtocolTCP}
	for _, p := range svc.Spec.Ports {
		port.Numbers = append(port.Numbers, p.Port)
	}
	for _, s := range list.Items {
		for _, p := range s.Ports {
			if p.Port != nil {
				port.Numbers = append(port.Numbers, *p.Port)
				port.Listen = append(port.Listen, *p.Port)
			}
		}
		for _, e := range s.Endpoints {
			api.IPs = append(api.IPs, addresses(e.Addresses...)...)
		}
	}
	if len(api.IPs) == 0 {
		return nil, errors.New("the API's Service has no address")
	}
	var out []blockedPod
	err := r.limited(ctx, t, namespaces, func(pod netpol.Peer, by []*networkingv1.NetworkPolicy) {
		if !usesAPI(pod.Pod) {
			return
		}
		blame := t.blame(networkingv1.PolicyTypeEgress, pod, api, port, by, netpol.EgressAllowed(by, api, port))
		if len(blame) > 0 {
			out = append(out, blockedPod{name: pod.Pod.Namespace + "/" + pod.Pod.Name, policies: blame})
		}
	})
	return out, err
}

// usesAPI says whether a pod probably talks to the API: it has a token of a
// ServiceAccount of its own. Every pod gets one of the account "default",
// which may do nothing.
func usesAPI(p *corev1.Pod) bool {
	return p.Spec.ServiceAccountName != "" && p.Spec.ServiceAccountName != "default" &&
		slices.ContainsFunc(p.Spec.Volumes, func(v corev1.Volume) bool {
			return v.Projected != nil && slices.ContainsFunc(v.Projected.Sources, func(s corev1.VolumeProjection) bool {
				return s.ServiceAccountToken != nil && s.ServiceAccountToken.Audience == ""
			})
		})
}

// blockedAtDNSServer returns the pods of the whole cluster that no DNS server
// lets in.
func (r *CheckReconciler) blockedAtDNSServer(ctx context.Context, t tiers) ([]blockedPod, error) {
	servers, port, err := r.dnsServers(ctx)
	if err != nil || len(servers) == 0 {
		return nil, err
	}
	var policies networkingv1.NetworkPolicyList
	if err := r.APIReader.List(ctx, &policies, client.InNamespace(servers[0].Pod.Namespace)); err != nil {
		return nil, fmt.Errorf("listing the NetworkPolicies of the DNS server: %w", err)
	}
	by := make([][]*networkingv1.NetworkPolicy, len(servers))
	for i, s := range servers {
		if by[i] = netpol.Isolating(policies.Items, s.Pod, networkingv1.PolicyTypeIngress); len(by[i]) == 0 && t.empty() {
			return nil, nil
		}
	}
	// Only now the whole cluster's pods: most clusters never get here.
	var namespaces corev1.NamespaceList
	if err := r.APIReader.List(ctx, &namespaces); err != nil {
		return nil, fmt.Errorf("listing namespaces: %w", err)
	}
	nsLabels := make(map[string]map[string]string, len(namespaces.Items))
	for _, ns := range namespaces.Items {
		nsLabels[ns.Name] = ns.Labels
	}
	var out []blockedPod
	pods := corev1.PodList{}
	for {
		if err := r.APIReader.List(ctx, &pods, client.Limit(500), client.Continue(pods.Continue)); err != nil {
			return nil, fmt.Errorf("listing pods: %w", err)
		}
		for i := range pods.Items {
			pod := &pods.Items[i]
			if !onPodNetwork(pod) || !usesClusterDNS(pod) {
				continue
			}
			from := netpol.Peer{Pod: pod, Namespace: nsLabels[pod.Namespace], IPs: addresses(pod.Status.PodIP)}
			var blame []policyRef
			for i, s := range slices.Backward(servers) {
				blame = t.blame(networkingv1.PolicyTypeIngress, s, from, port, by[i],
					netpol.IngressAllowed(by[i], s.Pod, from, port))
				if len(blame) == 0 {
					break
				}
			}
			if len(blame) > 0 {
				out = append(out, blockedPod{name: pod.Namespace + "/" + pod.Name, policies: blame})
			}
		}
		if pods.Continue == "" {
			return out, nil
		}
	}
}

// withoutOtherPolicies leaves out what policies of another kind may allow
// after all: with a cluster-wide one everything, with one in the policy's
// namespace that namespace.
func (r *CheckReconciler) withoutOtherPolicies(ctx context.Context, blocked []blockedPod) ([]blockedPod, error) {
	if len(blocked) == 0 {
		return nil, nil
	}
	known := map[string]bool{}
	for _, k := range otherPolicies {
		list := &metav1.PartialObjectMetadataList{}
		list.SetGroupVersionKind(k.gvk.GroupVersion().WithKind(k.gvk.Kind + "List"))
		if _, err := r.RESTMapper.RESTMapping(k.gvk.GroupKind(), k.gvk.Version); notServed(err) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("looking for %s: %w", k.gvk.Kind, err)
		}
		if err := r.APIReader.List(ctx, list); notServed(err) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("listing %s: %w", k.gvk.Kind, err)
		}
		if !k.namespaced && len(list.Items) > 0 {
			return nil, nil
		}
		for _, o := range list.Items {
			known[o.Namespace] = true
		}
	}
	return slices.DeleteFunc(blocked, func(b blockedPod) bool {
		ns, _, _ := strings.Cut(b.name, "/")
		return known[ns] || known[b.policies[0].namespace]
	}), nil
}
