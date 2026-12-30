#!/usr/bin/env bash
# End-to-end smoke test for the ACO ingest-and-merge API.
# Usage: BASE_URL=http://localhost:8080 ./scripts/smoke.sh
# Uses only synthetic SMOKE-M-* members; safe to re-run (idempotent).
set -euo pipefail

BASE_URL="${BASE_URL:-http://localhost:8080}"
TENANT="${TENANT:-sierra-vista}"

pass() { printf 'PASS  %s\n' "$1"; }
fail() { printf 'FAIL  %s\n' "$1" >&2; exit 1; }
expect_eq() { [ "$1" = "$2" ] || fail "$3 (got '$1', want '$2')"; }

command -v jq >/dev/null 2>&1 || fail "jq is required"

curl -fsS "$BASE_URL/health" | jq -e '.status == "ok" and .postgres == "ok"' >/dev/null || fail "health"
pass "health"
curl -fsS "$BASE_URL/ready" | jq -e '.status == "ready"' >/dev/null || fail "ready"
pass "ready"

members_payload='{"snapshot_date":"2026-12-23","page":1,"page_size":2,"total_pages":1,"data":[
 {"mbr_id":"SMOKE-M-001","first_name":"Sam","last_name":"Smoke","sex":"F","birth_year":1960,"preferred_language":"en","phone":"N/A","care_manager":"Smoke Tester","risk_score":2.5,"open_gaps":["GSD","CBP"],"last_contact_at":null,"last_contact_outcome":null,"outreach_consent":"unknown","deceased_date":null},
 {"mbr_id":"SMOKE-M-002","first_name":"Rae","last_name":"Revoked","sex":"M","birth_year":1955,"preferred_language":"en","phone":"N/A","care_manager":"Smoke Tester","risk_score":3.0,"open_gaps":["CBP"],"last_contact_at":"2026-11-01T10:00:00Z","last_contact_outcome":"no_answer","outreach_consent":"revoked","deceased_date":null}
]}'

resp="$(curl -fsS -X POST "$BASE_URL/v1/ingest/members" -H 'Content-Type: application/json' \
  -H "X-Tenant: $TENANT" -H 'Idempotency-Key: smoke-members-v1' -d "$members_payload")"
expect_eq "$(jq -r '.data.records_received' <<<"$resp")" "2" "members received"
expect_eq "$(jq -r '.data.records_rejected' <<<"$resp")" "0" "members rejected"
landed="$(jq -r '.data.records_landed' <<<"$resp")"
[ "$landed" = "2" ] || [ "$landed" = "0" ] || fail "members landed expected 2 (fresh) or 0 (replay), got $landed"
pass "members ingest (landed=$landed)"

replay="$(curl -fsS -X POST "$BASE_URL/v1/ingest/members" -H 'Content-Type: application/json' \
  -H "X-Tenant: $TENANT" -H 'Idempotency-Key: smoke-members-v1' -d "$members_payload")"
expect_eq "$(jq -r '.data.replayed' <<<"$replay")" "true" "idempotent replay"
expect_eq "$(jq -r '.data.records_landed' <<<"$replay")" "$landed" "replay returned original run"
pass "idempotent replay"

claim='{"data":[{"mbr_id":"SMOKE-M-001","code":"GSD","service_date":"2026-12-27","received_date":"2026-12-29","note":"closes_gap"}]}'
cresp="$(curl -fsS -X POST "$BASE_URL/v1/ingest/claims" -H 'Content-Type: application/json' \
  -H "X-Tenant: $TENANT" -H 'Idempotency-Key: smoke-claims-v1' -d "$claim")"
expect_eq "$(jq -r '.data.records_rejected' <<<"$cresp")" "0" "claims rejected"
pass "claims ingest"

member="$(curl -fsS "$BASE_URL/v1/members/SMOKE-M-001" -H "X-Tenant: $TENANT")"
expect_eq "$(jq -c '.data.snapshot_open_gaps' <<<"$member")" '["CBP","GSD"]' "snapshot gaps normalized as sorted set"
expect_eq "$(jq -c '.data.open_gaps' <<<"$member")" '["CBP"]' "GSD gap closed by qualifying claim"
expect_eq "$(jq -r '.data.worklist_eligible' <<<"$member")" "true" "open gap stays worklist eligible"
[ "$(jq -r '.data.provenance | length' <<<"$member")" -gt 0 ] || fail "provenance present"
[ "$(jq -r '.data.audit | length' <<<"$member")" -gt 0 ] || fail "audit trail present"
pass "golden lookup (merge + claims + provenance + audit)"

revoked="$(curl -fsS "$BASE_URL/v1/members/SMOKE-M-002" -H "X-Tenant: $TENANT")"
expect_eq "$(jq -r '.data.suppressed' <<<"$revoked")" "true" "revoked member suppressed"
expect_eq "$(jq -r '.data.worklist_eligible' <<<"$revoked")" "false" "suppressed member excluded from worklist"
pass "consent suppression"

status="$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE_URL/v1/outcomes" -H 'Content-Type: application/json' \
  -H "X-Tenant: $TENANT" -d '{"mbr_id":"SMOKE-M-002","outcome":"voicemail"}')"
expect_eq "$status" "409" "outcome for suppressed member rejected"
pass "outcome rejected for suppressed member"

wl="$(curl -fsS "$BASE_URL/v1/worklist?care_manager=Smoke%20Tester" -H "X-Tenant: $TENANT")"
expect_eq "$(jq -r '.data.count' <<<"$wl")" "1" "worklist contains only contactable member"
expect_eq "$(jq -r '.data.items[0].mbr_id' <<<"$wl")" "SMOKE-M-001" "worklist top member"
pass "worklist"

curl -fsS "$BASE_URL/v1/admin/status" -H "X-Tenant: $TENANT" | jq -e '.data.counts.golden_members > 0 and (.data.runs | length) > 0' >/dev/null || fail "admin status"
curl -fsS "$BASE_URL/admin" -H "X-Tenant: $TENANT" | grep -q 'Ingest admin' || fail "admin HTML"
pass "admin view (JSON + HTML)"

curl -fsS "$BASE_URL/metrics" | grep -q '^app_http_requests_total' || fail "metrics"
pass "metrics"

echo "All smoke checks passed."
