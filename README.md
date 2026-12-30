# Sierra Vista ACO — idempotent ingest-and-merge service

Backend service that ingests the Sierra Vista ACO member pages and recent claims
into tenant-scoped golden member records, applies consent/deceased suppression
and claim gap closure, and serves lookup, search, care-manager worklists and an
admin status view.

- **Deployed URL:** https://ingest-merge-service.onrender.com (Render free tier; cold start ~30–60s after idle)
- **Seeded tenant:** `sierra-vista` (default; select another with `X-Tenant` header or `?tenant=`)
- **Admin view:** https://ingest-merge-service.onrender.com/admin (HTML) and `/v1/admin/status` (JSON)
- **Repo:** https://github.com/RajVerma97/ingest-merge-service

The member exports are synthetic PHI-shaped data and are **not committed** to
this public repo. They are loaded through the ingest API (see below).

## How to run

### Deployed (already seeded)

```bash
BASE=https://ingest-merge-service.onrender.com
curl -s $BASE/health
curl -s $BASE/v1/admin/status | jq '.data.counts'
curl -s "$BASE/v1/members/SYN-M-885588" | jq '.data | {mbr_id, open_gaps, outreach_consent, suppressed}'
curl -s "$BASE/v1/worklist?care_manager=Gomez%20L." | jq '.data.items[:5]'
```

If the free instance is asleep the first request can take 30–60s.

### Local (Docker Compose)

```bash
docker compose up -d --build          # api on :8080, Postgres on :54322, Jaeger UI on :16686
curl -s localhost:8080/health
# Seed from the downloaded stage files (not in the repo):
DATA_DIR=~/Downloads/stage-2 bash scripts/seed.sh http://localhost:8080
```

Or run the binary directly with a Postgres URL:

```bash
DATABASE_URL='postgres://postgres:postgres@localhost:54322/app?sslmode=disable' go run ./cmd/api
```

Migrations are embedded (goose) and run automatically at boot under a Postgres
session lock.

## Seeding / ingest API

Re-ingesting the same files is idempotent at two levels:

1. **Natural content dedupe** — raw member rows are unique on
   `(tenant, source, mbr_id, content_hash)`; claims on `(tenant, claim_key)`.
   Re-uploading without any header lands 0 rows, changes 0 golden records and
   leaves counts/versions untouched.
2. **`Idempotency-Key`** — an optional header; replaying the same key + payload
   returns the original run response (`replayed: true`) without reprocessing.
   Same key + different payload returns `409 IDEMPOTENCY_CONFLICT`.

```bash
BASE=http://localhost:8080
for i in 1 2 3 4 5; do
  curl -s -X POST "$BASE/v1/ingest/members" \
    -H 'Content-Type: application/json' -H "Idempotency-Key: members-page-$i" \
    --data-binary @members_page_$i.json | jq '.data | {records_received, records_landed, records_duplicate, records_rejected, golden_changed}'
done
curl -s -X POST "$BASE/v1/ingest/claims" \
  -H 'Content-Type: application/json' -H 'Idempotency-Key: recent-claims-1' \
  --data-binary @recent_claims.json | jq '.data'
# Stage 3 v2 sample (files not committed; v1 keeps working alongside v2):
V2_DIR=~/Downloads/stage-3 bash scripts/seed-v2.sh "$BASE"
```

Each upload is one transaction: raw insert, golden recompute, provenance,
audit, counters and idempotency record commit together or not at all.

## API

| Method | Path | Purpose |
|---|---|---|
| GET | `/` | service index (HTML for browsers, JSON for API clients; no DB call) |
| GET | `/health` | liveness + Postgres ping |
| GET | `/ready` | readiness (DB reachable) |
| POST | `/v1/ingest/members` | ingest one members page JSON |
| POST | `/v1/ingest/claims` | ingest recent claims JSON |
| GET | `/v1/runs/:id` | one ingest run's counters/status |
| GET | `/v1/members/:mbr_id` | golden member + provenance + claims + outcomes + audit |
| GET | `/v1/members` | search/filter: `care_manager`, `gap`, `consent`, `q` (name), `suppressed`, `worklist_eligible`, `after`, `limit` |
| GET | `/v1/worklist?care_manager=...` | prioritised worklist for one care manager |
| GET | `/v1/care-managers` | per-manager member/eligible/suppressed counts |
| POST | `/v1/outcomes` (or `/v1/members/:mbr_id/outcomes`) | persist an outreach outcome locally; `409 MEMBER_SUPPRESSED` for revoked/deceased members |
| GET | `/v1/admin` | minimal HTML admin view (counts, ingest runs, care-manager summary, dead-lettered rows; no member identifiers or raw payloads) |
| GET | `/v1/admin/status` | same data as JSON, including recent dead-letter reasons (`rejections`) and v1/v2 `reconciliation` counts |
| GET | `/metrics` | Prometheus metrics |

Responses use `{"success":true,"data":...}` / `{"success":false,"error":{...}}`.
List endpoints use keyset pagination (`next_after`).

### Worklist priority

`priority_score = risk_score + 0.5 * open_gap_count + 0.25 * staleness`

where `staleness = 1` for never-contacted members and otherwise
`min(days_since_last_contact / 90, 1)` measured against the snapshot date.
Worklist members are non-suppressed members with at least one open gap, sorted
by `priority_score DESC, risk_score DESC, mbr_id ASC`. Each item carries a
human-readable `priority_reason`.

## Merge rules

- **Identity:** `(tenant, mbr_id)`. No dedupe on name or phone.
- **Field-level event time:** each field takes the non-empty value with the
  newest event time (snapshot `last_contact_at`, falling back to snapshot date).
  Arrival order never decides.
- **Tie-break:** equal event times break by source priority
  (`outreach_outcome` 30 > `members_api` 20 > `claims_api` 10), then higher raw
  record id. Deterministic and documented.
- **Empty never overwrites:** blank/missing values are skipped.
- **Consent / deceased:** any `outreach_consent=revoked` or populated
  `deceased_date` carries through and suppresses the member regardless of
  recency; `unknown` is not an opt-out. Suppressed members are excluded from
  worklists and rejected by the outcomes endpoint.
- **Claims:** never touch demographics. A claim closes a snapshot gap only when
  the member had that gap in the snapshot, the code is a tracked measure
  (`CBP`, `GSD`), and `service_date` falls in measure year 2026. `FLU` and
  `A1C-LAB` are informational. `open_gaps` is normalized to a sorted set.
- **Outreach outcomes:** persisted locally (the export does not implement
  `POST /v1/outcomes`); the newest contact event across snapshot and outcomes
  wins `last_contact_at` / `last_contact_outcome`, so logging an outcome lowers
  staleness and re-ranks the worklist.
- **Audit:** `member_field_provenance` holds the current decision per field
  (source, event time, reason); `member_merge_audit` is an append-only trail of
  every changed golden field value with old/new value, source, event time and
  reason (derived fields such as `open_gaps`, `priority_score` and
  `worklist_eligible` are marked source `derived`, with `open_gaps` reason
  `snapshot_minus_qualifying_claims`). The member detail endpoint exposes both
  plus claims, outcomes and the latest 50 audit entries.
- **Rejects / dead letters:** malformed rows, invalid fields/consent/timestamps
  and claims for unknown members are written to `member_ingest_rejections` with
  reason, row index and raw payload (DB only, never logged or exposed via API),
  counted as `records_rejected`, and never abort a batch. Good rows in the same
  batch still land. `GET /v1/admin/status` lists recent rejection reasons via
  `rejections` (run id, row index, reason, timestamp; no payload) and the `/admin`
  HTML view renders them.

## Schema v2 dual-version cutover (Stage 3)

The service accepts **v1 and v2 side by side** during the 48-hour overlap. It
detects v2 from the payload shape (`members[]` and/or `schema_version` `2.x`)
and can be pinned explicitly with `X-Schema-Version: v2` (or `v1`) or
`?schema_version=v2`; a forced version that contradicts the payload returns
`400 SCHEMA_VERSION_MISMATCH`. Runs store `schema_version` and report it in
`/v1/admin/status` and `/v1/admin`.

- **Field map:** v2 is translated to the canonical shape before merge/storage
  (`member_key`→`mbr_id`, `name.given/family`, `lang`, `contact.phone`,
  `assigned_cm`, `risk.score`, `care_gaps`, `last_touch.at/outcome`,
  `consent.outreach`, `vital.deceased_on`, `record_updated_at`). Unknown v2
  fields are ignored. v2 rows keep source `members_api_v2` (priority 25, above
  v1 `members_api` 20).
- **Key normalisation:** `member_key`/`mbr_id` are trimmed and upper-cased
  everywhere (ingest, claims, outcomes, lookup) so `syn-m-795743` in v2 merges
  with `SYN-M-795743` in v1 and never splits a golden record.
- **Consent mapping:** `OPT_IN`→`granted`, `OPT_OUT`→`revoked`,
  `NOT_RECORDED`→`unknown`. `unknown`/empty is treated as not recorded and
  never overwrites a populated v1 consent; `revoked` still overrides all.
- **Timestamps (assumption):** `record_updated_at` is the event time for record
  fields; `consent.updated_at` is the consent event time (falling back to
  `record_updated_at` when null); `last_touch.at` is compared as the actual
  contact time across versions (so a newer v2 record with null/older
  `last_touch.at` cannot erase a newer v1 contact).
- **Null/empty never clears:** a null or empty v2 field (`phone`, `deceased_on`,
  `last_touch`, `consent.updated_at`, etc.) is skipped, so populated v1 values
  survive; a populated deceased date from either version always stands.
- **Golden + care managers:** reprocessing an overlapped member updates the
  existing golden record in place (newest event wins), a v2-only member creates
  a new golden record, and `care_manager` changes (e.g. Gomez L. → Dube N.)
  show up immediately in `/v1/care-managers` and worklists because they query
  golden state, not a cache.
- **Idempotency:** natural dedupe on `(tenant, source, mbr_id, content_hash)`
  (v2 hash includes the v2-only consent timestamp) plus the same optional
  `Idempotency-Key` behaviour; replaying v1 or v2 is a no-op. Duplicate rows in
  one v2 page (e.g. `SYN-M-168383` appears twice) count as duplicates.
- **Dead-lettering:** bad v2 rows are quarantined like v1 with explicit reasons
  (`missing_member_key`, `invalid_outreach_consent`, `missing_risk_score`,
  `missing_care_manager`, `missing_record_updated_at`,
  `invalid_record_updated_at`, `invalid_consent_updated_at`,
  `invalid_last_contact_at`, `invalid_deceased_date`, `invalid_json`); good rows
  in the page still land.
- **Reconciliation (stretch):** `GET /v1/admin/status` exposes
  `reconciliation` (`v1_members`, `v2_members`, `overlap_members`,
  `v1_only_members`, `v2_only_members`, `v1_raw_rows`, `v2_raw_rows`,
  `golden_members`, `care_managers`) and `/admin` renders the same table.
- **Rollback:** migration `00004_schema_v2` is additive (old code ignores the
  new columns); rollback is reverting the v2 code commits / redeploying the
  previous Render deploy, then optionally rebuilding golden from
  `raw_member_records` (v1 rows are untouched, v2 rows stay in the append-only
  landing table for replay). For an ingest-level hold, pin callers to
  `X-Schema-Version: v1` (v2 payloads then get a clear 400) or simply stop
  accepting v2 uploads while v1 keeps flowing.

Sample v2 page: 6 rows, 5 unique members. 4 overlap with v1 (168383 revoked and
suppressed, 795743 lowercase key + v1 granted preserved, 953243 deceased
preserved despite v2 null, 060885 moves to Dube N. with newer contact) and 1 is
v2-only (990101, Ito M.). After seeding v1 then v2 on a clean tenant: **113
golden members, 93 worklist-eligible, 17 suppressed, 117 raw member rows
(112 v1 + 5 v2), 8 claims, 0 rejected**, reconciliation `v1_members=112`,
`v2_members=5`, `overlap_members=4`, `v2_only_members=1`, `v1_only_members=108`.

## Data issues found and handled

| Issue in exports | Handling |
|---|---|
| `open_gaps` order differs (`["CBP","GSD"]` vs `["GSD","CBP"]`) | normalized to a deduplicated sorted set |
| 12 members have null `last_contact_at` / `last_contact_outcome` | allowed; treated as never contacted (max staleness) |
| 2 phones are `N/A`; repeated placeholder phones and duplicate names | kept as source data; identity is `mbr_id`, never name/phone |
| 3 deceased members all have `outreach_consent=granted` | deceased override suppresses them independently of consent |
| revoked consent (13) | suppresses regardless of newer granted rows |
| Stage brief says snapshot date is 2026-12-29, but every export page carries `snapshot_date: "2026-12-23"` | trust the per-page export field; stored `snapshot_date` is 2026-12-23 and claims are applied incrementally after it |
| claims dated after the 2026-12-23 snapshot (`received_date` 12-25..29) | incremental: applied to gaps if service date is in measure year |
| `FLU` / `A1C-LAB` claims (`informational`) | recorded for audit, never close a gap |
| one member has two claims; one still leaves `CBP` open | all claims recorded; only matching snapshot gaps close |
| page 5 has 12 rows vs 25 elsewhere | size-agnostic ingestion; `total_pages` not trusted for loop control |
| v2 `member_key` case not guaranteed (`syn-m-795743`) | keys trimmed + upper-cased on ingest/lookup so v1/v2 rows merge under one identity |
| v2 page repeats `SYN-M-168383` twice | natural dedupe by content hash; second row counted `records_duplicate` |
| v2 nulls on records that had v1 values (`deceased_on`, `last_touch.at`) | null/empty v2 fields are skipped; populated v1 values are never cleared |
| v2 `NOT_RECORDED` consent on a member with v1 `granted` | treated as not recorded, never overwrites populated consent; `OPT_OUT` still revokes |
| v2 timestamps differ from v1 (record update vs consent update vs last touch) | `record_updated_at` = record event time, `consent.updated_at` = consent event time, `last_touch.at` = contact event time |

Totals after clean seed: 112 golden members, 93 worklist-eligible, 16 suppressed
(13 revoked + 3 deceased), 112 raw member rows, 8 claims, 0 rejected.

## Assumptions

- Tenant `sierra-vista` is pre-created by migration; tenant scope is applied to
  every query. `X-Tenant`/`?tenant=` selects a tenant, defaulting to
  `sierra-vista`.
- Freshness lag is the source sync/export interval (assumed 5–15 minutes) plus
  request commit time, not live events; the service reflects the latest export
  plus any claims/outcomes ingested since.
- The snapshot date comes from the export's `snapshot_date` field (2026-12-23
  in the provided files), not from the wall clock or the brief's 2026-12-29
  reference; claims with 2026 service dates are applied on top incrementally.
- Measure year is 2026 and tracked gap measures are `CBP` and `GSD`; other
  codes are carried in `open_gaps` but only these can be closed by claims.
- Event time for a v1 member row is `last_contact_at` when present, otherwise
  the page `snapshot_date`; for v2 it is `record_updated_at` (consent uses
  `consent.updated_at` falling back to `record_updated_at`, contact uses
  `last_touch.at`).
- A member is worklist-eligible only if not suppressed and at least one open
  gap remains after claims.
- Outreach outcomes for suppressed members are rejected (`409`) rather than
  stored.
- No PHI in logs, URLs, metrics labels or the admin view: request logs carry
  route template, status, timing, request/trace IDs; no names, phones, member
  IDs or bodies.

## What I cut / deliberately left out

- No worklist HTML UI (brief says not needed); admin view is counts + runs only.
- No Kafka/queue infrastructure in this stage; ingest is synchronous per
  uploaded file with transactional retry-safe semantics (scaling design is in
  the architecture note).
- No auth/SSO on the reviewer endpoints; tenant scoping exists but caller
  authentication is out of scope for the seeded demo.
- No Kubernetes manifest.
- No fuzzy/typo-tolerant search; `q` does simple case-insensitive name match
  (`ILIKE`). No full-text search on 5M rows yet.
- No live polling of the source API (auth token/URL are placeholders; files are
  uploaded).

## Observability and operations

- Structured zap JSON logs (PHI-safe), request ID and W3C trace propagation
  (`traceparent`, `X-Trace-ID`), OTel spans per handler/service/db step,
  Prometheus `/metrics` with HTTP, ingest, idempotency and rejection counters.
- `GET /health` and `GET /ready`; graceful shutdown via signal handling with a
  configurable timeout.
- Render config: single Docker web service + managed Postgres, migrations
  applied at boot.

## Tests

```bash
go test ./...                          # unit tests (merge rules, plus existing helper/config tests)
go vet ./...
```

`scripts/smoke.sh` (or `make smoke` against compose) exercises end to end:
health/ready, synthetic member+claim ingest, idempotent replay, lookup,
provenance+audit, consent suppression, suppressed-outcome 409, worklist, admin
JSON/HTML and `/metrics`. It uses only synthetic `SMOKE-M-*` rows.

`internal/aco/merge_test.go` covers: newest-event-time per field independent of
arrival order; empty never overwrites; tie-break by source priority then record
id; revoked consent and deceased override (including `unknown` not opt-out);
claims closing only matching snapshot gaps in the measure year and never
touching demographics; worklist eligibility and staleness ranking; newest
outreach outcome replacing snapshot contact; v2 nested-field translation, key
normalisation, null v2 values not clearing v1, `NOT_RECORDED` not overwriting
consent, and newer v2 `OPT_OUT` revoking/suppressing.

Manual verification with the stage files confirmed: 5 pages + claims ingest,
exact replay returns `replayed: true` and unchanged counts, headerless replay
lands 0 rows/changes 0 golden records, suppressed members never appear in a
worklist, claim members show closed gaps, outcomes update contact + priority
and are rejected for suppressed/unknown members, admin HTML/JSON render, and
`/metrics` populates.

## Architecture note: scaling to 5M records per tenant (≤300 words)

At 5M members/tenant the single transactional ingest API becomes an async
pipeline. Uploads/stream chunks land in object storage and enqueue a job per
batch (SQS/Kafka) keyed by `(tenant, mbr_id)` so one member's events are
ordered; workers merge idempotently using the existing content hash /
idempotency key, so duplicate or redelivered messages are no-ops (dedupe table
or consumer offsets plus natural key). Postgres stays the golden store: a
partitioned, index-only lookup (`tenant_id, mbr_id`) and a partitioned worklist
index (`tenant_id, care_manager, eligible, priority_score DESC`) keep p95
lookups under 200ms; raw payloads move to cheaper object storage and only
hot aggregates stay relational.

Backpressure is bounded queues plus worker-pool concurrency; when consumer lag
or DB write latency crosses thresholds, workers slow fetches and the producer
returns 429/`Retry-After` instead of unbounded memory growth. Poison records
(invalid JSON, missing ids, claims for unknown members) are retried a capped
number of times with backoff, then quarantined in a dead-letter table with
reason and payload hash; they never block a partition. Replays from the DLQ go
through the same idempotent path. Graceful shutdown stops fetching new
messages, finishes or checkpoints in-flight batches, commits/rolls back
transactions cleanly, and drains the consumer before exit; Kubernetes
termination grace matches the max batch time.

The trade-off: Postgres gives transactional golden + provenance + audit
consistency and immediate read-after-commit, but one instance struggles with
5M-row history growth, heavy concurrent write amplification from replaying all
raw rows per change, and weak full-text search/analytics. At that scale expect
to shard by tenant, cache hot lookups in Redis, and stream change events to a
search/OLAP store; relational ACID is traded for eventual consistency there.

## AI-usage note (≤150 words)

Used OpenCode (AI assistant) during Stage 2 to help translate the kickoff
decisions into Go code, review the SQL schema, draft merge unit tests, and
polish this README. I inspected all source exports, verified counts and rules
with live requests (idempotent replays, suppression, claims, worklists,
outcomes), and reviewed the final code and write-up myself.
For Stage 3, I used AI to implement dual v1/v2 ingest, add v2 merge tests and
reconciliation, and update this README; I confirmed the v1→v2 map and edge-case
rules with Andre, then tested v1 and v2 replay, consent, deceased and
care-manager changes against the running service.
