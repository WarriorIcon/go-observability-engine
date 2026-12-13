#!/usr/bin/env bash
# Run the stack on the VM and check which links and incident data survive host replacement.
set -euo pipefail
action=${1:?expected up, before, drain, after or credentials}
root=/srv/goobs
device=/dev/disk/by-id/google-goobs-data
[[ $EUID == 0 && -b "$device" ]] && mountpoint -q "$root" || exit 1
[[ "$(findmnt -nr -o MAJ:MIN -M "$root")" == "$(lsblk -dnro MAJ:MIN "$device")" ]]
[[ $(blkid -s UUID -o value "$device") == "$(< "$root/volume-id")" ]]
cd "$root/lab"
[[ -s .lab/demo/settings.env ]]
for dir in pg-alpha pg-beta logs metrics; do
  [[ -d "$root/$dir" ]]
  if [[ -f "$root/initialized" && -z "$(ls -A "$root/$dir")" ]]; then
    echo "Empty retained directory $dir. Stopping before database initialization." >&2
    exit 1
  fi
done
source zarf/scripts/common.sh demo
source zarf/scripts/vm-runtime.sh
dc() {
  docker compose --env-file "$settings" -p "$COMPOSE_PROJECT_NAME" \
    -f zarf/compose/compose.yaml -f zarf/gcp/volumes.yaml "$@"
}

check_link() {
  local ip result
  ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$(dc ps -q url-shortener-alpha)")
  result=$(curl -s --max-time 3 -o /dev/null -w '%{http_code} %{redirect_url}' "http://$ip:8080/r/$(< "$root/code")")
  [[ "$result" == '307 https://example.com/alpha' ]]
  echo "Original link verified."
}

case "$action" in
  up)
    build
    start_workload
    date +%s > "$root/workload-ready-at"
    start_observability
    verify Ready
    touch "$root/initialized"
    date +%s > "$root/ready-at"
    ;;
  before)
    traffic demo -run-id cloud-before
    dc exec -T postgres-alpha psql -U postgres -d shortener -Atqc \
      "SELECT code FROM links WHERE destination='https://example.com/alpha' LIMIT 1" > "$root/code"
    check_link
    verify Demo -demo-id cloud-before
    cp "$lab_dir/reports/cloud-before-verified.json" "$root/before.json"
    ;;
  drain)
    date +%s > "$root/stopped-at"
    stop_workload
    for service in url-shortener-alpha url-shortener-beta; do
      [[ $(docker inspect -f '{{.State.ExitCode}}' "$(dc ps -aq "$service")") == 0 ]]
    done
    dc down -t 60
    sync
    ;;
  after)
    [[ $(< "$root/ready-at") -gt $(< "$root/stopped-at") ]]
    check_link
    verify Demo -demo-id cloud-before
    cp "$lab_dir/reports/cloud-before-verified.json" "$root/after.json"
    verify Smoke
    echo "Interruption through shortener readiness: $(( $(< "$root/workload-ready-at") - $(< "$root/stopped-at") )) s"
    echo "Interruption through fresh telemetry readiness: $(( $(< "$root/ready-at") - $(< "$root/stopped-at") )) s"
    ;;
  credentials) credentials ;;
  *) exit 2 ;;
esac
