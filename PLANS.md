# Project Plan

## Current status

The standalone Go MVP foundation is implemented: payment-intent API, PostgreSQL persistence and migration, non-custodial native-transfer validation, receipt reconciliation, RFC 9457/localized errors, OTLP telemetry, k6 intent workload, CI, Compose, and Helm. The local unit suite covers the API, operator command, account key management, payment isolation and startup paths using mocks and fakes only; it does not start PostgreSQL or EVM services.

SonarCloud analysis of commit `39cff38` reported 90.2% coverage, zero bugs, vulnerabilities, code smells, and security hotspots, and a passing quality gate. The same commit passed CI, including amd64 and arm64 image builds and Docker Hub publication. Uncommitted and later changes require their own CI and analysis results. No public-network transaction or load benchmark has been run.

## Next steps

Completed items are retained alongside the remaining work for context.

### Product and API

- [x] Create the standalone Go module and `cmd` / `internal` package layout.
- [x] Add `AGENTS.md`, `GOALS.md`, and a project-local payment-specific Code Quality skill.
- [x] Add validated application, EVM, database-pool, and API-key configuration.
- [x] Add Fiber/Huma typed operations, generated OpenAPI, API-key boundary, health endpoints, and RFC 9457 errors with English/Turkish messages.
- [x] Add PostgreSQL payment/status-history schema and explicit migration workflow.
- [x] Add idempotent payment creation, integer amount validation, and client transaction validation.
- [x] Add bounded receipt reconciliation, confirmation policy, append-only status events, and retry of unresolved receipts.
- [x] Implement an evidence-backed replacement workflow: retain a replacement candidate and verify its sender, nonce, finalized receipt and canonical inclusion independently with both providers. Missing receipts, changed block hashes and account nonce increases alone are not proof.
- [x] Add payment-intent expiry and verify expiry before transaction attachment.
- [x] Implement optional automatic discovery for top-level native transfers to isolated forwarder addresses, with per-payment cursors, two-provider finalized evidence, fenced persistence and unit tests. Treasury flush remains an external operation.
- [x] Group equal-cursor discovery scans and accept account-scoped transaction hash hints as bounded scan priority without skipping blocks or trusting the hint as payment evidence.
- [x] Record and expose separately classified finalized deposits, including late, mismatched and repeated transfers, and continue scanning after intent completion or expiry.
- [ ] Independently verify the configured factory and implementation deployment, native transfer discovery, PostgreSQL concurrency and permissionless flush against a disposable EVM and database before relying on this flow; unit mocks cannot establish these properties.
- [x] Add PostgreSQL-shared account/mode and failed-authentication IP rate limits with localized 429 and Retry-After, plus per-process admission protection.
- [x] Add account-scoped secret/restricted API keys, mode isolation, key rotation/revocation, operator bootstrap/recovery and append-only key audit.
- [x] Add signed operator account creation, live access updates, key recovery, and idempotent retries with secret-redacted replays.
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
