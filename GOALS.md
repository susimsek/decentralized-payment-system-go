# Decentralized Payment System with Go — Goals

## Objective

Build a Go service that creates payment intents and tracks native-asset transfers signed by users on a configured test EVM network and an optional separate live network. The API owns intent and reconciliation state; users retain custody and submit their own signed transactions. The service never stores wallet private keys or controls funds.

The project also provides a repeatable performance and operations environment for this payment API: PostgreSQL, k6, OpenTelemetry/LGTM, CI quality gates, a container image, Compose, and a Helm chart.

## Initial product scope

- One configured EVM chain and native-asset transfers.
- Payment intent creation with payer, recipient, smallest-unit amount, expiry policy, and idempotency key.
- Client submission of a signed transaction hash after wallet broadcast for direct payments, and optional automatic discovery for transfers to isolated forwarder addresses.
- Server verification of chain ID, recovered sender, recipient, exact value, and native-transfer shape.
- Durable payment state and append-only status history in PostgreSQL.
- Background receipt reconciliation, confirmation depth, failed-receipt handling, and reorg detection.
- Typed API models, generated OpenAPI, health/readiness, RFC 9457 errors, structured logs, and OTLP telemetry.
- Account-scoped secret and restricted API keys with account/mode isolation and key lifecycle audit.
- A k6 journey for payment intent creation, idempotent replay, and status reads. A transaction-attachment workload with controlled local-chain fixtures remains planned and is distinct from public-network end-to-end latency.

## Acceptance criteria

- Payment amounts are positive base-10 integer strings in the native asset's smallest unit; no floating-point amount enters the API, persistence, telemetry, or k6 checks.
- Within 24 hours, repeating a keyed POST with the same method, target and body replays the first response. Reusing the key with a different request returns 400; a matching in-progress request returns 409. Payment changes and their stored response commit atomically.
- Merchant requests are rate-limited by account and mode; failed API-key authentication is limited by connection IP. Rejections use 429 and Retry-After.
- API key authentication derives the account and mode from the key, authorizes before idempotency replay, and scopes payment and key queries to the account and mode.
- A transaction hash is unique and is attached only after RPC verification establishes the configured chain, expected payer, recipient, exact value, and no contract calldata.
- Automatic discovery uses a per-payment isolated address and two-provider finalized block evidence. A finalized deposit to the forwarder does not imply that its funds have been flushed to the merchant treasury; an external actor must submit that transaction.
- State transitions and append-only payment events are recorded atomically. Transaction submission alone does not mark a payment as confirmed.
- Only a successful receipt agreed by both RPC providers, meeting the configured confirmation depth and their agreed finalized checkpoint, becomes confirmed. Temporary RPC errors or unresolved receipt evidence preserve the last state. Contradictory evidence for an already finalized payment preserves the last state and reports provider disagreement.
- API errors use `application/problem+json` with `type`, `title`, `status`, `detail`, a stable UPPER_SNAKE_CASE `code`, and a UTC `timestamp`; field errors use `violations` containing `field`, `code`, and `message`.
- JSON uses camelCase; API timestamps are UTC RFC 3339 values. OpenAPI is generated from typed Huma operations and matches observable HTTP behavior.
- PostgreSQL changes use versioned SQL migrations and constraints. The application never auto-migrates, resets, or seeds payment records.
- CI runs formatting, Go tests with coverage, static analysis, SonarCloud quality gate, container build/smoke checks, and Helm lint/render checks.
- Sonar coverage is at least 90% for application code; only the k6 workload script, which Go tests do not measure, is excluded. The API startup path remains covered. SonarCloud reports zero open bugs, vulnerabilities, code smells, and security hotspots. Automated tests do not use integration services.
- Application and k6 telemetry use OTLP with bounded labels. Readiness checks required dependencies; liveness does not depend on them.
- k6 results include offered arrival rate, completed journeys, request and journey latency percentiles, errors, dropped iterations, service/database/generator limits, chain fixture, and run metadata.

## Measurement rule

Correctness, data integrity, and safe key handling take priority over throughput. Performance comparisons must use the same application version, database fixture, chain fixture, confirmation policy, workload, resource limits, and telemetry settings across repetitions. Keep local EVM API throughput separate from public-network submission and confirmation latency. A load generator or database bottleneck must be identified before attributing a limit to the API.

Run focused checks as code changes. Run a benchmark only when requested; a build or smoke check is not a performance result. Preserve raw runs and state exactly which environment and workload produced each report.

## Non-goals for the first version

- Creating a blockchain, consensus protocol, wallet, bridge, exchange, or token contract.
- Custodial accounts, private-key storage, signing, or server-side transaction broadcasting.
- ERC-20 payments, swaps, fiat/card processing, chargebacks, or payment-card data storage.
- Claiming financial, legal, or regulatory certification.
- Treating a public RPC provider's latency, uptime, or finality as a stable benchmark input.

## Status

The current implementation, verification results, and remaining work are tracked in [PLANS.md](PLANS.md). Benchmark results are published only when a measured run has been requested and documented.
