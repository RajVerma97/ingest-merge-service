-- +goose Up
-- Outreach outcomes are persisted locally because the source export does not
-- implement POST /v1/outcomes. They are append-only contact events; the merge
-- picks the newest contact event across member rows and logged outcomes.
CREATE TABLE member_outcomes (
    id          BIGSERIAL PRIMARY KEY,
    tenant_id   BIGINT NOT NULL REFERENCES tenants(id),
    mbr_id      TEXT NOT NULL,
    outcome     TEXT NOT NULL,
    occurred_at TIMESTAMPTZ NOT NULL,
    note        TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, mbr_id, occurred_at, outcome)
);

CREATE INDEX member_outcomes_mbr_idx ON member_outcomes (tenant_id, mbr_id, occurred_at DESC);

-- +goose Down
DROP TABLE member_outcomes;
