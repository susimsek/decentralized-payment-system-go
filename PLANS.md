# Project Plan

## Current status

The standalone Go MVP foundation is implemented: payment-intent API, PostgreSQL persistence and migration, non-custodial native-transfer validation, receipt reconciliation, RFC 9457/localized errors, OTLP telemetry, k6 intent workload, CI, Compose, and Helm. The local unit suite passes at 92.3% coverage, including `cmd/payment-api/main.go`, using mocks and fakes only; it does not start PostgreSQL or EVM services.

SonarCloud analysis of commit `bc05c2b` reports 91% coverage, zero bugs, vulnerabilities, code smells, and security hotspots, and a passing quality gate. The same commit passed CI, including amd64 and arm64 image builds and Docker Hub publication. Later commits require their own CI and analysis results. No public-network transaction or load benchmark has been run.

## Next steps

Completed items are retained alongside the remaining work for context.

### Product and API

- [x] Create the standalone Go module and `cmd` / `internal` package layout.
- [x] Add `AGENTS.md`, `GOALS.md`, and a project-local payment-specific Code Quality skill.
- [x] Add validated application, EVM, database-pool, and API-key configuration.
- [x] Add Fiber/Huma typed operations, generated OpenAPI, API-key boundary, health endpoints, and RFC 9457 errors with English/Turkish messages.
- [x] Add PostgreSQL payment/status-history schema and explicit migration workflow.
- [x] Add idempotent payment creation, integer amount validation, and client transaction validation.
- [x] Add bounded receipt reconciliation, confirmation policy, append-only status events, and reorg state handling.
- [ ] Add payment-intent expiry and verify expiry before transaction attachment.
- [ ] Define merchant/user-scoped authentication and authorization beyond the MVP service API key.
- [x] Add focused tests for idempotency, input validation, transaction attachment, reconciliation, and localized Problem Details.
- [x] Cover application code to at least 90% with in-memory fakes and mocks, including `cmd/payment-api/main.go`; exclude only the k6 workload script from Sonar coverage; do not add integration tests.
- [ ] Verify generated OpenAPI responses and all route/status/media-type behavior against a running service.

### Quality and operations

- [x] Add formatting, Go tests with coverage, `go vet`, pinned golangci-lint, and SonarCloud quality-gate workflow configuration.
- [x] Provision the SonarCloud project and verify its first quality-gate result.
- [x] Confirm a main SonarCloud analysis reports at least 90% coverage and zero open issues.
- [x] Add OTLP traces, metrics, and logs, Fiber instrumentation, payment reconciliation metrics, and API/k6 dashboards.
- [ ] Verify live telemetry delivery and dashboards against a running local LGTM stack.
- [x] Add `.env.example`, versioned SQL migration, and local run/migration scripts without database reset behavior.
- [x] Add a minimal non-root container and multi-architecture CI build/configuration checks.
- [x] Verify the image build and smoke check in CI; automated tests remain unit-only and do not start database or EVM services.
- [x] Add optional Compose profiles for PostgreSQL, exporter, LGTM, API, and k6.
- [ ] Manually verify Compose readiness and telemetry when local operational validation is requested; do not add an integration-test suite.
- [x] Add Helm values, secret references, probes, resources, autoscaling/ingress options, and packaged optional k6 Job.
- [x] Validate Helm lint and rendered default/k6/ingress/HPA configurations.
- [ ] Verify the chart on a disposable Kubernetes cluster and configure persistent k6 result storage if needed.

### Benchmark and release

- [x] Add a payment-intent k6 journey with idempotency replay, status read, thresholds, warm-up/measurement phases, metadata, and a sweep runner.
- [x] Keep the current k6 journey explicitly separate from transaction submission and chain finality.
- [ ] Add a local-EVM transaction-attachment workload with a safe pool of unique matching transaction fixtures.
- [ ] Run a requested benchmark and publish results only with complete environment, workload, resource, and fixture metadata.
- [x] Confirm Docker Hub credentials and publish the multi-architecture image through CI.

## Constraints

- Preserve `.env`, local payment data, results, and observability data. Do not reset or seed a database containing user payment data.
- Keep automated tests at the unit level with fakes and mocks; do not start PostgreSQL or EVM services for tests.
- Run k6 only when requested and record the workload, chain fixture, and environment.
- Keep the service non-custodial: it must not store private keys, sign, or broadcast transactions.
