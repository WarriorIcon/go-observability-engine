# How a 503 reaches the incident page

The [recorded incident](results.md) shows 111 server errors and a passing PostgreSQL probe. Both observations can be true. Follow request `req-0900` in the [screenshot](incident.png) to see why.

## The request

1. [The generator](../cmd/traffic/drive.go) creates a link in each project. It schedules ten redirects per second per project for 150 seconds. From second 30 up to second 90, `route` sends every fifth Alpha request to `/r/__fault`. Beta continues to use a valid code. The client records each response without following the redirect.
2. [The shortener](../cmd/shortener/http.go) registers `GET /r/{code}` in `routes`. The `redirect` handler calls `resolve`. For a normal code, [Lookup](../internal/links/links.go) queries that project's PostgreSQL with a 750 ms deadline. A hit returns 307 and a Location header. A missing code returns 404.
3. The controlled failure branch returns 503 with reason `test_fault` **before the lookup**. A failed database operation also returns 503, with reason `db_lookup_failed`. The reason tells the operator which path to investigate.
4. The handler writes the status and calls [Sender.Access](../internal/telemetry/events.go). The counter increments before the sender tries to queue a log. A slow collector can cost log entries while the counter keeps advancing.

## What has to be running?

Each [shortener](../zarf/compose/compose.yaml) waits for its own PostgreSQL database. The [launcher](../zarf/scripts/common.sh) checks both shorteners before starting the monitoring services. Vector waits for ClickHouse. If either is offline, redirects can still work, but some logs may never arrive. During planned shutdown the shorteners stop first so their senders can drain while Vector is still available.

## Three observations of one minute

| Question | Data path | What can go wrong |
| --- | --- | --- |
| How many requests failed? | VictoriaMetrics [scrapes](../zarf/compose/victoria/scrape.yml) the shortener counters every five seconds. The [reader](../internal/victoriametrics/reader.go) checks coverage and evaluates increases per series. | Scrapes can straddle the boundaries of a fault. A coverage gap can make a count unusable. |
| Can the collector query PostgreSQL? | [Vector](../zarf/compose/vector/vector.yaml) connects to each database with a separate probe role and exports its result to VictoriaMetrics. | A missing sample makes the answer unknown. A passing probe says nothing about the application's own connection pool. |
| Which errors can I inspect? | Two [sender workers](../internal/telemetry/sender.go) deliver newline-delimited JSON to Vector. Vector assigns project scope by listener and batches inserts into [ClickHouse](../zarf/compose/clickhouse/init.sh). | The 50-entry application queue can fill. The sender records rejections. Retries can create duplicates. A heartbeat travels through the same path every five seconds. |

The client observed 120 failures. The sampled counters covered 111 in this window. Independent event ID reconciliation found all 3,000 access records across both projects. Counting the ten examples displayed on the page would answer a different question.

## One decision for HTML and JSON

```mermaid
sequenceDiagram
    participant User
    participant API as Go HTTP API
    participant S as Incident service
    participant VM as VictoriaMetrics
    participant CH as ClickHouse
    User->>API: Request Alpha's incident
    API->>API: Check account and project membership
    API->>S: Authorized scope and one time window
    par Counters and database probe
        S->>VM: Check coverage and read samples
        VM-->>S: Observations or error
    and Error examples
        S->>CH: Read up to ten distinct 5xx events
        CH-->>S: Examples or error
    and Log heartbeat
        S->>CH: Find the latest heartbeat
        CH-->>S: Timestamp, missing or error
    end
    S-->>API: Report with freshness and missing fields
    API-->>User: Render HTML or encode JSON
```

[logapi](../cmd/logapi/main.go) connects the HTTP handlers to both readers. [Authorization](../internal/access/access.go) happens before a store call. [The handler](../internal/httpapi/server.go) limits concurrency per project. [The incident service](../internal/incident/incident.go) selects a 60-second window ending ten seconds behind real time for a live request. The VictoriaMetrics read and both ClickHouse queries run concurrently under one shared one-second deadline. Each retains any usable result. A replay measures freshness against the supplied end time.

The [ClickHouse reader](../internal/clickhouse/reader.go) selects one logical copy per project and event ID. An error can occur after the final counter scrape but before the minute ends. The [dashboard](../internal/dashboard/render.go) calls out that logged failure and keeps the sampled rate unchanged. Grafana reads VictoriaMetrics separately for cross-project operations.

The [live page](../internal/dashboard/live.js) refreshes every five seconds and pauses while an example or the time selector is open. Pinning fixes the end time. Late logs can still change the results. A second authenticated request to `GET /v1/projects/{project}/error-minutes` asks VictoriaMetrics for completed UTC minutes with sampled 5xx increases. It runs on page load and about once a minute while active. A single range query covers up to 1,440 minutes. The API omits links already outside the 24-hour replay window. Opening a result runs the usual report, including both stores and the full counter checks. One failure episode can span several clock minutes. Missing samples can hide an episode. This index supplies replay links and does not evaluate alert rules.

| Evidence | Result |
| --- | --- |
| Complete minute with no requests | Total 0, undefined error fraction |
| Missing counter coverage | Total and error fraction are null |
| Fresh probe reporting failure | Database state `failed` |
| Missing or expired probe | Database state `unknown` |
| Heartbeat read failed, examples available | Partial 200, examples retained, `logs.state` is `unavailable` |
| Example query failed, heartbeat current | Partial 200, `logs.examples` is null with `logs.examples_reason` |
| Example query succeeded without matches | `logs.examples` is `[]` even if the heartbeat is stale |
| No usable counters, probe result, fresh heartbeat or 5xx example | 503 with the report explaining the gaps |

## Reproduce a claim

- Run `go test -v -count=1 ./cmd/shortener` to verify response classification with a test store and HTTP collector.
- Run `go test -v -count=1 ./internal/incident ./internal/httpapi` to check the decision rules without Docker.
- Run `make up`, then `make traffic` for the complete workload. Read the [results](results.md) and [operator runbook](runbook.md) for measurements, failure tests and reproduction steps.

The benchmark sends synthetic events directly to Vector. Its measurements describe the downstream ingestion path. The recovery tests exercise the application queue under a blocked sink. See [design decisions](decisions.md) for the trade-offs.

## Shared image path

The optional [Compose overlay](../zarf/compose/shared.yaml) adds one [Go edge proxy](../cmd/edge/) per project. It lets the platform reproduce an incident without giving the shortener a collector address, a test token or a customer identity. The bundled path described above stays available from a clean checkout.

```mermaid
flowchart LR
  B[Browser] --> E[Project edge]
  T[Private generator] --> E
  E -->|Forward| A[Shared shortener image]
  A --> P[(Project PostgreSQL)]
  E -->|Access and heartbeat| D[Docker logging driver]
  A -->|JSON stdout| D
  D --> V[Vector]
  V -->|Batched events| C[(ClickHouse)]
  V -->|Probe| P
  M[(VictoriaMetrics)] -->|Read probe results| V
  M -->|Scrape both counters separately| E
  E -->|Relay private metrics scrape| A
  Q[Project API] --> C
  Q --> M
```

### Read the two rows

The **edge** counts the response sent to a customer. The **app** counts redirects handled by the shortener. One forwarded request appears in both rows. Compare them within one minute. Adding the rows would count forwarded traffic twice. Scheduled client counts are exact for the test. Counter increases across five-second scrape boundaries are estimates.

| What happened | Edge event | App event | PostgreSQL probe |
| --- | --- | --- | --- |
| Redirect succeeded | 307 | 307 | Usually passes |
| Private test rule intercepted the request | 503 `test_fault` | No request | Passes in this drill |
| Alpha PostgreSQL stopped, Redis disabled | 503 `upstream_5xx` | 503 `db_lookup_failed` | Fails after observation and scrape |
| Upstream connection failed | 502 `proxy_error` | May be absent | Independent |

A passing probe means Vector could reach PostgreSQL with its probe account. The app can still fail on its own connection pool, permissions or query deadline. A missing app log alone cannot identify the failure. Inspect the edge reason, the linked app record, counter coverage and the database probe together. The edge generates a new `X-Edge-Event-ID` per attempt. It preserves the shortener's `X-Event-ID` when valid. Each event retains a shared request ID for correlation. The [verifier](../integration/demo_test.go) checks each source's IDs against physical ClickHouse rows, including extra copies.

### Who owns the evidence?

- The browser listener exposes only the form, assets, configuration, link creation and redirects. The private listener accepts authenticated test traffic and serves metrics. The app receives no test credentials. It gets only its own database password file.
- VictoriaMetrics reads the edge and the app on two private paths. The edge relays the app scrape to a fixed upstream. This keeps VictoriaMetrics off both app networks. An edge outage can interrupt both scrapes. The Go API reports incomplete coverage and keeps independent evidence when available.
- Docker assigns the stream tag. [Vector](../zarf/compose/vector/shared.yaml) derives project and service from the tag, replica from the container ID, and indexes completed redirect logs and edge heartbeats. It discards unrecognized records and excludes URL bodies and raw error strings. The host, Docker daemon and loopback log receiver are trusted. This local topology does not isolate hostile host users.
- The heartbeat tests the edge output path only. A successful stdout write ends the producer's knowledge. Bounded asynchronous buffers can lose events, including during a collector restart. Fresh events after recovery establish resumed delivery. They cannot establish completeness of older records.

See [the runbook](runbook.md#shared-image-preview) for setup and the isolated failure drill.
