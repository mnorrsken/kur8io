# Kuratio (kur8io)

Offline-first Kubernetes operator that detects and repairs faults in cluster
infrastructure (control plane, etcd, kubelet, runtime, CNI, DNS; later storage,
capacity, networking) with built-in rules. Application workloads are out of scope.

The design in the Gypsum wiki is the source of truth: page `Kuratio` (overview,
architecture, safety model, open questions, decisions) and `Kuratio Milestone 1
Core Systems` (current) through `Kuratio Milestone 6 Platform Extensions`. Read
the page for the area you touch first. Cross-repo conventions are wiki skills
("Go Project Layout", "Helm Chart Conventions", ...); only what differs is here.

## Build and test

- `make test` (envtest) first; `make verify` adds lint, vuln, chart and build.
- Kubebuilder v4 layout, but the manager is `cmd/manager`, not `cmd/main.go`.
- Metrics (`internal/metrics`) use client_golang on controller-runtime's
  `/metrics`, not the hand-rolled exposition of the wiki skill (user, 2026-12-14).
- `charts/kur8io/crds/` and `files/manager-role.yaml` are copies made by
  `make helm-sync`; change the Go markers, never the copies.
- Release: a `v*` tag runs `release.yml` (image and chart to ghcr). CHANGELOG
  heading is `## [X.Y.Z] - YYYY-MM-DD`; the release fails without it.

## Facts

| Item | Value |
| --- | --- |
| Name / handle | Kuratio / `kur8io` |
| Repository / license | `github.com/mnorrsken/kur8io`, Apache-2.0 |
| API group | `kur8io.nlforge.se`, starting at `v1alpha1` |
| Stack | Go, controller-runtime (kubebuilder v4 layout), CEL |
| Distributions, milestone 1 | kubeadm and k3s (proposed, not yet decided) |
| CNI plugins, milestone 1 | Flannel and Cilium |

## Architecture in one screen

- **Controller**: Deployment on control-plane nodes, leader-elected. Owns
  incidents, matches rules, schedules remediations, enforces policy.
- **Node agent**: DaemonSet on every node. Node-local probes and actions
  (kubelet, runtime, CNI config, systemd units).
- **Plugins**: gRPC over a Unix socket (`v1alpha1`); built-ins use it too.
- Controller and agent run on host networking, to survive broken pod networking.
- Stages per incident, each an interface: detect, diagnose, remediate, verify.
- Distribution adapters hide how components run (kubeadm, k3s, OpenShift).
- API outage: the agent on control-plane nodes acts from runbooks cached on
  disk, writes a local journal, and syncs incidents when the API returns.

## Safety rules (never relax these)

- **No LLM required.** Rules ship with the operator; no dependency outside the
  cluster. LLM escalation (milestone 5) is optional and can only pick a catalog
  runbook that then needs approval.
- **Typed actions only.** No free-form or run-arbitrary-shell primitive, not
  even for tests or debugging, and no `RunJob`. Rule packs are signed.
- **A new install changes nothing.** Every domain starts in `observe`. Modes:
  `observe` records, `suggest` creates remediations awaiting approval,
  `enforce` runs low-risk runbooks only.
- **High-risk runbooks need approval in every mode.**
- **Blast radius:** one node at a time. No action on a control-plane node or
  etcd member unless quorum holds without it.
- **Rate limits:** cooldown per runbook and target, global actions-per-hour
  cap, exponential backoff. Circuit breaker disables a runbook for a target
  after repeated failed verifications and escalates.
- **Ownership:** never patch resources managed by GitOps or another operator.
  Prefer actions that do not change desired state (restarts).
- **Pause:** a maintenance window or pause annotation stops all actions.
- **Dry run** for every action. **Verify** after every action.
- **Audit:** Events, incident history, Prometheus metrics, agent journal.
- **Least privilege:** no cluster-admin; one ServiceAccount and RBAC per
  domain plugin.
- **Never automatic:** etcd restore from snapshot, finalizer removal, data
  deletion or lowering redundancy on a degraded storage backend.
- **The operator must not depend on what it repairs.** It must detect and act
  with the CNI down and with one API server down.
- **No rule merges without a fault-injection test** (kind and k3s).

`Undiagnosed`: no diagnoser matches, two disagree, verification fails after
retries, or the incident keeps reopening. It gets a bounded, redacted evidence
bundle and a notification (webhook or Alertmanager), then waits for a human.

## Framework decisions (2026-12-14)

- All five kinds are cluster-scoped.
- No admission webhooks: CRD CEL validation, plus CEL compiled by the
  controller with errors in status.
- Controller and agent talk only through API objects, never directly.
- While the API is unreachable the agent only probes and journals (interim).
- No `RunJob` primitive: a Job with any image runs any command.

## Open questions (do not decide these in code)

- Milestone 1 distributions (kubeadm and k3s proposed).
- How much the node agent may do while the API is unreachable.
- Which fencing operator to integrate with for node loss.
- Soak period before a domain may move to `enforce`.

If work needs one settled, ask. Record decisions on wiki `Kuratio`, then here.
Record each implementation choice, with its reason, on wiki `Kuratio
Implementation Notes` in the same step that makes it.
