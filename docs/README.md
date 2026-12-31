# Kuratio documentation

This repository has two applications, each with its own chart, API group and rules:

- **Kuratio** (chart `kur8io`) looks after the cluster itself. Everything here is about it,
  except the page below.
- **Kuratio Workloads** (chart `kur8io-workloads`) looks after the teams' own applications.
  All about it is on one page: [Kuratio Workloads](workloads.md).

## Kuratio

Install, Policy, safety rules and daily use are in the [main README](../README.md).
This folder describes the rules, one folder per domain, and the [web UI](ui.md).

To add your own, see [Write your own checks and runbooks](write-rules.md). The reference
lists what they can use: [check sources and variables](reference/sources.md),
[node probes](reference/probes.md), [actions](reference/actions.md) and
[plugins](reference/plugins.md). For a product that none of them covers,
[build a plugin](plugins.md).

| Domain | Pages |
| --- | --- |
| [`node`](node/README.md) | [Kubelet and container runtime](node/kubelet-and-runtime.md) · [Memory and watchdog](node/memory.md) · [Lost nodes and fencing](node/fencing.md) · [Certificates](node/certificates.md) |
| [`control-plane`](control-plane/README.md) | API server, scheduler, controller-manager |
| [`etcd`](etcd/README.md) | Members, database size, disk |
| [`cni`](cni/README.md) | [Flannel](cni/flannel.md) · [Cilium](cni/cilium.md) · [OVN-Kubernetes](cni/ovn-kubernetes.md) · [Multus](cni/multus.md) |
| [`kube-proxy`](kube-proxy/README.md) | Service rules on each node |
| [`networking`](networking/README.md) | [Load balancers and BGP](networking/load-balancer.md) · [Ingress, Gateway API and certificates](networking/ingress.md) · [The network between nodes](networking/node-network.md) · [Services](networking/services.md) · [NetworkPolicies](networking/network-policy.md) · [EgressIPs](networking/egress-ip.md) · [OVN-Kubernetes objects](networking/ovn-objects.md) |
| [`dns`](dns/README.md) | CoreDNS and upstream DNS |
| [`api-machinery`](api-machinery/README.md) | Webhooks, aggregated APIs, namespaces |
| [`storage`](storage/README.md) | [CSI drivers and volumes](storage/csi.md) · [Claims that fill up](storage/capacity.md) · [Rook-Ceph](storage/ceph.md) |
| [`database`](database/README.md) | [PostgreSQL by CloudNativePG](database/cnpg.md) |
| [`gitops`](gitops/README.md) | Argo CD and the applications of the infrastructure |
| [`backup`](backup/README.md) | Backups by K8up and Velero |
| [`capacity`](capacity/README.md) | [Disks, images and logs](capacity/disk.md) · [Pressure and evictions](capacity/pressure.md) · [Kernel limits and the clock](capacity/kernel.md) · [Limits, quotas and blocked drains](capacity/sizing.md) |
| [`kuratio`](kuratio/README.md) | Kuratio's own checks, plugins and pods |

## How to read the pages

Every domain page has the same parts.

**Checks** are what Kuratio looks at:

- **Severity** says how bad the fault is: `critical` (down now, or data at risk),
  `warning` (less safety, or breaks soon) or `info` (no hurry). It changes nothing about
  what Kuratio may do.
- **For** is how long the fault must last before anything happens. A `-` means at
  once; the check then often has its own waiting time, which the text says.
- **Then** is what follows: the name of the runbook, or *report* when there is
  none. A report is an `Undiagnosed` incident, which also sends a
  [notification](../README.md#notifications).

**Runbooks** are what Kuratio can do:

- **Risk** low runs by itself in a domain in `enforce`. High waits for approval,
  unless the Policy names the runbook in `autoApprove`.
- **Cooldown** is the least time between two runs on the same target. A run of another
  runbook with the same actions counts too.
- **Offline** means the node agent may run it on its own node
  [when the API is down](../README.md#when-the-api-is-down).

**When it is reported** says what you can do about a fault that Kuratio leaves to
you.

To see the exact condition of a check, or the steps of a runbook, read the files
in [`charts/kur8io/rules`](../charts/kur8io/rules), or ask the cluster:

```sh
kubectl get kuratiocheck.kur8io.nlforge.se <name> -o yaml
kubectl get kuratiorunbook.kur8io.nlforge.se <name> -o yaml
```
