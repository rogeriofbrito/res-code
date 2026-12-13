CREATE TYPE experiment_status AS ENUM ('PENDING', 'RECONCILED', 'FAILED');

CREATE TABLE experiments (
    id              UUID PRIMARY KEY,
    idempotency_key TEXT UNIQUE,
    name            TEXT NOT NULL,
    spec            JSONB NOT NULL,
    status          experiment_status NOT NULL DEFAULT 'PENDING',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX experiments_claimable_idx
    ON experiments (created_at)
    WHERE status = 'PENDING';
