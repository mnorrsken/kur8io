# Domain `control-plane`

The API server, the scheduler and the controller-manager. etcd has
[its own domain](../etcd/README.md).

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `control-plane-apiserver-not-ready` | critical | The node's own API server fails `/readyz` | 1m | kubeadm: `control-plane-restart-apiserver`. k3s: report |
| `control-plane-no-leader` | critical | The Lease of the scheduler or controller-manager was not renewed for a minute | 1m | `control-plane-restart-scheduler` or `control-plane-restart-controller-manager` |
| `control-plane-crash-loop` | critical | A control-plane pod is in a crash loop (kubeadm) | 5m | report |
| `control-plane-cannot-start` | critical | A control-plane pod has a container that does not start, mostly because of its image (kubeadm) | 5m | report |
| `control-plane-apiserver-throttling` | warning | The API server turns away more than 10 requests a minute (429) | 5m | report |
| `control-plane-stored-objects-large` | warning | The objects of one kind take more than 100 MiB and 1% of the node's memory | 15m | report |
| `control-plane-pods-not-scheduled` | critical | Pods wait for 2 minutes and the scheduler never looked at them | 1m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `control-plane-restart-apiserver` | Restarts this node's API server | low | 30m | yes |
| `control-plane-restart-scheduler` | Restarts the scheduler that held the Lease | low | 30m | no |
| `control-plane-restart-controller-manager` | Restarts the controller-manager that held the Lease | low | 30m | no |

The agent stops the component's container through the container runtime, and the
kubelet starts it again, as after a crash. Deleting the pod in the API would not
do that: these are static pods.

One instance is restarted at a time, and only while the other control-plane nodes
keep quorum. On a cluster with one control-plane node these repairs wait, and a
human acts.

**k3s** runs the whole control plane inside `k3s.service`, so none of these runbooks
works there. A k3s server that hangs is found by the kubelet and runtime checks of
the domain [`node`](../node/kubelet-and-runtime.md).

## Why the kubelet is not enough

The kubelet restarts a component whose process is dead. It does not help when the
process is alive but stuck: an API server that lost its connection to etcd, or a
scheduler that no longer schedules. These checks look for that.

## When it is reported

**Crash loop.** A new restart would crash the same way. The evidence has the exit
code and the last message. Look at the newest change in
`/etc/kubernetes/manifests`, and at the log:

```sh
crictl ps -a --name kube-apiserver
crictl logs <container-id>
```

**Cannot start.** The kubelet never got a container to run. The evidence has its reason,
such as `ImagePullBackOff`, and the image. Correct the manifest in
`/etc/kubernetes/manifests`, or make the image available.

**API server not ready.** For kubeadm the evidence also says what its container does:

| `container` | Meaning |
| --- | --- |
| `running` | It is alive, but not ready. See `failed-checks` |
| `exited` | It crashes. `last-exit` and `last-log` say how and why |
| `not started` | The pod is there without a container, mostly because of its image |
| `no pod` | The kubelet has no usable manifest: it is missing, or it is not valid YAML |

With one control-plane node there is no API server left to write the incident to. The
same evidence is then in the agent's journal on that node, a minute after the fault
began:

```sh
sudo grep '"evidence"' /var/lib/kur8io/journal.jsonl | tail -1
```

For the last two cases, the kubelet has the details: `journalctl -u kubelet -n 100`.

**Throttling.** The evidence names the busiest priority level. Find the client that
sends too much, often a controller in a loop:

```sh
kubectl get --raw /debug/api_priority_and_fairness/dump_priority_levels
kubectl get flowschemas,prioritylevelconfigurations
```

**Large stored objects.** The API server keeps them in memory, several times as large as
in etcd. On a small control-plane node a few hundred MiB can fill the memory. It is often
a scanner or policy engine that writes a report for every image or pod. The evidence
names the largest kinds. Turn off the reports you do not read, or let them expire sooner.
Kubernetes tells these sizes since 1.34; older versions pass.

```sh
kubectl get --raw /metrics | grep apiserver_resource_size_estimate_bytes | sort -g -k2 | tail -5
```

**Pods not scheduled.** There is one incident for all such pods, not one per pod. The
scheduler holds its Lease but does no work, or does not run at all. Look at its log;
on k3s, check that it was not started with `--disable-scheduler`. Pods with another
`schedulerName`, and pods held by scheduling gates, do not count.

## Tests

`control_plane_test.go` (three control-plane nodes), `apiserver_test.go`,
`crash_loop_test.go`, `flowcontrol_test.go`, `stored_objects_test.go` and
`unscheduled_test.go` in [`test/fault`](../../test/fault).
