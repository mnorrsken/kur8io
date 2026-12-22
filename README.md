# Kuratio (kur8io)

Kuratio is an offline-first Kubernetes operator that detects and repairs faults
in cluster infrastructure: control plane, etcd, kubelet, container runtime, CNI
and DNS. It works from built-in rules and needs nothing outside the cluster.
Application workloads are out of scope.

> **Status: pre-alpha.** The API (`kur8io.nlforge.se/v1alpha1`) and the
> controller and node agent are in place, with built-in rules for the control
> plane, etcd, kubelet, container runtime, CNI, kube-proxy, DNS and the API
> machinery (milestone 1), with plugins for Flannel and Cilium. Storage rules
> for any CSI driver and for Rook-Ceph are in progress (milestone 2). Many of them only detect
> and leave the repair to a human. Every domain starts in `observe`, so a new
> install changes nothing in the cluster.

## Principles

- **Offline first.** Detection, diagnosis and repair run from shipped rules. An
  LLM is never required.
- **Bounded actions.** Every repair is a typed, pre-written action with
  preconditions and verification. Nothing runs free-form commands.
- **Changes nothing by default.** Every domain starts in `observe` mode and is
  promoted by hand to `suggest` (remediations wait for approval) or `enforce`
  (low-risk runbooks run automatically). `enforce` takes effect only after the
  domain has run 7 days in `suggest` with no failed or rejected remediation
  (`spec.soakPeriod`); `kubectl get policy cluster -o yaml` shows how far each
  domain has come under `status.domains`.
- **Works without the API.** When a node agent has reached no API server for
  5 minutes, it may run a runbook marked `offline: true` on its own node,
  control-plane nodes included: low risk, node-side steps only
  (`RestartSystemdUnit`, `RestartStaticPod`, `FreeMemory`, `RebootNode`), the
  domain in `enforce` in its cached Policy, and the same safety gate
  (cooldown, pause, soak). If
  that does not end the fault, it may run the matching `lastResort` runbook,
  such as a reboot, without approval. It writes what it did to its journal and
  posts an Event on the node when the API is back.
- **A node hung on memory comes back.** The agent frees memory by killing the
  BestEffort or Burstable pod that uses the most (never static pods,
  `kube-system` or Kuratio's own), then reboots the node as a last resort. A
  node too hung for the agent is rebooted by the kernel watchdog the agent
  feeds (chart value `agent.watchdog.enabled`, off by default; needs a
  watchdog driver such as `softdog` on the nodes and makes the agent
  privileged).
- **The control plane restarts one instance at a time.** On kubeadm, an API
  server that stays not ready, or a scheduler or controller-manager with no
  active leader (its Lease not renewed), is restarted through the container
  runtime, as after a crash, only while the other control-plane nodes keep
  quorum. On a single control plane the safety gate holds it (approval does
  not lift that) and a human acts.
- **etcd one member at a time.** A hung or crashed etcd member is restarted,
  and a member whose database nears its quota while mostly free space is
  defragmented, only while the other members keep quorum. A member that sees
  no leader, a database full of live data, and the `NOSPACE` alarm go to a
  human. Restore from a snapshot is never automatic. To defragment, the agent
  reads the etcd client certificate on control-plane nodes (kubeadm's
  healthcheck client, k3s's etcd client).
- **kube-proxy is checked from the node.** The agent connects to the
  kubernetes Service's ClusterIP and to the API servers directly. When only
  the ClusterIP fails, the node's kube-proxy is restarted (its pod on
  kubeadm, k3s-agent on k3s), which writes its rules again.
- **CoreDNS is asked pod by pod.** The controller sends DNS queries straight
  to each ready CoreDNS pod IP (new Check source `Endpoints`), not through
  the Service. A pod that takes a TCP connection on port 53 but does not
  answer is deleted, so its Deployment makes a new one. A pod it cannot reach
  at all, and an upstream DNS that fails, go to a human.
- **Maintenance is not a fault.** A cordoned node (`kubectl drain`), and a
  node back from a reboot for less than 5 minutes (Policy
  `spec.settlePeriod`), gets no new incident, and
  the Cilium rule does not report other nodes that cannot reach it. Faults
  that were already open stay open. `kubectl get policy cluster -o yaml`
  lists these nodes under `status.maintenance`. A node cordoned for more than
  2 hours is reported, so one that never came back is not forgotten.
- **Some faults are only reported.** Crash loops of control-plane pods,
  kube-proxy and CoreDNS, CoreDNS with too few replicas, pods the scheduler
  never looked at, a namespace stuck in `Terminating`, an API server that
  throttles with 429, a slow etcd disk, and kubeadm certificates that expire
  within 30 days become Undiagnosed incidents. Kuratio never scales CoreDNS and never
  removes finalizers.
- **Webhooks are checked with dry runs.** Every minute the controller creates
  a Pod and a ConfigMap with dry run in its own namespace (nothing is stored).
  A webhook the API server cannot call is a fault, and so is an aggregated
  APIService that is unavailable. The pods of its Service are restarted one
  at a time, unless the Service has no endpoints. Kuratio never turns a
  webhook to fail open.
- **The CNI is checked through plugins.** A plugin is a DaemonSet that
  serves probes (and later actions) to the node agent over a Unix socket
  (gRPC, `v1alpha1`). The chart ships two, off by default:
  `plugins.flannel.enabled` (Flannel as a DaemonSet or inside k3s: subnet
  file, its interface, routes to the other nodes' pods, MTU) and
  `plugins.cilium.enabled` (the Cilium agent's status, IPAM use, and
  cilium-health's view of the other nodes). The agent calls a plugin only
  when the Policy lists it:

  ```yaml
  spec:
    plugins:
      - name: cilium
  ```

  A broken Flannel or Cilium agent on a node is restarted, a node with
  `NetworkUnavailable` gets the same repair as one whose network is not
  ready, and host-local IP addresses held by containers that are gone are
  released. A pod stuck on sandbox creation is recreated once the node's CNI
  is healthy and only while the pod is still stuck. A full pod range, nodes
  that cannot reach each other, and an MTU mismatch go to a human; the Cilium
  operator is restarted only with approval.
- **Approvals are narrow.** A kubelet serving CSR that waits 5 minutes is
  approved only after a human approves the remediation, and only when the node
  asked for its own names. On k3s, expiring certificates are renewed by
  restarting k3s-agent or k3s, also only with approval. kubeadm certificates
  are detect only.
- **Storage is checked for any CSI driver.** A CSI driver pod (found by its
  sidecar images) not ready for 5 minutes is restarted, node pods too, unless
  it is crash-looping. These pods are found from the kubelet's probe and
  back-off Events, so the cost follows the failing pods, not the cluster size. A pod that cannot mount its volume for 10 minutes is
  recreated once its node has no other storage incident. A VolumeAttachment
  whose node has been gone 10 minutes is deleted. A claim that waits 10
  minutes for a provisioner that gives no answer gets the provisioner's leader
  pod restarted (found by its leader-election Lease). A provisioner that
  answers with an error, a driver not registered on a node, an attach that
  fails, a detach that hangs, a claim or volume that has been terminating
  for an hour, and a volume whose filesystem failed (remounted read-only, or
  ext4 with errors recorded) go to a human.
- **Claims that fill up are grown, within a cap you set.** The agent asks
  its kubelet how full each claim on its node is. One that is 90% full (space
  or inodes), or half full and set to fill within a day, grows by half its
  size, at least 1Gi, up to its cap: the claim's `kur8io.nlforge.se/max-size`
  annotation, or the Policy's `spec.volumeExpansion.maxSize`. There is no
  cap by default, so nothing grows until you set one. Past the cap, or with
  none, a human approves each step. `kur8io.nlforge.se/expand: "false"` turns
  it off for a claim; one that Argo CD, Flux or an owner manages grows only
  with the max-size annotation, and never past it.
- **Ceph run by Rook is checked through a plugin.** `plugins.ceph.enabled`
  installs it next to the controller, which calls it once the Policy lists
  it. It reads the CephCluster and the Ceph mgr's metrics and has no Ceph
  key:

  ```yaml
  spec:
    plugins:
      - name: ceph
        actions: [RestartDaemon]
  ```

  An OSD or monitor that crashed gets a new pod, but only while every
  placement group is active without it. Ceph's health, a pool that is 80%
  full and placement groups with too few copies go to a human.

## API

All kinds are cluster-scoped.

| Kind | Purpose |
| --- | --- |
| `Check` | What to observe, from which source, and how often |
| `Runbook` | Maps a diagnosis to ordered, typed actions with risk level, verification and cooldown |
| `Incident` | One detected fault: evidence, diagnosis, state history |
| `Remediation` | One run of a runbook; waits for approval when the policy or risk requires it |
| `Policy` | The singleton `cluster`: mode per domain, rate limits, maintenance windows, exclusions, allowed plugins |

Examples are in [`config/samples`](config/samples).

## Helm chart

```sh
helm install kur8io oci://ghcr.io/mnorrsken/charts/kur8io --version <version> \
  --namespace kur8io-system --create-namespace
```

No Secret and no required values. The controller and the node agent run on the
host network and the agent mounts host paths, so the namespace needs the label
`pod-security.kubernetes.io/enforce=privileged`. The image is
`ghcr.io/mnorrsken/kur8io` (linux/amd64, linux/arm64). CRDs are installed from
the chart's `crds/` folder on first install only; Helm does not upgrade them, so
apply `charts/kur8io/crds/` by hand after an upgrade that changes them.

## Development

```sh
make test     # envtest: unit and API validation tests
make verify   # test, lint, govulncheck, chart lint, build
make run      # run the manager against the current kube context
```

Requires Go, Helm and Docker. Generated files (`config/crd/bases`,
`config/rbac/role.yaml`, and their copies in the chart via `make helm-sync`) are
never edited by hand.

## License

Apache-2.0. See [LICENSE](LICENSE).
