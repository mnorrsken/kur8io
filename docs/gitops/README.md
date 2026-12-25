# Domain `gitops`

Argo CD, and the applications with which it installs the cluster's infrastructure.

Kuratio restarts Argo CD's own pods. It never starts a sync, and never changes an
Application or what one installs.

## Checks

| Check | Severity | Fault | For | Then |
| --- | --- | --- | --- | --- |
| `gitops-argocd-not-ready` | warning | A pod of the application controller, the repo server or the API server runs but is not ready | 5m | `gitops-restart-argocd-pod` |
| `gitops-argocd-controller-stuck` | warning | The controller is ready, but has compared nothing for 15 minutes while something waits for it | 5m | `gitops-restart-argocd-controller` |
| `gitops-argocd-cannot-start` | warning | A pod of Argo CD crashes again and again, or never starts | 10m | report |
| `gitops-argocd-cannot-load` | warning | More than half of the applications, and at least two, cannot be compared | 10m | report |
| `gitops-app-cannot-sync` | warning | An infrastructure application has an error, its last sync failed, or a sync runs for more than an hour | 15m | report |

## Runbooks

| Runbook | What it does | Risk | Cooldown | Offline |
| --- | --- | --- | --- | --- |
| `gitops-restart-argocd-pod` | Deletes that one pod | low | 30m | no |
| `gitops-restart-argocd-controller` | Deletes the controller's pod | low | 30m | no |

What Argo CD installed runs on while its pods restart. A sync that was running starts again.

Without Argo CD in the cluster the checks pass.

## Which applications count

Only those that install into this cluster and into an
[infrastructure namespace](../../README.md#policy): by default `kube-system` and Kuratio's
own. Add the namespaces of your ingress controller, storage and so on to the Policy. Other
applications are the business of their owners.

An application that is only `OutOfSync` is not a fault: it may wait for a human on purpose.

## A stuck controller

"Not compared for a long time" proves nothing alone, because polling Git can be turned off.
So something must also wait: a refresh or a sync that somebody asked for, or a new
application. An application with the annotation `argocd.argoproj.io/skip-reconcile` does
not count.

## What it does not see

- **One shard of several.** When only one of several controllers hangs, the others still
  compare applications.
- **OpenShift GitOps**, and other installations whose pods do not have Argo CD's usual names
  in the label `app.kubernetes.io/name`. Their applications are checked, their pods are not.
- **Applications whose namespace is only in the manifests**, not in the destination.
- **Flux.**

## When it is reported

**Most applications cannot be loaded.** The evidence has the first error. The usual causes
are Git or a Helm repository that does not answer, a credential that expired, DNS, or a
repo server without enough memory. There is one incident, not one for each application.

**An application cannot sync.** The evidence has Argo CD's own message. `InvalidSpecError`
means the application itself is wrong, such as its project or path. `ComparisonError` means
that its manifests cannot be made. A failed sync names the object that the API refused.

```sh
kubectl get application -n argocd <name> -o jsonpath='{.status.conditions}'
```

**Argo CD cannot start.** Argo CD often installs itself, so a bad change to it cannot be
repaired through Git. Apply the last good version by hand.

An Application can hold passwords in its Helm values. Kuratio may read Applications, but
leaves their sources out of the evidence, also where Argo CD repeats them in the status.
Error messages are kept.

## Tests

`platform_test.go` in [`test/fault`](../../test/fault): `make test-fault-platform`, on kind
with Argo CD.
