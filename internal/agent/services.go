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
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/mnorrsken/kur8io/internal/agent/conntrack"
)

// ServiceLookup finds the Service at an address, for the stale connection
// tracking entries. It asks the API for just that one instead of keeping
// every Service of the cluster on every node.
type ServiceLookup struct {
	mu     sync.Mutex
	reader client.Reader
}

// SetReader sets the API client; nil while the API is not available.
func (l *ServiceLookup) SetReader(r client.Reader) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reader = r
}

// Lookup returns the Service with a UDP port at addr, its cluster address or
// a load balancer's; nil when there is none.
func (l *ServiceLookup) Lookup(ctx context.Context, addr netip.AddrPort) (*conntrack.Service, error) {
	l.mu.Lock()
	r := l.reader
	l.mu.Unlock()
	if r == nil {
		return nil, errors.New("the API is not available")
	}
	svc, err := serviceAt(ctx, r, addr)
	if svc == nil || err != nil {
		return nil, err
	}
	var list discoveryv1.EndpointSliceList
	if err := r.List(ctx, &list, client.InNamespace(svc.Namespace),
		client.MatchingLabels{discoveryv1.LabelServiceName: svc.Name}); err != nil {
		return nil, fmt.Errorf("listing the EndpointSlices of %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	out := &conntrack.Service{Name: svc.Namespace + "/" + svc.Name}
	for _, s := range list.Items {
		for _, e := range s.Endpoints {
			if e.Conditions.Ready == nil || *e.Conditions.Ready {
				out.Ready++
			}
			for _, a := range e.Addresses {
				if ip, err := netip.ParseAddr(a); err == nil {
					out.Endpoints = append(out.Endpoints, ip.Unmap())
				}
			}
		}
	}
	return out, nil
}

func serviceAt(ctx context.Context, r client.Reader, addr netip.AddrPort) (*corev1.Service, error) {
	udp := func(s *corev1.Service) bool {
		return slices.ContainsFunc(s.Spec.Ports, func(p corev1.ServicePort) bool {
			return p.Protocol == corev1.ProtocolUDP && p.Port == int32(addr.Port())
		})
	}
	ip := addr.Addr().String()
	var list corev1.ServiceList
	if err := r.List(ctx, &list, client.MatchingFields{"spec.clusterIP": ip}); err != nil {
		return nil, fmt.Errorf("finding the Service with the address %s: %w", ip, err)
	}
	for i := range list.Items {
		if udp(&list.Items[i]) {
			return &list.Items[i], nil
		}
	}
	if len(list.Items) > 0 {
		return nil, nil
	}
	if err := r.List(ctx, &list, client.MatchingFields{"spec.type": string(corev1.ServiceTypeLoadBalancer)}); err != nil {
		return nil, fmt.Errorf("finding the load balancer with the address %s: %w", ip, err)
	}
	for i := range list.Items {
		s := &list.Items[i]
		if udp(s) && slices.ContainsFunc(s.Status.LoadBalancer.Ingress, func(in corev1.LoadBalancerIngress) bool {
			return in.IP == ip
		}) {
			return s, nil
		}
	}
	return nil, nil
}
