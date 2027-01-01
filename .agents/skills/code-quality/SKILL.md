---
name: code-quality
description: Review and improve the Go payment service for correctness, payment safety, idiomatic framework use, maintainability, and measurable runtime behavior.
---

# Code Quality

## Scope and purpose

Improve the payment application with the smallest change that clearly improves correctness, security, maintainability, or measured performance. Preserve the documented API, payment lifecycle, persistence invariants, and operations behavior unless the user requests a contract change.

## Workflow

1. Read the relevant source, tests, migrations, deployment configuration, `AGENTS.md`, `GOALS.md`, and `PLANS.md` before changing behavior.
2. Trace the full request/state path through controller, service, repository, chain adapter, worker, database, API schema, and telemetry where applicable.
3. Identify concrete defects, redundant work, stale branches, unsafe assumptions, and missing evidence. Prioritize payment correctness and data/security risks, then maintainability, then measured performance.
4. Prefer Fiber, Huma, GORM, go-ethereum, and the standard library when their behavior meets this project's contract. Check Context7 and official documentation for version-sensitive or unsettled APIs.
5. Apply the smallest reviewable change. Add a focused characterization test before a behavior-changing refactor when current behavior is not covered.
6. Run focused unit tests with in-memory fakes and mocks, plus the relevant static and chart checks. Do not add integration tests or start PostgreSQL/EVM services for tests. Report precisely what ran and what remains unverified.

Identify duplicated business knowledge rather than merging syntax that only looks similar. Trace questionable branches to their callers and verify their observable effect before removing them. Explain confirmed bug fixes separately from behavior-preserving refactors.

Do not infer improvement from fewer lines, fewer conditionals, or newer syntax. Do not run a performance benchmark or replace retained results unless the user requests it. Do not turn a narrow fix into an unrelated cleanup.

## Engineering principles

### Language versions and tooling

- Use the Go version and pinned dependencies declared in `go.mod` and CI. Do not upgrade versions, enable preview behavior, or add packages solely to modernize syntax.
- Use `gofmt`, focused tests, `go vet`, and the configured golangci-lint analyzers as review aids. Inspect each suggestion for behavior, error propagation, cancellation, allocation, and concurrency effects.
- Prefer standard-library helpers, typed errors, and clear control flow where they preserve observable behavior. Keep Go package names lowercase and identifiers MixedCaps with standard initialisms (`ID`, `URL`, `HTTP`, `RPC`, `API`).
- For simple invariant counts, consider `for range count` or `for i := range count` when supported by the configured Go version. Check bounds, evaluation timing, integer types, mutation, scope, and closure behavior before changing a loop; `range` evaluates its bound once.
- Measure performance against an identified payment workload with fixed inputs, fixtures, versions, resources, and telemetry settings. Report throughput and latency with generator and database saturation evidence.

### Naming and source files

- Keep package names short, descriptive, and aligned with directories. Name domain files by subject (`payment.go`, `reconciler.go`, `client.go`), adding implementation suffixes only to distinguish real alternatives.
- Name request and response types for their role, such as `CreatePaymentRequest` and `PaymentResponse`; avoid repeating package names in exported identifiers.
- Keep files navigable rather than enforcing one type per file. Split a file when responsibilities become clearer, not for symmetry.
- Use `_test.go` for Go tests; use platform suffixes only for build selection.

### Design principles

- **Single responsibility:** controllers translate HTTP, services coordinate use cases, repositories own SQL, chain adapters own JSON-RPC, and workers schedule reconciliation.
- **Open/closed:** extend the owning validation, error, state, or config location for an actual requirement; do not create plugin systems for hypothetical future chains or payment methods.
- **Liskov substitution:** fakes and alternate adapters must honor cancellation, errors, idempotency, and state semantics of the consumer contract.
- **Interface segregation:** expose only methods the consumer needs; avoid broad chain or repository interfaces that mirror a concrete implementation.
- **Dependency inversion:** keep service logic independent of concrete GORM and RPC types where substitution or test isolation is useful. Wire concrete adapters at application boundaries; avoid layers that only forward calls.
- **DRY:** remove duplicated business knowledge, such as status transitions or error mappings, while keeping separate syntax where framework behavior differs.
- **KISS:** use explicit state transitions, clear domain errors, and small SQL operations. Avoid clever encoding, generic orchestration frameworks, and hidden model hooks.
- **YAGNI:** implement the configured chain/native asset and current payment lifecycle. Do not add token standards, custody, key management, multi-chain plugin registries, caches, queues, or distributed locking without a concrete requirement.

### Review checklist

- **Correctness:** ordinary, duplicate, invalid, concurrent, pending, failed, confirmed, unavailable-RPC, and reorg paths have explicit outcomes. Check status transitions and errors end to end.
- **Amount integrity:** accept only canonical base-10 integer strings from 1 wei through the uint256 maximum; persist in `NUMERIC(78,0)` and never convert through `float32` or `float64`.
- **Transaction integrity:** match configured chain ID, recovered sender, recipient, exact value, native-transfer shape, receipt status, receipt block identity, and configured confirmation depth.
- **Idempotency/concurrency:** the same key, method, target and body replay the original response; a different request is rejected. Unique database constraints, owner fencing and transaction behavior remain effective under races.
- **Security:** never accept, derive, store, use, or log private keys. Return a newly issued API key only in its intended one-time response; never expose credentials in errors, telemetry, or replay storage. Do not expose raw RPC/provider errors, stack traces, signed payloads, or internal SQL.
- **Persistence:** event history is append-only; a state update and its event commit atomically. Check constraints, indexes, isolation, context propagation, query bounds, and migration compatibility.
- **HTTP/OpenAPI:** typed models match JSON, constraints, omission/null behavior, status codes, error media type, headers, and security. Generated OpenAPI is the contract evidence.
- **Observability:** traces retain request context; metric attributes are bounded; exporter shutdown is called; logs are actionable and secret-free. Separate API and k6 service identities.
- **Resources:** bound worker batches and RPC/database calls; close clients and pools; test graceful shutdown and backpressure.
- **Performance:** look for N+1 queries, redundant database or RPC round trips, unbounded reads, repeated transformations, and unnecessary serialization. Verify performance claims with an authorized measurement.
- **Dependencies/configuration:** use supported framework facilities and typed validated configuration. Add a knob only when operations have a real reason to set it.
- **Tests/docs:** test externally visible behavior and edge cases; keep API docs, SQL migrations, README, k6 scenarios, dashboards, Compose, Helm, and CI aligned.

## Project standards

These rules define this service's contract and operational expectations. Runtime behavior, generated OpenAPI, SQL migrations, and observed responses are evidence of implementation. Framework internals need not be byte-identical to another service.

### Cross-cutting checks

- Scope is one configured test EVM chain, an optional separate live chain, and native-asset transfers. The API creates intents and observes wallet-signed transactions. It does not custody funds, sign, or broadcast.
- Use Fiber v3 for HTTP, Huma for typed operations and generated OpenAPI, GORM for PostgreSQL, and go-ethereum `ethclient` for read-only RPC.
- Use explicit SQL migrations. Do not run GORM AutoMigrate, database reset, fixture seeding, or destructive cleanup against payment data.
- Treat `GOALS.md` as acceptance criteria and `PLANS.md` as current progress. Reconcile status against the tree; historical notes do not override code or the user request.
- Preserve `.env`, local data, `results/`, LGTM state, and unrelated changes. Do not commit/publish unless requested.

### Architecture and naming

- Keep the runtime path layered: Fiber/Huma controller → payment service → focused PostgreSQL repository and EVM adapter. The background worker invokes the same service/reconciliation rules instead of reimplementing them.
- Keep startup and dependency wiring in `cmd/payment-api`. Keep configuration parsing in `internal/config`, persistence models in `internal/entity`, and OpenTelemetry setup in `internal/telemetry`.
- Keep idempotency HTTP handling in controllers, request coordination in services, GORM queries and transaction boundaries in repositories, and database models in entities. Share only the request-scoped contract needed by these layers.
- Propagate request and worker contexts to GORM and RPC. Derive bounded timeouts at I/O boundaries; do not use a Fiber context after its request lifecycle.
- Use focused interfaces only at boundaries needing substitution, testing, or multiple real implementations. Do not introduce interfaces solely to relocate documentation or add indirection.

### HTTP and JSON

- Use camelCase for application JSON fields. Keep `amountWei` and other large integers as decimal strings so JavaScript clients and Go code do not lose precision.
- Support optional `Idempotency-Key` on POST requests except the discovery transaction hint, which ignores it. Replay the original executed response, including business-rule errors, for 24 hours with `Idempotent-Replayed`; do not retain authentication, authorization, malformed input, validation, rate limit or temporary unavailability refusals. Use a new key for a new attempt after a replayed business error; reject a different method, target or body under the same key with 400 and `IDEMPOTENCY_KEY_REUSED`, and return 409 with `IDEMPOTENCY_KEY_IN_USE` while the matching request is in progress or its claim ownership has been lost. Scope claims to the authenticated account and mode; authorize before replay. API-key creation and rotation replays must omit the secret.
- Return `201 Created` for a newly created payment intent and its matching idempotent replay, and `200 OK` for transaction attachment and status reads. Set a `Location` header for intent creation if it points to the canonical `GET` resource.
- Malformed JSON and request parsing failures return 400. Values that fail validation, including malformed UUID path parameters and invalid body fields, return 422. Unknown payment IDs and authenticated merchant requests to unknown routes or unsupported methods return 404. Insufficient permissions on an existing route return 403. Payment state conflicts return 400 with a specific code; only idempotency keys in use return 409. Missing/invalid credentials return 401.
- Do not silently accept a floating-point amount, normalize a transaction hash into an unrelated identifier, or return success before persistence has committed.
- Do not add a custom general body-size limit only to mirror a different runtime. Add and test a limit if a concrete request type needs it.

### OpenAPI

- Generate the contract from the application using Huma. Treat the generated document as the published API contract; compare it with HTTP behavior when contract-facing code changes; do not maintain a stale parallel YAML contract. The Alfresco API Explorer is a presentation reference for operation summaries, descriptions, schemas, and status-specific responses, but its checked-in definitions use Swagger 2.0; keep this project on the OpenAPI version generated by Huma.
- Group related operations with clear tags. Give every operation a stable, unique, descriptive `operationId`. Use a short action-oriented summary; use the description to explain client-visible lifecycle, idempotency, amount units, authorization, and confirmation behavior without repeating the summary.
- Name request and response schemas for their roles. Describe fields with accurate JSON names, types and formats, requiredness, nullability, defaults, constraints, and representative examples. Keep schemas consistent with actual validation and serialization; distinguish omitted, null, false, and zero where they behave differently, and preserve integer-string precision for amounts.
- Document successful responses and relevant operation-specific errors with accurate status codes, media types, schemas, and headers. Explain error conditions in terms useful to clients. Reuse shared Problem Details schemas, examples, and `components/responses` where useful; document `application/problem+json`, `code`, `timestamp`, and field violations. Add the shared `default` Problem response centrally to operations, preserve explicit defaults, and present `default` last. A `default` response covers undocumented status codes; it is not a guarantee that intermediaries return Problem Details.
- Keep operation IDs, tags, constraints, response codes, examples, and authentication requirements aligned with runtime behavior and clients. Do not require byte-identical generated documents or identical schema names when framework-native representations differ.

### Timestamps and auditing

- Expose API timestamps as UTC RFC 3339 `date-time` values and persist them as PostgreSQL `TIMESTAMPTZ`. Preserve useful precision; do not truncate timestamps just to make representations look identical.
- Keep payment `createdAt` and `updatedAt` semantics consistent across the API, entity, and schema. Record each payment status transition with its reason and creation time in `payment_events` in the same transaction as the state change.
- Payment intents expose `expiresAt` based on the configured positive `PAYMENT_INTENT_TTL`. Direct payments reject transaction attachment after expiry, including transactions broadcast earlier but reported late; enforce the deadline atomically with the state change using the database clock. Already-attached transaction replays remain valid. For isolated discovery payments, accept finalized block timestamps from the start of the creation second through expiry, inclusive, and mark an unmatched payment expired only after independent finalized scan coverage reaches its end. Keep application and database clocks synchronized and document manual reconciliation of late direct transfers.
- Treat `payment_events` as append-only audit history. Do not update or delete prior events; add actor fields only when the service has an authenticated actor identity and a defined system-actor policy.

### Validation and errors

- Use typed Huma request models and validation metadata for structural checks; keep cross-field and chain-aware rules in the service/adapter that owns them.
- Validate Ethereum address and transaction hash syntax before RPC calls. Verify transaction facts from the chain instead of trusting request fields.
- Use RFC 9457 `application/problem+json`: `type` (`about:blank` for HTTP status problems), `title`, `status`, occurrence-specific `detail`, stable UPPER_SNAKE_CASE `code`, and UTC `timestamp` extension.
- Field violations use `field`, stable `code` (`REQUIRED`, `EMPTY`, or `INVALID_VALUE`), and `message`. For `amountWei`, use `AMOUNT_TOO_SMALL` below 1 wei and `AMOUNT_TOO_LARGE` above the uint256 maximum. Do not return stack traces, database/provider payloads, credential values, or rejected signed/key material.
- Preserve underlying causes in logs with structured context while keeping client messages safe. Map expected domain errors to documented HTTP statuses; unexpected dependency failures remain server-side errors with request-correlated telemetry.
- Treasury-specific failures return HTTP 400 with `TREASURY_NOT_SET`, `TREASURY_DESTINATION_MISMATCH`, `TREASURY_CHALLENGE_INVALID`, `TREASURY_CHALLENGE_EXPIRED`, `TREASURY_CHALLENGE_USED`, `TREASURY_PROOF_INVALID`, `TREASURY_CHANGE_PENDING`, `TREASURY_UNCHANGED`, or `TREASURY_UNEXPECTED_STATE` as applicable. Reject a new change while another is pending and reject the already active address, under the account lock. Scope challenge lookups to account and mode before reporting their state; recheck used/expiry under the row lock using the database clock. Unknown and foreign challenges remain indistinguishable.
- Return 503 `CHAIN_UNAVAILABLE` for an EVM RPC timeout or identifiable transient transport failure and 503 for identifiable transient PostgreSQL unavailability. Application-generated 503 responses include `Retry-After`, defaulting to one second if no specific delay exists; preserve specific 429 delays. Return 500 for unclassified failures; do not treat caller cancellation as an upstream timeout. Keep localized Problem Details and OpenAPI responses aligned.
- Return 400 `CHAIN_FROZEN` when an operation encounters a frozen checkpoint; retain 503 for temporary provider unavailability and keep readiness unavailable while frozen.

### Localization

- Keep English and Turkish messages in the existing catalogs, resolve `Accept-Language` with English fallback, and keep generic HTTP messages shared while payment-field messages remain domain-specific.
- When changing locale handling, verify missing, unsupported, regional, and weighted language headers. Update both catalogs and the API examples for new client-visible messages; do not expose internal message keys.

### Authentication and authorization

- Merchant `/v1` operations require an account-scoped Bearer API key; operator routes use RFC 9421 signatures. Store only API key digests, never log secrets, and derive account and mode from the authenticated key.
- Merchant API authentication failures return 401 Problem Details with `API_KEY_MISSING` for an absent Bearer key, `API_KEY_INVALID` for malformed, unknown, revoked or inactive credentials, and `API_KEY_EXPIRED` for an otherwise valid expired credential. Keep English and Turkish messages and the Bearer challenge aligned; dependency failures remain server errors.
- Invalid operator signatures return 401 `SIGNATURE_INVALID`; reused signatures return 401 `SIGNATURE_REPLAYED`. Refusing to revoke the last non-expiring secret key returns 400 `LAST_API_KEY`.
- Rotating a revoked or already rotated API key returns 400 `API_KEY_INACTIVE`; a rotated key with a future expiry remains usable until its grace period ends. Missing and foreign keys remain 404.
- Enforce per-account and mode request limits and reserve failed-authentication IP budget before verification and idempotency replay. PostgreSQL atomically shares account and test-global windows and bounded hashed-IP token buckets across replicas; fail closed with 503 and Retry-After when unavailable. A failed authentication spends its reservation; success, cancellation and server errors refund it once; expired leases and failed settlements refill naturally. Bound database authentication concurrency and wait. Validate cached unknown-key misses against PostgreSQL so newly issued keys from other replicas are not rejected; do not cache active, expired or revoked keys. Return localized 429 `RATE_LIMIT` with `Retry-After`. Group IPv6 source addresses by /64 and normalize IPv4-mapped IPv6. Bound concurrent `/v1` requests per process and return 503 with `Retry-After` when saturated. Document PostgreSQL admission overhead, full-bucket fallback and trusted proxy IP handling.
- Return 403 `TESTMODE_CHARGES_ONLY` when a valid live key belongs to an account without live access; invalid, revoked or expired keys retain their 401 responses. Return 403 `PERMISSION_DENIED` when an authenticated merchant API key lacks the required permission. Check permissions before idempotency replay. Secret keys manage keys; restricted keys may hold payment permissions and `api_keys.read` or `treasury.read`, with write including read. Keep last-secret-key protection and safe rotation.
- Scope every merchant payment and key query by account and mode; other accounts and modes must receive 404. A process can serve separate configured test and live chains. Random UUIDs do not confer authorization.
- Do not add JWT, passwords, refresh tokens, or role models solely because another project uses them.

### Persistence and data integrity

- Persist amount as PostgreSQL `NUMERIC(78,0)` and expose decimal string values. Preserve exactness through validation, GORM, JSON, and k6 checks.
- Keep unique PostgreSQL constraints for idempotency claims and transaction hashes. Do not rely on process-local locks or cache for correctness.
- Fence claims by owner, save the first response in the same transaction as payment changes, and allow a matching unfinished claim to be taken over after one minute. Keep claims for 24 hours and prune expired entries in bounded batches. Never hold the claim's transaction lock during external RPC calls.
- Review GORM conditions and updates for zero-value fields. Struct-based conditions omit zero values by default; when scoping a payment operation by an owner or merchant ID, use an explicit predicate or selected fields so a zero-valued identifier cannot silently remove the required scope.
- Keep payment states explicit: `pending`, `submitted`, `confirmed`, `failed`, `reorged`, and `expired`. Validate transitions at the owning service/repository boundary.
- Append status events with each committed state transition in the same database transaction. Do not update or delete historical payment events.
- Store configured chain ID, addresses, amount, transaction hash, receipt block hash, and UTC timestamps. Do not store private key material, seed phrases, or cardholder data.
- Keep user-facing state distinct from internal retry/RPC state. `submitted` means an observed transaction was accepted for tracking; it is not a settled or confirmed payment.
- Keep reconciliation reads bounded and indexed. Do not lock a row across network I/O. Check the snapshot and reconciliation version under the row lock before updating, advance the version on every applied check, and commit transitions and events together so stale worker results cannot overwrite newer state.

### EVM verification and reconciliation

- At startup verify both configured RPC endpoints report the configured chain ID. Readiness checks both endpoints and their agreed finalized checkpoint with a bounded probe.
- For optional native discovery, derive a unique isolated payment address using a deployed Phala-compatible forwarder factory with a reviewed, operator-pinned factory and implementation runtime code hash. At startup, readiness, and address issuance verify contract identity, immutable linkage, and derived address independently on both providers at a shared finalized checkpoint. Fail closed on disagreement. Persist factory and salt for each payment; never hold an RPC call under a database lock.
- Group discovery addresses only at equal block cursors; independently fence and commit each payment and preserve block order. An account-scoped transaction hash hint returns 202 with a receipt, ignores Idempotency-Key, and may prioritize scanning for five minutes, but must not skip blocks, claim a hash, disclose payment status, or change payment state without finalized evidence. Reserve bounded capacity for ordinary scans even under sustained hints.
- Scan bounded finalized native blocks with both providers, matching the signed top-level sender, isolated destination, exact amount and payment window. Persist restart-safe per-payment scan coverage and fence state and cursor updates by payment snapshot and checkpoint. Never infer an intent using only shared treasury, sender and amount. A confirmed isolated deposit is not a completed treasury flush: expose factory and salt and document that an external actor must submit the permissionless flush transaction.
- Persist each independently finalized top-level native transfer to an isolated payment address as a separate, transaction-hash-unique deposit. Continue scanning after the intent is confirmed or expired. Expose timing, amount relation, sender match and whether a prior transfer exists independently, retain the existing classification, and order results by block number and transaction index; only the first eligible transfer confirms the intent. Scope deposit listing to the authenticated account and mode and commit each scanned block's deposits and cursor atomically. Do not treat a tracked deposit as a treasury flush.
- Before attaching a transaction, verify its chain ID, recovered sender, destination, exact native value, and empty calldata. Do not accept a contract call as a native transfer. Cache recovered sender only by the validated transaction hash in a bounded per-provider cache; fetch transaction presence from each provider and repeat payment-specific checks on every verification. Never cache RPC errors, receipt canonicality, or finality decisions.
- Confirm or fail a payment only after both providers agree on the transaction hash, block hash, block number and receipt status across initial and finality reads, configured confirmation depth, and an agreed finalized checkpoint. An unmined or not-yet-finalized transaction remains `submitted`.
- Persist the accepted checkpoint per chain. Retry a lagging finalized head without freezing; durably freeze on conflicting checkpoint hashes, including a changed previously accepted hash. Verify the checkpoint revision and frozen state under a shared row lock in the same transaction as the payment state write. Never hold that database lock over RPC calls or automatically clear a freeze.
- Record at most one current replacement candidate per submitted payment and allow a corrected candidate; fence workers by the candidate and reconciliation version. Claim its hash only in the same transaction as a finalized matching payment, never on an unverified hint. Reorg only on two-provider finalized same-sender/same-nonce evidence; expose the candidate and explain finality for reorged payments. Preserve original hash ownership.
- Distinguish `ethereum.NotFound` from transport/provider errors. A transient RPC error must not turn a payment into failed or reorged.
- Persist the receipt block hash and the original sender nonce agreed by both providers when attaching a transaction. A missing or noncanonical receipt, a lagging chain head, or contradictory evidence is unresolved: retain the last state and retry. Do not change a previously finalized state when providers report contradictory evidence; emit a provider-disagreement outcome for operator investigation. Distinct URLs alone do not prove independent operation.
- Treat confirmation depth and the finalized checkpoint as separate chain/environment policies; confirm provider support and semantics. Keep it explicit in configuration and benchmark metadata.
- Do not support token transfers until contract address, event matching, token decimals, transfer semantics, and receipt verification are specified and tested.

### Observability

- Generate a fresh server-side `Request-Id` for every HTTP request, return it in the response, include it in request error logs and the request trace span, and document it in OpenAPI. Do not reuse a caller-provided ID or an earlier idempotent response's ID.
- Export application traces, metrics, and logs over OTLP to the configured Collector. Use consistent service name/environment/version attributes and initialize/shutdown providers explicitly.
- Preserve W3C trace context across the HTTP and service path. Add spans for database/RPC operations where instrumentation does not already provide them; do not create duplicate spans or duplicate request metrics.
- Keep metric labels bounded. Do not label metrics with payment IDs, wallet addresses, transaction hashes, idempotency keys, raw URL paths, or provider error text.
- Keep API telemetry separate from k6 generator telemetry by service identity. Use the same k6 export setting for compared runs and record whether it is enabled.
- Liveness reports process health without checking dependencies. Readiness performs bounded PostgreSQL/RPC checks and returns unavailable when the service cannot accept payment work.
- Logs must support diagnosis without exposing API keys, RPC credentials, or private data. Ensure shutdown flushes exporters within a bounded deadline.

### Verification and testing

- Cover idempotency replay/mismatch/races, exact amount boundaries, malformed addresses/hash, chain mismatch, sender/recipient/value mismatch, transaction calldata, failed receipts, confirmations, RPC failure, and receipt reorgs.
- Keep automated tests at the unit level with in-memory fakes and mocks. Do not add integration tests or connect tests to PostgreSQL/EVM services. Never use a real customer wallet or production chain.
- Keep readiness/startup checks outside measured k6 journeys. Use the same payment workload, database fixture, chain fixture, RPC behavior, resource limits, and telemetry settings between repetitions.
- Use a controlled local EVM for repeatable API-throughput measurements. Report public/test-network confirmation latency separately and identify the network/provider.
- Use open arrival-rate scenarios, explicit thresholds, stable route names/tags, bounded VU allocation, and result metadata. Inspect generator CPU/memory and dropped iterations before blaming the service.
- Preserve raw result files and environment metadata. Do not replace retained results or run k6 unless requested.

### Configuration, CI, and deployment

- Validate required environment values and positive ranges at startup. Do not make every literal configurable; expose a setting only when operators need to change it.
- Do not put secrets in Compose values, Helm defaults, CI logs, README examples, or checked-in results. Use environment secrets/Secret resources and document required values.
- CI should run Go tests with coverage, `go vet`, pinned lint, Sonar quality gate, Linux multi-architecture builds, image smoke checks, and Helm lint/render. Keep Sonar coverage exclusions limited to non-Go workload scripts; include the API startup path and application logic in the 90% coverage goal. Do not make deployment publication implicit unless explicitly configured.
- README operational instructions must match the checked-in Compose and Helm values. Give the actual service/profile startup, status, and stop commands, required environment values, dependency boundaries, and persistence behavior; never imply that an ordinary stop resets data.
- Compose is optional for local orchestration; PostgreSQL, EVM, and LGTM may run as independently managed local services. Keep persistent volumes and health checks explicit, and document host-service assumptions such as the local EVM endpoint when they apply.
- Helm documentation must state which dependencies are external, the chart's actual Secret prerequisites, the image repository/tag values, and validated install/upgrade and cleanup commands. Explain optional k6 Job result persistence using the chart's PVC option without assuming one cluster-wide secret or storage model.
- Helm defaults should be safe and minimal: probes, resources, security context, service account, non-root image, config/Secret references, and optional k6 Job. Chart validation should render feature combinations without contacting real services.

## Review output

- Put confirmed payment correctness, security, and data-integrity findings first. Include file and line, evidence, impact, and the smallest useful action.
- Separate confirmed defects from optional maintainability suggestions. Omit generic style nits that do not improve this service.
- State which checks actually ran and any material limits, including whether PostgreSQL/EVM were disposable and whether a benchmark ran.

## References

- [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments) for Go naming, errors, and simplicity.
- [Go module layout](https://go.dev/doc/modules/layout) for repository organization.
- [RFC 9457 Problem Details](https://www.rfc-editor.org/rfc/rfc9457) and [RFC 3339](https://www.rfc-editor.org/rfc/rfc3339) for HTTP errors and timestamps.
- [Ethereum transactions](https://ethereum.org/developers/docs/transactions/) and [Ethereum proof-of-stake finality](https://ethereum.org/developers/docs/consensus-mechanisms/pos/gasper/) for chain behavior.
- [OWASP Transaction Authorization Cheat Sheet](https://cheatsheetseries.owasp.org/cheatsheets/Transaction_Authorization_Cheat_Sheet.html) for presenting and authorizing transaction details.
- [PostgreSQL constraints](https://www.postgresql.org/docs/current/ddl-constraints.html) for database-enforced integrity.
