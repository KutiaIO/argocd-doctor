# Changelog

Versions follow [Semantic Versioning](https://semver.org/). Before 1.0, a minor version can change commands, options and thresholds.

## Unreleased

### Changed

- When `argoproj.io/Application` is noisy and rule 4 finds repeated syncs, rule 1 says that the syncs can be the cause and to fix them first. Its YAML also has the rule for Applications that Argo CD v3 uses by default.
- The report has a warning when the Argo CD version is outside the range that the tool was checked against, v2.12 to v3.6.
- The terminal report shows the suggested YAML as a code block with colors. It starts at the first column, so it can be copied as it is. Files, pipes and `NO_COLOR` get the same text without colors.

### Fixed

- Rule 1 on Argo CD before v2.14: the YAML now turns on `resource.ignoreResourceUpdatesEnabled`. It is off by default there, and without it the suggested rules had no effect.
- Rule 1 on Argo CD before v2.13 no longer suggests an annotation that does not exist in that version.
- Rule 4 on Argo CD before v2.13 names the resources that self-heal corrects, and `--inspect` watches them. Both depended on a counter that those versions do not have.
- Rule 4 with `--inspect` names the fields that differ when no other program wrote them, and no longer asks to run `--inspect` again.
- Rule 4 with `--inspect` tells a CPU or memory amount that really changed from one that the cluster only writes in another form, such as 1 for 1000m.
- Rule 4 with `--inspect` no longer fails on a resource that has not changed for a long time.
- Rule 1 with `--inspect` no longer says that the state Argo CD keeps in an Application is part of an applied manifest.
- User names, passwords and tokens inside HTTP repository addresses are removed from the reports.
- Colors work in older Windows consoles, which could print the color codes as text.

## v0.3.1 - 2026-12-23

### Changed

- The Go module path is now `github.com/KutiaIO/argocd-doctor`.
- Added install steps for the executables, a [website](https://kutiaio.github.io/argocd-doctor/), this changelog, and the contributing and security guides.

### Fixed

- The terminal report ends with "1 finding" instead of "1 findings" when there is only one.

## v0.3.0 - 2026-12-23

### Added

- Rule 7, slow Git: finds repositories that take too long to fetch, and tells a slow server from a repository with too much data.
- Rule 8, reconciliation too frequent: finds a periodic refresh that is too short for the number of Applications, and suggests an interval.
- Rule 9, oversized Application: finds Applications that are slow to compare because of their number of resources.

### Changed

- Rule 6 no longer suggests more repo-servers when the wait is for Git.

### Fixed

- `compare` no longer reports a finding as resolved when the second scan had no data about its subject.

## v0.2.0 - 2026-12-23

### Added

- `scan --inspect`: names the fields that keep changing (rule 1), and the disputed field and the program that writes it (rule 4). It first came out in v0.2.0-beta.1.
- `scan --output json`, a versioned report for other programs.
- `scan --fail-on`, which sets the exit code for CI.
- `compare`, which shows what changed between two JSON reports.
- Rule 6, capacity and high availability: finds which component limits Argo CD, and which change would help.

## v0.1.0 - 2026-12-22

First version.

- `scan`, a read-only diagnosis with a report in the terminal and in Markdown.
- Rules 1 to 5: noisy resource, monorepo without path filter, outlier Application, self-heal conflict and unbalanced shards.
- Metrics from the Argo CD pods or from Prometheus, and controller logs in text or JSON.
- `--anonymize`, to share a report without real names.
- `mcp`, a local MCP server for AI clients.
