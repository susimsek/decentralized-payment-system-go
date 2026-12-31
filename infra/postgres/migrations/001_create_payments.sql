CREATE TABLE chain_checkpoints (
    chain_id BIGINT PRIMARY KEY CHECK (chain_id > 0),
    block_number BIGINT NOT NULL DEFAULT 0 CHECK (block_number >= 0),
    block_hash VARCHAR(66) NOT NULL DEFAULT '',
    revision BIGINT NOT NULL DEFAULT 0 CHECK (revision >= 0),
    initialized BOOLEAN NOT NULL DEFAULT FALSE,
    frozen BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK (NOT initialized OR block_hash ~ '^0x[0-9a-f]{64}$')
);

CREATE TABLE payments (
    id UUID PRIMARY KEY,
    idempotency_key VARCHAR(128) NOT NULL UNIQUE,
    chain_id BIGINT NOT NULL CHECK (chain_id > 0),
    payer_address VARCHAR(42) NOT NULL,
    recipient_address VARCHAR(42) NOT NULL,
    amount_wei NUMERIC(78, 0) NOT NULL CHECK (amount_wei > 0),
    status VARCHAR(16) NOT NULL CHECK (status IN ('pending', 'submitted', 'confirmed', 'failed', 'reorged')),
    transaction_hash VARCHAR(66) UNIQUE,
    receipt_block_hash VARCHAR(66),
    finality_verified BOOLEAN NOT NULL DEFAULT FALSE,
    reconciliation_version BIGINT NOT NULL DEFAULT 0 CHECK (reconciliation_version >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX payments_status_updated_at_idx ON payments (status, updated_at);
CREATE INDEX payments_payer_created_at_idx ON payments (payer_address, created_at DESC);

CREATE TABLE payment_events (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    payment_id UUID NOT NULL REFERENCES payments(id),
    from_status VARCHAR(16),
    to_status VARCHAR(16) NOT NULL CHECK (to_status IN ('pending', 'submitted', 'confirmed', 'failed', 'reorged')),
    reason VARCHAR(128) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX payment_events_payment_created_idx ON payment_events (payment_id, created_at, id);

CREATE FUNCTION reject_payment_event_mutation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'payment_events is append-only';
END;
$$;

CREATE TRIGGER payment_events_no_update BEFORE UPDATE OR DELETE ON payment_events
FOR EACH ROW EXECUTE FUNCTION reject_payment_event_mutation();
