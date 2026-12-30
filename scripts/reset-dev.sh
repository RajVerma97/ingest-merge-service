#!/usr/bin/env bash
# Stops the compose stack and deletes the Postgres volume (fresh database).
set -euo pipefail
cd "$(dirname "$0")/.."
docker compose down -v
