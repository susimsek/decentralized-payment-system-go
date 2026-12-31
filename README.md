# Decentralized Payment System with Go

[![CI](https://github.com/susimsek/decentralized-payment-system-go/actions/workflows/ci.yml/badge.svg)](https://github.com/susimsek/decentralized-payment-system-go/actions/workflows/ci.yml)
[![Quality Gate](https://img.shields.io/sonar/quality_gate/susimsek_decentralized-payment-system-go?server=https%3A%2F%2Fsonarcloud.io&label=SonarCloud%20Quality%20Gate)](https://sonarcloud.io/summary/new_code?id=susimsek_decentralized-payment-system-go&branch=main)
[![Coverage](https://img.shields.io/sonar/coverage/susimsek_decentralized-payment-system-go?server=https%3A%2F%2Fsonarcloud.io&label=SonarCloud%20Coverage)](https://sonarcloud.io/summary/new_code?id=susimsek_decentralized-payment-system-go&branch=main)
[![Go](https://img.shields.io/badge/Go-1.27.5-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Fiber](https://img.shields.io/badge/Fiber-3.8.0-00ACD7?logo=go&logoColor=white)](https://gofiber.io/)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-19-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org/)
[![k6](https://img.shields.io/badge/k6-2.4.0-7D64FF?logo=k6&logoColor=white)](https://grafana.com/oss/k6/)
[![OpenTelemetry](https://img.shields.io/badge/OpenTelemetry-OTLP-000000?logo=opentelemetry&logoColor=white)](https://opentelemetry.io/)
[![Docker](https://img.shields.io/badge/Docker-Containerized-2496ED?logo=docker&logoColor=white)](https://www.docker.com/)
[![Helm](https://img.shields.io/badge/Helm-Chart-0F1689?logo=helm&logoColor=white)](https://helm.sh/)

A non-custodial Go API for creating and tracking native-asset payments on one configured EVM network. Clients sign and broadcast transactions with their own wallets. The service verifies transactions and receipts through JSON-RPC; it never stores or uses wallet private keys.

![Payment architecture: client wallet, k6, payment service, EVM network, PostgreSQL, and Grafana OTel LGTM](img/ovr.png)

The wallet broadcasts directly to the EVM network; the API verifies and tracks payment state. Go, PostgreSQL, Grafana, and Ethereum marks use [Dashboard Icons](https://dashboardicons.com/). The k6 mark follows the benchmark overview; the wallet uses [Lucide](https://lucide.dev/icons/wallet), and the payment-service mark uses [Google Material Symbols](https://fonts.google.com/icons).

## Table of Contents

1. [Project scope](#project-scope)
2. [Run locally](#run-locally)
3. [Payment flow](#payment-flow)
4. [Workload and interpretation](#workload-and-interpretation)
5. [Application standards](#application-standards)
6. [Architecture and technologies](#architecture-and-technologies)
7. [Observability](#observability)
8. [Quality and CI](#quality-and-ci)
9. [Docker Compose](#docker-compose)
10. [Helm](#helm)
11. [Results](#results)

## Project scope

The first version supports one configured EVM network and native-asset transfers. It stores payment intents, attaches client-signed transaction hashes after checking the transaction, and reconciles receipts against a configurable confirmation depth. It does not build a blockchain or hold keys, funds, or card data.

Token contracts, server-side signing/broadcast, swaps, bridges, fiat settlement, and card processing are outside the initial scope. See [GOALS.md](GOALS.md) and [PLANS.md](PLANS.md) for implementation status.

## Run locally

Normal local development uses installed PostgreSQL and an EVM JSON-RPC endpoint. Docker is optional.

```sh
cp .env.example .env
```

Create the local database and role if needed, then apply the versioned SQL migration. Set `DATABASE_URL`, `EVM_RPC_URL`, `EVM_CHAIN_ID`, and a random `API_KEY` in `.env`. Start the API:

```sh
set -a
source .env
set +a
./scripts/migrate.sh
./scripts/run-local.sh
```

Liveness is available at `GET /livez`; readiness at `GET /readyz` checks PostgreSQL and the configured EVM RPC. The API listens on port `8080` by default. API requests require `X-API-Key`.

## Payment flow

1. `POST /v1/payments` creates an intent. Send the payer and recipient EVM addresses, integer `amountWei`, and an `Idempotency-Key` header.
2. The client builds, signs, and broadcasts the native-asset transfer using its wallet.
3. `POST /v1/payments/{id}/transaction` attaches the resulting transaction hash. The API checks chain ID, recovered sender, recipient, exact integer value, and that the transaction is not a contract call.
4. A background reconciler reads the receipt and applies `pending`, `submitted`, `confirmed`, `failed`, or `reorged` state transitions. A transaction is not considered confirmed merely because it was broadcast.
5. `GET /v1/payments/{id}` returns the latest persisted status.

Amounts are decimal integer strings in the configured asset's smallest unit. Floating-point amounts are not accepted. Idempotency keys and transaction hashes are database-unique, and status history is append-only.

The current `API_KEY` is a single service credential for local/MVP access. It is not merchant-scoped identity or a production account model.

## Workload and interpretation

k6 currently uses controlled arrival-rate journeys with warm-up, measured repetitions, thresholds, and run metadata for intent creation, idempotent replay, and status reads. It does not submit chain transactions. A separate transaction-attachment workload needs a pool of unique matching local-chain transactions before it can be measured; that scenario is not implemented yet. Health probes are outside timed journeys.

Record chain fixture, RPC mode, chain ID, confirmation policy, service/database/generator limits, versions, and workload settings for every run. Local-chain API throughput and real-network confirmation latency are different measurements and must be reported separately. Do not treat a public RPC provider's rate limit or network conditions as application capacity.

## Application standards

| Area | Convention |
|---|---|
| API documentation | Huma-generated OpenAPI |
| API authentication | Configured API key for the initial service boundary |
| Database | PostgreSQL with versioned SQL migrations |
| Persistence | GORM with database constraints for idempotency and transaction uniqueness |
| Amounts | Positive integer strings in the native asset's smallest unit; PostgreSQL `NUMERIC(78,0)` |
| Error handling | RFC 9457 `application/problem+json`, stable `code`, UTC `timestamp`, optional `violations` |
| Input validation | 400 malformed request; 422 well-formed invalid fields; 409 state/idempotency conflict |
| Localization | `Accept-Language`: English and Turkish; English fallback |
| JSON | `camelCase`; absent optional values omitted |
| Date and time | UTC, RFC 3339 `date-time` |
| Chain status | Receipt-aware confirmation policy with reorg reconciliation |
| Observability | OpenTelemetry OTLP for traces, metrics, and logs |
| Load testing | k6 controlled arrival-rate scenarios with thresholds and metadata |

## Architecture and technologies

| Layer | Technology |
|---|---|
| Runtime | Go 1.27.5 |
| HTTP | Fiber 3.8.0 |
| Typed API and OpenAPI | Huma 2.41.0 |
| ORM and pool | GORM 1.31.2 / `database/sql` |
| Database | PostgreSQL 19 |
| EVM RPC | go-ethereum `ethclient` 1.17.12 |
| Telemetry | OpenTelemetry over OTLP/HTTP |
| Load generator | k6 2.4.0 |
| Static analysis | golangci-lint and SonarCloud |

Runtime packages are organized by responsibility under `internal/`: controllers expose HTTP, services coordinate payment use cases, repositories own persistence, the chain package handles RPC, and a worker reconciles receipts. SQL changes live in `infra/postgres/migrations/` and are not applied through ORM auto-migration.

## Observability

The service sends metrics, traces, and logs to the configured OTLP collector. Grafana OTel LGTM is the local stack; dashboards separate API and k6 service telemetry. Metric labels must remain bounded and must not contain payment IDs, addresses, or transaction hashes.

Read [infra/observability/README.md](infra/observability/README.md) for local setup, dashboard provisioning, and interpretation limits.

## Quality and CI

The project-local [Code Quality skill](.agents/skills/code-quality/SKILL.md) defines review and implementation standards. CI runs Go formatting/vet/lint/tests with coverage, Helm lint/render validation, and amd64/arm64 image builds without publishing. The image smoke check verifies the non-root user and embedded readiness probe, then starts the image without `DATABASE_URL` and checks that startup fails with the expected configuration error. It does not run the API against PostgreSQL or an EVM node. When `SONAR_TOKEN` is configured, CI also waits for the SonarCloud quality gate. Credentials are supplied through GitHub secrets; no RPC key or API key is committed. SonarCloud badges become live after the project is provisioned and analysis has run.

## Docker Compose

Compose is optional. It can start PostgreSQL and LGTM, while the API uses a host-installed local EVM RPC endpoint through `host.docker.internal` by default. Configure `API_KEY` and chain settings in `.env`, then start the application profile:

```sh
docker compose --profile app up --build
```

To run the k6 workload in Compose, use the `load` profile; it starts the API and waits for readiness:

```sh
docker compose --profile load run --rm k6
```

See `compose.yaml` and the local observability guide for resource controls and environment variables.
The API pool uses `DB_POOL_MAX_CONNS` (default 32), `DB_POOL_MAX_IDLE_CONNS` (default 8), and `DB_CONN_MAX_LIFETIME` (default 30m); Compose passes these environment values into the container.

## Helm

The Helm chart deploys the API and can optionally create a k6 Job. PostgreSQL and an EVM RPC endpoint are configured separately. Review and set secrets and resource limits before installing; the default values are development-oriented examples. `databasePool.maxOpenConnections`, `databasePool.maxIdleConnections`, and `databasePool.connectionMaxLifetime` map to the API's three `DB_*` pool settings. The k6 Job writes summary files to ephemeral pod storage by default; copy them from the completed pod before deleting it, or set `k6.existingResultsPVC` to an existing claim for persistent output. OTLP metrics remain in the configured observability backend.

## Results

No benchmark result is published yet. Results will be added only after a reproducible run with the workload, chain fixture, environment, thresholds, and raw summaries recorded.
