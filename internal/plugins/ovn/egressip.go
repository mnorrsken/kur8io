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

package ovn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

const (
	// annotationPrimary has the node's address and network that OVN uses.
	annotationPrimary = "k8s.ovn.org/node-primary-ifaddr"
	// labelUserNetwork marks a namespace whose pods are on a network of
	// their own. OVN does EgressIPs differently there.
	labelUserNetwork = "k8s.ovn.org/primary-user-defined-network"
	// idName and idOwner are the external IDs that say what a row is for.
	idName  = "k8s.ovn.org/name"
	idOwner = "k8s.ovn.org/owner-type"
	// ownerEgressIP is idOwner of the rows of an EgressIP.
	ownerEgressIP = "EgressIP"
	// reroutePriority is that of the policy that sends a pod's traffic to
	// its egress node.
	reroutePriority = 100
	// settled is how old a pod must be before its rows are expected.
	settled = 2 * time.Minute
	// maxNamed caps the pods named in a result.
	maxNamed = 10
	// pageSize is how many objects one API call returns.
	pageSize = 500
)

var egressIPs = schema.GroupVersionResource{Group: "k8s.ovn.org", Version: "v1", Resource: "egressips"}

// egressIP is the part of an EgressIP that the probe reads.
type egressIP struct {
	metav1.ObjectMeta `json:"metadata"`

	Spec struct {
		NamespaceSelector metav1.LabelSelector `json:"namespaceSelector"`
		PodSelector       metav1.LabelSelector `json:"podSelector"`
	} `json:"spec"`
	Status struct {
		Items []struct {
			Node     string `json:"node"`
			EgressIP string `json:"egressIP"`
		} `json:"items"`
	} `json:"status"`
}

// expected is one row that the northbound database must have for a pod.
type expected struct {
	// pod is namespace/name.
	pod string
	ip  netip.Addr
	// names are the EgressIPs that select the pod. OVN serves it with one of
	// them, and which one is not defined.
	names []string
	// address is the EgressIP's address on this node, for a translation;
	// invalid for a policy.
	address netip.Addr
}

// egressIPProbe compares the EgressIPs that the API calls assigned with what
// OVN has on this node: for each pod here the policy that sends its traffic
// to the egress node, and for each address hosted here the translation of
// every pod that uses it.
func (p *Plugin) egressIPProbe(ctx context.Context, _ sdk.ProbeRequest) (sdk.Result, error) {
	missing, checked, err := p.lookTwice(ctx, p.missingEgress)
	if err != nil {
		return sdk.Result{}, err
	}
	pods, names, parts := map[string]bool{}, map[string]bool{}, map[string]bool{}
	leaving := map[string]bool{}
	for _, m := range missing {
		pods[m.pod] = true
		parts[m.part] = true
		for _, n := range m.names {
			names[n] = true
		}
		if m.leaves {
			leaving[m.pod] = true
		}
	}
	list := sorted(pods)
	v := map[string]any{"checked": checked, "podCount": len(list), "pods": first(list),
		"egressIPs": first(sorted(names)), "missing": sorted(parts),
		"nodeAddressCount": len(leaving)}
	if len(list) == 0 {
		return sdk.Result{OK: true, Values: v}, nil
	}
	return sdk.Result{Error: fmt.Sprintf("OVN on this node lacks the EgressIP %s of %d pods",
		strings.Join(v["missing"].([]string), " and "), len(list)), Values: v}, nil
}

// finding is something that OVN's database lacks for a pod, or has for one
// that is gone.
type finding struct {
	pod, part string
	names     []string
	// leaves: the pod's traffic leaves with the node's own address.
	leaves bool
}

func (f finding) key() string { return f.part + " " + f.pod }

// lookTwice runs look and, when it finds something, runs it again a moment
// later: the API and the database are not read at the same time, and a pod
// may come or go in between. Only what both runs find counts.
func (p *Plugin) lookTwice(ctx context.Context, look func(context.Context) ([]finding, int, error)) ([]finding, int, error) {
	before, checked, err := look(ctx)
	if err != nil || len(before) == 0 {
		return nil, checked, err
	}
	select {
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	case <-time.After(p.Recheck):
	}
	after, checked, err := look(ctx)
	if err != nil {
		return nil, 0, err
	}
	keys := map[string]bool{}
	for _, f := range before {
		keys[f.key()] = true
	}
	return slices.DeleteFunc(after, func(f finding) bool { return !keys[f.key()] }), checked, nil
}

// The two rows an EgressIP needs.
const (
	partPolicy = "policy"
	partSNAT   = "address translation"
)

func (p *Plugin) missingEgress(ctx context.Context) ([]finding, int, error) {
	policies, translations, err := p.expectedRows(ctx)
	if err != nil || len(policies)+len(translations) == 0 {
		return nil, 0, err
	}
	rows, err := readRows(ctx, p.Northbound,
		table{name: "Logical_Router_Policy", where: []any{[]any{"priority", "==", reroutePriority}},
			columns: []string{"match", columnIDs}},
		table{name: "NAT", where: []any{[]any{"type", "==", "snat"}},
			columns: []string{"external_ip", "logical_ip", columnIDs}})
	if err != nil {
		return nil, 0, err
	}
	// policy is by EgressIP, pod and match; snat by both addresses. plain are
	// the translations to the node's own address.
	policy, snat := map[string]bool{}, map[string]bool{}
	var plain []netip.Prefix
	for _, r := range rows[0] {
		if ids := r.pairs(columnIDs); ids[idOwner] == ownerEgressIP {
			policy[ids[idName]+" "+r.text("match")] = true
		}
	}
	for _, r := range rows[1] {
		ip, to := r.text("logical_ip"), r.text("external_ip")
		if r.pairs(columnIDs)[idOwner] == ownerEgressIP {
			snat[ip+" "+to] = true
		} else if net, ok := prefix(ip); ok {
			plain = append(plain, net)
		}
	}

	// What lacks a row leaves with the node's address where OVN still has the
	// translation to that; else it does not leave at all.
	leaves := func(ip netip.Addr) bool {
		return slices.ContainsFunc(plain, func(n netip.Prefix) bool { return n.Contains(ip) })
	}
	var out []finding
	for _, e := range policies {
		family := "ip4"
		if e.ip.Is6() {
			family = "ip6"
		}
		match := fmt.Sprintf("%s.src == %s", family, e.ip)
		if !slices.ContainsFunc(e.names, func(n string) bool { return policy[n+"_"+e.pod+" "+match] }) {
			out = append(out, finding{pod: e.pod, part: partPolicy, names: e.names, leaves: leaves(e.ip)})
		}
	}
	for _, e := range translations {
		if !snat[e.ip.String()+" "+e.address.String()] {
			out = append(out, finding{pod: e.pod, part: partSNAT, names: e.names, leaves: leaves(e.ip)})
		}
	}
	return out, len(policies) + len(translations), nil
}

// prefix parses an address or a network.
func prefix(s string) (netip.Prefix, bool) {
	if ip, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(ip, ip.BitLen()), true
	}
	n, err := netip.ParsePrefix(s)
	return n, err == nil
}

// expectedRows works out from the API which rows this node's database needs:
// policies for the pods on this node, and translations for the pods anywhere
// that leave through an address on this node.
func (p *Plugin) expectedRows(ctx context.Context) (policies, translations []expected, err error) {
	if p.Kube == nil || p.Dynamic == nil {
		return nil, nil, errors.New("no access to the API")
	}
	all, err := p.listEgressIPs(ctx)
	if err != nil || len(all) == 0 {
		return nil, nil, err
	}
	primary, err := p.primaryNetworks(ctx)
	if err != nil {
		return nil, nil, err
	}
	namespaces, err := p.namespaces(ctx)
	if err != nil {
		return nil, nil, err
	}
	local, err := p.pods(ctx, metav1.NamespaceAll, p.Node)
	if err != nil {
		return nil, nil, err
	}
	hosted := func(a assigned) bool { return a.node == p.Node && within(primary, a.ip) }
	for i := range namespaces {
		ns := &namespaces[i]
		if _, own := ns.Labels[labelUserNetwork]; own {
			continue
		}
		matching := slices.DeleteFunc(slices.Clone(all), func(e *selected) bool { return !e.namespaces.Matches(labels.Set(ns.Labels)) })
		if len(matching) == 0 {
			continue
		}
		pods := slices.DeleteFunc(slices.Clone(local), func(pod corev1.Pod) bool { return pod.Namespace != ns.Name })
		if slices.ContainsFunc(matching, func(e *selected) bool { return slices.ContainsFunc(e.addresses, hosted) }) {
			// Pods on every node leave through this one.
			if pods, err = p.pods(ctx, ns.Name, ""); err != nil {
				return nil, nil, err
			}
		}
		for i := range pods {
			if p.onNetwork(&pods[i]) {
				pol, tr := p.podRows(&pods[i], matching, hosted)
				policies, translations = append(policies, pol...), append(translations, tr...)
			}
		}
	}
	return policies, translations, nil
}

// podRows is expectedRows for one pod, with the EgressIPs of its namespace.
func (p *Plugin) podRows(pod *corev1.Pod, matching []*selected, hosted func(assigned) bool) (policies, translations []expected) {
	var names []string
	var addresses []assigned
	for _, e := range matching {
		if e.pods.Matches(labels.Set(pod.Labels)) {
			names = append(names, e.name)
			addresses = append(addresses, e.addresses...)
		}
	}
	key := pod.Namespace + "/" + pod.Name
	for _, podIP := range pod.Status.PodIPs {
		ip, err := netip.ParseAddr(podIP.IP)
		same := func(a assigned) bool { return a.ip.Is6() == ip.Is6() }
		if err != nil || !slices.ContainsFunc(addresses, same) {
			continue
		}
		if pod.Spec.NodeName == p.Node {
			policies = append(policies, expected{pod: key, ip: ip, names: names})
		}
		if len(names) > 1 {
			// Which EgressIP serves the pod is not defined, so none of the
			// translations can be called missing.
			continue
		}
		for _, a := range addresses {
			if same(a) && hosted(a) {
				translations = append(translations, expected{pod: key, ip: ip, names: names, address: a.ip})
			}
		}
	}
	return policies, translations
}

type assigned struct {
	node string
	ip   netip.Addr
}

// selected is an EgressIP with at least one assigned address.
type selected struct {
	name             string
	namespaces, pods labels.Selector
	addresses        []assigned
}

// listEgressIPs returns the EgressIPs that have an address. Without one, the
// rule networking-egressip-not-assigned reports it.
func (p *Plugin) listEgressIPs(ctx context.Context) ([]*selected, error) {
	var out []*selected
	opts := metav1.ListOptions{Limit: pageSize}
	for {
		list, err := p.Dynamic.Resource(egressIPs).List(ctx, opts)
		if apierrors.IsNotFound(err) {
			return nil, nil
		} else if err != nil {
			return nil, fmt.Errorf("listing EgressIPs: %w", err)
		}
		for i := range list.Items {
			var e egressIP
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &e); err != nil {
				return nil, fmt.Errorf("reading EgressIP %s: %w", list.Items[i].GetName(), err)
			}
			s := &selected{name: e.Name}
			for _, a := range e.Status.Items {
				if ip, err := netip.ParseAddr(a.EgressIP); err == nil {
					s.addresses = append(s.addresses, assigned{node: a.Node, ip: ip})
				}
			}
			var err1, err2 error
			s.namespaces, err1 = metav1.LabelSelectorAsSelector(&e.Spec.NamespaceSelector)
			s.pods, err2 = metav1.LabelSelectorAsSelector(&e.Spec.PodSelector)
			// OVN ignores one with a selector that is not valid.
			if len(s.addresses) > 0 && err1 == nil && err2 == nil {
				out = append(out, s)
			}
		}
		if opts.Continue = list.GetContinue(); opts.Continue == "" {
			return out, nil
		}
	}
}

// primaryNetworks returns the networks on which OVN itself holds this node's
// EgressIPs. An address on another network card is translated by the node's
// kernel, which this probe does not see.
func (p *Plugin) primaryNetworks(ctx context.Context) ([]netip.Prefix, error) {
	node, err := p.Kube.CoreV1().Nodes().Get(ctx, p.Node, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading node %s: %w", p.Node, err)
	}
	var a struct{ IPv4, IPv6 string }
	if err := json.Unmarshal([]byte(node.Annotations[annotationPrimary]), &a); err != nil {
		return nil, fmt.Errorf("annotation %s of node %s: %w", annotationPrimary, p.Node, err)
	}
	var out []netip.Prefix
	for _, s := range []string{a.IPv4, a.IPv6} {
		if n, err := netip.ParsePrefix(s); err == nil {
			out = append(out, n)
		}
	}
	return out, nil
}

func within(networks []netip.Prefix, ip netip.Addr) bool {
	return slices.ContainsFunc(networks, func(n netip.Prefix) bool { return n.Contains(ip) })
}

func (p *Plugin) namespaces(ctx context.Context) ([]corev1.Namespace, error) {
	var out []corev1.Namespace
	opts := metav1.ListOptions{Limit: pageSize}
	for {
		list, err := p.Kube.CoreV1().Namespaces().List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("listing namespaces: %w", err)
		}
		out = append(out, list.Items...)
		if opts.Continue = list.Continue; opts.Continue == "" {
			return out, nil
		}
	}
}

// pods lists the pods of a namespace, or of all, and of one node, or of all.
func (p *Plugin) pods(ctx context.Context, namespace, node string) ([]corev1.Pod, error) {
	opts := metav1.ListOptions{Limit: pageSize}
	if node != "" {
		opts.FieldSelector = fields.OneTermEqualSelector("spec.nodeName", node).String()
	}
	var out []corev1.Pod
	for {
		list, err := p.Kube.CoreV1().Pods(namespace).List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("listing pods: %w", err)
		}
		for i := range list.Items {
			out = append(out, trim(&list.Items[i]))
		}
		if opts.Continue = list.Continue; opts.Continue == "" {
			return out, nil
		}
	}
}

// trim keeps what the probes read of a pod, so that a namespace with
// thousands of them does not fill the plugin's memory.
func trim(p *corev1.Pod) corev1.Pod {
	var out corev1.Pod
	out.Namespace, out.Name, out.Labels, out.DeletionTimestamp = p.Namespace, p.Name, p.Labels, p.DeletionTimestamp
	out.Spec.NodeName, out.Spec.HostNetwork = p.Spec.NodeName, p.Spec.HostNetwork
	out.Status.Phase, out.Status.StartTime, out.Status.PodIPs = p.Status.Phase, p.Status.StartTime, p.Status.PodIPs
	return out
}

// onNetwork says whether OVN must have rows for the pod: it runs on the pod
// network, and not only since a moment ago.
func (p *Plugin) onNetwork(pod *corev1.Pod) bool {
	return !pod.Spec.HostNetwork && pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning &&
		pod.Status.StartTime != nil && p.now().Sub(pod.Status.StartTime.Time) > settled
}

// sorted returns the set as a list, never nil: a rule reads it as a list.
func sorted(set map[string]bool) []string {
	out := slices.AppendSeq(make([]string, 0, len(set)), maps.Keys(set))
	slices.Sort(out)
	return out
}

func first(list []string) []string { return list[:min(len(list), maxNamed)] }
