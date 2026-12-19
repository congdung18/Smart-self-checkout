-- +goose Up
CREATE TABLE exit_scan_attempts (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id          VARCHAR(64) NOT NULL REFERENCES orders(id),
    store_id          VARCHAR(32) NOT NULL CHECK (btrim(store_id) <> ''),
    idempotency_key   UUID NOT NULL UNIQUE,
    scanned_barcodes  JSONB NOT NULL CHECK (
        jsonb_typeof(scanned_barcodes) = 'array' AND
        jsonb_array_length(scanned_barcodes) > 0
    ),
    comparison        JSONB NOT NULL CHECK (
        jsonb_typeof(comparison) = 'array' AND
        jsonb_array_length(comparison) > 0
    ),
    result            VARCHAR(8) NOT NULL CHECK (result IN ('MATCH', 'MISMATCH')),
    checked_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE UNIQUE INDEX uq_exit_match_order
    ON exit_scan_attempts(order_id) WHERE result = 'MATCH';

CREATE INDEX idx_exit_attempt_history
    ON exit_scan_attempts(order_id, checked_at DESC);
