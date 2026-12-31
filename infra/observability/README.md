# Observability

The API exports traces, metrics, and structured logs over OTLP/HTTP. The Compose configuration can start Grafana OTel LGTM for local inspection. Fiber middleware creates HTTP server spans and metrics; Go runtime instrumentation exports runtime metrics. PostgreSQL is opened through `otelsql` and supplied to GORM, so SQL operations produce database spans and `database/sql` pool statistics are exported as metrics. GORM's own SQL logger is silent.

## Environment

`OTEL_EXPORTER_OTLP_ENDPOINT` defaults to `http://127.0.0.1:4318`. `OTEL_SERVICE_NAME` defaults to `decentralized-payment-api`. Trace sampling follows `OTEL_TRACES_SAMPLER` and `OTEL_TRACES_SAMPLER_ARG`; the defaults are `parentbased_traceidratio` and `1.0`. Set the same sampling variables for runs being compared.

## Dashboards

The provisioned **Decentralized Payment - Go Fiber** dashboard shows HTTP rate and latency, payment state transitions, reconciliation outcomes, reconciliation processing duration, database pool utilization/waits, and process resources. The **k6 Load Test** dashboard shows client request rate, intent-journey p95, success ratio, and dropped journeys. Compose mounts both dashboards and their provisioning configuration into Grafana.

The local Prometheus rule `PaymentFinalizedCheckpointFrozen` reports a durable checkpoint freeze independently of payment traffic. `PaymentRPCProviderDisagreement` fires when reconciliation reports conflicting provider evidence; `PaymentReceiptUnresolved` warns after recurring unresolved observations for 15 minutes. These aggregate outcomes do not identify a particular payment. View them in Prometheus; notification delivery requires a separately configured Alertmanager.

Payment IDs, wallet addresses, transaction hashes, and RPC credentials must not become metric labels or log fields. They create unbounded cardinality or expose sensitive context. SQL spans carry operation-level database telemetry but must not include bound values or connection strings. Use Tempo traces and carefully scoped logs for incident investigation; do not emit credentials or provider payloads.

The k6 intent workload measures API/database capacity and explicitly excludes transaction submission and chain confirmation. A future local-EVM end-to-end scenario must have its own dashboard/run metadata. Public-chain confirmation latency is a separate operational observation and must not be presented as application throughput.
