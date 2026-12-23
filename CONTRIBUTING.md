# Contributing

Bug reports, new rules and better thresholds are welcome. For a new rule or a large change, open an issue first, so that we can agree on the scope.

## Scope

The tool answers one question: why is this Argo CD installation slow? It stays a single portable executable, and these promises do not change:

- It is read-only, and never reads Secrets.
- It has no telemetry.

## Report a problem

Open an [issue](https://github.com/KutiaIO/argocd-doctor/issues) with the output of `argocd-doctor --version`, the Argo CD version, the command you ran, and what you expected.

If a finding is wrong, the report helps a lot. Create it with `--anonymize`, and read it before you post it. Issues are public.

For a security problem, follow [SECURITY.md](SECURITY.md) instead.

## Build and test

You need Go 1.27 or later. The tests do not need a cluster.

```sh
go build -o argocd-doctor ./cmd/argocd-doctor
go vet ./...
go test ./...
```

## Add or change a rule

1. Check each metric, log field and setting in the documentation or source code of Argo CD, in the latest 2.x and 3.x versions. Say in the pull request where you found it.
2. Implement the `Rule` interface of [`internal/rules/rules.go`](internal/rules/rules.go) in a new file, and add it to `All`. A rule only reads the snapshot.
3. If the data is missing, return `skipped` with the reason. Missing data never means "no problem".
4. Give every finding its evidence with numbers, the impact, the fix and the risk of applying it.
5. If the rule reads a new ConfigMap key, add it to `allowedKey` in [`internal/collect/config.go`](internal/collect/config.go). Other keys are dropped, because `argocd-cm` can hold credentials.
6. Write tests for the problem, for a healthy installation and for missing data. The helpers are in [`internal/rules/rules_test.go`](internal/rules/rules_test.go).
7. If the evidence has a new kind of name, make sure that `--anonymize` replaces it.
8. Update the README, and [`docs/rbac.yaml`](docs/rbac.yaml) if the rule needs another permission.

Test data must not have names, addresses or credentials from a real installation.

## Pull requests

- Keep each pull request to one change, formatted with `gofmt`.
- Write code, commits and documentation in English.
- Add a line under "Unreleased" in [CHANGELOG.md](CHANGELOG.md) when users will notice the change.

Contributions are under the [Apache 2.0](LICENSE) license.

## Release a version

For maintainers. GitHub Actions builds and publishes the release, with [`release.yml`](.github/workflows/release.yml).

1. In a pull request, rename "Unreleased" in [CHANGELOG.md](CHANGELOG.md) to the version and date, such as `## v1.2.3 - 2027-01-31`. That section becomes the release notes. Merge it.
2. Tag the merged commit and push the tag:

   ```sh
   git switch main && git pull
   git tag -a v1.2.3 -m "argocd-doctor v1.2.3"
   git push origin v1.2.3
   ```

If a test fails or the changelog has no section for the tag, nothing is published. A tag with a suffix, such as `v1.2.3-beta.1`, becomes a pre-release and needs its own section too.
