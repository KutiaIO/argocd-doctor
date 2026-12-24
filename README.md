# argocd-doctor

Find out why an Argo CD installation is slow. `argocd-doctor` measures it, shows the evidence, and suggests a fix with its risk.

Website: https://kutiaio.github.io/argocd-doctor/

- **Read-only.** It only sends `GET` requests to Kubernetes and never applies anything.
- **Never reads Secrets.** The client blocks those requests, and the [minimum permissions](docs/rbac.yaml) do not include them.
- **Local.** No telemetry. It talks to your cluster and, if you ask, to your Prometheus.
- **Works with AI.** The same binary is a local MCP server, and it can print the report as a prompt to paste into any assistant.

This is an early version (v0.2). The thresholds are heuristics, so check each finding before you act on it.

## What it checks

| Rule | Finds | Needs |
|---|---|---|
| 1. Noisy resource | Resource types with a high volume of events | Metrics |
| 2. Monorepo without path filter | Applications that share a repository and lack the `manifest-generate-paths` annotation | Applications |
| 3. Outlier Application | Applications that reconcile far more slowly or more often than the median | Controller logs at `info` |
| 4. Self-heal conflict | Applications synced again and again to the same revision, because something else changes them back | Applications, and controller logs at `info` |
| 5. Unbalanced shards | Application controller shards that do much more work than the others | Metrics |
| 6. Capacity and high availability | Components that are at their limit or that crash, and which change would help | Metrics |
| 7. Slow Git | Repositories where fetching code takes too long, and whether the repository or the Git server is the likely cause | Metrics |
| 8. Reconciliation too frequent | A periodic refresh that is too short for the number of Applications, with a suggested interval | Controller logs at `info` |
| 9. Oversized Application | Applications with so many resources that comparing them is slow | Applications, and controller logs at `info` |

A rule that lacks data is reported as `SKIPPED`, with the reason. It never counts as "no problem found".

### When to scale, and when to use high availability

Rule 6 looks at what limits Argo CD, and suggests a different change for each case:

| What it sees | What it suggests |
|---|---|
| The controller queue is full and there is CPU left | More processors |
| The controller is at its CPU limit | More CPU, and more shards if that pod manages several clusters |
| The repo-server is at its limit | More repo-server replicas, or a higher parallelism limit |
| A component with a single pod crashed in the last 7 days | Fix the cause, then consider the high availability manifests |

The [high availability manifests](https://argo-cd.readthedocs.io/en/stable/operator-manual/high_availability/) are mostly about surviving the loss of a pod or node. They run 2 repo-servers, which can also help with speed, but still a single application controller. The report always says which components run with a single pod. It cannot know what an outage costs you.

### Slow Git or slow repo-server

Both make Argo CD wait for manifests, but they need different fixes. More repo-server replicas do not make a slow Git server faster.

| What rule 7 sees | What it suggests |
|---|---|
| Fetches are slow, but listing branches is fast | Fetch less data. From v3.3, Argo CD can clone without the history |
| Most repositories on the same server are slow to answer | Check the Git server and the network |
| The limit of concurrent `ls-remote` requests is set | Raise it |
| The repo-server is at its CPU limit | Fix that first, with rule 6 |

When Git is slow, rule 6 says so too, instead of suggesting more replicas.

## Install

The tool is a single executable, with nothing else to install. Download the one for your system from the [latest release](https://github.com/KutiaIO/argocd-doctor/releases/latest):

| System | File |
|---|---|
| Linux, x86-64 | `argocd-doctor-linux-amd64` |
| macOS, Apple silicon | `argocd-doctor-darwin-arm64` |
| macOS, Intel | `argocd-doctor-darwin-amd64` |
| Windows, x86-64 | `argocd-doctor-windows-amd64.exe` |

On Linux or macOS, change the file name to the one for your system:

```sh
curl -fL -o argocd-doctor https://github.com/KutiaIO/argocd-doctor/releases/latest/download/argocd-doctor-linux-amd64
chmod +x argocd-doctor
./argocd-doctor --version
```

On Windows, in PowerShell:

```powershell
Invoke-WebRequest -OutFile argocd-doctor.exe https://github.com/KutiaIO/argocd-doctor/releases/latest/download/argocd-doctor-windows-amd64.exe
.\argocd-doctor.exe --version
```

The examples below assume that the executable is in a folder of your `PATH`. To check a download, compare its SHA-256 with `checksums.txt` in the same release.

The executables are not signed. If macOS blocks a file that you downloaded with a browser, run `xattr -d com.apple.quarantine argocd-doctor`.

It uses your kubeconfig, like `kubectl`. If your user has few permissions, [`docs/rbac.yaml`](docs/rbac.yaml) has the minimum that a scan needs.

### Build from source

With Go 1.27 or later, from a copy of this repository:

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
| `--inspect` | Also find which fields change and who changes them (see below) |
| `--output json` | Print the report as JSON |
| `--output prompt` | Print the report as a prompt to paste into an AI assistant (see [below](#without-mcp)) |
| `--fail-on high` | Exit with code 2 when a finding is this severe, or more: `low`, `medium` or `high` |
| `--anonymize` | Replace the names of Applications, repositories, clusters, namespaces and paths |
| `--since 6h` | Read more logs, and more Prometheus history (default `1h`) |
| `--sample 30s` | Change the time between the two metric readings (default `1m`) |
| `--prometheus-url URL` | Read metrics from Prometheus instead of the pods |

`argocd-doctor scan --help` lists the others. Without `--fail-on`, a scan exits with code 0 even when it finds problems. Code 1 always means that the scan itself failed.

`--anonymize` keeps resource types, such as `example.com/Widget`, and field names, such as `.spec.replicas`, because the suggested YAML needs them. Keys that people choose, such as annotations, are replaced.

### Find the field and who changes it

```sh
argocd-doctor scan --context prod --inspect
```

After the normal scan, this watches the problem resources for one more minute (change it with `--inspect-duration`):

- **Rule 1** compares versions of the noisy resources. It names the fields that change and the program that writes them, and fills in the YAML. A field that is part of an applied manifest is never suggested.
- **Rule 4** compares each disputed resource with what Argo CD last applied. It names the disputed field and the program that writes it, such as `kube-controller-manager` through the `scale` subresource for an autoscaler. When no other program wrote the difference, it names the field and the likely cause: an admission webhook, a list in Git that repeats a name, or a CPU or memory amount that the cluster stores in another form, such as `1` for `1000m`.

The report has the names of fields and never their values. Secrets are not inspected.

The program name comes from `metadata.managedFields`. Each program chooses its own, and it does not identify a person. For that, use the audit log of the cluster.

`--inspect` needs `get`, `list` and `watch` on the types it looks at, which [`docs/rbac.yaml`](docs/rbac.yaml) does not include. The built-in `view` ClusterRole covers most Kubernetes types, without Secrets:

```sh
kubectl create clusterrolebinding argocd-doctor-inspect --clusterrole=view --serviceaccount=argocd:argocd-doctor
```

Custom types may need a role of their own. A type without permission is reported as not inspected, and the rest of the scan continues.

For the other clusters that Argo CD manages, give a kubeconfig context for each one. The credentials that Argo CD uses are in Secrets, so they are never read:

```sh
argocd-doctor scan --context argocd --inspect \
  --inspect-context https://eu.example.com=prod-eu \
  --inspect-context https://us.example.com=prod-us
```

Before the `=` goes the cluster address, as Argo CD shows it.

### Check if a fix worked

Save a scan before and after the change, then compare them:

```sh
argocd-doctor scan --context prod --output json > before.json
# Apply the fix, and wait for at least the period of --since (1h by default).
argocd-doctor scan --context prod --output json > after.json
argocd-doctor compare before.json after.json
```

It shows how the load changed (lower counts as better), and which findings were resolved, are still there or are new. A change of less than 10% counts as the same. The comparison warns when the two scans are hard to compare, for example because they cover different periods. If a rule did not run in one of the scans, or had no data about a repository or Application, its findings are never reported as resolved.

When a full queue starts to drain, Argo CD does more work at the same time, so the other load numbers can go up. Look at the wait for a reconciliation in that case.

`compare` also has `--output json` and `--markdown`. It refuses anonymized reports, because the same placeholder can mean another name in each scan.

### In CI

```sh
argocd-doctor scan --output json --fail-on high > report.json
```

A skipped rule does not make the scan fail, but a warning goes to stderr. The JSON has a `schemaVersion`, which only changes when a field is renamed, removed or gets another meaning. Each finding has a `rule` and a `subject` that stay the same between scans.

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

It has two tools: `scan`, which returns the same findings as the CLI, and `list_rules`. The AI can ask `scan` to inspect too. The flags choose the installation and the Prometheus address, and the AI cannot change them.

The server runs on your machine, but the findings go to the AI client. If the client uses a cloud model, the names of your Applications, repositories and clusters go to its provider. Add `--anonymize` to `args` if you do not want that.

Some clients stop waiting after a minute. If that happens, add `"--sample", "20s"` to `args`.

### Without MCP

To use any AI assistant, save the result as a prompt and paste it, or attach the file:

```sh
argocd-doctor scan --context prod --inspect --output prompt > prompt.md
```

The prompt has the report, what the scan cannot know, and a request: explain the likely cause, say what to check first, propose the fix as a change in Git, and apply nothing. It helps most with an AI that can read your Git repositories, because the cause is often in a chart or in its values. For a finding with many affected objects, it lists only the first 20.

The tool itself does not call any AI. With a cloud model, what you paste goes to its provider, so read it first. `--anonymize` replaces the names, but then the AI cannot match the findings to your files.

## Supported versions

Metrics, log messages and settings were checked in the source code of Argo CD v2.12.3, v2.14.21, v3.4.19, v3.5.13 and v3.6.7. Scans were tested in kind with v2.14.21 and v3.6.7. JSON and text logs both work. The report has a warning when the version is older than v2.12 or newer than v3.6.

Before v3.5, Argo CD only logs what triggered a refresh at `debug` level. Rules 1 and 3 still work at `info`, but cannot name the cause.

Before v2.14, Argo CD does not ignore resource updates unless `resource.ignoreResourceUpdatesEnabled` is on, so the YAML of rule 1 includes it. Before v2.13, rule 4 needs the controller logs, because the Application status does not count self-heal attempts.

## Limits

- Without `--inspect`, rule 1 knows which type is noisy but not which field changes. The YAML to ignore updates has a path for you to fill in.
- Rule 2 estimates the impact. Argo CD has no metric for manifest generation by Application.
- Without `--inspect`, rule 4 knows which resource is corrected, but not which field differs or why. It blames an autoscaler only when the same Application contains one, and says that this is a likely cause.
- `--inspect` only sees what happens while it watches. With server-side apply there is no record of what Argo CD applied, so rule 4 needs both programs to write during that time.
- When an admission webhook changes a request, Kubernetes records the program that sent the request, not the webhook.
- Rule 5 cannot see clusters that are assigned to a shard by hand, because that is stored in a Secret.
- Rule 6 uses averages, so it can miss short peaks. The CPU of Helm, Kustomize and other child processes is not included. With Prometheus, it needs metrics with a `pod` label.
- Rule 7 needs at least 3 Git requests to a repository. Without Prometheus, it uses the average since the repo-server pods started when the scan sees fewer than 5, so an old problem can still show. It cannot count failures by repository, because Argo CD records them under a local folder name.
- Rule 8 stays silent when the refresh is short but cheap. The interval comes from the logs, so it is the one in use, even if the ConfigMap changed later.
- Rule 9 looks only at Applications with 500 resources or more, and only reports those that take 1 second or more in the steps that depend on that number. Argo CD documents no limit.
- Logs only go back as far as the current log file of each pod. The report shows the period they really cover.

## Contribute

Rules are pluggable, and a new one needs no cluster to test. [CONTRIBUTING.md](CONTRIBUTING.md) explains how to add one. [CHANGELOG.md](CHANGELOG.md) lists what changed in each version, and [SECURITY.md](SECURITY.md) says how to report a vulnerability.

## License

[Apache 2.0](LICENSE)
