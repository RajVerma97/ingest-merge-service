#!/usr/bin/env bash
# End-to-end smoke test against a running API and fake source.
# Usage: ./scripts/smoke.sh   (BASE_URL and SOURCE_URL can be overridden)
#
# SOURCE_URL is the fake-source location as the API process resolves it. When
# the API runs in compose use http://fake-source:8090 (make smoke does this
# automatically); when the API runs on the host use http://localhost:8090.
#
# Safe to re-run against an existing database: counts that depend on raw rows
# already being present accept 0 for rows that were landed by an earlier run.
set -euo pipefail

BASE_URL="${BASE_URL:-http://localhost:8080}"
SOURCE_URL="${SOURCE_URL:-http://localhost:8090}"
SUFFIX="$(date +%s)"
ALPHA_KEY="smoke-alpha-$SUFFIX"
BETA_KEY="smoke-beta-$SUFFIX"
V2_KEY="smoke-alpha-v2-$SUFFIX"

pass() { printf 'PASS  %s\n' "$1"; }
fail() { printf 'FAIL  %s\n' "$1" >&2; exit 1; }
expect_eq() {
  if [ "$1" != "$2" ]; then
    fail "$3 (got '$1', want '$2')"
  fi
}
# A fresh database lands $2 rows; a re-run against existing raw rows lands 0.
expect_landed() {
  if [ "$1" != "$2" ] && [ "$1" != "0" ]; then
    fail "$3 (got '$1', want '$2' on a fresh database or '0' on a re-run)"
  fi
  if [ "$1" = "0" ]; then
    printf '      note: raw rows already present, so this run landed 0 new rows\n'
  fi
}

command -v jq >/dev/null 2>&1 || fail "jq is required"

curl -fsS "$BASE_URL/health" | jq -e '.status == "ok"' >/dev/null || fail "health endpoint"
pass "health"

create_run() {
  local key="$1" source="$2" version="$3" mode="$4" location="$5"
  curl -fsS -X POST "$BASE_URL/ingest/runs" \
    -H "Content-Type: application/json" \
    -H "Idempotency-Key: $key" \
    -d "{\"source\":\"$source\",\"schema_version\":\"$version\",\"mode\":\"$mode\",\"location\":\"$location\"}"
}

alpha="$(create_run "$ALPHA_KEY" alpha v1 http "$SOURCE_URL/export/alpha/v1")"
ALPHA_ID="$(jq -r '.data.id' <<<"$alpha")"
expect_eq "$(jq -r '.data.status' <<<"$alpha")" "COMPLETED" "alpha v1 run completed"
expect_eq "$(jq -r '.data.pages_fetched' <<<"$alpha")" "2" "alpha v1 fetched 2 pages"
expect_landed "$(jq -r '.data.records_landed' <<<"$alpha")" "5" "alpha v1 landed 5 records"
expect_eq "$(jq -r '.data.records_rejected' <<<"$alpha")" "1" "alpha v1 rejected 1 row"
pass "alpha v1 ingest (paginated, retry on 503, overlap duplicate ignored, invalid row rejected)"

replay="$(create_run "$ALPHA_KEY" alpha v1 http "$SOURCE_URL/export/alpha/v1")"
expect_eq "$(jq -r '.data.id' <<<"$replay")" "$ALPHA_ID" "idempotent replay returned the same run"
expect_eq "$(jq -r '.data.pages_fetched' <<<"$replay")" "2" "replay did not re-execute"
pass "idempotent replay"

beta="$(create_run "$BETA_KEY" beta v1 http "$SOURCE_URL/export/beta/v1")"
expect_eq "$(jq -r '.data.status' <<<"$beta")" "COMPLETED" "beta v1 run completed"
expect_eq "$(jq -r '.data.pages_fetched' <<<"$beta")" "2" "beta v1 fetched 2 pages"
expect_landed "$(jq -r '.data.records_landed' <<<"$beta")" "4" "beta v1 landed 4 records"
expect_eq "$(jq -r '.data.records_rejected' <<<"$beta")" "1" "beta v1 rejected 1 row"
pass "beta v1 ingest"

v2="$(create_run "$V2_KEY" alpha v2 file "fixtures/alpha_v2.json")"
expect_eq "$(jq -r '.data.status' <<<"$v2")" "COMPLETED" "alpha v2 file run completed"
expect_eq "$(jq -r '.data.schema_version' <<<"$v2")" "v2" "v2 schema version recorded"
pass "alpha v2 file ingest"

list="$(curl -fsS "$BASE_URL/golden?limit=200")"
R1_ID="$(jq -r '.data.items[] | select(.record_key=="R-001") | .id' <<<"$list")"
[ -n "$R1_ID" ] || fail "R-001 missing from golden list"
r1="$(curl -fsS "$BASE_URL/golden/$R1_ID")"
expect_eq "$(jq -r '.data.fields.region' <<<"$r1")" "south" "beta wins region conflict"
expect_eq "$(jq -r '.data.fields.contact_email' <<<"$r1")" "avery.stone@example.test" "alpha fills email missing from beta"
expect_eq "$(jq -r '.data.provenance[] | select(.field=="region") | .source' <<<"$r1")" "beta" "region provenance is beta"
expect_eq "$(jq -r '.data.conflicts[] | select(.field=="region") | .winning_source' <<<"$r1")" "beta" "region conflict recorded"
pass "golden record merged with provenance and conflict"

rem="$(curl -fsS -X POST "$BASE_URL/golden/remerge")"
expect_eq "$(jq -r '.data.recomputed' <<<"$rem")" "6" "remerge rebuilt 6 golden records"
pass "re-merge from raw layer"

echo "All smoke checks passed."
