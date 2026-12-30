package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/config"
	"github.com/RajVerma97/golang-boilerplate/internal/db"
	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
	"github.com/RajVerma97/golang-boilerplate/internal/idempotency"
	"github.com/RajVerma97/golang-boilerplate/internal/ingest/source"
	"github.com/RajVerma97/golang-boilerplate/internal/logger"
	"github.com/RajVerma97/golang-boilerplate/internal/merge"
	"github.com/RajVerma97/golang-boilerplate/internal/metrics"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

type createRunInput struct {
	Source        string
	SchemaVersion string
	Mode          string
	Location      string
}

type Service struct {
	db         *pgxpool.Pool
	repo       Repo
	keys       *idempotency.Service
	merger     *merge.Merger
	httpClient *source.HTTPClient
	cfg        config.IngestConfig
}

func NewService(pool *pgxpool.Pool, merger *merge.Merger, cfg config.IngestConfig) *Service {
	return &Service{
		db:         pool,
		keys:       idempotency.NewService(),
		merger:     merger,
		httpClient: source.NewHTTPClient(cfg.HTTPTimeout, cfg.RetryBackoff, cfg.MaxRetries),
		cfg:        cfg,
	}
}

// CreateRun claims the Idempotency-Key and creates the run in one
// transaction, then executes it synchronously. A replay with the same key and
// payload returns the same run (with its current status) and never starts a
// second run; the same key with a different payload is a conflict.
func (s *Service) CreateRun(ctx context.Context, idemKey string, in createRunInput) (runResponse, bool, error) {
	ctx, span := tracing.Start(ctx, "ingest.Service.CreateRun")
	defer span.End()

	in.Source = strings.TrimSpace(in.Source)
	in.SchemaVersion = strings.TrimSpace(in.SchemaVersion)
	in.Location = strings.TrimSpace(in.Location)
	if in.SchemaVersion == "" {
		in.SchemaVersion = SchemaV1
	}
	if !SupportedSchema(in.SchemaVersion) {
		return runResponse{}, false, ErrUnknownSchemaVersion
	}
	if in.Source == "" || in.Location == "" || (in.Mode != ModeHTTP && in.Mode != ModeFile) {
		return runResponse{}, false, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST",
			"source, location and mode (http or file) are required")
	}

	payload := []any{in.Source, in.SchemaVersion, in.Mode, in.Location}
	var runID int64
	var publicID string
	var created bool

	err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		saved, isNew, err := s.keys.Claim(ctx, tx, idempotencyScope, idemKey, payload)
		if err != nil {
			return fmt.Errorf("claim ingest idempotency key: %w", err)
		}
		if !isNew {
			var ref savedRunRef
			if err := json.Unmarshal(saved, &ref); err != nil {
				return fmt.Errorf("decode saved ingest response: %w", err)
			}
			r, err := s.repo.GetRunByPublicID(ctx, tx, ref.ID)
			if err != nil {
				return fmt.Errorf("load replayed ingest run: %w", err)
			}
			runID, publicID = r.ID, r.PublicID
			return nil
		}

		r, err := s.repo.CreateRun(ctx, tx, in.Source, in.SchemaVersion, in.Mode, in.Location)
		if err != nil {
			return fmt.Errorf("create ingest run: %w", err)
		}
		if err := s.keys.Save(ctx, tx, idempotencyScope, idemKey, savedRunRef{ID: r.PublicID}); err != nil {
			return fmt.Errorf("save ingest idempotency response: %w", err)
		}
		runID, publicID, created = r.ID, r.PublicID, true
		return nil
	})
	if err != nil {
		if errors.Is(err, idempotency.ErrConflict) {
			metrics.IdempotencyOutcomesTotal.WithLabelValues(metrics.IdempotencyOutcomeConflict).Inc()
		}
		return runResponse{}, false, err
	}
	if !created {
		metrics.IdempotencyOutcomesTotal.WithLabelValues(metrics.IdempotencyOutcomeReplayed).Inc()
		r, err := s.repo.GetRunByPublicID(ctx, s.db, publicID)
		if err != nil {
			return runResponse{}, false, fmt.Errorf("load ingest run: %w", err)
		}
		return r.response(), false, nil
	}

	metrics.IdempotencyOutcomesTotal.WithLabelValues(metrics.IdempotencyOutcomeNew).Inc()

	resp, execErr := s.execute(ctx, runID)
	if execErr != nil {
		if resp.ID != "" {
			// The run is marked FAILED with the reason stored; the caller can
			// resume it. Returning the run state is more useful than a 500.
			return resp, true, nil
		}
		return runResponse{}, false, execErr
	}
	return resp, true, nil
}

func (s *Service) GetRun(ctx context.Context, publicID string) (runResponse, error) {
	ctx, span := tracing.Start(ctx, "ingest.Service.GetRun")
	defer span.End()

	r, err := s.repo.GetRunByPublicID(ctx, s.db, publicID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return runResponse{}, ErrRunNotFound
		}
		return runResponse{}, fmt.Errorf("load ingest run: %w", err)
	}
	return r.response(), nil
}

// Resume continues a non-completed run from its last committed cursor. It is
// safe after a crash: the last committed page is never reprocessed, and even
// a replayed page is a no-op thanks to raw content hashes and per-key merge.
func (s *Service) Resume(ctx context.Context, publicID string) (runResponse, error) {
	ctx, span := tracing.Start(ctx, "ingest.Service.Resume")
	defer span.End()

	r, err := s.repo.GetRunByPublicID(ctx, s.db, publicID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return runResponse{}, ErrRunNotFound
		}
		return runResponse{}, fmt.Errorf("load ingest run: %w", err)
	}
	if r.Status == StatusCompleted {
		return r.response(), nil
	}
	resp, execErr := s.execute(ctx, r.ID)
	if execErr != nil {
		if resp.ID != "" {
			return resp, nil
		}
		return runResponse{}, execErr
	}
	return resp, nil
}

// RecomputeAll rebuilds every golden record from the raw layer. Useful after
// a merge-rule change or a schema cutover: the raw layer is the source of
// truth, so this is deterministic and idempotent.
func (s *Service) RecomputeAll(ctx context.Context) (int, error) {
	ctx, span := tracing.Start(ctx, "ingest.Service.RecomputeAll")
	defer span.End()

	keys, err := s.repo.DistinctRecordKeys(ctx, s.db)
	if err != nil {
		return 0, fmt.Errorf("list raw record keys: %w", err)
	}
	count := 0
	for _, key := range keys {
		if err := db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
			return s.recomputeRecord(ctx, tx, key)
		}); err != nil {
			return count, fmt.Errorf("recompute golden record: %w", err)
		}
		count++
	}
	return count, nil
}

func (s *Service) execute(ctx context.Context, runID int64) (runResponse, error) {
	ctx, span := tracing.Start(ctx, "ingest.Service.execute")
	defer span.End()

	start := time.Now()
	r, err := s.repo.ClaimRun(ctx, s.db, runID)
	if err != nil {
		return runResponse{}, fmt.Errorf("claim ingest run: %w", err)
	}
	if r.Status == StatusCompleted {
		return r.response(), nil
	}

	for {
		// Guardrail: a misbehaving source or paginator cannot loop forever.
		if r.PagesFetched >= s.cfg.MaxPages {
			metrics.IngestRunDuration.Observe(time.Since(start).Seconds())
			return s.fail(ctx, r.ID, fmt.Errorf("max pages per run exceeded (%d)", s.cfg.MaxPages))
		}

		page, err := s.fetchPage(ctx, r)
		if err != nil {
			metrics.IngestRunDuration.Observe(time.Since(start).Seconds())
			return s.fail(ctx, r.ID, err)
		}

		landed, rejected, err := s.processPage(ctx, r, page)
		if err != nil {
			metrics.IngestRunDuration.Observe(time.Since(start).Seconds())
			return s.fail(ctx, r.ID, err)
		}
		r.PagesFetched++
		r.RecordsLanded += landed
		r.RecordsRejected += rejected
		r.Cursor = page.NextCursor

		if page.NextCursor == "" {
			metrics.IngestRunsTotal.WithLabelValues(metrics.IngestOutcomeCompleted).Inc()
			metrics.IngestRunDuration.Observe(time.Since(start).Seconds())
			final, err := s.repo.GetRunByID(ctx, s.db, r.ID)
			if err != nil {
				return runResponse{}, fmt.Errorf("load completed ingest run: %w", err)
			}
			logger.InfoCtx(ctx, "ingest run completed",
				zap.String("run_id", final.PublicID),
				zap.String("source", final.Source),
				zap.String("schema_version", final.SchemaVersion),
				zap.Int("pages", final.PagesFetched),
				zap.Int("records_landed", final.RecordsLanded),
				zap.Int("records_rejected", final.RecordsRejected),
			)
			return final.response(), nil
		}
	}
}

func (s *Service) fetchPage(ctx context.Context, r run) (Page, error) {
	ctx, span := tracing.Start(ctx, "ingest.Service.fetchPage")
	defer span.End()

	if r.Mode == ModeFile {
		body, err := source.ReadFile(r.Location)
		if err != nil {
			return Page{}, err
		}
		page, err := DecodePage(r.SchemaVersion, body)
		if err != nil {
			return Page{}, err
		}
		page.NextCursor = "" // a local export file is always a single page
		return page, nil
	}

	body, err := s.httpClient.FetchPage(ctx, r.Location, r.Cursor, s.cfg.PageLimit)
	if err != nil {
		return Page{}, err
	}
	page, err := DecodePage(r.SchemaVersion, body)
	if err != nil {
		return Page{}, err
	}
	return page, nil
}

// processPage lands one page and merges every touched record key inside a
// single transaction together with the run's cursor/counters. Either the
// whole page and the checkpoint commit, or neither does.
func (s *Service) processPage(ctx context.Context, r run, page Page) (landed, rejected int, err error) {
	ctx, span := tracing.Start(ctx, "ingest.Service.processPage")
	defer span.End()

	pageNumber := r.PagesFetched + 1
	recordKeys := make(map[string]struct{}, len(page.Items))

	err = db.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		for i, raw := range page.Items {
			rowNumber := i + 1

			entity, mapErr := MapItem(r.SchemaVersion, raw)
			if mapErr != nil {
				inserted, err := s.repo.InsertRejection(ctx, tx, r.ID, pageNumber, rowNumber, mapErr.Error(), raw)
				if err != nil {
					return fmt.Errorf("record rejection: %w", err)
				}
				if inserted {
					rejected++
				}
				continue
			}

			canonical, hash, hashErr := ContentHash(raw)
			if hashErr != nil {
				inserted, err := s.repo.InsertRejection(ctx, tx, r.ID, pageNumber, rowNumber, "invalid JSON", raw)
				if err != nil {
					return fmt.Errorf("record rejection: %w", err)
				}
				if inserted {
					rejected++
				}
				continue
			}

			inserted, err := s.repo.InsertRaw(ctx, tx, r.ID, r.Source, r.SchemaVersion, entity.RecordKey, pageNumber, string(canonical), hash)
			if err != nil {
				return fmt.Errorf("land raw record: %w", err)
			}
			if inserted {
				landed++
			}
			recordKeys[entity.RecordKey] = struct{}{}
		}

		for key := range recordKeys {
			if err := s.recomputeRecord(ctx, tx, key); err != nil {
				return fmt.Errorf("merge golden record: %w", err)
			}
		}

		if err := s.repo.AdvanceRun(ctx, tx, r.ID, page.NextCursor, 1, landed, rejected); err != nil {
			return fmt.Errorf("advance ingest run: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	metrics.IngestPagesFetchedTotal.Inc()
	if landed > 0 {
		metrics.IngestRecordsLandedTotal.Add(float64(landed))
	}
	if rejected > 0 {
		metrics.IngestRecordsRejectedTotal.Add(float64(rejected))
	}
	return landed, rejected, nil
}

// recomputeRecord rebuilds one golden record from every raw row for its key.
// Recomputing the whole key (rather than patching incrementally) makes the
// result independent of page order, retries and replays.
func (s *Service) recomputeRecord(ctx context.Context, tx pgx.Tx, recordKey string) error {
	ctx, span := tracing.Start(ctx, "ingest.Service.recomputeRecord")
	defer span.End()

	rows, err := s.repo.LoadRawRows(ctx, tx, recordKey)
	if err != nil {
		return err
	}
	candidates := make([]merge.Candidate, 0, len(rows))
	for _, row := range rows {
		entity, err := MapItem(row.SchemaVersion, row.Payload)
		if err != nil {
			// Raw rows are only written after MapItem succeeded for their
			// schema version, so an unmappable row means a mapping bug.
			return fmt.Errorf("map raw record %d: %w", row.ID, err)
		}
		candidates = append(candidates, merge.Candidate{
			RawRecordID:     row.ID,
			Source:          row.Source,
			SourceRecordKey: row.SourceRecordKey,
			SchemaVersion:   row.SchemaVersion,
			UpdatedAt:       entity.UpdatedAt,
			Fields:          entity.Fields,
		})
	}
	if len(candidates) == 0 {
		return nil
	}

	res := s.merger.Merge(candidates)
	goldenID, _, err := s.repo.UpsertGolden(ctx, tx, recordKey, res.Fields)
	if err != nil {
		return err
	}
	if err := s.repo.ReplaceProvenance(ctx, tx, goldenID, res.Provenance); err != nil {
		return err
	}
	return s.repo.ReplaceConflicts(ctx, tx, goldenID, res.Conflicts)
}

// fail marks the run FAILED with a safe reason and returns the failed run
// state together with the original error.
func (s *Service) fail(ctx context.Context, runID int64, cause error) (runResponse, error) {
	ctx, span := tracing.Start(ctx, "ingest.Service.fail")
	defer span.End()

	metrics.IngestRunsTotal.WithLabelValues(metrics.IngestOutcomeFailed).Inc()
	if err := s.repo.MarkFailed(ctx, s.db, runID, cause.Error()); err != nil {
		return runResponse{}, fmt.Errorf("mark ingest run failed: %w (original: %v)", err, cause)
	}
	r, err := s.repo.GetRunByID(ctx, s.db, runID)
	if err != nil {
		return runResponse{}, fmt.Errorf("load failed ingest run: %w", err)
	}
	logger.WarnCtx(ctx, "ingest run failed",
		zap.String("run_id", r.PublicID),
		zap.String("source", r.Source),
		zap.String("error", cause.Error()),
	)
	return r.response(), cause
}
