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
*/package notify

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// serviceHost matches <service>.<namespace>.svc and
// <service>.<namespace>.svc.cluster.local.
var serviceHost = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]*[a-z0-9])?)\.([a-z0-9]([-a-z0-9]*[a-z0-9])?)\.svc(\.cluster\.local)?$`)

// ServiceDialer dials in-cluster Service names through the API: it looks up
// the Service's ready endpoints in its EndpointSlices and connects to one.
// The controller runs with the node's resolver, not CoreDNS, and must not
// need kube-proxy, so neither the name nor the ClusterIP would work. Other
// hosts are dialed as usual.
type ServiceDialer struct {
	Reader client.Reader
	// Timeout per address; 3s when zero.
	Timeout time.Duration
}

// IsServiceHost reports whether host is an in-cluster Service name.
func IsServiceHost(host string) bool { return serviceHost.MatchString(host) }

// DialContext connects to addr.
func (d *ServiceDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	nd := net.Dialer{Timeout: timeout}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	m := serviceHost.FindStringSubmatch(host)
	if m == nil {
		return nd.DialContext(ctx, network, addr)
	}
	addrs, err := d.endpoints(ctx, m[3], m[1], port)
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, a := range addrs {
		conn, err := nd.DialContext(ctx, network, a)
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
	}
	return nil, fmt.Errorf("service %s/%s: %w", m[3], m[1], errors.Join(errs...))
}

// endpoints returns the ready addresses (ip:port) behind a Service port.
func (d *ServiceDialer) endpoints(ctx context.Context, ns, name, port string) ([]string, error) {
	num, err := strconv.Atoi(port)
	if err != nil {
		return nil, fmt.Errorf("port %q is not a number", port)
	}
	var svc corev1.Service
	if err := d.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &svc); err != nil {
		return nil, fmt.Errorf("reading service %s/%s: %w", ns, name, err)
	}
	portName, found := "", false
	for _, p := range svc.Spec.Ports {
		if int(p.Port) == num && (p.Protocol == "" || p.Protocol == corev1.ProtocolTCP) {
			portName, found = p.Name, true
			break
		}
	}
	if !found {
		return nil, fmt.Errorf("service %s/%s has no TCP port %d", ns, name, num)
	}
	var slices discoveryv1.EndpointSliceList
	if err := d.Reader.List(ctx, &slices, client.InNamespace(ns),
		client.MatchingLabels{discoveryv1.LabelServiceName: name}); err != nil {
		return nil, fmt.Errorf("listing endpoints of %s/%s: %w", ns, name, err)
	}
	var out []string
	for _, s := range slices.Items {
		target := int32(0)
		for _, p := range s.Ports {
			if p.Port != nil && ptrString(p.Name) == portName {
				target = *p.Port
			}
		}
		if target == 0 {
			continue
		}
		for _, e := range s.Endpoints {
			if e.Conditions.Ready != nil && !*e.Conditions.Ready {
				continue
			}
			for _, a := range e.Addresses {
				out = append(out, net.JoinHostPort(a, strconv.Itoa(int(target))))
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("service %s/%s has no ready endpoints for port %d", ns, name, num)
	}
	return out, nil
}

func ptrString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// NewHTTPClient returns a client that reaches Service names through the API
// and other hosts directly or through the proxy from the environment.
func NewHTTPClient(reader client.Reader) *http.Client {
	d := &ServiceDialer{Reader: reader}
	return &http.Client{
		Timeout: DefaultTimeout,
		Transport: &http.Transport{
			DialContext: d.DialContext,
			Proxy: func(r *http.Request) (*url.URL, error) {
				if IsServiceHost(r.URL.Hostname()) {
					return nil, nil
				}
				return http.ProxyFromEnvironment(r)
			},
			TLSHandshakeTimeout: DefaultTimeout,
			DisableKeepAlives:   true,
		},
	}
}
