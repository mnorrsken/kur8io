# Rook-Ceph

Part of the domain [`storage`](README.md). For Ceph clusters that
[Rook](https://rook.io) runs inside Kubernetes. Needs the `ceph` plugin.

## Turn on the plugin

```yaml
# Helm values
plugins:
  ceph:
    enabled: true
    namespace: rook-ceph      # must exist already
---
# Policy
spec:
  plugins:
    - name: ceph
      actions: [RestartDaemon]   # leave out to only observe
```

- The plugin runs next to the controller, on the control-plane nodes.
- It reads the CephCluster object, the daemons' pods and the metrics of the Ceph mgr. It
  has no Ceph key, so it cannot change anything inside Ceph.
- Its one action deletes pods, only in the Rook namespace.
- The mgr's metrics must be on (Rook's default) and use plain HTTP. Rook's metrics over
  TLS are not supported.

## What is checked

**Health** (`storage-ceph-health`). `HEALTH_ERR` or `HEALTH_WARN` for 10 minutes. The
evidence has Ceph's own messages.

**Daemons** (`storage-ceph-daemon-down`). An OSD that is down, or a monitor that is not in
quorum, for 5 minutes. A daemon that keeps crashing and comes back for moments counts as
down.

**Pools** (`storage-ceph-pool-near-full`). 80% of a pool is used, for 10 minutes.

**Placement groups** (`storage-ceph-pgs-stuck`). Some of them do not serve, or have too few
copies, for 15 minutes. Groups that only move, because Ceph is balancing, are no fault.

A node that is drained or reboots takes its OSDs down with it. So while any node is in
maintenance, `HEALTH_WARN` and missing copies are not reported. `HEALTH_ERR` and groups that
do not serve always are.

## What is repaired

`storage-ceph-restart-daemon` deletes the pod of a crashed OSD or monitor, and Rook's
Deployment makes a new one. This helps where the kubelet's own restarts do not, because a
new pod runs Rook's init containers again.

It runs only if all of this is true, and the plugin checks it again just before it deletes
the pod:

- the container has crashed, and is not running now;
- Ceph itself has the daemon down;
- the other monitors have quorum;
- every placement group is active without this daemon.

The daemon is down already, so the restart takes no copy away. If one of these is not true, or
the plugin cannot read it, nothing is restarted and the incident goes to a human.

Kuratio never marks an OSD out, removes or replaces one, or changes a pool.

## When it is reported

Start with the Rook toolbox:

```sh
kubectl -n rook-ceph exec deploy/rook-ceph-tools -- ceph status
kubectl -n rook-ceph exec deploy/rook-ceph-tools -- ceph health detail
kubectl -n rook-ceph exec deploy/rook-ceph-tools -- ceph osd tree
```

| Evidence or message | Look at |
| --- | --- |
| `safe-to-restart` gives a reason | Ceph needs this daemon back, or others too. Fix the other daemons first |
| `crashed: false` | The daemon is down for another reason: its node is gone, its disk was removed, or it was scaled to 0 |
| A daemon still crashes after the restart | Its log: `kubectl -n rook-ceph logs <pod> --previous`. Often the disk |
| A pool is near full | Add OSDs, or delete data. At 95% Ceph stops all writes |
| Too few copies for a long time | Fewer hosts than the pool's `size`, or an OSD that does not come back |

See also Rook's
[common issues](https://rook.io/docs/rook/latest-release/Troubleshooting/ceph-common-issues/).
