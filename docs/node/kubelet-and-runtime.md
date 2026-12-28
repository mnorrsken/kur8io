# Kubelet and container runtime

Part of the domain [`node`](README.md).

## What is checked

**Kubelet** (`node-kubelet-healthz`). Every 15 seconds the agent asks
`http://127.0.0.1:10248/healthz` on its node. No good answer for 30 seconds is a
fault. A single missed answer is not: the kubelet is slow for a moment when it
pulls large images.

**Container runtime** (`node-container-runtime`). The agent asks containerd or
CRI-O for its status over its socket. No answer for a minute, or an answer that
says "not ready", is a fault. The kubelet does not repair this by itself; it only
marks the node `NotReady` later.

**PLEG** (`node-kubelet-pleg-unhealthy`). When the kubelet has not been able to list
its containers for 3 minutes, it marks the node `NotReady` with "PLEG is not
healthy". The cause is nearly always the runtime, so the repair is the same. This
check reads the Node object, so it needs the API.

## What is done

Which unit is restarted depends on the node:

| Node | Kubelet fault | Runtime or PLEG fault |
| --- | --- | --- |
| kubeadm with containerd | `kubelet.service` | `containerd.service` |
| kubeadm with CRI-O | `kubelet.service` | `crio.service` |
| k3s agent | `k3s-agent.service` | `k3s-agent.service` |
| k3s server | `k3s.service`, high risk | `k3s.service`, high risk |

- Restarting these units leaves running containers alone.
- On k3s the kubelet and containerd run inside the k3s unit. Two faults at once
  still give one restart, and on a server one approval: they
  [share one repair](../../README.md#approve-a-repair), also with etcd's.
- On a k3s server the unit is also the API server, the scheduler and often etcd.
  That is why its restart is high risk.
- Without the API the agent may restart the kubelet, k3s-agent, containerd or
  CRI-O on its own node.

## When it still fails

The incident becomes `Undiagnosed` with reason `VerificationFailed`. Look on the
node:

```sh
systemctl status kubelet containerd     # k3s: k3s or k3s-agent
journalctl -u kubelet -n 100
crictl info                             # k3s: k3s crictl info
df -h                                   # a full disk is a common cause
```
