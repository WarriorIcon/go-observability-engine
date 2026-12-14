# Design decisions

These records define v1. Revisit a choice against its original goals. Record the evidence, the cost and a new decision before replacing one.

## Accepted on 12 December 2026

### ADR 01 · One Go module with separate entry points

Validating an incident report requires a workload and an independent record of client responses. Keep traffic, shortener and logapi in one repository with distinct entry points. A single checkout keeps the demo independent of other projects. [ADR 10](#adr-10--put-the-observable-boundary-at-the-platform-edge) adds a fourth program, `edge`, for the optional external image.

**Trade-off.** One release tree ties unrelated edits together.

**Revisit when** teams need independent ownership or release schedules.

### ADR 02 · PostgreSQL per project, indexed lookups first

Use a real stateful dependency and isolate Alpha’s restart from Beta. An indexed lookup keeps the initial path easy to measure. Defer Redis until a cache can address a demonstrated bottleneck.

**Trade-off.** Two database containers consume more memory. Every normal redirect reaches PostgreSQL.

**Revisit when** repeated hot keys dominate read latency and a measured cache benefit justifies invalidation and fallback logic.

### ADR 03 · Independent database probes through Vector

A shortener error cannot tell us if anyone else can reach PostgreSQL. Reuse Vector’s statistics source for that second observation instead of adding a dedicated exporter.

**Trade-off.** A Vector failure affects both logs and probes. The probe also depends on compatible statistics views.

**Revisit when** we need richer database diagnostics or a monitoring path independent of Vector.

### ADR 04 · Direct delivery with bounded buffering

Protect redirect latency with a bounded sender and Vector batching. Defer Pub/Sub while losing access logs under explicit overload is acceptable.

**Updated 13 December 2026.** Set the local Vector timer to 100 ms with a 50-event cap. Two workers per shortener can each have ten events awaiting acknowledgement. Even both shorteners together can have only 40 in flight under normal delivery. The timer controls flushing. At 500 ms a busy shortener can send roughly 40 events/s before overhead. A larger queue would postpone rejection without fixing this limit. [Paired trials](results.md#redirect-delivery-under-load) justified the extra inserts at 100 ms. Revisit if merge pressure, query latency or CPU costs rise during longer runs.

**Trade-off.** Memory queues disappear on process loss. Retries can duplicate records and a timeout can leave delivery uncertain.

**Revisit when** required outage tolerance exceeds measured capacity, retries need durable replay or independent consumers appear.

### ADR 05 · ClickHouse for events, VictoriaMetrics for counters

A separate counter path preserves the error fraction when logs fail. Time-range searches and time-series calculations each have a suitable store. Computing everything from logs would tie both answers to one delivery path.

**Updated 13 December 2026.** Query 5xx examples, heartbeat and metrics concurrently under a one-second deadline. Preserve each successful result. A fresh heartbeat confirms one delivery and cannot establish completeness.

**Updated 14 December 2026.** Bound the age of new high-volume ClickHouse diagnostic logs to one day and disable unused stack and processor profiling. Keep the query and part logs for insert and merge measurements. This gives up historical profiling detail and leaves existing diagnostic tables untouched. See the [retention procedure](runbook.md#disk-use-and-retention).

**Trade-off.** Two systems have different freshness signals. Each report can issue two concurrent ClickHouse queries, increasing peak read concurrency.

**Revisit when** measured cost or missed query targets justify changing the storage layout or consolidating it.

### ADR 06 · Project-scoped Go API and a small customer page

Use shared Go logic over bounded queries so HTML and JSON report the same evidence. Use private demo accounts. Defer a separate TypeScript client, GraphQL edge and gRPC boundary until a consumer needs them.

**Updated 13 December 2026.** A live report alone hides recovered incidents. A separate [VictoriaMetrics range query](../internal/victoriametrics/history.go) locates completed minutes with observed 5xx responses over 24 hours. The browser checks history about once a minute while active. Selecting a minute runs the standard report with full evidence checks. History can fail independently of the live report. A logged 5xx can fall between counter scrapes, so the dashboard identifies that evidence separately and computes the rate only from counters.

**Updated 14 December 2026.** Keep the five-second browser refresh and the ten-second delay for the reported minute. Changing the delay alone leaves query frequency unchanged. The [paired window comparison](results.md#why-the-live-view-looks-ten-seconds-back) found less stable probe timestamps at a five-second delay.

**Trade-off.** The team owns authorization and presentation. Basic authentication and trusted inputs apply only to the isolated demo.

**Revisit when** external access, real platform identities or another product team require federated identity and a versioned integration.

### ADR 07 · Operator metrics and a local Grafana dashboard

**Updated 13 December 2026.** The local `make up` command includes Grafana and both URL shortener forms so reviewers can try the workload and compare customer and operator views immediately. The local [Compose override](../zarf/compose/local.yaml) publishes only loopback browser ports. Each shortener reuses its existing database and redirect handler through a separate HTTP listener. Synthetic faults, caller-supplied event IDs and operator metrics remain confined to the workload listener.

The test, recovery, benchmark and GCP launchers use the base Compose definition and omit these extra browser listeners and Grafana. Direct health checks and verification work independently of Grafana.

**Trade-off.** Local startup pulls another image and needs three additional loopback ports. The local browser listener accepts ordinary HTTPS domain names to demonstrate a real redirect. The internal workload and VM deployment still accept only `https://example.com` destinations. Both paths validate the destination on creation and lookup because they share a table. Domain syntax cannot establish who operates a site or where its name resolves. Keep the browser listener local. Customer dashboards still enforce project membership.

**Revisit when** reviewers need remote access or the monitoring system must outlive a host failure.

### ADR 08 · Compose first, optional Terraform host replacement

Make the core project reproducible without a cloud account. Reuse the stack on one Compute Engine VM for the persistence test. Defer Kubernetes and clustering.

**Updated 13 December 2026.** Start the shorteners before monitoring so a collector outage cannot block startup. Early logs may be lost. Stop producers first to let senders drain. The [VM helper](../zarf/gcp/host.sh) records both readiness times and runs Go containers as `65532:65532`. Provisioning stays privileged.

**Trade-off.** One host is one failure domain. A host replacement measures downtime and data retention. It cannot demonstrate high availability.

**Revisit when** a measured capacity problem or a concrete multi-host recovery objective requires distributed deployment.

## Accepted on 14 December 2026

### ADR 09 · Separate the workload image from the demo

A platform should be able to run a customer's application before it can collect that application's logs. Build the same shortener binary into two targets. The default image keeps the complete, locally built demo and its acknowledged Vector path. The [standalone image](runbook.md#standalone-shortener) runs the HTTP API with PostgreSQL alone and writes one JSON line per admitted redirect to standard output. Only the platform assigns project identity.

**Trade-off.** The standalone workload can count local queue drops and write failures. Once the container runtime accepts a line, the application cannot tell whether it reached storage. The [test](../integration/standalone_test.go) captures the container output, replays it to the project listener and verifies the event through the customer API. Continuous collection, replay after node loss and guaranteed delivery remain open.

**Revisit when** another platform needs a released image. Pin the same tested image by digest and keep a local build available. Require redirect, project isolation and delivery tests before replacing the demo sender.

### ADR 10 · Put the observable boundary at the platform edge

Use the separate shortener image in an opt-in [local stack](runbook.md#shared-image-preview). Keep the self-contained build as the default until the public image passes the clean-checkout test. Each stack has independent PostgreSQL and telemetry volumes. Disposable data needs no conversion. The app image owns schema initialization, short codes and redirects. Redis stays disabled here so a database outage remains visible.

The edge owns the synthetic fault, customer-facing counters and delivery heartbeat. Docker forwards bounded stdout streams to Vector. Each stream has its own ID space, and every forwarded redirect carries a link between the two IDs. This lets us distinguish an edge rejection from an application error while keeping the app portable.

**Trade-off.** The bundled sender waits for downstream acknowledgement. The preview gives that up to isolate the application from telemetry outages. Vector can batch up to 500 records or one second without holding sender workers. This is a batching policy, not a hard cap on inserts. If loss during a restart is unacceptable, test durable buffering and replay against an explicit loss budget before promising stronger delivery. A spool inside Vector alone cannot protect records that never reached it.

**Release gate.** Test the same image ID against independent databases locally. After publication, pin a public digest in both consumers and test anonymous startup, deployment, incident replay and rollback from clean checkouts. Keep the workload opt-in until then.

## Implementation notes

- **PostgreSQL compatibility.** Pin the PostgreSQL 16 and Vector images together. The [collector](https://github.com/vectordotdev/vector/blob/master/src/sources/postgresql_metrics.rs) reads statistics that [changed in PostgreSQL 17](https://www.postgresql.org/docs/17/release-17.html). A failed statistics query alone cannot establish that a database is unavailable. During upgrades, verify success, deliberate failure and recovery on each project before trusting the probe.
- **Sampling.** VictoriaMetrics v1.128.0 returned HTTP 422 for a zero query offset in the first integration run. The HTTP argument now uses its minimum of 1 ms. The API still evaluates a single window ending ten seconds behind wall time. The [latency offset](https://docs.victoriametrics.com/victoriametrics/keyconcepts/#query-latency) and raw sample coverage checks solve different problems.
- **Delivery.** The sender only accounts for attempts. Vector owns the [sink retries](https://vector.dev/docs/reference/configuration/sinks/clickhouse/). A POST success confirms the configured batch acknowledgement. Only a read confirms customer visibility. Replays retain identity and emission time. The database keeps physical copies and the customer query uses [LIMIT BY](https://clickhouse.com/docs/sql-reference/statements/select/limit-by) before limiting rows.
- **Capacity.** The demo's sender workers and batch timeouts deliberately differ from the sustained benchmark. Keep measured tuning decisions specific to the workload that justified them. See [results](results.md).
