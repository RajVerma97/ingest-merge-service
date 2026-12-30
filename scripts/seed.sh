#!/usr/bin/env bash
# Seed a running service from a local directory containing the stage exports:
#   DATA_DIR=~/Downloads/stage-2 scripts/seed.sh https://ingest-merge-service.onrender.com
set -euo pipefail

BASE="${1:-http://localhost:8080}"
DATA_DIR="${DATA_DIR:-$HOME/Downloads/stage-2}"
TENANT="${TENANT:-sierra-vista}"

for i in 1 2 3 4 5; do
  f="$DATA_DIR/members_page_$i.json"
  [ -f "$f" ] || { echo "missing $f" >&2; exit 1; }
  printf 'members page %s: ' "$i"
  curl -fsS -X POST "$BASE/v1/ingest/members" \
    -H 'Content-Type: application/json' \
    -H "X-Tenant: $TENANT" \
    -H "Idempotency-Key: members-page-$i" \
    --data-binary "@$f" | jq -c '.data | {records_received, records_landed, records_duplicate, records_rejected, golden_changed, replayed}'
done

f="$DATA_DIR/recent_claims.json"
[ -f "$f" ] || { echo "missing $f" >&2; exit 1; }
printf 'recent claims: '
curl -fsS -X POST "$BASE/v1/ingest/claims" \
  -H 'Content-Type: application/json' \
  -H "X-Tenant: $TENANT" \
  -H "Idempotency-Key: recent-claims-1" \
  --data-binary "@$f" | jq -c '.data | {records_received, records_landed, records_duplicate, records_rejected, golden_changed, replayed}'

echo 'counts:'
curl -fsS "$BASE/v1/admin/status" -H "X-Tenant: $TENANT" | jq -c '.data.counts'
