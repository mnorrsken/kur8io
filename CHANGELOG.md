# Changelog

## [0.1.1] - 2026-12-14

First published release. v0.1.0 was tagged but its release workflow failed
before publishing anything.

### Added
- **API `kur8io.nlforge.se/v1alpha1`** — the five cluster-scoped kinds `Check`, `Runbook`, `Incident`, `Remediation` and `Policy`, validated by CRD schema and CEL rules (no admission webhooks).
- **Controller** — manager with leader election and one reconciler per kind. The reconcilers do not act yet.
- **Helm chart** — `oci://ghcr.io/mnorrsken/charts/kur8io`, with the CRDs, RBAC and the controller Deployment.
- **Container image** — `ghcr.io/mnorrsken/kur8io` for linux/amd64 and linux/arm64.

## [0.1.0] - 2026-12-14

Tagged but not published: the release workflow failed on govulncheck.
