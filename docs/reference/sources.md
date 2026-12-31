<!-- Made by `make reference` from pkg/catalog. Do not edit. -->

# Check sources and expression variables

What a `KuratioCheck` can look at. How to write one is in [Write your own checks and runbooks](../write-rules.md).

| Source | Runs in | What it does |
| --- | --- | --- |
| [`Kubernetes`](#kubernetes) | Controller | Reads API objects of one kind, Events too |
| [`Node`](#node) | Agent | Runs one of the node probes, on every node or on those you select |
| [`Endpoints`](#endpoints) | Controller | Asks each ready pod of a Service directly, past the Service's address and kube-proxy |
| [`Admission`](#admission) | Controller | Creates small objects as a dry run in Kuratio's own namespace, to find webhooks that cannot be called and so block creates |
| [`NetworkPolicy`](#networkpolicy) | Controller | Reads the NetworkPolicies and works out whether they block traffic that the cluster needs |
| [`Webhooks`](#webhooks) | Controller | Connects to the Service of every admission webhook and conversion webhook, and checks the certificate |
| [`Plugin`](#plugin) | Agent or Controller | Asks a plugin |
| [Variables](#variables) | | What each expression can read |

## Kubernetes

Reads API objects of one kind, Events too. Most checks need nothing else.

The incident is about: the object. With aggregate one object that you name, with involvedObject the one the Event is about.

Parameters, under `spec.source.kubernetes`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `apiVersion` | string | **required** | of the objects, such as v1 or apps/v1 |
| `kind` | string | **required** | of the objects |
| `namespace` | string | - | only this namespace; without it all of them |
| `infraNamespaces` | bool | - | only the infrastructure namespaces: kube-system, Kuratio's own and the Policy's infraNamespaces |
| `labelSelector` | label selector | - | only objects with these labels |
| `fieldSelector` | string | - | only objects with these fields, such as status.phase=Pending; only fields that the API server supports for the kind |
| `optional` | bool | - | the kind belongs to an add-on: without it the check passes instead of being invalid |
| `nodeName` | expression | - | names the node the incident belongs to, for runbooks that act on a node; a Node and a Pod need none |
| `related` | list of maps | - | up to 4 other kinds to compare with, each with name, apiVersion, kind, and as you need namespace, infraNamespaces and labelSelector; expressions see them as related.\<name> |
| `aggregate` | map | - | judge all objects together, as objects, and make one incident about the object named here with apiVersion, kind, name and namespace; where, an expression on object, picks which objects count |
| `involvedObject` | bool | - | for kind Event: the incident is about the object that the Event is about |
| `getInvolvedObject` | bool | - | with involvedObject: also read that object, as involved; at most 100 of them in one run |

```yaml
source:
  type: Kubernetes
  kubernetes:
    apiVersion: apps/v1
    kind: DaemonSet
    infraNamespaces: true
faultWhen: >-
  has(object.status.numberUnavailable) && object.status.numberUnavailable > 0
```

Built-in rules that use it: [`api-machinery-apiservice-unavailable`](../../charts/kur8io/rules/api-machinery/apiservice.yaml), [`api-machinery-namespace-stuck-terminating`](../../charts/kur8io/rules/api-machinery/namespace.yaml), [`backup-k8up-failing`](../../charts/kur8io/rules/backup/k8up.yaml), [`backup-k8up-missing`](../../charts/kur8io/rules/backup/k8up.yaml), [`backup-operator-cannot-start`](../../charts/kur8io/rules/backup/k8up.yaml) and 88 more.

## Node

Runs one of the node probes, on every node or on those you select.

The incident is about: the node, unless the probe names objects on it.

Parameters, under `spec.source.node`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `probe` | string | **required** | one of the node probes |
| `nodeSelector` | label selector | - | only nodes with these labels |
| `timeout` | duration | `5s` | of one run, at most 60s |

The probes and their results are in [Node probes](probes.md).

```yaml
source:
  type: Node
  node:
    probe: KubeletHealthz
faultWhen: "!result.ok"
```

## Endpoints

Asks each ready pod of a Service directly, past the Service's address and kube-proxy. DNS is the only question so far.

The incident is about: the pod.

Parameters, under `spec.source.endpoints`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `namespace` | string | **required** | of the Service |
| `name` | string | **required** | of the Service |
| `port` | string | **required** | name of the port in the EndpointSlices, such as dns |
| `probe` | string | **required** | DNS |
| `dnsNames` | list of strings | - | 1 to 4 full names to look up, each with a dot at the end; required for DNS |
| `timeout` | duration | `2s` | of each question and connection, 100ms to 10s |

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `address` | string | the pod's address, host:port |
| `pod` | string | its name, empty if unknown |
| `node` | string | its node, empty if unknown |
| `reachable` | bool | a TCP connection to the port opened |
| `lookups` | list of maps | one for each of dnsNames: name, answered (any reply came), rcode (such as NOERROR), answers (how many), ok, error |
| `ok` | bool | every name was found |
| `error` | string | the first error |

```yaml
source:
  type: Endpoints
  endpoints:
    namespace: kube-system
    name: kube-dns
    port: dns
    probe: DNS
    dnsNames: [kubernetes.default.svc.cluster.local.]
faultWhen: "!result.ok"
```

Built-in rules that use it: [`dns-coredns-not-answering`](../../charts/kur8io/rules/dns/resolution.yaml), [`dns-upstream-failing`](../../charts/kur8io/rules/dns/resolution.yaml).

## Admission

Creates small objects as a dry run in Kuratio's own namespace, to find webhooks that cannot be called and so block creates. Nothing is stored.

The incident is about: the webhook's Service, or its configuration when it is called by URL.

Parameters, under `spec.source.admission`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `kinds` | list of strings | **required** | what to create: Pod, ConfigMap or both |

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `kind` | string | what was created |
| `webhook` | string | the webhook's name |
| `configuration` | string | its configuration, empty if not found |
| `configurationKind` | string | ValidatingWebhookConfiguration or MutatingWebhookConfiguration |
| `service` | string | namespace/name of its Service, empty when it is called by URL |
| `ok` | bool | always false: only calls that failed are judged |
| `error` | string | the API server's error |

```yaml
source:
  type: Admission
  admission:
    kinds: [Pod]
faultWhen: "!result.ok"
```

Built-in rules that use it: [`api-machinery-webhook-failing-closed`](../../charts/kur8io/rules/api-machinery/webhooks.yaml).

## NetworkPolicy

Reads the NetworkPolicies and works out whether they block traffic that the cluster needs. It sends no packets.

The incident is about: the policy that blocks.

Parameters, under `spec.source.networkPolicy`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `flow` | string | **required** | DNS (infrastructure pods to the DNS server), API (infrastructure pods with a token to the API servers) or DNSServer (every pod into the DNS server) |

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `flow` | string | the flow of the check |
| `policies` | list of strings | all policies that limit these pods |
| `pods` | list of strings | the blocked pods, 10 at most |
| `podCount` | int | how many there are |

```yaml
source:
  type: NetworkPolicy
  networkPolicy:
    flow: DNS
faultWhen: result.podCount > 0
```

Built-in rules that use it: [`networking-policy-blocks-dns`](../../charts/kur8io/rules/networking/network-policy.yaml), [`networking-policy-blocks-api`](../../charts/kur8io/rules/networking/network-policy.yaml), [`networking-policy-blocks-dns-server`](../../charts/kur8io/rules/networking/network-policy.yaml).

## Webhooks

Connects to the Service of every admission webhook and conversion webhook, and checks the certificate. It sends no request.

The incident is about: the Service, or the configuration that names it when it does not exist.

Parameters, under `spec.source.webhooks`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `timeout` | duration | `10s` | of the connection to one Service, 1s to 30s |

Fields of `result`:

| Name | Type | Meaning |
| --- | --- | --- |
| `service` | string | namespace/name |
| `configurations` | list of strings | what names it, as kind/name |
| `webhooks` | list of strings | the names of these webhooks, 10 at most |
| `failClosed` | bool | requests fail when one of them does |
| `stage` | string | what is wrong: service, endpoints, connect, tls or certificate; empty when ok |
| `ok` | bool | it answers with a certificate that fits |
| `error` | string | what went wrong |

```yaml
source:
  type: Webhooks
  webhooks: {}
faultWhen: "!result.ok && result.failClosed"
```

Built-in rules that use it: [`api-machinery-webhook-broken`](../../charts/kur8io/rules/api-machinery/webhooks.yaml).

## Plugin

Asks a plugin. The Policy must list the plugin in spec.plugins.

The incident is about: what the probe names. Without that the node, or with scope Cluster the plugin.

Parameters, under `spec.source.plugin`:

| Name | Type | Default | Meaning |
| --- | --- | --- | --- |
| `plugin` | string | **required** | the plugin's name |
| `probe` | string | **required** | one of its probes |
| `scope` | string | `Node` | Node (the agent on each node asks) or Cluster (the controller asks); it must be the scope that the plugin runs with |
| `params` | map | - | the probe's own parameters, all text |
| `nodeSelector` | label selector | - | only nodes with these labels; for scope Node |
| `timeout` | duration | `10s` | of one call, at most 60s |

The probes and their results are in [Plugins](plugins.md).

```yaml
source:
  type: Plugin
  plugin:
    plugin: cilium
    probe: AgentHealth
faultWhen: "!result.ok"
```

## Variables

**Check faultWhen and evidence, for `Kubernetes`**

| Name | Type | Meaning |
| --- | --- | --- |
| `object` | map | the API object |
| `now` | timestamp | when the check runs |
| `nodeNames` | list of strings | the Nodes that exist |
| `cordonedNodes` | list of strings | the Nodes that are cordoned |
| `infraNamespaces` | list of strings | the infrastructure namespaces |
| `related` | map | a list of objects for each name in the source's related; a kind that the cluster does not have is missing, so test with 'name' in related |
| `involved` | map | with getInvolvedObject the object the Event is about, empty when it is gone |
| `variables` | map | the check's own spec.variables, each as variables.\<name> |

**Check faultWhen and evidence, with aggregate, for `Kubernetes`**

| Name | Type | Meaning |
| --- | --- | --- |
| `objects` | list of maps | all objects, or those that aggregate.where is true for |
| `now` | timestamp | when the check runs |
| `variables` | map | the check's own spec.variables, each as variables.\<name> |

**Check faultWhen and evidence, for `Node`, `Plugin`**

| Name | Type | Meaning |
| --- | --- | --- |
| `result` | map | what the source or the probe found |
| `node` | map | the Node object; with a plugin of scope Cluster only metadata.name |
| `maintenanceNodes` | list of strings | the nodes in maintenance |
| `variables` | map | the check's own spec.variables, each as variables.\<name> |

**Check faultWhen and evidence, for `Endpoints`, `Admission`, `NetworkPolicy`, `Webhooks`**

| Name | Type | Meaning |
| --- | --- | --- |
| `result` | map | what the source or the probe found |
| `variables` | map | the check's own spec.variables, each as variables.\<name> |

**Runbook diagnosis.when**

| Name | Type | Meaning |
| --- | --- | --- |
| `incident` | map | the Incident object, with spec and status |
| `evidence` | map | the incident's evidence by name; every value is text |
| `expansion` | map | for a volume claim what ExpandPVC would do: size, cap, withinCap, next, pastCap, past, reason; empty for other targets |

**Runbook step preconditions**

| Name | Type | Meaning |
| --- | --- | --- |
| `incident` | map | the Incident object, with spec and status |
| `target` | map | the incident's target: kind, namespace, name |
| `targetObject` | map | the target as it is now if it is a Pod or a Node, else empty |
| `nodeIncidents` | list of maps | other incidents on the same node whose fault is present: name, checkRef, domain, phase |
