# Go Observability Engine

This Go observability engine lets customers search their logs, watch live HTTP error rates and replay an incident. Its API brings failed requests and PostgreSQL health checks into the same one-minute window so customers can see whether their database was reachable when errors spiked. If one query fails, the report identifies the missing evidence and keeps the results that arrived.

[Architecture](docs/architecture.md) · [Measured results](docs/results.md) · [Runbook](docs/runbook.md) · [Design decisions](docs/decisions.md) · [Contributing](CONTRIBUTING.md)

Alpha and Beta simulate two customers of a hosting platform. Each runs a URL shortener with its own PostgreSQL database. Run `make up` to explore both apps, then `make traffic` to see Alpha return HTTP 503 while its database stays reachable and Beta keeps serving redirects.

![Alpha incident with 111 sampled errors in 600 redirect attempts, previous error minutes and a passing PostgreSQL probe](docs/incident.png)

## How the data flows

```mermaid
flowchart TD
    P[(PostgreSQL per project)] -->|Link data| S[Go URL shorteners]
    P -->|Database check results| V[Vector]
    S -->|Access logs| V
    V -->|Batched logs| C[(ClickHouse)]
    V -->|Probe results| M[(VictoriaMetrics)]
    S -->|HTTP counters| M
    C -->|5xx logs and heartbeat| A[Go incident API]
    M -->|Counts and database health| A
    A --> D[Customer dashboard and JSON]
    M --> G[Internal Grafana]
```

Follow one Alpha redirect that returns **HTTP 503**. The arrows show where the data goes.

1. **The Go shortener** increments its 5xx counter, then tries to queue a log with the request ID, status and reason. If the queue is full, the counter still goes up. This demo instruments redirect attempts. Errors from creating a short link are outside these counters.
2. **Vector**, the log shipper, labels logs by project and delivers them to ClickHouse in batches. Separately, it checks whether each PostgreSQL database answers a query.
3. **ClickHouse** stores the individual log records. You can look up which request failed and why. A heartbeat travels the same route to show when a log last got through.
4. **VictoriaMetrics**, the time-series database, reads counters from the apps and database check results from Vector every five seconds. When the 5xx counter rises from 40 to 41, we know one more request failed. The counter carries no request IDs.
5. **The Go API** checks project access, reads the metrics and looks up 5xx examples and the latest heartbeat in ClickHouse. It serves the same minute as a customer dashboard and a JSON report.
6. **Grafana** reads VictoriaMetrics directly. Infrastructure engineers compare both projects and watch for queues filling or logs being rejected.

**How do we know if a log was lost?** After `make traffic`, a separate [Go verifier](integration/demo_test.go) matches the client's expected event IDs against ClickHouse rows for each project and run. It checks for missing IDs and extra copies. `make delivery` also checks the [sender's records](integration/delivery_bench_test.go) to identify queue rejections.

In the run pictured above, the client saw **120** failures. The sampled counters showed **111** within the selected minute. The verifier found all **3,000** expected access logs across the full run. [Why the counts differ](docs/results.md#why-two-correct-answers-can-differ).

## Start locally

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

## Choose your own traffic volume

Run one command at a time after `make up`. `REQUESTS` sets the total redirect attempts. `RPS` sets the target requests per second **across both apps combined**.

```bash
make traffic REQUESTS=600                # 600 attempts at 100/s, about 6 seconds
make traffic REQUESTS=100000 RPS=200     # 50,000 per project, about 8 min 20 s
make traffic RPS=100 FAULT_EVERY=0       # 60 seconds without injected errors
```

Custom runs start immediately and alternate Alpha and Beta, starting with Alpha. Every fifth Alpha attempt fails throughout the run unless you set `FAULT_EVERY`. The terminal summarizes the responses. A new dashboard may still be warming up. Use plain `make traffic` for the verified incident and replay links, or `make delivery` for [isolated log delivery tests](docs/results.md#redirect-delivery-under-load).

## Google Cloud proposal

The [Terraform module](zarf/gcp/) defines a single-VM replacement test. The [regional deployment plan](docs/google-cloud.md) starts with the stateless API on Cloud Run and covers Cloud SQL, buffered log delivery, per-instance metrics and rollback criteria. Cloud failover and capacity remain untested.
