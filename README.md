# Go Observability Engine

This Go observability engine helps customers investigate failed redirects. Its API checks project access, then combines 5xx log entries from **ClickHouse** with HTTP counters and PostgreSQL probe results from **VictoriaMetrics**. **Vector** ships the logs and runs the database probes. If one query fails, the dashboard and JSON report keep the evidence that arrived.

[Architecture](docs/architecture.md) · [Measured results](docs/results.md) · [Runbook](docs/runbook.md) · [Design decisions](docs/decisions.md) · [Contributing](CONTRIBUTING.md)

![Alpha incident with 111 sampled errors in 600 redirect attempts, previous error minutes and a passing PostgreSQL probe](docs/incident.png)

**One incident, three measurements.** The client saw **120** failures in a minute. Five-second counter samples captured **111** in that window. After the full run, the verifier found all **3,000** access logs across both projects by ID. [Why the counts differ](docs/results.md#why-two-correct-answers-can-differ).

## Start locally

Alpha and Beta simulate two customers of a platform as a service. Each runs a URL shortener with its own PostgreSQL database. Both use the same observability engine. Run `make up` to explore both apps, then `make traffic` to cause a one-minute incident in Alpha while Beta keeps working.

You need Bash, Make and Docker with Compose v2 or newer. On Windows, start Docker Desktop and enable WSL integration for Ubuntu. Docker builds the Go programs. No cloud account is required.

Start the stack from the repository root in Linux or WSL 2.

```bash
make up
```

The shorteners start with their databases first. The remaining services bring the stack to nine containers. If monitoring fails to start, the apps stay up. Check `make status` and retry `make up`. An interactive terminal shows links and local passwords. Use `make links` to see the URLs again or `make credentials` to show passwords privately. If others can see your terminal, `SHOW_PASSWORDS=0 make up` hides passwords for that command. The logins stay the same.

| Open in your browser | Login | Try it |
| --- | --- | --- |
| [Alpha shortener · 18084](http://127.0.0.1:18084/) | None | Create a link with the prefilled destination and open it |
| [Beta shortener · 18085](http://127.0.0.1:18085/) | None | Create a link in the other database |
| [Alpha customer dashboard · 18080](http://127.0.0.1:18080/projects/alpha/incident?service=shortener) | `alice` | See redirects and expand a 503 |
| [Beta customer dashboard · 18080](http://127.0.0.1:18080/projects/beta/incident?service=shortener) | `ben` | Compare Beta in a private window |
| [Grafana · internal operations · 13000](http://127.0.0.1:13000/d/engine/engine) | `admin` | Compare error spikes with queue depth, probes and API latency |
| [Alpha JSON](http://127.0.0.1:18080/v1/projects/alpha/incident?service=shortener) · [Beta JSON](http://127.0.0.1:18080/v1/projects/beta/incident?service=shortener) | `alice` · `ben` | Inspect the live reports or use **View JSON** on a dashboard for its exact minute |

Try the prefilled `https://www.google.com/` or another HTTPS domain. Use a URL without credentials, an IP address or an explicit port. The browser follows the local redirect. Use a private window for Beta because browsers remember the first dashboard login.

## Reproduce an incident

```bash
make traffic
```

1. Allow about 85 seconds for the first complete minute of metrics. The generator then sends 10 requests per second to each shortener for 150 seconds.
2. Watch Alpha. The dashboard updates every five seconds and shows the last 60 seconds with a ten-second delay. From second 30 to second 90, every fifth Alpha redirect returns HTTP 503 before the database lookup. Expand a 503 to pause and inspect `test_fault`. The database probe should still pass.
3. After recovery, the live error rate falls as failed requests leave the window. Open **Minutes with 5xx errors** to revisit a completed minute from the past 24 hours. **Pin this minute** freezes a live window for investigation.
4. Use the printed replay links to compare the exact fault window across both projects. A run can span two clock minutes. The Grafana link covers the full run. This demo displays errors without sending notifications.

Use `make status` to check containers and `make down` to stop everything while keeping the data. Keep the demo on a trusted machine. The browser ports bind to loopback.

## How the data flows

```mermaid
flowchart TD
    S[Go URL shorteners] -->|Link lookups| P[(PostgreSQL per project)]
    S -->|Access logs| V[Vector]
    V -->|Probes| P
    V -->|Batched logs| C[(ClickHouse)]
    S -->|HTTP counters| M[(VictoriaMetrics)]
    V -->|Probe results| M
    C -->|5xx examples and heartbeat| A[Go incident API]
    M -->|Counts and probes| A
    A --> D[Customer dashboard and JSON]
    M --> G[Internal Grafana]
```

Customers can revisit completed minutes with sampled errors for 24 hours. Infrastructure engineers use Grafana to compare both projects and investigate delivery delays. A fresh log heartbeat shows that the pipeline is moving. Run `make delivery` to [match individual event IDs](docs/results.md#redirect-delivery-under-load) and see when the sender starts dropping logs under load.

## Google Cloud proposal

The [Terraform module](zarf/gcp/) defines a single-VM replacement test. The [regional deployment plan](docs/google-cloud.md) starts with the stateless API on Cloud Run and covers Cloud SQL, buffered log delivery, per-instance metrics and rollback criteria. Cloud failover and capacity remain untested.
