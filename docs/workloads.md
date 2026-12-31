# Kuratio Workloads

Kuratio Workloads finds and repairs faults in the teams' own applications, on OpenShift or any
other Kubernetes. It is one of the two applications in this repository. The other one,
[Kuratio](../README.md), looks after the cluster itself. Each has a chart of its own, and they
share the image and the version number. One works without the other, and neither touches the
objects of the other.

- Everything is in the namespace where it happens: `KuratioAppPolicy`, `KuratioAppIncident` and
  `KuratioAppRemediation` (API group `workloads.kur8io.nlforge.se`). This page says Policy, incident and
  remediation for short. The rules are `KuratioAppCheck` and `KuratioAppRunbook`.
- The kinds have short names for the command line: `wlpolicy`, `wlincident`, `wlremediation`, `wlcheck`
  and `wlrunbook`.
- Kubernetes RBAC decides who sees and repairs what. The usual roles `view`, `edit` and `admin`
  in a namespace are enough.
- It runs as one Deployment. No node agent, no plugins, no host network, no special rights on
  OpenShift.

A new install looks at nothing: a namespace joins when it gets a Policy.

The commands below use `oc`. `kubectl` takes the same ones.

## Install

```sh
helm install kur8io-workloads oci://ghcr.io/mnorrsken/charts/kur8io-workloads --version <version> \
  --namespace kur8io-workloads --create-namespace --set platform.mode=suggest
```

Give it a namespace of its own: everybody who is signed in may read the shared rules there. Helm
installs the CRDs only the first time, so apply them by hand before an upgrade:

```sh
helm pull oci://ghcr.io/mnorrsken/charts/kur8io-workloads --version <version> --untar
oc apply --server-side --force-conflicts -f kur8io-workloads/crds/
helm upgrade kur8io-workloads oci://ghcr.io/mnorrsken/charts/kur8io-workloads --version <version> \
  --namespace kur8io-workloads --reset-then-reuse-values
```

The values have the same names as in the chart `kur8io`, wherever both have the same thing: image,
resources, metrics, the UI and its OIDC login. What only this chart has is `platform`,
`extraReadRules`, `ui.route` and `ui.auth.openshift`.

`platform` in [`values.yaml`](../charts/kur8io-workloads/values.yaml) makes the Policy named
`platform`. It is the most that any namespace may, so the lower mode of the two counts:

| Value | Default | Meaning |
| --- | --- | --- |
| `platform.mode` | `observe` | `observe` records only, `suggest` proposes repairs that wait for approval, `enforce` also runs low-risk repairs alone where the team wants that |
| `platform.paused` | `false` | Stops the repairs in all namespaces |
| `platform.maxActionsPerHour` | `30` | Repairs per hour, all namespaces together |
| `platform.maintenanceWindows` | none | Times without repairs, everywhere |
| `platform.notification` | none | Alertmanager or webhook for incidents that need a human. The notice has the label `namespace`, to route it to the team |

## Join a namespace

An `admin` of the namespace makes the Policy, always with the name `default`:

```yaml
apiVersion: workloads.kur8io.nlforge.se/v1alpha1
kind: KuratioAppPolicy
metadata:
  name: default
  namespace: shop
spec:
  defaultMode: suggest
```

Kuratio reads the workloads there from now on. It still cannot repair. For that, the same admin
gives it the right to delete pods in this namespace:

```sh
oc create rolebinding kur8io-repair -n shop --clusterrole=kur8io-workloads-repair \
  --serviceaccount=kur8io-workloads:kur8io-workloads
```

The condition `CanRepair` on the Policy says if that works. To leave, delete the Policy: the
incidents and remediations go with it. Delete the RoleBinding too.

`default`, `openshift`, everything that starts with `openshift-` or `kube-`, and Kuratio's own
namespace can never join.

`enforce` starts after 7 days in `suggest` without a failed or rejected repair (`soakPeriod`).
The other fields are limits, windows, `paused` and `incidentRetention`: see
`oc explain kuratioapppolicies.workloads.kur8io.nlforge.se.spec`.

## Who may do what

| Role in the namespace | May |
| --- | --- |
| `view` | See incidents, remediations and the Policy |
| `edit` | Also approve and reject repairs |
| `admin` | Also make and change the Policy, and delete remediations |

Nobody but Kuratio can make incidents or remediations. Kuratio itself may read pods, Deployments,
Jobs, Events, budgets, what the pods use of CPU and memory, and the like in all namespaces, but no
Secrets, ConfigMaps or logs. The only Secrets it can read are those in its own namespace, for the
notices.

To approve without the UI:

```sh
oc get wlincident,wlremediation -n shop
oc patch wlremediation <name> -n shop --type merge -p '{"spec":{"approval":"Approved"}}'
```

## What it looks for

| Check | Finds | For | Then |
| --- | --- | --- | --- |
| `workload-pod-not-ready` | A pod runs but is not ready, while another pod of the same ReplicaSet is | 10 min | `workload-restart-not-ready-pod` |
| `workload-crash-loop` | A container that keeps ending | 5 min | report |
| `workload-probe-restarts` | A container that Kubernetes killed at least twice because its liveness or startup probe failed, the last time in the last 30 minutes | - | report |
| `workload-restarts-often` | A container that runs 5 minutes or more and then ends, again and again | 1 h | report |
| `workload-image-pull` | An image that cannot be pulled | 5 min | report |
| `workload-pod-unschedulable` | A pod that fits on no node | 10 min | report |
| `workload-pod-stuck-deleting` | A pod that should have been gone 10 minutes ago | - | report |
| `workload-rollout-stuck` | A Deployment whose new version does not get ready in time (`progressDeadlineSeconds`) | - | report |
| `workload-job-failed` | A failed Job, until it is deleted or a later one of the same CronJob works | - | report |
| `workload-quota-blocks-pods` | A quota or limit that refuses new pods | 5 min | report |
| `workload-route-not-admitted` | A Route that the router does not take | 5 min | report |
| `workload-pdb-blocks-drain` | A PodDisruptionBudget that never lets a pod go, such as `minAvailable: 1` with one replica | 10 min | report |
| `workload-pdb-broken` | A budget whose pods Kubernetes cannot count, or a second budget for the same pods | 10 min | report |
| `workload-pdb-no-pods` | A budget that covers no pods, mostly because of a wrong label | 10 min | report |
| `workload-wrong-unit-deployment`, `-statefulset`, `-cronjob` | CPU of 100 cores or more, or memory below 1M | - | report |
| `workload-cpu-unused-deployment`, `-statefulset` | 2 to 99 whole cores asked for, and less than 1% of them used in all pods | 1 h | report |

All are `warning`, except `workload-cpu-unused-*`, which is `info`. *Report* means an `Undiagnosed` incident: Kuratio has no repair, a human has
to look. The exact conditions are in
[`charts/kur8io-workloads/rules`](../charts/kur8io-workloads/rules).

The only repair is to restart one pod of a ReplicaSet (low risk, once in 30 minutes for the same
pod). It changes nothing that Git or another operator manages. One repair runs at a time in a
namespace, and only in the namespace of the incident.

### Containers that restart

A slow start is a common cause, for example Java on a full node: it gets little CPU, needs longer
than the liveness probe allows, is killed and has to begin again. `workload-probe-restarts`
compares how long the container ran with how long its probe waits, and shows:

- If it was probably still starting, the `startupProbe` to add or to make longer. The liveness
  probe waits until the startup probe has worked once.
- If it had started and stopped answering later, that this has to be found out: too little CPU, a
  long garbage collection, a lock.
- How much CPU it asks for. A container that asks for none gets almost nothing on a full node.

`workload-restarts-often` finds what Kubernetes does not show: for a container that ran 10 minutes
there is no `CrashLoopBackOff`. *Often* means twice in two hours, or on average once in 8 hours
since the pod started, and at least 3 times.

`workload-restarts-often` and `workload-crash-loop` say what the last exit usually means:

| Exit | Usually |
| --- | --- |
| `OOMKilled` | More memory used than the limit |
| 143 | Told to stop, mostly because a probe failed |
| 137 | Killed, mostly because a probe failed and it did not stop in time |
| others | The application ended by itself |

A pod can have two incidents: one for what happens, one for why.

### Wrong budgets and resources

A budget that never lets a pod go stops every drain of its node, and with it an upgrade of the
cluster. The incident shows the value to set.

For CPU and memory it shows what is written and what was probably meant:

| Written | Is | Probably meant |
| --- | --- | --- |
| `cpu: 1M` | a million cores | `1m` |
| `memory: 1m` | a thousandth of a byte | `1Mi` |
| `memory: 512` | 512 bytes | `512Mi` |
| `cpu: 10` | ten cores | `10m`, if the container uses almost nothing |

Ten cores can also be right, so there Kuratio compares with what the pods use. That needs the
metrics API, which OpenShift has; elsewhere install metrics-server. An application that is quiet
at night can look the same for that time. If a pod with ten cores fits on no node,
`workload-pod-unschedulable` shows the same hint.

Kuratio never changes a budget, a request or a limit. Correct it where the application is
defined, for example in Git.

## Web UI

Every user signs in and sees the incidents, remediations and Policies of all namespaces that they
may read, in one list. A filter narrows it to some of them. A namespace that you may not read is
not shown, not counted and not named. Approve and Reject work with your own rights.

- **Policies** lists the namespaces that Kuratio watches, with the mode in force, the mode that the
  team asks for, and whether Kuratio can repair there.
- **Catalog** says what the shared checks and runbooks can be built from, and which of them use it.

On OpenShift, with its own login:

```sh
helm upgrade kur8io-workloads oci://ghcr.io/mnorrsken/charts/kur8io-workloads --version <version> \
  --namespace kur8io-workloads --reset-then-reuse-values \
  --set ui.enabled=true --set ui.route.host=kuratio.apps.example.com
```

This makes a Route and an `OAuthClient`, so it needs a cluster admin. The login asks for the
scope `user:full`, because the UI approves as you. The token stays in your browser, encrypted, in
cookies that scripts cannot read. The UI sends it only to the API server.

- With Argo CD, or another tool that only renders the chart, set
  `ui.auth.openshift.existingSecret` and make the `OAuthClient` and the Secret yourself.
  Otherwise each sync makes a new secret.
- Is the certificate of the OAuth route from a CA that the pods do not know? Put it in a
  ConfigMap with the key `ca-bundle.crt`, named in `ui.auth.openshift.caConfigMap`.

Elsewhere, use OIDC and an Ingress. The API server must trust the same issuer and client ID, and
the provider must allow the callback `https://<host>/auth/callback`:

```yaml
ui:
  enabled: true
  route:
    enabled: false
  ingress:
    enabled: true
    hosts:
      - host: kuratio.example.com
        paths:
          - path: /
            pathType: Prefix
    tls:
      - secretName: kuratio-tls
        hosts: [kuratio.example.com]
  auth:
    openshift:
      enabled: false
    oidc:
      enabled: true
      issuerURL: https://idp.example.com
      clientID: kuratio-workloads
      existingSecret: kuratio-login   # keys client-secret and session-key
```

To try it with a made-up cluster, run `make ui`, then `./bin/ui -fixture -workloads`, and open
`/auth/login?user=anna@example.com`; `bo@`, `root@` and `eve@example.com` have other rights.

## Limits

- Teams cannot write their own checks and runbooks yet, and the UI cannot edit the Policy.
- A new pod has a new name. The waiting time and the circuit breaker are per pod, so if every new
  pod hangs too, only the limit per hour stops the restarts (6 in a namespace).
- A Deployment that rolled out fine and later has no ready pod at all, while its pods run, is not
  reported.
- A container that handles the signal to stop can end with another exit code than 143. The hint is
  then wrong, but `workload-probe-restarts` is right: it goes by the kubelet's Event. Events are
  gone after about an hour, so a container that a probe kills less often than that is only found by
  `workload-restarts-often`.
- Wrong CPU and memory values are found in Deployments, StatefulSets and CronJobs, not in
  DaemonSets, single Jobs or pods, OpenShift's DeploymentConfigs, or defaults from a LimitRange.
- `workload-pdb-no-pods` knows an application without pods only if it is a Deployment or a
  StatefulSet. One of another kind, scaled to 0, is reported.
- Somebody who loses access to a namespace can see it in the UI for up to 60 seconds more.
- Signing out of the UI does not end the OpenShift token; it ends when OpenShift says so.
- Every check reads every namespace that joined, each minute. That is fine up to about 200.

Fault tests: `workloads_test.go` in [`test/fault`](../test/fault), `make test-fault-workloads` on
kind and `make test-fault-workloads-okd` on an OKD lab VM.
