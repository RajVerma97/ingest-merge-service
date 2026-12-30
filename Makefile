DB_USER     ?= postgres
DB_PASSWORD ?= postgres
DB_NAME     ?= app
DB_SSLMODE  ?= disable

-include .env
export

# goose runs on the host, so use the published port, not postgres:5432.
DB_HOST_PORT ?= 54322
DB_URL = postgres://$(strip $(DB_USER)):$(strip $(DB_PASSWORD))@localhost:$(strip $(DB_HOST_PORT))/$(strip $(DB_NAME))?sslmode=$(strip $(DB_SSLMODE))
GOOSE  = goose -dir migrations postgres "$(DB_URL)"

# Integration tests TRUNCATE every table, so they default to a scratch database
# (created by test-integration) instead of the dev database.
TEST_DB_NAME ?= app_test
TEST_DATABASE_URL ?= postgres://$(strip $(DB_USER)):$(strip $(DB_PASSWORD))@localhost:$(strip $(DB_HOST_PORT))/$(strip $(TEST_DB_NAME))?sslmode=$(strip $(DB_SSLMODE))

.PHONY: run build test test-integration compose-up compose-down logs fake-source \
        migrate-up migrate-down migrate-status migrate-new smoke reset

run:
	go run ./cmd/api

build:
	go build -o bin/api ./cmd/api
	go build -o bin/fake-source ./cmd/fake-source

test:
	go test ./...

test-integration:
	@docker compose exec -T postgres psql -U $(DB_USER) -d postgres -c "CREATE DATABASE $(TEST_DB_NAME)" >/dev/null 2>&1 || true
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test ./... -count=1

compose-up:
	docker compose up -d --build

compose-down:
	docker compose down

logs:
	docker compose logs -f api

fake-source:
	go run ./cmd/fake-source

migrate-up:
	$(GOOSE) up

migrate-down:
	$(GOOSE) down

migrate-status:
	$(GOOSE) status

migrate-new:
	goose -dir migrations create $(name) sql

# Smoke runs against the API in compose when it is up, otherwise localhost.
smoke:
	@if docker compose ps --status running --services 2>/dev/null | grep -qx api; then \
		docker compose exec -T api wget -qO- http://localhost:8080/health >/dev/null 2>&1 || true; \
		BASE_URL="http://localhost:8080" ./scripts/smoke.sh; \
	else \
		BASE_URL="$${BASE_URL:-http://localhost:8080}" ./scripts/smoke.sh; \
	fi

reset:
	docker compose down -v
