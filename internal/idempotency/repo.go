package idempotency

import (
	"context"

	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type Repo struct{}

// startRepo opens a database span for a repository method.
func startRepo(ctx context.Context, method, operation string) (context.Context, trace.Span) {
	return tracing.Start(ctx, "idempotency.Repo."+method,
		attribute.String("db.system", "postgresql"),
		attribute.String("db.operation.name", operation),
		attribute.String("db.collection.name", "idempotency_keys"),
	)
}

// Insert returns false if the key already exists.
func (Repo) Insert(ctx context.Context, tx pgx.Tx, scope, key, hash string) (bool, error) {
	ctx, span := startRepo(ctx, "Insert", "INSERT")
	defer span.End()

	tag, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (scope, key, request_hash)
		VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, scope, key, hash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (Repo) Get(ctx context.Context, tx pgx.Tx, scope, key string) (hash string, response []byte, err error) {
	ctx, span := startRepo(ctx, "Get", "SELECT")
	defer span.End()

	err = tx.QueryRow(ctx, `SELECT request_hash, response_body FROM idempotency_keys
		WHERE scope = $1 AND key = $2`, scope, key).Scan(&hash, &response)
	return
}

func (Repo) SetResponse(ctx context.Context, tx pgx.Tx, scope, key string, response []byte) error {
	ctx, span := startRepo(ctx, "SetResponse", "UPDATE")
	defer span.End()

	_, err := tx.Exec(ctx, `UPDATE idempotency_keys SET response_body = $1
		WHERE scope = $2 AND key = $3`, response, scope, key)
	return err
}
