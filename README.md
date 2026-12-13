# Go Observability Engine

This Go observability engine builds a one-minute incident report for each customer project. After verifying that the caller can access the project, the Go API reads from two sources in parallel. **ClickHouse** provides examples of failed requests and tells the API how recently logs arrived. **VictoriaMetrics** provides HTTP request counts and the results of Vector's PostgreSQL checks. If either source is unavailable, the report shows which information is missing.

Alpha and Beta simulate two customers of the same platform as a service (PaaS). Each runs a URL shortener with its own PostgreSQL database.

- `make up` starts both apps, the customer dashboards and Grafana. Create a short link and open it to generate a real redirect.
- `make traffic` sends requests to both apps. For one minute, every fifth Alpha request returns HTTP 503 before the database lookup. Beta keeps serving redirects. Compare their reports to see how an application error can occur while the database probe still passes.

## How the engine works

- **Vector** ships access logs. It labels each event by project, sends logs to ClickHouse in batches and independently checks whether it can query each PostgreSQL database.
- **ClickHouse** stores the access logs. Engineers can inspect the request ID, HTTP status and reason for each recorded failure.
- **VictoriaMetrics** is a time-series database. Every five seconds it samples HTTP request counters and the results of Vector's database checks. The API uses changes in the counters to calculate the error rate.

**Customers** use a live dashboard to spot errors and reopen affected minutes from the past 24 hours. The same Go API serves JSON reports for scripts and integrations. **Infrastructure engineers** use Grafana to compare error rates, log delivery, database probes and API latency across both projects.

## Start locally

You need Bash, Make and Docker with Compose v2 or newer. On Windows, start Docker Desktop and enable WSL integration for Ubuntu. Docker builds the Go programs. No cloud account is required.

Start the stack from the repository root in Linux or WSL 2.

```bash
make up
```

All nine services start together. An interactive terminal shows links and local passwords. Use `make links` to see the URLs again or `make credentials` to show passwords privately. If others can see your terminal, `SHOW_PASSWORDS=0 make up` hides passwords for that command. The logins stay the same.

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
2. Watch Alpha. The dashboard updates every five seconds and shows the last 60 seconds with a ten-second delay. Errors start 30 seconds into the run and stop at 90 seconds. Expand a 503 to pause and inspect `test_fault`. The database probe should still pass.
3. After recovery, the live error rate falls as failed requests leave the window. Open **Minutes with 5xx errors** to revisit a completed minute from the past 24 hours. **Pin this minute** freezes a live window for investigation.
4. Use the printed replay links to compare the exact fault window across both projects. A run can span two clock minutes. The Grafana link covers the full run. This demo displays errors without sending notifications.

Use `make status` to check containers and `make down` to stop everything while keeping the data. Keep the demo on a trusted machine. The browser ports bind to loopback.

![Alpha dashboard showing 111 server errors in 600 responses, clickable minutes with 5xx errors and a passing PostgreSQL probe](docs/incident.png)

This view replays a recorded Alpha incident. The client received 120 failures out of 600 requests. The five-second samples captured 111 in the selected minute, and PostgreSQL remained reachable. The verifier found all 3,000 access events across both projects. [Why the counts differ](docs/results.md#why-two-correct-answers-can-differ).

## How the data flows

```mermaid
flowchart LR
    T[Browser or Go traffic generator] --> S[Go URL shorteners]
    S -->|look up links| P[(PostgreSQL per project)]
    S -->|access logs| V[Vector]
    V -->|probe| P
    V -->|batch events| C[(ClickHouse)]
    S -->|redirect counters| M[(VictoriaMetrics)]
    V -->|probe results| M
    C -->|recent errors| A[Go incident API]
    M -->|rates and checks| A
    A --> D[Customer dashboard and JSON]
    M --> G[Grafana]
```

[Architecture](docs/architecture.md) · [Design decisions](docs/decisions.md) · [Results](docs/results.md) · [Operator runbook](docs/runbook.md) · [Contributing and tests](CONTRIBUTING.md)

## Google Cloud deployment proposal

The [Terraform module](zarf/gcp/) defines a single-VM replacement test. The proposed production design uses managed services across multiple zones in one region. It still needs deployment and load testing.

| Workload | Proposed deployment |
| --- | --- |
| Customer API and demo apps | Separate [Cloud Run services](https://docs.cloud.google.com/run/docs/overview/what-is-cloud-run) behind an HTTPS load balancer. Use platform sign-in, server-side project membership and workload identities. Disable fault injection outside staging. |
| Link data | [Cloud SQL for PostgreSQL with regional HA](https://docs.cloud.google.com/sql/docs/postgres/high-availability). Limit database connections across all app replicas and test failover. |
| Access logs | Vector → [Pub/Sub](https://docs.cloud.google.com/pubsub/docs/subscription-overview) → Cloud Run worker pool → [ClickHouse Cloud on GCP](https://clickhouse.com/docs/cloud/reference/supported-regions). Batch inserts, acknowledge after writes and deduplicate retries by project and event ID. |
| Customer metrics | Collect counters [per instance](https://docs.cloud.google.com/run/docs/monitoring-managed-prometheus-sidecar) and probe databases independently. Test a Managed Service for Prometheus reader against the existing VictoriaMetrics coverage and freshness checks. |
| Internal operations | Cloud Logging, Cloud Monitoring and external uptime checks. Alert on slow queries, stale data, dropped events and growing backlogs. |

Use [health checks](https://docs.cloud.google.com/run/docs/configuring/healthchecks) to replace stuck instances. Before switching, test the [Cloud Run instance lifecycle](https://docs.cloud.google.com/run/docs/container-contract) under load. A terminating instance can lose queued logs before publication. Verify event IDs, tenant isolation, report freshness and recovery time during failures. A regional deployment still needs a separate disaster recovery plan.
