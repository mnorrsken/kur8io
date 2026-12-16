# Changelog

## [Unreleased]

### Added
- **API server rule** — on kubeadm control-plane nodes the agent asks its own API server for `/readyz` (probe `APIServerReadyz`, cluster CA and the agent's token). One that stays not ready for a minute is restarted by the new node-side action `RestartStaticPod` (stops the static pod's container through the CRI; the kubelet starts it again), only while the other control planes keep quorum, and offline on its own node. New domain `control-plane`.
- **Scheduler and controller-manager rule** — a `kube-scheduler` or `kube-controller-manager` Lease in kube-system not renewed for a minute means no active leader; Kuratio restarts the instance on the last holder's node with `RestartStaticPod` (kubeadm), while the other control planes keep quorum.
- **Check `now` and `nodeName`** — Kubernetes-source checks get a CEL variable `now`, and `source.kubernetes.nodeName`, a CEL expression that names the node an incident belongs to (for node-side runbooks on other kinds than Node and Pod).

## [0.2.0] - 2026-12-16

### Added
- **Safety gate** — every action passes the Policy: mode per domain (`observe`, `suggest`, `enforce`), risk, rate limits, cooldown, backoff, circuit breaker, maintenance windows and pause. One node at a time, and no action on a control-plane node unless quorum holds without it.
- **Detect, diagnose, remediate, verify** — Checks write Incidents, Incidents are matched to Runbooks, Remediations run the actions (high risk waits for approval) and the result is verified. Actions: `RestartPod`, `RolloutRestart`, `Cordon`, `Drain`, all with dry run.
- **Node agent** — DaemonSet that probes kubelet healthz, the container runtime (CRI), CNI config, systemd units, HTTP, TCP and DNS, and runs `RestartSystemdUnit` from a fixed allowlist per distribution (kubeadm, k3s). It keeps a local journal and snapshot in `/var/lib/kur8io` and keeps probing while the API is down.
- **Undiagnosed incidents** — a redacted evidence bundle in `status.bundle`, and notifications through the Policy's webhook (URL read from a Secret in Kuratio's namespace) and Alertmanager (posted every minute, resolved at the end). In-cluster `.svc` URLs work.
- **Built-in rules** — installed from the chart's `rules/` folder (`rules.enabled`); every domain still starts in `observe`.
  - Kubelet not answering (30 s) restarts `kubelet.service` (kubeadm), `k3s-agent.service` (k3s agents, low risk) or `k3s.service` (k3s servers, high risk).
  - Container runtime not answering over CRI (60 s) restarts `containerd.service` or `crio.service` (kubeadm), or the k3s units above.
  - A CoreDNS pod running but not ready (3 min) is deleted, that pod only, so its Deployment makes a new one. The Deployment is never changed.
  - A node whose pod network is not ready (`NetworkReady=false`, 2 min) gets its CNI restarted: the kindnet pod on kind, `k3s-agent.service` or `k3s.service` (high risk) with k3s's built-in Flannel. Cilium and a standalone Flannel have no runbook yet: Undiagnosed.
- **Check `for`** — how long a fault must last before Kuratio acts. Incidents record `status.faultSince`.
- **RestartPod `targetOnly`** — restart only the incident's own pod.
- **Soak period** — a domain set to `enforce` acts as `suggest` until it has run 7 days (`spec.soakPeriod`) without a failed or rejected remediation. `status.domains` shows each domain's soak.
- **Agent limited to its own node** — a ValidatingAdmissionPolicy (CEL in the API server, no webhook) lets each node agent write only the Incidents and Remediations of its own node, from the node name in its service account token. Chart value `agent.ownNodeOnly` (default `true`).
- **Agent metrics** — the node agent serves `/metrics` on the node's network (chart value `agent.metricsPort`, default 8083; plain HTTP): `kur8io_agent_check_runs_total` and `kur8io_agent_api_syncs_total`. With `metrics.serviceMonitor.enabled` a PodMonitor scrapes it.
- **Learned API endpoints** — the node agent learns the API servers from the `kubernetes` EndpointSlice, keeps them in its snapshot and tries them after the configured endpoints, then the `kubernetes` Service. kubeadm workers no longer need `apiServer.extraEndpoints`.
- **Offline runbooks** — Runbook `spec.offline`. After 5 minutes without any API server, the node agent runs such a runbook from its snapshot on its own node, control-plane nodes included: node-side steps only, low risk unless it is a last resort (CRD validation), domain in `enforce` in the cached Policy, gate with cooldown, pause and soak. Journal entries `offline`, and an `OfflineRemediation` Event on the node when the API is back, also after a reboot. The built-in kubelet, containerd, CRI-O and k3s-agent runbooks are marked offline.
- **Hung-node tools** — a `Memory` probe (`/proc/meminfo` and memory pressure), and two node-side actions: `FreeMemory` kills the BestEffort, then Burstable pods using the most memory through their cgroup (never static pods, `kube-system` or Kuratio's own namespace; cgroup v2), and `RebootNode` reboots through systemd (high risk, never on kind). Runbook `spec.lastResort`: never chosen first; it runs only after the first choice failed, with approval when the API is up, and offline without approval in `enforce`. Built-in rule `node-memory-exhausted` with runbooks `node-free-memory` and `node-reboot-memory` (last resort, at most once an hour).
- **Watchdog** — chart value `agent.watchdog.enabled` (off by default): the agent feeds the kernel watchdog while its probe loop runs, so a node too hung for the agent reboots after `agent.watchdog.timeout` (5m). Needs a watchdog driver on the nodes and makes the agent container privileged.
- **Held remediations notify** — a remediation the safety gate has held for 30 minutes is announced like an Undiagnosed incident (alert `KuratioRemediationHeld`).
- **Metrics** — `kur8io_*` and controller-runtime metrics on the controller's `/metrics`. Chart values `metrics.enabled` and `metrics.serviceMonitor.enabled`.
- **Direct API endpoints** — `--api-endpoints` on both binaries, chart values `apiServer.endpoints` (default `[local]`) and `apiServer.extraEndpoints`.
- **Fault-injection tests** — `make test-fault` and `make test-fault-ha` on kind (also in CI), and `make test-fault-k3s` on a k3s lab of two VMs.

### Changed
- **Controller placement** — the controller now runs on control-plane nodes with host networking, `replicaCount` 2, one per node. Upgrades replace the replicas one at a time, the old pod first.
- **Namespace** — needs the label `pod-security.kubernetes.io/enforce=privileged`.
- **Agent AppArmor** — chart value `agent.appArmorProfile` (default `Unconfined`), because the default profile blocks D-Bus. The agent talks to systemd over its private socket and falls back to the system bus.
- **Safety gate** — the quorum rule now applies only to node-side actions and to pods of control-plane components; restarting CoreDNS or a CNI agent on a control-plane node waits only for "one node at a time".
- **Agent mounts** — the agent mounts `/sys/fs/cgroup` read-write, for `FreeMemory`.
- **Remediations** — each incident keeps its 10 newest finished Remediations; older ones are deleted an hour after they finish.
- **CRDs** — `Incident` and `Policy` status gained fields, and `Policy` gained `spec.soakPeriod`. Helm does not upgrade `crds/`, so apply `charts/kur8io/crds/` by hand when upgrading.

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
