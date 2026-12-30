-- +goose Up
-- Additive, backward-compatible columns for the v1/v2 overlap window.
-- Old code ignores these columns and can still read canonical raw payloads.
ALTER TABLE member_import_runs
    ADD COLUMN schema_version TEXT NOT NULL DEFAULT 'v1';

ALTER TABLE raw_member_records
    ADD COLUMN schema_version TEXT NOT NULL DEFAULT 'v1',
    ADD COLUMN consent_event_time TIMESTAMPTZ;

CREATE INDEX raw_member_records_schema_idx ON raw_member_records (tenant_id, schema_version, mbr_id);

-- +goose Down
DROP INDEX raw_member_records_schema_idx;
ALTER TABLE raw_member_records
    DROP COLUMN consent_event_time,
    DROP COLUMN schema_version;
ALTER TABLE member_import_runs
    DROP COLUMN schema_version;
