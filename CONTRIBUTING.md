# Working on Go Observability Engine

Start with [one request](docs/architecture.md). For the browser flow, start at [the shortener form](cmd/shortener/page.html) and [its Go handlers](cmd/shortener/web.go). A change should have an observable outcome, a failure case and a test that distinguishes them.

## Where code belongs

| Change | Owner | Review question |
| --- | --- | --- |
| Startup, configuration, shutdown | `cmd/<program>` | Who cancels each goroutine and waits for it to finish? |
| Shared-image edge and collection | `cmd/edge`, `zarf/compose/shared.yaml`, `zarf/compose/vector/shared.yaml` | Can the client distinguish an edge failure from an application failure? |
| Bundled redirect behavior | `cmd/shortener` and `internal/links` | Does a slow log sink delay the redirect? |
| Producer counters and delivery | `internal/telemetry` | Are losses, retries and unknown outcomes distinguishable? |
| Membership, windows, evidence | `internal/access`, `internal/logsearch`, `internal/incident` | Can the rule be tested without HTTP or a database? |
| Requests, response codes, HTML | `internal/httpapi` and `internal/dashboard` | Do HTML and JSON agree for the same scope and minute? |
| Storage reads | `internal/clickhouse` and `internal/victoriametrics` | Are scope, time range, size and timeout bounded? |
| Cross-service behavior | `integration/` | Which real services need to participate? |
| Images, services, automation, VM | `zarf/docker`, `zarf/compose`, `zarf/scripts`, `zarf/gcp` | Can a fresh checkout run locally without cloud access? |

The [Go server layout](https://go.dev/doc/modules/layout) gives each executable a directory and restricts external imports of implementation packages. The deployment directory follows [Ardan Labs’ project structure](https://github.com/ardanlabs/service/wiki/Project-Structure). Name a package for the capability it provides. Prefer small interfaces defined by consumers once there is real behavior to substitute. Introduce a layer when a change would otherwise duplicate or couple independent policy.

## File introductions

Start each hand-written Go file with one sentence explaining its responsibility. In tests, name the behavior being checked. One file per package carries the [Go package comment](https://go.dev/doc/comment#package) directly above the package declaration. Leave a blank line before the declaration in other files so their introductions stay out of the package documentation.

Give scripts and deployment files the same brief introduction. Preserve the first line of executable scripts and Dockerfile syntax directives. Use a description field for Grafana JSON. Leave generated files and lockfiles to their tools.

## Check the change

For Linux or Ubuntu in WSL 2, install Go 1.25 or later, GCC and libc development headers for the race detector. The Compose suite also needs Docker, Compose v2 or newer, Make and Bash. CI currently uses Go 1.27.5.

1. Put a focused `Test...` in a neighboring `*_test.go`. Prove the old failure and the intended result. For a change to log visibility, include a missing record, a duplicate and another project with the same ID.
2. Run `make unit`. It checks formatting, module integrity, the dependency graph, vet and uncached race tests. The three query-policy packages may depend on each other. The check rejects dependencies from that set into other project packages, HTTP, SQL and the PostgreSQL driver.
3. Run `make test` before submitting. It repeats those checks and verifies the isolated Compose stack. [CI](.github/workflows/ci.yml) runs the same target on pushes and pull requests. A manual run of **Go and Compose** also starts the bundled stack and verifies the complete incident with `make traffic`. For sender and batching changes, run `make delivery` and follow the [runbook](docs/runbook.md). The separate synthetic `make bench` trials bypass the sender. Include host, run ID, competing load and limitations with new measurements.
4. For shared workload changes, run [`make test-shared`](docs/runbook.md#shared-image-preview) with the candidate image available locally. The ordinary CI job has no dependency on that image.
5. Review `git status --short --untracked-files=all`, then `git diff --cached --check` and `git diff --cached` after staging. Keep credentials, raw reports and Terraform state out of commits. Include `go.sum` and the Terraform provider lockfile when dependencies change.

Use short lowercase package names, descriptive filenames and standard Go initialisms such as `ID` and `URL`. Keep cancellation explicit. Distinguish a known zero count from a missing count. Explain changes to contracts in [the decisions](docs/decisions.md).
