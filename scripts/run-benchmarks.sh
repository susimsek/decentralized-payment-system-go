#!/usr/bin/env bash
set -euo pipefail

project_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ -f "$project_dir/.env" ]]; then
  set -a
  source "$project_dir/.env"
  set +a
fi

k6_bin="${K6_BIN:-k6}"
base_url="${BASE_URL:-http://127.0.0.1:8080}"
journey_rates="${JOURNEY_RATES:-20 40 60}"
warmup_seconds="${WARMUP_SECONDS:-30}"
hold_seconds="${HOLD_SECONDS:-60}"
repetitions="${REPETITIONS:-3}"
k6_otel_output="${K6_OTEL_OUTPUT:-false}"
k6_otel_endpoint="${K6_OTEL_HTTP_EXPORTER_ENDPOINT:-127.0.0.1:4318}"
run_stamp="$(date -u +%Y%m%dT%H%M%SZ)"
run_id="${RUN_ID:-${run_stamp}_$$}"
results_root="${RESULTS_DIR:-$project_dir/results/$run_id}"
if ! [[ "$run_id" =~ ^[A-Za-z0-9._-]+$ ]]; then
  echo 'RUN_ID may contain only letters, digits, dot, underscore, and hyphen.' >&2
  exit 1
fi
if [[ "$results_root" != /* ]]; then
  results_root="$project_dir/$results_root"
fi
safe_api_origin="$(python3 -c 'import sys; from urllib.parse import urlsplit; p=urlsplit(sys.argv[1]); port=f":{p.port}" if p.port else ""; print("{}://{}{}".format(p.scheme, p.hostname or "unknown", port))' "$base_url")"
postgres_version="not-recorded"
if [[ -n "${DATABASE_URL:-}" ]] && command -v psql >/dev/null 2>&1; then
  postgres_version="$(psql "$DATABASE_URL" -X -A -t -c 'SHOW server_version' 2>/dev/null || echo unavailable)"
fi

if [[ -z "${API_KEY:-}" || "${#API_KEY}" -lt 32 ]]; then
  echo 'API_KEY must be configured and contain at least 32 characters.' >&2
  exit 1
fi
for rate in $journey_rates; do
  if ! [[ "$rate" =~ ^[1-9][0-9]*$ ]]; then
    echo "Invalid JOURNEY_RATES value: $rate" >&2
    exit 1
  fi
done
for name in WARMUP_SECONDS HOLD_SECONDS REPETITIONS; do
  value="${!name}"
  if ! [[ "$value" =~ ^[1-9][0-9]*$ ]]; then
    echo "$name must be a positive integer." >&2
    exit 1
  fi
done
if [[ "$k6_otel_output" != true && "$k6_otel_output" != false ]]; then
  echo 'K6_OTEL_OUTPUT must be true or false.' >&2
  exit 1
fi
if [[ -n "${APP_PID:-}" ]] && ! [[ "$APP_PID" =~ ^[1-9][0-9]*$ ]]; then
  echo 'APP_PID must be a positive process ID.' >&2
  exit 1
fi
if ! "$k6_bin" version | grep -q 'v2.4.0'; then
  echo 'This runner requires k6 v2.4.0.' >&2
  exit 1
fi
if ! curl --fail --silent --show-error "$base_url/readyz" >/dev/null; then
  echo "API readiness failed at $safe_api_origin/readyz; start the API and dependencies first." >&2
  exit 1
fi

host_cpu_count="$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo unknown)"
host_memory_bytes=unknown
if command -v sysctl >/dev/null 2>&1; then
  host_memory_bytes="$(sysctl -n hw.memsize 2>/dev/null || echo unknown)"
elif command -v free >/dev/null 2>&1; then
  host_memory_bytes="$(free -b 2>/dev/null | awk '/^Mem:/ {print $2; exit}')"
fi
mkdir -p "$results_root"
cat > "$results_root/environment.txt" <<EOF
started_utc=$(date -u +%Y-%m-%dT%H:%M:%SZ)
api_origin=$safe_api_origin
k6_version=$($k6_bin version)
go_version=$(go version 2>/dev/null || true)
git_revision=$(git -C "$project_dir" rev-parse HEAD 2>/dev/null || echo unknown)
postgres_server_version=$postgres_version
evm_node_version=${EVM_NODE_VERSION:-not-recorded}
evm_chain_id=${EVM_CHAIN_ID:-not-recorded}
evm_confirmations=${EVM_CONFIRMATIONS:-not-recorded}
evm_rpc_mode=${EVM_RPC_MODE:-not-recorded}
host_platform=$(uname -srm)
host_cpu_count=$host_cpu_count
host_memory_bytes=$host_memory_bytes
runner_enforces_resource_limits=false
app_resource_limit_config=${APP_CPUS:-not-set}:${APP_MEMORY:-not-set}
postgres_resource_limit_config=${POSTGRES_CPUS:-not-set}:${POSTGRES_MEMORY:-not-set}
k6_resource_limit_config=${K6_CPUS:-not-set}:${K6_MEMORY:-not-set}
resource_limit_note=limit configuration values are not applied by this host-process runner
db_pool_max_connections=${DB_POOL_MAX_CONNS:-32}
db_pool_max_idle_connections=${DB_POOL_MAX_IDLE_CONNS:-8}
db_connection_max_lifetime=${DB_CONN_MAX_LIFETIME:-30m}
app_pid_sampled=$([[ -n "${APP_PID:-}" ]] && echo true || echo false)
journey_rates=$journey_rates
warmup_seconds=$warmup_seconds
hold_seconds=$hold_seconds
repetitions=$repetitions
k6_otel_output=$k6_otel_output
chain_submission_included=false
database_reset=false
EOF
printf 'rate\tphase\trepetition\texit_code\tresult_dir\n' > "$results_root/runs.tsv"

run_phase() {
  local rate="$1" phase="$2" duration="$3" repetition="$4"
  local candidate_id="${run_id}-${rate}-${phase}-${repetition}"
  local output_dir="$results_root/$candidate_id"
  local -a k6_args=(run "$project_dir/load/k6/payment-intent.js")
  if [[ "$k6_otel_output" == true ]]; then
    k6_args=(run --out opentelemetry "$project_dir/load/k6/payment-intent.js")
  elif [[ "$k6_otel_output" != false ]]; then
    echo 'K6_OTEL_OUTPUT must be true or false.' >&2
    return 2
  fi
  mkdir -p "$output_dir"
  printf 'timestamp_utc\tk6_cpu_percent\tk6_rss_kib\tapp_cpu_percent\tapp_rss_kib\tpostgres_active_connections\tpostgres_connections\n' > "$output_dir/resource-samples.tsv"
  set +e
  BASE_URL="$base_url" API_KEY="$API_KEY" RUN_ID="$candidate_id" RUN_PHASE="$phase" \
    JOURNEYS_PER_SEC="$rate" HOLD_SECONDS="$duration" WARMUP_SECONDS="$duration" \
    RESULTS_DIR="$output_dir" K6_OTEL_SERVICE_NAME=k6-payment-intent K6_OTEL_METRIC_PREFIX=k6_ \
    K6_OTEL_EXPORTER_PROTOCOL=http/protobuf K6_OTEL_HTTP_EXPORTER_ENDPOINT="$k6_otel_endpoint" \
    "$k6_bin" "${k6_args[@]}" > "$output_dir/k6.log" 2>&1 &
  local k6_pid=$!
  (
    while kill -0 "$k6_pid" 2>/dev/null; do
      sample_time="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
      app_cpu='-'
      app_rss='-'
      k6_cpu='-'
      k6_rss='-'
      db_active='-'
      db_total='-'
      k6_sample="$(ps -p "$k6_pid" -o %cpu= -o rss= 2>/dev/null || true)"
      if [[ -n "$k6_sample" ]]; then
        read -r k6_cpu k6_rss <<< "$k6_sample"
      fi
      if [[ -n "${APP_PID:-}" ]]; then
        app_sample="$(ps -p "$APP_PID" -o %cpu= -o rss= 2>/dev/null || true)"
        if [[ -n "$app_sample" ]]; then
          read -r app_cpu app_rss <<< "$app_sample"
        fi
      fi
      if [[ -n "${DATABASE_URL:-}" ]] && command -v psql >/dev/null 2>&1; then
        db_state="$(psql "$DATABASE_URL" -X -A -t -c "SELECT count(*) FILTER (WHERE state = 'active'), count(*) FROM pg_stat_activity WHERE datname = current_database()" 2>/dev/null || true)"
        if [[ -n "$db_state" ]]; then
          IFS='|' read -r db_active db_total <<< "$db_state"
        fi
      fi
      printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$sample_time" "${k6_cpu:--}" "${k6_rss:--}" "${app_cpu:--}" "${app_rss:--}" "$db_active" "$db_total" >> "$output_dir/resource-samples.tsv"
      sleep 1
    done
  ) &
  local sampler_pid=$!
  wait "$k6_pid"
  local exit_code=$?
  wait "$sampler_pid" || true
  set -e
  printf '%s\t%s\t%s\t%s\t%s\n' "$rate" "$phase" "$repetition" "$exit_code" "$candidate_id" >> "$results_root/runs.tsv"
  if [[ "$exit_code" -ne 0 ]]; then
    echo "k6 $phase failed at $rate journeys/s, repetition $repetition; see $output_dir/k6.log" >&2
    return "$exit_code"
  fi
}

for rate in $journey_rates; do
  run_phase "$rate" warmup "$warmup_seconds" 0
  for repetition in $(seq 1 "$repetitions"); do
    run_phase "$rate" measure "$hold_seconds" "$repetition"
  done
done

echo "Benchmark artifacts: $results_root"
