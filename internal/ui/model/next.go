package model

import (
	kv1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/pkg/decision"
)

// Next is what Kuratio does with an incident that a runbook diagnoses, as far
// as the Policy and the runbook settle it. Pause, windows, cooldown, breakers
// and the like can still hold the remediation; its Progressing condition says
// so.
type Next struct {
	// Next is Record, Report, Skip, Approval or Run.
	Next    string `json:"next"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	// Risk is the risk it runs at: a plugin can raise the runbook's own.
	Risk string `json:"risk"`
}

// Next asks Kuratio's rules about a runbook. A Kuratio that does not report
// whether its node agent is installed is taken to have it.
func (s *Snapshot) Next(rb *kv1.KuratioRunbook) Next {
	var policy *kv1.KuratioPolicy
	if p := s.Policy(); p != nil {
		policy = &p.Typed
	}
	installed, known := decision.NodeAgent(policy)
	d := decision.Decide(decision.Input{Policy: policy, Runbook: rb, NoAgent: known && !installed})
	return Next{Next: string(d.Next), Reason: string(d.Reason), Message: d.Message, Risk: string(d.Risk)}
}

// Paused reports whether the Policy stops every action in the cluster. A Node
// or a Namespace can be paused too; the UI does not read those.
func (s *Snapshot) Paused() bool {
	p := s.Policy()
	return p != nil && (p.Typed.Spec.Paused || p.Typed.Annotations[kv1.PauseAnnotation] == "true")
}

// Maintenance returns a node's entry in the Policy's list of nodes in
// maintenance, or nil. Kuratio opens no new incident on such a node.
func (s *Snapshot) Maintenance(node string) *kv1.NodeMaintenance {
	p := s.Policy()
	if p == nil || node == "" {
		return nil
	}
	for i, m := range p.Typed.Status.Maintenance {
		if m.Node == node {
			return &p.Typed.Status.Maintenance[i]
		}
	}
	return nil
}

// Blocked is what keeps a remediation from going on.
type Blocked string

const (
	// BlockedApproval: it waits for a human to approve it.
	BlockedApproval Blocked = "approval"
	// BlockedHeld: Kuratio holds it for now, and looks again by itself.
	BlockedHeld Blocked = "held"
	// BlockedStopped: it was skipped or rejected. Kuratio makes no new one
	// while the fault lasts.
	BlockedStopped Blocked = "stopped"
)

// blocked reads from a remediation's own status whether something keeps it
// from going on. It works out nothing itself: Kuratio sets Progressing to False
// with every rule that holds the remediation.
func blocked(rem *kv1.KuratioRemediation) Blocked {
	switch rem.Status.Phase {
	case kv1.RemediationSkipped, kv1.RemediationRejected:
		return BlockedStopped
	case kv1.RemediationSucceeded, kv1.RemediationFailed:
		return ""
	case kv1.RemediationAwaitingApproval:
		if rem.Spec.Approval == "" {
			return BlockedApproval
		}
	}
	c := cond(rem.Status.Conditions, kv1.ConditionProgressing)
	// A human has answered and Kuratio has not looked yet: not held.
	if c == nil || c.Status != "False" || c.Reason == string(decision.ReasonAwaitingApproval) {
		return ""
	}
	// Approved, but the phase stays AwaitingApproval while a rule holds it.
	return BlockedHeld
}

// runners says who runs a runbook's steps: "controller", "agent" or both.
func runners(rb *kv1.KuratioRunbook) []string {
	out := []string{}
	controller := false
	for _, st := range rb.Spec.Steps {
		controller = controller || !decision.NodeSide(st.Action)
	}
	if controller {
		out = append(out, "controller")
	}
	if decision.NeedsAgent(rb) {
		out = append(out, "agent")
	}
	return out
}
