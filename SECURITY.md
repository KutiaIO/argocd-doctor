# Security

## Supported versions

Only the latest release gets security fixes.

## Report a vulnerability

Do not open a public issue. Use [Report a vulnerability](https://github.com/KutiaIO/argocd-doctor/security/advisories/new) in the Security tab of this repository, which only the maintainers can read. Include the version, the steps to reproduce it and the impact.

These are examples of what counts as a vulnerability:

- The tool sends a request that changes the cluster, or reads a Secret.
- A credential appears in a report, in an error message or in the MCP output.
- `--anonymize` leaves a real name in the report.
- An AI client can make the MCP server reach another cluster or address.

## What the tool can access

- It uses your kubeconfig, so it can do no more than your user can. [`docs/rbac.yaml`](docs/rbac.yaml) has the minimum permissions for a scan. `--inspect` needs more, as the [README](README.md#find-the-field-and-who-changes-it) explains.
- The client blocks every request to the Kubernetes API that is not a `GET`, and every request for Secrets.
- `argocd-cm` can hold credentials. Only the keys that the rules need are kept, and the rest is dropped when the ConfigMap is received.
- There is no telemetry. The MCP server gives its findings to the AI client, which can send them to a cloud model.

A report has the names of your Applications, repositories and clusters. Use `--anonymize` before you share one, and read it first.
