# Project Plan

## Current status

The standalone Go MVP foundation is implemented: payment-intent API, PostgreSQL persistence and migration, non-custodial native-transfer validation, receipt reconciliation, RFC 9457/localized errors, OTLP telemetry, k6 intent workload, CI, Compose, and Helm. Code is buildable and focused service/controller tests are present.

The project has not been connected to a disposable PostgreSQL/local-EVM stack for end-to-end verification. No public-network transaction or load benchmark has been run. SonarCloud project provisioning and Docker execution are also unverified locally.

## Product and API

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
- [ ] Add disposable PostgreSQL and local-EVM integration tests for SQL constraints, concurrent attachment, receipts, and reorgs.
- [ ] Verify generated OpenAPI responses and all route/status/media-type behavior against a running service.

## Quality and operations

- [x] Add formatting, Go tests with coverage, `go vet`, pinned golangci-lint, and SonarCloud quality-gate workflow configuration.
- [ ] Provision the SonarCloud project and verify its first quality-gate/coverage result.
- [x] Add OTLP traces, metrics, and logs, Fiber instrumentation, payment reconciliation metrics, and API/k6 dashboards.
- [ ] Verify live telemetry delivery and dashboards against a running local LGTM stack.
- [x] Add `.env.example`, versioned SQL migration, and local run/migration scripts without database reset behavior.
- [x] Add a minimal non-root container and multi-architecture CI build/configuration checks.
- [ ] Run the container against disposable PostgreSQL and local EVM dependencies; Docker is not available in the current local environment.
- [x] Add optional Compose profiles for PostgreSQL, exporter, LGTM, API, and k6.
- [ ] Run the complete Compose stack locally and verify readiness/telemetry end to end.
- [x] Add Helm values, secret references, probes, resources, autoscaling/ingress options, and packaged optional k6 Job.
- [x] Validate Helm lint and rendered default/k6/ingress/HPA configurations.
- [ ] Verify the chart on a disposable Kubernetes cluster and configure persistent k6 result storage if needed.

## Benchmark and release

- [x] Add a payment-intent k6 journey with idempotency replay, status read, thresholds, warm-up/measurement phases, metadata, and a sweep runner.
- [x] Keep the current k6 journey explicitly separate from transaction submission and chain finality.
- [ ] Add a local-EVM transaction-attachment workload with a safe pool of unique matching transaction fixtures.
- [ ] Run a requested benchmark and publish results only with complete environment, workload, resource, and fixture metadata.
- [ ] Configure registry/repository identity and release publishing only when the project is ready for a public release.
