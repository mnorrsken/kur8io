package model_test

import (
	"slices"
	"testing"

	"github.com/mnorrsken/kur8io-ui/internal/model"
)

func TestNext(t *testing.T) {
	step := func(action map[string]any) map[string]any { return map[string]any{"name": "s", "action": action} }
	runbook := func(risk string, actions ...map[string]any) map[string]any {
		steps := []any{}
		for _, a := range actions {
			steps = append(steps, step(a))
		}
		return obj("Runbook", "rb", map[string]any{"domain": "node", "risk": risk, "steps": steps}, nil)
	}
	policy := func(mode string, agent string) map[string]any {
		status := map[string]any{"domains": []any{map[string]any{"name": "node", "mode": mode, "enforceTime": "2026-01-01T00:00:00Z"}}}
		if agent != "" {
			status["conditions"] = []any{map[string]any{"type": "NodeAgent", "status": agent}}
		}
		return obj("Policy", "cluster", map[string]any{"domains": []any{map[string]any{"name": "node", "mode": mode}}}, status)
	}
	reboot, restart := map[string]any{"type": "RebootNode"}, map[string]any{"type": "RestartPod"}
	autoApprove := policy("enforce", "True")
	autoApprove["spec"].(map[string]any)["autoApprove"] = []any{"*"}
	outOfService := func(proof string) map[string]any {
		return map[string]any{"type": "MarkNodeOutOfService", "markNodeOutOfService": map[string]any{"proof": proof}}
	}
	plugin := map[string]any{"type": "Plugin", "plugin": map[string]any{"plugin": "ceph", "action": "RestartDaemon", "scope": "Cluster"}}
	tests := []struct {
		name    string
		policy  map[string]any
		runbook map[string]any
		next    string
		reason  string
		risk    string
		runsOn  []string
	}{
		{"no policy", nil, runbook("low", restart), "Record", "ModeObserve", "low", []string{"controller"}},
		{"suggest", policy("suggest", "True"), runbook("low", restart), "Approval", "AwaitingApproval", "low", []string{"controller"}},
		{"low risk in enforce", policy("enforce", "True"), runbook("low", reboot), "Run", "LowRisk", "low", []string{"agent"}},
		{"agent off", policy("enforce", "False"), runbook("low", restart, reboot), "Report", "NoNodeAgent", "low", []string{"controller", "agent"}},
		{"agent off, not needed", policy("enforce", "False"), runbook("low", restart), "Run", "LowRisk", "low", []string{"controller"}},
		{"agent not reported", policy("enforce", ""), runbook("low", reboot), "Run", "LowRisk", "low", []string{"agent"}},
		{"action new in v0.8.0, agent off", policy("enforce", "False"), runbook("low", map[string]any{"type": "FlushStaleConntrack"}), "Report", "NoNodeAgent", "low", []string{"agent"}},
		{"auto-approved", autoApprove, runbook("high", reboot), "Run", "AutoApproved", "high", []string{"agent"}},
		{"only a human knows that the node is off", autoApprove, runbook("high", outOfService("Approval")), "Approval", "AwaitingApproval", "high", []string{"controller"}},
		{"the watchdog proves that the node is off", autoApprove, runbook("low", outOfService("Watchdog")), "Run", "LowRisk", "low", []string{"controller"}},
		{"plugin action not allowed", policy("enforce", "True"), runbook("low", plugin), "Skip", "PluginNotAllowed", "high", []string{"controller"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := mapSource{model.Runbooks: {tt.runbook}}
			if tt.policy != nil {
				src[model.Policies] = []map[string]any{tt.policy}
			}
			s := model.Build(src)
			row := s.RunbookRow(s.Runbooks["rb"])
			if n := row.Next; n.Next != tt.next || n.Reason != tt.reason || n.Risk != tt.risk || n.Message == "" {
				t.Errorf("next = %+v, want %s, %s, %s", n, tt.next, tt.reason, tt.risk)
			}
			if !slices.Equal(row.RunsOn, tt.runsOn) {
				t.Errorf("runs on %v, want %v", row.RunsOn, tt.runsOn)
			}
		})
	}
}

func TestBlocked(t *testing.T) {
	tests := []struct {
		name            string
		phase, approval string
		status, reason  string // of the Progressing condition; none if empty
		want            model.Blocked
	}{
		{"new", "", "", "", "", ""},
		{"held before the start", "Pending", "", "False", "Cooldown", model.BlockedHeld},
		{"waits for a human", "AwaitingApproval", "", "False", "AwaitingApproval", model.BlockedApproval},
		{"approved, Kuratio has not looked", "AwaitingApproval", "Approved", "False", "AwaitingApproval", ""},
		{"approved, then held", "AwaitingApproval", "Approved", "False", "MaintenanceWindow", model.BlockedHeld},
		{"running", "Running", "", "True", "StepRunning", ""},
		{"held before a step", "Running", "", "False", "Paused", model.BlockedHeld},
		{"skipped", "Skipped", "", "False", "CircuitOpen", model.BlockedStopped},
		{"rejected", "Rejected", "Rejected", "False", "Rejected", model.BlockedStopped},
		{"done", "Succeeded", "", "False", "Succeeded", ""},
		{"failed", "Failed", "", "False", "Failed", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status := map[string]any{"phase": tt.phase}
			if tt.status != "" {
				status["conditions"] = []any{map[string]any{"type": "Progressing", "status": tt.status, "reason": tt.reason}}
			}
			s := model.Build(mapSource{model.Remediations: {obj("Remediation", "r", map[string]any{"approval": tt.approval}, status)}})
			if got := s.RemediationRow(s.Remediations["r"]).Blocked; got != tt.want {
				t.Errorf("blocked = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPaused(t *testing.T) {
	annotated := func(v string) map[string]any {
		p := obj("Policy", "cluster", nil, nil)
		p["metadata"].(map[string]any)["annotations"] = map[string]any{"kur8io.nlforge.se/pause": v}
		return p
	}
	tests := []struct {
		name   string
		policy map[string]any
		want   bool
	}{
		{"spec", obj("Policy", "cluster", map[string]any{"paused": true}, nil), true},
		{"annotation", annotated("true"), true},
		{"annotation false", annotated("false"), false},
		{"not paused", obj("Policy", "cluster", nil, nil), false},
		{"other policy", obj("Policy", "other", map[string]any{"paused": true}, nil), false},
	}
	for _, tt := range tests {
		if got := model.Build(mapSource{model.Policies: {tt.policy}}).Paused(); got != tt.want {
			t.Errorf("%s: paused = %v, want %v", tt.name, got, tt.want)
		}
	}
	if model.Build(mapSource{}).Paused() {
		t.Error("no policy: paused")
	}
}

func TestProbeOfNewSources(t *testing.T) {
	s := model.Build(mapSource{model.Checks: {obj("Check", "c", map[string]any{
		"source": map[string]any{"type": "NetworkPolicy", "networkPolicy": map[string]any{"flow": "DNS"}}}, nil)}})
	if row := s.CheckRow(s.Checks["c"]); row.Source != "NetworkPolicy" || row.Probe != "DNS" {
		t.Errorf("row = %+v", row)
	}
}
