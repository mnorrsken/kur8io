# Changelog

## [Unreleased]

## [0.24.0] - 2026-12-31

> **There are two applications now.** Kuratio (chart `kur8io`) looks after the cluster, as before. The new Kuratio Workloads (chart `kur8io-workloads`) looks after the teams' own applications. Install one or both.
>
> **All kinds have new names**, in both applications: see *Changed*. They are new CRDs, so an upgrade is almost a new install: change `kind` in the Policy and rules that you made yourself, and apply them and [the new CRDs](README.md#upgrade) first. Incidents and remediations do not move over. With Argo CD or Flux: change them in Git in the same commit as the version. The built-in rules and all values of the chart `kur8io` are the same as before.
>
> **If you use a pre-release of `kur8io-workloads`**, some values have other names now: see *Changed*.
>
> All 15 fault tests of Kuratio Workloads pass on kind with the new names, and 14 of those of Kuratio. The other fault-injection suites, also the k3s lab, were **not run** for this release.

### Added
- **Kuratio Workloads** — finds and repairs faults in the teams' own applications, on OpenShift or any other Kubernetes. A namespace joins with a Policy, and the usual roles `view`, `edit` and `admin` there decide who sees, approves and sets what. 19 checks, one repair: restart a pod that is stuck. In its web UI every user sees the incidents of all namespaces that they may read, and nothing of the others. See [Kuratio Workloads](docs/workloads.md), and the pre-releases below for more. Not tried yet on a real OpenShift: the login, the router and the metrics API there.

### Changed
- **The kinds start with `Kuratio`, and those of Kuratio Workloads with `KuratioApp`.** `Policy` is also a kind of Kyverno, Red Hat Advanced Cluster Management, RabbitMQ and others, `Check` one of K8up, and our two applications had the same names. The API groups, fields, annotations, values and metrics did not change.

  | Old | Kuratio | Kuratio Workloads |
  | --- | --- | --- |
  | `Policy` | `KuratioPolicy` | `KuratioAppPolicy` |
  | `Check` | `KuratioCheck` | `KuratioAppCheck` |
  | `Runbook` | `KuratioRunbook` | `KuratioAppRunbook` |
  | `Incident` | `KuratioIncident` | `KuratioAppIncident` |
  | `Remediation` | `KuratioRemediation` | `KuratioAppRemediation` |
  | `IncidentGroup` | `KuratioIncidentGroup` | - |
  | `NodeCheckReport` | `KuratioNodeCheckReport` | - |

  The resource names in commands and in RBAC change too: `kubectl get kuratioincidents`. The short names of Kuratio Workloads (`wlincident`) stay. In Go, the types of `api/v1alpha1` have the new names.
- **The chart `kur8io-workloads` has the same value names as the chart `kur8io`.** Since 0.24.0-workloads.2:

  | Old | New |
  | --- | --- |
  | `ui.host` | `ui.route.host`, or `ui.ingress.hosts` with an Ingress |
  | `ui.ingress.tlsSecretName` | `ui.ingress.tls` |
  | `nodeSelector`, `tolerations`, `affinity`, for the UI too | the same names under `ui`, for the UI |

  New there, as in the other chart: `ui.service`, `ui.podLabels`, and `redirectURL`, `groupsClaim`, `allowedGroups`, `allowedEmails` and `sessionKey` under `ui.auth.oidc`. The container of the controller is named `manager`.
- **The documentation says which of the two applications it is about**, starting with the [README](README.md).

### Fixed
- **Pages of the web UI that stayed on "Loading…"** — each page kept its connection for live updates after it was left, and a browser opens only six to a host over HTTP/1.1. Now only a page that can be seen has one. This is in the UI of both applications.

## [0.24.0-workloads.2] - 2026-12-31

> A pre-release from the branch `workloads`. Only the chart `kur8io-workloads` is published. No rule, action or safety check changed.

### Added
- **The page Policies in the web UI of Kuratio Workloads** — one row for each namespace that Kuratio watches, of those that you may see: the mode in force, the mode that the team asks for, whether Kuratio can repair there, limits and windows.
- **The page Catalog there too** — what the shared checks and runbooks can be built from. It has only what Kuratio Workloads can do, which is less than Kuratio for the cluster: `pkg/catalog` has the new function `Workloads`.

### Fixed
- **Pages of the web UI that stayed on "Loading…"** — each page kept its connection for live updates after it was left, and a browser opens only six to a host over HTTP/1.1. Now only a page that can be seen has one, so many open tabs work too. A page loads again when you come back to it, if something changed.

## [0.24.0-workloads.1] - 2026-12-31

> A pre-release from the branch `workloads`, to try Kuratio Workloads. Only the chart `kur8io-workloads` is published; for Kuratio in the cluster use 0.23.0. All its fault tests pass on kind. **Not tried yet** on a real OpenShift: the login, the router and the metrics API there. The API can still change, so an upgrade to a later version may need a new install.

### Added
- **Kuratio Workloads** — Kuratio for the teams' own applications, on OpenShift or any other Kubernetes: a program and a chart of its own (`kur8io-workloads`), from the same image. Its Policy, incidents and remediations are in the namespace where things happen, and the usual roles `view`, `edit` and `admin` there decide who sees, approves and sets them. A namespace joins with a Policy, and lets Kuratio restart pods with a RoleBinding. 19 checks, one repair. They say why a container restarts, such as a slow Java start that its liveness probe never lets finish, and which `startupProbe` to add. They find PodDisruptionBudgets that block a drain or cover nothing, and CPU or memory with a wrong unit, such as `1M` cpu, `1m` memory or `10` instead of `10m`; the incident says what was probably meant. See [Kuratio Workloads](docs/workloads.md). Nothing changes for Kuratio in the cluster.
- **One list of all your incidents** — in the web UI of Kuratio Workloads every user sees all namespaces that they may read, and nothing of the others. It signs in with OpenShift's own login, or with OIDC.

## [0.23.1] - 2026-12-31

> The kind and k3s lab fault-injection suites were run on v0.22.0. Every test that failed was at fault itself, not Kuratio; the repaired tests pass on v0.23.0. The test of the changed check passes on kind. The OKD suite was **not run**.

### Fixed
- **`capacity-pdb-broken` missed some budgets that cover the same pods** — when a pod changes, Kubernetes updates the numbers of only one of them. When the other one still said 0 pods, the check could stay silent. It now looks at the numbers of all of them.

## [0.23.0] - 2026-12-31

> **[Apply the CRDs](README.md#upgrade) before the upgrade**: a `Check` and a `Runbook` have the new field `spec.description`. With the old CRDs, Helm 4 stops with `field not declared in schema`. Helm 3 goes on, but the rules then have no description, also after a later upgrade. If that happened: apply the CRDs, go back with `helm rollback`, and upgrade again.
>
> The fault-injection suites, also the k3s lab, were **not run** for this release: no rule, action or safety check changed.

### Added
- **A description for every check and runbook** — the new field `spec.description` says in plain words what is wrong, or what a runbook does and what you notice of it. All built-in rules have one. The web UI shows it on the pages of checks, runbooks and incidents, and next to the Approve button. Notices have it too: `checkDescription` and `runbookDescription` in the webhook's JSON, `check_description` and `runbook_description` as annotations of the alert. It is for humans only: Kuratio never decides anything by it.

### Security
- **OpenTelemetry 1.48.0**, for CVE-2026-162186, CVE-2026-162188 and CVE-2026-162195 (all medium). It is in the controller through the Kubernetes libraries. gRPC, which the plugins use, goes to 1.85.0 with it.

## [0.22.0] - 2026-12-29

> The fault tests of the new and changed checks pass on kind. The other fault-injection suites, also the k3s lab, were **not run** for this release.

### Added
- **The check `control-plane-cannot-start`** — an API server, controller-manager or scheduler (kubeadm) whose container does not start for 5 minutes, such as one with an image that does not exist. The crash-loop check does not see that. Only reported, with the kubelet's reason and the image.
- **Why an API server is down** — `control-plane-apiserver-not-ready` now also says what the API server's container does, how it last ended and the last error in its log (kubeadm). The agent asks the container runtime, so this works without any API server. The probe `APIServerReadyz` has the new fields `container`, `lastExit` and `lastLog`.
- **Evidence in the agent's journal** — when a fault on the node lasts and no incident can be written, its evidence goes to `/var/lib/kur8io/journal.jsonl`, once per fault. See [When it is reported](docs/control-plane/README.md#when-it-is-reported).

### Changed
- **No extra login to approve or reject in the web UI** when you are still signed in at your login provider: the UI renews the login for changes by itself. If the provider has to ask you something, you get the link to sign in as before. See [Approve from the UI](docs/ui.md#approve-from-the-ui).

## [0.21.0] - 2026-12-28

> **If you use the chart `kur8io-ui`, uninstall it before you upgrade** and move its values under `ui`: see [Move from the chart `kur8io-ui`](docs/ui.md#move-from-the-chart-kur8io-ui). Kuratio's chart does not install while the old one is there and `ui.enabled` is on.
>
> The fault-injection suites, also the k3s lab, were **not run** for this release: no rule, action or safety check changed.

### Added
- **The web UI is part of Kuratio** — in this repository, image and chart, with the same version. Turn it on with `ui.enabled=true`; it is off by default. See [Web UI](docs/ui.md). It was the project `kur8io-ui` until v0.11.0, whose changes are in [its own changelog](https://github.com/mnorrsken/kur8io-ui/blob/main/CHANGELOG.md). The Linux binaries for outside the cluster are on the GitHub release of Kuratio now.
- **The check `kuratio-pod-failing` also covers the pod of the UI.**

### Changed
- **The upgrade command uses `--reset-then-reuse-values`** instead of `--reuse-values` (Helm 3.14 or newer), so that new values such as `ui` get their defaults.

## [0.20.0] - 2026-12-28

> **Apply the CRDs before the upgrade**: a `Check` has the new field `spec.variables`, and seven built-in checks use it. Without it these checks are not `Ready` and see nothing.
>
> The fault tests of the changed checks pass on kind. The other fault-injection suites, also the k3s lab, were **not run** for this release.

### Added
- **`variables` in a Check** — name a value once and use it in `faultWhen`, `nodeName` and the evidence, as `variables.<name>`. See [Write a check](docs/write-rules.md#write-a-check).

### Changed
- **Eight built-in checks say things once**: those about blocked drains, broken PodDisruptionBudgets, K8up and Velero backups, BGP routers and pods that nobody schedules repeated a large part of `faultWhen` in their evidence. They find the same faults and show the same evidence as before.

### Removed
- **The evidence `crash-loop` of `storage-csi-driver-pod-not-ready`**, and the condition on it in `storage-restart-csi-driver-pod`. It was always `false`: the check leaves out pods in a crash loop. A runbook of your own that reads it must not any more.

## [0.19.0] - 2026-12-28

> **Apply the CRDs before the upgrade**: a `Remediation` has the new field `status.incidents`. Without it Kuratio shares repairs all the same, but does not show for which incidents.
>
> Remediations that already wait during the upgrade stay separate.
>
> The fault tests of k3s servers (three in Docker, with a new one for this) and those of the kubelet on kind pass. The other fault-injection suites, also the k3s lab, were **not run** for this release.

### Added
- **One approval for the same repair** — incidents whose runbooks do exactly the same on the same target now share one `Remediation`. When k3s stops on a server you approve one restart, not one each for the kubelet and etcd. `status.incidents` lists the incidents it is for. After the repair each one is checked on its own, and one that is still there becomes `Undiagnosed`. A rejection counts for all. See [Approve a repair](README.md#approve-a-repair).
- **`incidents` in notices** about a repair that waits: there is one notice for all of them, with their highest severity.

### Changed
- **The cooldown counts per action, not per runbook**: `node-restart-k3s-server` no longer restarts k3s right after `etcd-restart-k3s-server` did. This holds for the node agent without the API too.

## [0.18.0] - 2026-12-28

> **Apply the CRDs before the upgrade**: there is a new kind, `NodeCheckReport`. Without its CRD Kuratio runs as before, but shows no results of the nodes.
>
> The new fault test and two older ones pass on kind. The other fault-injection suites were **not run** for this release.
>
> **Own RBAC:** the agent and the controller have new rights on `nodecheckreports`. The chart sets them.

### Added
- **Results of the checks on each node** — a new kind, `NodeCheckReport`, one per node: `Pass`, `Fault` or `Error` for each check that the node agent runs, since when, and why there is no answer. The agent writes it when a result changes, and else every 5 minutes. A report older than 15 minutes says nothing about the node now. See [See what the checks see](README.md#see-what-the-checks-see).

### Changed
- **`RESULT` of the checks that the node agents run** is no longer empty: it is the worst of all nodes.

## [0.17.0] - 2026-12-27

> **Apply the CRDs before the upgrade**: there is a new kind, `IncidentGroup`. Without its CRD Kuratio runs, but groups nothing.
>
> The new fault test and two older ones of the kubelet pass on kind. The other fault-injection suites were **not run** for this release, and the new label was not tried with a real Alertmanager.
>
> **Alertmanager:** alerts have a new label `group`. One that already fires during the upgrade stays without it.

### Added
- **Incident groups** — incidents whose faults began within 5 minutes of each other are listed in one `IncidentGroup`, the one seen first at the top: `kubectl get incidentgroups`. Kuratio only looks at the time, so seen first does not mean that it is the cause. It changes nothing about what Kuratio does. See [See what belongs together](README.md#see-what-belongs-together).
- **`group` in notices** — in the webhook's JSON and as a label of the alert, so that Alertmanager can put them in one message (`group_by`). Every incident keeps its own notice. The first notice of a fault without a `for` waits up to 10 seconds for its group.
- **`status.faultStartTime` on incidents** — when a node agent saw a fault that it could only report later, because the API was away. The check's `for` still counts from the report.

## [0.16.0] - 2026-12-25

> **Apply the CRDs before the upgrade**: the built-in checks use the new field `severity`.
>
> One fault test ran on kind, to see the severity on real incidents. The fault-injection suites were **not run** for this release; no condition of a check changed.
>
> **Alertmanager:** a route or silence for `alertname = KuratioUndiagnosed`, `KuratioRemediationHeld` or `severity = warning` no longer matches all alerts of Kuratio. Use `alertname =~ "Kuratio.*"`.

### Added
- **Severity** — each check has a `severity`: `critical` (something is down now, or data is at risk), `warning` (it works with less safety, or will break soon) or `info` (no hurry). It is on the incident, in `kubectl get incidents` and in the webhook's JSON. It changes nothing about what Kuratio may do. Your own checks are `warning` until you set it. An open incident gets it at the next run of its check.

### Changed
- **Alerts have the incident's severity**; it was always `warning`. The names of critical and info alerts end in `Critical` and `Info`, because the usual inhibition rules of Alertmanager would else mute all warnings while one critical alert fires.

## [0.15.0] - 2026-12-25

> **Apply the CRDs before the upgrade**: a new rule uses a new node probe.
>
> The new fault tests pass on kind, with some waiting times shortened. The older CloudNativePG fault tests passed on a build from shortly before the release. The other fault-injection suites were **not run** for this release.
>
> The domain `kuratio` is new: a Policy that does not name it gives it its `defaultMode`.

### Added
- **Kuratio watches itself (new domain `kuratio`)** — a check that cannot read what it looks for opened and closed nothing, and nobody was told. After 15 minutes there is now an incident with the reason. Also reported: plugins that the Policy lists but that do not run, and pods of Kuratio that crash, cannot start or are missing. A plugin that hangs is restarted (low risk). See [the domain `kuratio`](docs/kuratio/README.md).
- **CloudNativePG: why an instance does not answer** — the reason names the node that asked and the NetworkPolicies that limit who may connect to the instance.
- **Condition `Answering` on Checks** that the controller runs: whether the last run had an answer, since when, and why not.
- **Node probe `AgentChecks`**, and for plugins the fields `unknown` and `later` (`sdk.Unknown`, `sdk.Later`) of a target: why it cannot be judged, or what it waits for.

### Changed
- **`RESULT` of a check whose objects cannot be read**, such as without the right to, is now `Error`. It kept the last result before.
- **The CloudNativePG plugin may list NetworkPolicies.**
- **Kuratio's pods** have the new labels `app.kubernetes.io/part-of: kuratio` and, for plugins, `kur8io.nlforge.se/plugin`, so they are replaced once in the upgrade.

## [0.14.1] - 2026-12-25

> **Apply the CRDs before the upgrade**: the new rules use new actions.
>
> The new fault test of a lost node passes on kind. Fencing was tested on kind with a **stand-in for the watchdog device, not with a real one**; try it on your own nodes before you rely on it. The other fault-injection suites were **not run** for this release. 0.14.0 was tagged but not published.

### Added
- **Lost nodes** — a node that does not answer for 5 minutes opens an incident. Its pods and ReadWriteOnce volumes stay with it, because it may still run. After you have made sure that the machine is off, approve the remediation: Kuratio marks the node with Kubernetes' taint `node.kubernetes.io/out-of-service`, and the pods and volumes move to other nodes. The mark is removed when the node is back. This approval always comes from a human: `autoApprove` does not count for it. See [Lost nodes and fencing](docs/node/fencing.md).
- **Fencing** (`agent.fencing.enabled`, off by default) — the same without a human. A node that is cut off, while other nodes are not, is reset by its own watchdog, and Kuratio marks it once that is certain: about 11 minutes after the node was lost. Needs the watchdog and at least 3 nodes.
- **Actions `MarkNodeOutOfService` and `RemoveOutOfServiceTaint`** for your own runbooks.

### Changed
- **The policy packs `node-recovery` and `unsafe`** also remove the mark from a node that is back, and with fencing set it.

## [0.13.0] - 2026-12-24

> The new fault tests pass on kind (`make test-fault-platform`), with some waiting times shortened. The other fault-injection suites were **not run** for this release.
>
> The domains `gitops` and `backup` are new: a Policy that does not name them gives them its `defaultMode`.

### Added
- **Argo CD (new domain `gitops`)** — a pod that hangs is restarted (low risk), and so is an application controller that looks healthy but does nothing while a refresh, a sync or a new application waits for it. Reported: Argo CD that cannot start, applications of the infrastructure namespaces that cannot sync, and one incident when most applications cannot be loaded.
- **Backups (new domain `backup`)** — reports K8up and Velero schedules whose newest backup failed or that made no backup for too long, failed K8up checks and prunes, Velero storage that is not available, and operators that cannot start. Nothing is repaired.
- **cert-manager** — a controller or cainjector that hangs is restarted (low risk). Issuers that are not ready and pods that cannot start are reported. The incident of a certificate now has the state and reason of its ACME orders and challenges.
- **`make test-fault-platform`** — fault tests of the above on kind.

### Changed
- **The controller may read** cert-manager's issuers, orders and challenges, Argo CD's Applications, and the schedules, runs and storage objects of K8up and Velero. An Application can hold passwords in its Helm values: Kuratio leaves the sources out of the evidence, also those that Argo CD copies into the status.

## [0.12.0] - 2026-12-24

> The fault-injection suites were **not run** for this release. No probe, action or rule changed; the policy packs are tested against an API server, not on a whole cluster.

### Added
- **Policy pack `suggest`** — `policyPack: suggest` installs a Policy in which every domain proposes repairs and each one waits for approval. Like `node-recovery`, it is refused with `manager.hostNetwork: false`.
- **Documentation for your own rules** — [Write your own checks and runbooks](docs/write-rules.md) is a guide with a tested example. A new reference lists every [check source](docs/reference/sources.md), [node probe](docs/reference/probes.md), [action](docs/reference/actions.md) and [plugin](docs/reference/plugins.md) with parameters, results, limits, an example and the built-in rules that use it.
- **`pkg/catalog`** — the same lists as a Go package without dependencies on the operator, for programs such as Kuratio UI. Tests compare it with the API, the probes and the plugins.

### Changed
- **Policy pack `node-recovery` proposes the other repairs** — the domains other than `node` were in `observe` and are now in `suggest`. What it does by itself is the same. **After the upgrade, open incidents in those domains get remediations that wait for approval**, and notifications about them if you have set those up. The pack now also lists the actions of the `ceph` and `cnpg` plugins; without that they cannot be proposed.

## [0.11.0] - 2026-12-24

> The fault-injection suites were **not run** for this release. The deletion of incidents is tested against an API server, not on a whole cluster.

### Added
- **Old resolved incidents are deleted** — 30 days after an incident was resolved, or its fault was last seen, it is deleted with its remediations. Until now they stayed forever. The new Policy field `incidentRetention` changes the time (at least `168h`); `0s` keeps all. Without a Policy it is 30 days too. Open and `Undiagnosed` incidents are never deleted. **The first start after the upgrade deletes the resolved incidents that are already older**; to keep them, apply the CRDs and set `incidentRetention: 0s` before the upgrade.

### Changed
- **The controller may delete Incidents.**

## [0.10.2] - 2026-12-24

> The full fault-injection suites were **not run** for this release. The tests of the broken webhooks and of the NetworkPolicies that block DNS pass on kind.

### Fixed
- **Incidents without evidence about their target** — the evidence bundle had the error `check … does not say which API group … is in` in place of the target. This was so for CustomResourceDefinitions with a broken conversion webhook, for NetworkPolicies and (Baseline)AdminNetworkPolicies that block DNS or the API, for volume claims that fill up or are not provisioned, and for the targets of the Ceph and CloudNativePG plugins. Targets that are not API objects, such as a pool in Ceph, no longer give this error.

### Changed
- **The controller may read** single CustomResourceDefinitions and NetworkPolicies (before, it could only list them), and Rook's `CephCluster` and CloudNativePG's `Cluster`.

## [0.10.1] - 2026-12-23

> The full fault-injection suites were **not run** for this release. The OpenShift tests pass on the OKD lab, on the code from before the merge with 0.9.0. The older OVN-Kubernetes tests were not run with the changed OVN plugin. 0.10.0 was tagged but not published.

### Added
- **EgressIPs that do not work** (OKD, OpenShift) — the pods' traffic then leaves with the address of their node, and nothing in the cluster fails. Reported: an EgressIP that no node holds, with OVN-Kubernetes' reason, one that is held only in part, and an EgressService without a node. With the OVN plugin also the case that the status hides: the EgressIP is assigned, but OVN's database on a node does not have it for a pod. The runbook `networking-restart-ovnkube-node-egressip` restarts the node's `ovnkube-node` pod, high risk, with approval. New probe `EgressIP`.
- **AdminNetworkPolicy** — the checks for policies that block DNS or the API evaluate AdminNetworkPolicies and the BaselineAdminNetworkPolicy, and name them. Before, one such policy turned these checks off for the whole cluster. They also find the DNS server of OKD and OpenShift.
- **Multus** (OKD, OpenShift) — in `enforce`, a Multus daemon that hangs is restarted (needs the OVN plugin; new probe `Multus`). A pod that asks for a network that does not exist, or that it may not use, is reported.
- **More for OKD and OpenShift** — with the OVN plugin: a pod without a port in OVN, or a port without a pod (new probe `LogicalPorts`), repaired with approval. Reported only: router pods that are not ready, Routes that a router refuses, and AdminNetworkPolicies, EgressFirewalls, EgressQoS, external routes and UserDefinedNetworks that OVN-Kubernetes takes but does not enforce.

### Changed
- **The OVN plugin reads more** — the node's northbound database, the socket of Multus, and pods, namespaces, Nodes and EgressIPs from the API. It had no API access before. Values `plugins.ovn.databaseDir` and `plugins.ovn.multusDir`.
- **The controller may read** OVN-Kubernetes' objects, (Baseline)AdminNetworkPolicies and OpenShift Routes.
- **`cni-recreate-stuck-pod` leaves pods alone that wait for a Multus network they cannot have** — a new pod would ask for the same.

## [0.9.0] - 2026-12-23

> The full fault-injection suites were **not run** for this release. The tests of the new checks, of the five k3s server repairs and of the changed connection to the API servers pass.

### Added
- **Broken and leftover webhooks** — reported: any admission webhook, and any conversion webhook of a CustomResourceDefinition, whose Service or pods are gone, that does not answer, or whose certificate does not fit the `caBundle`. Until now only a webhook that blocked creates in Kuratio's own namespace was found. The controller connects to each webhook's Service and checks the certificate; it sends no request. New check source `Webhooks`.
- **What holds a drain** — reported: each pod on a cordoned node that the API server refuses to evict, with the PodDisruptionBudget that is the reason, in all namespaces. In the infrastructure namespaces also a budget that can never work: its pods cannot be counted (a DaemonSet with `maxUnavailable`), or another budget covers the same pods.
- **Stored objects that fill the API server's memory** — reported: a kind whose objects take more than 100 MiB and 1% of the control-plane node's memory, such as a scanner's reports. Needs Kubernetes 1.34. New probe `APIServerStorage`.
- **FRR does not take its configuration** — reported per node, with FRR's message (MetalLB in its FRR-K8s mode).
- **Volumes that nobody deletes** — reported: a volume with the policy `Delete` that is still there 30 minutes after its claim went.
- **For your own Checks** — a check that aggregates can have a `where`: an expression that is evaluated for each object, and only the objects it is true for are in `objects`.
- **Fault tests for the repairs that restart a k3s server** — `make test-fault-k3s-ha` makes three k3s servers in Docker and tests all five of these runbooks, with their approval.

### Fixed
- **A control-plane node whose API server hangs** — a frozen API server still accepts connections, so the agent and the controller on that node kept trying it and reported nothing. Now a server that takes a connection and says nothing is tried after the others for a minute.
- **Thousands of failed pods on a slow node** — `capacity-failed-pods-left` and `capacity-eviction-storm` tested all failed pods in one expression, whose time grew with the square of their number. From about 2000 pods, fewer on a small machine such as a Raspberry Pi, they ran into the time limit and found nothing. Now each pod is tested by itself, up to the 5000 that a check reads.

### Changed
- **The controller may read more** — CustomResourceDefinitions (for their conversion webhooks) and frr-k8s's `FRRNodeState`. Apply the CRDs before the upgrade.

## [0.8.0] - 2026-12-23

> The full fault-injection suites were **not run** for this release. The tests of the new domain `networking` and of the Cilium plugin pass on kind; the older suites (basic, three control planes, k3s lab) were not run with the changed agent.

### Added
- **New domain `networking`: load balancers and BGP** (milestone 4) — in `enforce`, a MetalLB pod that runs but is not ready is restarted, and so are kube-vip when nobody holds the virtual IP of the control plane, and the routing pod of a node that lost all its BGP sessions while other nodes still have theirs. Reported only: a Service of type `LoadBalancer` without an address (names the full pools) or that no node announces, an invalid MetalLB configuration, and a router that no node has a session to. Without MetalLB and kube-vip the checks pass. Fault tests: `make test-fault-networking`.
- **Ingress, Gateway API and certificates** — in `enforce`, a Traefik or ingress-nginx pod that runs but is not ready is restarted. Reported only, with the reason the controller gives: Gateways and HTTPRoutes that do not work, and cert-manager certificates that are not ready or were not renewed in time.
- **The network between nodes** — the agents on the nodes send each other packets, small and as large as the link allows, every minute. Reported: a node that cannot reach another one, also when only one direction is broken, and a wrong MTU, with a size that does get through. This uses **UDP port 8084 on every node** (`agent.nodeNetworkPort`, `0` turns it off): open it between the nodes in a firewall. The agent answers nodes of the cluster only. New probe `NodeNetwork`.
- **Services** — in `enforce`, UDP connection tracking entries that still send a Service's packets to a pod that is gone are deleted on the node, so that a sender that never pauses reaches a new pod. TCP is left alone. Reported only: an infrastructure Service whose ready pods are not in an EndpointSlice, and a slice with a pod that is gone. New probe `StaleConntrack`, new action `FlushStaleConntrack`.
- **NetworkPolicies** — reported: a policy that keeps pods in the infrastructure namespaces from the cluster's DNS server or the API servers, and one on the DNS server that keeps pods out. The incident names the policy. New check source `NetworkPolicy`; it reads policies and sends no packets.
- **More Cilium checks** (Cilium plugin) — reported: pods whose network rules Cilium cannot write into the kernel, and BPF maps that are 90% full. The second needs Cilium's Prometheus metrics (`plugins.cilium.metrics`). New probes `EndpointRegeneration` and `MapPressure`.
- **For your own Checks** — a Kubernetes source can compare its objects with others: `related` lists them and the expressions see `related.<name>`. With `optional: true` a check on a kind that is not installed passes, instead of being invalid. Apply the CRDs before the upgrade.

### Changed
- **The agent has the capability `NET_ADMIN`** — the kernel asks for it to read and change the connection tracking table. It had none before. `agent.staleConntrack: false` takes it away. The agent may also list Services.
- **The controller may read more** — MetalLB's address pools and states (not its BGP peers, which can hold a password), Gateways, HTTPRoutes, cert-manager's Certificates and NetworkPolicies. Of Cilium's, Calico's and cluster-wide network policies it needs to know only that they are there.

## [0.7.0] - 2026-12-22

> The full fault-injection suites were **not run** for this release. The tests of the new domain `capacity` pass on kind; the one with a wrong clock (k3s lab) was not run.

### Added
- **CloudNativePG plugin** — new domain `database`. `plugins.cnpg.enabled` installs a cluster plugin for PostgreSQL run by CloudNativePG (`plugins.cnpg.namespaces`, default all), on the controller's nodes. `database-cnpg-replica-broken` finds a replica that gets no WAL and does not catch up for 10 minutes, also when CloudNativePG calls the cluster healthy. Runbook `database-cnpg-restart-replica` (low risk) replaces its pod. When its log proves that the data is of no use, `database-cnpg-recreate-damaged-replica`, `-outdated-replica` or `-diverged-replica` (high risk) has the CloudNativePG operator delete the replica with its volumes and copy the primary again; needs CloudNativePG 1.28.2. The plugin checks the reason, the primary and the cluster again right before it acts, and never touches a primary; a ValidatingAdmissionPolicy holds it to that. Detect only: no primary, a cluster that needs a human, missing instances, failing WAL archiving, a failed backup, and the operator being down. The Policy must list the plugin with its actions: `{name: cnpg, actions: [RestartReplica, RecreateReplica]}`. The policy pack `unsafe` does, and so makes replicas again without asking. Fault tests: `make test-fault-cnpg`.
- **Plugin guide** — [`docs/plugins.md`](docs/plugins.md) says how to build a plugin, with a small sample in `examples/plugin-sample`. The sample has a build tag, so only `make sample-plugin` builds it. AI agents get the same as a skill, `.claude/skills/build-plugin`.
- **New domain `capacity`: a node's disk that fills up** (milestone 3) — the agent finds a disk that is 80% full, or that will be full within a day at its present speed, before the kubelet evicts pods. In `enforce` it removes images that no container has used for 24 hours, largest first and only until the disk is below 65%, and deletes old files of the systemd journal down to 500 MiB. A pod with more than 1 GiB of logs is reported. New probes `NodeFilesystems` and `ContainerLogs`, new actions `RemoveUnusedImages` and `VacuumJournal`. Apply the CRDs before the upgrade.
- **Pressure and evictions** — a node under memory, disk or PID pressure for 10 minutes, and 10 evictions in the cluster within 30 minutes, are reported. 10 or more failed pods that a ReplicaSet has already replaced are deleted in `enforce`, an hour after they failed (new action `RemoveFailedPods`). Failed pods of Jobs stay.
- **Kernel limits and the clock** — a node that uses 80% of its connection tracking table, open files or processes, or has no inotify instances left, is reported with the sysctl to change and a proposed value. When the time service (chrony, systemd-timesyncd, ntpd) does not run, or the clock is 5 seconds off the API servers' on other nodes, the service is restarted in `enforce`. New probes `KernelLimits` and `TimeSync`, new action `RestartTimeSync`.
- **Limits, quotas and blocked drains** — reported with a proposed value, never changed: infrastructure containers that are OOM-killed or slowed down by their CPU limit, infrastructure pods that no node has room for or that a ResourceQuota or LimitRange refuses, and PodDisruptionBudgets that block every drain. Infrastructure is `kube-system`, Kuratio's own namespace and the new `infraNamespaces` in the Policy. New probe `CPUThrottling`.
- **For your own Checks** — `infraNamespaces: true` in a Kubernetes source, and the variables `infraNamespaces` and `cordonedNodes`.

### Changed
- **The agent mounts `/var/log`** — read-write, to see the sizes of logs and to delete old journal files.
- **The controller may read PodDisruptionBudgets.**

### Fixed
- **The agent's connection to systemd closed too early** — it ended with the check that had opened it, so another check or a restart that used it at that moment failed with `use of closed network connection`. It now stays open.

## [0.6.1] - 2026-12-22

> The fault-injection suites were **not run** for this release.

### Changed
- **A plugin gets a minute to start** — a check whose plugin cannot be reached, as during an update, keeps its last result and tries again. Only after a minute is it an error, with a `PluginFailed` Event (cluster plugins) or a log and journal entry (node plugins).

### Fixed
- **Old plugin version in `status.plugins`** — a plugin that restarted between two calls kept the version, probes and actions it had before. A new probe or action was then not found until a call failed.
- **Entries of nodes without a controller in `status.plugins`** — when the controller moved to another node, its cluster plugins stayed listed there and were never updated. The leader now removes them.

## [0.6.0] - 2026-12-22

> The fault-injection suites were **not run** for this release.

### Added
- **`NodeAgent` condition on the Policy** — `True` when Kuratio is installed with the node agent, `False` with `agent.enabled: false`, so that a UI can see it. It says nothing about the agent's health on a node. Without a Policy it is not reported. No CRD change.
- **Go package `pkg/decision`** — says what happens to a diagnosed incident as far as the Policy and the Runbook settle it (`Decide`): record, report to a human, skip, wait for approval, or run, with the reason. For other programs that show what comes next, such as Kuratio UI. The controller's safety gate uses the same function.

## [0.5.0] - 2026-12-22

> The fault-injection suites on kind, three control planes and the k3s lab were
> **not run** for this release. The Cilium suite passed on an earlier commit,
> before the OVN-Kubernetes rules and the changes for running without the agent.
> The OVN-Kubernetes tests passed on the OKD lab, also before the latter.

### Added
- **OVN-Kubernetes plugin and rules** — for OVN-Kubernetes as OKD and OpenShift run it. `plugins.ovn.enabled` installs a node plugin with one probe, `NodeHealth`: it reads the metrics that `ovnkube-node` serves on the node's loopback address (`plugins.ovn.ovnkubeMetrics`, `plugins.ovn.ovnMetrics`) and finds a hung `ovnkube`, `northd` or `ovn-controller`. A metric that is missing counts as unknown, not as a fault. Runbooks, all high risk: `cni-restart-ovnkube-node` for that, `cni-restart-ovnkube-node-not-ready` for a pod that stays not ready, and `cni-restart-ovnkube-control-plane` when nobody renews the control plane's Lease. While `ovnkube-node` restarts, new connections from pods to the outside fail for about a second; other traffic of running pods goes on. Open vSwitch down on a node (`cni-ovn-vswitchd-down`, `cni-ovn-ovsdb-down`) is only reported. Kuratio has no OKD adapter yet: keep the other domains in `observe` there. Fault tests on an OKD lab VM: `make test-fault-okd`.
- **Running without access to the nodes** — for watching a cluster. `manager.hostNetwork: false` (new) puts the controller on the pod network; it then uses the `kubernetes` Service or `apiServer.extraEndpoints`, and mounts no host folder unless the Ceph plugin is on. Together with `agent.enabled: false` nothing runs as root on the nodes and the namespace can have the Pod Security level `restricted`. The controller then stops working when the CNI does, so the chart refuses `policyPack` `node-recovery` and `unsafe` with it.

### Changed
- **`agent.enabled: false` is supported** — before, repairs that need the node agent were still proposed, and failed after a timeout. Now the controller knows that the agent is off (new flag `--node-agent`): such an incident is `Undiagnosed` in `suggest` and `enforce`, and such a Remediation is skipped (`NoNodeAgent`). A repair that restarts a control-plane component's pod waits, since nothing knows the health of etcd. The chart leaves out the checks that only the agent runs, and refuses the `flannel`, `cilium` and `ovn` plugins and `policyPack: node-recovery` without the agent.
- **No kube-proxy restart on OVN-Kubernetes** — it has no kube-proxy, so `kube-proxy-restart-pod` failed there. `kube-proxy-service-unreachable` is now reported at once on such a node. It and the two node network checks have the new evidence `ovn`.

## [0.4.1] - 2026-12-22

> The fault-injection suites were **not run** for this release.

### Fixed
- **Watchdog on an existing install** — turning `agent.watchdog.enabled` on (or off again) failed when another tool than the first one applied the chart, such as Argo CD after Helm: the API server refused the agent DaemonSet, because the old `allowPrivilegeEscalation` and `capabilities` stayed next to `privileged`. The chart now sets all three in both cases. A patch that sets them by hand can go.

## [0.4.0] - 2026-12-22

> The full fault-injection suites (kind, three control planes, Cilium, k3s) were
> **not run** for this release. The Ceph rules and the `node-recovery` reboot
> were tested one by one on the k3s lab.

### Added
- **Documentation** — a new README (install, policy, safety, daily use, troubleshooting) and a folder per domain in `docs/`, with every check and runbook and what to do about the faults Kuratio only reports.
- **Policy packs** — chart value `policyPack` installs a ready-made Policy: `observe` (everything observes), `node-recovery` (only brings back nodes that stop responding: restarts the kubelet, k3s-agent or runtime, frees memory, reboots as the last step) or `unsafe` (runs every runbook without asking). `none`, the default, installs no Policy, as before. New Policy field `spec.autoApprove` names high-risk runbooks that run without approval in a domain in `enforce` (`"*"` for all); it is empty by default, and blast radius, quorum, rate limits, cooldown and the circuit breaker hold as before. Apply the CRDs by hand before using a pack on an existing install.
- **Nodes in maintenance** — a cordoned node (`kubectl drain`, `kubectl cordon`), and a node that became Ready less than 5 minutes ago (back from a reboot; Policy `spec.settlePeriod`, `0s` turns it off), is in maintenance: Kuratio opens no new incident on it and reopens none. An incident whose fault was already present stays. The controller lists these nodes in the Policy's new `status.maintenance`. A node that is not Ready is not in maintenance on that account: a crashed node or a stopped kubelet is still repaired. Node and Plugin checks get the CEL variable `maintenanceNodes`; `cni-cilium-node-connectivity` no longer reports nodes it cannot reach when all of them are in maintenance.
- **Cluster plugins** — a Plugin Check source and a Plugin Runbook step take `scope: Cluster`: the controller leader then calls the plugin on the node it runs on, for something cluster-wide such as a storage backend. Such a probe names its own targets (`targets`: kind, namespace, name, node), one incident each. Cluster plugins serve their sockets in `/run/kur8io/cluster-plugins` with the controller's group (`podSecurityContext.runAsGroup`, new: 65532), and every controller replica lists the ones on its node in the Policy's `status.plugins` with `scope: Cluster`. The agent admission policy keeps those entries out of the agents' hands.
- **Storage rules for any CSI driver** — new domain `storage` (`charts/kur8io/rules/storage`). Low risk: restart a CSI driver pod that is not ready for 5 minutes (controller and node pods, found by their sidecar images; not when crash-looping, which is reported), recreate a pod whose mount fails for 10 minutes once its node has no other storage incident, delete a VolumeAttachment whose node has been gone 10 minutes (new action `DeleteVolumeAttachment`), and restart the leader of a provisioner that gives no answer to a claim waiting 10 minutes (new action `RestartProvisioner`, found by its leader-election Lease; it does nothing after a recent `ProvisioningFailed`). Detect only: a driver not registered on a node, provisioning that fails, an attach that fails, a VolumeAttachment stuck detaching, and a claim or volume terminating for an hour. Kubernetes checks get the CEL variable `nodeNames`, and Event checks with `involvedObject` can set `getInvolvedObject`: the controller reads the live object each Event is about, as `involved` (at most 100 per run, most recent Events first). The CSI pod checks use it to start from the kubelet's `Unhealthy` and `BackOff` Events instead of listing every pod. The controller can read claims, volumes, VolumeAttachments, CSI drivers and nodes, storage classes and Leases, and delete VolumeAttachments. Fault tests on kind with the CSI hostpath driver (`TestStorage*`, a CI job of their own).
- **Rule `storage-volume-filesystem-error`** — new node probe `VolumeMounts` reads the node's mount table (the agent mounts the host's `/proc` read-only at `/host/proc`) and finds the kubelet's volume mounts whose filesystem failed: read-only under a read-write mount (btrfs, and ext4 before Linux 6.6, after an error), or ext4 with errors counted since its last fsck (from `/sys/fs/ext4`; since Linux 6.6 ext4 shuts down after an error and the mount still says read-write). Detect only; the evidence names the pods (by UID) and volumes. Volumes that are read-only on purpose are left out.
- **Growing claims that fill up** — rule `storage-volume-nearly-full`: new node probe `VolumeStats` asks the node's kubelet for `/stats/summary` (the agent's token; the kubelet's serving certificate is trusted only if it is one of the node's own files, `/var/lib/kubelet/pki` or k3s's `serving-kubelet.crt`; the agent's RBAC gains `get` on `nodes/stats`). Each claim on the node is a target of its own: a node probe can now name targets, like a cluster plugin. A claim is a fault when 90% of its space or inodes is used, or when it is half full and will be full within a day at the rate it grew over the last 30 to 60 minutes. New action `ExpandPVC` grows it by half its size (at least 1Gi) up to its cap, then waits until the volume has grown: the claim's annotation `kur8io.nlforge.se/max-size`, or else the Policy's new `spec.volumeExpansion.maxSize`, unset by default (so nothing grows without approval until one is set). Runbook `storage-expand-pvc` (low risk) grows a claim below its cap; `storage-expand-pvc-past-cap` (high risk, `expandPVC.pastCap`) grows one at its cap, or with none, one step past it after approval. Never grown: a claim with `kur8io.nlforge.se/expand: "false"`, whose StorageClass does not allow expansion, that is already being resized, or that Argo CD, Flux or a controlling owner manages without the max-size annotation (with it, the safety gate lets `ExpandPVC` through, and never past it). Such an incident is Undiagnosed with the reason. Runbook `diagnosis.when` gets the CEL variable `expansion`. The controller can patch claims.
- **Ceph plugin** — `plugins.ceph.enabled` installs a cluster plugin for Ceph run by Rook (`plugins.ceph.namespace`, default `rook-ceph`), on the controller's nodes. It reads the CephCluster, the daemons' pods and the active mgr's metrics, needs no Ceph key, and has rights in that namespace only (list, and delete pods). Rules: `storage-ceph-health`, `storage-ceph-pool-near-full` (80% used) and `storage-ceph-pgs-stuck` are detect only; warnings that a drained node causes wait until no node is in maintenance. `storage-ceph-daemon-down` finds an OSD that is down or a monitor out of quorum for 5 minutes; runbook `storage-ceph-restart-daemon` (low risk) replaces its pod when the daemon crashed and every placement group is active without it, and the monitors keep a majority. The plugin checks this again right before it deletes the pod, and in dry run, and refuses when Ceph leaves anything out. The Policy must list the plugin with the action: `{name: ceph, actions: [RestartDaemon]}`. Fault tests on the k3s lab with Rook-Ceph (`TestCeph*`).
- **Rule `node-cordoned-too-long`** — a node cordoned for more than 2 hours (from the time on its `node.kubernetes.io/unschedulable` taint) is reported, detect only, so a node that does not come back from maintenance is not forgotten.

### Fixed
- **Webhook, APIService and kubelet CSR runbooks never ran.** The safety gate refused `RestartServicePods` and `ApproveKubeletServingCSR` as changes to an object whose owner it could not check (`ManagedElsewhere`). They restart pods and approve a CSR, like the other actions that leave desired state alone, and now pass that check. Found by the fault tests in CI.

## [0.3.0] - 2026-12-18

> The fault-injection tests (kind and the k3s lab) were **not run** for this
> release, so the new CNI rules and plugins are tested only by unit and
> envtest tests and one manual run on kind with Cilium.

### Added
- **Plugin interface `v1alpha1`** — gRPC over a Unix socket in `/run/kur8io/plugins` (`proto/kur8io/plugin/v1alpha1`, Go SDK in `pkg/plugin/sdk`). A plugin runs as its own DaemonSet and offers probes and actions. New Check source `Plugin` and Runbook action `Plugin`; the node agent calls only plugins listed in the Policy's new `spec.plugins` (actions by name), and reports what it found on its node in `status.plugins`. A plugin action's risk is the higher of the runbook's and the plugin's; one no agent has declared counts as high. Checks and Runbooks that use a plugin get a `Plugins` condition. New metric `kur8io_plugin_calls_total`.
- **Flannel and Cilium plugins** — `plugins.flannel.enabled` and `plugins.cilium.enabled` in the chart, one image for all. Flannel (DaemonSet or k3s): probe `Backend` (subnet file, the backend's interface, routes to the other nodes' pods, MTU). Cilium: probes `AgentHealth` (the agent's status over its socket, IPAM use) and `NodeConnectivity` (cilium-health). Checks that call a plugin, and Runbooks only for them, are installed only when that plugin is enabled.
- **CNI rules** — a broken Flannel on a node restarts its pod or k3s-agent (k3s server: high risk); a Cilium agent that does not answer or is not Ok, and a Cilium or Flannel pod that is not ready, are restarted; the Cilium operator only with approval. `NetworkUnavailable` uses the node-network runbooks. A node whose network does not come back can be rebooted as a last resort, with approval. Pods stuck on sandbox creation are recreated (controller-owned only) once the node has no other CNI incident. Stale host-local IP allocations (container gone, older than 10 minutes) are released by the new node-side action `ReleaseStaleIPs`, low risk. Detect only: a host-local or Cilium pod range 95% full, Cilium nodes that cannot reach each other, and an MTU that differs from Flannel's.
- **Kubernetes source `involvedObject`** — for Events: the incident is about the Event's object, on the node in `source.host`, and all Events about one object count toward one incident.
- **Precondition variables `nodeIncidents` and `targetObject`** — the other open incidents on the incident's node, and the live target if it is a Pod or Node.
- **Fault tests** — `make test-fault-cilium` (kind with Cilium) and new CNI tests for kind and the k3s lab.
- **DNS rules** — new Check source `Endpoints`: the controller probes each ready endpoint of a Service by its own address, one incident per Pod (probe `DNS`: a TCP connection to the port, then a type A query per name, with the reply's rcode). A CoreDNS pod that is ready but gives no DNS reply while its port opens is deleted (`targetOnly`); one it cannot reach is left to a human. An upstream that fails (SERVFAIL or no reply for the root) is detect-only.
- **kube-proxy rule** — probe `ServiceProxy` connects from the node to the kubernetes Service's ClusterIP and to the API servers directly. When only the ClusterIP fails (kube-proxy's rules lost), kube-proxy on that node is restarted: its pod on kubeadm, k3s-agent on k3s (k3s on a server: high risk). New domain `kube-proxy`.
- **etcd rules** — probe `Etcd` reads the node's own member on its metrics listener (`/health`, `/metrics`, no certificate). A hung or crashed member is restarted (`RestartStaticPod` of `etcd` on kubeadm, k3s.service on k3s, high risk); a database at 80% of its quota and at least 30% free space is defragmented by the new node-side action `EtcdDefragment`. Both only while the other members keep quorum. No leader, a full database and `NOSPACE` are left to a human (NOSPACE: agent journal and metric only, since etcd refuses writes). New domain `etcd`. The agent mounts the etcd certificate folder read-only.
- **API server rule** — on kubeadm control-plane nodes the agent asks its own API server for `/readyz` (probe `APIServerReadyz`, cluster CA and the agent's token). One that stays not ready for a minute is restarted by the new node-side action `RestartStaticPod` (stops the static pod's container through the CRI; the kubelet starts it again), only while the other control planes keep quorum, and offline on its own node. New domain `control-plane`.
- **Scheduler and controller-manager rule** — a `kube-scheduler` or `kube-controller-manager` Lease in kube-system not renewed for a minute means no active leader; Kuratio restarts the instance on the last holder's node with `RestartStaticPod` (kubeadm), while the other control planes keep quorum.
- **Check `now` and `nodeName`** — Kubernetes-source checks get a CEL variable `now`, and `source.kubernetes.nodeName`, a CEL expression that names the node an incident belongs to (for node-side runbooks on other kinds than Node and Pod).
- **Detect-only rules** — the incident ends Undiagnosed and a human acts:
  - Crash loops of the API server, controller-manager, scheduler (kubeadm static pods), kube-proxy and CoreDNS: `CrashLoopBackOff`, or 3 or more restarts with the last exit under 5 minutes ago. A CoreDNS forwarding loop shows as this.
  - CoreDNS Deployment with fewer available replicas than wanted. Kuratio never scales it.
  - Pods the scheduler never looked at: one incident for the cluster, on the `kube-scheduler` Lease.
  - Namespace in `Terminating` for over 5 minutes. Finalizers are never removed. New domain `api-machinery`.
  - API server throttling: more than 10 requests a minute rejected with 429 by API Priority and Fairness, for 5 minutes. New node probe `APIServerFlowControl` reads the node's own API server `/metrics`; the agent's RBAC gains `get` on that URL.
  - etcd slow disk: WAL fsync p99 over 64 ms or backend commit p99 over 128 ms for 10 minutes. The `Etcd` probe now reports `walFsyncs`, `walFsyncP99Ms` and `backendCommitP99Ms`, from histogram changes between runs.
- **PLEG rule** — a kubelet whose PLEG is not healthy uses the container-runtime restart runbooks (containerd, CRI-O, k3s-agent; k3s server is high risk).
- **Admission webhook rule** — new Check source `Admission`: every minute the controller creates a Pod and a ConfigMap with dry run in its own namespace (nothing is stored). A webhook the API server cannot call is a fault on the webhook's Service. Its pods are restarted one at a time (low risk), unless the Service has no endpoints. Turning the webhook to fail open is never done. The chart adds a Role `admission-probe` that allows creating those two kinds in that namespace only.
- **APIService rule** — an aggregated APIService that is unavailable with reason `FailedDiscoveryCheck` gets the pods of its Service restarted. Both this and the webhook rule use the new action `RestartServicePods`.
- **Kubelet CSR rule** — a kubelet serving CSR waiting 5 minutes is approved by the new action `ApproveKubeletServingCSR`. It is always high risk (needs approval), and runs only when the node asked for its own names (signer, requester, group, usages, subject, and every DNS name and IP checked against the Node). Stuck kubelet client CSRs are Undiagnosed. The controller's RBAC gains CSR approval for the kubelet-serving signer only.
- **Certificate expiry rule** — new node probe `Certificates` reads the `.crt` and `.pem` files in the control plane's and the kubelet's certificate folders (kubeadm: `/etc/kubernetes/pki`, `pki/etcd`, `/var/lib/kubelet/pki`; k3s: `server/tls`, `server/tls/etcd`, `agent`). Certificates expiring within 30 days are a fault. On k3s, restarting k3s-agent or k3s renews them (runbooks `node-renew-k3s-agent-certificates` and `node-renew-k3s-server-certificates`, high risk, approval). kubeadm is detect only. The chart mounts these folders read-only into the agent.
- **Kubernetes source `fieldSelector` and `aggregate`** — `aggregate` judges all matching objects at once (`objects` in CEL) and gives one incident with a fixed target.
- **Fault tests** — new tests in `test/fault` for these rules, with a small test server image (`test/fault/testserver`, `kur8io-fault-server:dev`, Makefile variable `FAULT_SERVER_IMG`) that the `make test-fault*` targets build and load.

### Changed
- **RestartPod without parameters** restarts the incident's target Pod, as the API doc already said; it was refused before.
- **Agent mounts** — `agent.ipamDataDirs` (default `/var/lib/cni/networks`) read-write for `ReleaseStaleIPs`. A second ValidatingAdmissionPolicy lets each agent change only its own node's entries in `Policy.status.plugins`.
- **Rules** — the k3s node-network runbooks now need Flannel on the node (its annotation), so a k3s node with Cilium no longer restarts k3s-agent.
- **CRDs** — `Check` gained the Kubernetes source fields `fieldSelector` and `aggregate`, the source type `Admission` and the probes `Certificates` and `APIServerFlowControl`; `Runbook` gained the actions `ApproveKubeletServingCSR` and `RestartServicePods`. Helm does not upgrade `crds/`, so apply `charts/kur8io/crds/` by hand when upgrading.
- The safety gate counts a control-plane node with a faulty `etcd` incident as unhealthy for quorum.

### Fixed

- **No false incidents during an upgrade.** The new Checks reach the API before the new agents run, and an agent counted a probe it does not have as a fault on its node (`control-plane-apiserver-not-ready` on every control-plane node, Undiagnosed). Now it journals and counts it as an error, like a check that cannot be evaluated, and writes no incident.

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
