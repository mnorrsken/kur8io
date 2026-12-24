# Ingress, Gateway API and certificates

Part of the domain [`networking`](README.md).

## Controller pods

Kuratio restarts a pod of Traefik or ingress-nginx that runs but is not ready for 3
minutes. Such a pod gets no traffic already, so nothing is lost. It finds the pods by the
label `app.kubernetes.io/name`, in any namespace, so also the Traefik that k3s installs.

A router pod of OKD or OpenShift (namespace `openshift-ingress`) is only reported. It has an
hour to stop, and one whose HAProxy hangs takes all of it. It keeps ports 80 and 443 of its
node that long, so the new pod needs another free node. A shorter `--grace-period` did not
help in a test.

A Route that a router refuses is reported with the router's reason, such as
`HostAlreadyClaimed`.

An admission webhook of a controller that does not answer has its own rule, in
[`api-machinery`](../api-machinery/README.md).

## cert-manager

The controller and the cainjector of cert-manager renew a Lease every few seconds. If the
leader's pod runs but its Lease is 5 minutes old, the program hangs, and Kuratio restarts the
pod. The cainjector has no probe, so Kubernetes does not see this. Webhooks then keep an old
CA, and stop working when their certificate changes.

Kuratio looks for the Lease in `kube-system`, cert-manager's default, and in `cert-manager`.
Old Leases of pods that no longer exist do not matter.

An issuer that is not ready is reported with cert-manager's reason and the number of
certificates that use it.

## What it does not see

- **cert-manager with its Leases in another namespace** (`--leader-election-namespace`).

- **Certificates without cert-manager.** They are in Secrets, which Kuratio may not read.
- **Traefik's IngressRoutes and plain Ingresses.** They have no status that says whether
  they work.

## When it is reported

**A Gateway does not work.** The evidence has the controller's own reason. If nobody took
the Gateway, its `gatewayClassName` is wrong or the controller does not run. A listener
with `ResolvedRefs` often misses its TLS Secret, or a `ReferenceGrant` for a Secret in
another namespace.

**A route does not work.** With `Accepted` the Gateway does not allow it: look at the
listener's `allowedRoutes` and hostnames. With `ResolvedRefs` a Service in it is missing.

**A certificate is not renewed.** The evidence says how long the old one is valid. With an
ACME issuer such as Let's Encrypt, `acme` has the state of each challenge and the reason, such
as a DNS record that is not visible yet or a rate limit. To see all steps:

```sh
kubectl describe certificate -n <namespace> <name>
kubectl get certificaterequests,orders,challenges -n <namespace>
```

If many certificates are reported together, cert-manager itself is likely down.

**An issuer is not ready.** With ACME, the server cannot be reached or refuses the account.
With a CA issuer, its Secret is missing or has no valid certificate.
