# Changelog

## [Unreleased]

### Added
- **Safety gate** — every action passes the Policy: mode per domain (`observe`, `suggest`, `enforce`), risk, rate limits, cooldown, backoff, circuit breaker, maintenance windows and pause. One node at a time, and no action on a control-plane node unless quorum holds without it.
- **Detect, diagnose, remediate, verify** — Checks write Incidents, Incidents are matched to Runbooks, Remediations run the actions (high risk waits for approval) and the result is verified. Actions: `RestartPod`, `RolloutRestart`, `Cordon`, `Drain`, all with dry run.
- **Node agent** — DaemonSet that probes kubelet healthz, the container runtime (CRI), CNI config, systemd units, HTTP, TCP and DNS, and runs `RestartSystemdUnit` from a fixed allowlist per distribution (kubeadm, k3s). It keeps a local journal and snapshot in `/var/lib/kur8io` and keeps probing while the API is down.
- **Undiagnosed incidents** — a redacted evidence bundle in `status.bundle`, and notifications through the Policy's webhook (URL read from a Secret in Kuratio's namespace) and Alertmanager (posted every minute, resolved at the end). In-cluster `.svc` URLs work.
- **First built-in rule** — kubelet not answering restarts `kubelet.service` (kubeadm), `k3s-agent.service` (k3s agents, low risk) or `k3s.service` (k3s servers, high risk). Installed from the chart's `rules/` folder (`rules.enabled`). Every domain still starts in `observe`.
- **Metrics** — `kur8io_*` and controller-runtime metrics on the controller's `/metrics`. Chart values `metrics.enabled` and `metrics.serviceMonitor.enabled`.
- **Direct API endpoints** — `--api-endpoints` on both binaries, chart values `apiServer.endpoints` (default `[local]`) and `apiServer.extraEndpoints`.
- **Fault-injection tests** — `make test-fault` on kind.

### Changed
- **Controller placement** — the controller now runs on control-plane nodes with host networking, `replicaCount` 2, one per node.
- **Namespace** — needs the label `pod-security.kubernetes.io/enforce=privileged`.
- **Agent AppArmor** — chart value `agent.appArmorProfile` (default `Unconfined`), because the default profile blocks D-Bus. The agent talks to systemd over its private socket and falls back to the system bus.
- **CRDs** — `Incident` status gained fields. Helm does not upgrade `crds/`, so apply `charts/kur8io/crds/` by hand when upgrading.

## [0.1.1] - 2026-12-14

First published release. v0.1.0 was tagged but its release workflow failed
before publishing anything.

### Added
- **API `kur8io.nlforge.se/v1alpha1`** — the five cluster-scoped kinds `Check`, `Runbook`, `Incident`, `Remediation` and `Policy`, validated by CRD schema and CEL rules (no admission webhooks).
- **Controller** — manager with leader election and one reconciler per kind. The reconcilers do not act yet.
- **Helm chart** — `oci://ghcr.io/mnorrsken/charts/kur8io`, with the CRDs, RBAC and the controller Deployment.
- **Container image** — `ghcr.io/mnorrsken/kur8io` for linux/amd64 and linux/arm64.

## [0.1.0] - 2026-12-14

Tagged but not published: the release workflow failed on govulncheck.
