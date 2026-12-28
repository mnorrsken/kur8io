# Changelog

All notable changes to this project are documented here. Headings use
`## [X.Y.Z] - YYYY-MM-DD`; the release workflow takes the notes from them.

## [Unreleased]

## [0.11.0] - 2026-12-28

### Added

- A check shows its variables, new in Kuratio v0.20.0: values that `faultWhen` and the
  evidence share. The editor suggests their names after `variables.` and helps in their
  expressions.

### Changed

- Kuratio's own rules and the catalog are those of v0.20.0.

## [0.10.0] - 2026-12-28

### Added

- A remediation shows all incidents it is for. With Kuratio v0.19.0, incidents whose
  runbooks do the same on the same target share one remediation: you approve once. The
  approval lists them, and the page of each incident links to it.

### Changed

- Kuratio's own rules and the catalog are those of v0.19.0.

## [0.9.0] - 2026-12-28

### Added

- What the checks see on each node: a new page "Nodes", and a table on each check that the
  node agents run. The list of checks says on how many nodes a check has a fault or no
  answer. A node without a report for 15 minutes is shown as unknown, not as fine. It needs
  Kuratio v0.18.0; until then the page is empty. If you do not use the chart's
  ClusterRole, allow `get`, `list` and `watch` on `nodecheckreports`.

### Changed

- Times under a minute are shown as "<1m" and no longer count up. They change when
  something new comes from the cluster.
- Kuratio's own rules and the catalog are those of v0.18.0.

## [0.8.1] - 2026-12-27

### Changed

- Kuratio's own rules and the catalog are those of v0.17.0, the first version with incident
  groups.

## [0.8.0] - 2026-12-26

### Added

- Incident groups: incidents whose faults began at about the same time, on a page of their
  own, on the overview while a fault is still there, and linked from each incident. It needs
  a Kuratio newer than v0.16.0; until then the page is empty. If you do not use the chart's
  ClusterRole, allow `get`, `list` and `watch` on `incidentgroups`.
- CEL expressions have syntax colors, on the pages of checks, runbooks and remediations.
- Edit checks, runbooks and the Policy as YAML in the UI. The editor suggests fields, values
  and the variables of expressions, explains the field at the cursor and marks mistakes.
  Kubernetes checks every change first, and you see what would change before it is saved.
  Off by default: set `auth.oidc.editing`, and give users `get` and `update`. Objects from
  Argo CD can be edited, with a warning; those from Helm or Flux cannot.
- The YAML of every object has syntax colors, line numbers, folding and search.

### Changed

- Long expressions in the YAML are shown as text blocks (`|-`), so they are easier to read.
- After the upgrade, sign in again once before you approve a remediation.

## [0.7.2] - 2026-12-26

### Changed

- The checks table shows the last run as "56s", "3m", "2h" or "5d", so its rows and
  columns no longer move when the time changes.
- Times count up every 2 seconds, also when nothing new comes from the cluster.
- Resolved incidents and finished remediations are faded in the tables. Failed
  remediations are not.

## [0.7.1] - 2026-12-25

### Fixed

- Tables fit the page again: a long target wraps and no longer pushes the last columns
  out. In a narrow window the less important columns are hidden; the detail pages have
  them. The plugins on the Policy page use the full width.
- Missing spaces in the lists of checks and runbooks, such as "30sfor 1m".

## [0.7.0] - 2026-12-25

### Added

- Incidents and checks show their severity (critical, warning or info), and you can filter
  on it. Open incidents are sorted by it, the most severe on top, and the overview counts
  the critical ones. It needs Kuratio v0.16.0; with an older one it stays empty.

### Changed

- Kuratio's own rules and the catalog are those of v0.16.0.

## [0.6.1] - 2026-12-25

### Changed

- Less green, so that text is easier to read: only the side menu is green, the content is
  neutral gray and white, and links have the color of the text with a thin underline.

## [0.6.0] - 2026-12-25

### Added

- Approve or reject a remediation that waits for a human, in the UI. The page shows
  risk, target, node, steps and the evidence of the incident, and asks once more
  before it sends the answer. It is done with the Kubernetes rights of the signed-in
  user, never of the UI. Off by default: `auth.oidc.approvals`, see the README for
  what the API server needs.
- A remediation shows who approved or rejected it, or with which program.

### Changed

- Kuratio's own rules and the catalog are those of v0.15.0. A runbook that marks a
  node as out of service on a human's word always waits for approval, also when the
  Policy approves it by itself.
- Other sites cannot show the UI in a frame.

## [0.5.0] - 2026-12-24

### Added

- A catalog of what checks and runbooks can be built from: every source, probe and
  action of Kuratio itself and of its plugins, with parameters, results, limits and an
  example. It shows which rules of the cluster use each of them, and whether a plugin
  runs and the Policy allows its action. Probes and actions of other plugins are
  listed too, without a description.

### Changed

- Kuratio's own rules and the catalog are those of v0.12.0.

## [0.4.0] - 2026-12-24

### Added

- An incident says what keeps its repair from going on, in Kuratio's own words:
  it waits for a human, Kuratio holds it for now (pause, maintenance window,
  cooldown, limit, ...), or it was stopped (open breaker, exclusion, ...). It
  also says when its node is in maintenance.
- The overview lists the remediations that Kuratio holds for now.
- A runbook page says when the Policy is paused and when the runbook's breaker is
  open for a target.

### Changed

- Kuratio's own rules are now those of v0.10.2: its action `FlushStaleConntrack`
  runs on the node agent. The check list shows what a `NetworkPolicy` check looks
  at.

### Fixed

- A Policy that is paused with the annotation `kur8io.nlforge.se/pause` was not
  shown as paused.
- An approved remediation that Kuratio still holds was shown as waiting for
  approval.

## [0.3.1] - 2026-12-23

### Added

- The Policy page shows the infrastructure namespaces (`infraNamespaces`, Kuratio
  v0.7.0).

## [0.3.0] - 2026-12-23

### Changed

- Green colors instead of blue, and a new icon: a white pharmacy cross on a
  green heptagon. Blue is still the color of the info status.
- Kuratio's own rules are now those of v0.7.0. The UI knows that its new actions
  `RemoveUnusedImages`, `VacuumJournal` and `RestartTimeSync` run on the node
  agent, and says so when the agent is turned off.

## [0.2.0] - 2026-12-22

### Added

- What Kuratio does when a runbook matches: records only, goes to a human,
  skipped, waits for approval, or runs on its own, with the reason. Shown on
  the runbook page, in every runbook table, and on a diagnosed incident that
  has no remediation yet. The answer comes from Kuratio's own rules
  (`pkg/decision`, v0.6.0); a cluster with another Kuratio version may decide
  otherwise.
- The overview and the Policy page say when Kuratio runs without the node agent
  (needs Kuratio v0.6.0).
- A runbook page says when a plugin raises the risk the runbook runs at.

### Changed

- Kuratio's Go types are pinned to v0.6.0, and the Kubernetes modules to
  v0.38.0.

### Fixed

- An Undiagnosed incident shows Kuratio's own message in the banner. It said
  that no diagnosis matches also when a runbook fits but needs the node agent,
  which is turned off.
- A domain set to enforce shows as suggest until the Policy's status says that
  its soak period is over, as Kuratio treats it. Before the controller had
  reported the domain, or when it is covered by `defaultMode`, it showed as
  enforce.

## [0.1.1] - 2026-12-22

### Added

- Policy page: the high-risk runbooks that run without approval
  (`spec.autoApprove`), and which plugin actions the Policy does not allow.

### Fixed

- A runbook page no longer says that high risk always waits for a human: it
  follows the Policy's `autoApprove` and the offline last resort.

## [0.1.0] - 2026-12-21

### Added

- Read-only web UI for Kuratio (milestone 1): overview, lists and detail
  pages for incidents, remediations, checks and runbooks, and the cluster
  Policy, with Events, YAML and live updates.
- Fixture mode (`-fixture`) with a made-up cluster.
- Optional OIDC login.
- Helm chart with a read-only ClusterRole.
