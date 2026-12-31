CREATE TABLE idempotency_keys (
    key VARCHAR(255) PRIMARY KEY,
    fingerprint BYTEA NOT NULL,
    owner UUID NOT NULL,
    response JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX idempotency_keys_created_at_idx ON idempotency_keys (created_at);
