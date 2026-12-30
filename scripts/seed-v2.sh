#!/usr/bin/env bash
# Ingest the synthetic Northstar member export v2 sample into a running API.
# The v2 files are NOT committed; pass the directory that contains them:
#   V2_DIR=~/Downloads/stage-3 bash scripts/seed-v2.sh http://localhost:8080
#   V2_DIR=~/Downloads/stage-3 bash scripts/seed-v2.sh https://ingest-merge-service.onrender.com
set -euo pipefail

BASE_URL="${1:-http://localhost:8080}"
V2_DIR="${V2_DIR:-$HOME/Downloads/stage-3}"
TENANT="${TENANT:-sierra-vista}"

if [ ! -f "$V2_DIR/members_v2_page_1.json" ]; then
  echo "missing $V2_DIR/members_v2_page_1.json" >&2
  exit 1
fi

resp="$(curl -fsS -X POST "$BASE_URL/v1/ingest/members" \
  -H 'Content-Type: application/json' \
  -H "X-Tenant: $TENANT" \
  -H 'Idempotency-Key: members-v2-page-1' \
  --data-binary @"$V2_DIR/members_v2_page_1.json")"
echo "members v2 page 1: $(jq -c '.data | {schema_version, records_received, records_landed, records_duplicate, records_rejected, golden_changed, replayed}' <<<"$resp")"
echo "reconciliation: $(curl -fsS "$BASE_URL/v1/admin/status" -H "X-Tenant: $TENANT" | jq -c '.data.reconciliation')"
echo "counts: $(curl -fsS "$BASE_URL/v1/admin/status" -H "X-Tenant: $TENANT" | jq -c '.data.counts')"
