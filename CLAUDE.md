# Kuratio (kur8io)

Two applications in one repository, with one image and one version: **Kuratio** (chart `kur8io`, the cluster) and
**Kuratio Workloads** (chart `kur8io-workloads`, the teams' applications; see below). Docs always say which one they mean.

Offline-first Kubernetes operator that detects and repairs faults in cluster
infrastructure (control plane, etcd, kubelet, runtime, CNI, DNS; later storage,
capacity, networking) with built-in rules. Application workloads are out of its scope,
except PostgreSQL replicas run by CloudNativePG (domain `database`): they have a program of
their own, Kuratio Workloads (see below).

The design in the Gypsum wiki is the source of truth: page `Kuratio` (overview,
architecture, safety model, open questions, decisions) and `Kuratio Milestone 1
Core Systems` to `... 6 Platform Extensions` (current: 4 Advanced Networking).
Read the page for the area you touch first. Wiki skills hold cross-repo rules.

## Build and test

- `make test` (envtest) first; `make verify` adds lint, vuln, chart and build.
- Web UI (`cmd/ui`, `internal/ui`, `web/`, `docs/ui.md`): `make ui-test`, `make ui-dev`. Same module, image, chart (`ui:`)
  and version as the rest. Its made-up cluster gets the CRD schemas from `make helm-sync`.
- Kubebuilder v4 layout, but the manager is `cmd/manager`, not `cmd/main.go`.
- A new or changed rule also changes its page in `docs/<domain>/`.
- Always, in the same change: a source, probe, action or plugin that is added, changed or removed (its
  parameters, results, limits, or only what one means) also changes `pkg/catalog`, and
  `docs/write-rules.md` if the guide mentions it. Tests find missing names, not a wrong meaning.
- Every built-in Check and Runbook has a `spec.description`: plain words for the user, not how it works (that is the
  file's comment). It changes with the rule. For humans only: nothing decides by it.
- After a change of a rule or of `pkg/catalog`, run `make reference`: it writes `docs/reference/`, never edit that.
- Metrics: client_golang on controller-runtime's `/metrics`, not the wiki skill's way.
- `charts/kur8io/crds/` and `files/manager-role.yaml` are copies made by
  `make helm-sync`; change the Go markers, never the copies.
- CI (`ci.yml`: main, PRs) builds the image once; all tests and scans use it.
  `make scan`: Trivy, local.
- Release: a `v*` tag runs `release.yml`: it waits for a green CI run of that commit
  on main and publishes its image (kept 30 days), then both charts and the UI's Linux binaries out of the image. The commit needs
  the CHANGELOG heading `## [X.Y.Z] - YYYY-MM-DD`: the image takes its version from it.
- For now (2026-12-22) releases are semi-internal builds and do not wait for the
  fault suites (`make test-fault*`, or `gh workflow run ci.yml`); the CHANGELOG says so.

## Facts

| Item | Value |
| --- | --- |
| Name / handle | Kuratio / `kur8io` |
| Repository / license | `github.com/mnorrsken/kur8io`, Apache-2.0 |
| API group | `kur8io.nlforge.se`, starting at `v1alpha1` |
| Milestone 1 distributions / CNI | kubeadm, k3s / Flannel, Cilium |
| OVN-Kubernetes (OKD) | rules and plugin only, no OKD adapter yet; `make test-fault-okd` |

## Architecture in one screen

- **Controller**: Deployment on control-plane nodes, leader-elected. Owns
  incidents, matches rules, schedules remediations, enforces policy.
- **Node agent**: DaemonSet on every node. Node-local probes and actions
  (kubelet, runtime, CNI config, systemd units).
- **Plugins**: gRPC on a Unix socket, a DaemonSet each; cluster-wide ones the controller calls.
- Controller and agent run on host networking, to survive broken pod networking. To only
  watch: `agent.enabled: false`, `manager.hostNetwork: false` (never the default).
- Stages per incident, each an interface: detect, diagnose, remediate, verify.
- Distribution adapters hide how components run (kubeadm, k3s, OpenShift).
- API outage: the agent on control-plane nodes acts from runbooks cached on
  disk, writes a local journal, and syncs incidents when the API returns.

## Web UI

- It talks only to the API server, never to the controller, agents or plugins, and nothing depends on it. Its
  ServiceAccount is read-only: a write uses the signed-in user's token, and Kubernetes RBAC decides.
- Never copy Kuratio's rules into it: what happens next comes from `pkg/decision`, what rules are built from out of
  `pkg/catalog`. Objects go to the browser raw; a field without a view shows through the component `Value`.
- Never put details of a real cluster in it (made-up names only): `make leakcheck` before a commit.
- Web imports use `#lib/<file>.ts` from routes, relative ones inside `src/lib`. Filters live in the URL. Status colors come
  from the tokens in `web/src/app.css`, always next to a text (`Pill`).
- `kur8io-ui` stays as the name in approvals (field manager), cookies and the browser's storage.

## Kuratio Workloads (2026-12-31, `docs/workloads.md`, wiki `Kuratio Workloads`)

- `cmd/workloads`, `internal/workloads`, chart `charts/kur8io-workloads`, group `workloads.kur8io.nlforge.se`, all kinds
  namespaced. Same reconcilers: their namespace is empty for the cluster. No agent, plugins, host network or fixed user ID.
- The program registers the Go types of `api/v1alpha1` under its own group. The narrow types in `api/workloads/v1alpha1` only
  make the CRDs: a new field there must exist in both.
- Kinds start with `Kuratio` for the cluster and `KuratioApp` for Kuratio Workloads (2026-12-31), against clashes such as Kyverno's
  `Policy`. Prose, metrics, the UI's API and the notes below say Check, Policy, Incident and so on for short.
- A team's namespace joins with the Policy `default`; the Policy `platform` in Kuratio's own namespace is the most that any may.
  `internal/tenancy` decides both, for the controller and the UI. Shared rules live in Kuratio's own namespace.
- Never: act outside the remediation's own namespace, read Secrets or ConfigMaps of teams, or write a team's name into a shared
  object (Check, Runbook, platform Policy) or into a message that another team sees.
- `cmd/ui -workloads`: what a user may see is asked with their own token, before anything is counted. What they may not see
  answers the same as what does not exist. A login is required.
- Both charts use the same value names for the same things; `TestSameKeysAsTheClusterChart` lists the only differences.

## Safety rules (never relax these)

- **No LLM required.** Rules ship with the operator; no dependency outside the
  cluster. LLM escalation (milestone 5) is optional and can only pick a catalog
  runbook that then needs approval.
- **Typed actions only.** No free-form or run-arbitrary-shell primitive, not
  even for tests or debugging, and no `RunJob`. Rule packs are signed.
- **A new install changes nothing.** Every domain starts in `observe`. Modes:
  `observe` records, `suggest` creates remediations awaiting approval,
  `enforce` runs low-risk runbooks only.
- **High-risk runbooks need approval in every mode.** Two exceptions: API
  down, the agent's own node, as a last resort after low-risk ones failed; and
  runbooks the Policy names in `autoApprove` (empty by default).
- **Blast radius:** one node at a time. No node-side action on a
  control-plane node or etcd member, and no action on a control-plane
  component's pod, unless quorum holds without it (API down: own node only).
- **Rate limits:** cooldown per action (not runbook) and target, global actions-per-hour
  cap, exponential backoff. Circuit breaker disables a runbook for a target
  after repeated failed verifications and escalates.
- **Ownership:** never patch resources managed by GitOps or another operator (except
  expanding a PVC with the max-size annotation, and marking a CloudNativePG replica
  `unrecoverable`, that operator's own request interface). Prefer restarts: no desired-state change.
- **Pause** (window, annotation) stops all; **dry run**, **verify** every action.
- **Audit:** Events, incident history, Prometheus metrics, agent journal.
- **Least privilege:** no cluster-admin; one ServiceAccount and RBAC per plugin.
- **Never automatic:** etcd restore from snapshot, finalizer removal, data
  deletion or lowering redundancy on a degraded storage backend. A CloudNativePG
  replica with proven useless data is made again: high risk, never a primary.
- **The operator must not depend on what it repairs.** It must detect and act
  with the CNI down and with one API server down.
- **No rule merges without a fault-injection test** (kind, k3s; run pre-release).

`Undiagnosed` (no match, two disagree, verification fails, keeps reopening):
bounded, redacted evidence bundle and a notification; then a human acts.

## Decisions (2026-12-14 to 20; the full list is on wiki `Kuratio`)

- All seven kinds of `kur8io.nlforge.se` are cluster-scoped. No `RunJob`: a Job runs any command.
- No admission webhooks: CRD CEL validation, CEL compiled by the controller
  with errors in status. A ValidatingAdmissionPolicy is not a webhook.
- Controller and agent talk only through API objects. API down (5 min): the
  agent runs cached offline runbooks on its own node, domain in `enforce`,
  control plane too; reboot only as last resort; also free memory, watchdog.
- `enforce` after 7 days in `suggest`, at once in chart `policyPack` `node-recovery` (its other
  domains `suggest`) and `unsafe` (both use `autoApprove`; default `none`).
  Approvals: kubelet serving CSRs (own names) and k3s cert renewal, high risk.
- etcd: one member at a time, while quorum holds; `NOSPACE` is detect-only.
  CoreDNS: the controller probes each pod IP (one incident per pod).
- CNI: stale host-local IPs are released automatically; MTU is detect-only.
  Maintenance: a cordoned node, or one Ready < 5 min, opens no incident; cordon > 2h is reported.
- PVC expansion: +50% (min 1Gi) to a Policy cap (none by default) or max-size annotation;
  opt-out annotation; past the cap with approval. CSI, low risk: restart not-ready driver pods
  (node pods too), delete a VolumeAttachment of a Node gone 10 min, restart a stuck provisioner.
- Networking (2026-12-22): only what the user's cluster runs. OpenShift (2026-12-23): EgressIP, Multus, AdminNetworkPolicy and
  the OVN database; the OVN plugin sends that database only `select`. Agents
  test the node network to each other (one host port, no new pods). BGP: restart a node's routing pod only when it has no
  session left and other nodes do. Stale conntrack entries: UDP to a gone pod only, low risk.
- Resolved incidents are deleted with their remediations after 30 days (Policy `incidentRetention`, at least 7 days
  because cooldown and backoff count from them); open and `Undiagnosed` ones never.
- Capacity: unused images go automatically only after 24h without a container, largest first, until the
  disk is below 65%. Requests, limits, quotas and PDBs are never changed: the incident shows a proposed
  value. Infrastructure namespaces are a Policy list (default `kube-system` and Kuratio's own).
- Lost nodes (2026-12-24): own fencing, no Medik8s, no power fencing. `MarkNodeOutOfService` sets the out-of-service
  taint: with a human's approval (`autoApprove` never counts for it), or alone once the watchdog has provably reset the
  node (`agent.fencing`, off by default). The proof is in `internal/fence`: read its package comment before any change.
- Domains `gitops` (Argo CD: its own pods and infrastructure applications) and `backup` (K8up, Velero: report only) (2026-12-24):
  plain rules, no plugins. Kuratio never syncs an Application, starts or restores a backup, or unlocks a repository. An
  Application's sources can hold passwords: never in evidence or bundle.
- Kuratio watches itself (2026-12-25, domain `kuratio`): the core says that a check has no answer (condition `Answering`, probe
  `AgentChecks`), the plugin says why. A NetworkPolicy is only named, never changed. Only a hung plugin pod is restarted, low risk.
- Severity (2026-12-25): `critical`, `warning` or `info` on each Check (built-in ones always say it), copied to the
  incident and its notices. For humans only: the gate, modes, approvals and limits never read it.
- Milestone 5 order (2026-12-26): group related incidents (no LLM), explain them, draft rules for a pull request, and only then
  let a model propose a runbook. Rules a model wrote are never created or turned on in a cluster by themselves.
- Incident groups (2026-12-26, kind `IncidentGroup`): by time only (5 min), for humans only: nothing in Kuratio reads them to decide,
  and they never hide a notice. "Seen first" is not "the cause".
- Results on the nodes (2026-12-28, kind `NodeCheckReport`, one per node): the agent writes it when a result changes and else every
  5 min, never per run, and never into the Check (all agents watch those). For humans only; older than 15 min = unknown.
- One approval per repair (2026-12-28): incidents whose runbooks do exactly the same on the same target share one
  Remediation; each is verified by its own check. Never by incident group (time only), and joining never makes anything run.
- `variables` in a Check (2026-12-28): for what `faultWhen` and evidence of one check share. `aggregate.where` comes first. No code
  shared between checks: a rule must be readable in one place. `faultWhen` never reads evidence (cut and redacted).
- The UI is part of this repository (2026-12-28): one Go module, one image (`/ui`), one chart (`ui.enabled`, off by
  default), one version. The old repository `kur8io-ui` ends at v0.11.0.

## Open questions (do not decide these in code)

- Dates and capacity. (Decided: k3s fault tests local, Trivy in CI.)

If work needs one settled, ask. Record decisions on wiki `Kuratio`, then here;
each implementation choice, with its reason, on `Kuratio Implementation Notes` at once.
