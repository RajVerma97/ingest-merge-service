# golang-boilerplate

Generic Go HTTP service template with a Postgres-first ingest-and-merge
skeleton: idempotent ingest runs over paginated sources, an append-only raw
layer, a configurable merge step that produces golden records with field
provenance and conflict tracking, and read endpoints for those records.

All data in `fixtures/` and `internal/fakesource` is synthetic.

## Layout

```
cmd/api/               HTTP API entrypoint
cmd/fake-source/       Synthetic paginated source for local demos
internal/bootstrap/    App wiring (config, db, handlers, middleware, routes)
internal/config/       Env config
internal/db/           pgx pool, embedded goose migrations, WithTx helper
internal/logger/       zap logger (ctx helpers attach trace_id)
internal/metrics/      Prometheus collectors (/metrics)
internal/tracing/      OpenTelemetry setup, W3C traceparent, OTLP export
internal/httpx/        JSON response envelope and error mapping
internal/idempotency/  Idempotency-Key claim/response in the caller's tx
internal/server/       http.Server lifecycle
internal/ingest/       runs (routes, handler, service, repo) + schema mapping
internal/ingest/source HTTP paginated fetcher and file reader
internal/merge/        survivorship, provenance, conflict detection (pure logic)
internal/golden/       golden record read endpoints + remerge endpoint
migrations/            embedded goose SQL migrations
fixtures/              synthetic single-page exports (v1 and v2)
scripts/               smoke.sh, reset-dev.sh
```

## Quick start (Docker Compose)

Requires Docker Desktop, `curl` and `jq`.

```bash
docker compose up -d --build
make smoke
```

| Service | URL | Purpose |
| --- | --- | --- |
| `api` | http://localhost:8080 | HTTP API; Prometheus at `/metrics` |
| `fake-source` | http://localhost:8090 | Synthetic paginated exports (`/export/:source/:v1\|v2`) |
| `jaeger` | http://localhost:16686 | Trace UI (OTLP/HTTP on 4318, gRPC on `jaeger:4317`) |
| `postgres` | localhost:54322 | Database (`postgres`/`postgres`, db `app`) |

The compose API exports traces to the bundled Jaeger service (`OTEL_EXPORTER_OTLP_ENDPOINT=http://jaeger:4318`).
Trigger some traffic (`make smoke`), then open http://localhost:16686, pick
service `golang-boilerplate`, and inspect a trace: the server span is
`<METHOD> <route>` and its children are `source.fetch` client spans with
`traceparent` propagation.

Migrations run automatically when the API boots. `make reset` drops the
database volume for a clean slate.

`make smoke` is safe to re-run on an existing database; on a re-run the
`records_landed` counters are 0 because raw records are deduplicated. It sets
`SOURCE_URL=http://fake-source:8090` automatically when the API runs in
compose, because the API resolves the ingest `location` from inside its own
container network.

## Local run (without containers for the API)

```bash
docker compose up -d postgres jaeger   # or any Postgres you have
cp .env.example .env                   # exported by the Makefile
# .env: set OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 to see traces in Jaeger
make fake-source                       # terminal 1, listens on :8090
make run                               # terminal 2, listens on :8080
./scripts/smoke.sh
```

## Environment variables

| Variable | Default | Notes |
| --- | --- | --- |
| `APP_ENV` | `production` | `development` enables console logs by default |
| `PORT` | `8080` | API listen port |
| `SERVER_SHUTDOWN_TIMEOUT` | `8s` | graceful shutdown timeout |
| `LOG_LEVEL` / `LOG_FORMAT` | `info` / `json` | zap level / `json` or `console` |
| `FAKE_SOURCE_PORT` | `8090` | port for `cmd/fake-source` |
| `DATABASE_URL` | empty | if set, overrides the discrete `DB_*` fields |
| `DB_HOST` / `DB_PORT` | `localhost` / `5432` | Postgres host and port |
| `DB_USER` / `DB_PASSWORD` / `DB_NAME` | `postgres` / `postgres` / `app` | Postgres credentials |
| `DB_SSLMODE` | `disable` | `require` on managed Postgres |
| `DB_MAX_CONNS` | `10` | pgx pool size |
| `DB_TIMEOUT` | `5s` | connect timeout |
| `SOURCE_HTTP_TIMEOUT` | `10s` | per-attempt timeout for source pages |
| `SOURCE_MAX_RETRIES` | `3` | retries for network errors, 429 and 5xx |
| `SOURCE_RETRY_BACKOFF` | `200ms` | base backoff; doubles per attempt |
| `MAX_PAGES_PER_RUN` | `500` | hard cap on pages per ingest run |
| `SOURCE_PAGE_LIMIT` | `0` | `0` omits `limit`; otherwise sent as `?limit=` |
| `SOURCE_PRIORITIES` | `alpha:10,beta:20` | higher wins field conflicts |
| `OTEL_SERVICE_NAME` | `golang-boilerplate` | `service.name` on spans/resource |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | empty | OTLP/HTTP collector base URL (e.g. `http://localhost:4318`); empty = no export |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | empty | full traces URL; takes precedence over the base endpoint |
| `OTEL_TRACES_SAMPLER_ARG` | `1.0` | sampling ratio `0..1` (parent-based) |
| `OTEL_SDK_DISABLED` | `false` | `true` turns tracing into a no-op |
| `OTEL_EXPORTER_OTLP_HEADERS` | unset | standard OTLP auth headers, read by the exporter |

## API

All responses are `{"success":true,"data":...}` or
`{"success":false,"error":{"code":"...","message":"..."}}`, including unknown
routes (`404 NOT_FOUND`) and unsupported methods (`405 METHOD_NOT_ALLOWED`).
Every response carries `X-Request-ID` (echoes the request header if given).

### Start an ingest run

`POST /ingest/runs` requires an `Idempotency-Key` header. The key is claimed
in the same transaction that creates the run. Replaying the same key with the
same body returns the same run (and its current status) without re-executing;
the same key with a different body returns `409 IDEMPOTENCY_CONFLICT`.

```bash
curl -sS -X POST http://localhost:8080/ingest/runs \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: alpha-v1-$(date +%s)" \
  -d '{
    "source": "alpha",
    "schema_version": "v1",
    "mode": "http",
    "location": "http://localhost:8090/export/alpha/v1"
  }'
```

Body fields: `source`, `schema_version` (`v1` or `v2`, default `v1`), `mode`
(`http` or `file`), `location` (URL for `http`; local path for `file`, e.g.
`fixtures/alpha_v2.json`). Runs execute synchronously and return `201` on
creation (`200` on replay). If a page fails, the run is stored as `FAILED`
with `cursor` at the last committed page and `last_error` set; the response
still returns the run state.

### Inspect or resume a run

```bash
curl -sS http://localhost:8080/ingest/runs/<run-id>
curl -sS -X POST http://localhost:8080/ingest/runs/<run-id>/resume
```

`resume` continues a `PENDING`, `RUNNING` or `FAILED` run from its stored
cursor; completed pages are never reprocessed and replayed pages are no-ops.
It returns `200` with the run state (a completed run is returned unchanged).

### Golden records

```bash
curl -sS 'http://localhost:8080/golden?limit=50&after=0'   # keyset pagination
curl -sS http://localhost:8080/golden/<record-id>           # fields, provenance, conflicts
curl -sS -X POST http://localhost:8080/golden/remerge       # rebuild all from raw layer
```

Golden record IDs are opaque UUIDs; record keys and field values never appear
in URLs. Provenance lists which source supplied each field; conflicts list
disagreeing values, the winner and why (source priority, then recency, then
raw row id). Empty or missing field values never overwrite another source's
value.

### Ops

```bash
curl -sS http://localhost:8080/health     # includes Postgres readiness
curl -sS http://localhost:8080/metrics    # Prometheus text format
```

## Database and migrations

Migrations live in `migrations/` (goose format) and are embedded into the
binary; the API applies them on every boot. Tables:

- `idempotency_keys` — idempotency key scope, request hash, saved response
- `ingest_runs` — one row per run: source, schema version, mode, cursor, status, counters
- `raw_records` — append-only landing layer; unique on `(source, source_record_key, content_hash)`
- `ingest_rejections` — rows that could not be mapped, stored once per `(run, page, row)`
- `golden_records` — one merged record per `record_key`, versioned
- `field_provenance` — source raw row behind each golden field
- `merge_conflicts` — disagreeing candidate values and the winning source

Manual goose targets (host, using the compose Postgres port): `make migrate-up`,
`make migrate-down`, `make migrate-status`, `make migrate-new name=...`.

## Tests

```bash
make test              # unit tests only; Postgres tests skip without TEST_DATABASE_URL
make test-integration  # creates app_test in the compose Postgres and runs everything against it
```

Integration tests need a scratch Postgres database because they migrate and
truncate tables, so `TEST_DATABASE_URL` defaults to the separate `app_test`
database (override it with any Postgres DSN). They cover idempotent replay,
merge/provenance/conflicts, resume-after-failure without duplicates, and
v1+v2 coexistence.

## Observability

### Structured logging

zap JSON logs to stdout (`LOG_FORMAT=json`; `console` for local dev). Each
request log line carries `method`, `route` (route template, never the raw
path), `status`, `duration`, `request_id` and `trace_id`. Panic and error logs
include `request_id` and `trace_id` too. Ingest logs carry counts and IDs only,
with `trace_id` attached via `logger.*Ctx`.

Every response includes `X-Request-ID` (echoes the incoming header or a new
UUID) and `X-Trace-ID` (32-hex trace ID) when tracing is enabled.

### Prometheus metrics

`GET /metrics` serves the process registry: Go runtime (`go_*`) and process
(`process_*`) collectors, plus:

| Metric | Type | Labels |
| --- | --- | --- |
| `app_http_requests_total` | counter | `method`, `route`, `status` |
| `app_http_request_duration_seconds` | histogram | `method`, `route` |
| `app_http_requests_in_flight` | gauge | — |
| `app_ingest_runs_total` | counter | `outcome` (`completed`, `failed`) |
| `app_ingest_run_duration_seconds` | histogram | — |
| `app_ingest_pages_fetched_total` | counter | — |
| `app_ingest_records_landed_total` | counter | — |
| `app_ingest_records_rejected_total` | counter | — |
| `app_source_fetch_attempts_total` | counter | `outcome` (`success`, `retry`, `error`) |
| `app_source_fetch_duration_seconds` | histogram | — |
| `app_idempotency_outcomes_total` | counter | `outcome` (`new`, `replayed`, `conflict`) |

### Tracing (OpenTelemetry, OTLP/HTTP)

- Each HTTP request becomes a server span (`<METHOD> <route>`) with method,
  route and status code attributes; panics and 5xx responses mark the span as
  an error.
- Handler, service and repository layers are instrumented as nested child
  spans, e.g. `GET /golden/:id` → `golden.Handler.GetRecord` →
  `golden.Service.Get` → `golden.Repo.GetRecord` / `GetProvenance` /
  `GetConflicts`, or `POST /ingest/runs` → `ingest.Handler.CreateRun` →
  `ingest.Service.CreateRun` → `idempotency.Service.Claim` /
  `ingest.Repo.CreateRun` / `ingest.Service.execute` →
  `ingest.Service.processPage` → `ingest.Repo.*` and `source.fetch`. Database
  spans carry `db.system`, `db.operation.name` and `db.collection.name`.
  Use `tracing.Start(ctx, "layer.Operation")` to instrument new code.
- Each source page fetch attempt becomes a client span `source.fetch` with the
  HTTP status attribute, and W3C `traceparent` is injected into the outbound
  request. Incoming `traceparent` headers are continued, so traces join up
  across services.
- Export is optional: set `OTEL_EXPORTER_OTLP_ENDPOINT` (collector base URL;
  `/v1/traces` is appended when the path is empty) or
  `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`. Spans are batched and flushed on
  graceful shutdown (compose uses the bundled `jaeger` service, UI at
  http://localhost:16686). Without an endpoint (or with
  `OTEL_SDK_DISABLED=true`) nothing leaves the process.
- `OTEL_SERVICE_NAME`, `OTEL_TRACES_SAMPLER_ARG` (0..1, parent-based),
  `OTEL_EXPORTER_OTLP_HEADERS` and the other standard OTLP HTTP exporter
  variables are honoured.

### Data rules

- Request logs never include paths, query strings, bodies or headers.
- Error strings from the source client never embed response bodies.
- Never log record payloads or field values. `ingest_rejections` stores the
  raw payload of unmappable rows in Postgres; treat it as sensitive.

## Deployment

Single container + Postgres. The image builds `api` and `fake-source`; the
default command is `/app/api`. Set `DATABASE_URL` (or the `DB_*` variables),
`DB_SSLMODE=require` for managed Postgres, and expose the port from `PORT`.
Migrations run on boot. `GET /health` is a readiness check (503 when Postgres
is unreachable).
