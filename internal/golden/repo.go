package golden

import (
	"context"
	"encoding/json"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type Repo struct{}

type recordRow struct {
	ID        int64
	PublicID  string
	RecordKey string
	Fields    []byte
	Version   int
	UpdatedAt time.Time
}

// startRepo opens a database span for a repository method.
func startRepo(ctx context.Context, method, table string) (context.Context, trace.Span) {
	return tracing.Start(ctx, "golden.Repo."+method,
		attribute.String("db.system", "postgresql"),
		attribute.String("db.operation.name", "SELECT"),
		attribute.String("db.collection.name", table),
	)
}

func (Repo) GetRecord(ctx context.Context, db *pgxpool.Pool, publicID string) (recordRow, error) {
	ctx, span := startRepo(ctx, "GetRecord", "golden_records")
	defer span.End()

	var r recordRow
	err := db.QueryRow(ctx, `SELECT id, public_id::text, record_key, fields, version, updated_at
		FROM golden_records WHERE public_id = $1`, publicID).Scan(
		&r.ID, &r.PublicID, &r.RecordKey, &r.Fields, &r.Version, &r.UpdatedAt)
	return r, err
}

func (Repo) GetProvenance(ctx context.Context, db *pgxpool.Pool, goldenID int64) ([]provenanceResponse, error) {
	ctx, span := startRepo(ctx, "GetProvenance", "field_provenance")
	defer span.End()

	rows, err := db.Query(ctx, `SELECT field, source, source_record_key, value, source_updated_at
		FROM field_provenance WHERE golden_record_id = $1 ORDER BY field`, goldenID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []provenanceResponse
	for rows.Next() {
		var p provenanceResponse
		var updated *time.Time
		if err := rows.Scan(&p.Field, &p.Source, &p.SourceRecordKey, &p.Value, &updated); err != nil {
			return nil, err
		}
		if updated != nil {
			p.SourceUpdatedAt = *updated
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (Repo) GetConflicts(ctx context.Context, db *pgxpool.Pool, goldenID int64) ([]conflictResponse, error) {
	ctx, span := startRepo(ctx, "GetConflicts", "merge_conflicts")
	defer span.End()

	rows, err := db.Query(ctx, `SELECT field, COALESCE(winning_source, ''), COALESCE(reason, ''), candidates
		FROM merge_conflicts WHERE golden_record_id = $1 ORDER BY field, id`, goldenID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []conflictResponse
	for rows.Next() {
		var c conflictResponse
		var raw []byte
		if err := rows.Scan(&c.Field, &c.WinningSource, &c.Reason, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &c.Candidates); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListRecords returns up to limit records after the given keyset id.
func (Repo) ListRecords(ctx context.Context, db *pgxpool.Pool, after int64, limit int) ([]listItem, error) {
	ctx, span := startRepo(ctx, "ListRecords", "golden_records")
	defer span.End()

	rows, err := db.Query(ctx, `SELECT id, public_id::text, record_key, version, updated_at
		FROM golden_records WHERE id > $1 ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []listItem
	for rows.Next() {
		var it listItem
		if err := rows.Scan(&it.after, &it.ID, &it.RecordKey, &it.Version, &it.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}
