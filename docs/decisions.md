# Design decisions

These records define v1. Revisit a choice against its original goals. Record the evidence, the cost and a new decision before replacing one.

## Accepted on 12 December 2026

### ADR 01 · One Go module with three programs

Validating an incident report requires a workload and an independent record of client responses. Keep traffic, shortener and logapi in one repository with distinct entry points. A single checkout keeps the demo independent of other projects.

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

### ADR 04 · Direct delivery with bounded loss

Protect redirect latency with a bounded sender and Vector batching. Defer Pub/Sub while losing access logs under explicit overload is acceptable.

**Trade-off.** Memory queues disappear on process loss. Retries can duplicate records and a timeout can leave delivery uncertain.

**Revisit when** required outage tolerance exceeds measured capacity, retries need durable replay or independent consumers appear.

### ADR 05 · ClickHouse for events, VictoriaMetrics for counters

A separate counter path preserves the error fraction when logs fail. Time-range searches and time-series calculations each have a suitable store. Computing everything from logs would tie both answers to one delivery path.

**Trade-off.** Two systems to operate and two different notions of freshness.

**Revisit when** measured cost or missed query targets justify changing the storage layout or consolidating it.

### ADR 06 · Project-scoped Go API and a small customer page

Use shared Go logic over bounded queries so HTML and JSON report the same evidence. Use private demo accounts. Defer a separate TypeScript client, GraphQL edge and gRPC boundary until a consumer needs them.

**Updated 13 December 2026.** A live report alone hides recovered incidents. A separate [VictoriaMetrics range query](../internal/victoriametrics/history.go) locates completed minutes with observed 5xx responses over 24 hours. The browser checks history about once a minute while active. Selecting a minute runs the standard report with full evidence checks. This keeps the history read off the five-second refresh path and lets the report work if history fails.

**Trade-off.** The team owns authorization and presentation. Basic authentication and trusted inputs apply only to the isolated demo.

**Revisit when** external access, real platform identities or another product team require federated identity and a versioned integration.

### ADR 07 · Operator metrics and a local Grafana dashboard

**Updated 13 December 2026.** The local `make up` command includes Grafana and both URL shortener forms so reviewers can try the workload and compare customer and operator views immediately. The local [Compose override](../zarf/compose/local.yaml) publishes only loopback browser ports. Each shortener reuses its existing database and redirect handler through a separate HTTP listener. Synthetic faults, caller-supplied event IDs and operator metrics remain confined to the workload listener.

The test, recovery, benchmark and GCP launchers use the base Compose definition and omit these extra browser listeners and Grafana. Direct health checks and verification work independently of Grafana.

**Trade-off.** Local startup pulls another image and needs three additional loopback ports. The local browser listener accepts ordinary HTTPS domain names to demonstrate a real redirect. The internal workload and VM deployment still accept only `https://example.com` destinations. Both paths validate the destination on creation and lookup because they share a table. Domain syntax cannot establish who operates a site or where its name resolves. Keep the browser listener local. Customer dashboards still enforce project membership.

**Revisit when** reviewers need remote access or the monitoring system must outlive a host failure.

### ADR 08 · Compose first, optional Terraform host replacement

Make the core project reproducible without a cloud account. Reuse the stack on one Compute Engine VM for the persistence test. Defer Kubernetes and clustering.

**Trade-off.** One host is one failure domain. A host replacement measures downtime and data retention. It cannot demonstrate high availability.

**Revisit when** a measured capacity problem or a concrete multi-host recovery objective requires distributed deployment.

## Implementation notes

- **PostgreSQL compatibility.** Pin the PostgreSQL 16 and Vector images together. The [collector](https://github.com/vectordotdev/vector/blob/master/src/sources/postgresql_metrics.rs) reads statistics that [changed in PostgreSQL 17](https://www.postgresql.org/docs/17/release-17.html). A failed statistics query alone cannot establish that a database is unavailable. During upgrades, verify success, deliberate failure and recovery on each project before trusting the probe.
- **Sampling.** VictoriaMetrics v1.128.0 returned HTTP 422 for a zero query offset in the first integration run. The HTTP argument now uses its minimum of 1 ms. The API still evaluates a single window ending ten seconds behind wall time. The [latency offset](https://docs.victoriametrics.com/victoriametrics/keyconcepts/#query-latency) and raw sample coverage checks solve different problems.
- **Delivery.** The sender only accounts for attempts. Vector owns the [sink retries](https://vector.dev/docs/reference/configuration/sinks/clickhouse/). A POST success confirms the configured batch acknowledgement. Only a read confirms customer visibility. Replays retain identity and emission time. The database keeps physical copies and the customer query uses [LIMIT BY](https://clickhouse.com/docs/sql-reference/statements/select/limit-by) before limiting rows.
- **Capacity.** The demo's sender workers and batch timeouts deliberately differ from the sustained benchmark. Keep measured tuning decisions specific to the workload that justified them. See [results](results.md).
