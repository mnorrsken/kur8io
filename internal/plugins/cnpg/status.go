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

package cnpg

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/mnorrsken/kur8io/internal/netpol"
)

const (
	// statusPort is the instance manager's port in every instance's pod.
	statusPort = 8000
	// statusTimeout bounds one request to it, and maxStatus its answer.
	statusTimeout = 5 * time.Second
	maxStatus     = 4 << 20
	// maxPolicies caps how many NetworkPolicies an error names.
	maxPolicies = 5
)

// cluster is what the plugin reads of a CloudNativePG Cluster.
type cluster struct {
	metav1.ObjectMeta `json:"metadata"`

	Spec struct {
		Instances int `json:"instances"`
		// Replica is set on a cluster that follows another one.
		Replica *struct {
			Self    string `json:"self"`
			Primary string `json:"primary"`
			Enabled *bool  `json:"enabled"`
		} `json:"replica"`
	} `json:"spec"`
	Status struct {
		Phase          string `json:"phase"`
		PhaseReason    string `json:"phaseReason"`
		ReadyInstances int    `json:"readyInstances"`
		CurrentPrimary string `json:"currentPrimary"`
		TargetPrimary  string `json:"targetPrimary"`
		// CurrentPrimaryTimestamp is when CurrentPrimary became the primary.
		CurrentPrimaryTimestamp string             `json:"currentPrimaryTimestamp"`
		SystemID                string             `json:"systemID"`
		Conditions              []metav1.Condition `json:"conditions"`
		DivergedInstances       map[string]struct {
			TimelineID        int    `json:"timeLineID"`
			PrimaryTimelineID int    `json:"primaryTimeLineID"`
			ForkLSN           string `json:"forkLSN"`
			ReplayLSN         string `json:"replayLSN"`
		} `json:"divergedInstances"`
	} `json:"status"`
}

func toCluster(obj map[string]any) (*cluster, error) {
	c := &cluster{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj, c); err != nil {
		return nil, fmt.Errorf("reading the Cluster: %w", err)
	}
	return c, nil
}

// off says why nobody expects the cluster to be repaired now: it sleeps, or
// a human told the operator to leave it alone.
func (c *cluster) off() string {
	switch {
	case c.DeletionTimestamp != nil:
		return "the cluster is being deleted"
	case c.Annotations["cnpg.io/hibernation"] == "on":
		return "the cluster is hibernated"
	case c.Annotations["cnpg.io/reconciliationLoop"] == "disabled":
		return "reconciliation of the cluster is disabled"
	}
	return ""
}

// follows reports whether the cluster is a replica of another cluster.
func (c *cluster) follows() bool {
	r := c.Spec.Replica
	if r == nil {
		return false
	}
	if r.Enabled != nil {
		return *r.Enabled
	}
	self := r.Self
	if self == "" {
		self = c.Name
	}
	return r.Primary != self
}

// fenced reports whether the instance is fenced, and whether all are. An
// annotation nobody can read counts as a fence on all.
func (c *cluster) fenced(name string) (one, all bool) {
	raw := c.Annotations["cnpg.io/fencedInstances"]
	if raw == "" {
		return false, false
	}
	var names []string
	if json.Unmarshal([]byte(raw), &names) != nil || slices.Contains(names, "*") {
		return true, true
	}
	return slices.Contains(names, name), false
}

func (c *cluster) condition(typ string) *metav1.Condition {
	for i := range c.Status.Conditions {
		if c.Status.Conditions[i].Type == typ {
			return &c.Status.Conditions[i]
		}
	}
	return nil
}

// pgStatus is what an instance manager says about its server.
type pgStatus struct {
	CurrentLSN  string `json:"currentLsn"`
	ReceivedLSN string `json:"receivedLsn"`
	ReplayLSN   string `json:"replayLsn"`
	SystemID    string `json:"systemID"`
	IsPrimary   bool   `json:"isPrimary"`
	Paused      bool   `json:"replayPaused"`
	Rewinding   bool   `json:"isPgRewindRunning"`
	// MightBeUnavailable is true when the server may not answer for a good
	// reason, such as a restart.
	MightBeUnavailable bool   `json:"mightBeUnavailable"`
	Version            string `json:"instanceManagerVersion"`
	Upgrading          bool   `json:"isInstanceManagerUpgrading"`
	Replication        []struct {
		Name  string `json:"applicationName"`
		State string `json:"state"`
	} `json:"replicationInfo"`
	Divergence *struct {
		ForkLSN   string `json:"forkLSN"`
		ReplayLSN string `json:"replayLSN"`
	} `json:"divergence"`
}

// follower reports whether the instance gets WAL from this primary. A state
// of backup or startup is a copy being made.
func (s *pgStatus) follower(name string) bool {
	for _, r := range s.Replication {
		if r.Name == name && (r.State == "streaming" || r.State == "catchup") {
			return true
		}
	}
	return false
}

// downError: the instance manager answers, and the server does not.
type downError struct{ msg string }

func (e *downError) Error() string { return "the server is down: " + e.msg }

// statusClient reads the instance managers. Their certificate is signed by
// the cluster's own CA, which is in a Secret; the plugin may not read
// Secrets, so it does not check the certificate. The answer holds no
// credentials, and the CloudNativePG operator still refuses to rebuild a
// primary by its own records.
var statusClient = &http.Client{Timeout: statusTimeout, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true,
	TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}}}

func statusURL(pod *corev1.Pod) string {
	scheme, port := "https", statusPort
	for _, c := range pod.Spec.Containers {
		if c.Name == container && c.ReadinessProbe != nil && c.ReadinessProbe.HTTPGet != nil &&
			c.ReadinessProbe.HTTPGet.Scheme == corev1.URISchemeHTTP {
			scheme = "http"
		}
	}
	return scheme + "://" + net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(port)) + "/pg/status"
}

func (p *Plugin) status(ctx context.Context, pod *corev1.Pod) (*pgStatus, error) {
	if pod.Status.PodIP == "" {
		return nil, fmt.Errorf("pod %s has no address", pod.Name)
	}
	url := statusURL(pod)
	if p.StatusURL != nil {
		url = p.StatusURL(pod)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := statusClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking instance %s from %s: %w; %s", pod.Name, p.here(), err, p.policies(ctx, pod))
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxStatus))
	if err != nil {
		return nil, fmt.Errorf("asking instance %s: %w", pod.Name, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusInternalServerError:
		return nil, &downError{msg: text(string(body))}
	default:
		return nil, fmt.Errorf("instance %s answered status %d", pod.Name, resp.StatusCode)
	}
	s := &pgStatus{}
	if err := json.Unmarshal(body, s); err != nil {
		return nil, fmt.Errorf("reading the status of instance %s: %w", pod.Name, err)
	}
	return s, nil
}

// here names the node the plugin asks from.
func (p *Plugin) here() string {
	switch {
	case p.Node == "":
		return "this node"
	case p.NodeIP == "":
		return "node " + p.Node
	}
	return "node " + p.Node + " (" + p.NodeIP + ")"
}

// policies says whether NetworkPolicies may be what keeps the plugin from an
// instance's status page. It only names them: other kinds of policies and
// firewalls can do the same, and networks differ in how they see a node.
func (p *Plugin) policies(ctx context.Context, pod *corev1.Pod) string {
	list, err := p.Kube.NetworkingV1().NetworkPolicies(pod.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "the NetworkPolicies cannot be read: " + err.Error()
	}
	by := netpol.Isolating(list.Items, pod, networkingv1.PolicyTypeIngress)
	if len(by) == 0 {
		return "no NetworkPolicy limits who may connect to it"
	}
	names := make([]string, 0, maxPolicies)
	for _, x := range by[:min(len(by), maxPolicies)] {
		names = append(names, x.Name)
	}
	named := strings.Join(names, ", ")
	if more := len(by) - len(names); more > 0 {
		named += fmt.Sprintf(" and %d more", more)
	}
	from := netpol.Peer{}
	if ip, err := netip.ParseAddr(p.NodeIP); err == nil {
		from.IPs = []netip.Addr{ip}
	}
	if netpol.IngressAllowed(by, pod, from, netpol.Port{Protocol: corev1.ProtocolTCP, Numbers: []int32{statusPort}}) {
		return fmt.Sprintf("NetworkPolicies that limit who may connect to it: %s; they seem to allow this node, but some "+
			"networks do not apply addresses to nodes", named)
	}
	return fmt.Sprintf("NetworkPolicies that limit who may connect to it: %s; none allows this node on port %d", named, statusPort)
}

// lsn parses a place in the WAL, such as 0/6000060.
func lsn(s string) (uint64, bool) {
	hi, lo, ok := strings.Cut(s, "/")
	if !ok {
		return 0, false
	}
	h, err1 := strconv.ParseUint(hi, 16, 32)
	l, err2 := strconv.ParseUint(lo, 16, 32)
	return h<<32 | l, err1 == nil && err2 == nil
}

// past reports whether a is a later place in the WAL than b.
func past(a, b string) bool {
	x, ok1 := lsn(a)
	y, ok2 := lsn(b)
	return ok1 && ok2 && x > y
}
