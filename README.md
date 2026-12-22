# argocd-doctor

Find out why an Argo CD installation is slow. `argocd-doctor` measures it, shows the evidence, and suggests a fix with its risk.

- **Read-only.** It only sends `GET` requests to Kubernetes and never applies anything.
- **Never reads Secrets.** The client blocks those requests, and the [minimum permissions](docs/rbac.yaml) do not include them.
- **Local.** No telemetry. It talks to your cluster and, if you ask, to your Prometheus.
- **Works with AI clients.** The same binary is a local MCP server.

This is an early version (v0.1). The thresholds are heuristics, so check each finding before you act on it.

## What it checks

| Rule | Finds | Needs |
|---|---|---|
| 1. Noisy resource | Resource types with a high volume of events | Metrics |
| 2. Monorepo without path filter | Applications that share a repository and lack the `manifest-generate-paths` annotation | Applications |
| 3. Outlier Application | Applications that reconcile far more slowly or more often than the median | Controller logs at `info` |
| 4. Self-heal conflict | Applications synced again and again to the same revision, because something else changes them back | Applications, and controller logs at `info` |
| 5. Unbalanced shards | Application controller shards that do much more work than the others | Metrics |

A rule that lacks data is reported as `SKIPPED`, with the reason. It never counts as "no problem found".

## Install

Build it with Go 1.27 or later, from a copy of this repository:

```sh
go build -o argocd-doctor ./cmd/argocd-doctor
```

## Scan

```sh
argocd-doctor scan --context prod
```

This scans one installation, in the `argocd` namespace (change it with `-n`). It takes a little over a minute, because it reads the metrics twice to calculate rates.

| Option | Use |
|---|---|
| `--markdown report.md` | Also write the full report to a file |
| `--anonymize` | Replace the names of Applications, repositories, clusters, namespaces and paths |
| `--since 6h` | Read more logs, and more Prometheus history (default `1h`) |
| `--sample 30s` | Change the time between the two metric readings (default `1m`) |
| `--prometheus-url URL` | Read metrics from Prometheus instead of the pods |

`argocd-doctor scan --help` lists the others. A scan exits with code 0 even when it finds problems.

`--anonymize` keeps resource types, such as `example.com/Widget`, because the suggested YAML needs them.

### Metrics from Prometheus

```sh
argocd-doctor scan --prometheus-url http://localhost:9090 \
  --prometheus-selector 'cluster="prod"' --since 6h
```

If the metrics of several Argo CD installations are in the same Prometheus, use `--prometheus-selector` to choose one. The scan stops instead of mixing them. Use `--prometheus-token-file` if Prometheus needs a bearer token.

### Sharding

All application controller pods are read, and their numbers are added up. If one does not answer, the report says so.

## Use it from an AI client

`argocd-doctor mcp` is an MCP server over stdin and stdout. Most clients take a configuration like this:

```json
{
  "mcpServers": {
    "argocd-doctor": {
      "command": "/path/to/argocd-doctor",
      "args": ["mcp", "--context", "prod"]
    }
  }
}
```

It has two tools: `scan`, which returns the same findings as the CLI, and `list_rules`. The flags choose the installation and the Prometheus address, and the AI cannot change them.

The server runs on your machine, but the findings go to the AI client. If the client uses a cloud model, the names of your Applications, repositories and clusters go to its provider. Add `--anonymize` to `args` if you do not want that.

Some clients stop waiting after a minute. If that happens, add `"--sample", "20s"` to `args`.

## Supported versions

Metrics, log messages and settings were checked in the source code of Argo CD v2.14.21, v3.4.19, v3.5.13 and v3.6.7. Scans were tested in kind with v2.14.21 and v3.6.7. JSON and text logs both work.

Before v3.5, Argo CD only logs what triggered a refresh at `debug` level. Rules 1 and 3 still work at `info`, but cannot name the cause.

## Limits

- Rule 1 knows which type is noisy, not which field changes. The YAML to ignore updates has a path for you to fill in.
- Rule 2 estimates the impact. Argo CD has no metric for manifest generation by Application.
- Rule 4 knows which resource is corrected, not which field or who changes it. It blames an autoscaler only when the same Application contains one, and says that this is a likely cause.
- Rule 5 cannot see clusters that are assigned to a shard by hand, because that is stored in a Secret.
- Logs only go back as far as the current log file of each pod. The report shows the period they really cover.

## Add a rule

Implement the `Rule` interface of [`internal/rules/rules.go`](internal/rules/rules.go) in a new file and add it to `All`. A rule receives a snapshot and returns findings, so tests need no cluster. Every rule needs tests, including one where there is no problem.

```sh
go test ./...
```

## License

[Apache 2.0](LICENSE)
