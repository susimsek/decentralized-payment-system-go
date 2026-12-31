# Benchmark method

## Scenarios

The benchmark must keep application-path throughput distinct from chain finality. The intended scenarios are:

1. **Intent and read path:** create an idempotent payment intent and read it back using isolated test keys and unique payment data.
2. **Transaction attachment:** use a pool of unique, pre-created local-chain transactions whose sender, recipient, chain, and value match the intent. A transaction hash is single-use.
3. **Reconciliation:** measure receipt polling and state updates separately from API request throughput.
4. **Network confirmation:** report separately as end-to-end latency for the explicitly named test/public network and RPC provider.

No benchmark should reuse a transaction hash across intents or count a broadcast as a confirmed payment. A local EVM fixture is the repeatable baseline; public-network latency is not an application-capacity result.

## Run discipline

- Use an open arrival-rate workload with the same warm-up, measured duration, repetitions, thresholds, and metadata capture for every comparable run.
- Keep readiness checks outside timed journeys. Check dropped iterations and generator CPU/memory before interpreting offered load.
- Record Go/Fiber/Huma/ORM versions, PostgreSQL version, EVM client/node, chain ID, RPC mode, confirmation policy, CPU/memory limits, k6 version, offered rate, and result artifacts.
- Keep the same seed/fixture plan and database state policy for each candidate/run. Never truncate payment tables containing user data.
- Export k6 telemetry consistently across runs. OTLP export adds load-generator overhead.
- Preserve raw summaries, logs, environment metadata, database activity samples, and dashboard views with each recorded result.
- Do not publish capacity or optimization claims from a smoke run or a different workload mix.

## Result interpretation

The client measures HTTP round-trip time; the service measures server-side request and dependency spans. Receipt finality is a third timing boundary. Report these as separate signals. Label local-chain and public-network data explicitly, and include actual achieved request rate rather than only the configured rate.
