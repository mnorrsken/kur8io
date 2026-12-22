# Certificates

Part of the domain [`node`](README.md).

## Certificates that expire

`node-certificates-expiring` reads the certificates on each node every 10 minutes
and finds those with less than 30 days left:

| Distribution | Folders |
| --- | --- |
| kubeadm | `/etc/kubernetes/pki`, `/etc/kubernetes/pki/etcd`, `/var/lib/kubelet/pki` |
| k3s | `/var/lib/rancher/k3s/server/tls`, its `etcd` folder, `/var/lib/rancher/k3s/agent` |

The evidence names every such certificate and when it ends. Only the files' dates
are used; no private key is sent anywhere.

### k3s

k3s renews its certificates when it starts, if they have less than 90 days left. So
the repair is a restart of `k3s-agent` or, on a server, of `k3s`. Both are high
risk and wait for approval.

### kubeadm

Report only. Renewing changes files that you own, and the control plane must
restart after it. On one control-plane node at a time:

```sh
kubeadm certs check-expiration
kubeadm certs renew all
# then restart kube-apiserver, kube-controller-manager, kube-scheduler and etcd
```

`kubeadm upgrade` renews them too, so a cluster that is upgraded every year does not
get here.

## Certificate requests that wait

With `serverTLSBootstrap: true`, each kubelet asks for its serving certificate
through a CertificateSigningRequest (CSR), and nothing in a kubeadm cluster approves
it. Until somebody does, `kubectl logs` and `kubectl exec` fail on that node.
`node-kubelet-csr-pending` finds a request that has waited 5 minutes.

`node-approve-kubelet-serving-csr` approves it after you approve the Remediation. It
refuses the request unless all of this is true:

- the node itself made it, for the kubelet serving signer;
- every DNS name and IP address in it belongs to that Node;
- it asks only for the usages of a serving certificate.

Any other request that waits, such as one for a client certificate, is reported:

```sh
kubectl get csr
kubectl describe csr <name>
kubectl certificate approve <name>     # only when you know who asked
```

k3s makes the kubelets' certificates itself and has no such requests.
