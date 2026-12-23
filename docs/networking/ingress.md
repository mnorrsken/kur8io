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

## What it does not see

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

**A certificate is not renewed.** The evidence says how long the old one is valid. Look at
what cert-manager waits for:

```sh
kubectl describe certificate -n <namespace> <name>
kubectl get certificaterequests,orders,challenges -n <namespace>
```

If many certificates are reported together, cert-manager itself is likely down.
