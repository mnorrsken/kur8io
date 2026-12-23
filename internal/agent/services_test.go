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

package agent

import (
	"net/netip"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestServiceLookup(t *testing.T) {
	svc := func(name string, kind corev1.ServiceType, clusterIP, ingress string, proto corev1.Protocol) *corev1.Service {
		s := &corev1.Service{Name: name, Namespace: "infra", Spec: corev1.ServiceSpec{Type: kind, ClusterIP: clusterIP,
			Ports: []corev1.ServicePort{{Port: 53, Protocol: proto}}}}
		if ingress != "" {
			s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: ingress}}
		}
		return s
	}
	no := false
	slice := &discoveryv1.EndpointSlice{Name: "dns-1", Namespace: "infra",
		Labels: map[string]string{discoveryv1.LabelServiceName: "dns"},
		Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"10.244.0.2"}},
			{Addresses: []string{"10.244.0.3"}, Conditions: discoveryv1.EndpointConditions{Ready: &no}}}}
	c := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).
		WithObjects(svc("dns", corev1.ServiceTypeClusterIP, "10.96.0.10", "", corev1.ProtocolUDP),
			svc("web", corev1.ServiceTypeClusterIP, "10.96.0.11", "", corev1.ProtocolTCP),
			svc("syslog", corev1.ServiceTypeLoadBalancer, "10.96.0.12", "192.0.2.7", corev1.ProtocolUDP), slice).
		WithIndex(&corev1.Service{}, "spec.clusterIP", func(o client.Object) []string { return []string{o.(*corev1.Service).Spec.ClusterIP} }).
		WithIndex(&corev1.Service{}, "spec.type", func(o client.Object) []string { return []string{string(o.(*corev1.Service).Spec.Type)} }).
		Build()
	l := &ServiceLookup{}
	if _, err := l.Lookup(t.Context(), netip.MustParseAddrPort("10.96.0.10:53")); err == nil {
		t.Error("no error without the API")
	}
	l.SetReader(c)
	for addr, want := range map[string]string{
		"10.96.0.10:53": "infra/dns",
		"10.96.0.10:54": "", // Another port.
		"10.96.0.11:53": "", // TCP.
		"192.0.2.7:53":  "infra/syslog",
		"192.0.2.8:53":  "",
	} {
		got, err := l.Lookup(t.Context(), netip.MustParseAddrPort(addr))
		switch {
		case err != nil:
			t.Errorf("%s: %v", addr, err)
		case want == "" && got != nil, want != "" && (got == nil || got.Name != want):
			t.Errorf("%s: %+v; want %q", addr, got, want)
		case want == "infra/dns" && (got.Ready != 1 || len(got.Endpoints) != 2):
			t.Errorf("%s: %d ready of %v", addr, got.Ready, got.Endpoints)
		}
	}
}
