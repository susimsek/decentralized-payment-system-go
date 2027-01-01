# k6 workload

`payment-intent.js` measures the HTTP and PostgreSQL path for creating a payment intent, replaying the same idempotency key, and reading the resulting intent. It deliberately does not submit a transaction: this workload measures API service capacity without mixing it with variable EVM RPC inclusion or confirmation time.

The scenario uses an open `constant-arrival-rate` workload. `JOURNEYS_PER_SEC` is scheduled journeys per second; one successful journey issues three HTTP requests. Defaults are 20 journeys/s and 60 seconds. A warm-up can be run separately with `RUN_PHASE=warmup` and `WARMUP_SECONDS=30`; measured repetitions should use the same workload and resources. The script gates request failures, journey success, journey p95/p99, and dropped iterations. Inspect generator CPU and dropped iterations before attributing a missed rate to the application. Each operation also records its own duration trend and success rate (`request_01_create_intent`, `request_02_idempotent_replay`, and `request_03_read_intent`, each with `_duration` and `_success` suffixes). These metrics use the bounded phase tag and make per-operation latency and correctness visible in the summary and OTLP output.

Set `API_KEY` to a provisioned account key with `payments.write` permission for the service mode. `PAYER_ADDRESS`, `RECIPIENT_ADDRESS`, and `AMOUNT_WEI` default to fixed syntactically valid fixture values. The recipient must be the active treasury for the account and mode; register it with a wallet ownership proof before running the workload. No transaction is signed or sent by this scenario. Every iteration has a unique idempotency key; the replay within that iteration uses the same request payload and key.

Example against an already-running local API:

```sh
RUN_ID=local-001 RUN_PHASE=measure API_KEY="$API_KEY" \
  BASE_URL=http://127.0.0.1:8080 JOURNEYS_PER_SEC=20 HOLD_SECONDS=60 \
  k6 run load/k6/payment-intent.js
```

The script writes `summary.json` and `run-metadata.json` under `results/<RUN_ID>/`. It records that chain submission is excluded. Test a local EVM transaction lifecycle separately and label that measurement with its RPC fixture and confirmation policy; do not compare public-network confirmation latency with this HTTP throughput result.

For live Grafana metrics, run k6 with `--out opentelemetry` and set `K6_OTEL_SERVICE_NAME=k6-payment-intent`, `K6_OTEL_METRIC_PREFIX=k6_`, `K6_OTEL_EXPORTER_PROTOCOL=http/protobuf`, and `K6_OTEL_HTTP_EXPORTER_ENDPOINT` to the OTLP/HTTP endpoint. Use the same export setting for runs being compared because exporting adds load-generator work.
