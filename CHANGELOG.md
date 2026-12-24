# Changelog

Versions follow [Semantic Versioning](https://semver.org/). Before 1.0, a minor version can change commands, options and thresholds.

## v0.2.0 - 2026-12-24

- `scan --output prompt`, which prints the report as a prompt to paste into an AI assistant. It says what the scan cannot know, and asks the AI to look for the cause and to apply nothing.

## v0.1.0 - 2026-12-23

First version.

- `scan`, a read-only diagnosis of an Argo CD installation. It never reads Secrets. Each finding has its evidence, impact, suggested YAML and risk.
- Nine rules: noisy resource, monorepo without path filter, outlier Application, self-heal conflict, unbalanced shards, capacity and high availability, slow Git, reconciliation too frequent, and oversized Application.
- `scan --inspect`, which names the fields that keep changing and the program that writes them.
- `compare`, which shows what changed between two JSON reports.
- Reports in the terminal, in Markdown and in JSON. `--fail-on` sets the exit code for CI.
- `--anonymize`, to share a report without real names.
- Metrics from the Argo CD pods or from Prometheus, and controller logs in text or JSON.
- `mcp`, a local MCP server for AI clients.
- Checked against the source code of Argo CD v2.12 to v3.6. The report has a warning for other versions.
- Executables for Linux, macOS and Windows.
