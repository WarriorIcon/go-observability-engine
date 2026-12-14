# Google Cloud deployment plan

**Status · proposal.** The [Terraform module](../zarf/gcp/) defines one Compute Engine VM and a retained zonal disk. The replacement test has yet to run. The managed services below are design choices for a later trial. There are no cloud performance or availability results.

## Start with the smallest useful deployment

| Question | First choice | What to prove |
| --- | --- | --- |
| Can we replace a host and keep customer data? | Run Compose on one VM using the [replacement procedure](../zarf/gcp/README.md). | Measure the first successful redirect separately from the first trustworthy report. Reconcile saved links and event IDs. Both services share downtime. |
| Does one team need a private troubleshooting tool? | Try [Cloud Logging views](https://docs.cloud.google.com/logging/docs/logs-views) and [Cloud Monitoring](https://docs.cloud.google.com/monitoring/dashboards). | Stop here if the team can find a failed request, compare counters and check its database. |
| Will customers query a shared platform? | Move the stateless incident API to [Cloud Run](https://docs.cloud.google.com/run/docs/overview/what-is-cloud-run) first. Keep existing telemetry paths stable during comparison. | Preserve project authorization, the selected minute and partial results under failures. Change one storage path at a time. |

A [managed VM group](https://docs.cloud.google.com/compute/docs/instance-groups) fits fixed hosts with custom agents. Revisit [GKE](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/autopilot-overview) for an existing Kubernetes platform or a specific scheduling requirement. Neither choice removes the need to test telemetry during replica changes.

## What changes between Compose and Google Cloud?

In the bundled demo the Go senders live inside the two apps. They post to one Vector container, which batches inserts directly into ClickHouse. Both queues use memory. There is no durable broker or separate consumer fleet. VictoriaMetrics scrapes the apps and Vector's database probes. The Go API **reads** both stores when a customer asks a question.

The [shared-image preview](architecture.md#shared-image-path) moves collection to the Docker host and records edge responses separately. It still uses in-memory buffers. A collector restart can leave gaps even when redirects succeed.

```mermaid
flowchart TD
    P[(Cloud SQL)] -->|Link data| A[Shortener instances]
    P -->|Check results| D[Independent database probes]
    A -->|Log events| V[Vector per instance]
    V -->|Publish| B[Pub/Sub]
    B -->|Pull messages| W[Go ingestion workers]
    W -->|Batch inserts| L[(ClickHouse Cloud)]
    A -->|Per-instance counters| M[(Managed Service for Prometheus)]
    D -->|Probe results| M
    L -->|5xx examples and heartbeat| Q[Go incident API replicas]
    M -->|Counts and checks| Q
    Q -->|Authorized report| U[Customer dashboard or JSON]
    M -->|Evaluate rules| F[Operations alerts]
```

Arrows show data flow. The shorteners look up links in Cloud SQL. Independent probes check Cloud SQL even when no apps are sending requests. Arrows into the API show query results. The API checks membership before querying. Increasing API replicas serves more readers. Increasing ingestion workers drains more messages until storage becomes the bottleneck.

### Where the processes run

- **Cloud Run services** handle HTTPS behind a load balancer. Deploy immutable images, honor `PORT`, [restrict ingress](https://docs.cloud.google.com/run/docs/securing/ingress) and disable fault injection. [Liveness](https://docs.cloud.google.com/run/docs/configuring/healthchecks) checks the process so a store outage can still yield a partial report.
- **Collectors** run near the source. [Running Vector as a sidecar](https://docs.cloud.google.com/run/docs/container-contract) ties its lifetime to the Cloud Run app instance. On persistent VMs, one agent can serve a host. Keep one independent probe owner per database so probes continue when app instances scale to zero.
- **Go workers** run continuously in a [Cloud Run worker pool](https://docs.cloud.google.com/run/docs/overview/what-is-cloud-run). They share a [pull subscription](https://docs.cloud.google.com/pubsub/docs/pull) and combine small publications into larger inserts. Start with an explicit instance count. Keep platform alerts, logs and [external uptime checks](https://docs.cloud.google.com/monitoring/uptime-checks) independent of the dashboard.

### What scales in storage?

| Store | Scaling decision |
| --- | --- |
| Customer links | [Cloud SQL HA](https://docs.cloud.google.com/sql/docs/postgres/high-availability) supplies a standby for failover. [Read replicas](https://docs.cloud.google.com/sql/docs/postgres/replication) offload reads. Neither spreads writes across primaries. Cap connections across revisions. Separate databases on one instance share outages. Test independent failures on separate instances. |
| Access logs | A shard holds part of a dataset. In a traditional cluster, replicas copy a shard for redundancy. For the managed route, [ClickHouse Cloud on GCP](https://clickhouse.com/docs/cloud/reference/supported-regions) can run multiple compute replicas over [shared storage](https://clickhouse.com/docs/cloud/reference/shared-merge-tree) without manual sharding. Confirm regional availability, zone redundancy and insert capacity. |
| Counters and probes | A [VictoriaMetrics cluster](https://docs.victoriametrics.com/cluster-victoriametrics/) separates writes (`vminsert`), storage (`vmstorage`) and reads (`vmselect`). Switch to Managed Service for Prometheus only if the [replacement reader](https://docs.cloud.google.com/stackdriver/docs/managed-prometheus/query-api-ui) passes the checks below. |

## Proving a scale design on a small host

**Define the unit.** A million events/s at 1 KiB each is 1.024 GB/s, or 88.47 TB/day before compression or replication. One request can create several events. One broker publish or database insert can also carry many events. Measure each rate separately.

1. **Find a limit.** Use [`make delivery`](results.md#redirect-delivery-under-load) for the real sender path. Increase Alpha load, keep Beta stable and compare rejected IDs, visible IDs and Beta query latency. `make bench` also measures synthetic traffic entering Vector directly.
2. **Break the path.** Use `make recovery` to pause storage. Check queue age, new redirects and missing IDs after recovery. This measures current best-effort behavior.
3. **Test the proposed buffer in staging.** Stop the workers for 60 seconds at 100 published events/s. Expect 6,000 queued. Restore workers at 300 events/s with arrivals continuing. Net drain is 200/s, so expect roughly 30 seconds to catch up. Repeat with one worker down and test redelivery. Reconcile by tenant and event ID.

For a larger trial, divide required ingest including recovery by measured sustained throughput per worker, round up and allow for failures. Retest with more workers. Verify broker quotas, bandwidth, merges, query latency and cost under load before claiming capacity.

## Four conditions for migration

### 1. Keep counts honest as replicas change

The [current reader](../internal/victoriametrics/reader.go) needs a baseline at or before the start of each minute and rejects gaps over 15 seconds. The [Cloud Run sidecar](https://docs.cloud.google.com/run/docs/monitoring-managed-prometheus-sidecar) defaults to 30 seconds. Trial a five-second interval per instance. Include export and query delay when checking the ten-second live lag. A service URL can route successive scrapes to different processes.

Replay a known request schedule against one replica, scale-out, scale-in, a counter reset and scale-to-zero followed by a wake. Include a short-lived replica. Compare the serving instance IDs from an independent request trace against observed series. A new replica can lack its baseline, and a replica that never appears in metrics can silently shrink the denominator. Require independent evidence of which instances served. If coverage cannot be established, return unknown totals and retain available logs and probes. Report confirmed idle state separately from missing telemetry.

Check historical windows, sample ages and the [error-minute index](../internal/victoriametrics/history.go) too. The existing raw exports and MetricsQL expressions need explicit replacements. Keep VictoriaMetrics until the alternative passes, or revise the product contract first.

### 2. Bind customer identity and budget shared reads

The sidecar reserves [`project_id` for Google Cloud](https://docs.cloud.google.com/run/docs/monitoring-managed-prometheus-sidecar#about_the_collected_metrics). Derive a distinct `tenant_id` from authenticated workload identity and a platform registry. Overwrite payload labels. Replace the demo's trusted ports and static accounts with service identities, platform sign-in and server-side membership checks. Use [Secret Manager](https://docs.cloud.google.com/run/docs/configuring/services/secrets) and separate service accounts.

The [local gate](../internal/httpapi/server.go) admits four concurrent requests per project per process. Ten API replicas could admit 40. At the shared query tier, enforce tenant and store concurrency budgets across replicas with expiring permits and bounded query deadlines. Reject excess demand with 429. Test forged labels, cross-project reads, a failed permit holder and Beta search latency under sustained Alpha load.

### 3. Account for loss before publication

The Go sender and Vector sidecar can hold events in memory after a redirect completes. Use [instance-based CPU](https://docs.cloud.google.com/run/docs/configuring/billing-settings) for background work and test flush order within the [ten-second shutdown grace period](https://docs.cloud.google.com/run/docs/container-contract#shutdown). Send one request, go idle and check the event ID. Repeat during termination and a broker outage. Count rejected, unpublished and uncertain IDs separately.

Keep access logs best effort under [ADR 04](decisions.md). A successful [Vector publication](https://vector.dev/docs/reference/configuration/sinks/gcp_pubsub/) starts broker protection. If every successful request must survive a crash, require a durable handoff before returning success and remeasure redirect latency.

### 4. Recover after publication

[Pub/Sub can redeliver](https://docs.cloud.google.com/pubsub/docs/subscription-overview). Preserve the original timestamp and event ID. Acknowledge only after ClickHouse confirms the batch. Kill a subscriber after the insert and before acknowledgment. Count physical duplicates and verify one logical result per tenant and event ID. Configure [replay retention](https://docs.cloud.google.com/pubsub/docs/replay-overview) and [dead-letter handling](https://docs.cloud.google.com/pubsub/docs/dead-letter-topics).

Configure [backlog-based scaling](https://docs.cloud.google.com/run/docs/configuring/workerpools/crema-autoscaling) only within tested sink limits. At 1,000 events/s, a ten-minute outage leaves 600,000 events. To recover in five minutes, prove at least **3,000 events/s sustained through ClickHouse** while serving customer queries.

## Release decision

Run a staging canary with independent client IDs. Compare delivery, missing and duplicate IDs, visibility, redirect and query latency, parts, merges, CPU and cost per million distinct delivered events. Count loss separately so a fast sample cannot hide dropped traffic. Set a loss budget before the trial. Start with the local goals of 95% of sampled logs visible within two seconds and healthy incident API p95 below 500 ms.

[Revert traffic](https://docs.cloud.google.com/run/docs/rollouts-rollbacks-traffic-migration) on isolation failure, falsely complete counts, excess loss or missed targets. Keep the prior reader available, reconcile writes and replay outstanding messages before retiring it. Regional resilience still needs a [separate recovery plan](https://docs.cloud.google.com/sql/docs/postgres/intro-to-cloud-sql-disaster-recovery) for region loss, allowable data loss, writer fencing, restore time and failback.
