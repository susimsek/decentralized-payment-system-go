# Decentralized Payment System with Go

[![CI](https://github.com/susimsek/decentralized-payment-system-go/actions/workflows/ci.yml/badge.svg)](https://github.com/susimsek/decentralized-payment-system-go/actions/workflows/ci.yml)
[![Quality Gate](https://img.shields.io/sonar/quality_gate/susimsek_decentralized-payment-system-go?server=https%3A%2F%2Fsonarcloud.io&label=Quality%20Gate)](https://sonarcloud.io/summary/new_code?id=susimsek_decentralized-payment-system-go&branch=main)
[![Coverage](https://img.shields.io/sonar/coverage/susimsek_decentralized-payment-system-go?server=https%3A%2F%2Fsonarcloud.io&label=Coverage)](https://sonarcloud.io/summary/new_code?id=susimsek_decentralized-payment-system-go&branch=main)
[![Image Size](https://img.shields.io/docker/image-size/suayb/decentralized-payment-system-go/latest?arch=amd64&label=Image%20Size&cacheSeconds=300)](https://hub.docker.com/r/suayb/decentralized-payment-system-go)
[![Grafana](https://img.shields.io/badge/Grafana-Observability-F46800?logo=grafana&logoColor=white)](https://grafana.com/)
[![Go](https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Fiber](https://img.shields.io/badge/Fiber-3.8.0-00ACD7?logo=go&logoColor=white)](https://gofiber.io/)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-19-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org/)
[![k6](https://img.shields.io/badge/k6-2.4.0-7D64FF?logo=k6&logoColor=white)](https://grafana.com/oss/k6/)
[![OpenTelemetry](https://img.shields.io/badge/OpenTelemetry-OTLP-000000?logo=opentelemetry&logoColor=white)](https://opentelemetry.io/)
[![Docker](https://img.shields.io/badge/Docker-Containerized-2496ED?logo=docker&logoColor=white)](https://www.docker.com/)
[![Docker Compose](https://img.shields.io/badge/Docker_Compose-Orchestration-2496ED?logo=docker&logoColor=white)](https://docs.docker.com/compose/)
[![Helm](https://img.shields.io/badge/Helm-Chart-0F1689?logo=helm&logoColor=white)](https://helm.sh/)

A non-custodial Go API for creating and tracking native-asset payments on one configured EVM network. Clients sign and broadcast transactions with their own wallets. The service verifies transactions and receipts through JSON-RPC; it never stores or uses wallet private keys.

![Payment architecture: client wallet, k6, payment service, EVM network, PostgreSQL, and Grafana OTel LGTM](img/ovr.png)

## Table of Contents

1. [Requirements](#requirements)
2. [Project scope](#project-scope)
3. [Run Locally](#run-locally)
4. [API reference](#api-reference)
5. [Payment flow](#payment-flow)
6. [Workload and interpretation](#workload-and-interpretation)
7. [Application standards](#application-standards)
   - [Application technologies](#application-technologies)
8. [Observability](#observability)
9. [Quality and CI](#quality-and-ci)
10. [Docker Compose Support](#docker-compose-support)
11. [Helm](#helm)
12. [Results](#results)

## Requirements

For local development and load testing:

- Go `1.27.5`, PostgreSQL `19`, and `psql` for running the API and applying migrations
- Two independently operated EVM JSON-RPC endpoints with matching `EVM_CHAIN_ID` and `finalized` block support
- k6 `2.4.0`, Python `3`, and `curl` _(optional, for local load testing)_
- Grafana OTel LGTM _(optional, for local observability)_
- Docker and Docker Compose _(optional, for container deployment)_
- Kubernetes `1.24+`, `kubectl`, and Helm `3` _(optional, for Kubernetes deployment)_

## Project scope

The service supports one test EVM network and an optional separate live EVM network for native-asset transfers. It stores payment intents, attaches client-signed transaction hashes after checking the transaction, and reconciles receipts against a configurable confirmation depth and a provider-agreed finalized checkpoint. It does not build a blockchain or hold keys, funds, or card data.

Token contracts, server-side signing/broadcast, swaps, bridges, fiat settlement, and card processing are outside the initial scope. See [GOALS.md](GOALS.md) and [PLANS.md](PLANS.md) for implementation status.

## Run Locally

Normal local development uses installed PostgreSQL and two independent EVM JSON-RPC endpoints. Docker is optional.

```sh
test -f .env || cp .env.example .env
```

Create the local database and role if needed, then apply the versioned SQL migration. Set `DATABASE_URL`, `EVM_RPC_URL`, `EVM_VERIFICATION_RPC_URL`, `EVM_CHAIN_ID`, and `PUBLIC_ORIGIN` in `.env`. To enable live mode, also configure `EVM_LIVE_RPC_URL`, `EVM_LIVE_VERIFICATION_RPC_URL`, and `EVM_LIVE_CHAIN_ID` for a distinct network. Apply the schema and create an account from a trusted operator environment:

```sh
set -a
source .env
set +a
./scripts/migrate.sh
go run ./cmd/payment-admin -name example-merchant
# Save the displayed test secret key securely; it is shown once.
./scripts/run-local.sh
```

Liveness is available at `GET /livez`; readiness at `GET /readyz` checks PostgreSQL and both configured EVM RPCs and their finalized checkpoint. The API listens on port `8080` by default. API requests require `Authorization: Bearer <API_KEY>`. See [scripts/README.md](scripts/README.md) for local environment setup and the optional benchmark runner.

## API reference

With the API running, open [the interactive API reference](http://localhost:8080/docs). It uses the generated [OpenAPI document](http://localhost:8080/openapi.json) to show operations, schemas, examples and error responses. Select an operation and **Test Request** to enter parameters, a Bearer API key and a request body, then inspect the response. Operator operations require their signed headers as described in the reference.

Requests execute against the selected API instance and can change its data. The reference loads the Scalar interface from a CDN; API requests are sent from the browser to the API instance. Authentication is not persisted across page reloads.

## Payment flow

1. Register a treasury with `POST /v1/treasuries/challenge` and `POST /v1/treasuries`, signing the returned ownership challenge with the destination wallet. `POST /v1/payments` then creates an intent for that active treasury. Send the payer and recipient EVM addresses, integer `amountWei`, and optionally an `Idempotency-Key` header for safe retries.
2. The client builds, signs, and broadcasts the native-asset transfer using its wallet. When discovery is configured, send to the returned `depositAddress`; `recipientAddress` is the merchant treasury. Without discovery, send directly to `recipientAddress`.
3. Without discovery, attach the transaction hash with `POST /v1/payments/{id}/transaction`. For a discovery payment, optionally submit an untrusted hash to `POST /v1/payments/{id}/transactions`; the `202` response acknowledges receipt without disclosing a payment result, and `Idempotency-Key` is ignored. The hint prioritizes scanning for five minutes; it does not bind the hash or change payment status. The API verifies chain ID, recovered sender, expected destination, exact integer value, and an empty transaction calldata.
4. The background reconciler verifies receipts and, when discovery is enabled, scans finalized blocks for transfers to each isolated address. A transaction is not confirmed merely because it was broadcast.
5. `GET /v1/payments/{id}` returns the persisted status and, for discovery payments, `depositAddress`, `depositFactory`, and `depositSalt`.

Automatic discovery requires a previously deployed, independently reviewed Phala-compatible factory and implementation. Set `EVM_FORWARDER_FACTORY`, `EVM_FORWARDER_IMPLEMENTATION`, `EVM_FORWARDER_FACTORY_CODE_HASH`, and `EVM_FORWARDER_IMPLEMENTATION_CODE_HASH` for the test chain; the corresponding `EVM_LIVE_FORWARDER_*` values configure a live chain separately. All four values for a chain must be present, or all omitted. Runtime hashes must be pinned from trusted, independently reviewed release artifacts; agreement between RPCs does not make arbitrary code safe. Startup and readiness verify the deployed code, contract linkage and deterministic address against both providers at an agreed finalized checkpoint. No factory is deployed by this application. Compose passes the settings through; Helm exposes them under `chain.forwarder` and `chain.live.forwarder`.

Discovery records finalized, positive-value, top-level, chain-ID-protected native transfers with empty calldata to the isolated address. `GET /v1/payments/{id}/deposits` lists them with zero-based `page` and `size` (default 20, maximum 100). Each transfer retains its `classification` and separately reports `timing` (`early`, `on_time`, or `late`), `amountRelation` (`underpaid`, `exact`, or `overpaid`), `senderMatches`, and `additional`. `additional` is true if another supported finalized transfer to that payment address was recorded earlier, including earlier transactions in the same block. Results are ordered by block number and transaction index. Only the first in-window transfer from the expected payer for the exact amount confirms the intent; other deposits remain separate records and do not change the payment amount. Scanning continues after confirmation and expiry. Contract-internal transfers, unprotected legacy transactions, and transactions with calldata are not tracked; funds sent that way may still reach the forwarder and require manual reconciliation. Scanning all issued addresses continuously consumes RPC and database resources and does not guarantee a particular detection latency.

The current initial schema creates the deposit and discovery-hint tables. Existing databases are not changed automatically, and discovery payments completed under the earlier implementation have no retained cursor to resume automatically; earlier deposits require separate reconciliation.

For a discovery payment, `confirmed` means the deposit transfer reached the isolated forwarder and both providers verified finality. It does **not** mean the funds reached the treasury. An external operator must arrange the permissionless factory `flush(recipientAddress, [depositSalt], address(0))` transaction using `depositFactory` on the returned `chainId`; the API never signs or broadcasts it. Review the deployed contract and transaction before doing so. The service does not track or guarantee the flush.

Each EVM provider has a bounded Ristretto cache for recovered senders of signed transactions, keyed by transaction hash. Transaction existence is fetched from each provider on every verification; recipient, amount, sender and chain checks still run on every request. Discovery groups addresses at the same cursor into one block traversal, retaining independent cursor commits. During a worker pass, up to ten verified block bodies are shared across scans; receipt, canonicality and finality evidence are rechecked for each grouped scan. Each batch reserves at most ten of its 100 positions for active hints; other addresses retain the remaining positions. Hints expire after five minutes and do not guarantee a detection time.

Both providers must agree on receipt evidence and a finalized checkpoint before a payment is confirmed or failed. The accepted checkpoint is persisted per chain. A lagging finalized head is retried; contradictory checkpoint hashes freeze the checkpoint, make readiness fail and prevent subsequent chain-state updates until investigated. A monitor checks the checkpoint every ten minutes even without payment traffic. Missing or unverifiable receipts retain the last observed status and are retried. A submitted transaction re-included in another block is followed until its receipt is verified at finality.

For a submitted transaction that may have been replaced, `POST /v1/payments/{id}/replacement` accepts a candidate `transactionHash`. `payments.write` permission is required, and an optional `Idempotency-Key` replays the response. The current candidate is returned as `replacementTransactionHash`; a later request can replace an incorrect candidate. Recording a candidate alone never changes the payment status. If the original receipt is absent, the reconciler checks the candidate against the original sender and nonce captured independently from both providers at attachment. Both providers must agree on its canonical finalized receipt. A successful candidate matching the payment becomes its confirmed `transactionHash`; a failed or non-matching replacement marks it `reorged`. In the latter case, `finalized` refers to the replacement receipt, not the original transaction. The original and successful replacement hashes remain reserved to the payment. Missing receipts, nonce changes, disagreement and unfinalized candidates alone never prove replacement. Payments attached before origin capture have no verified nonce and cannot use this flow. Providers must be independently operated: distinct URLs alone do not establish independence.

Payment responses include `finalized`. Previously confirmed or failed records without verified finality are exposed as `submitted` until reconciliation verifies them. The updated initial PostgreSQL schema contains the finality and account-scoping fields; databases created with an older schema must be initialized with the current scripts before running this version.

If a checkpoint freezes, investigate both providers and independently verify the previously accepted height and hash before recovery. After the conflict has been resolved, an operator may clear only the `frozen` flag for that chain and increment `revision` in one database transaction; preserve the accepted height and hash. If the conflict persists, the next check freezes it again. No automatic reset is performed.

Amounts are decimal integer strings in the configured asset's smallest unit. Floating-point amounts are not accepted. Transaction hashes are database-unique, and status history is append-only.

Payment intents expose `expiresAt`. `PAYMENT_INTENT_TTL` controls the duration (default `30m`); Compose passes it through and Helm exposes `paymentIntentTTL`. Without discovery, a pending intent rejects a hash after this deadline with `400 PAYMENT_EXPIRED`, even if the wallet broadcast earlier; funds may still require manual reconciliation. With discovery, the reconciler accepts finalized block timestamps from the start of the intent-creation second through expiry, inclusive, and waits until the providers' finalized scan covers the deadline before marking an unmatched intent `expired`. Block timestamps have second precision, so the creation second is included to avoid missing a valid transfer; the timestamp alone does not establish ordering within that second. Each address uses a salt derived from an unpredictable payment ID. Transfers outside the window may still leave funds at the forwarder and require manual reconciliation and an external flush. Keep application and database clocks synchronized.

For payment `POST` requests except transaction hints, an optional `Idempotency-Key` retains the first executed response, including business-rule errors, for 24 hours. Authentication, authorization, malformed input, field validation, rate limit and temporary service-unavailability refusals are not retained. A replayed error retains the original response and language; use a new key to execute a new attempt. A matching retry returns that response with `Idempotent-Replayed: true`; use `GET` for the current payment state. Reusing a key with a different method, target, or body returns `400` with `IDEMPOTENCY_KEY_REUSED`, and a request still in progress returns `409` with `IDEMPOTENCY_KEY_IN_USE`. PostgreSQL commits payment changes and the stored response together. Idempotency is scoped to the authenticated account and mode. After 24 hours, a reused key can execute a new request.

Payment transaction submission returns `400` with `PAYMENT_UNEXPECTED_STATE` when the payment cannot accept the transaction, `TRANSACTION_ALREADY_USED` when the transaction is attached elsewhere, and `TRANSACTION_NOT_FOUND` when it is not yet visible on the chain. For the last case, retry after broadcast with a new idempotency key. `409 IDEMPOTENCY_KEY_IN_USE` indicates an in-progress idempotent request.

An EVM RPC timeout or identifiable transient transport failure returns `503 CHAIN_UNAVAILABLE`; retry with the same idempotency key after the provider recovers. A frozen chain returns `400 CHAIN_FROZEN` and requires operator review. Unknown provider errors remain `500`. PostgreSQL unavailability returns `503 SERVICE_UNAVAILABLE`. Application-generated `503` responses include `Retry-After` in seconds, defaulting to `1` when no specific delay is set.

Merchant requests return `401` Problem Details with `API_KEY_MISSING` when no Bearer key is supplied, `API_KEY_INVALID` for a malformed, unknown, revoked, or otherwise invalid key, and `API_KEY_EXPIRED` for an expired key. A valid key without permission returns `403` with `PERMISSION_DENIED`; a valid live key for an account without live access returns `403` with `TESTMODE_CHARGES_ONLY`. Errors are localized using `Accept-Language`.

Merchant requests are limited per account and mode to 25 requests per second in test and 100 in live mode, with a shared test-mode limit of 500 per second. PostgreSQL enforces fixed-window account and global limits across replicas; each process also maintains a local limit. Authentication reserves an IP token before verification: the default bucket holds 20 tokens and refills at 20 per minute. Failed authentications consume a token; success, cancellation and server failures return it. Shared reservations expire after 60 seconds: a crash or failed settlement leaves a token spent and it refills naturally. PostgreSQL serializes shared IP reservations and retains at most 4,096 hashed IP buckets, pruning idle buckets in bounded batches. When full, untracked IPs pass through the local failure and database-authentication gates without a shared IP limit, as in Phala's capacity policy. A limit returns `429 RATE_LIMIT` with `Retry-After`; shared limiter errors fail closed with `503 SERVICE_UNAVAILABLE` and `Retry-After: 1`. Database-backed admission adds reads and writes and can contend on the shared test and IP locks; size the pool and assess this cost under your workload. The IP is the TCP peer, not a client-provided forwarding header. IPv6 addresses share a /64 bucket; IPv4-mapped IPv6 uses its IPv4 bucket. Behind a reverse proxy clients may share the proxy IP, so enforce client-IP protection at a trusted ingress. A process admits at most 256 concurrent `/v1` requests; health probes remain available. Configure limits with `RATE_LIMIT_TEST_PER_SECOND`, `RATE_LIMIT_LIVE_PER_SECOND`, `RATE_LIMIT_TEST_GLOBAL_PER_SECOND`, and `RATE_LIMIT_AUTH_FAILURES_PER_MINUTE`; all must be positive. Well-formed keys wait up to 250 ms for a database authentication slot, limited to half the database pool (at least one). Unknown key hashes are cached locally with Ristretto for 60 seconds, but the API rechecks cached misses against PostgreSQL so a key issued by another replica is immediately usable; cached misses therefore no longer bypass the database or authentication slot. Expired, revoked and active keys are not cached.

Each merchant has account-scoped secret and restricted API keys. Secret keys manage keys; restricted keys may have `payments.read`, `payments.write`, `api_keys.read`, and/or `treasury.read` (`payments.write` includes `payments.read`). Authentication and permissions precede idempotent replay. Authenticated merchant requests to unknown routes or unsupported methods return `404 NOT_FOUND`; insufficient permissions on an existing route return `403 PERMISSION_DENIED`. API key secrets are returned only once and are not stored in replay responses. Payment reads and mutations are scoped by account and mode; other accounts receive 404. Keys can be listed, created, rolled and revoked under `/v1/api_keys`. Rolling a revoked or already rotated key returns `400` with `API_KEY_INACTIVE`; a previously rotated key remains usable through its configured grace period. Revoking the last non-expiring secret key returns `400` with `LAST_API_KEY`. An operator with database access can recover an account key using `go run ./cmd/payment-admin -account <account-uuid>`; add `-live` for a live key.

One deployment serves test mode and, when configured, live mode with a separate chain and pair of RPC providers. Keys and data remain isolated by merchant and mode. Configure `ADMIN_KEY_ID`, `ADMIN_PUBLIC_KEY` and the externally visible `PUBLIC_ORIGIN` to enable RFC 9421-signed operator account creation and key recovery. The server stores the public key only; invalid and replayed operator signatures return `401` with `SIGNATURE_INVALID` and `SIGNATURE_REPLAYED`, respectively. Operator POST requests support `Idempotency-Key`; a replay omits newly issued secrets. Sign each retry again with a fresh signature because operator signatures are single-use. The signed `POST /v1/admin/accounts/{account}` operation enables or disables live access and returns the first live secret when needed. The local operator command remains available for trusted database administration.

The treasury challenge binds the account, mode, network and wallet. Ownership is checked as an EOA signature or an EIP-1271 contract signature, with contract verification at a finalized checkpoint agreed by both providers. Test changes and the first live treasury take effect immediately; subsequent live changes are delayed 48 hours and can be canceled. A pending change must be canceled before another is submitted, and the active address cannot be submitted again. Treasury changes do not send automatic merchant alerts. Treasury errors use HTTP 400 Problem Details codes `TREASURY_NOT_SET`, `TREASURY_DESTINATION_MISMATCH`, `TREASURY_CHALLENGE_INVALID`, `TREASURY_CHALLENGE_EXPIRED`, `TREASURY_CHALLENGE_USED`, `TREASURY_PROOF_INVALID`, `TREASURY_CHANGE_PENDING`, `TREASURY_UNCHANGED`, and `TREASURY_UNEXPECTED_STATE`. Unknown or other-account challenges return the generic invalid-challenge code.

## Workload and interpretation

A merchant must first configure a treasury matching the workload recipient. k6 currently uses controlled arrival-rate journeys with warm-up, measured repetitions, thresholds, and run metadata for intent creation, idempotent replay, and status reads. It does not submit chain transactions. A separate transaction-attachment workload needs a pool of unique matching local-chain transactions before it can be measured; that scenario is not implemented yet. Health probes are outside timed journeys.

Record chain fixture, RPC mode, chain ID, confirmation policy, service/database/generator limits, versions, and workload settings for every run. Local-chain API throughput and real-network confirmation latency are different measurements and must be reported separately. Do not treat a public RPC provider's rate limit or network conditions as application capacity.

See the [k6 workload guide](load/k6/README.md) for scenario settings and result files.

## Application standards

The application uses these conventions:

| Area | Convention |
|---|---|
| API documentation | Huma-generated OpenAPI |
| Authentication | Account-scoped secret and restricted Bearer API keys |
| Database | PostgreSQL with versioned SQL migrations |
| Persistence | GORM with database constraints for idempotency and transaction uniqueness |
| Amounts | Canonical decimal wei strings from 1 to the uint256 maximum; PostgreSQL `NUMERIC(78,0)` |
| Error handling | [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) `application/problem+json`, stable `code`, UTC `timestamp`, optional `violations` |
| Input validation | 400 malformed JSON, payment state conflict or reused idempotency key with a different request; 422 invalid body fields or path UUID; 409 idempotency key in use |
| Internationalization | `Accept-Language`: English and Turkish; English fallback |
| JSON | `camelCase`; absent optional values omitted |
| Date and time | UTC, [RFC 3339](https://www.rfc-editor.org/rfc/rfc3339) `date-time` |
| Chain status | Dual-provider receipt and finality verification; unresolved receipts are retried |
| Observability | OpenTelemetry OTLP for traces, metrics, and logs |
| Load testing | k6 controlled arrival-rate scenarios with thresholds and metadata |

### Application technologies

| Layer | Technology |
|---|---|
| Framework | Fiber 3.8.0 |
| Runtime | Go 1.27.5 |
| HTTP server | FastHTTP, through Fiber |
| Concurrency | Goroutines |
| Typed API and OpenAPI | Huma 2.41.0 |
| ORM | GORM 1.31.2 |
| Connection pool | `database/sql` |
| Database | PostgreSQL 19 |
| Cache | Not used; payment state is read from PostgreSQL |
| EVM RPC | go-ethereum `ethclient` 1.17.12 |
| Telemetry | OpenTelemetry over OTLP/HTTP |
| Load generator | k6 2.4.0 |
| Linter | golangci-lint v2.16.0 |
| Code quality | SonarCloud |

Runtime packages are organized by responsibility under `internal/`: controllers expose HTTP, services coordinate payment use cases, repositories own persistence, the chain package handles RPC, and a worker reconciles receipts. SQL changes live in `infra/postgres/migrations/` and are not applied through ORM auto-migration.

## Observability

The service sends metrics, traces, and logs to the configured OTLP collector. Every HTTP response includes a server-generated `Request-Id` that can be used to find request errors in logs and the associated trace; each retry receives a new ID. Grafana OTel LGTM is the local stack; the provisioned Go Fiber and k6 dashboards display API, payment, and load telemetry. Metric labels must remain bounded and must not contain payment IDs, addresses, or transaction hashes.

Read [infra/observability/README.md](infra/observability/README.md) for local setup, dashboard provisioning, and interpretation limits.

## Quality and CI

The project-local [Code Quality skill](.agents/skills/code-quality/SKILL.md) defines review and implementation standards. CI runs Go formatting/vet/lint/unit tests, API reference JavaScript unit tests, Helm lint/render validation, and amd64/arm64 image builds. Go and JavaScript coverage reports are sent to Sonar. Sonar coverage excludes only the k6 workload script, which is analyzed for code quality but is not measured by unit tests. The API startup path is included in coverage. On pushes to `main`, CI publishes architecture-specific `amd64-<commit>` and `arm64-<commit>` images, then publishes the multi-architecture `latest` and `sha-<commit>` tags. The image smoke check verifies the non-root user and embedded readiness probe, then starts the image without `DATABASE_URL` and checks that startup fails with the expected configuration error; CI does not run the API against PostgreSQL or an EVM node. Configure the required `DOCKERHUB_TOKEN` secret; `DOCKERHUB_USERNAME` can be set as a repository variable or secret and defaults to `suayb`. CI requires `SONAR_TOKEN` on `main` and waits for the SonarCloud quality gate. No RPC key or API key is committed.

## Docker Compose Support

Compose is optional. The `app` profile starts PostgreSQL, its metrics exporter, Grafana OTel LGTM, and the API. The `load` profile starts the API and k6. Compose pulls the published API image from Docker Hub; `DOCKERHUB_USERNAME` defaults to `suayb` and `PAYMENT_IMAGE_TAG` defaults to `latest`. Set the tag to a published `sha-<commit>` tag for a repeatable run. Compose does not start an EVM node. `COMPOSE_EVM_RPC_URL` and `COMPOSE_EVM_VERIFICATION_RPC_URL` default to ports 8545 and 8546 on `host.docker.internal`; set them to two independent RPC endpoints reachable from the API container. The Compose-specific `COMPOSE_OTEL_EXPORTER_OTLP_ENDPOINT` and `COMPOSE_K6_OTEL_HTTP_EXPORTER_ENDPOINT` default to the LGTM service and can be changed for an external collector. These settings are separate from the host endpoints in `.env.example`. Copy `.env.example` to `.env`, replace the example passwords, provision an account key, and configure the chain before starting the app profile:

```sh
test -f .env || cp .env.example .env
# Edit .env: set POSTGRES_PASSWORD, GRAFANA_ADMIN_PASSWORD, PUBLIC_ORIGIN and EVM_CHAIN_ID.
# Provision the account from a trusted host with access to DATABASE_URL.
# Set both COMPOSE_EVM_RPC_URL and COMPOSE_EVM_VERIFICATION_RPC_URL for the providers.
docker compose --profile app up -d
docker compose ps
```

The SQL files mounted into PostgreSQL's init directory run only when the named data volume is first initialized and empty. Existing databases are not updated automatically when the initial scripts change; the current application requires a database initialized with the current scripts.

The API is available at `http://127.0.0.1:8080`; liveness and readiness are `/livez` and `/readyz`. To run the k6 workload, use the `load` profile; it waits for API readiness and writes result files under `./results` by default:

```sh
docker compose --profile load run --rm k6
```

Stop the Compose services without deleting persistent database or LGTM data:

```sh
docker compose --profile app down
```

`docker compose --profile app down -v` removes the named `postgres-data` and `lgtm-data` volumes and deletes their contents.

See `compose.yaml` and the local observability guide for resource controls and environment variables. The API pool uses `DB_POOL_MAX_CONNS` (default 32), `DB_POOL_MAX_IDLE_CONNS` (default 8), and `DB_CONN_MAX_LIFETIME` (default 30m).

## Helm

The chart deploys the API and can optionally create a k6 Job. PostgreSQL, two independent EVM JSON-RPC endpoints, and an OTLP collector are external to the chart and must be reachable from the cluster. The chart does not apply SQL migrations; apply the SQL files in `infra/postgres/migrations/` out of band, for example with `scripts/migrate.sh` using the target database URL, before deploying. Create the chart's referenced Secret in the same Kubernetes namespace as the Helm release; it must contain `database-url`, `evm-rpc-url`, and `evm-verification-rpc-url`. The optional k6 Job also requires an account `api-key`. Keep the env file outside the repository.

```sh
kubectl create namespace payments --dry-run=client -o yaml | kubectl apply -f -
kubectl --namespace payments create secret generic payment-api-secrets \
  --from-env-file=/secure/path/payment-api.env
```

Validate and render the chart:

```sh
helm lint ./helm/payment-api
helm template payment-api ./helm/payment-api
helm template payment-api ./helm/payment-api --set k6.enabled=true
```

Install or upgrade with the image published by the CI workflow:

```sh
helm upgrade --install payment-api ./helm/payment-api \
  --namespace payments --create-namespace \
  --set image.repository=suayb/decentralized-payment-system-go \
  --set image.tag=latest \
  --wait
helm --namespace payments list
```

The secret env file uses one `key=value` entry per line for `database-url`, `evm-rpc-url`, and `evm-verification-rpc-url`; add `api-key` if enabling the k6 Job. Set `chain.mode` to `test` or `live` for the configured RPC network. The default rolling update keeps existing replicas available while new ones become ready; adjust `updateStrategy` if needed. Enable the optional k6 Job during install or upgrade with `--set k6.enabled=true`. Its readiness init container image can be changed with `k6.waitImage`. The Job writes summary files to ephemeral pod storage by default; copy them before the Job's pod is removed, or set `k6.existingResultsPVC` to a pre-created claim. `databasePool.maxOpenConnections`, `databasePool.maxIdleConnections`, and `databasePool.connectionMaxLifetime` map to the API's three `DB_*` pool settings. Set resource limits and telemetry endpoints in chart values for the target cluster. Remove the release with `helm --namespace payments uninstall payment-api`.

## Results

No benchmark result is published yet. Results will be added only after a reproducible run with the workload, chain fixture, environment, thresholds, and raw summaries recorded.
