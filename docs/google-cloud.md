# Google Cloud deployment plan

**Status · proposal.** The [Terraform module](../zarf/gcp/) defines one Compute Engine VM and a retained zonal disk. The replacement test has yet to run. The managed services below are design choices for a later trial. There are no cloud performance or availability results.

## Start with the smallest useful deployment

| Question | First choice | What to prove |
| --- | --- | --- |
| Can we replace a host and keep customer data? | Run Compose on one VM using the [replacement procedure](../zarf/gcp/README.md). | Measure the first successful redirect separately from the first trustworthy report. Reconcile saved links and event IDs. Both services share downtime. |
| Does one team need a private troubleshooting tool? | Try [Cloud Logging views](https://docs.cloud.google.com/logging/docs/logs-views) and [Cloud Monitoring](https://docs.cloud.google.com/monitoring/dashboards). | Stop here if the team can find a failed request, compare counters and check its database. |
| Will customers query a shared platform? | Move the stateless incident API to [Cloud Run](https://docs.cloud.google.com/run/docs/overview/what-is-cloud-run) first. Keep existing telemetry paths stable during comparison. | Preserve project authorization, the selected minute and partial results under failures. Change one storage path at a time. |

A [managed VM group](https://docs.cloud.google.com/compute/docs/instance-groups) fits fixed hosts with custom agents. Revisit [GKE](https://docs.cloud.google.com/kubernetes-engine/docs/concepts/autopilot-overview) for an existing Kubernetes platform or a specific scheduling requirement. Neither choice removes the need to test telemetry during replica changes.

## Proposed regional architecture

| Path | Proposed components | Operating decision |
| --- | --- | --- |
| HTTP | HTTPS load balancer → separate Cloud Run services for the incident API and demo shorteners | Deploy immutable image digests, honor `PORT`, [restrict ingress](https://docs.cloud.google.com/run/docs/securing/ingress) and keep metrics private. Disable fault injection outside staging. [Liveness](https://docs.cloud.google.com/run/docs/configuring/healthchecks) checks the process so a storage failure can still yield a partial report. |
| Application data | Shorteners → [regional HA Cloud SQL for PostgreSQL](https://docs.cloud.google.com/sql/docs/postgres/high-availability) | Link mappings belong to the customer workloads. [Separate databases on one instance](https://docs.cloud.google.com/sql/docs/postgres/create-manage-databases) share a failure domain. Use separate instances for the independent outage trial. Cap connection pools across maximum replicas and overlapping revisions. Test reconnection and restore. |
| Access logs | Vector → Pub/Sub → Go pull subscribers in a Cloud Run worker pool → [ClickHouse Cloud](https://clickhouse.com/docs/cloud/reference/supported-regions) | Select a supported region and a deployment with multiple zones. Buffer store outages only where replay justifies the added cost. |
| Metrics | Per-instance collection and independent PostgreSQL probes → Managed Service for Prometheus | Assign one active probe owner per database outside the request-serving instances. Compare a [new reader](https://docs.cloud.google.com/stackdriver/docs/managed-prometheus/query-api-ui) with VictoriaMetrics before switching. |
| Operations | Cloud Logging, Cloud Monitoring and an [external uptime check](https://docs.cloud.google.com/monitoring/uptime-checks) | Alert on failed synthetic requests, stale probes, partial responses, rejected events, backlog age and query latency. Keep the alert path independent of the customer dashboard. |

## Four conditions for migration

### 1. Keep counts honest as replicas change

The [current reader](../internal/victoriametrics/reader.go) needs a baseline at or before the start of each minute and rejects gaps over 15 seconds. The [Cloud Run sidecar](https://docs.cloud.google.com/run/docs/monitoring-managed-prometheus-sidecar) defaults to 30 seconds. Trial a five-second interval per instance. Include export and query delay when checking the ten-second live lag. A service URL can route successive scrapes to different processes.

Replay a known request schedule against one replica, scale-out, scale-in, a counter reset and scale-to-zero followed by a wake. Include a short-lived replica. Compare the serving instance IDs from an independent request trace against observed series. A new replica can lack its baseline, and a replica that never appears in metrics can silently shrink the denominator. Require independent evidence of which instances served. If coverage cannot be established, return unknown totals and retain available logs and probes. Report confirmed idle state separately from missing telemetry.

Check historical windows, sample ages and the [error-minute index](../internal/victoriametrics/history.go) too. The existing raw exports and MetricsQL expressions need explicit replacements. Keep VictoriaMetrics until the alternative passes, or revise the product contract first.

### 2. Bind customer identity and budget shared reads

The sidecar reserves [`project_id` for Google Cloud](https://docs.cloud.google.com/run/docs/monitoring-managed-prometheus-sidecar#about_the_collected_metrics). Derive a distinct `tenant_id` from authenticated workload identity and a platform registry. Overwrite payload labels. Replace the demo's trusted ports and static accounts with service identities, platform sign-in and server-side membership checks. Use [Secret Manager](https://docs.cloud.google.com/run/docs/configuring/services/secrets) and separate service accounts.

The [local gate](../internal/httpapi/server.go) admits four concurrent requests per project per process. Ten API replicas could admit 40. At the shared query tier, enforce tenant and store concurrency budgets across replicas with expiring permits and bounded query deadlines. Reject excess demand with 429. Test forged labels, cross-project reads, a failed permit holder and Beta search latency under sustained Alpha load.

### 3. Account for loss before publication

The Go sender and Vector sidecar can hold events in memory after a redirect completes. Use [instance-based CPU](https://docs.cloud.google.com/run/docs/configuring/billing-settings) for background work and test flush order within the [shutdown grace period](https://docs.cloud.google.com/run/docs/container-contract#shutdown). Send one request, go idle and check the event ID. Repeat during termination and a broker outage. Count rejected, unpublished and uncertain IDs separately.

Keep access logs best effort under [ADR 04](decisions.md). A successful [Vector publication](https://vector.dev/docs/reference/configuration/sinks/gcp_pubsub/) starts broker protection. If every successful request must survive a crash, require a durable handoff before returning success and remeasure redirect latency.

### 4. Recover after publication

[Pub/Sub can redeliver](https://docs.cloud.google.com/pubsub/docs/subscription-overview). Preserve the original timestamp and event ID. Acknowledge only after ClickHouse confirms the batch. Kill a subscriber after the insert and before acknowledgment. Count physical duplicates and verify one logical result per tenant and event ID. Configure [replay retention](https://docs.cloud.google.com/pubsub/docs/replay-overview) and [dead-letter handling](https://docs.cloud.google.com/pubsub/docs/dead-letter-topics).

Set a worker count explicitly. Add [backlog-based scaling](https://docs.cloud.google.com/run/docs/configuring/workerpools/crema-autoscaling) only within tested sink limits. At 1,000 events/s, a ten-minute outage leaves 600,000 events. Draining in five minutes needs 2,000 extra events/s plus the ongoing 1,000. Prove at least **3,000 events/s sustained through ClickHouse** with customer queries running. Measure events separately from batch inserts.

## Release decision

Run a staging canary with independent client IDs. Compare delivery, missing and duplicate IDs, visibility, redirect and query latency, parts, merges, CPU and cost per million distinct delivered events. Count loss separately so a fast sample cannot hide dropped traffic. Set a loss budget before the trial. Start with the local goals of 95% of sampled logs visible within two seconds and healthy incident API p95 below 500 ms.

[Revert traffic](https://docs.cloud.google.com/run/docs/rollouts-rollbacks-traffic-migration) on isolation failure, falsely complete counts, excess loss or missed targets. Keep the prior reader available, reconcile writes and replay outstanding messages before retiring it. Regional resilience still needs a [separate recovery plan](https://docs.cloud.google.com/sql/docs/postgres/intro-to-cloud-sql-disaster-recovery) for region loss, allowable data loss, writer fencing, restore time and failback.
