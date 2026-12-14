# Go Observability Engine

This Go observability engine helps platform-as-a-service (PaaS) customers investigate HTTP failures. Replay an incident to compare error rates, request logs and PostgreSQL health checks from the same minute.

[Setup](#start-locally) · [Architecture](docs/architecture.md) · [Results](docs/results.md) · [Roadmap](#roadmap)

```bash
make up       # Start services
make traffic  # Simulate 503s
```

![Alpha incident showing an 18.5% sampled error rate, previous error minutes, a passing PostgreSQL probe and individual 503 logs](docs/incident.png)

## Try the incident

Alpha and Beta simulate two PaaS customers. Each runs a stateless Go URL shortener with its own PostgreSQL database. From the repository root on Linux or WSL 2, run `make up` with Docker Compose, Bash and Make. It starts all nine containers and prints the [browser links and logins](#start-locally).

Open [Alpha's dashboard](http://127.0.0.1:18080/projects/alpha/incident?service=shortener) as `alice`, then run `make traffic`. During the fault minute, **120 of 600 Alpha redirects fail** before the database lookup. PostgreSQL remains reachable and Beta keeps serving redirects. Allow about four minutes for the first verified run. [What to look for](#reproduce-an-incident)

**Why does the screenshot show 111 errors when the client saw 120?** VictoriaMetrics samples counters every five seconds. Those samples can cross the edges of the selected minute. In this run, the verifier matched all 3,000 redirect IDs to stored logs. [See the measurement method](docs/results.md#why-two-correct-answers-can-differ).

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

Follow a single failed redirect through the bundled demo.

1. **Go shortener** increments its 5xx counter before queuing the access log. A full queue can drop the log while the counter still advances. These counters cover redirects, including failed lookups.
2. **Vector** assigns the project from the receiving endpoint and ships logs to ClickHouse in batches. It also connects to each PostgreSQL database using a separate probe account.
3. **ClickHouse** stores each access log with its event ID, status and reason. A periodic heartbeat shows when a log last made it through this path.
4. **VictoriaMetrics** scrapes the apps' HTTP counters and Vector's database probe results every five seconds. Counters describe volume and error rates. They carry no request IDs.
5. **Go incident API** checks project membership, then queries VictoriaMetrics for counts and probes and ClickHouse for error examples and the latest heartbeat. If a query fails, both the dashboard and JSON report flag the gap and retain the available evidence.
6. **Grafana** reads VictoriaMetrics directly. Infrastructure engineers compare both projects and watch for queue growth, rejected logs and slow API responses.

### How do we detect missing logs?

The [Go verifier](integration/demo_test.go) matches the client's expected event IDs against physical ClickHouse rows by project and run. It reports missing IDs and duplicate copies independently. `make delivery` also checks the [sender's records](integration/delivery_bench_test.go) for queue rejections.

**[Log delivery benchmark](docs/results.md#redirect-delivery-under-load)** — At 100 redirects/s, Alpha delivered about 40% of its logs with Vector's 500 ms batch timeout. Reducing the timeout to 100 ms delivered **all 6,000 records in each of two trials**. Redirect latency stayed below 1 ms at p95, while ClickHouse handled 3.2 times as many inserts.

## Start locally

Clone the repository or use an existing checkout. Docker builds the Go programs and pulls the public service images. The bundled demo needs no local Go installation, second repository, GitHub login or cloud account. On Windows, enable Docker Desktop's WSL integration for Ubuntu.

```bash
git clone https://github.com/WarriorIcon/go-observability-engine.git
cd go-observability-engine
make up
```

Use Bash, Make and Docker with Compose v2 or newer. The apps start with their databases first. If monitoring fails to start, check `make status` and retry `make up`. The shorteners can keep serving requests while monitoring is offline.

An interactive terminal prints local logins and links. Use `make links` to show the URLs again or `make credentials` to recover passwords privately. For screen sharing, `SHOW_PASSWORDS=0 make up` hides the passwords for that command.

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

Once the stack is up, run `make traffic` and keep the Alpha dashboard open.

1. Allow about 85 seconds for the first complete minute of metrics. The generator then sends 10 requests per second to each shortener for 150 seconds.
2. Watch Alpha. The dashboard updates every five seconds and shows the last 60 seconds with a ten-second delay. From second 30 to second 90, every fifth Alpha redirect returns HTTP 503 before the database lookup. Expand a 503 to pause and inspect `test_fault`. The database probe should still pass.
3. After recovery, the live error rate falls as failed requests leave the window. Open **Minutes with 5xx errors** to revisit a completed minute from the past 24 hours. **Pin this minute** freezes a live window for investigation.
4. Use the printed replay links to compare the exact fault window across both projects. The 60-second fault window can overlap two clock minutes. History refreshes about once a minute and only lists completed minutes. The Grafana link covers the full run. This demo displays errors without sending notifications.

Use `make status` to check containers and `make down` to stop everything while keeping the data. Keep the demo on a trusted machine. The browser ports bind to loopback.

## Choose your own traffic volume

Run one command at a time after `make up`. `REQUESTS` sets the total redirect attempts. `RPS` sets the target requests per second **across both apps combined**.

```bash
make traffic REQUESTS=600                # 600 attempts at 100/s, about 6 seconds
make traffic REQUESTS=100000 RPS=200     # 50,000 per project, about 8 min 20 s
make traffic RPS=100 FAULT_EVERY=0       # 60 seconds without injected errors
```

Custom runs start immediately and alternate Alpha and Beta, starting with Alpha. Every fifth Alpha attempt fails throughout the run unless you set `FAULT_EVERY`. The terminal summarizes the responses. A new dashboard may still be warming up. Use plain `make traffic` for the verified incident and replay links, or `make delivery` for [isolated log delivery tests](docs/results.md#redirect-delivery-under-load).

## Roadmap

- **Next** — Publish the shared shortener to GitHub Container Registry and pin its image by digest so a fresh checkout can run it with `make up`.
- **Reliability** — Test durable buffering and replay against the [log gaps observed during collector restarts](docs/results.md#interrupting-the-collector).
- **Alerting** — Notify customers when error rates stay elevated, even if nobody has the dashboard open.

### Observe a separate application image

The optional [shared-image preview](docs/runbook.md#shared-image-preview) puts a Go proxy in front of each shortener. It compares responses at the edge with requests that reached the app. Docker forwards the logs to Vector, so the app needs no monitoring credentials or test code.

The preview currently needs a separately built `go-url-shortener:local` image. With that image available, run `make test-shared` to verify the incident, interrupt PostgreSQL and restart Vector under traffic. [See the two request paths](docs/architecture.md#shared-image-path) and [the measured results](docs/results.md#shared-shortener-on-docker-desktop).

### Google Cloud proposal

The [Terraform module](zarf/gcp/) defines a single-VM replacement test. The [regional deployment plan](docs/google-cloud.md) starts with the stateless API on Cloud Run and covers Cloud SQL, buffered log delivery, per-instance metrics and rollback criteria. Cloud failover and capacity remain untested.

[Operator runbook](docs/runbook.md) · [Design decisions](docs/decisions.md) · [Contributing](CONTRIBUTING.md)
