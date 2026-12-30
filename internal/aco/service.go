package aco

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
	"github.com/RajVerma97/golang-boilerplate/internal/idempotency"
	"github.com/RajVerma97/golang-boilerplate/internal/logger"
	"github.com/RajVerma97/golang-boilerplate/internal/metrics"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

type Service struct {
	db         *pgxpool.Pool
	idem       *idempotency.Service
	priorities map[string]int
}

func NewService(pool *pgxpool.Pool, idem *idempotency.Service, priorities map[string]int) *Service {
	if len(priorities) == 0 {
		priorities = map[string]int{SourceMembersV2: 25, SourceMembers: 20, SourceClaims: 10}
	}
	return &Service{db: pool, idem: idem, priorities: priorities}
}

type tenant struct {
	ID   int64
	Slug string
	Name string
}

type IngestInput struct {
	TenantSlug     string
	Dataset        string
	SchemaVersion  string // "", "auto", "v1" or "v2" (members only)
	IdempotencyKey string
	Body           []byte
}

// resolveSchemaVersion detects the members export version from the payload
// shape (v1 has data[], v2 has members[] + schema_version "2.x") and applies an
// optional explicit switch. A forced version that contradicts the payload is
// rejected instead of guessing.
func resolveSchemaVersion(body any, forced string) (string, error) {
	detected := SchemaV1
	if m, ok := body.(map[string]any); ok {
		if _, has := m["members"]; has {
			detected = SchemaV2
		}
		if sv, ok := m["schema_version"].(string); ok && strings.HasPrefix(strings.TrimSpace(sv), "2") {
			detected = SchemaV2
		}
	}
	forced = strings.ToLower(strings.TrimSpace(forced))
	switch forced {
	case "", "auto":
		return detected, nil
	case SchemaV1, SchemaV2:
		if forced != detected {
			return "", httpx.NewError(http.StatusBadRequest, "SCHEMA_VERSION_MISMATCH", "payload does not match requested schema version "+forced)
		}
		return detected, nil
	default:
		return "", httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "schema_version must be v1, v2 or auto")
	}
}

func (s *Service) resolveTenant(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, slug string) (tenant, error) {
	if strings.TrimSpace(slug) == "" {
		slug = DefaultTenant
	}
	slug = strings.ToLower(strings.TrimSpace(slug))
	var t tenant
	err := q.QueryRow(ctx, `SELECT id, slug, name FROM tenants WHERE slug = $1`, slug).Scan(&t.ID, &t.Slug, &t.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return tenant{}, ErrTenantNotFound
	}
	return t, err
}

// Ingest processes one uploaded export file (a members page or the claims
// export) atomically and idempotently. Re-uploading the same file lands zero
// new rows and leaves golden records, counts and versions untouched.
func (s *Service) Ingest(ctx context.Context, in IngestInput) (runResponse, bool, error) {
	start := time.Now()
	ctx, span := tracing.Start(ctx, "aco.Service.Ingest")
	defer span.End()

	if in.Dataset != DatasetMembers && in.Dataset != DatasetClaims {
		return runResponse{}, false, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "dataset must be members or claims")
	}
	if len(in.Body) == 0 {
		return runResponse{}, false, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "request body is required")
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return runResponse{}, false, fmt.Errorf("begin ingest tx: %w", err)
	}
	defer tx.Rollback(ctx)

	t, err := s.resolveTenant(ctx, tx, in.TenantSlug)
	if err != nil {
		return runResponse{}, false, err
	}

	// Normalise the body for idempotency fingerprinting (key order independent).
	var bodyAny any
	if err := json.Unmarshal(in.Body, &bodyAny); err != nil {
		return runResponse{}, false, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "request body must be valid JSON")
	}
	fingerprintPayload := map[string]any{"tenant": t.Slug, "dataset": in.Dataset, "payload": bodyAny}

	schemaVersion := SchemaV1
	if in.Dataset == DatasetMembers {
		sv, err := resolveSchemaVersion(bodyAny, in.SchemaVersion)
		if err != nil {
			return runResponse{}, false, err
		}
		schemaVersion = sv
	}

	if in.IdempotencyKey != "" {
		saved, isNew, err := s.idem.Claim(ctx, tx, "ingest:"+t.Slug+":"+in.Dataset, in.IdempotencyKey, fingerprintPayload)
		if err != nil {
			if errors.Is(err, idempotency.ErrConflict) {
				metrics.IdempotencyOutcomesTotal.WithLabelValues(metrics.IdempotencyOutcomeConflict).Inc()
				return runResponse{}, false, httpx.NewError(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "idempotency key reused with a different payload")
			}
			return runResponse{}, false, fmt.Errorf("claim idempotency key: %w", err)
		}
		if !isNew {
			var resp runResponse
			if err := json.Unmarshal(saved, &resp); err != nil {
				return runResponse{}, false, fmt.Errorf("decode idempotent response: %w", err)
			}
			metrics.IdempotencyOutcomesTotal.WithLabelValues(metrics.IdempotencyOutcomeReplayed).Inc()
			(span).AddEvent("idempotent_replay")
			resp.Replayed = true
			return resp, true, nil
		}
		metrics.IdempotencyOutcomesTotal.WithLabelValues(metrics.IdempotencyOutcomeNew).Inc()
	}

	source := SourceMembers
	if schemaVersion == SchemaV2 {
		source = SourceMembersV2
	}
	if in.Dataset == DatasetClaims {
		source = SourceClaims
	}

	var runID int64
	var runPublicID string
	var createdAt time.Time
	err = tx.QueryRow(ctx, `INSERT INTO member_import_runs (tenant_id, dataset, source, schema_version, status)
		VALUES ($1, $2, $3, $4, 'RUNNING') RETURNING id, public_id::text, created_at`,
		t.ID, in.Dataset, source, schemaVersion).Scan(&runID, &runPublicID, &createdAt)
	if err != nil {
		return runResponse{}, false, fmt.Errorf("create import run: %w", err)
	}

	resp := runResponse{
		ID: runPublicID, Tenant: t.Slug, Dataset: in.Dataset, Source: source,
		SchemaVersion: schemaVersion,
		Status:        StatusCompleted, CreatedAt: createdAt,
	}

	var affected []string
	if in.Dataset == DatasetMembers {
		if schemaVersion == SchemaV2 {
			if err := s.ingestMembersV2(ctx, tx, t.ID, runID, in.Body, &resp, &affected); err != nil {
				return runResponse{}, false, err
			}
		} else {
			if err := s.ingestMembersV1(ctx, tx, t.ID, runID, in.Body, &resp, &affected); err != nil {
				return runResponse{}, false, err
			}
		}
	} else {
		if err := s.ingestClaims(ctx, tx, t.ID, runID, in.Body, &resp, &affected); err != nil {
			return runResponse{}, false, err
		}
	}

	sort.Strings(affected)
	for _, mbrID := range affected {
		changed, err := s.recomputeMember(ctx, tx, t.ID, mbrID)
		if err != nil {
			return runResponse{}, false, err
		}
		if changed {
			resp.GoldenChanged++
		}
	}

	var completedAt time.Time
	err = tx.QueryRow(ctx, `UPDATE member_import_runs
		SET status = 'COMPLETED', records_received = $2, records_landed = $3,
		    records_duplicate = $4, records_rejected = $5, golden_changed = $6,
		    completed_at = now()
		WHERE id = $1 RETURNING completed_at`,
		runID, resp.RecordsReceived, resp.RecordsLanded, resp.RecordsDuplicate,
		resp.RecordsRejected, resp.GoldenChanged).Scan(&completedAt)
	if err != nil {
		return runResponse{}, false, fmt.Errorf("complete import run: %w", err)
	}
	resp.CompletedAt = &completedAt

	if in.IdempotencyKey != "" {
		if err := s.idem.Save(ctx, tx, "ingest:"+t.Slug+":"+in.Dataset, in.IdempotencyKey, resp); err != nil {
			return runResponse{}, false, fmt.Errorf("save idempotent response: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return runResponse{}, false, fmt.Errorf("commit ingest tx: %w", err)
	}

	metrics.IngestRunsTotal.WithLabelValues(metrics.IngestOutcomeCompleted).Inc()
	metrics.IngestRunDuration.Observe(time.Since(start).Seconds())
	metrics.IngestRecordsLandedTotal.Add(float64(resp.RecordsLanded))
	metrics.IngestRecordsRejectedTotal.Add(float64(resp.RecordsRejected))
	if in.Dataset == DatasetMembers {
		metrics.IngestPagesFetchedTotal.Inc()
	}
	logger.InfoCtx(ctx, "ingest completed",
		zap.String("tenant", t.Slug), zap.String("dataset", in.Dataset),
		zap.String("schema_version", schemaVersion),
		zap.String("run_id", runPublicID), zap.Int("received", resp.RecordsReceived),
		zap.Int("landed", resp.RecordsLanded), zap.Int("duplicate", resp.RecordsDuplicate),
		zap.Int("rejected", resp.RecordsRejected), zap.Int("golden_changed", resp.GoldenChanged),
	)
	return resp, false, nil
}

func (s *Service) ingestMembersV1(ctx context.Context, tx pgx.Tx, tenantID, runID int64, body []byte, resp *runResponse, affected *[]string) error {
	var page membersPage
	if err := json.Unmarshal(body, &page); err != nil {
		return httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "members payload must be an object with data[]")
	}
	if page.Data == nil {
		return httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "members payload must include data[]")
	}
	var snapshotDate *time.Time
	if strings.TrimSpace(page.SnapshotDate) != "" {
		t, err := time.Parse("2006-01-02", strings.TrimSpace(page.SnapshotDate))
		if err != nil {
			return httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "snapshot_date must be YYYY-MM-DD")
		}
		snapshotDate = &t
	}
	seen := map[string]bool{}
	for idx, raw := range page.Data {
		resp.RecordsReceived++
		var row memberRow
		if err := json.Unmarshal(raw, &row); err != nil {
			if err := insertRejection(ctx, tx, runID, tenantID, idx, "invalid_json", raw); err != nil {
				return err
			}
			resp.RecordsRejected++
			continue
		}
		if reason := validateMemberRow(&row); reason != "" {
			if err := insertRejection(ctx, tx, runID, tenantID, idx, reason, raw); err != nil {
				return err
			}
			resp.RecordsRejected++
			continue
		}
		// Canonical payload/hash: independent of whitespace and key order.
		var canonical any
		_ = json.Unmarshal(raw, &canonical)
		normBytes, _ := json.Marshal(canonical)
		sum := sha256.Sum256(normBytes)
		hash := hex.EncodeToString(sum[:])

		eventTime := time.Time{}
		if row.LastContactAt != nil && strings.TrimSpace(*row.LastContactAt) != "" {
			if t, err := time.Parse(time.RFC3339, strings.TrimSpace(*row.LastContactAt)); err == nil {
				eventTime = t.UTC()
			}
		}
		if eventTime.IsZero() && snapshotDate != nil {
			eventTime = snapshotDate.UTC()
		}

		var rawID int64
		err := tx.QueryRow(ctx, `INSERT INTO raw_member_records
			(tenant_id, run_id, source, schema_version, mbr_id, content_hash, payload, snapshot_date, event_time, consent_event_time)
			VALUES ($1, $2, $3, 'v1', $4, $5, $6::jsonb, $7, $8, $8)
			ON CONFLICT (tenant_id, source, mbr_id, content_hash) DO NOTHING
			RETURNING id`,
			tenantID, runID, SourceMembers, row.MbrID, hash, string(normBytes), snapshotDate, nullableTime(eventTime)).
			Scan(&rawID)
		if errors.Is(err, pgx.ErrNoRows) {
			resp.RecordsDuplicate++
		} else if err != nil {
			return fmt.Errorf("insert raw member row: %w", err)
		} else {
			resp.RecordsLanded++
		}
		if !seen[row.MbrID] {
			seen[row.MbrID] = true
			*affected = append(*affected, row.MbrID)
		}
	}
	return nil
}

func (s *Service) ingestMembersV2(ctx context.Context, tx pgx.Tx, tenantID, runID int64, body []byte, resp *runResponse, affected *[]string) error {
	var page membersPageV2
	if err := json.Unmarshal(body, &page); err != nil {
		return httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "members v2 payload must be an object with members[]")
	}
	if page.Members == nil {
		return httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "members v2 payload must include members[]")
	}
	seen := map[string]bool{}
	for idx, raw := range page.Members {
		resp.RecordsReceived++
		var src memberRowV2
		if err := json.Unmarshal(raw, &src); err != nil {
			if err := insertRejection(ctx, tx, runID, tenantID, idx, "invalid_json", raw); err != nil {
				return err
			}
			resp.RecordsRejected++
			continue
		}
		row, meta, reason := src.toCanonical()
		if reason != "" {
			if err := insertRejection(ctx, tx, runID, tenantID, idx, reason, raw); err != nil {
				return err
			}
			resp.RecordsRejected++
			continue
		}
		// Canonical payload + hash include the v2 consent timestamp so the same
		// v2 row replayed is a duplicate, while a changed consent update lands.
		canonBytes, _ := json.Marshal(row)
		hashInput, _ := json.Marshal(struct {
			SchemaVersion    string    `json:"schema_version"`
			ConsentEventTime string    `json:"consent_event_time"`
			Row              memberRow `json:"row"`
		}{SchemaV2, meta.ConsentEventTime.UTC().Format(time.RFC3339Nano), row})
		sum := sha256.Sum256(hashInput)
		hash := hex.EncodeToString(sum[:])
		var rawID int64
		err := tx.QueryRow(ctx, `INSERT INTO raw_member_records
			(tenant_id, run_id, source, schema_version, mbr_id, content_hash, payload, snapshot_date, event_time, consent_event_time)
			VALUES ($1, $2, $3, 'v2', $4, $5, $6::jsonb, NULL, $7, $8)
			ON CONFLICT (tenant_id, source, mbr_id, content_hash) DO NOTHING
			RETURNING id`,
			tenantID, runID, SourceMembersV2, row.MbrID, hash, string(canonBytes),
			meta.RecordUpdatedAt.UTC(), meta.ConsentEventTime.UTC()).Scan(&rawID)
		if errors.Is(err, pgx.ErrNoRows) {
			resp.RecordsDuplicate++
		} else if err != nil {
			return fmt.Errorf("insert raw member v2 row: %w", err)
		} else {
			resp.RecordsLanded++
		}
		if !seen[row.MbrID] {
			seen[row.MbrID] = true
			*affected = append(*affected, row.MbrID)
		}
	}
	return nil
}

func (s *Service) ingestClaims(ctx context.Context, tx pgx.Tx, tenantID, runID int64, body []byte, resp *runResponse, affected *[]string) error {
	var page claimsPage
	if err := json.Unmarshal(body, &page); err != nil {
		return httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "claims payload must be an object with data[]")
	}
	if page.Data == nil {
		return httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "claims payload must include data[]")
	}
	seen := map[string]bool{}
	for idx, raw := range page.Data {
		resp.RecordsReceived++
		var row claimRow
		if err := json.Unmarshal(raw, &row); err != nil {
			if err := insertRejection(ctx, tx, runID, tenantID, idx, "invalid_json", raw); err != nil {
				return err
			}
			resp.RecordsRejected++
			continue
		}
		if reason := validateClaimRow(&row); reason != "" {
			if err := insertRejection(ctx, tx, runID, tenantID, idx, reason, raw); err != nil {
				return err
			}
			resp.RecordsRejected++
			continue
		}
		// A claim for an unknown member is a poison record: dead-letter it.
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM raw_member_records WHERE tenant_id = $1 AND mbr_id = $2)`,
			tenantID, row.MbrID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			if err := insertRejection(ctx, tx, runID, tenantID, idx, "unknown_member", raw); err != nil {
				return err
			}
			resp.RecordsRejected++
			continue
		}

		var canonical any
		_ = json.Unmarshal(raw, &canonical)
		normBytes, _ := json.Marshal(canonical)
		keySrc := strings.Join([]string{row.MbrID, strings.ToUpper(row.Code), row.ServiceDate, deref(row.ReceivedDate), row.Note}, "|")
		sum := sha256.Sum256([]byte(keySrc))
		key := hex.EncodeToString(sum[:])
		svcDate, _ := time.Parse("2006-01-02", row.ServiceDate)
		var recvDate *time.Time
		if row.ReceivedDate != nil && strings.TrimSpace(*row.ReceivedDate) != "" {
			if t, err := time.Parse("2006-01-02", strings.TrimSpace(*row.ReceivedDate)); err == nil {
				recvDate = &t
			}
		}

		tag, err := tx.Exec(ctx, `INSERT INTO raw_claim_records
			(tenant_id, run_id, claim_key, mbr_id, code, service_date, received_date, note, payload)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb)
			ON CONFLICT (tenant_id, claim_key) DO NOTHING`,
			tenantID, runID, key, row.MbrID, strings.ToUpper(row.Code), svcDate, recvDate, row.Note, string(normBytes))
		if err != nil {
			return fmt.Errorf("insert raw claim row: %w", err)
		}
		if tag.RowsAffected() == 1 {
			resp.RecordsLanded++
		} else {
			resp.RecordsDuplicate++
		}
		if !seen[row.MbrID] {
			seen[row.MbrID] = true
			*affected = append(*affected, row.MbrID)
		}
	}
	return nil
}

func insertRejection(ctx context.Context, tx pgx.Tx, runID, tenantID int64, idx int, reason string, raw json.RawMessage) error {
	payload := string(raw)
	var valid bool
	if json.Valid(raw) {
		valid = true
	}
	_, err := tx.Exec(ctx, `INSERT INTO member_ingest_rejections (run_id, tenant_id, row_index, reason, raw_payload)
		VALUES ($1, $2, $3, $4, $5::jsonb) ON CONFLICT (run_id, row_index) DO NOTHING`,
		runID, tenantID, idx, reason, ptrIf(valid, payload))
	if err != nil {
		return fmt.Errorf("insert rejection: %w", err)
	}
	return nil
}

func ptrIf(ok bool, s string) *string {
	if !ok {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func nullableTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func validateMemberRow(r *memberRow) string {
	if strings.TrimSpace(r.MbrID) == "" {
		return "missing_mbr_id"
	}
	r.MbrID = NormalizeMemberID(r.MbrID)
	r.OutreachConsent = strings.ToLower(strings.TrimSpace(r.OutreachConsent))
	switch r.OutreachConsent {
	case "granted", "revoked", "unknown":
	default:
		return "invalid_outreach_consent"
	}
	if r.LastContactAt != nil && strings.TrimSpace(*r.LastContactAt) != "" {
		if _, err := time.Parse(time.RFC3339, strings.TrimSpace(*r.LastContactAt)); err != nil {
			return "invalid_last_contact_at"
		}
	}
	if r.DeceasedDate != nil && strings.TrimSpace(*r.DeceasedDate) != "" {
		if _, err := time.Parse("2006-01-02", strings.TrimSpace(*r.DeceasedDate)); err != nil {
			return "invalid_deceased_date"
		}
	}
	if r.RiskScore == nil {
		return "missing_risk_score"
	}
	if strings.TrimSpace(r.CareManager) == "" {
		return "missing_care_manager"
	}
	return ""
}

func validateClaimRow(r *claimRow) string {
	if strings.TrimSpace(r.MbrID) == "" {
		return "missing_mbr_id"
	}
	r.MbrID = NormalizeMemberID(r.MbrID)
	if strings.TrimSpace(r.Code) == "" {
		return "missing_code"
	}
	if _, err := time.Parse("2006-01-02", strings.TrimSpace(r.ServiceDate)); err != nil {
		return "invalid_service_date"
	}
	if r.ReceivedDate != nil && strings.TrimSpace(*r.ReceivedDate) != "" {
		if _, err := time.Parse("2006-01-02", strings.TrimSpace(*r.ReceivedDate)); err != nil {
			return "invalid_received_date"
		}
	}
	return ""
}

// ---------- merge recompute ----------

type existingGolden struct {
	ID                 int64
	State              goldenState
	Version            int
	UpdatedAt          time.Time
	SuppressionReasons []string
}

func (s *Service) recomputeMember(ctx context.Context, tx pgx.Tx, tenantID int64, mbrID string) (bool, error) {
	ctx, span := tracing.Start(ctx, "aco.Service.RecomputeMember")
	defer span.End()

	// Serialise concurrent recomputes for the same member.
	lockKey := fmt.Sprintf("%d:%s", tenantID, mbrID)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, lockKey); err != nil {
		return false, fmt.Errorf("advisory lock: %w", err)
	}

	rows, err := tx.Query(ctx, `SELECT id, source, event_time, consent_event_time, snapshot_date, payload
		FROM raw_member_records WHERE tenant_id = $1 AND mbr_id = $2 ORDER BY id`, tenantID, mbrID)
	if err != nil {
		return false, err
	}
	var rawRows []rawMember
	for rows.Next() {
		var rm rawMember
		var eventTime *time.Time
		var consentTime *time.Time
		var snap *time.Time
		var payload []byte
		if err := rows.Scan(&rm.ID, &rm.Source, &eventTime, &consentTime, &snap, &payload); err != nil {
			rows.Close()
			return false, err
		}
		if err := json.Unmarshal(payload, &rm.Row); err != nil {
			rows.Close()
			return false, fmt.Errorf("decode raw member row: %w", err)
		}
		if eventTime != nil {
			rm.EventTime = *eventTime
		}
		rm.ConsentEventTime = consentTime
		rm.SnapshotDate = snap
		rawRows = append(rawRows, rm)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(rawRows) == 0 {
		return false, nil
	}

	claimRows, err := tx.Query(ctx, `SELECT id, payload FROM raw_claim_records
		WHERE tenant_id = $1 AND mbr_id = $2 ORDER BY id`, tenantID, mbrID)
	if err != nil {
		return false, err
	}
	var claims []rawClaim
	for claimRows.Next() {
		var rc rawClaim
		var payload []byte
		if err := claimRows.Scan(&rc.ID, &payload); err != nil {
			claimRows.Close()
			return false, err
		}
		if err := json.Unmarshal(payload, &rc.Row); err != nil {
			claimRows.Close()
			return false, fmt.Errorf("decode raw claim row: %w", err)
		}
		rc.ServiceDate, _ = time.Parse("2006-01-02", strings.TrimSpace(rc.Row.ServiceDate))
		claims = append(claims, rc)
	}
	claimRows.Close()
	if err := claimRows.Err(); err != nil {
		return false, err
	}

	outcomeRows, err := tx.Query(ctx, `SELECT id, outcome, occurred_at FROM member_outcomes
		WHERE tenant_id = $1 AND mbr_id = $2 ORDER BY occurred_at, id`, tenantID, mbrID)
	if err != nil {
		return false, err
	}
	var outcomes []rawOutcome
	for outcomeRows.Next() {
		var o rawOutcome
		if err := outcomeRows.Scan(&o.ID, &o.Outcome, &o.OccurredAt); err != nil {
			outcomeRows.Close()
			return false, err
		}
		o.OccurredAt = o.OccurredAt.UTC()
		outcomes = append(outcomes, o)
	}
	outcomeRows.Close()
	if err := outcomeRows.Err(); err != nil {
		return false, err
	}

	state := mergeMember(rawRows, claims, outcomes, s.priorities, MeasureYear)

	old, found, err := loadGolden(ctx, tx, tenantID, mbrID)
	if err != nil {
		return false, err
	}
	changed := !found || !goldenEqual(old.State, state)
	var goldenID int64
	if !found {
		goldenID, err = insertGolden(ctx, tx, tenantID, mbrID, state)
		if err != nil {
			return false, err
		}
	} else {
		goldenID = old.ID
		if changed {
			if err := updateGolden(ctx, tx, goldenID, state); err != nil {
				return false, err
			}
		}
	}
	if changed {
		if err := replaceProvenance(ctx, tx, goldenID, state); err != nil {
			return false, err
		}
		var oldState *goldenState
		if found {
			oldState = &old.State
		}
		if err := writeAudit(ctx, tx, tenantID, mbrID, oldState, state); err != nil {
			return false, err
		}
	}
	return changed, nil
}

func jsonStrings(raw []byte) []string {
	var out []string
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	if out == nil {
		out = []string{}
	}
	return out
}

func loadGolden(ctx context.Context, q pgx.Tx, tenantID int64, mbrID string) (existingGolden, bool, error) {
	var g existingGolden
	var s goldenState
	var openRaw, snapRaw, reasonRaw []byte
	var snapshotStr *string
	err := q.QueryRow(ctx, `SELECT id, first_name, last_name, sex, birth_year, preferred_language, phone,
		care_manager, risk_score, open_gaps, snapshot_open_gaps, last_contact_at, last_contact_outcome,
		outreach_consent, deceased_date::text, suppressed, suppression_reasons, priority_score,
		worklist_eligible, snapshot_date::text, version, updated_at
		FROM golden_members WHERE tenant_id = $1 AND mbr_id = $2`, tenantID, mbrID).Scan(
		&g.ID, &s.FirstName, &s.LastName, &s.Sex, &s.BirthYear, &s.PreferredLanguage, &s.Phone,
		&s.CareManager, &s.RiskScore, &openRaw, &snapRaw, &s.LastContactAt, &s.LastContactOutcome,
		&s.OutreachConsent, &s.DeceasedDate, &s.Suppressed, &reasonRaw, &s.PriorityScore,
		&s.WorklistEligible, &snapshotStr, &g.Version, &g.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return g, false, nil
	}
	if err != nil {
		return g, false, err
	}
	if s.LastContactAt != nil {
		t := s.LastContactAt.UTC()
		s.LastContactAt = &t
	}
	s.OpenGaps = jsonStrings(openRaw)
	s.SnapshotOpenGaps = jsonStrings(snapRaw)
	s.SuppressionReasons = jsonStrings(reasonRaw)
	s.SnapshotDate = snapshotStr
	g.State = s
	return g, true, nil
}

func gapsJSON(g []string) string {
	if g == nil {
		g = []string{}
	}
	b, _ := json.Marshal(g)
	return string(b)
}

func insertGolden(ctx context.Context, tx pgx.Tx, tenantID int64, mbrID string, s goldenState) (int64, error) {
	var id int64
	var snap *time.Time
	if s.SnapshotDate != nil {
		if t, err := time.Parse("2006-01-02", *s.SnapshotDate); err == nil {
			snap = &t
		}
	}
	err := tx.QueryRow(ctx, `INSERT INTO golden_members
		(tenant_id, mbr_id, first_name, last_name, sex, birth_year, preferred_language, phone,
		 care_manager, risk_score, open_gaps, snapshot_open_gaps, last_contact_at, last_contact_outcome,
		 outreach_consent, deceased_date, suppressed, suppression_reasons, priority_score,
		 worklist_eligible, snapshot_date)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::jsonb,$12::jsonb,$13,$14,$15,$16::date,$17,$18::jsonb,$19,$20,$21)
		RETURNING id`,
		tenantID, mbrID, s.FirstName, s.LastName, s.Sex, s.BirthYear, s.PreferredLanguage, s.Phone,
		s.CareManager, s.RiskScore, gapsJSON(s.OpenGaps), gapsJSON(s.SnapshotOpenGaps),
		s.LastContactAt, s.LastContactOutcome, s.OutreachConsent, s.DeceasedDate, s.Suppressed,
		gapsJSON(s.SuppressionReasons), s.PriorityScore, s.WorklistEligible, snap).Scan(&id)
	return id, err
}

func updateGolden(ctx context.Context, tx pgx.Tx, id int64, s goldenState) error {
	var snap *time.Time
	if s.SnapshotDate != nil {
		if t, err := time.Parse("2006-01-02", *s.SnapshotDate); err == nil {
			snap = &t
		}
	}
	_, err := tx.Exec(ctx, `UPDATE golden_members SET
		first_name=$2, last_name=$3, sex=$4, birth_year=$5, preferred_language=$6, phone=$7,
		care_manager=$8, risk_score=$9, open_gaps=$10::jsonb, snapshot_open_gaps=$11::jsonb,
		last_contact_at=$12, last_contact_outcome=$13, outreach_consent=$14, deceased_date=$15::date,
		suppressed=$16, suppression_reasons=$17::jsonb, priority_score=$18, worklist_eligible=$19,
		snapshot_date=$20, version = version + 1, updated_at = now()
		WHERE id = $1`,
		id, s.FirstName, s.LastName, s.Sex, s.BirthYear, s.PreferredLanguage, s.Phone,
		s.CareManager, s.RiskScore, gapsJSON(s.OpenGaps), gapsJSON(s.SnapshotOpenGaps),
		s.LastContactAt, s.LastContactOutcome, s.OutreachConsent, s.DeceasedDate, s.Suppressed,
		gapsJSON(s.SuppressionReasons), s.PriorityScore, s.WorklistEligible, snap)
	return err
}

func replaceProvenance(ctx context.Context, tx pgx.Tx, goldenID int64, s goldenState) error {
	if _, err := tx.Exec(ctx, `DELETE FROM member_field_provenance WHERE member_id = $1`, goldenID); err != nil {
		return err
	}
	fields := make([]string, 0, len(s.Provenance))
	for f := range s.Provenance {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	for _, f := range fields {
		p := s.Provenance[f]
		val, _ := json.Marshal(p.Value)
		if _, err := tx.Exec(ctx, `INSERT INTO member_field_provenance
			(member_id, field, source, value, event_time, reason) VALUES ($1,$2,$3,$4::jsonb,$5,$6)`,
			goldenID, f, p.Source, string(val), p.EventTime, p.Reason); err != nil {
			return err
		}
	}
	return nil
}

var auditFields = []string{
	"first_name", "last_name", "sex", "birth_year", "preferred_language", "phone",
	"care_manager", "risk_score", "open_gaps", "last_contact_at", "last_contact_outcome",
	"outreach_consent", "deceased_date", "suppressed", "suppression_reasons",
	"priority_score", "worklist_eligible",
}

func stateFieldValue(s *goldenState, field string) any {
	if s == nil {
		return nil
	}
	switch field {
	case "first_name":
		return s.FirstName
	case "last_name":
		return s.LastName
	case "sex":
		return s.Sex
	case "birth_year":
		return s.BirthYear
	case "preferred_language":
		return s.PreferredLanguage
	case "phone":
		return s.Phone
	case "care_manager":
		return s.CareManager
	case "risk_score":
		return s.RiskScore
	case "open_gaps":
		return s.OpenGaps
	case "last_contact_at":
		if s.LastContactAt == nil {
			return nil
		}
		return s.LastContactAt.UTC().Format(time.RFC3339)
	case "last_contact_outcome":
		return s.LastContactOutcome
	case "outreach_consent":
		return s.OutreachConsent
	case "deceased_date":
		return s.DeceasedDate
	case "suppressed":
		return s.Suppressed
	case "suppression_reasons":
		return s.SuppressionReasons
	case "priority_score":
		return s.PriorityScore
	case "worklist_eligible":
		return s.WorklistEligible
	}
	return nil
}

func writeAudit(ctx context.Context, tx pgx.Tx, tenantID int64, mbrID string, old *goldenState, next goldenState) error {
	for _, field := range auditFields {
		oldVal := stateFieldValue(old, field)
		newVal := stateFieldValue(&next, field)
		ob, _ := json.Marshal(oldVal)
		nb, _ := json.Marshal(newVal)
		if old != nil && string(ob) == string(nb) {
			continue
		}
		if old == nil {
			// On first materialisation only record populated fields to keep the
			// audit trail focused on decisions, not empty defaults.
			if isEmptyJSON(nb) {
				continue
			}
		}
		source := SourceMembers
		reason := "initial_load"
		var eventTime *time.Time
		derived := field == "open_gaps" || field == "worklist_eligible" || field == "priority_score" || field == "suppressed" || field == "suppression_reasons"
		if derived {
			source = "derived"
			reason = "derived_after_merge"
			if field == "open_gaps" {
				reason = "snapshot_minus_qualifying_claims"
			}
		} else if p, ok := next.Provenance[field]; ok {
			source = p.Source
			if p.EventTime != nil {
				eventTime = p.EventTime
			}
			if old != nil {
				reason = p.Reason
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO member_merge_audit
			(tenant_id, mbr_id, field, old_value, new_value, source, event_time, reason)
			VALUES ($1,$2,$3,$4::jsonb,$5::jsonb,$6,$7,$8)`,
			tenantID, mbrID, field, nullableJSON(ob), string(nb), source, eventTime, reason); err != nil {
			return err
		}
	}
	return nil
}

func isEmptyJSON(b []byte) bool {
	s := string(b)
	return s == "null" || s == `""` || s == "[]" || s == "{}" || s == "false" || s == "0"
}

func nullableJSON(b []byte) *string {
	if string(b) == "null" {
		return nil
	}
	s := string(b)
	return &s
}

func goldenEqual(a, b goldenState) bool {
	ab, _ := json.Marshal([]any{
		a.FirstName, a.LastName, a.Sex, a.BirthYear, a.PreferredLanguage, a.Phone, a.CareManager,
		a.RiskScore, a.OpenGaps, a.SnapshotOpenGaps, a.LastContactAt, a.LastContactOutcome,
		a.OutreachConsent, a.DeceasedDate, a.Suppressed, a.SuppressionReasons, a.PriorityScore,
		a.WorklistEligible, a.SnapshotDate,
	})
	bb, _ := json.Marshal([]any{
		b.FirstName, b.LastName, b.Sex, b.BirthYear, b.PreferredLanguage, b.Phone, b.CareManager,
		b.RiskScore, b.OpenGaps, b.SnapshotOpenGaps, b.LastContactAt, b.LastContactOutcome,
		b.OutreachConsent, b.DeceasedDate, b.Suppressed, b.SuppressionReasons, b.PriorityScore,
		b.WorklistEligible, b.SnapshotDate,
	})
	return string(ab) == string(bb)
}

// ---------- read API ----------

type ListFilter struct {
	Tenant      string
	CareManager string
	Gap         string
	Consent     string
	Q           string
	Suppressed  *bool
	Eligible    *bool
	After       int64
	Limit       int
}

func scanSummary(row pgx.Row) (memberSummary, error) {
	var m memberSummary
	var openRaw, reasonRaw []byte
	err := row.Scan(&m.after, &m.ID, &m.MbrID, &m.FirstName, &m.LastName, &m.CareManager,
		&m.RiskScore, &openRaw, &m.OutreachConsent, &m.DeceasedDate, &m.Suppressed, &reasonRaw,
		&m.Contactable, &m.WorklistEligible, &m.PriorityScore, &m.LastContactAt,
		&m.LastContactOutcome, &m.Version, &m.UpdatedAt)
	if err != nil {
		return m, err
	}
	m.OpenGaps = jsonStrings(openRaw)
	m.SuppressionReasons = jsonStrings(reasonRaw)
	return m, nil
}

const summaryColumns = `id, public_id::text, mbr_id, first_name, last_name, care_manager,
	risk_score, open_gaps, outreach_consent, deceased_date::text, suppressed, suppression_reasons,
	NOT suppressed AS contactable, worklist_eligible, priority_score, last_contact_at,
	last_contact_outcome, version, updated_at`

func (s *Service) GetMember(ctx context.Context, tenantSlug, mbrID string) (memberResponse, error) {
	ctx, span := tracing.Start(ctx, "aco.Service.GetMember")
	defer span.End()

	mbrID = NormalizeMemberID(mbrID)
	t, err := s.resolveTenant(ctx, s.db, tenantSlug)
	if err != nil {
		return memberResponse{}, err
	}
	var r memberResponse
	var openRaw, snapRaw, reasonRaw []byte
	var snapshotStr *string
	err = s.db.QueryRow(ctx, `SELECT public_id::text, mbr_id, first_name, last_name, sex, birth_year,
		preferred_language, phone, care_manager, risk_score, open_gaps, snapshot_open_gaps,
		last_contact_at, last_contact_outcome, outreach_consent, deceased_date::text, suppressed,
		suppression_reasons, priority_score, worklist_eligible, snapshot_date::text, version, updated_at
		FROM golden_members WHERE tenant_id = $1 AND mbr_id = $2`, t.ID, mbrID).Scan(
		&r.ID, &r.MbrID, &r.FirstName, &r.LastName, &r.Sex, &r.BirthYear, &r.PreferredLanguage,
		&r.Phone, &r.CareManager, &r.RiskScore, &openRaw, &snapRaw, &r.LastContactAt,
		&r.LastContactOutcome, &r.OutreachConsent, &r.DeceasedDate, &r.Suppressed, &reasonRaw,
		&r.PriorityScore, &r.WorklistEligible, &snapshotStr, &r.Version, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return memberResponse{}, ErrMemberNotFound
	}
	if err != nil {
		return memberResponse{}, fmt.Errorf("load golden member: %w", err)
	}
	r.OpenGaps = jsonStrings(openRaw)
	r.SnapshotOpenGaps = jsonStrings(snapRaw)
	r.SuppressionReasons = jsonStrings(reasonRaw)
	r.Contactable = !r.Suppressed
	r.SnapshotDate = snapshotStr

	// Provenance.
	prows, err := s.db.Query(ctx, `SELECT field, source, value, event_time, reason
		FROM member_field_provenance WHERE member_id = (SELECT id FROM golden_members WHERE tenant_id=$1 AND mbr_id=$2)
		ORDER BY field`, t.ID, mbrID)
	if err != nil {
		return memberResponse{}, fmt.Errorf("load provenance: %w", err)
	}
	for prows.Next() {
		var p provenanceResponse
		var val []byte
		if err := prows.Scan(&p.Field, &p.Source, &val, &p.EventTime, &p.Reason); err != nil {
			prows.Close()
			return memberResponse{}, err
		}
		var v any
		_ = json.Unmarshal(val, &v)
		p.Value = v
		r.Provenance = append(r.Provenance, p)
	}
	prows.Close()
	if err := prows.Err(); err != nil {
		return memberResponse{}, err
	}

	// Claims (including claims that did not close a gap, for auditability).
	crows, err := s.db.Query(ctx, `SELECT code, service_date::text, received_date::text, note
		FROM raw_claim_records WHERE tenant_id=$1 AND mbr_id=$2 ORDER BY service_date, id`, t.ID, mbrID)
	if err != nil {
		return memberResponse{}, fmt.Errorf("load claims: %w", err)
	}
	snapGaps := map[string]bool{}
	for _, g := range r.SnapshotOpenGaps {
		snapGaps[g] = true
	}
	for crows.Next() {
		var c claimResponse
		if err := crows.Scan(&c.Code, &c.ServiceDate, &c.ReceivedDate, &c.Note); err != nil {
			crows.Close()
			return memberResponse{}, err
		}
		d, _ := time.Parse("2006-01-02", c.ServiceDate)
		c.ClosesGap = snapGaps[c.Code] && d.Year() == MeasureYear
		r.Claims = append(r.Claims, c)
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return memberResponse{}, err
	}

	orows, err := s.db.Query(ctx, `SELECT id, mbr_id, outcome, occurred_at, note FROM member_outcomes
		WHERE tenant_id=$1 AND mbr_id=$2 ORDER BY occurred_at, id`, t.ID, mbrID)
	if err != nil {
		return memberResponse{}, fmt.Errorf("load outcomes: %w", err)
	}
	for orows.Next() {
		var o outcomeResponse
		if err := orows.Scan(&o.ID, &o.MbrID, &o.Outcome, &o.OccurredAt, &o.Note); err != nil {
			orows.Close()
			return memberResponse{}, err
		}
		o.OccurredAt = o.OccurredAt.UTC()
		r.Outcomes = append(r.Outcomes, o)
	}
	orows.Close()
	if err := orows.Err(); err != nil {
		return memberResponse{}, err
	}

	arows, err := s.db.Query(ctx, `SELECT field, old_value, new_value, source, event_time, reason, created_at
		FROM member_merge_audit WHERE tenant_id=$1 AND mbr_id=$2 ORDER BY id DESC LIMIT 50`, t.ID, mbrID)
	if err != nil {
		return memberResponse{}, fmt.Errorf("load audit: %w", err)
	}
	for arows.Next() {
		var a auditResponse
		var oldRaw, newRaw []byte
		if err := arows.Scan(&a.Field, &oldRaw, &newRaw, &a.Source, &a.EventTime, &a.Reason, &a.CreatedAt); err != nil {
			arows.Close()
			return memberResponse{}, err
		}
		if len(oldRaw) > 0 {
			_ = json.Unmarshal(oldRaw, &a.OldValue)
		}
		if len(newRaw) > 0 {
			_ = json.Unmarshal(newRaw, &a.NewValue)
		}
		r.Audit = append(r.Audit, a)
	}
	arows.Close()
	if err := arows.Err(); err != nil {
		return memberResponse{}, err
	}
	return r, nil
}

// LogOutcome persists a local outreach outcome (the source export does not
// implement POST /v1/outcomes). Outcomes are contact events: the newest one
// can replace last_contact_at/outcome during the merge and lowers staleness in
// the priority score. Suppressed members (revoked consent or deceased) are
// rejected so we never record outreach to someone we must not contact.
func (s *Service) LogOutcome(ctx context.Context, in logOutcomeInput) (outcomeResponse, bool, error) {
	start := time.Now()
	_ = start
	ctx, span := tracing.Start(ctx, "aco.Service.LogOutcome")
	defer span.End()

	mbrID := NormalizeMemberID(in.MbrID)
	if mbrID == "" {
		return outcomeResponse{}, false, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "mbr_id is required")
	}
	outcome := strings.ToLower(strings.TrimSpace(in.Outcome))
	if outcome == "" {
		return outcomeResponse{}, false, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "outcome is required")
	}
	if len(outcome) > 64 {
		return outcomeResponse{}, false, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "outcome must be at most 64 characters")
	}
	note := strings.TrimSpace(in.Note)
	if len(note) > 500 {
		return outcomeResponse{}, false, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "note must be at most 500 characters")
	}
	occurred := time.Now().UTC().Truncate(time.Microsecond)
	if in.OccurredAt != nil {
		occurred = in.OccurredAt.UTC().Truncate(time.Microsecond)
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return outcomeResponse{}, false, fmt.Errorf("begin outcome tx: %w", err)
	}
	defer tx.Rollback(ctx)

	t, err := s.resolveTenant(ctx, tx, in.TenantSlug)
	if err != nil {
		return outcomeResponse{}, false, err
	}
	lockKey := fmt.Sprintf("%d:%s", t.ID, mbrID)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, lockKey); err != nil {
		return outcomeResponse{}, false, fmt.Errorf("advisory lock: %w", err)
	}

	var suppressed bool
	var consent string
	err = tx.QueryRow(ctx, `SELECT suppressed, outreach_consent FROM golden_members
		WHERE tenant_id=$1 AND mbr_id=$2`, t.ID, mbrID).Scan(&suppressed, &consent)
	if errors.Is(err, pgx.ErrNoRows) {
		return outcomeResponse{}, false, ErrMemberNotFound
	}
	if err != nil {
		return outcomeResponse{}, false, err
	}
	if suppressed {
		return outcomeResponse{}, false, ErrMemberSuppressed
	}

	scope := "outcome:" + t.Slug
	if in.IdempotencyKey != "" {
		saved, isNew, err := s.idem.Claim(ctx, tx, scope, in.IdempotencyKey, map[string]any{
			"tenant": t.Slug, "mbr_id": mbrID, "outcome": outcome,
			"occurred_at": occurred.Format(time.RFC3339Nano), "note": note,
		})
		if err != nil {
			if errors.Is(err, idempotency.ErrConflict) {
				return outcomeResponse{}, false, httpx.NewError(http.StatusConflict, "IDEMPOTENCY_CONFLICT", "idempotency key reused with a different payload")
			}
			return outcomeResponse{}, false, fmt.Errorf("claim outcome idempotency key: %w", err)
		}
		if !isNew {
			var savedResp outcomeResponse
			if err := json.Unmarshal(saved, &savedResp); err != nil {
				return outcomeResponse{}, false, err
			}
			savedResp.Duplicate = true
			return savedResp, true, nil
		}
	}

	resp := outcomeResponse{MbrID: mbrID, Outcome: outcome, OccurredAt: occurred, Note: note}
	err = tx.QueryRow(ctx, `INSERT INTO member_outcomes (tenant_id, mbr_id, outcome, occurred_at, note)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (tenant_id, mbr_id, occurred_at, outcome) DO NOTHING
		RETURNING id`, t.ID, mbrID, outcome, occurred, note).Scan(&resp.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		resp.Duplicate = true
		_ = tx.QueryRow(ctx, `SELECT id FROM member_outcomes
			WHERE tenant_id=$1 AND mbr_id=$2 AND outcome=$3 AND occurred_at=$4`,
			t.ID, mbrID, outcome, occurred).Scan(&resp.ID)
	} else if err != nil {
		return outcomeResponse{}, false, fmt.Errorf("insert outcome: %w", err)
	} else {
		if _, err := s.recomputeMember(ctx, tx, t.ID, mbrID); err != nil {
			return outcomeResponse{}, false, err
		}
	}

	// Load the refreshed golden summary inside the transaction.
	var summary memberSummary
	row := tx.QueryRow(ctx, `SELECT `+summaryColumns+` FROM golden_members WHERE tenant_id=$1 AND mbr_id=$2`, t.ID, mbrID)
	summary, err = scanSummary(row)
	if err != nil {
		return outcomeResponse{}, false, err
	}
	resp.Member = &summary

	if in.IdempotencyKey != "" && !resp.Duplicate {
		if err := s.idem.Save(ctx, tx, scope, in.IdempotencyKey, resp); err != nil {
			return outcomeResponse{}, false, fmt.Errorf("save outcome idempotent response: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return outcomeResponse{}, false, fmt.Errorf("commit outcome tx: %w", err)
	}
	if resp.Duplicate {
		return resp, false, nil
	}
	logger.InfoCtx(ctx, "outreach outcome logged", zap.String("tenant", t.Slug))
	return resp, false, nil
}

func (s *Service) ListMembers(ctx context.Context, f ListFilter) (listResponse, error) {
	ctx, span := tracing.Start(ctx, "aco.Service.ListMembers")
	defer span.End()

	t, err := s.resolveTenant(ctx, s.db, f.Tenant)
	if err != nil {
		return listResponse{}, err
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	if f.Limit > 200 {
		return listResponse{}, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "limit must be between 1 and 200")
	}
	if f.After < 0 {
		return listResponse{}, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "after must be a non-negative integer")
	}

	args := []any{t.ID}
	add := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	where := []string{"tenant_id = $1"}
	if f.CareManager != "" {
		where = append(where, "care_manager = "+add(f.CareManager))
	}
	if f.Gap != "" {
		where = append(where, "open_gaps @> "+add("[\""+strings.ToUpper(f.Gap)+"\"]")+"::jsonb")
	}
	if f.Consent != "" {
		where = append(where, "outreach_consent = "+add(strings.ToLower(f.Consent)))
	}
	if f.Q != "" {
		ph := add("%" + f.Q + "%")
		where = append(where, "(first_name ILIKE "+ph+" OR last_name ILIKE "+ph+")")
	}
	if f.Suppressed != nil {
		where = append(where, "suppressed = "+add(*f.Suppressed))
	}
	if f.Eligible != nil {
		where = append(where, "worklist_eligible = "+add(*f.Eligible))
	}
	if f.After > 0 {
		where = append(where, "id > "+add(f.After))
	}
	limitPH := add(f.Limit + 1)
	q := `SELECT ` + summaryColumns + ` FROM golden_members WHERE ` + strings.Join(where, " AND ") + ` ORDER BY id LIMIT ` + limitPH
	rows, err := s.db.Query(ctx, q, args...)
	if err != nil {
		return listResponse{}, fmt.Errorf("list members: %w", err)
	}
	defer rows.Close()
	resp := listResponse{Items: []memberSummary{}}
	for rows.Next() {
		m, err := scanSummary(rows)
		if err != nil {
			return listResponse{}, err
		}
		resp.Items = append(resp.Items, m)
	}
	if err := rows.Err(); err != nil {
		return listResponse{}, err
	}
	if len(resp.Items) > f.Limit {
		resp.Items = resp.Items[:f.Limit]
		next := resp.Items[f.Limit-1].after
		resp.NextAfter = &next
	}
	return resp, nil
}

func (s *Service) Worklist(ctx context.Context, tenantSlug, careManager string, limit int) (worklistResponse, error) {
	ctx, span := tracing.Start(ctx, "aco.Service.Worklist")
	defer span.End()

	t, err := s.resolveTenant(ctx, s.db, tenantSlug)
	if err != nil {
		return worklistResponse{}, err
	}
	careManager = strings.TrimSpace(careManager)
	if careManager == "" {
		return worklistResponse{}, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "care_manager is required")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		return worklistResponse{}, httpx.NewError(http.StatusBadRequest, "BAD_REQUEST", "limit must be between 1 and 200")
	}
	rows, err := s.db.Query(ctx, `SELECT mbr_id, public_id::text, first_name, last_name, care_manager,
		risk_score, open_gaps, outreach_consent, priority_score, last_contact_at
		FROM golden_members
		WHERE tenant_id = $1 AND care_manager = $2 AND worklist_eligible = true
		ORDER BY priority_score DESC, risk_score DESC, mbr_id ASC LIMIT $3`, t.ID, careManager, limit)
	if err != nil {
		return worklistResponse{}, fmt.Errorf("load worklist: %w", err)
	}
	defer rows.Close()
	resp := worklistResponse{Tenant: t.Slug, CareManager: careManager, Items: []worklistItem{}}
	for rows.Next() {
		var it worklistItem
		var openRaw []byte
		if err := rows.Scan(&it.MbrID, &it.ID, &it.FirstName, &it.LastName, &it.CareManager,
			&it.RiskScore, &openRaw, &it.OutreachConsent, &it.PriorityScore, &it.LastContactAt); err != nil {
			return worklistResponse{}, err
		}
		it.OpenGaps = jsonStrings(openRaw)
		it.Rank = len(resp.Items) + 1
		it.Reason = fmt.Sprintf("priority=%.2f (risk %.2f + %d open gap(s)%s); consent=%s",
			it.PriorityScore, it.RiskScore, len(it.OpenGaps), staleSuffix(it.LastContactAt), it.OutreachConsent)
		resp.Items = append(resp.Items, it)
	}
	if err := rows.Err(); err != nil {
		return worklistResponse{}, err
	}
	resp.Count = len(resp.Items)
	return resp, nil
}

func staleSuffix(last *time.Time) string {
	if last == nil {
		return ", never contacted"
	}
	return ""
}

func (s *Service) CareManagers(ctx context.Context, tenantSlug string) ([]careManagerSummary, error) {
	t, err := s.resolveTenant(ctx, s.db, tenantSlug)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT care_manager, count(*)::int,
		count(*) FILTER (WHERE worklist_eligible)::int,
		count(*) FILTER (WHERE suppressed)::int
		FROM golden_members WHERE tenant_id = $1 GROUP BY care_manager ORDER BY care_manager`, t.ID)
	if err != nil {
		return nil, fmt.Errorf("list care managers: %w", err)
	}
	defer rows.Close()
	out := []careManagerSummary{}
	for rows.Next() {
		var c careManagerSummary
		if err := rows.Scan(&c.CareManager, &c.Members, &c.WorklistEligible, &c.Suppressed); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Service) GetRun(ctx context.Context, tenantSlug, publicID string) (runResponse, error) {
	t, err := s.resolveTenant(ctx, s.db, tenantSlug)
	if err != nil {
		return runResponse{}, err
	}
	var r runResponse
	err = s.db.QueryRow(ctx, `SELECT public_id::text, dataset, source, schema_version, status, records_received,
		records_landed, records_duplicate, records_rejected, golden_changed,
		COALESCE(last_error, ''), created_at, completed_at
		FROM member_import_runs WHERE tenant_id = $1 AND public_id::text = $2`, t.ID, publicID).Scan(
		&r.ID, &r.Dataset, &r.Source, &r.SchemaVersion, &r.Status, &r.RecordsReceived, &r.RecordsLanded,
		&r.RecordsDuplicate, &r.RecordsRejected, &r.GoldenChanged, &r.LastError,
		&r.CreatedAt, &r.CompletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return runResponse{}, httpx.NewError(http.StatusNotFound, "RUN_NOT_FOUND", "import run not found")
	}
	if err != nil {
		return runResponse{}, err
	}
	r.Tenant = t.Slug
	return r, nil
}

func (s *Service) AdminStatus(ctx context.Context, tenantSlug string) (adminStatusResponse, error) {
	t, err := s.resolveTenant(ctx, s.db, tenantSlug)
	if err != nil {
		return adminStatusResponse{}, err
	}
	var out adminStatusResponse
	out.Tenant = t.Slug
	err = s.db.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM golden_members WHERE tenant_id=$1)::int,
		(SELECT count(*) FROM golden_members WHERE tenant_id=$1 AND worklist_eligible)::int,
		(SELECT count(*) FROM golden_members WHERE tenant_id=$1 AND suppressed)::int,
		(SELECT count(*) FROM raw_member_records WHERE tenant_id=$1)::int,
		(SELECT count(*) FROM raw_claim_records WHERE tenant_id=$1)::int,
		(SELECT count(*) FROM member_merge_audit WHERE tenant_id=$1)::int,
		(SELECT count(*) FROM member_ingest_rejections WHERE tenant_id=$1)::int,
		(SELECT count(*) FROM member_import_runs WHERE tenant_id=$1)::int`, t.ID).Scan(
		&out.Counts.GoldenMembers, &out.Counts.WorklistEligible, &out.Counts.Suppressed,
		&out.Counts.RawMemberRecords, &out.Counts.RawClaimRecords, &out.Counts.MergeAuditRecords,
		&out.Counts.RejectedRecords, &out.Counts.ImportRuns)
	if err != nil {
		return out, fmt.Errorf("load admin counts: %w", err)
	}
	rows, err := s.db.Query(ctx, `SELECT public_id::text, dataset, source, schema_version, status, records_received,
		records_landed, records_duplicate, records_rejected, golden_changed,
		COALESCE(last_error, ''), created_at, completed_at
		FROM member_import_runs WHERE tenant_id = $1 ORDER BY id DESC LIMIT 50`, t.ID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	out.Runs = []runResponse{}
	for rows.Next() {
		var r runResponse
		r.Tenant = t.Slug
		if err := rows.Scan(&r.ID, &r.Dataset, &r.Source, &r.SchemaVersion, &r.Status, &r.RecordsReceived,
			&r.RecordsLanded, &r.RecordsDuplicate, &r.RecordsRejected, &r.GoldenChanged,
			&r.LastError, &r.CreatedAt, &r.CompletedAt); err != nil {
			return out, err
		}
		out.Runs = append(out.Runs, r)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	out.CareManagers, err = s.CareManagers(ctx, t.Slug)
	if err != nil {
		return out, err
	}
	out.Reconciliation, err = s.reconciliation(ctx, t.ID)
	if err != nil {
		return out, err
	}
	rejRows, err := s.db.Query(ctx, `SELECT r.id, run.public_id::text, r.row_index, r.reason, r.created_at
		FROM member_ingest_rejections r
		JOIN member_import_runs run ON run.id = r.run_id
		WHERE r.tenant_id = $1 ORDER BY r.id DESC LIMIT 50`, t.ID)
	if err != nil {
		return out, fmt.Errorf("load rejections: %w", err)
	}
	defer rejRows.Close()
	out.Rejections = []rejectionResponse{}
	for rejRows.Next() {
		var r rejectionResponse
		if err := rejRows.Scan(&r.ID, &r.RunID, &r.RowIndex, &r.Reason, &r.CreatedAt); err != nil {
			return out, err
		}
		out.Rejections = append(out.Rejections, r)
	}
	return out, rejRows.Err()
}

// reconciliation counts v1 vs v2 coverage after reprocessing so operators can
// see overlap, v2-only arrivals and that no golden record was split by key.
func (s *Service) reconciliation(ctx context.Context, tenantID int64) (reconciliationResponse, error) {
	var r reconciliationResponse
	err := s.db.QueryRow(ctx, `SELECT
		(SELECT count(DISTINCT mbr_id) FROM raw_member_records WHERE tenant_id=$1 AND schema_version='v1')::int,
		(SELECT count(DISTINCT mbr_id) FROM raw_member_records WHERE tenant_id=$1 AND schema_version='v2')::int,
		(SELECT count(*) FROM (
			SELECT DISTINCT mbr_id FROM raw_member_records WHERE tenant_id=$1 AND schema_version='v1'
			INTERSECT
			SELECT DISTINCT mbr_id FROM raw_member_records WHERE tenant_id=$1 AND schema_version='v2') x)::int,
		(SELECT count(*) FROM raw_member_records WHERE tenant_id=$1 AND schema_version='v1')::int,
		(SELECT count(*) FROM raw_member_records WHERE tenant_id=$1 AND schema_version='v2')::int,
		(SELECT count(*) FROM golden_members WHERE tenant_id=$1)::int,
		(SELECT count(DISTINCT care_manager) FROM golden_members WHERE tenant_id=$1)::int`, tenantID).Scan(
		&r.V1Members, &r.V2Members, &r.OverlapMembers, &r.V1RawRows, &r.V2RawRows,
		&r.GoldenMembers, &r.CareManagers)
	if err != nil {
		return r, fmt.Errorf("load reconciliation: %w", err)
	}
	r.V2OnlyMembers = r.V2Members - r.OverlapMembers
	r.V1OnlyMembers = r.V1Members - r.OverlapMembers
	return r, nil
}

// Ping verifies database connectivity for the readiness probe.
func (s *Service) Ping(ctx context.Context) error {
	return s.db.Ping(ctx)
}
