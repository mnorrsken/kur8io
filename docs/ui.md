# Web UI

A web page that shows Kuratio's checks, runbooks, incidents, remediations and Policy. It
changes nothing in the cluster, unless you turn on approvals or editing: then a signed-in user
can approve or reject a remediation, or change checks, runbooks and the Policy.

Kuratio does not need it, and it is off in the chart until you turn it on.

This page is about the UI of Kuratio for the cluster, in the chart `kur8io`. The other
application, [Kuratio Workloads](workloads.md#web-ui), has a UI of its own, where each user sees
only their own namespaces.

## What it shows

- **Overview:** remediations waiting for approval or held by Kuratio, open and
  Undiagnosed incidents, each domain's mode, nodes in maintenance, checks and runbooks
  with errors, recently finished remediations.
- **Incidents:** what is wrong in plain words, severity, evidence, diagnosis, history, the evidence bundle and
  notification state, the runbook used and the other runbooks for the check, and
  what keeps the repair from going on.
- **Incident groups:** incidents whose faults began at about the same time, the one seen
  first on top, and which faults are still there.
- **Nodes:** what the checks that run on each node last saw there, and since when. A node that
  reports no more is shown as unknown.
- **Remediations:** the incidents one is for, why it
  waits or stopped, each runbook step with its status, target and node, who approved
  it, and Approve and Reject buttons when you turn them on.
- **Checks and runbooks:** a description, severity, source, `faultWhen`, variables, evidence rules, steps and
  preconditions, circuit breakers, and the objects they link to. For each
  runbook, what Kuratio does when it matches (records only, waits for approval,
  runs on its own, ...) and why, by Kuratio's own rules.
- **Policy:** the mode asked for and the mode in force per domain, the soak
  period, auto-approved runbooks, maintenance, rate limits, windows,
  exclusions, plugins.
- **Catalog:** every source, probe and action that checks and runbooks can use, of
  Kuratio itself and of the plugins, with parameters, results and an example, and which
  rules use it.
- **Editor:** when you turn it on, an Edit button for checks, runbooks and the Policy.
  It suggests fields and values, explains the field at the cursor, and shows what would
  change before it saves.
- Kubernetes Events and the YAML of every object. Pages update live.

## How it works

One Go binary serves a JSON API and the embedded Svelte app. It watches the
seven Kuratio kinds (`kur8io.nlforge.se/v1alpha1`) through the API server,
the same way `kubectl` does: it never talks to Kuratio's controller or
agents.

## Install

The UI is part of Kuratio's chart and image, and has the same version:

```sh
helm upgrade kur8io oci://ghcr.io/mnorrsken/charts/kur8io --version <version> \
  --namespace kur8io-system --reset-then-reuse-values --set ui.enabled=true
kubectl -n kur8io-system port-forward svc/kur8io-ui 8080:80
```

All values are under `ui` in [`values.yaml`](../charts/kur8io/values.yaml), such as
`ui.ingress`. The UI is a Deployment of its own on the pod network, with its own
ServiceAccount. That one may `get`, `list` and `watch` the seven Kuratio resources and `list`
Events, nothing else: approvals and edits use the rights of the user, see below.

To run it outside the cluster with your kubeconfig, take the Linux binary `kur8io-ui` from the
[release](https://github.com/mnorrsken/kur8io/releases), or build it with `make ui`. Flags
(environment variables in brackets): `-listen` (`LISTEN_ADDR`, `:8080`), `-kubeconfig`
(`KUBECONFIG`), `-fixture` for a made-up cluster, `-log-level` (`LOG_LEVEL`), and the OIDC
flags that `-help` shows.

### Move from the chart `kur8io-ui`

Up to v0.11.0 the UI was a project of its own, with its own chart and image. To move:

1. Put your old values under `ui` in the values of Kuratio's chart:

   | Old | New |
   | --- | --- |
   | `auth`, `ingress`, `service`, `resources`, `replicaCount`, `nodeSelector`, `tolerations`, `affinity`, `podAnnotations`, `podLabels` | the same name under `ui` |
   | `config.logLevel` | `ui.logLevel` |
   | `image`, `imagePullSecrets` | gone: those of Kuratio are used |
   | `serviceAccount`, `rbac`, `podSecurityContext`, `securityContext`, `nameOverride`, `fullnameOverride` | gone |

2. If the UI was in another namespace, make the Secret of `existingSecret` in Kuratio's
   namespace too, and the TLS Secret of the Ingress.
3. Uninstall the old chart, then upgrade Kuratio. Not the other way round: both have a
   ClusterRole `kur8io-ui`, and Helm does not take over that of another release. With Argo CD,
   remove the old Application first.

### Login

Without login, anyone who reaches the Service can read incidents and their
evidence. Set `ui.auth.oidc.enabled=true` with `issuerURL`, `clientID`,
`redirectURL` (`https://<host>/auth/callback`) and an `existingSecret` with
the keys `client-secret` and `session-key` (32 or more random bytes).
`allowedGroups` and `allowedEmails` limit who may sign in.

### Approve from the UI

Set `ui.auth.oidc.approvals=true` as well, and a remediation that waits for a human
gets Approve and Reject buttons. The UI has no right of its own to do this. It
sends the user's ID token to the Kubernetes API server, as Headlamp does, so
Kubernetes knows who it is and its RBAC decides. This needs:

- The API server trusts the OIDC issuer, with the UI's client ID as an audience.
  It is best to give the UI a client of its own; with an
  `AuthenticationConfiguration`, add its ID to `jwt[].issuer.audiences` and set
  `audienceMatchPolicy: MatchAny`.
- The ID token has the claims that the API server reads for user and groups.
  Often that means `scopes: "openid profile email groups"`.
- The user may patch remediations:

  ```yaml
  apiVersion: rbac.authorization.k8s.io/v1
  kind: ClusterRole
  metadata:
    name: kuratio-approver
  rules:
    - apiGroups: ["kur8io.nlforge.se"]
      resources: ["remediations"]
      verbs: ["patch"]
  ```

  RBAC cannot limit this to `spec.approval`, but Kuratio's CRD refuses changes to
  the other spec fields.

The token is kept encrypted in cookies that scripts cannot read, until it
expires. After that, reading still works. For an approval the UI gets a new token
without asking, if the user is still signed in at the provider (`prompt=none`). If not,
and before an edit, it asks the user to sign in again.

The user's name is written to the object as the field manager of
`spec.approval`, and the UI shows it. It is a label: somebody who may patch
remediations can write another name with kubectl. The proof is the API server's
audit log.

### Edit from the UI

Set `ui.auth.oidc.editing=true`, and the pages of checks, runbooks and the Policy get an
Edit button. It works with the user's token, so the API server and the ID token need the
same setup as for approvals. The user needs `get` and `update`:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: kuratio-editor
rules:
  - apiGroups: ["kur8io.nlforge.se"]
    resources: ["checks", "runbooks", "policies"]
    verbs: ["get", "update"]
```

Be careful who gets this: the Policy decides what Kuratio may do without asking.

- Before each save, the API server checks the change without saving it (a dry run), and
  the UI shows what would change.
- If somebody else changed the object in the meantime, the UI does not save. It keeps your
  text, and you review it against the new version.
- Kuratio checks the CEL expressions only after the save. Look at the Ready condition.
- Comments in the YAML are not saved.
- Objects from Argo CD can be edited, with a warning. The next sync puts back every
  field that git has. A field that you add, and that git does not have, stays.
- Objects from Helm or Flux cannot be edited here. Creating and deleting objects is not
  possible either.

## Development

The backend is in [`cmd/ui`](../cmd/ui) and [`internal/ui`](../internal/ui), the web app in
[`web`](../web). It needs Node 24.

```sh
make ui-fixture   # a made-up cluster on http://localhost:8080, no kubeconfig needed
make ui-run       # the current kubeconfig context, read-only
make ui-dev       # a made-up cluster, hot reload on http://localhost:5173
make ui-test      # Go tests, svelte-check and vitest
```

Never commit details of a real cluster. The made-up cluster uses made-up names; `make
leakcheck` looks for real ones (list in `~/.config/kur8io-ui/leak-denylist`).
