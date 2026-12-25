# Multus

Part of the domain [`cni`](README.md). Multus gives pods more than one network. On OKD and
OpenShift every pod's network goes through it. Tested on OKD 5.0.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `cni-multus-not-answering` | warning | The node's Multus daemon does not answer (needs the [OVN plugin](ovn-kubernetes.md#turn-on-the-plugin)) | 2m | `cni-restart-multus` |
| `cni-multus-attachment-refused` | warning | A pod asks for a network that does not exist, that is in another namespace, or that Multus cannot read | 2m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `cni-restart-multus` | Deletes the node's `multus` pod in `openshift-multus` | low | 30m | no |

While the daemon hangs, no new pod on the node gets a network. Pods that run do not need it.
Its container has no liveness or readiness probe on OKD, so the pod looks fine.

## When it is reported

**An attachment is refused.** The evidence `reason` is what Multus says. Compare the pod's
annotation `k8s.v1.cni.cncf.io/networks` with the NetworkAttachmentDefinitions:

```sh
kubectl get network-attachment-definitions -A
```

- *cannot find a network-attachment-definition*: make it, or correct the name.
- *namespace isolation enabled*: a pod may only use definitions of its own namespace, or of
  `default`.
- *failed to parse*: the annotation is not valid JSON.

The kubelet keeps trying, so the pod starts by itself once the definition is there.
`cni-recreate-stuck-pod` leaves these pods alone: a new pod would ask for the same.

**Not found:** an attachment that works for the pod but leads nowhere, such as a wrong VLAN.

## Tests

`openshift_test.go` in [`test/fault`](../../test/fault) (`make test-fault-okd`).
