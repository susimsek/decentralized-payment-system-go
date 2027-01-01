# Architecture

## Boundary

The API is a coordinator and observer for client-signed EVM native-asset transfers. It creates payment intents, validates transaction data through read-only JSON-RPC, stores payment state, and reconciles receipts. A wallet remains responsible for signing and broadcasting.

## Runtime flow

```mermaid
sequenceDiagram
    participant Client
    participant API as Fiber and Huma API
    participant Service
    participant DB as PostgreSQL
    participant Wallet
    participant Chain as EVM RPC
    participant Worker as Receipt reconciler

    Client->>API: Create intent + Idempotency-Key
    API->>Service: Validate addresses and integer amount
    Service->>DB: Insert payment + initial event
    DB-->>Client: Intent ID and payment details
    Client->>Wallet: Build and sign native transfer
    Wallet->>Chain: Broadcast signed transaction
    Client->>API: Attach transaction hash
    API->>Chain: Verify chain, sender, recipient, amount
    API->>DB: Store hash + submitted event
    Worker->>DB: Read bounded reconciliation batch
    Worker->>Chain: Read receipt and chain head
    Worker->>DB: Atomically update status + append event
    Client->>API: Read payment status
    API->>DB: Read latest state
```

## Package responsibilities

- `controller`: Fiber routes, Huma operations, API-key boundary, validation and Problem Details mapping.
- `service`: intent creation, idempotency behavior, transaction attachment, and state reconciliation policy.
- `repository`: PostgreSQL operations and atomic payment/event updates.
- `chain`: read-only EVM RPC calls, chain identity, transaction verification, receipts, and confirmation depth.
- `worker`: bounded periodic reconciliation and shutdown-aware scheduling.
- `telemetry`: OTLP providers, runtime metrics, structured log bridge, and graceful shutdown.

## Persistence

`payments` is the current state projection. `payment_events` is append-only and records each state transition. Amount is stored as `NUMERIC(78,0)`; API values remain decimal integer strings. Unique constraints protect idempotency keys and transaction hashes. Migrations are applied explicitly and do not reset data.

## State model

```text
pending -> submitted -> confirmed
                     -> failed
                     -> reorged -> submitted/confirmed
```

`pending` means the intent exists. `submitted` means a matching transaction is known but is not yet final under the configured policy. `confirmed` requires matching successful receipts, sufficient depth and an agreed finalized checkpoint on both providers. `failed` requires matching failed receipts and the same finality checks. A formerly finalized payment with contradictory new evidence remains in its last state and raises a provider-disagreement alert.

Temporary RPC/provider errors, missing or noncanonical receipts, and lagging or contradictory evidence do not change the last payment state. An unresolved receipt is retried and may remain unresolved indefinitely; the stored status is the last verified observation, not proof that the receipt is still canonical. The service persists the agreed checkpoint and checks both providers against its previously accepted hash. A lagging head is retried; a conflicting finalized hash freezes the checkpoint until operator review. Finalization writes hold a shared checkpoint row lock and reject an obsolete revision, fencing concurrent freezes and advances. The checkpoint monitor also runs independently of payments. Operators must ensure independent providers and appropriate chain finality semantics. The service does not implement a separate payment finality watcher or prove replacement transactions.

## Security boundary

Bearer API keys identify a merchant account and test/live mode. Secret keys manage account keys; restricted keys have explicit payment permissions. The API stores only key hashes, scopes payment queries and idempotency to the authenticated account and mode, and denies key management to restricted keys. One process serves the configured test network and optional separate live network, each with independent RPC providers. Accounts and recovery keys can be provisioned through an RFC 9421-signed operator API or the database operator CLI. Treasury destinations require a wallet ownership challenge; changes to an existing live treasury are delayed 48 hours. Treasury changes do not send automatic merchant alerts. Rate limiting is not implemented. The server does not accept wallet private keys, sign transactions, or broadcast.
