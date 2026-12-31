# Kuratio (kur8io)

Offline-first Kubernetes operators that detect and repair faults. They work from built-in
rules and need nothing outside the cluster. This repository has **two applications**:

| | Kuratio | Kuratio Workloads |
| --- | --- | --- |
| Looks after | The cluster itself: nodes, the control plane, etcd, the CNI, kube-proxy, DNS, admission webhooks and storage | The teams' own applications, in the namespaces that join |
| For | Those who run the cluster | Those who run applications in it, on OpenShift or any other Kubernetes |
| Helm chart | `kur8io` | `kur8io-workloads` |
| API group | `kur8io.nlforge.se`, cluster-scoped | `workloads.kur8io.nlforge.se`, in each namespace |
| Runs as | A controller, and an agent on every node | One Deployment, with no access to the nodes |
| Documentation | This page and [`docs`](docs/README.md) | [Kuratio Workloads](docs/workloads.md) |

Install one of them or both: neither needs the other, and neither touches the objects of the
other. They share the image and the version number.

**The rest of this page is about Kuratio for the cluster.** The applications of the teams are out
of its scope.

> **Status: pre-alpha.** The API (`kur8io.nlforge.se/v1alpha1`) may still
> change. The rules for nodes, control plane, etcd, CNI, kube-proxy, DNS and API
> machinery are in place (milestone 1). Storage, with Rook-Ceph, is in progress
> (milestone 2). A new install changes nothing in the cluster.

Contents: [What it covers](#what-it-covers) ·
[How it works](#how-it-works) · [Install](#install) ·
[First steps](#first-steps) · [Policy](#policy) ·
[Safety](#safety) · [Daily use](#daily-use) ·
[When the API is down](#when-the-api-is-down) · [Plugins](#plugins) ·
[Your own rules](#your-own-rules) · [Troubleshooting](#troubleshooting) ·
[Development](#development)

## What it covers

Each domain has its own folder in [`docs`](docs/README.md), with every check,
every repair, and what to do about the faults Kuratio only reports.

| Domain | Repairs by itself (in `enforce`) | Asks first, or only reports |
| --- | --- | --- |
| [`node`](docs/node/README.md) | A hung kubelet, k3s-agent or container runtime; a node out of memory; a lost node, with [fencing](docs/node/fencing.md) | Reboot, k3s server restart, certificates, kubelet CSRs, a lost node without fencing, a node left cordoned |
| [`control-plane`](docs/control-plane/README.md) | An API server that stays not ready; a scheduler or controller-manager without a leader (kubeadm) | Crash loops, pods that cannot start, throttling (429), pods nobody schedules |
| [`etcd`](docs/etcd/README.md) | A hung member; a fragmented database | No leader, a full database, `NOSPACE`, a slow disk |
| [`cni`](docs/cni/README.md) | A broken Flannel, Cilium or kindnet agent on a node; leaked pod addresses; stuck pods | OVN-Kubernetes, Multus networks a pod cannot have, Cilium operator, nodes that cannot reach each other, full pod ranges, MTU |
| [`kube-proxy`](docs/kube-proxy/README.md) | Lost Service rules on a node | Crash loops |
| [`networking`](docs/networking/README.md) | A hung MetalLB, kube-vip, Traefik, ingress-nginx or cert-manager pod; a node that lost its BGP sessions; UDP that still goes to a pod that is gone | Services without an address or an announcement, routers that are down, Gateways and routes that do not work, certificates that are not renewed, and why; issuers that do not work; nodes that cannot reach each other, a wrong MTU between them; endpoints that are not written; NetworkPolicies that block DNS or the API; EgressIPs that are not used, so that traffic leaves with the address of the node |
| [`dns`](docs/dns/README.md) | A CoreDNS pod that is stuck | Upstream DNS, forwarding loops, missing replicas |
| [`api-machinery`](docs/api-machinery/README.md) | A webhook or aggregated API whose pods hang | Namespaces stuck in `Terminating` |
| [`storage`](docs/storage/README.md) | Hung CSI drivers and provisioners, stale attachments, claims that fill up (within a cap), crashed Ceph daemons | Failed filesystems, stuck claims, Ceph health |
| [`database`](docs/database/README.md) | A stuck CloudNativePG replica (restart) | A CloudNativePG replica with damaged or too old data (made again), no primary, failed backups |
| [`gitops`](docs/gitops/README.md) | A hung Argo CD pod; an Argo CD controller that looks healthy but does nothing | Infrastructure applications that cannot sync; Git or a repository that cannot be loaded |
| [`backup`](docs/backup/README.md) | Nothing | Failed or missing backups of K8up and Velero, storage that Velero cannot use |
| [`capacity`](docs/capacity/README.md) | A node's disk that fills up: unused images, old journal files; failed pods that were replaced; a time service that stopped | Nodes under pressure, eviction storms, pods with very large logs, kernel limits (sysctl); limits, quotas and PodDisruptionBudgets that are too tight |
| [`kuratio`](docs/kuratio/README.md) | A plugin of Kuratio that hangs | Checks that cannot read what they look for, and why; plugins that are down; Kuratio's own pods that fail |

Supported distributions: **kubeadm** and **k3s**. CNIs with their own rules:
**Flannel**, **Cilium** and **OVN-Kubernetes** as OKD runs it (the domains `cni` and
`networking` only: the others do [not support OKD](docs/cni/ovn-kubernetes.md) yet).

## How it works

```mermaid
flowchart LR
  subgraph every node
    A[Node agent]
    NP[Node plugins<br/>flannel, cilium, ovn]
  end
  subgraph control-plane nodes
    C[Controller<br/>leader-elected]
    CP[Cluster plugins<br/>ceph, cnpg]
  end
  API[(API server)]
  A -- probes and results --> API
  C -- reads objects, decides --> API
  API -- approved steps --> A
  A --- NP
  C --- CP
```

- The **controller** is a Deployment on the control-plane nodes. It reads
  Kubernetes objects, opens incidents, matches them with runbooks, checks the
  safety rules and runs the steps that need only the API.
- The **node agent** is a DaemonSet on every node. It probes its own node and
  runs the steps that need the host, such as restarting the kubelet.
- **Plugins** add checks for one product. They are off by default.
- Controller and agent use the host network and connect to the API servers
  directly, not through the `kubernetes` Service. So they keep working when
  the CNI, kube-proxy or DNS is what is broken. Both can be
  [turned off](#without-access-to-the-nodes) to only watch a cluster.

A fault goes through these stages:

1. **Detect.** A `KuratioCheck` finds a fault that lasts as long as its `for`. An
   `KuratioIncident` is opened, one per check and faulty object.
2. **Diagnose.** Kuratio looks for the one `KuratioRunbook` that fits the incident and
   its evidence.
3. **Remediate.** It creates a `KuratioRemediation`, which waits for approval or runs,
   as the `KuratioPolicy` says. Every action is a typed one with its own checks.
   Nothing runs free-form commands.
4. **Verify.** The check must pass again. If it does not, a last-resort runbook
   may follow (such as a reboot), or a human is told.

The seven kinds, all cluster-scoped:

| Kind | Purpose | Who writes it |
| --- | --- | --- |
| `KuratioCheck` | What to observe, how often, and when it is a fault | The chart, or you |
| `KuratioRunbook` | The actions for one diagnosis, with risk, verification and cooldown | The chart, or you |
| `KuratioPolicy` | What Kuratio may do. There is one, named `cluster` | You, or a [policy pack](#policy-packs) |
| `KuratioIncident` | One fault: evidence, diagnosis, history | Kuratio |
| `KuratioIncidentGroup` | Incidents that [began together](#see-what-belongs-together) | Kuratio |
| `KuratioRemediation` | One run of a runbook, and your approval | Kuratio; you approve |
| `KuratioNodeCheckReport` | What the checks [last saw on each node](#see-what-the-checks-see) | Kuratio |

The names start with `Kuratio` so that they do not clash with the kinds of other operators, such as the
`Policy` of Kyverno. The documentation says check, runbook, Policy, incident and remediation for short.
The kinds of [Kuratio Workloads](docs/workloads.md) start with `KuratioApp`.

Examples are in [`config/samples`](config/samples).

## Install

This is the chart `kur8io`. For the other one see
[Install Kuratio Workloads](docs/workloads.md#install).

```sh
kubectl create namespace kur8io-system
kubectl label namespace kur8io-system pod-security.kubernetes.io/enforce=privileged

helm install kur8io oci://ghcr.io/mnorrsken/charts/kur8io --version <version> \
  --namespace kur8io-system
```

No Secret and no value is required. The label is needed because the controller
and the agent run on the host network and the agent mounts host paths. The image
is `ghcr.io/mnorrsken/kur8io` (linux/amd64, linux/arm64).

Values that most installs look at (all of them, with comments, are in
[`values.yaml`](charts/kur8io/values.yaml)):

| Value | Default | When to change it |
| --- | --- | --- |
| `policyPack` | `none` | To start with a ready-made [Policy](#policy-packs) |
| `replicaCount` | `2` | `1` with a single control-plane node |
| `agent.distribution` | `auto` | `k3s` on k3s, so its CNI folder and etcd certificate are mounted |
| `apiServer.extraEndpoints` | `[]` | Control-plane addresses or a VIP, so kubeadm workers find the API on the very first start |
| `plugins.<name>.enabled` | `false` | `flannel`, `cilium`, `ovn`, `ceph` or `cnpg`, see [Plugins](#plugins) |
| `agent.watchdog.enabled` | `false` | To reboot nodes that hang completely, see [Memory and watchdog](docs/node/memory.md#the-watchdog) |
| `ui.enabled` | `false` | For the [web UI](docs/ui.md). Without `ui.auth.oidc` it has no login |
| `agent.fencing.enabled` | `false` | To move the pods and volumes of a lost node by itself, see [Lost nodes](docs/node/fencing.md). Needs the watchdog and 3 nodes |
| `metrics.enabled` | `false` | To scrape the controller, see [Metrics](#metrics) |
| `agent.enabled`, `manager.hostNetwork` | `true` | `false` to run [without access to the nodes](#without-access-to-the-nodes) |

### Without access to the nodes

To watch a cluster with nothing on the nodes that runs as root, uses the host
network or mounts host folders:

```yaml
agent:
  enabled: false
manager:
  hostNetwork: false
policyPack: observe
```

The namespace can then have the Pod Security level `restricted` instead of
`privileged`. The two switches also work one by one.

**`agent.enabled: false`** leaves out the node agent:

- No checks of the nodes: kubelet, container runtime, memory, certificates, API
  server health, etcd, Service routing, IP allocations and volume space. Those
  checks are not installed.
- No repair on a node, and nothing at all [while the API is
  down](#when-the-api-is-down). In `suggest` and `enforce`, an incident whose
  runbook needs the agent becomes `Undiagnosed` (`NoMatch`), so you are told.
- Nothing knows the health of etcd, so a repair that restarts a control-plane
  component's pod waits (`QuorumAtRisk`).
- Not possible with the `flannel`, `cilium` and `ovn` plugins, which only the
  agent calls, or with the `node-recovery` pack.
- Open incidents of the node checks stay open when you turn the agent off on an
  existing install. Delete them by hand.

**`manager.hostNetwork: false`** puts the controller on the pod network, where it
depends on what it watches:

- When the CNI is down, the controller may not reach the API, and a new one cannot
  start. So the worst network faults may go unseen.
- It reaches the API through the `kubernetes` Service, which needs kube-proxy.
  List the API servers in `apiServer.extraEndpoints` to avoid that.
- A NetworkPolicy must let it reach the API servers, the CoreDNS pods and the
  webhooks. A fault in its own network can look like broken CoreDNS pods or webhooks.
- For these reasons, leave every domain in `observe`. The chart refuses the
  `suggest`, `node-recovery` and `unsafe` packs, but it cannot check a Policy of your own.

The controller still runs only on control-plane nodes. For a cluster that does
not show them, such as a managed one, set `affinity` to replace that rule, for
example `affinity: {nodeAffinity: {}}` for any node.

The `ceph` and `cnpg` plugins work with both, but they run as root on the host network,
so the namespace must be `privileged` again.

### Upgrade

Helm installs CRDs only on the first install and never upgrades them. Apply them
by hand first, from the chart of the new version:

```sh
helm pull oci://ghcr.io/mnorrsken/charts/kur8io --version <version> --untar
kubectl apply --server-side --force-conflicts -f kur8io/crds/
helm upgrade kur8io oci://ghcr.io/mnorrsken/charts/kur8io --version <version> \
  --namespace kur8io-system --reset-then-reuse-values
```

**From 0.23 or older** the kinds have new names (`Policy` is now `KuratioPolicy`, and so on), so these
are new CRDs. Change `kind` in the Policy, checks and runbooks that you made yourself, and apply them
before the upgrade. Incidents, remediations and their approvals do not move over. When the new pods
run on all nodes, delete the old CRDs, which also deletes their objects:

```sh
kubectl delete crd {policies,checks,runbooks,incidents,incidentgroups,remediations,nodecheckreports}.kur8io.nlforge.se
```

### Uninstall

`helm uninstall kur8io -n kur8io-system` removes the workloads, the rules and a
Policy that came from a policy pack. The CRDs, and the incidents in them, stay
until you delete the CRDs.

## First steps

After the install, every domain is in `observe`: Kuratio records and does
nothing else. Look at what it finds for some days:

```sh
kubectl get kuratiochecks.kur8io.nlforge.se          # result of every check
kubectl get kuratioincidents.kur8io.nlforge.se       # faults, open and past
kubectl describe kuratioincident.kur8io.nlforge.se <name>
```

Then make a Policy and let one domain propose repairs:

```yaml
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioPolicy
metadata:
  name: cluster        # the only name allowed
spec:
  defaultMode: observe
  domains:
    - name: node
      mode: suggest
```

A fault in `node` now makes a Remediation that waits for you
([Approve](#approve-a-repair)). When you like what it proposes, change the mode
to `enforce`. Low-risk repairs then run by themselves once the domain has been
through 7 days of `suggest` without a failed or rejected repair.

## Policy

### Modes

| Mode | Low-risk runbooks | High-risk runbooks |
| --- | --- | --- |
| `observe` (default) | Only an incident is recorded | Only an incident is recorded |
| `suggest` | Wait for approval | Wait for approval |
| `enforce` | Run by themselves | Wait for approval, unless named in `autoApprove` |

`enforce` starts to count after `soakPeriod` (7 days). Until then the domain acts
as `suggest`, and a failed or rejected repair starts the 7 days again. See how
far each domain has come:

```sh
kubectl get kuratiopolicy.kur8io.nlforge.se cluster -o jsonpath='{.status.domains}'
```

### Policy packs

`--set policyPack=<name>` installs a ready-made Policy:

| Pack | What Kuratio does by itself |
| --- | --- |
| `none` (default) | Nothing: the chart makes no Policy, and every domain observes |
| `observe` | Nothing: a Policy in which every domain observes |
| `suggest` | Nothing: it proposes repairs, and each one waits for [your approval](#approve-a-repair) |
| `node-recovery` | Brings back nodes that stop responding: restarts the kubelet, k3s-agent or container runtime, kills the pod that uses the most memory and, if that did not help, reboots the node. Made for nodes nobody can reach, such as headless Raspberry Pis. It proposes all other repairs, as `suggest` does |
| `unsafe` | Everything, without asking: also reboots nodes for network faults, restarts k3s servers, approves kubelet certificates and grows claims without a limit |

- `node-recovery` and `unsafe` act from the first day, with no week in
  `suggest`.
- The [safety limits](#safety) hold in every pack. So a cluster's only
  control-plane node is not rebooted while its API works.
- A node that hangs so hard that the agent cannot run is only brought back by
  the [watchdog](docs/node/memory.md#the-watchdog), which no pack turns on.
  [Fencing](docs/node/fencing.md) is not turned on by a pack either.
- There can be only one Policy: delete one made by hand before choosing a pack.
  Going back to `none` deletes the pack's Policy.
- On an install that is older than the packs, [apply the CRDs](#upgrade) first.

### All settings

| Field of `spec` | Default | What it does |
| --- | --- | --- |
| `defaultMode` | `observe` | Mode of the domains not in `domains` |
| `domains[]` | none | `name` and `mode` of one domain |
| `soakPeriod` | `168h` | Time in `suggest` before `enforce` counts; `0s` turns it off |
| `autoApprove` | none | High-risk runbooks that run without approval in a domain in `enforce`; `"*"` means all of them, except that a human always confirms that a [lost node](docs/node/fencing.md) is off |
| `settlePeriod` | `5m` | How long a node counts as in maintenance after it is Ready again |
| `incidentRetention` | `720h` | How long a [resolved incident](#read-an-incident), and a group of them, is kept; `0s` keeps all, else at least `168h` |
| `paused` | `false` | Stops all actions; incidents are still recorded |
| `rateLimits.maxActionsPerHour` | `6` | Repairs started per hour in the whole cluster (at most 100) |
| `rateLimits.backoffBase`, `backoffMax` | `1m`, `1h` | Wait after a failed repair on a target; doubles each time |
| `rateLimits.circuitBreakerFailures` | `3` | Failed repairs in a row that disable a runbook for a target |
| `maintenanceWindows[]` | none | `name`, `schedule` (cron, UTC) and `duration` with no actions |
| `exclusions` | none | `nodeSelector` and `namespaces` that Kuratio never acts on |
| `notification` | none | Where to [tell a human](#notifications) |
| `plugins[]` | none | [Plugins](#plugins) that may be called, and the actions they may run |
| `volumeExpansion.maxSize` | none | How large a [claim](docs/storage/capacity.md) may grow without approval |
| `infraNamespaces` | none | More namespaces with [infrastructure](docs/capacity/sizing.md#infrastructure-namespaces), besides `kube-system` and Kuratio's own |

A fuller example:

```yaml
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioPolicy
metadata:
  name: cluster
spec:
  defaultMode: suggest
  domains:
    - name: node
      mode: enforce
    - name: dns
      mode: enforce
  autoApprove: [node-reboot-memory]
  volumeExpansion:
    maxSize: 100Gi
  maintenanceWindows:
    - name: weekly-patching
      schedule: "0 2 * * 0"
      duration: 3h
  exclusions:
    nodeSelector:
      matchLabels:
        kur8io.nlforge.se/exclude: "true"
  notification:
    alertmanagerURL: http://alertmanager.monitoring:9093
  plugins:
    - name: cilium
```

## Safety

These rules hold in every mode and in every policy pack:

- **One node at a time.** No repair starts on a node while one runs on another.
- **Quorum first.** Nothing on a control-plane node that could take it down
  runs unless the other control-plane nodes are healthy and still a majority.
  With one or two control-plane nodes that is never the case, and approval does
  not change it.
- **Limits.** Six repairs an hour, a cooldown per action and target (also when
  another runbook does the same), and a longer wait after each failure. After three failures in a row the runbook is
  disabled for that target.
- **Other owners are respected.** Kuratio does not change objects that Argo CD,
  Flux or another controller manages. The exception is a claim whose owner put
  the max-size annotation on it.
- **Every repair is verified**, and every step can run as a dry run.
- **Least privilege.** No cluster-admin; each plugin has its own ServiceAccount.
  An agent can write only the incidents of its own node.
- **Never automatic, in any mode:** restoring etcd from a snapshot, removing
  finalizers, deleting data, and lowering the redundancy of a degraded storage
  backend.

High-risk runbooks need approval, with two exceptions: the ones you name in
`autoApprove`, and a last resort that the agent runs on its own node
[when the API is down](#when-the-api-is-down). `autoApprove` does not count for
marking a [lost node](docs/node/fencing.md) as off: only a human can know that.

**Maintenance is not a fault.** A cordoned node (`kubectl drain`, `kubectl
cordon`), and a node that became Ready less than 5 minutes ago, gets no new
incident. Faults that were already open stay open. The nodes are listed under
`status.maintenance` of the Policy.

## Daily use

The commands below use `kubectl`. The [web UI](docs/ui.md) shows the same, and can approve
repairs and edit rules when you allow it.

### Read an incident

```sh
kubectl get kuratioincidents.kur8io.nlforge.se
kubectl get kuratioincident.kur8io.nlforge.se <name> -o yaml
```

| Severity | Meaning |
| --- | --- |
| `critical` | Something is down now, or data is at risk |
| `warning` | It works, but with less safety, or it will break soon |
| `info` | Good to know, no hurry |

The severity comes from the check and is for you: a critical fault gets no other repairs,
approvals or limits than the others. It belongs to the check, not to the situation: a
`warning` can be worse in your cluster.

| Phase | Meaning |
| --- | --- |
| `Detected` | The fault is seen, but not yet for as long as the check's `for` |
| `Diagnosed` | A runbook fits. In `observe` it stays here; else see its Remediation |
| `Remediating`, `Verifying` | A repair runs, or its result is being checked |
| `Resolved` | The fault is gone |
| `Undiagnosed` | A human must look; `status.undiagnosedReason` says why |

| `undiagnosedReason` | Meaning |
| --- | --- |
| `NoMatch` | No runbook fits, or it needs the node agent, which is off. Normal for the faults Kuratio only reports |
| `Conflict` | More than one runbook fits, so none runs |
| `VerificationFailed` | The repair ran, and the fault is still there |
| `Reopened` | The fault came back three times, each within an hour of a repair |

`status.evidence` holds what the check saw. An Undiagnosed incident also has
`status.bundle`: the object's state, its last Events and the runbooks that were
considered. Text that looks like a secret is removed from both.

A resolved incident is deleted, with its remediations, 30 days after it was
resolved or the fault was last seen (`incidentRetention` in the
[Policy](#all-settings)). Open and `Undiagnosed` incidents are never deleted. If
the fault comes back later, a new incident is opened.

### See what belongs together

One event, such as a node that dies, can open many incidents. Those whose faults
began within 5 minutes of each other are put in one group:

```sh
kubectl get kuratioincidentgroups.kur8io.nlforge.se
kubectl get kuratioincidentgroup.kur8io.nlforge.se <name> -o yaml   # the incidents, first seen at the top
kubectl get kuratioincidents.kur8io.nlforge.se -o wide              # GROUP of each incident
```

- **Seen first does not mean that it is the cause.** Kuratio only looks at the time, so
  a group can also hold faults that have nothing to do with each other.
- Short faults count too, also when they were gone before the check's `for`.
- A single incident has a group name but no `KuratioIncidentGroup`. A group takes new incidents for
  30 minutes and lists at most 100; `incidentCount` counts more.
- A fault that a new check finds stays alone, because it may be older than the check.
- When a fault that a node agent sees could not be reported, because the API was away, the time is the
  one at which the agent saw it (`status.faultStartTime`).
- Groups are for you. They change nothing about what Kuratio does, and every incident keeps its
  own notice.
- A group is deleted 30 days after its last fault ended (`incidentRetention`).

### See what the checks see

```sh
kubectl get kuratiochecks.kur8io.nlforge.se                      # RESULT of the last run
kubectl get kurationodecheckreports.kur8io.nlforge.se            # one per node: its checks, faults and errors
kubectl get kurationodecheckreport.kur8io.nlforge.se <node> -o yaml
```

| Result | Meaning |
| --- | --- |
| `Pass` | No fault |
| `Fault` | The last run saw a fault, also when it does not last as long as the check's `for` yet |
| `Error` | The run could not tell; `message` says why |

- Many checks run on each node, in the node agent. Their `RESULT` is the worst of all nodes, a minute or
  two late, and the report of a node has its own results and since when they are so.
- An agent writes its report when a result changes, and else every 5 minutes. **A report older than
  15 minutes says nothing about the node now**, and does not count for `RESULT`.
- A check that does not run on a node is not in its report.
- Kuratio decides nothing by the reports: that is what incidents are for.

### Approve a repair

```sh
kubectl get kuratioremediations.kur8io.nlforge.se      # PHASE AwaitingApproval
kubectl get kuratioremediation.kur8io.nlforge.se <name> -o yaml

# yes
kubectl patch kuratioremediation.kur8io.nlforge.se <name> --type merge -p '{"spec":{"approval":"Approved"}}'
# no
kubectl patch kuratioremediation.kur8io.nlforge.se <name> --type merge -p '{"spec":{"approval":"Rejected"}}'
```

One fault often gives several incidents. When k3s stops on a server, the kubelet,
the container runtime and etcd each have one, and the runbook of each restarts
k3s. These share one `KuratioRemediation`, so you approve once and k3s restarts once:

```sh
kubectl get kuratioremediation.kur8io.nlforge.se <name> -o jsonpath='{.status.incidents}'
```

An incident joins only a repair with the same actions on the same target. After
the repair each incident is checked on its own, and one that is still there goes
to you. A rejection counts for all of them.

Approval does not lift the safety rules. If the repair still waits, its
`Progressing` condition says what holds it: `Cooldown`, `RateLimit`,
`MaintenanceWindow`, `Paused`, `BlastRadius` (another node is being repaired) or
`QuorumAtRisk`.

### Pause

```sh
# everything
kubectl annotate kuratiopolicy.kur8io.nlforge.se cluster kur8io.nlforge.se/pause=true
# one node, or one namespace
kubectl annotate node <node> kur8io.nlforge.se/pause=true
kubectl annotate namespace <namespace> kur8io.nlforge.se/pause=true
# go on again
kubectl annotate kuratiopolicy.kur8io.nlforge.se cluster kur8io.nlforge.se/pause-
```

Incidents are still recorded. Without a Policy there is nothing to pause.

### Switch a runbook on again

After three failures in a row a runbook is disabled for that one target (reason
`CircuitOpen`). Fix the cause, then clear it:

```sh
kubectl get kuratiorunbook.kur8io.nlforge.se <runbook> -o jsonpath='{.status.breakers}'
kubectl patch kuratiorunbook.kur8io.nlforge.se <runbook> --subresource=status --type merge \
  -p '{"status":{"breakers":[]}}'
```

### Notifications

Kuratio tells a human when an incident becomes `Undiagnosed`, and when a safety
rule has held a repair for 30 minutes. It sends to a webhook, to Alertmanager,
or to both:

```yaml
spec:
  notification:
    webhookURL:              # a key of a Secret in Kuratio's namespace
      name: kur8io-webhook
      key: url
    alertmanagerURL: http://alertmanager.monitoring:9093
```

- The webhook gets a JSON body with the incident, its evidence and the `kubectl`
  command to look at it. `status` is `undiagnosed`, `held` or `resolved`.
- `checkDescription` says in plain words what is wrong, and for a held repair `runbookDescription`
  says what it does. They are the `description` of the [check and the runbook](docs/write-rules.md),
  and the annotations `check_description` and `runbook_description` of the alert.
- A held repair that several incidents wait for gives one notice. `incidents` in the JSON lists
  them, and the severity is their highest.
- `group` in the JSON and as a label of the alert is the [group](#see-what-belongs-together) of
  the incident. Add `group` to the `group_by` of the route in Alertmanager to get one message for
  faults that began together.
- The alerts are named `KuratioUndiagnosed` and `KuratioRemediationHeld`, and have the
  incident's `severity` as a label. For `critical` and `info` the name ends in `Critical`
  or `Info`. With one name, the usual inhibition rules of Alertmanager would mute all
  warnings while one critical alert fires. To match them all: `alertname =~ "Kuratio.*"`.

### Metrics

`metrics.enabled=true` serves the controller's metrics over HTTPS on port 8443. A
scraper needs a token that may read them: bind it to the
`<fullname>-metrics-reader` ClusterRole. `metrics.serviceMonitor.enabled=true`
makes a ServiceMonitor, and a PodMonitor for the agents. The agents always serve
theirs over HTTP on port 8083 of the node (`agent.metricsPort: 0` turns it off).

| Metric | Counts |
| --- | --- |
| `kur8io_incident_transitions_total` | Phase changes of incidents, by domain, phase and reason |
| `kur8io_remediations_finished_total` | Finished repairs, by runbook and phase |
| `kur8io_remediation_steps_total` | Finished steps, by action and phase |
| `kur8io_verification_runs_total` | Verifications, by runbook and result |
| `kur8io_safety_gate_verdicts_total`, `kur8io_safety_gate_findings_total` | Decisions of the safety rules, and why |
| `kur8io_circuit_breakers_opened_total` | Runbooks disabled for a target |
| `kur8io_notifications_total` | Notices sent, by channel and result |
| `kur8io_check_runs_total`, `kur8io_check_evaluation_errors_total` | Check runs in the controller, and errors |
| `kur8io_cel_evaluation_duration_seconds` | Time spent on rule expressions |
| `kur8io_agent_check_runs_total` | Check runs on each node, by check and result |
| `kur8io_agent_api_syncs_total` | Results the agent wrote to the API |
| `kur8io_plugin_calls_total` | Calls to plugins |

## When the API is down

The agent keeps the rules and the Policy on disk and goes on probing its own
node. Once it has reached no API server for **5 minutes**, it may repair that node
by itself:

- Only its own node, control-plane nodes included.
- Only runbooks marked `offline`, in a domain that is in `enforce`.
- The low-risk one first. If the fault is still there after its verification
  time, the matching last resort (a reboot) follows, without approval.
- Pause, cooldown and maintenance windows still count.

| Offline runbook | Domain |
| --- | --- |
| `node-restart-kubelet`, `node-restart-k3s-agent`, `node-restart-containerd`, `node-restart-crio` | `node` |
| `node-free-memory`, then `node-reboot-memory` | `node` |
| `control-plane-restart-apiserver` | `control-plane` |
| `etcd-restart-member` | `etcd` |

What it did is in the journal on the node, and becomes an Event on the Node
(reason `OfflineRemediation`) when the API is back. The journal also has the
evidence of faults that no incident could be written for (`"kind":"evidence"`):

```sh
sudo tail /var/lib/kur8io/journal.jsonl
kubectl get events --field-selector reason=OfflineRemediation
```

## Plugins

A plugin is a DaemonSet that serves checks, and sometimes actions, over a Unix
socket on the node. It answers questions; it never decides anything.

| Plugin | Called by | Adds |
| --- | --- | --- |
| `flannel` | Node agent | [Flannel's backend on each node](docs/cni/flannel.md) |
| `cilium` | Node agent | [The Cilium agent, its addresses and its view of the other nodes](docs/cni/cilium.md) |
| `ovn` | Node agent | [OVN-Kubernetes on each node (OKD)](docs/cni/ovn-kubernetes.md): its daemons and database, [EgressIPs](docs/networking/egress-ip.md), [Multus](docs/cni/multus.md) |
| `ceph` | Controller | [Ceph run by Rook](docs/storage/ceph.md) |
| `cnpg` | Controller | [PostgreSQL run by CloudNativePG](docs/database/cnpg.md) |

A plugin needs two switches: the chart installs it, and the Policy lets Kuratio
call it. Its actions must be listed too.

```yaml
# Helm values
plugins:
  ceph:
    enabled: true
---
# Policy
spec:
  plugins:
    - name: ceph
      actions: [RestartDaemon]
```

A policy pack lists the enabled plugins for you, and all packs but `observe`
their actions too. `kubectl get kuratiopolicy.kur8io.nlforge.se cluster -o yaml` shows which
plugins were found, on which nodes, under `status.plugins`.

To write your own, see [Build a plugin](docs/plugins.md). It starts from a
[small sample](examples/plugin-sample).

## Building on Kuratio

[`api/v1alpha1`](api/v1alpha1) has the Go types. [`pkg/decision`](pkg/decision) says
what Kuratio does with a diagnosed incident under a given Policy: record, report,
skip, wait for approval, or run. Use it instead of a copy of the rules, at the
version of Kuratio that runs in the cluster. [`pkg/catalog`](pkg/catalog) lists the sources,
probes and actions as data, to show or to check rules with.

## Your own rules

`KuratioCheck` and `KuratioRunbook` are normal objects, so you can add your own next to the
built-in ones. Conditions are [CEL](https://cel.dev) expressions. A mistake in one
shows in the `Ready` condition of the object.

```yaml
apiVersion: kur8io.nlforge.se/v1alpha1
kind: KuratioCheck
metadata:
  name: node-chrony-stopped
spec:
  domain: node
  interval: 1m
  for: 5m
  source:
    type: Node
    node:
      probe: SystemdUnit
      unit: chrony.service
  faultWhen: "!result.ok"
  evidence:
    - name: error
      expression: result.error
```

With no runbook for it, this check only reports.

- [Write your own checks and runbooks](docs/write-rules.md) is the guide: an example with a
  repair, every field, how to test, and how to look at objects of other kinds.
- The reference lists all you can use, with parameters, results and examples:
  [check sources](docs/reference/sources.md), [node probes](docs/reference/probes.md),
  [actions](docs/reference/actions.md) and [plugins](docs/reference/plugins.md).

## Troubleshooting

| You see | Look at |
| --- | --- |
| Incidents, but no Remediations | The domain is in `observe`, or there is no Policy |
| `enforce` is set, but repairs wait for approval | The soak: `status.domains` of the Policy. Or the runbook is high risk |
| A Remediation waits although it is approved | Its `Progressing` condition |
| A Remediation is `Skipped` | The fault cleared, the runbook changed, or a safety rule refused it; the condition says which |
| No plugin incidents | `status.plugins` of the Policy, and the `Plugins` condition of the Check |
| No node or etcd checks at all | `agent.enabled` is `false`; the `NodeAgent` condition of the Policy says so |
| No results from a node | The agent's log: `kubectl -n kur8io-system logs -l app.kubernetes.io/component=agent` |
| The agent cannot restart units | AppArmor: keep `agent.appArmorProfile.type: Unconfined`, or allow D-Bus to systemd |

## Development

```sh
make test     # unit and API tests against envtest
make verify   # test, lint, govulncheck, chart lint, build: run before a commit
make run      # run the manager against the current kube context
make ui-dev   # run the web UI with a made-up cluster, see docs/ui.md
```

Requires Go, Helm, Docker, and Node 24 for the web UI. Generated files (`config/crd/bases`,
`config/rbac/role.yaml`, and their copies in the chart via `make helm-sync`) are
never edited by hand.

No rule is merged without a test that causes the real fault:

| Target | Cluster |
| --- | --- |
| `make test-fault` | kind, one control plane and two workers |
| `make test-fault-ha` | kind, three control planes |
| `make test-fault-cilium` | kind with Cilium |
| `make test-fault-cnpg` | kind with CloudNativePG; not in CI |
| `make test-fault-k3s-ha` | Three k3s servers in Docker: the repairs that restart a k3s server; not in CI |
| `make test-fault-networking` | kind with MetalLB, a BGP router, Traefik and cert-manager; not in CI |
| `make test-fault-platform` | kind with cert-manager, Argo CD, K8up and Velero; not in CI |
| `make test-fault-k3s` | k3s on lab VMs, with Rook-Ceph; not in CI |
| `make test-fault-okd` | OKD on a lab VM, the OVN-Kubernetes and OpenShift network rules only; not in CI |
| `make test-fault-workloads` | kind, for Kuratio Workloads |
| `make test-fault-workloads-okd` | OKD on a lab VM, for Kuratio Workloads; not in CI |

`FAULT_ARGS='-run TestName'` runs a part of `test-fault`.

On GitHub, the workflow `CI` builds the image once for each commit on `main` and each
pull request, and runs all tests and scans on it. The kind fault tests run only when you
start it by hand (`gh workflow run ci.yml`). A `v*` tag builds nothing: it publishes the
image of that commit's green CI run, then both charts.

## License

Apache-2.0. See [LICENSE](LICENSE).
