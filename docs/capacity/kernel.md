# Kernel limits and the clock

Part of the domain [`capacity`](README.md).

## Kernel limits

Some limits hold for the whole node. When one is reached, unrelated things fail with
errors that do not name the cause. Kuratio reports a node when 80% is used:

| Limit | What you see when it is full | Setting |
| --- | --- | --- |
| `conntrack` | New connections time out; `nf_conntrack: table full, dropping packet` in the kernel log | `net.netfilter.nf_conntrack_max` |
| `files` | `Too many open files in system` | `fs.file-max` |
| `processes` | `fork: Resource temporarily unavailable` | `kernel.pid_max` or `kernel.threads-max` |
| `inotify-instances` | `Too many open files` in kubelet, containerd and pods that watch files | `fs.inotify.max_user_instances` |
| `inotify-watches` | `No space left on device`, while the disk has space | `fs.inotify.max_user_watches` |

The kernel does not tell others how many inotify instances a user has. So the agent
tries to open five of them for a moment. It can only see when root has none left, not
when 80% is used. Pods that run as another user have their own count, which it does not
see.

### When it is reported

The evidence has a command with twice the present value. Kuratio does not run it: such
settings belong to whatever sets up your nodes, and would be gone after a reboot.

```sh
# on the node, until the next reboot
sysctl net.netfilter.nf_conntrack_max=524288
# for good
echo 'net.netfilter.nf_conntrack_max=524288' > /etc/sysctl.d/90-conntrack.conf
```

kube-proxy sets the connection tracking limit itself when it starts (`conntrack.maxPerCore`
and `conntrack.min` in its configuration). Change it there.

## The clock

Certificates, Leases and etcd need nodes whose clocks agree. For 10 minutes, one of these
must be true:

- a time service (chrony, systemd-timesyncd, ntpd, NTPsec or OpenNTPD) is enabled on the
  node, and none runs;
- the node's clock is 5 seconds or more away from most clocks: its own and those of the
  API servers on other nodes.

Then `capacity-restart-time-sync` restarts the service. When it starts, it asks its
servers again and sets the clock.

With only one API server there is no majority, so the node counts as the wrong one. A
wrong clock on a single control-plane node then shows as an incident on every *other*
node.

### When it is reported

**No time service.** Virtual machines often get their time from the host. If that is off,
install chrony, or repair the host's clock.

**The restart did not help.** The service cannot reach its servers, or they are wrong:

```sh
chronyc sources -v        # chrony
timedatectl timesync-status   # systemd-timesyncd
```
