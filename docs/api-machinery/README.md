# Domain `api-machinery`

Parts that hang on to the API server and can block it: admission webhooks,
aggregated APIs, and namespaces that cannot be deleted.

## Checks

| Check | Fault | For | Then |
| --- | --- | --- | --- |
| `api-machinery-webhook-failing-closed` | The API server cannot call a webhook, and that blocks creates | 2m | `api-machinery-restart-webhook-pods`. No endpoints, or called by URL: report |
| `api-machinery-apiservice-unavailable` | An aggregated API, such as metrics-server, is not available | 2m | Its pods do not answer: `api-machinery-restart-apiservice-pods`. Else: report |
| `api-machinery-namespace-stuck-terminating` | A namespace has been in `Terminating` for 5 minutes | 5m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `api-machinery-restart-webhook-pods` | Restarts the pods behind the webhook's Service, one at a time | low | 30m | no |
| `api-machinery-restart-apiservice-pods` | Restarts the pods behind the APIService's Service, one at a time | low | 30m | no |

## Webhooks

A webhook with `failurePolicy: Fail` that hangs blocks every create it matches. If it
matches Pods, nothing in the cluster can start or be replaced.

Every minute the controller creates a Pod and a ConfigMap **as a dry run** in its own
namespace. The webhooks see them like real ones, and nothing is stored. A webhook
that answers works, even if its answer is no. A call that fails is a fault.

- A webhook that leaves Kuratio's namespace out (`namespaceSelector`) is not seen.
- Kuratio never changes a webhook to `failurePolicy: Ignore`: its configuration
  belongs to its owner.

## When it is reported

**A webhook without endpoints.** Its pods are gone or not ready, and may themselves be
blocked by the webhook. The evidence names the configuration. When you must get the
cluster going first, delete that configuration; the product's operator or Helm chart
makes it again:

```sh
kubectl get pods -n <namespace>
kubectl delete validatingwebhookconfiguration <name>   # or mutatingwebhookconfiguration
```

**An aggregated API.** The evidence has the reason. `MissingEndpoints` or
`ServiceNotFound` means its pods or Service are gone. If the product was removed on
purpose, delete the leftover APIService.

**A namespace in Terminating.** The evidence shows the namespace's conditions, which
name what is left. Common causes:

- An aggregated API is down, so the namespace controller cannot list everything. Fix
  that first; the namespace then goes by itself.
- Objects keep a finalizer whose controller is gone. Kuratio never removes a
  finalizer. Do it by hand only when you know what it was waiting for: it often
  protects data or something outside the cluster.

## Tests

`webhook_test.go` and `api_machinery_test.go` in [`test/fault`](../../test/fault).
