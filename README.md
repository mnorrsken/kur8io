# Kuratio (kur8io)

Kuratio is an offline-first Kubernetes operator that detects and repairs faults
in cluster infrastructure: control plane, etcd, kubelet, container runtime, CNI
and DNS. It works from built-in rules and needs nothing outside the cluster.
Application workloads are out of scope.

> **Status: pre-alpha.** The API (`kur8io.nlforge.se/v1alpha1`) and the
> controller and node agent are in place, with one built-in rule (kubelet not
> answering). Every domain starts in `observe`, so a new install changes
> nothing in the cluster.

## Principles

- **Offline first.** Detection, diagnosis and repair run from shipped rules. An
  LLM is never required.
- **Bounded actions.** Every repair is a typed, pre-written action with
  preconditions and verification. Nothing runs free-form commands.
- **Changes nothing by default.** Every domain starts in `observe` mode and is
  promoted by hand to `suggest` (remediations wait for approval) or `enforce`
  (low-risk runbooks run automatically). `enforce` takes effect only after the
  domain has run 7 days in `suggest` with no failed or rejected remediation
  (`spec.soakPeriod`); `kubectl get policy cluster -o yaml` shows how far each
  domain has come under `status.domains`.
- **Works without the API.** When a node agent has reached no API server for
  5 minutes, it may run a runbook marked `offline: true` on its own node,
  control-plane nodes included: low risk, node-side steps only
  (`RestartSystemdUnit`, `RestartStaticPod`, `FreeMemory`, `RebootNode`), the
  domain in `enforce` in its cached Policy, and the same safety gate
  (cooldown, pause, soak). If
  that does not end the fault, it may run the matching `lastResort` runbook,
  such as a reboot, without approval. It writes what it did to its journal and
  posts an Event on the node when the API is back.
- **A node hung on memory comes back.** The agent frees memory by killing the
  BestEffort or Burstable pod that uses the most (never static pods,
  `kube-system` or Kuratio's own), then reboots the node as a last resort. A
  node too hung for the agent is rebooted by the kernel watchdog the agent
  feeds (chart value `agent.watchdog.enabled`, off by default; needs a
  watchdog driver such as `softdog` on the nodes and makes the agent
  privileged).
- **The control plane restarts one instance at a time.** On kubeadm, an API
  server that stays not ready, or a scheduler or controller-manager with no
  active leader (its Lease not renewed), is restarted through the container
  runtime, as after a crash, only while the other control-plane nodes keep
  quorum. A single control plane waits for approval.

## API

All kinds are cluster-scoped.

| Kind | Purpose |
| --- | --- |
| `Check` | What to observe, from which source, and how often |
| `Runbook` | Maps a diagnosis to ordered, typed actions with risk level, verification and cooldown |
| `Incident` | One detected fault: evidence, diagnosis, state history |
| `Remediation` | One run of a runbook; waits for approval when the policy or risk requires it |
| `Policy` | The singleton `cluster`: mode per domain, rate limits, maintenance windows, exclusions |

Examples are in [`config/samples`](config/samples).

## Helm chart

```sh
helm install kur8io oci://ghcr.io/mnorrsken/charts/kur8io --version <version> \
  --namespace kur8io-system --create-namespace
```

No Secret and no required values. The controller and the node agent run on the
host network and the agent mounts host paths, so the namespace needs the label
`pod-security.kubernetes.io/enforce=privileged`. The image is
`ghcr.io/mnorrsken/kur8io` (linux/amd64, linux/arm64). CRDs are installed from
the chart's `crds/` folder on first install only; Helm does not upgrade them, so
apply `charts/kur8io/crds/` by hand after an upgrade that changes them.

## Development

```sh
make test     # envtest: unit and API validation tests
make verify   # test, lint, govulncheck, chart lint, build
make run      # run the manager against the current kube context
```

Requires Go, Helm and Docker. Generated files (`config/crd/bases`,
`config/rbac/role.yaml`, and their copies in the chart via `make helm-sync`) are
never edited by hand.

## License

Apache-2.0. See [LICENSE](LICENSE).
