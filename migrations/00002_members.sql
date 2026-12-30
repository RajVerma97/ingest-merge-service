-- +goose Up
CREATE TABLE tenants (
    id         BIGSERIAL PRIMARY KEY,
    slug       TEXT NOT NULL UNIQUE,
    name       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

INSERT INTO tenants (slug, name)
VALUES ('sierra-vista', 'Sierra Vista Physician Alliance ACO')
ON CONFLICT (slug) DO NOTHING;

CREATE TABLE member_import_runs (
    id                BIGSERIAL PRIMARY KEY,
    public_id         UUID NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    tenant_id         BIGINT NOT NULL REFERENCES tenants(id),
    dataset           TEXT NOT NULL CHECK (dataset IN ('members', 'claims')),
    source            TEXT NOT NULL,
    status            TEXT NOT NULL DEFAULT 'PENDING'
                      CHECK (status IN ('PENDING', 'RUNNING', 'COMPLETED', 'FAILED')),
    records_received  INT NOT NULL DEFAULT 0,
    records_landed    INT NOT NULL DEFAULT 0,
    records_duplicate INT NOT NULL DEFAULT 0,
    records_rejected  INT NOT NULL DEFAULT 0,
    golden_changed    INT NOT NULL DEFAULT 0,
    last_error        TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at      TIMESTAMPTZ
);

CREATE INDEX member_import_runs_tenant_idx ON member_import_runs (tenant_id, created_at DESC, id DESC);

-- Append-only landing layer for source member rows. UNIQUE (tenant, source,
-- mbr_id, content_hash) makes re-ingesting the same export a no-op.
CREATE TABLE raw_member_records (
    id            BIGSERIAL PRIMARY KEY,
    tenant_id     BIGINT NOT NULL REFERENCES tenants(id),
    run_id        BIGINT REFERENCES member_import_runs(id),
    source        TEXT NOT NULL,
    mbr_id        TEXT NOT NULL,
    content_hash  TEXT NOT NULL,
    payload       JSONB NOT NULL,
    snapshot_date DATE,
    event_time    TIMESTAMPTZ,
    received_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, source, mbr_id, content_hash)
);

CREATE INDEX raw_member_records_mbr_idx ON raw_member_records (tenant_id, mbr_id, id);

-- Claims only affect gap status. claim_key is a deterministic key over the
-- claim's natural fields so overlapping claim deliveries dedupe.
CREATE TABLE raw_claim_records (
    id            BIGSERIAL PRIMARY KEY,
    tenant_id     BIGINT NOT NULL REFERENCES tenants(id),
    run_id        BIGINT REFERENCES member_import_runs(id),
    claim_key     TEXT NOT NULL,
    mbr_id        TEXT NOT NULL,
    code          TEXT NOT NULL,
    service_date  DATE NOT NULL,
    received_date DATE,
    note          TEXT NOT NULL DEFAULT '',
    payload       JSONB NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, claim_key)
);

CREATE INDEX raw_claim_records_mbr_idx ON raw_claim_records (tenant_id, mbr_id);

CREATE TABLE golden_members (
    id                    BIGSERIAL PRIMARY KEY,
    public_id             UUID NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    tenant_id             BIGINT NOT NULL REFERENCES tenants(id),
    mbr_id                TEXT NOT NULL,
    first_name            TEXT NOT NULL DEFAULT '',
    last_name             TEXT NOT NULL DEFAULT '',
    sex                   TEXT NOT NULL DEFAULT '',
    birth_year            INT,
    preferred_language    TEXT NOT NULL DEFAULT '',
    phone                 TEXT NOT NULL DEFAULT '',
    care_manager          TEXT NOT NULL DEFAULT '',
    risk_score            DOUBLE PRECISION NOT NULL DEFAULT 0,
    open_gaps             JSONB NOT NULL DEFAULT '[]'::jsonb,
    snapshot_open_gaps    JSONB NOT NULL DEFAULT '[]'::jsonb,
    last_contact_at       TIMESTAMPTZ,
    last_contact_outcome  TEXT,
    outreach_consent      TEXT NOT NULL DEFAULT 'unknown',
    deceased_date         DATE,
    suppressed            BOOLEAN NOT NULL DEFAULT false,
    suppression_reasons   JSONB NOT NULL DEFAULT '[]'::jsonb,
    priority_score        DOUBLE PRECISION NOT NULL DEFAULT 0,
    worklist_eligible     BOOLEAN NOT NULL DEFAULT false,
    snapshot_date         DATE,
    version               INT NOT NULL DEFAULT 1,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, mbr_id)
);

CREATE INDEX golden_members_worklist_idx
    ON golden_members (tenant_id, care_manager, worklist_eligible, priority_score DESC, risk_score DESC, mbr_id);
CREATE INDEX golden_members_risk_idx ON golden_members (tenant_id, risk_score DESC);
CREATE INDEX golden_members_name_idx ON golden_members (tenant_id, last_name, first_name);

CREATE TABLE member_field_provenance (
    member_id     BIGINT NOT NULL REFERENCES golden_members(id) ON DELETE CASCADE,
    field         TEXT NOT NULL,
    source        TEXT NOT NULL,
    value         JSONB,
    event_time    TIMESTAMPTZ,
    raw_record_id BIGINT REFERENCES raw_member_records(id),
    reason        TEXT NOT NULL DEFAULT '',
    decided_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (member_id, field)
);

-- Append-only audit trail of golden field decisions (stretch).
CREATE TABLE member_merge_audit (
    id         BIGSERIAL PRIMARY KEY,
    tenant_id  BIGINT NOT NULL,
    mbr_id     TEXT NOT NULL,
    field      TEXT NOT NULL,
    old_value  JSONB,
    new_value  JSONB,
    source     TEXT NOT NULL,
    event_time TIMESTAMPTZ,
    reason     TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX member_merge_audit_mbr_idx ON member_merge_audit (tenant_id, mbr_id, id DESC);

-- Dead-letter table for rejected rows.
CREATE TABLE member_ingest_rejections (
    id          BIGSERIAL PRIMARY KEY,
    run_id      BIGINT NOT NULL REFERENCES member_import_runs(id),
    tenant_id   BIGINT NOT NULL,
    row_index   INT NOT NULL,
    reason      TEXT NOT NULL,
    raw_payload JSONB,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (run_id, row_index)
);

-- +goose Down
DROP TABLE member_ingest_rejections;
DROP TABLE member_merge_audit;
DROP TABLE member_field_provenance;
DROP TABLE golden_members;
DROP TABLE raw_claim_records;
DROP TABLE raw_member_records;
DROP TABLE member_import_runs;
DROP TABLE tenants;
