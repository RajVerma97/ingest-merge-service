-- +goose Up
CREATE TABLE idempotency_keys (
    scope         TEXT NOT NULL,
    key           TEXT NOT NULL,
    request_hash  TEXT NOT NULL,
    response_body JSONB,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (scope, key)
);

CREATE TABLE ingest_runs (
    id               BIGSERIAL PRIMARY KEY,
    public_id        UUID NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    source           TEXT NOT NULL,
    schema_version   TEXT NOT NULL DEFAULT 'v1',
    mode             TEXT NOT NULL CHECK (mode IN ('http', 'file')),
    location         TEXT NOT NULL,
    status           TEXT NOT NULL DEFAULT 'PENDING'
                     CHECK (status IN ('PENDING', 'RUNNING', 'COMPLETED', 'FAILED')),
    cursor           TEXT NOT NULL DEFAULT '',
    pages_fetched    INT NOT NULL DEFAULT 0,
    records_landed   INT NOT NULL DEFAULT 0,
    records_rejected INT NOT NULL DEFAULT 0,
    last_error       TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at     TIMESTAMPTZ
);

-- Append-only landing layer: every distinct version of every source record.
-- UNIQUE (source, source_record_key, content_hash) makes replays no-ops.
CREATE TABLE raw_records (
    id                BIGSERIAL PRIMARY KEY,
    ingest_run_id     BIGINT NOT NULL REFERENCES ingest_runs(id),
    source            TEXT NOT NULL,
    schema_version    TEXT NOT NULL,
    source_record_key TEXT NOT NULL,
    page_number       INT NOT NULL,
    payload           JSONB NOT NULL,
    content_hash      TEXT NOT NULL,
    received_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (source, source_record_key, content_hash)
);

CREATE INDEX raw_records_key_idx ON raw_records (source_record_key, received_at DESC, id DESC);

CREATE TABLE ingest_rejections (
    id            BIGSERIAL PRIMARY KEY,
    ingest_run_id BIGINT NOT NULL REFERENCES ingest_runs(id),
    page_number   INT NOT NULL,
    row_number    INT NOT NULL,
    reason        TEXT NOT NULL,
    raw_payload   JSONB,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (ingest_run_id, page_number, row_number)
);

CREATE TABLE golden_records (
    id         BIGSERIAL PRIMARY KEY,
    public_id  UUID NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    record_key TEXT NOT NULL UNIQUE,
    fields     JSONB NOT NULL DEFAULT '{}'::jsonb,
    version    INT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE field_provenance (
    golden_record_id  BIGINT NOT NULL REFERENCES golden_records(id) ON DELETE CASCADE,
    field             TEXT NOT NULL,
    raw_record_id     BIGINT NOT NULL REFERENCES raw_records(id),
    source            TEXT NOT NULL,
    source_record_key TEXT NOT NULL,
    value             TEXT NOT NULL,
    source_updated_at TIMESTAMPTZ,
    decided_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (golden_record_id, field)
);

CREATE TABLE merge_conflicts (
    id                 BIGSERIAL PRIMARY KEY,
    golden_record_id   BIGINT NOT NULL REFERENCES golden_records(id) ON DELETE CASCADE,
    field              TEXT NOT NULL,
    fingerprint        TEXT NOT NULL,
    candidates         JSONB NOT NULL,
    winning_raw_record BIGINT REFERENCES raw_records(id),
    winning_source     TEXT,
    reason             TEXT,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (golden_record_id, field, fingerprint)
);

-- +goose Down
DROP TABLE merge_conflicts;
DROP TABLE field_provenance;
DROP TABLE golden_records;
DROP TABLE ingest_rejections;
DROP TABLE raw_records;
DROP TABLE ingest_runs;
DROP TABLE idempotency_keys;
