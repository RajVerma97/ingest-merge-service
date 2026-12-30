package golden

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Remerger is implemented by ingest.Service: it rebuilds golden records from
// the raw layer. Declaring the interface here means golden does not import
// ingest.
type Remerger interface {
	RecomputeAll(ctx context.Context) (int, error)
}

type Service struct {
	db   *pgxpool.Pool
	repo Repo
}

func NewService(pool *pgxpool.Pool) *Service {
	return &Service{db: pool}
}

func (s *Service) Get(ctx context.Context, publicID string) (recordResponse, error) {
	ctx, span := tracing.Start(ctx, "golden.Service.Get")
	defer span.End()

	row, err := s.repo.GetRecord(ctx, s.db, publicID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return recordResponse{}, ErrRecordNotFound
		}
		return recordResponse{}, fmt.Errorf("load golden record: %w", err)
	}

	fields := map[string]string{}
	if len(row.Fields) > 0 {
		if err := json.Unmarshal(row.Fields, &fields); err != nil {
			return recordResponse{}, fmt.Errorf("decode golden fields: %w", err)
		}
	}
	prov, err := s.repo.GetProvenance(ctx, s.db, row.ID)
	if err != nil {
		return recordResponse{}, fmt.Errorf("load field provenance: %w", err)
	}
	conflicts, err := s.repo.GetConflicts(ctx, s.db, row.ID)
	if err != nil {
		return recordResponse{}, fmt.Errorf("load merge conflicts: %w", err)
	}

	return recordResponse{
		ID:         row.PublicID,
		RecordKey:  row.RecordKey,
		Fields:     fields,
		Version:    row.Version,
		UpdatedAt:  row.UpdatedAt,
		Provenance: prov,
		Conflicts:  conflicts,
	}, nil
}

// List returns a keyset-paginated slice of golden records.
func (s *Service) List(ctx context.Context, after int64, limit int) (listResponse, error) {
	ctx, span := tracing.Start(ctx, "golden.Service.List")
	defer span.End()

	rows, err := s.repo.ListRecords(ctx, s.db, after, limit+1)
	if err != nil {
		return listResponse{}, fmt.Errorf("list golden records: %w", err)
	}
	resp := listResponse{Items: rows}
	if len(rows) > limit {
		resp.Items = rows[:limit]
		next := rows[limit-1].after
		resp.NextAfter = &next
	}
	if resp.Items == nil {
		resp.Items = []listItem{}
	}
	return resp, nil
}

// RecomputeAll delegates to the remerger and wraps unexpected errors.
func (s *Service) RecomputeAll(ctx context.Context, remerger Remerger) (int, error) {
	ctx, span := tracing.Start(ctx, "golden.Service.RecomputeAll")
	defer span.End()

	count, err := remerger.RecomputeAll(ctx)
	if err != nil {
		return count, fmt.Errorf("recompute golden records: %w", err)
	}
	return count, nil
}
