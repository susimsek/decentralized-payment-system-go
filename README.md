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
4. [Payment flow](#payment-flow)
5. [Workload and interpretation](#workload-and-interpretation)
6. [Application standards](#application-standards)
   - [Application technologies](#application-technologies)
7. [Observability](#observability)
8. [Quality and CI](#quality-and-ci)
9. [Docker Compose Support](#docker-compose-support)
10. [Helm](#helm)
11. [Results](#results)

## Requirements

For local development and load testing:

- Go `1.27.5`, PostgreSQL `19`, and `psql` for running the API and applying migrations
- Two independently operated EVM JSON-RPC endpoints with matching `EVM_CHAIN_ID` and `finalized` block support
- k6 `2.4.0`, Python `3`, and `curl` _(optional, for local load testing)_
- Grafana OTel LGTM _(optional, for local observability)_
- Docker and Docker Compose _(optional, for container deployment)_
- Kubernetes `1.24+`, `kubectl`, and Helm `3` _(optional, for Kubernetes deployment)_

## Project scope

The first version supports one configured EVM network and native-asset transfers. It stores payment intents, attaches client-signed transaction hashes after checking the transaction, and reconciles receipts against a configurable confirmation depth and a provider-agreed finalized checkpoint. It does not build a blockchain or hold keys, funds, or card data.

Token contracts, server-side signing/broadcast, swaps, bridges, fiat settlement, and card processing are outside the initial scope. See [GOALS.md](GOALS.md) and [PLANS.md](PLANS.md) for implementation status.

## Run Locally

Normal local development uses installed PostgreSQL and two independent EVM JSON-RPC endpoints. Docker is optional.

```sh
test -f .env || cp .env.example .env
```

Create the local database and role if needed, then apply the versioned SQL migration. Set `DATABASE_URL`, `EVM_RPC_URL`, `EVM_VERIFICATION_RPC_URL`, `EVM_CHAIN_ID`, and a random `API_KEY` in `.env`. Start the API:

```sh
set -a
source .env
set +a
./scripts/migrate.sh
./scripts/run-local.sh
```

Liveness is available at `GET /livez`; readiness at `GET /readyz` checks PostgreSQL and both configured EVM RPCs and their finalized checkpoint. The API listens on port `8080` by default. API requests require `Authorization: Bearer <API_KEY>`. See [scripts/README.md](scripts/README.md) for local environment setup and the optional benchmark runner.

## Payment flow

1. `POST /v1/payments` creates an intent. Send the payer and recipient EVM addresses, integer `amountWei`, and optionally an `Idempotency-Key` header for safe retries.
2. The client builds, signs, and broadcasts the native-asset transfer using its wallet.
3. `POST /v1/payments/{id}/transaction` attaches the resulting transaction hash. The API checks chain ID, recovered sender, recipient, exact integer value, and that the transaction is not a contract call.
4. A background reconciler reads the receipt and applies `pending`, `submitted`, `confirmed`, `failed`, or `reorged` state transitions. A transaction is not considered confirmed merely because it was broadcast.
5. `GET /v1/payments/{id}` returns the latest persisted status.

Both providers must agree on receipt evidence and a finalized checkpoint before a payment is confirmed or failed. The accepted checkpoint is persisted per chain. A lagging finalized head is retried; contradictory checkpoint hashes freeze the checkpoint, make readiness fail and prevent subsequent chain-state updates until investigated. A monitor checks the checkpoint every ten minutes even without payment traffic. Missing or unverifiable receipts retain the last observed status and are retried. This demo does not prove transaction replacement or implement Phala Pay’s separate payment finality watcher; unresolved receipts may remain unresolved. Providers must be independently operated: distinct URLs alone do not establish independence.

Payment responses include `finalized`. Previously confirmed or failed records without verified finality are exposed as `submitted` until reconciliation verifies them. The updated initial PostgreSQL schema contains the finality field; databases created with an older schema must be initialized with the current scripts before running this version.

If a checkpoint freezes, investigate both providers and independently verify the previously accepted height and hash before recovery. After the conflict has been resolved, an operator may clear only the `frozen` flag for that chain and increment `revision` in one database transaction; preserve the accepted height and hash. If the conflict persists, the next check freezes it again. No automatic reset is performed.

Amounts are decimal integer strings in the configured asset's smallest unit. Floating-point amounts are not accepted. Transaction hashes are database-unique, and status history is append-only.

For either `POST`, an optional `Idempotency-Key` retains the first response for 24 hours. A matching retry returns that response with `Idempotent-Replayed: true`; use `GET` for the current payment state. Reusing a key with a different method, target, or body returns `400`, and a request still in progress returns `409`. PostgreSQL commits payment changes and the stored response together. The current shared service credential provides one global key scope. After 24 hours, a reused key can execute a new request.

The current `API_KEY` is a single service credential for local/MVP access. It is not merchant-scoped identity or a production account model.

## Workload and interpretation

k6 currently uses controlled arrival-rate journeys with warm-up, measured repetitions, thresholds, and run metadata for intent creation, idempotent replay, and status reads. It does not submit chain transactions. A separate transaction-attachment workload needs a pool of unique matching local-chain transactions before it can be measured; that scenario is not implemented yet. Health probes are outside timed journeys.

Record chain fixture, RPC mode, chain ID, confirmation policy, service/database/generator limits, versions, and workload settings for every run. Local-chain API throughput and real-network confirmation latency are different measurements and must be reported separately. Do not treat a public RPC provider's rate limit or network conditions as application capacity.

See the [k6 workload guide](load/k6/README.md) for scenario settings and result files.

## Application standards

The application uses these conventions:

| Area | Convention |
|---|---|
| API documentation | Huma-generated OpenAPI |
| Authentication | Configured API key for the initial service boundary |
| Database | PostgreSQL with versioned SQL migrations |
| Persistence | GORM with database constraints for idempotency and transaction uniqueness |
| Amounts | Positive integer strings in the native asset's smallest unit; PostgreSQL `NUMERIC(78,0)` |
| Error handling | [RFC 9457](https://www.rfc-editor.org/rfc/rfc9457) `application/problem+json`, stable `code`, UTC `timestamp`, optional `violations` |
| Input validation | 400 malformed JSON or reused idempotency key with a different request; 422 invalid body fields or path UUID; 409 state conflict or idempotency key in use |
| Internationalization | `Accept-Language`: English and Turkish; English fallback |
| JSON | `camelCase`; absent optional values omitted |
| Date and time | UTC, [RFC 3339](https://www.rfc-editor.org/rfc/rfc3339) `date-time` |
| Chain status | Receipt-aware confirmation policy with reorg reconciliation |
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

The project-local [Code Quality skill](.agents/skills/code-quality/SKILL.md) defines review and implementation standards. CI runs Go formatting/vet/lint/unit tests with coverage, Helm lint/render validation, and amd64/arm64 image builds. Sonar coverage excludes only the k6 workload script, which is analyzed for code quality but is not measured by Go unit tests. The API startup path is included in coverage. On pushes to `main`, CI publishes architecture-specific `amd64-<commit>` and `arm64-<commit>` images, then publishes the multi-architecture `latest` and `sha-<commit>` tags. The image smoke check verifies the non-root user and embedded readiness probe, then starts the image without `DATABASE_URL` and checks that startup fails with the expected configuration error; CI does not run the API against PostgreSQL or an EVM node. Configure the required `DOCKERHUB_TOKEN` secret; `DOCKERHUB_USERNAME` can be set as a repository variable or secret and defaults to `suayb`. CI requires `SONAR_TOKEN` on `main` and waits for the SonarCloud quality gate. No RPC key or API key is committed.

## Docker Compose Support

Compose is optional. The `app` profile starts PostgreSQL, its metrics exporter, Grafana OTel LGTM, and the API. The `load` profile starts the API and k6. Compose pulls the published API image from Docker Hub; `DOCKERHUB_USERNAME` defaults to `suayb` and `PAYMENT_IMAGE_TAG` defaults to `latest`. Set the tag to a published `sha-<commit>` tag for a repeatable run. Compose does not start an EVM node. `COMPOSE_EVM_RPC_URL` and `COMPOSE_EVM_VERIFICATION_RPC_URL` default to ports 8545 and 8546 on `host.docker.internal`; set them to two independent RPC endpoints reachable from the API container. The Compose-specific `COMPOSE_OTEL_EXPORTER_OTLP_ENDPOINT` and `COMPOSE_K6_OTEL_HTTP_EXPORTER_ENDPOINT` default to the LGTM service and can be changed for an external collector. These settings are separate from the host endpoints in `.env.example`. Copy `.env.example` to `.env`, replace the example passwords and `API_KEY`, and configure the chain before starting the app profile:

```sh
test -f .env || cp .env.example .env
# Edit .env: set POSTGRES_PASSWORD, GRAFANA_ADMIN_PASSWORD, API_KEY, and EVM_CHAIN_ID.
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

The chart deploys the API and can optionally create a k6 Job. PostgreSQL, two independent EVM JSON-RPC endpoints, and an OTLP collector are external to the chart and must be reachable from the cluster. The chart does not apply SQL migrations; apply the SQL files in `infra/postgres/migrations/` out of band, for example with `scripts/migrate.sh` using the target database URL, before deploying. Create the chart's referenced Secret in the same Kubernetes namespace as the Helm release; it must contain `database-url`, `evm-rpc-url`, `evm-verification-rpc-url`, and `api-key`. Keep the env file outside the repository.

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

The secret env file uses one `key=value` entry per line for `database-url`, `evm-rpc-url`, `evm-verification-rpc-url`, and `api-key`. The default rolling update keeps existing replicas available while new ones become ready; adjust `updateStrategy` if needed. Enable the optional k6 Job during install or upgrade with `--set k6.enabled=true`. Its readiness init container image can be changed with `k6.waitImage`. The Job writes summary files to ephemeral pod storage by default; copy them before the Job's pod is removed, or set `k6.existingResultsPVC` to a pre-created claim. `databasePool.maxOpenConnections`, `databasePool.maxIdleConnections`, and `databasePool.connectionMaxLifetime` map to the API's three `DB_*` pool settings. Set resource limits and telemetry endpoints in chart values for the target cluster. Remove the release with `helm --namespace payments uninstall payment-api`.

## Results

No benchmark result is published yet. Results will be added only after a reproducible run with the workload, chain fixture, environment, thresholds, and raw summaries recorded.
