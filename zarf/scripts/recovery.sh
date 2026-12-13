#!/usr/bin/env bash
# Interrupt the database, probes and stores in the recovery stack and verify what survives.
[[ ${scope:-} == recovery && ${COMPOSE_PROJECT_NAME:-} == goobs-recovery &&
   ${VM_SCRAPE_FILE:-} == "$PWD/.lab/recovery/scrape.yml" ]] || {
  echo "Recovery requires its own Compose project and scrape file." >&2
  exit 2
}
recovery_dir="$lab_dir/reports"
recovery_id="recovery-$(date +%s)-$$"
quick=${LAB_QUICK:-0}
run_check() {
  verify Recovery -recovery-id "$1" -recovery-phase "$2" -recovery-quick="$quick"
}
restore_recovery() {
  local status=$?
  trap - EXIT INT TERM
  set +e
  if [[ -n "$(dc ps -q --status paused clickhouse)" ]]; then
    dc unpause clickhouse
  fi
  if ! cmp -s zarf/compose/victoria/scrape.yml "$VM_SCRAPE_FILE"; then
    cat zarf/compose/victoria/scrape.yml > "$VM_SCRAPE_FILE"
    run_check "$recovery_id" reload
  fi
  # Leave the separate demo untouched. Keep the recovery volumes and reports.
  stop_workload || status=1
  dc down || status=1
  exit "$status"
}
trap restore_recovery EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# File handshakes ensure the checker is already running when a short fault starts.
wait_signal() {
  local path=$1 child=$2 deadline=$((SECONDS + 100))
  until [[ -s "$path" ]]; do
    if ! kill -0 "$child" 2>/dev/null || (( SECONDS > deadline )); then
      echo "Missing recovery signal: $path" >&2
      return 1
    fi
    sleep .1
  done
}
pg_epoch() {
  dc exec -T postgres-alpha psql -U postgres -d shortener -Atqc 'SELECT extract(epoch FROM pg_postmaster_start_time())'
}
echo "Testing Alpha's database and a separately interrupted probe"
before=$(pg_epoch)
run_check "$recovery_id" database &
watcher=$!
wait_signal "$recovery_dir/$recovery_id.db-ready" "$watcher"
dc stop -t 5 postgres-alpha
wait_signal "$recovery_dir/$recovery_id.db-failed" "$watcher"
dc up -d --no-deps --force-recreate --wait --wait-timeout 60 postgres-alpha
after=$(pg_epoch)
[[ -n "$before" && -n "$after" && "$before" != "$after" ]]
printf '{"before":%s,"after":%s}\n' "$before" "$after" > "$recovery_dir/$recovery_id.postmaster.json"
wait "$watcher"

# Preserve the bind mount's inode. Change only the Alpha exporter scrape target.
sed 's/vector:9598/vector:9597/' zarf/compose/victoria/scrape.yml > "$VM_SCRAPE_FILE"
run_check "$recovery_id" probe-off
cat zarf/compose/victoria/scrape.yml > "$VM_SCRAPE_FILE"
run_check "$recovery_id" probe-on

echo "Checking missing metrics and then both stores"
dc stop -t 10 victoriametrics
run_check "$recovery_id" metrics-down
dc pause clickhouse
run_check "$recovery_id" both-down
dc unpause clickhouse
dc start victoriametrics
verify Ready

for seconds in 3 10; do
  id="$recovery_id-${seconds}s"
  echo "Stalling log storage for ${seconds}s"
  duration=$((seconds + 55))
  if [[ "$quick" == 1 ]]; then duration=$((seconds + 27)); fi
  traffic drive -run-id "$id" -duration "${duration}s" -fault-every 5 &
  generator=$!
  wait_signal "$recovery_dir/$id.ndjson" "$generator"
  # Wait for a completed scrape and the incident API's 10-second live delay.
  sleep 17
  run_check "$id" watch &
  watcher=$!
  wait_signal "$recovery_dir/$id.watch-ready" "$watcher"
  dc pause clickhouse
  echo paused > "$recovery_dir/$id.paused"
  date -u +%FT%T.%NZ > "$recovery_dir/$id.start"
  sleep "$seconds"
  date -u +%FT%T.%NZ > "$recovery_dir/$id.end"
  dc unpause clickhouse
  echo resumed > "$recovery_dir/$id.resumed"
  wait "$watcher"
  wait "$generator"
  run_check "$id" reconcile
done
echo "Recovery reports: $recovery_dir/$recovery_id*"
