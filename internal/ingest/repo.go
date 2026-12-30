package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/RajVerma97/golang-boilerplate/internal/merge"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Querier is satisfied by both *pgxpool.Pool and pgx.Tx.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type Repo struct{}

const runColumns = `id, public_id::text, source, schema_version, mode, location, status, cursor,
	pages_fetched, records_landed, records_rejected, COALESCE(last_error, ''), created_at, updated_at, completed_at`

// startRepo opens a database span for a repository method.
func startRepo(ctx context.Context, method, operation, table string) (context.Context, trace.Span) {
	return tracing.Start(ctx, "ingest.Repo."+method,
		attribute.String("db.system", "postgresql"),
		attribute.String("db.operation.name", operation),
		attribute.String("db.collection.name", table),
	)
}

func scanRun(row pgx.Row) (run, error) {
	var r run
	err := row.Scan(&r.ID, &r.PublicID, &r.Source, &r.SchemaVersion, &r.Mode, &r.Location,
		&r.Status, &r.Cursor, &r.PagesFetched, &r.RecordsLanded, &r.RecordsRejected,
		&r.LastError, &r.CreatedAt, &r.UpdatedAt, &r.CompletedAt)
	return r, err
}

func (Repo) CreateRun(ctx context.Context, tx pgx.Tx, source, schemaVersion, mode, location string) (run, error) {
	ctx, span := startRepo(ctx, "CreateRun", "INSERT", "ingest_runs")
	defer span.End()

	return scanRun(tx.QueryRow(ctx, `INSERT INTO ingest_runs (source, schema_version, mode, location)
		VALUES ($1, $2, $3, $4) RETURNING `+runColumns, source, schemaVersion, mode, location))
}

func (Repo) GetRunByPublicID(ctx context.Context, q Querier, publicID string) (run, error) {
	ctx, span := startRepo(ctx, "GetRunByPublicID", "SELECT", "ingest_runs")
	defer span.End()

	return scanRun(q.QueryRow(ctx, `SELECT `+runColumns+` FROM ingest_runs WHERE public_id = $1`, publicID))
}

func (Repo) GetRunByID(ctx context.Context, q Querier, id int64) (run, error) {
	ctx, span := startRepo(ctx, "GetRunByID", "SELECT", "ingest_runs")
	defer span.End()

	return scanRun(q.QueryRow(ctx, `SELECT `+runColumns+` FROM ingest_runs WHERE id = $1`, id))
}

// ClaimRun marks a non-completed run RUNNING and returns it. A completed run
// is returned unchanged so execute() can short-circuit.
func (Repo) ClaimRun(ctx context.Context, q Querier, id int64) (run, error) {
	ctx, span := startRepo(ctx, "ClaimRun", "UPDATE", "ingest_runs")
	defer span.End()

	r, err := scanRun(q.QueryRow(ctx, `UPDATE ingest_runs SET status = 'RUNNING', last_error = NULL, updated_at = now()
		WHERE id = $1 AND status <> 'COMPLETED' RETURNING `+runColumns, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return scanRun(q.QueryRow(ctx, `SELECT `+runColumns+` FROM ingest_runs WHERE id = $1`, id))
	}
	return r, err
}

// AdvanceRun records a committed page. nextCursor == "" marks the run
// COMPLETED atomically with the page's counters.
func (Repo) AdvanceRun(ctx context.Context, tx pgx.Tx, id int64, nextCursor string, pagesDelta, landedDelta, rejectedDelta int) error {
	ctx, span := startRepo(ctx, "AdvanceRun", "UPDATE", "ingest_runs")
	defer span.End()

	_, err := tx.Exec(ctx, `UPDATE ingest_runs SET
			cursor = $2,
			pages_fetched = pages_fetched + $3,
			records_landed = records_landed + $4,
			records_rejected = records_rejected + $5,
			status = CASE WHEN $2 = '' THEN 'COMPLETED' ELSE 'RUNNING' END,
			completed_at = CASE WHEN $2 = '' THEN now() ELSE completed_at END,
			updated_at = now()
		WHERE id = $1`, id, nextCursor, pagesDelta, landedDelta, rejectedDelta)
	return err
}

func (Repo) MarkFailed(ctx context.Context, q Querier, id int64, reason string) error {
	ctx, span := startRepo(ctx, "MarkFailed", "UPDATE", "ingest_runs")
	defer span.End()

	if len(reason) > maxErrorLength {
		reason = reason[:maxErrorLength]
	}
	_, err := q.Exec(ctx, `UPDATE ingest_runs SET status = 'FAILED', last_error = $2, updated_at = now()
		WHERE id = $1 AND status <> 'COMPLETED'`, id, reason)
	return err
}

// InsertRaw appends a raw record. Returns false when this exact version
// (same source, key and content hash) was already landed.
func (Repo) InsertRaw(ctx context.Context, tx pgx.Tx, runID int64, source, schemaVersion, recordKey string, pageNumber int, payload, contentHash string) (bool, error) {
	ctx, span := startRepo(ctx, "InsertRaw", "INSERT", "raw_records")
	defer span.End()

	tag, err := tx.Exec(ctx, `INSERT INTO raw_records
		(ingest_run_id, source, schema_version, source_record_key, page_number, payload, content_hash)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7)
		ON CONFLICT (source, source_record_key, content_hash) DO NOTHING`,
		runID, source, schemaVersion, recordKey, pageNumber, payload, contentHash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// InsertRejection records an unmappable row once per (run, page, row).
func (Repo) InsertRejection(ctx context.Context, tx pgx.Tx, runID int64, pageNumber, rowNumber int, reason string, rawPayload []byte) (bool, error) {
	ctx, span := startRepo(ctx, "InsertRejection", "INSERT", "ingest_rejections")
	defer span.End()

	var payload any
	if len(rawPayload) > 0 {
		payload = string(rawPayload)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO ingest_rejections (ingest_run_id, page_number, row_number, reason, raw_payload)
		VALUES ($1, $2, $3, $4, $5::jsonb)
		ON CONFLICT (ingest_run_id, page_number, row_number) DO NOTHING`,
		runID, pageNumber, rowNumber, reason, payload)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

type rawRow struct {
	ID              int64
	Source          string
	SchemaVersion   string
	SourceRecordKey string
	Payload         []byte
}

// LoadRawRows returns every landed version of one record key across sources,
// ordered by id so merge tie-breaks are deterministic.
func (Repo) LoadRawRows(ctx context.Context, q Querier, recordKey string) ([]rawRow, error) {
	ctx, span := startRepo(ctx, "LoadRawRows", "SELECT", "raw_records")
	defer span.End()

	rows, err := q.Query(ctx, `SELECT id, source, schema_version, source_record_key, payload
		FROM raw_records WHERE source_record_key = $1 ORDER BY id`, recordKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []rawRow
	for rows.Next() {
		var r rawRow
		if err := rows.Scan(&r.ID, &r.Source, &r.SchemaVersion, &r.SourceRecordKey, &r.Payload); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpsertGolden writes merged fields. It bumps version and updated_at only when
// the golden fields actually changed, and returns the row id plus whether a
// write happened.
func (Repo) UpsertGolden(ctx context.Context, tx pgx.Tx, recordKey string, fields map[string]string) (id int64, changed bool, err error) {
	ctx, span := startRepo(ctx, "UpsertGolden", "UPSERT", "golden_records")
	defer span.End()

	b, err := json.Marshal(fields)
	if err != nil {
		return 0, false, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO golden_records (record_key, fields)
		VALUES ($1, $2::jsonb)
		ON CONFLICT (record_key) DO UPDATE
		SET fields = EXCLUDED.fields,
		    version = golden_records.version + 1,
		    updated_at = now()
		WHERE golden_records.fields IS DISTINCT FROM EXCLUDED.fields
		RETURNING id`, recordKey, string(b)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT id FROM golden_records WHERE record_key = $1`, recordKey).Scan(&id)
		return id, false, err
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// ReplaceProvenance rewrites provenance for a golden record so it always
// reflects the current set of raw candidates.
func (Repo) ReplaceProvenance(ctx context.Context, tx pgx.Tx, goldenID int64, prov map[string]merge.Provenance) error {
	ctx, span := startRepo(ctx, "ReplaceProvenance", "REPLACE", "field_provenance")
	defer span.End()

	if _, err := tx.Exec(ctx, `DELETE FROM field_provenance WHERE golden_record_id = $1`, goldenID); err != nil {
		return err
	}
	for _, p := range prov {
		if _, err := tx.Exec(ctx, `INSERT INTO field_provenance
			(golden_record_id, field, raw_record_id, source, source_record_key, value, source_updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			goldenID, p.Field, p.RawRecordID, p.Source, p.SourceRecordKey, p.Value, p.SourceUpdatedAt); err != nil {
			return err
		}
	}
	return nil
}

// ReplaceConflicts rewrites the open conflicts for a golden record.
func (Repo) ReplaceConflicts(ctx context.Context, tx pgx.Tx, goldenID int64, conflicts []merge.Conflict) error {
	ctx, span := startRepo(ctx, "ReplaceConflicts", "REPLACE", "merge_conflicts")
	defer span.End()

	if _, err := tx.Exec(ctx, `DELETE FROM merge_conflicts WHERE golden_record_id = $1`, goldenID); err != nil {
		return err
	}
	for _, c := range conflicts {
		cands, err := json.Marshal(c.Candidates)
		if err != nil {
			return err
		}
		winRaw := any(nil)
		if c.WinningRawRecordID > 0 {
			winRaw = c.WinningRawRecordID
		}
		if _, err := tx.Exec(ctx, `INSERT INTO merge_conflicts
			(golden_record_id, field, fingerprint, candidates, winning_raw_record, winning_source, reason)
			VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7)`,
			goldenID, c.Field, c.Fingerprint, string(cands), winRaw, c.WinningSource, c.Reason); err != nil {
			return err
		}
	}
	return nil
}

// DistinctRecordKeys lists every record key present in the raw layer, for a
// full re-merge from raw.
func (Repo) DistinctRecordKeys(ctx context.Context, q Querier) ([]string, error) {
	ctx, span := startRepo(ctx, "DistinctRecordKeys", "SELECT", "raw_records")
	defer span.End()

	rows, err := q.Query(ctx, `SELECT DISTINCT source_record_key FROM raw_records ORDER BY source_record_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, fmt.Errorf("scan record key: %w", err)
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}
