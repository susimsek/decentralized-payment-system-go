# Scripts and local benchmark

## Prerequisites

- Go version pinned in `go.mod` and CI
- PostgreSQL with the project migration applied
- Two independent EVM JSON-RPC endpoints with the configured chain ID and finalized block support
- k6 v2.4.0, `curl`, and Python 3
- A provisioned account API key with `payments.write` permission, supplied to k6 as `API_KEY`
- Grafana OTel LGTM if exporting and reviewing telemetry locally

## Apply the schema and run the API

Migrations are explicit. `migrate.sh` applies both SQL files once to an empty project database. Existing databases are not updated automatically when the initial scripts change; the current application requires a database initialized with the current scripts. The scripts do not drop, reset, or seed payment data.

```sh
set -a
source .env
set +a
./scripts/migrate.sh
go run ./cmd/payment-admin -name example-merchant
# Save the displayed secret key securely for API requests and k6.
./scripts/run-local.sh
```

`run-local.sh` only starts the API; PostgreSQL and both EVM endpoints must already be available.

## Run the k6 sweep

Keep an API instance and disposable benchmark database running. The runner checks readiness, records environment and run metadata, performs one warm-up per journey rate, then repeats measured runs. It never resets database data and does not broadcast chain transactions.

```sh
./scripts/run-benchmarks.sh
```

Defaults are journey rates 20, 40, and 60 per second; 30-second warm-up; three 60-second measured repetitions per rate. Override with `JOURNEY_RATES`, `WARMUP_SECONDS`, `HOLD_SECONDS`, `REPETITIONS`, `BASE_URL`, `K6_BIN`, and `RESULTS_DIR`. The runner requires k6 v2.4.0. Set `K6_OTEL_OUTPUT=true` and configure `K6_OTEL_HTTP_EXPORTER_ENDPOINT` to export k6 metrics; use the same setting for every run being compared.

Each run directory contains k6's `summary.json`, `run-metadata.json`, `k6.log`, and one-second resource samples. The sweep directory contains `environment.txt` and `runs.tsv`. Metadata records non-secret chain and database versions/settings, host platform and memory, pool settings, and configured resource hints; it never records `DATABASE_URL`, either EVM RPC URL, or `API_KEY`. The runner executes host processes and does not enforce CPU or memory limits; the environment file says so even when Compose limit variables are present. Set `APP_PID` to the running API process ID to sample its CPU and RSS. The runner samples k6 process CPU and RSS automatically. When `DATABASE_URL` and `psql` are available, it also samples PostgreSQL active/total connections. PostgreSQL samples add query overhead, so keep the sampling approach consistent between runs. `ps` CPU percentage is the host tool's process estimate, not a precise interval utilization measurement. Results are local artifacts ignored by Git. Inspect generator resources and `dropped_iterations` before attributing an offered-load shortfall to the service.

## Workload limits

The measured journey creates an intent, replays the same idempotency key and parameters, then reads the payment. It deliberately excludes transaction submission and receipt confirmation. This measures API and PostgreSQL behavior without mixing variable chain inclusion or finality. A transaction-attachment benchmark needs a dedicated pool of unique local-chain transaction fixtures and is not included yet.
