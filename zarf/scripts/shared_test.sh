#!/usr/bin/env bash
# Prove one local image can produce independent edge and app evidence under real failures.
[[ $scope == shared-test && $COMPOSE_PROJECT_NAME == goobs-shared-test ]] || exit 2
exec 9>"$lab_dir/test.lock"
flock -n 9 || { echo "Shared test project is busy." >&2; exit 1; }
cleanup_shared() {
  dc down --volumes --remove-orphans
}
trap cleanup_shared EXIT
cleanup_shared
build
start_workload
first_candidate=$candidate
[[ -z $(dc ps -aq vector clickhouse) ]]
verify SharedCollectorDown
# Repeated startup must preserve existing links and use the exact same app build.
count_links() { dc exec -T postgres-alpha psql -U postgres -d shortener -Atqc "SELECT count(*) FROM links"; }
before=$(count_links)
[[ $before -gt 0 ]]
start_workload
[[ $candidate == "$first_candidate" ]] || { echo "Shortener image changed between starts." >&2; exit 1; }
[[ $(count_links) == "$before" ]]
start_observability grafana
verify SharedSmoke
for project in alpha beta; do
  privileges=$(dc exec -T "postgres-$project" psql -U postgres -d shortener -Atqc \
    "SELECT has_table_privilege('probe','links','SELECT'),has_table_privilege('app','links','INSERT'),has_table_privilege('app','links','DELETE')")
  [[ $privileges == 'f|t|f' ]] || { echo "Unexpected PostgreSQL grants for $project." >&2; exit 1; }
done
run_traffic

# Force a real DB failure without disturbing Beta or using a cached response.
dc stop postgres-alpha
verify SharedDatabaseDown
dc up -d --wait --wait-timeout 60 postgres-alpha
verify SharedDatabaseRecovered

# Sample both streams while Docker briefly loses its log destination.
for phase in ready stopped resumed; do
  rm -f -- "$lab_dir/reports/collector-$phase"
done
verify SharedCollectorLoad -test.timeout=90s &
checker=$!
until [[ -f $lab_dir/reports/collector-ready ]]; do
  kill -0 "$checker" 2>/dev/null || { wait "$checker"; exit 1; }
  sleep .1
done
dc stop -t 3 vector
touch "$lab_dir/reports/collector-stopped"
sleep 5
dc start vector
touch "$lab_dir/reports/collector-resumed"
wait "$checker"
echo "Shared workload checks passed. Local image $candidate"
