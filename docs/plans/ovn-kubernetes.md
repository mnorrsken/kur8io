# Plan: OVN-Kubernetes plugin

Status: plan only, written 2026-12-22. Nothing here is built.

Goal: Kuratio finds a broken OVN-Kubernetes on an OKD/OpenShift node and restarts what
is broken, the same way as for Cilium. Tested on the OKD lab.

The OKD facts below come from the source of the cluster-network-operator (`release-5.0`)
and OVN-Kubernetes (`master`). The lab did not answer when this was written, so nothing
was checked on it. **Step 0 checks them before any code is written.**

## Scope

In:

- A node plugin `ovn` with one probe, no actions.
- Rules `cni-ovn-*` for the namespace `openshift-ovn-kubernetes`.
- Two existing rules that do the wrong thing on an OVN cluster.
- Fault tests on the OKD lab.

Out:

- The OKD distribution adapter (etcd paths, scheduler lease, DNS, certificates). That is
  milestone 6. See [Risks](#risks) for what it means for the tests.
- Upstream OVN-Kubernetes outside OpenShift. It uses the namespace `ovn-kubernetes`,
  other ports (9410, 9476), and OVS in a pod. The plugin takes its addresses as flags, so
  it can follow later; the rules have a fixed namespace.
- Node-to-node checks. See [Later](#later).
- User-defined networks, egress IP, Multus, network policy.

## How OVN-Kubernetes runs on OKD

| Part | Where | Notes |
| --- | --- | --- |
| `ovnkube-node` | DaemonSet, label `app=ovnkube-node`, host network, host PID | Containers: `ovn-controller`, `northd`, `nbdb`, `sbdb`, `ovnkube-controller`, and proxies. Each node has its own databases. |
| `ovnkube-control-plane` | Deployment, label `app=ovnkube-control-plane` | Gives pod ranges to nodes. Leader election through a Lease. |
| Open vSwitch | systemd on the host: `ovs-vswitchd.service`, `ovsdb-server.service` | Not in a pod. Carries the traffic. |

What matters for the design:

- **Pod readiness sees little.** `ovnkube-controller` is ready when its CNI file exists.
  `nbdb` and `sbdb` have a real check. `ovn-controller`, `northd` and the control plane
  have no probe at all, and there is no liveness probe. A hung daemon is never restarted.
- **The state is on plain HTTP, on the node only.** `127.0.0.1:29103/metrics` (ovnkube)
  and `127.0.0.1:29105/metrics` (OVN and OVS). No certificate or token is needed from the
  host network.
- **A restart of `ovnkube-node` removes the CNI file** (its `preStop` hook) until the new
  pod is up. New pods wait and the node can turn NotReady for a short time. Traffic of
  running pods should continue, since the flows are in OVS. Step 0 measures this.

## The plugin

Name `ovn`: `cmd/plugin-ovn`, `internal/plugins/ovn`, socket
`/run/kur8io/plugins/ovn.sock`. Flags `--ovnkube-metrics` and `--ovn-metrics` with the
two addresses above as defaults.

It reads the two pages over HTTP and nothing else. No API access, no token, no host
folder except the socket folder.

Considered: asking each daemon on its control socket (`/run/ovn-ic/*.ctl`). More direct,
but needs host folders with sockets that also accept changes, and paths that differ
between versions. OVN-Kubernetes already asks these sockets and publishes the answers.

### Probe `NodeHealth`

| Value | From | Meaning |
| --- | --- | --- |
| `reachable` | first page answers | `ovnkube-controller` is alive |
| `nbAgeSeconds` | now − `ovnkube_controller_nb_e2e_timestamp` | ovnkube can write to the northbound database. Written every 30 s |
| `sbLagSeconds` | that − `ovnkube_controller_sb_e2e_timestamp` | northd copies changes to the southbound database |
| `controllerConnected` | `ovn_controller_southbound_database_connected` | `ovn-controller` answers and has its database |
| `northdStatus` | `ovn_northd_status` | `active`, `standby`, `paused` or `unknown` |
| `problems` | the plugin | Short list of names for the evidence: `ovnkube`, `northbound`, `northd`, `ovn-controller` |

`ok` is false when the first page does not answer, `nbAgeSeconds` or `sbLagSeconds` is
over 120, `ovn-controller` is not connected, or northd is not active. OpenShift's own
alerts use the same 120 s.

Rules for the code:

- **A missing metric is unknown.** The probe then returns an error (the run counts as
  Error: no fault, no pass), like the Ceph plugin. A renamed metric in a new OVN version
  must never cause restarts.
- **Not answering is a fault**, not an error, like the Cilium plugin. A hung process
  takes the connection and never answers, so use the same half-the-deadline timeout.
- `nb_e2e_timestamp` is 0 when the last write failed. That is a fault. It is also 0 just
  after a start; the check's `for` covers that.
- northd reports −1 when it does not answer. Treat it as not active.
- Cap the body size. Parse with `expfmt`, as the Ceph plugin does.

## Rules

New file `charts/kur8io/rules/cni/ovn-kubernetes.yaml`.

| Check | Source | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `cni-ovn-node-health` | plugin | `!result.ok` | 3m | `cni-restart-ovnkube-node` |
| `cni-ovn-node-not-ready` | Pods `app=ovnkube-node` | Runs, all containers up, not ready | 5m | `cni-restart-ovnkube-node-not-ready` |
| `cni-ovn-control-plane-no-leader` | Lease `ovn-kubernetes-master` | Not renewed for 5 minutes | 1m | `cni-restart-ovnkube-control-plane` |
| `cni-ovn-vswitchd-down` | node probe `SystemdUnit` | `ovs-vswitchd.service` is loaded but not active | 1m | report |
| `cni-ovn-ovsdb-down` | node probe `SystemdUnit` | `ovsdb-server.service` is loaded but not active | 1m | report |

| Runbook | What it does | Risk | Cooldown |
| --- | --- | --- | --- |
| `cni-restart-ovnkube-node` | Deletes the node's `ovnkube-node` pod | low, see [Decisions](#decisions-needed) | 30m |
| `cni-restart-ovnkube-node-not-ready` | Deletes that one pod | same | 30m |
| `cni-restart-ovnkube-control-plane` | Deletes the control-plane pods, one at a time | high | 1h |

Details that are easy to get wrong:

- **Lease time.** On a single-node cluster the lease lasts 137 s and is renewed every
  26 s. One minute, as in `control-plane-no-leader`, would give false incidents there.
- **Two restarts for one fault.** The same broken pod can open an incident on the Node
  (`cni-ovn-node-health`) and one on the Pod (`cni-ovn-node-not-ready`). Cooldown counts
  per target, so it does not stop the second. The Pod runbook gets a precondition: no
  other `cni` incident on the node (`nodeIncidents`).
- **OVS down.** Restarting `ovnkube-node` does not repair OVS. Its runbooks get the
  precondition that neither OVS check has an open incident on the node.
- **OVS on other clusters.** The units do not exist there, and the probe then says not
  ok. Two guards: `result.loadState == 'loaded'`, and the Node has the annotation
  `k8s.ovn.org/node-subnets`.
- **Owner.** The network operator owns these objects. Deleting a pod changes no desired
  state, so the safety gate allows it. Nothing is patched.

### Existing rules to change

- **`node-network-not-ready` and `node-network-unavailable`**: add evidence `ovn` (the
  Node has the annotation `k8s.ovn.org/node-subnets`). Decide after step 0 if they should
  use `cni-restart-ovnkube-node`. On OKD the missing file can also be Multus' fault, and
  then an OVN restart does not help.
- **`kube-proxy-restart-pod`** matches every cluster that is not k3s. On OVN there is no
  kube-proxy pod, so the runbook fails. Exclude OVN nodes; the incident is then reported.

## Chart

- `values.yaml`: `plugins.ovn.enabled: false`, `ovnkubeMetrics`, `ovnMetrics`.
- `templates/plugins.yaml`: add `ovn` to the list. The template now treats everything that
  is not Flannel as Cilium (`else`), so those branches must name Cilium.
- `templates/policy.yaml`: list `ovn` in the packs when it is enabled.
- `Dockerfile`: build and copy `plugin-ovn`.
- The plugin's ServiceAccount needs the `privileged` SCC, like the other two. The chart
  has no SCC support, so the docs give the RoleBinding to create by hand.

## Tests

Unit and envtest (in `make test`):

- `internal/plugins/ovn`: metrics pages saved from the lab in step 0 as test data.
  Cases: healthy, no answer, hung server, northbound 0, northd behind, northd −1,
  controller not connected, a missing metric, both pages in the wrong format.
- `rules_test.go`: every new check, fault and no fault; which runbook is chosen; the two
  preconditions; the changed kube-proxy and node-network rules, for OVN and for the CNIs
  that work today.
- `policy_pack_test.go`: the new plugin and runbooks in each pack.
- Chart renders with the plugin on and off, and the Cilium and Flannel DaemonSets do not
  change.

Fault tests on the lab: new topology `okd` and `make test-fault-okd`. SSH as `core` with
sudo, image loaded with `podman load`.

| Test | Fault | Expected |
| --- | --- | --- |
| `TestOVNNorthdHung` | `SIGSTOP` to `ovn-northd` | `sbLagSeconds` grows, pod replaced, healthy again |
| `TestOVNControllerHung` | `SIGSTOP` to `ovn-controller` | `controllerConnected` false, pod replaced |
| `TestOVNKubeHung` | `SIGSTOP` to the node's `ovnkube` | No answer, pod replaced |
| `TestOVNNodeNotReady` | Remove the CNI file `10-ovn-kubernetes.conf` | Pod not ready, pod replaced, file back |
| `TestOVNControlPlaneNoLeader` | `SIGSTOP` to the control plane's `ovnkube` | Remediation waits for approval; approved, a new leader |
| `TestOVSDown` | Stop `ovs-vswitchd` | Undiagnosed, nothing restarted |

Take care:

- On the lab, the node and the control plane both run a process named `ovnkube`. `pkill
  -x ovnkube` would freeze both. Select on the command line: `--init-node` or
  `--init-cluster-manager`.
- `TestOVSDown` can cut the SSH connection and the API, since `br-ex` carries the node's
  address. Start it with a timer on the node that starts OVS again, and run it last.
- The Policy for this topology puts only `cni` in `enforce`. Without the OKD adapter,
  Kuratio sees a false `control-plane-no-leader` and would restart a healthy scheduler.
- Reset the lab before a run: `okd-lab.yml --tags reset`, about 85 seconds.

## Steps

Each step is one commit or more, with `make test` green.

0. **Look at the lab, read only** (metrics and a few commands; one planned pod restart).
   - Both metrics pages answer on the loopback, with the names above. Save them.
   - Labels, Lease name and renew time, systemd unit names, node annotation.
   - The agent can open a plugin's socket with SELinux on. Try with the Cilium plugin's
     DaemonSet: it needs no Cilium to serve its socket.
   - Restart `ovnkube-node` once, with a ping between two pods, to a pod from the node, and
     to the outside. Write down the loss, and how long the node is NotReady.
   - Correct this plan.
1. **Plugin**: package, command, Dockerfile, unit tests.
2. **Chart**: values, DaemonSet, Policy packs.
3. **Rules**: the new file, the two changed rules, tests.
4. **Fault tests**: topology `okd`, make target, the six tests. Run them on the lab.
5. **Docs**: `docs/cni/ovn-kubernetes.md`, `docs/cni/README.md`, `docs/README.md`,
   `docs/kube-proxy/README.md`, README, CHANGELOG. Wiki: implementation notes and the
   milestone 6 table. Delete this plan.

Done when all six fault tests pass on the lab, and a day in `observe` on the healthy lab
opens no `cni-ovn-*` incident.

## Risks

| Risk | What we do |
| --- | --- |
| The restart cuts traffic of running pods | Measured in step 0, before any rule exists. If it does, the runbooks are high risk. |
| SELinux stops the agent from reaching the socket | Checked in step 0. The likely fix is `seLinuxOptions` with type `spc_t` on the plugin, as a chart value. |
| Metric names differ between OVN versions | Missing means unknown, so no action. Test data comes from the lab's version. |
| Older OpenShift versions refresh the metrics more slowly | `for` is 3 minutes. Only the lab's version is promised. |
| The lab has one node | "One node at a time" and two control planes are not tested on OKD; the gate's own tests cover them. |

## Decisions needed

1. **Is the `ovnkube-node` restart low risk?** Proposed: low, like Cilium, if step 0 shows
   that running pods keep their traffic. Otherwise high.
2. **OVS down: only report?** Proposed: yes. A restart of OVS can cut the whole node off,
   and the agent may not restart those units today.
3. **Fault tests only on the OKD lab?** The safety rule says kind and k3s, which do not run
   OVN. Proposed: accept the OKD lab for these rules, run before releases like the k3s
   lab.

## Later

- **Node-to-node check.** From the host, connect to another node's kubelet twice: on its
  own address, and on its OVN address (the second address of its pod range). If only the
  second fails, the tunnel between the nodes is broken (Geneve, UDP 6081). Report only.
  Needs a second OKD node, or OVN-Kubernetes on kind, to test.
- Upstream OVN-Kubernetes: rules for its namespace, and OVS in a pod.
- Pod range nearly full.
