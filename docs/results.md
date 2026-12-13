# Observed behavior on one host

**12 December 2026 · Docker Desktop 29.9.2 · Linux x86-64 · 12 logical CPUs · 23.5 GiB available to Docker.** ClickHouse was limited to two CPUs and 3 GiB, Vector to one CPU and 512 MiB. The Compose projects used separate networks and volumes but shared the machine during these runs. Treat these as local observations. Repeat on a quiet host before attributing smaller timing differences to a code change.

## Why two correct answers can differ

The [README screenshot](incident.png) uses the live dashboard rendered with the clock set to the 13 December run. The window ended at 09:34:01 UTC. Alpha returned 120 failures in 600 requests, while Beta returned none. The last Alpha scrape was 4.2 seconds before the window ended. The dashboard showed 111 failures in this minute. The verifier accounted for all 3,000 access events across both projects.

In the earlier 12 December run, the test client received 120 controlled 503s among 600 Alpha responses between 09:07:16.236 and 09:08:16.236 UTC. Beta returned 600 redirects. The historical endpoint reported **117 server errors among 600 responses** for Alpha and zero for Beta. Its last Alpha sample was at 09:08:15.109, roughly a second before the end. A counter increase compares samples on either side of the window boundaries. It can include traffic before the first scheduled fault and omit the final requests.

The operator queried the full run by project and event ID after traffic stopped. All 1,500 Alpha and 1,500 Beta access IDs were present with no extra copies. The ten error examples are a user interface limit. The client, counters and log rows answer different questions.

The healthy Beta incident API returned 100 complete responses at two per second with a p95 of **10.63 ms**, below the 500 ms target. The authorization checks separately used colliding event IDs, a deliberately wrong source label and duplicated writes. Alice received a 403 for Beta. The read path returned one logical event for each authorized project.

## Failure and recovery

The recovery test stopped Alpha's PostgreSQL while the application continued running. Two distinct failed probes and classified database errors appeared after 22.18 seconds, including the dashboard delay. The application recovered with a successful independent probe 16.22 seconds after that detection. PostgreSQL reported a new server start time and the original link resolved to the same destination. Beta kept serving redirects. Interrupting only the probe scrape then left Alpha's redirects working and the database verdict unknown.

| Fault | Customer-facing evidence | Observed time |
| --- | --- | ---: |
| VictoriaMetrics stopped | 200 with available logs, no request total or database verdict | 1,002 ms |
| Both stores unavailable | 503 with no usable evidence | 1,001 ms |
| ClickHouse paused for 3 s | 200 with counters and null examples | 1,002 ms |
| ClickHouse paused for 10 s | 200 with a 20% error fraction and null examples | 1,001 ms |

The log-only endpoint failed within 1,000 ms in both recorded pauses. All four tested incident reads completed within the two-second budget.

| Alpha during the stall | 3-second pause | 10-second pause |
| --- | ---: | ---: |
| Peak sampled queue depth | 29 | 50 |
| Oldest sampled waiting event | 2.74 s | 5.00 s |
| Time to empty application queue after resume | 451 ms | 1,506 ms |
| p95 of successful redirects while paused | 0.82 ms | 1.23 ms |
| Access events found after drain, full run | 580 / 580 | 595 / 650 |
| Rejected access events | 0 | 55 |

The 10-second stall rejected 56 Alpha telemetry events, including one heartbeat. Counting raw drops as missing access logs would overstate loss. Beta also rejected 55 access events. The outage affected the shared sink. Every missing access ID matched a known queue rejection, including after the 120-second recheck. The client saw no unexpected status. A deliberate replay in each test produced two physical copies of a known error and one customer-visible copy.

**Decision.** Keep the bounded, nonblocking sender for best-effort access logs. It protected the redirect path, but the longer pause exceeded the queue's capacity. An outage requirement that disallows these losses would require a different durability policy and a measured recovery budget.

## Ingestion experiment

Each trial used a fresh log volume, a five-second warm-up, 60 seconds at 1,000 events/s, a one-second batch timeout and a 4 MiB byte cap. Each synthetic JSON event was 1 KiB before its delimiter. The generator offered 25 events per POST with at most 40 POSTs in flight. Visibility was polled every 100 ms for two sampled IDs per second through the authorized Go endpoint. The p95 includes polling delay. ID reconciliation followed 60 seconds of drain.

| Trial | Batch cap | Rows / insert | Inserts | Sampled IDs visible by 2 s | Observed p95 | Missing / extra IDs |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 50 | 50 | 1,200 | 120 / 120 | 106.1 ms | 0 / 0 |
| 2 | 500 | 500 | 120 | 120 / 120 | 504.9 ms | 0 / 0 |
| 3 | 50 | 50 | 1,200 | 120 / 120 | 106.5 ms | 0 / 0 |
| 4 | 500 | 500 | 120 | 120 / 120 | 504.3 ms | 0 / 0 |

**Decision.** Prefer the 500-event cap for this sustained ingestion workload. It used 90% fewer inserts and all 240 sampled events for that setting met the two-second goal. The extra visibility delay matters for interactive use. Keep the separate low-rate demo profile at 50 events with a 500 ms timeout. This experiment bypasses the Go sender and cannot establish maximum throughput.

During a separate noisy-neighbor check, Alpha increased from 10 to 100 redirects per second. Beta continued at ten redirects and two searches per second. Its search p95 moved from 6.62 to 6.63 ms with zero errors in 120 searches per phase. This pair of observations gives no reason to tighten the current query limit. Repeat at increasing loads to locate contention.

## Reproduce the evidence

Use `make up` followed by `make traffic` for the incident. Use `make recovery` and `make bench` for the other experiments. Inspect the local reports referenced in the [runbook](runbook.md). All measurements above come from full-length runs.

**Original run limits.** Both full verifiers wrote passing reports before a mid-run change to the launcher caused the parent shells to exit with errors. The following identifiers refer to those original measurements. Full-length reruns with the final launcher are recorded separately below.

| Evidence | Local run identifier |
| --- | --- |
| 12 December incident and client counts | `demo-20261212-090645` |
| Database and storage tests | `recovery-1797066001-24521` |
| Batch comparison and Beta search | `bench-20261212T085646-21828` |

## Repeatability after the implementation review

All three commands exited successfully at full duration. A separate `make test` passed from an isolated export of the files selected by Git. The workloads shared the host, so these runs check reproducibility and data accounting. They cannot attribute small timing changes to a specific code change.

| Workflow | Local identifier | Observation |
| --- | --- | --- |
| `make demo` | `demo-20261212-100010` | 120 client failures and 119 counter errors in 600 Alpha responses. All 3,000 access IDs arrived once. The 100 healthy Beta API reads had an 11.97 ms p95. |
| `make recovery` | `recovery-1797069222-168723` | Each project delivered 580/580 access events through the short stall. During the longer stall each delivered 599/650. All 51 missing IDs in each project matched sender rejections. |
| `make bench` | `bench-20261212T095153-168167` | Four 60,000-event trials had zero missing or extra copies. All 480 sampled IDs appeared within two seconds. Across two trials per setting the insert count fell from 2,400 to 240. |

The stable result is the relationship between the measurements. Sampling boundaries affect counter totals. A bounded queue sheds events under sustained backpressure. Larger batches reduce insert count at the cost of visibility delay. Exact rejection and scrape counts can change with timing.
