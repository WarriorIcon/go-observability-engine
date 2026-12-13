#!/usr/bin/env bash
# Measure two real shorteners, sample log visibility and reconcile physical rows after each trial.
# Sourced by bench.sh inside the disposable goobs-bench project.

delivery_start() {
  local ms=$1
  bench_reset
  export BATCH_EVENTS=50
  printf -v BATCH_SECONDS '0.%03d' "$ms"
  export BATCH_SECONDS
  start
  bench_wait_vector
  traffic drive -run-id "$2-warm" -duration "$warm"s > /dev/null
  sleep 2
}

sink_usage() {
  # cgroup v2 accounts for all ClickHouse threads. Keep non-Linux hosts usable.
  dc exec -T clickhouse sh -c '
    if test -r /sys/fs/cgroup/cpu.stat && test -r /sys/fs/cgroup/memory.current && grep -q "^usage_usec " /sys/fs/cgroup/cpu.stat; then
      grep "^usage_usec " /sys/fs/cgroup/cpu.stat | cut -d " " -f 2
      cat /sys/fs/cgroup/memory.current
    else echo unavailable; fi'
}

delivery_trial() {
  local trial=$1 rate=$2 ms=$3 seconds=$4 seed=$5 project
  local path="$lab_dir/reports/$trial"
  echo "Delivery $trial: $rate Alpha/s, 10 Beta/s, 2 Beta searches/s, flush $ms ms, $seconds seconds"
  sink_usage > "$path-usage-before.txt"
  traffic drive -run-id "$trial" -duration "$seconds"s -rps "$rate" \
    -beta-rps 10 -beta-search-rps 2 -sample-delivery -seed "$seed" -allow-errors > /dev/null
  sink_usage > "$path-usage-after.txt"
  # Snapshot after the final probe plus four seconds. Unsettled outcomes fail the profile.
  sleep 4
  for project in alpha beta; do
    dc exec -T "url-shortener-$project" wget -qO- http://127.0.0.1:8080/metrics > "$path-$project.prom"
  done
  verify Delivery -test.v=false -bench-id "$trial" -delivery-rate "$rate" -delivery-seconds "$seconds" -delivery-flush "$ms"
}

delivery_matrix() {
  local ms rate round run screen=15
  local -a order=(500 250 100)
  if [[ "$quick" == true ]]; then screen=3; fi
  # Main comparison, repeated on fresh storage in reverse order.
  for round in 1 2; do
    if [[ "$round" == 2 ]]; then order=(100 250 500); fi
    for ms in "${order[@]}"; do
      run="$series-r$round-$ms"
      delivery_start "$ms" "$run"
      delivery_trial "$run" 100 "$ms" "$duration" "$round"
    done
  done
  # Short screens describe overload behavior only. Each timeout gets a fresh stack.
  for ms in 500 250 100; do
    run="$series-s$ms"
    delivery_start "$ms" "$run"
    for rate in 10 25 50 200; do
      delivery_trial "$run-$rate" "$rate" "$ms" "$screen" 1
    done
  done
}
