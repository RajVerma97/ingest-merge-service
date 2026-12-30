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
| GET | `/v1/admin/status` | same data as JSON, including recent dead-letter reasons (`rejections`) |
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
- Event time for a member row is `last_contact_at` when present, otherwise the
  page `snapshot_date`.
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
outreach outcome replacing snapshot contact.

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
