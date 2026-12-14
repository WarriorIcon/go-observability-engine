# Observed behavior on one host

**12–13 December 2026 · Docker Desktop 29.9.2 · Linux x86-64 · 12 logical CPUs · 23.5 GiB available to Docker.** ClickHouse was limited to two CPUs and 3 GiB, Vector to one CPU and 512 MiB. The Compose projects used separate networks and volumes but shared the machine during these runs. Treat these as local observations. Repeat on a quiet host before attributing smaller timing differences to a code change.

## Why two correct answers can differ

The [README screenshot](incident.png) uses the live dashboard rendered with the clock set to the 13 December run. The window ended at 09:34:01 UTC. Alpha returned 120 failures in 600 requests, while Beta returned none. The last Alpha scrape was 4.2 seconds before the window ended. The dashboard showed 111 failures in this minute. The verifier accounted for all 3,000 access events across both projects.

In the earlier 12 December run, the test client received 120 controlled 503s among 600 Alpha responses between 09:07:16.236 and 09:08:16.236 UTC. Beta returned 600 redirects. The historical endpoint reported **117 server errors among 600 responses** for Alpha and zero for Beta. Its last Alpha sample was at 09:08:15.109, roughly a second before the end. A counter increase compares samples on either side of the window boundaries. It can include traffic before the first scheduled fault and omit the final requests.

The operator queried the full run by project and event ID after traffic stopped. All 1,500 Alpha and 1,500 Beta access IDs were present with no extra copies. The ten error examples are a user interface limit. The client, counters and log rows answer different questions.

The healthy Beta incident API returned 100 complete responses at two per second with a p95 of **10.63 ms**, below the 500 ms target. The authorization checks separately used colliding event IDs, a deliberately wrong source label and duplicated writes. Alice received a 403 for Beta. The read path returned one logical event for each authorized project.

### Why the live view looks ten seconds back

**14 December 2026 · local trial `lowrate` on `d581777`.** A disposable copy permitted five-second-old replay windows. Each shortener received four attempts/s, and every fifth Alpha attempt failed. We queried the same 50 overlapping windows at ages 5, 10 and 20 seconds, using 25 one-minute windows per project with end times one second apart.

| Window age | Complete reports | PostgreSQL observation timestamps that differed from the 20 s reread | Median API latency |
| --- | ---: | ---: | ---: |
| 5 s | 50/50 | 13 | 3.85 ms |
| 10 s | 50/50 | 0 | 3.84 ms |

Counts, example IDs, counter sample times and log heartbeats matched the later read at both ages. Database verdict changes were not measured. Each probe and its subsequent scrape run on separate five-second cycles. Keep the ten-second delay while refreshing every five seconds. This short, low-load comparison tests consistency, with overlapping windows and no outage. It cannot establish an optimal delay for other loads.

## Redirect delivery under load

**13 December 2026 · `make delivery` · `bench-20261213T124439-237660`.** For each row, Alpha offered 100 redirects/s for 60 seconds. Beta offered 10 redirects/s and two authenticated searches/s. Beta stored all 600 IDs every time. **At 500 ms, Alpha rejected almost 60% of its access logs even though redirects and Beta searches stayed fast.** The shorter timer let the same Go senders keep up.

| Order | Flush | Alpha stored / 6,000 | Rejected | Visible by 2 s / 120 | Alpha redirect p95 | Beta search p95 | Inserts | Merges | Active parts |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 500 ms | 2,417 | 3,583 | 54 | 0.87 ms | 6.20 ms | 118 | 24 | 3 |
| 2 | 250 ms | 4,741 | 1,259 | 95 | 0.93 ms | 6.60 ms | 235 | 47 | 5 |
| 3 | 100 ms | 6,000 | 0 | 120 | 0.99 ms | 6.80 ms | 378 | 75 | 1 |
| 4 | 100 ms | 6,000 | 0 | 120 | 0.87 ms | 6.12 ms | 386 | 77 | 2 |
| 5 | 250 ms | 4,734 | 1,266 | 95 | 0.87 ms | 6.14 ms | 235 | 47 | 4 |
| 6 | 500 ms | 2,416 | 3,584 | 46 | 0.98 ms | 6.32 ms | 118 | 24 | 4 |

Each trial used fresh storage, a five-second warm-up and a 50-event Vector cap. The second round reversed the order. No client reported an unexpected response. All dispatches fell inside the window, at most 6.4 ms late. Every missing ID matched a sender rejection. There were no extra physical copies or unexplained outcomes. All 720 Beta visibility samples met the two-second target.

**Decision.** Use **100 ms locally**. Each Go shortener has two workers, each waiting for acknowledgement of at most ten events. With two apps, the normal maximum in flight is 40, below the 50-event batch cap. A 500 ms timer limits a busy app to roughly 40 events/s before overhead. Increasing the queue would only delay rejections. At 100 ms both projects met the [delivery and search targets](runbook.md#interpret-a-delivery-trial) twice. The bounded sender still sheds load under pressure.

### ClickHouse work and cost

| Flush | CPU seconds, both runs | Memory at end | Inserts per million stored access IDs | CPU seconds per million stored access IDs |
| --- | ---: | ---: | ---: | ---: |
| 500 ms | 42.51 | 426–428 MiB | 39,118 | 7,046 |
| 250 ms | 27.61 | 415–417 MiB | 44,028 | 2,586 |
| 100 ms | 14.92 | 417–419 MiB | 57,879 | 1,130 |

Together the 100 ms runs used 764 inserts versus 236 at 500 ms, about 3.2 times as many. Normalize by unique delivered access IDs across both projects to compare work per million. These estimates describe this test on one shared host. They do not predict a cloud bill. Shorter flushes also reduce repeated visibility queries for missing IDs, so this CPU comparison includes a changing read workload.

- Insert and merge counts cover the scheduled minute. Inserts include both projects and heartbeats. Active data parts are a snapshot after the grace period. Longer runs must check whether merges keep up.
- Cgroup v2 measurements cover the ClickHouse container while the traffic command runs, including client startup and trailing probes. Memory is an end reading. The four-second grace period and final reconciliation are outside that CPU interval.
- Two IDs per second per project were polled through the authenticated Go API every 100 ms with a five-second deadline and two concurrent lookups per project. Time starts at redirect dispatch. IDs still missing at two seconds count against visibility. The final check joins client, sender and physical rows by run, project and event ID.
- The demo was running on the same host. Separate Compose checks overlapped some short screens. The paired runs used project and event identity. Later checks also require the expected replica label and nonempty warmed searches.

**Final confirmation.** A fresh 60-second run at 100 ms (`bench-20261213T130115-259245-confirm`, seed 3) passed the stricter checks. All 6,000 Alpha and 600 Beta access IDs arrived once. All 240 sampled IDs appeared within two seconds. No requests started outside the interval. Maximum dispatch delay was 2.50 ms and Beta search p95 was 5.71 ms. ClickHouse recorded 390 inserts and 78 merges, with two active parts at inspection. This extra run is excluded from the paired comparison.

### Short overload checks

Each cell is **stored / offered Alpha access IDs** over 15 seconds. Each timer used fresh storage, then increasing rates on that stack. Beta stayed at 10 redirects/s and two searches/s. All 150 Beta access IDs arrived in each check.

| Timer | 10/s | 25/s | 50/s | 200/s |
| --- | ---: | ---: | ---: | ---: |
| 500 ms | 150 / 150 | 375 / 375 | 628 / 750 | 650 / 3,000 |
| 250 ms | 150 / 150 | 375 / 375 | 750 / 750 | 1,228 / 3,000 |
| 100 ms | 150 / 150 | 375 / 375 | 750 / 750 | 2,898 / 3,000 |

At 200/s with the new timer, **all 30 sampled Alpha IDs were visible within two seconds while 102 other IDs were rejected**. Sampling tells us about latency for those IDs. Reconciliation measures delivery across the run. At 10/s, the shorter timer cost 76 inserts versus 24 with the original timer for the same delivered load. The 100/s paired result is a tested point on this machine. These short checks cannot establish a sustainable maximum.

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

**Decision.** Prefer the 500-event cap for this sustained ingestion workload. It used 90% fewer inserts and all 240 sampled events for that setting met the two-second goal. The extra visibility delay matters for interactive use. The demo then used 50 events with a 500 ms timeout. The [subsequent redirect trials](#redirect-delivery-under-load) changed that timeout to 100 ms. This experiment bypasses the Go sender and cannot establish maximum throughput.

During a separate noisy-neighbor check, Alpha increased from 10 to 100 redirects per second. Beta continued at ten redirects and two searches per second. Its search p95 moved from 6.62 to 6.63 ms with zero errors in 120 searches per phase. That experiment only measured client behavior. It could miss rejected access logs. The revised comparison includes sender outcomes and stored IDs for each project.

## Reproduce the evidence

Use `make up` followed by `make traffic` for the incident. Use `make recovery` for outages, `make delivery` for redirect delivery and `make bench` for the synthetic comparison and its two redirect phases. Inspect the local reports referenced in the [runbook](runbook.md). The short overload checks are labeled separately.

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

## Shared shortener on Docker Desktop

**14 December 2026 · `make test-shared` · `demo-20261214-164653`**. The two customers ran the same local Linux image (ID prefix `47df4407c838`) with PostgreSQL 16 and Redis disabled. Docker Desktop hosted the original regression tests and the shortened delivery matrix in separate Compose projects during parts of this run. The image ID identifies the local build. A registry digest is still pending.

| Client evidence over 150 seconds | Alpha | Beta |
| --- | ---: | ---: |
| Redirect attempts | 1,500 | 1,500 |
| Edge-generated 503 responses | 120 | 0 |
| Distinct edge IDs in ClickHouse | 1,500 | 1,500 |
| Distinct application IDs in ClickHouse | 1,380 | 1,500 |
| Missing IDs or extra physical copies | 0 | 0 |

The [incident verifier](../integration/demo_test.go) compared the two sources independently. All 120 synthetic failures occurred before forwarding. The historical app counters showed zero 5xx errors and both database probes passed. In a separate real database outage, the edge and app reported the same request with different event IDs. Alpha's probe failed, then recovered. Beta's probe continued to pass.

ClickHouse recorded **139 completed writer inserts whose start time fell inside 150 seconds**, or **0.93/s**, including heartbeats. The one-second Vector timer and 500-event cap apply to each batch. Inserts can arrive faster at higher volume. This test averaged 20 client redirects/s across both customers. It cannot establish a capacity limit or a speedup over the higher-rate bundled-sender benchmark.

### Interrupting the collector

The [restart drill](../integration/shared_recovery_test.go) confirmed one baseline redirect and sent 200 more at 10/s while the driver stopped Vector, waited five seconds and started it again. All 201 redirects succeeded. After the bounded wait, ClickHouse contained 200 edge IDs and all 201 app IDs. The missing edge record was issued before the stop completed. All 58 requests issued while Vector was marked stopped and all 108 issued after restart had both records. No extra copies appeared.

The slowest visible record took about 8.2 seconds to be observed, including polling. One subsequent customer API lookup per source took 5.7 ms for the edge and 5.4 ms for the app. These individual lookups are not percentiles. An earlier restart trial had three records missing at the deadline. Counts vary with timing. The test requires fresh evidence after restart and reports gaps without claiming lossless recovery.

**Repeat on 15 December 2026** (local time, run `demo-20261214-170258` in UTC). The same Docker Desktop host and local image ran the shared checks alongside portions of the bundled demo and CI tests. All 5,880 expected access records again appeared exactly once. ClickHouse recorded 140 writer inserts in 150 seconds. In the separate restart drill all 201 redirects succeeded, but one edge record and one app record were still missing at the deadline. All 109 requests issued after restart had both records. This is why the restart test reports gaps separately from the check for resumed delivery.
