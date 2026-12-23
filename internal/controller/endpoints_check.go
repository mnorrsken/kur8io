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
	"context"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/endpointprobe"
	"github.com/mnorrsken/kur8io/internal/engine"
	"github.com/mnorrsken/kur8io/internal/incident"
	"github.com/mnorrsken/kur8io/internal/metrics"
)

const (
	// maxEndpoints caps how many endpoints one Endpoints-source check probes
	// per run.
	maxEndpoints = 256
	// endpointProbes is how many endpoints are probed at the same time.
	endpointProbes = 16
	// defaultEndpointTimeout is the timeout when the check leaves it out.
	defaultEndpointTimeout = 2 * time.Second
	kindPod                = "Pod"
	kindNode               = "Node"
)

// endpoint is one ready endpoint of the Service and what it is probed on.
type endpoint struct {
	target  kur8iov1alpha1.Target
	node    string
	pod     string
	address string
	udp     bool
}

// runEndpoints probes every ready endpoint of the check's Service, by its
// own address, and writes the observations to incidents. Endpoints that
// are not ready are left out: they are not served by the Service, and other
// checks see why.
func (r *CheckReconciler) runEndpoints(ctx context.Context, chk *kur8iov1alpha1.Check,
	now time.Time) (kur8iov1alpha1.CheckResult, error) {
	src := chk.Spec.Source.Endpoints
	var list discoveryv1.EndpointSliceList
	if err := r.APIReader.List(ctx, &list, client.InNamespace(src.Namespace),
		client.MatchingLabels{discoveryv1.LabelServiceName: src.Name}); err != nil {
		return kur8iov1alpha1.CheckError, fmt.Errorf("listing EndpointSlices of %s/%s: %w", src.Namespace, src.Name, err)
	}
	eps := readyEndpoints(list.Items, src.Port)
	complete := len(eps) <= maxEndpoints
	if !complete {
		eps = eps[:maxEndpoints]
	}

	probe := r.ProbeEndpoint
	if probe == nil {
		probe = probeEndpoint
	}
	results := make([]map[string]any, len(eps))
	var wg sync.WaitGroup
	sem := make(chan struct{}, endpointProbes)
	for i := range eps {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			res := probe(ctx, eps[i].address, eps[i].udp, src)
			res["pod"], res["node"] = eps[i].pod, eps[i].node
			results[i] = res
		})
	}
	wg.Wait()

	obs := make([]incident.Observation, 0, len(eps))
	var firstErr error
	errCount := 0
	for i := range eps {
		o := incident.Observation{Target: eps[i].target, NodeName: eps[i].node}
		vars := map[string]any{varResult: results[i]}
		o.Fault, o.Err = r.Engine.EvalBool(ctx, engine.KindCheckEndpoints, string(chk.Spec.FaultWhen), vars)
		if o.Err == nil && o.Fault {
			for _, ev := range chk.Spec.Evidence {
				val, err := r.Engine.EvalEvidence(ctx, engine.KindCheckEndpoints, string(ev.Expression), vars)
				if err != nil {
					val = engine.Truncate("<error: " + err.Error() + ">")
				}
				o.Evidence = append(o.Evidence, kur8iov1alpha1.EvidenceEntry{Name: ev.Name, Value: val})
			}
		}
		if o.Err != nil {
			errCount++
			if firstErr == nil {
				firstErr = o.Err
			}
		}
		obs = append(obs, o)
	}
	if err := incident.Apply(ctx, r.Client, now, chk, obs, complete); err != nil {
		return kur8iov1alpha1.CheckError, err
	}
	if errCount > 0 {
		metrics.CheckEvaluationErrors.WithLabelValues(chk.Name).Add(float64(errCount))
		if r.Recorder != nil {
			r.Recorder.Eventf(chk, nil, corev1.EventTypeWarning, EventEvaluationFailed, "Evaluate",
				"faultWhen failed on %d of %d endpoints, first: %s", errCount, len(eps), cut(firstErr.Error(), 512))
		}
	}
	return summarize(obs), nil
}

// readyEndpoints returns the ready, not terminating endpoints that have the
// named port, one per target: a dual-stack Service lists a Pod in an IPv4
// and an IPv6 slice, and the first one found is probed.
func readyEndpoints(slices []discoveryv1.EndpointSlice, portName string) []endpoint {
	seen := map[string]bool{}
	var out []endpoint
	for i := range slices {
		s := &slices[i]
		var port *discoveryv1.EndpointPort
		for j := range s.Ports {
			if p := &s.Ports[j]; p.Name != nil && *p.Name == portName && p.Port != nil {
				port = p
				break
			}
		}
		if port == nil {
			continue
		}
		udp := port.Protocol != nil && *port.Protocol == corev1.ProtocolUDP
		for j := range s.Endpoints {
			e := &s.Endpoints[j]
			c := e.Conditions
			if (c.Ready != nil && !*c.Ready) || (c.Terminating != nil && *c.Terminating) || len(e.Addresses) == 0 {
				continue
			}
			addr := net.JoinHostPort(e.Addresses[0], strconv.Itoa(int(*port.Port)))
			ep := endpoint{address: addr, udp: udp,
				target: kur8iov1alpha1.Target{Kind: "Endpoint", Namespace: s.Namespace, Name: e.Addresses[0]}}
			if e.NodeName != nil {
				ep.node = *e.NodeName
			}
			if ref := e.TargetRef; ref != nil && ref.Kind == kindPod {
				ep.pod = ref.Name
				ep.target = kur8iov1alpha1.Target{Kind: kindPod, Namespace: ref.Namespace, Name: ref.Name}
			}
			key := ep.target.Kind + "/" + ep.target.Namespace + "/" + ep.target.Name
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, ep)
		}
	}
	return out
}

func probeEndpoint(ctx context.Context, address string, udp bool, src *kur8iov1alpha1.EndpointsSource) map[string]any {
	timeout := src.Timeout.Duration
	if timeout <= 0 {
		timeout = defaultEndpointTimeout
	}
	return endpointprobe.DNS(ctx, address, udp, src.DNSNames, timeout)
}
