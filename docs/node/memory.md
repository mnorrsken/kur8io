# Memory and watchdog

Part of the domain [`node`](README.md).

## When a node runs out of memory

The agent reads `/proc/meminfo` and the memory pressure in
`/proc/pressure/memory`. For 2 minutes, one of these must be true:

- less than 3% of the memory is available, or
- all tasks stood still, waiting for memory, for a quarter of the last minute.

Then Kuratio does two things, one after the other.

### 1. Kill the largest pod

`node-free-memory` kills one pod: the BestEffort pod that uses the most memory, or
when there is none, the Burstable pod that does. It writes to the pod's cgroup, so
it works even when the container runtime hangs. The pod's controller or the
kubelet starts it again.

Never killed: Guaranteed pods, static pods, pods in `kube-system`, and Kuratio's
own.

> Other infrastructure pods can be chosen. If such pods run outside `kube-system`
> (a storage backend, for example), give them equal requests and limits, so they
> are Guaranteed.

### 2. Reboot the node

`node-reboot-memory` follows only when step 1 did not help: the memory is still
gone, or there was no pod to kill because the memory is used outside Kubernetes. It
runs at most once an hour, so a node that comes back in the same state does not
reboot in a loop.

| Situation | Does the reboot need approval? |
| --- | --- |
| `suggest`, or `enforce` without `autoApprove` | Yes |
| `enforce`, and the Policy has `node-reboot-memory` in `autoApprove` | No. The packs `node-recovery` and `unsafe` do this |
| `enforce`, and the API has been out of reach for 5 minutes | No |

A control-plane node is rebooted, while the API works, only if the others keep
quorum. So a cluster's only control-plane node is never rebooted this way.

## The watchdog

A node can hang so hard that the agent does not run either. The Linux kernel
watchdog covers that. The agent feeds it all the time; when nobody has fed it for
5 minutes, the kernel reboots the node.

It is off by default, and no policy pack turns it on:

```yaml
agent:
  watchdog:
    enabled: true
    device: /dev/watchdog
    timeout: 5m
```

Before you turn it on:

- Every node needs a watchdog device. A Raspberry Pi has one in hardware. Without
  hardware, load the software one: `modprobe softdog`, and put `softdog` in
  `/etc/modules-load.d/` so it is there after a reboot. It runs in the kernel, so
  it does not help when the kernel itself is dead.
- systemd must not use the device. `systemctl show -p RuntimeWatchdogUSec` must say `0` or
  `infinity`. Some systems, Raspberry Pi OS among them, may turn it on.
- It makes the agent's container privileged.
- An agent that stays away for longer than the timeout (a crash loop, an image
  that cannot be pulled) also reboots the node. A normal upgrade or uninstall does
  not, unless the kernel was built with `CONFIG_WATCHDOG_NOWAYOUT`.
- The watchdog does not look at the Policy. It works in `observe` and while
  Kuratio is paused.

The watchdog brings the node back. To let other nodes take over its pods and volumes in
the meantime, add [fencing](fencing.md).

## After a reboot

```sh
kubectl get kuratioincidents.kur8io.nlforge.se | grep node-memory
sudo grep -E 'action|offline' /var/lib/kur8io/journal.jsonl | tail
```

The step's message names the pod that was killed and how much memory it used. If it
is always the same one, give it a memory limit.
