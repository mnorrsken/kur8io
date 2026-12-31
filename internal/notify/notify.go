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
*/ // Package notify announces Undiagnosed incidents through a webhook or
// Alertmanager.
package notify

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// Version of the webhook payload.
const Version = "kur8io.nlforge.se/v1alpha1"

// Statuses of a notice.
const (
	StatusUndiagnosed = "undiagnosed"
	StatusHeld        = "held"
	StatusResolved    = "resolved"
)

// Alert names: an Undiagnosed incident, and a remediation the safety gate
// has held for too long. An incident that is critical or info adds that to
// the name, see alertName.
const (
	AlertName     = "KuratioUndiagnosed"
	AlertNameHeld = "KuratioRemediationHeld"
)

// DefaultTimeout bounds one delivery.
const DefaultTimeout = 10 * time.Second

// Notice is one announcement about an incident.
type Notice struct {
	Status   string
	Incident *kur8iov1alpha1.KuratioIncident
	// Since is when the Undiagnosed episode began, or when the held
	// remediation was created.
	Since time.Time
	// Remediation is set for a notice about a held remediation, and so are
	// Reason and Message: the gate's reason and findings.
	Remediation string
	Reason      string
	Message     string
	// Group is the incident's group, if known.
	Group string
	// Incidents are all that wait for the held remediation, and Severity is
	// their highest. Without a Severity the incident's own counts.
	Incidents []string
	Severity  kur8iov1alpha1.Severity
	// CheckDescription says in plain words what is wrong, and for a held
	// remediation RunbookDescription what it does. Empty if the rule has none.
	CheckDescription   string
	RunbookDescription string
}

func (n Notice) severity() kur8iov1alpha1.Severity {
	return cmp.Or(n.Severity, n.Incident.Status.Severity).OrDefault()
}

// Sender delivers notices over HTTP.
type Sender struct {
	Client *http.Client
}

// Payload is the JSON body of a webhook notice.
type Payload struct {
	Version     string                         `json:"version"`
	Status      string                         `json:"status"`
	Incident    string                         `json:"incident"`
	Domain      string                         `json:"domain"`
	Check       string                         `json:"check"`
	Severity    kur8iov1alpha1.Severity        `json:"severity"`
	Target      kur8iov1alpha1.Target          `json:"target"`
	NodeName    string                         `json:"nodeName,omitempty"`
	Group       string                         `json:"group,omitempty"`
	Phase       string                         `json:"phase"`
	Reason      string                         `json:"reason,omitempty"`
	Message     string                         `json:"message,omitempty"`
	Since       time.Time                      `json:"since"`
	FirstSeen   *time.Time                     `json:"firstSeenTime,omitempty"`
	Evidence    []kur8iov1alpha1.EvidenceEntry `json:"evidence,omitempty"`
	Bundle      *kur8iov1alpha1.EvidenceBundle `json:"bundle,omitempty"`
	Remediation string                         `json:"remediation,omitempty"`
	// Incidents are all that wait for the held remediation, Incident first.
	Incidents []string `json:"incidents,omitempty"`
	Command   string   `json:"command"`
	// What is wrong, and what the held remediation does, in plain words.
	CheckDescription   string `json:"checkDescription,omitempty"`
	RunbookDescription string `json:"runbookDescription,omitempty"`
}

// NewPayload builds the webhook body of a notice.
func NewPayload(n Notice) Payload {
	inc := n.Incident
	st := &inc.Status
	p := Payload{
		Version:     Version,
		Status:      n.Status,
		Incident:    inc.Name,
		Domain:      string(inc.Spec.Domain),
		Check:       inc.Spec.CheckRef,
		Severity:    n.severity(),
		Target:      inc.Spec.Target,
		NodeName:    inc.Spec.NodeName,
		Group:       n.Group,
		Phase:       string(st.Phase),
		Reason:      string(st.UndiagnosedReason),
		Message:     lastMessage(inc),
		Since:       n.Since.UTC(),
		Evidence:    st.Evidence,
		Remediation: st.RemediationRef,
		Command:     command("incident", inc.Name, inc.Namespace),

		CheckDescription: n.CheckDescription, RunbookDescription: n.RunbookDescription,
	}
	if st.FirstSeenTime != nil {
		t := st.FirstSeenTime.UTC()
		p.FirstSeen = &t
	}
	if n.Status == StatusUndiagnosed {
		p.Bundle = st.Bundle
	}
	if n.Remediation != "" {
		p.Remediation, p.Reason, p.Message, p.Incidents = n.Remediation, n.Reason, n.Message, n.Incidents
		p.Command = command("remediation", n.Remediation, inc.Namespace)
	}
	return p
}

// Webhook POSTs the notice as JSON. Any 2xx is success.
func (s *Sender) Webhook(ctx context.Context, rawURL string, n Notice) error {
	body, err := json.Marshal(NewPayload(n))
	if err != nil {
		return err
	}
	return s.post(ctx, rawURL, body)
}

// alert is one alert of the Alertmanager v2 API.
type alert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
}

// command shows the object. Only Kuratio Workloads has objects in a namespace.
func command(kind, name, namespace string) string {
	if namespace == "" {
		return "kubectl get kuratio" + kind + ".kur8io.nlforge.se " + name + " -o yaml"
	}
	return "kubectl get kuratioapp" + kind + ".workloads.kur8io.nlforge.se " + name + " -n " + namespace + " -o yaml"
}

// alertName is base with the severity, unless that is warning. The usual
// Alertmanager configuration (kube-prometheus) mutes a warning while a
// critical alert with the same name fires, and an info while a warning does.
// With one name, one critical incident would hide all the others.
func alertName(base string, s kur8iov1alpha1.Severity) string {
	switch s {
	case kur8iov1alpha1.SeverityCritical:
		return base + "Critical"
	case kur8iov1alpha1.SeverityInfo:
		return base + "Info"
	}
	return base
}

// Alert posts the incident as one alert to Alertmanager's v2 API. endsAt in
// the future keeps it firing until then; endsAt now resolves it.
func (s *Sender) Alert(ctx context.Context, baseURL string, n Notice, endsAt time.Time) error {
	inc := n.Incident
	severity := n.severity()
	labels := map[string]string{
		"alertname":   alertName(AlertName, severity),
		"severity":    string(severity),
		"incident":    inc.Name,
		"domain":      string(inc.Spec.Domain),
		"check":       inc.Spec.CheckRef,
		"target_kind": inc.Spec.Target.Kind,
		"target_name": inc.Spec.Target.Name,
	}
	if inc.Spec.Target.Namespace != "" {
		labels["target_namespace"] = inc.Spec.Target.Namespace
	}
	if inc.Namespace != "" {
		// Kuratio Workloads. Alertmanager's routes per team use this label.
		labels["namespace"] = inc.Namespace
	}
	if inc.Spec.NodeName != "" {
		labels["node"] = inc.Spec.NodeName
	}
	if n.Group != "" {
		labels["group"] = n.Group
	}
	if r := inc.Status.UndiagnosedReason; r != "" && n.Remediation == "" {
		labels["reason"] = string(r)
	}
	annotations := map[string]string{
		"summary": fmt.Sprintf("Kuratio cannot handle %s %s (check %s)",
			strings.ToLower(inc.Spec.Target.Kind), inc.Spec.Target.Name, inc.Spec.CheckRef),
		"description": lastMessage(inc),
		"command":     command("incident", inc.Name, inc.Namespace),
	}
	if n.Remediation != "" {
		// No reason label: the resolved notice must carry the same labels.
		labels["alertname"], labels["remediation"] = alertName(AlertNameHeld, severity), n.Remediation
		annotations["summary"] = fmt.Sprintf("Kuratio's repair of %s %s is held by the safety gate (%s)",
			strings.ToLower(inc.Spec.Target.Kind), inc.Spec.Target.Name, n.Reason)
		annotations["description"] = n.Message
		if len(n.Incidents) > 1 {
			annotations["description"] += "; it is for incidents " + strings.Join(n.Incidents, ", ")
		}
		annotations["command"] = command("remediation", n.Remediation, inc.Namespace)
	}
	if n.CheckDescription != "" {
		annotations["check_description"] = n.CheckDescription
	}
	if n.RunbookDescription != "" {
		annotations["runbook_description"] = n.RunbookDescription
	}
	a := alert{
		Labels:      labels,
		Annotations: annotations,
		StartsAt:    n.Since.UTC(),
		EndsAt:      endsAt.UTC(),
	}
	body, err := json.Marshal([]alert{a})
	if err != nil {
		return err
	}
	return s.post(ctx, strings.TrimSuffix(baseURL, "/")+"/api/v2/alerts", body)
}

func (s *Sender) post(ctx context.Context, rawURL string, body []byte) error {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q is not an http or https URL", redactURL(rawURL))
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "kur8io")
	resp, err := s.Client.Do(req)
	if err != nil {
		// The error text holds the URL, which may carry a token.
		return fmt.Errorf("posting to %s: %s", redactURL(rawURL), strings.ReplaceAll(err.Error(), rawURL, redactURL(rawURL)))
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("posting to %s: status %d", redactURL(rawURL), resp.StatusCode)
	}
	return nil
}

// redactURL keeps scheme and host only: webhook paths and queries often hold
// tokens.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "the configured URL"
	}
	return u.Scheme + "://" + u.Host + "/…"
}

func lastMessage(inc *kur8iov1alpha1.KuratioIncident) string {
	h := inc.Status.History
	if len(h) == 0 {
		return ""
	}
	return h[len(h)-1].Message
}
