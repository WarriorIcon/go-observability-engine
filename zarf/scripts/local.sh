#!/usr/bin/env bash
# Configure the interactive local stack and print its browser entry points.
export ALPHA_WEB_PORT=18084 BETA_WEB_PORT=18085
export GRAFANA_DASHBOARD_URL=http://127.0.0.1:13000/d/engine/engine
if [[ $scope == demo ]]; then compose_options=(-f zarf/compose/local.yaml --profile ops); fi

show_shorteners() {
  cat <<EOF

Go Observability Engine

  URL shorteners
    Alpha           http://127.0.0.1:$ALPHA_WEB_PORT/
    Beta            http://127.0.0.1:$BETA_WEB_PORT/
EOF
}

show_observability() {
  cat <<EOF

  Customer incident dashboards
    Alpha  (alice)  $base/projects/alpha/incident?service=shortener
    Beta   (ben)    $base/projects/beta/incident?service=shortener

  Internal operations
    Grafana (admin) $GRAFANA_DASHBOARD_URL

  Customer incident reports (JSON for scripts and integrations)
    Alpha  (alice)  $base/v1/projects/alpha/incident?service=shortener
    Beta   (ben)    $base/v1/projects/beta/incident?service=shortener

  Use a private window for Beta to keep the two logins separate.
EOF
}

show_links() {
  show_shorteners
  show_observability
}

start_local() {
  build || return 1
  start_workload || return 1
  echo "Both URL shorteners passed their database readiness checks."
  show_shorteners
  if ! start_observability grafana; then
    echo "Observability startup failed. The shorteners are running, but logs may be lost." >&2
    echo "Check make status and retry make up before running make traffic." >&2
    return 1
  fi
  echo "Observability services started. A full minute of data may still be collecting."
  show_observability
  if [[ -t 1 && -z ${CI:-} && ${SHOW_PASSWORDS:-1} == 1 ]]; then
    echo
    credentials
  else
    echo "  Run make credentials privately to see the three passwords."
  fi
  echo
  echo "  Run make traffic to simulate an incident. It waits for the first full minute."
  echo "  make links shows these URLs again. make down stops the stack and keeps its data."
}

# Command-line Make variables arrive as environment values. Keep each as one argument.
custom_traffic() {
  local key
  local -a args=()
  for key in REQUESTS RPS FAULT_EVERY; do
    if [[ -v "$key" && ! ${!key} =~ ^(0|[1-9][0-9]*)$ ]]; then
      echo "Use whole numbers without commas, e.g. make traffic REQUESTS=100000 RPS=200." >&2
      return 2
    fi
  done
  if [[ -v REQUESTS ]]; then args+=(-requests "$REQUESTS"); fi
  if [[ -v RPS ]]; then args+=(-rps "$RPS"); fi
  if [[ -v FAULT_EVERY ]]; then args+=(-fault-every "$FAULT_EVERY"); fi
  echo "Custom run. Dashboards may still be collecting the first minute."
  traffic load "${args[@]}" || return 1
  echo "Client results only. Use make delivery for an isolated log delivery check."
}

run_traffic() {
  local running required service id
  running=$(dc ps --services --status running)
  required=$(dc config --services)
  while read -r service; do
    if ! grep -Fqx "$service" <<< "$running"; then
      echo "$service is not running. Run make up first." >&2
      return 1
    fi
  done <<< "$required"
  for service in url-shortener-alpha url-shortener-beta; do
    if ! dc port "$service" 8081 >/dev/null 2>&1; then
      echo "The running $service is missing its browser port. Run make up to update it." >&2
      return 1
    fi
  done
  if [[ ${action:-traffic} == traffic && ( -v REQUESTS || -v RPS || -v FAULT_EVERY ) ]]; then
    custom_traffic
    return
  fi
  echo "Checking both dashboards. A new stack needs about 85 seconds of observations."
  verify Ready
  id="demo-$(date -u +%Y%m%d-%H%M%S)"
  echo "Sending traffic for 150 seconds. Alpha returns a 503 on every fifth redirect from 30s to 90s."
  echo "Run make links in a second terminal to find the dashboards. Alpha updates every 5 seconds. Open a minute with 5xx errors to replay it."
  # Keep raw client output in the private reports directory. Failures still reach stderr.
  traffic demo -run-id "$id" > "$lab_dir/reports/$id-client.log"
  echo "Verifying both projects and checking stored events..."
  verify Demo -test.v=false -demo-id "$id"
}
