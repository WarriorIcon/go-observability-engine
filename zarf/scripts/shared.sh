#!/usr/bin/env bash
# Set up the optional local image with separate volumes, ports and generated secrets.
: "${SHORTENER_IMAGE:?Use make up SHORTENER_IMAGE=go-url-shortener:local}"
export SHORTENER_IMAGE
export FORWARD_PORT=24225
if [[ $scope == shared-test ]]; then
  export FORWARD_PORT=24226 ALPHA_WEB_PORT=18087 BETA_WEB_PORT=18088 GRAFANA_PORT=13001
  export GRAFANA_DASHBOARD_URL=http://127.0.0.1:13001/d/engine/engine
fi
compose_options+=(-f zarf/compose/shared.yaml)
# Apply the browser overlay last so both stacks have exactly the same public endpoints.
compose_options+=(-f zarf/compose/local.yaml --profile ops)

prepare_image() {
  local key value
  candidate=$(docker image inspect --format '{{.Id}}' "$SHORTENER_IMAGE") || {
    echo "Local shortener image unavailable. Use make up for the self-contained demo." >&2
    return 1
  }
  echo "Shared shortener image $candidate"
  mkdir -p "$lab_dir/secrets"
  chmod 700 "$lab_dir/secrets"
  # Non-root app containers must read the mounted file, never the enclosing directory.
  while IFS='=' read -r key value; do
    case "$key" in
      ALPHA_ADMIN|BETA_ADMIN|ALPHA_APP|BETA_APP)
        [[ $value =~ ^[a-f0-9]{48}$ ]] || return 1
        if [[ -f $lab_dir/secrets/$key ]] && [[ $(<"$lab_dir/secrets/$key") == "$value" ]]; then
          continue
        fi
        printf '%s' "$value" > "$lab_dir/secrets/$key.new"
        chmod 444 "$lab_dir/secrets/$key.new"
        mv "$lab_dir/secrets/$key.new" "$lab_dir/secrets/$key"
        ;;
    esac
  done < "$settings"
  if [[ $scope == shared ]]; then
    printf '%s\n' "$SHORTENER_IMAGE" > "$lab_dir/image"
  fi
}

start_workload() {
  local project
  prepare_image || return 1
  dc up -d --wait --wait-timeout 120 postgres-alpha postgres-beta || return 1
  for project in alpha beta; do
    dc run --rm -T --no-deps "migrate-$project" || return 1
  done
  dc up -d --wait --wait-timeout 120 url-shortener-alpha url-shortener-beta || return 1
  for project in alpha beta; do
    [[ $(docker inspect --format '{{.Image}}' "$(dc ps -q "app-$project")") == "$candidate" ]] || {
      echo "Image changed during startup. Retry with a stable image." >&2
      return 1
    }
  done
}

stop_workload() {
  dc stop -t 20 url-shortener-alpha url-shortener-beta
  dc stop -t 25 app-alpha app-beta
}
