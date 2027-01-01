CREATE TABLE accounts (
    id UUID PRIMARY KEY,
    name VARCHAR(255) NOT NULL,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    live_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    contact_name VARCHAR(200) NOT NULL DEFAULT '',
    contact_email VARCHAR(254) NOT NULL DEFAULT '',
    due_diligence_reference VARCHAR(200) NOT NULL DEFAULT '',
    due_diligence_reviewed_by VARCHAR(200) NOT NULL DEFAULT '',
    due_diligence_reviewed_at DATE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE admin_signature_replays (
    signature_hash BYTEA PRIMARY KEY CHECK (octet_length(signature_hash) = 32),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX admin_signature_replays_expires_idx ON admin_signature_replays (expires_at);

CREATE TABLE api_keys (
    id UUID PRIMARY KEY,
    account_id UUID NOT NULL REFERENCES accounts(id),
    livemode BOOLEAN NOT NULL,
    kind VARCHAR(16) NOT NULL CHECK (kind IN ('secret', 'restricted')),
    key_hash BYTEA NOT NULL UNIQUE CHECK (octet_length(key_hash) = 32),
    prefix VARCHAR(32) NOT NULL,
    last_four CHAR(4) NOT NULL,
    name VARCHAR(255) NOT NULL DEFAULT '',
    permissions JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ
);

CREATE INDEX api_keys_account_mode_idx ON api_keys (account_id, livemode);

CREATE TABLE account_audits (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    account_id UUID NOT NULL REFERENCES accounts(id),
    livemode BOOLEAN NOT NULL,
    actor_key_id UUID REFERENCES api_keys(id),
    action VARCHAR(32) NOT NULL,
    reason VARCHAR(1024) NOT NULL DEFAULT '',
    key_id UUID REFERENCES api_keys(id),
    related_key_id UUID REFERENCES api_keys(id),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE FUNCTION reject_account_audit_mutation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit history is append-only';
END;
$$;

CREATE TRIGGER account_audits_no_update BEFORE UPDATE OR DELETE ON account_audits
FOR EACH ROW EXECUTE FUNCTION reject_account_audit_mutation();

CREATE TABLE chain_checkpoints (
    chain_id BIGINT PRIMARY KEY CHECK (chain_id > 0),
    block_number BIGINT NOT NULL DEFAULT 0 CHECK (block_number >= 0),
    block_hash VARCHAR(66) NOT NULL DEFAULT '',
    revision BIGINT NOT NULL DEFAULT 0 CHECK (revision >= 0),
    initialized BOOLEAN NOT NULL DEFAULT FALSE,
    frozen BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK (NOT initialized OR block_hash ~ '^0x[0-9a-f]{64}$')
);

CREATE TABLE treasury_challenges (
    id UUID PRIMARY KEY,
    account_id UUID NOT NULL REFERENCES accounts(id),
    livemode BOOLEAN NOT NULL,
    chain_id BIGINT NOT NULL CHECK (chain_id > 0),
    address VARCHAR(42) NOT NULL,
    message TEXT NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE treasuries (
    id UUID PRIMARY KEY,
    account_id UUID NOT NULL REFERENCES accounts(id),
    livemode BOOLEAN NOT NULL,
    chain_id BIGINT NOT NULL CHECK (chain_id > 0),
    address VARCHAR(42) NOT NULL,
    status VARCHAR(16) NOT NULL CHECK (status IN ('active', 'pending', 'replaced', 'canceled')),
    effective_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX treasuries_active_idx ON treasuries (account_id, livemode, chain_id) WHERE status = 'active';
CREATE UNIQUE INDEX treasuries_pending_idx ON treasuries (account_id, livemode, chain_id) WHERE status = 'pending';
CREATE INDEX treasuries_due_idx ON treasuries (effective_at) WHERE status = 'pending';

CREATE TABLE treasury_events (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    treasury_id UUID NOT NULL REFERENCES treasuries(id),
    actor_key_id UUID REFERENCES api_keys(id),
    action VARCHAR(32) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TRIGGER treasury_events_no_update BEFORE UPDATE OR DELETE ON treasury_events
FOR EACH ROW EXECUTE FUNCTION reject_account_audit_mutation();

CREATE TABLE shared_auth_buckets (
    digest BYTEA PRIMARY KEY CHECK (octet_length(digest) = 32),
    tokens DOUBLE PRECISION NOT NULL CHECK (tokens >= 0),
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX shared_auth_buckets_updated_idx ON shared_auth_buckets (updated_at);

CREATE TABLE shared_auth_reservations (
    id UUID PRIMARY KEY,
    digest BYTEA NOT NULL REFERENCES shared_auth_buckets(digest) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX shared_auth_reservations_bucket_idx ON shared_auth_reservations (digest);

CREATE TABLE shared_rate_windows (
    bucket TEXT PRIMARY KEY,
    window_start TIMESTAMPTZ NOT NULL,
    count INTEGER NOT NULL CHECK (count > 0)
);
CREATE INDEX shared_rate_windows_start_idx ON shared_rate_windows (window_start);

CREATE TABLE payments (
    id UUID PRIMARY KEY,
    account_id UUID NOT NULL REFERENCES accounts(id),
    livemode BOOLEAN NOT NULL,
    idempotency_key VARCHAR(128) NOT NULL UNIQUE,
    chain_id BIGINT NOT NULL CHECK (chain_id > 0),
    payer_address VARCHAR(42) NOT NULL,
    recipient_address VARCHAR(42) NOT NULL,
    deposit_address VARCHAR(42) UNIQUE,
    deposit_factory VARCHAR(42),
    deposit_salt VARCHAR(66),
    discovery_next_block NUMERIC(20,0),
    amount_wei NUMERIC(78, 0) NOT NULL CHECK (amount_wei >= 1 AND amount_wei <= 115792089237316195423570985008687907853269984665640564039457584007913129639935),
    status VARCHAR(16) NOT NULL CHECK (status IN ('pending', 'expired', 'submitted', 'confirmed', 'failed', 'reorged')),
    transaction_hash VARCHAR(66) UNIQUE,
    transaction_nonce NUMERIC(20,0),
    replacement_hash VARCHAR(66),
    receipt_block_hash VARCHAR(66),
    finality_verified BOOLEAN NOT NULL DEFAULT FALSE,
    reconciliation_version BIGINT NOT NULL DEFAULT 0 CHECK (reconciliation_version >= 0),
    expires_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX payments_status_updated_at_idx ON payments (livemode, chain_id, status, updated_at);
CREATE INDEX payments_payer_created_at_idx ON payments (payer_address, created_at DESC);

CREATE TABLE payment_discovery_hints (
    payment_id UUID PRIMARY KEY REFERENCES payments(id) ON DELETE CASCADE,
    transaction_hash VARCHAR(66) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX payment_discovery_hints_created_idx ON payment_discovery_hints (created_at);

CREATE TABLE payment_deposits (
    id UUID PRIMARY KEY,
    payment_id UUID NOT NULL REFERENCES payments(id),
    transaction_hash VARCHAR(66) NOT NULL UNIQUE,
    transaction_nonce NUMERIC(20,0) NOT NULL CHECK (transaction_nonce >= 0),
    sender_address VARCHAR(42) NOT NULL,
    amount_wei NUMERIC(78,0) NOT NULL CHECK (amount_wei > 0),
    classification VARCHAR(24) NOT NULL CHECK (classification IN ('matched', 'early', 'late', 'underpaid', 'overpaid', 'duplicate', 'unexpected_sender')),
    timing VARCHAR(16) NOT NULL CHECK (timing IN ('early', 'on_time', 'late')),
    amount_relation VARCHAR(16) NOT NULL CHECK (amount_relation IN ('underpaid', 'exact', 'overpaid')),
    sender_matches BOOLEAN NOT NULL,
    additional BOOLEAN NOT NULL,
    block_number BIGINT NOT NULL CHECK (block_number >= 0),
    transaction_index BIGINT NOT NULL CHECK (transaction_index >= 0),
    block_hash VARCHAR(66) NOT NULL,
    block_time TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (payment_id, block_number, transaction_index)
);
CREATE INDEX payment_deposits_payment_block_idx ON payment_deposits(payment_id, block_number, transaction_index, id);

CREATE TABLE payment_transaction_hashes (
    transaction_hash VARCHAR(66) PRIMARY KEY,
    payment_id UUID NOT NULL REFERENCES payments(id)
);

CREATE TABLE payment_events (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    payment_id UUID NOT NULL REFERENCES payments(id),
    from_status VARCHAR(16),
    to_status VARCHAR(16) NOT NULL CHECK (to_status IN ('pending', 'expired', 'submitted', 'confirmed', 'failed', 'reorged')),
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
