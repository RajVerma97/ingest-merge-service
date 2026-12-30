package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/config"
	"github.com/RajVerma97/golang-boilerplate/internal/db"
	"github.com/RajVerma97/golang-boilerplate/internal/fakesource"
	"github.com/RajVerma97/golang-boilerplate/internal/idempotency"
	"github.com/RajVerma97/golang-boilerplate/internal/merge"
	"github.com/jackc/pgx/v5/pgxpool"
)

// These tests need a real Postgres database because the guarantees under test
// (transactions, JSONB comparison, ON CONFLICT) are Postgres behaviour.
// Set TEST_DATABASE_URL to run them; without it they are skipped.
func newTestService(t *testing.T, maxRetries int) (*Service, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping Postgres integration test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test db: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE merge_conflicts, field_provenance, golden_records,
		ingest_rejections, raw_records, ingest_runs, idempotency_keys RESTART IDENTITY CASCADE`); err != nil {
		t.Fatalf("truncate test db: %v", err)
	}

	cfg := config.IngestConfig{
		HTTPTimeout:    2 * time.Second,
		MaxRetries:     maxRetries,
		RetryBackoff:   time.Millisecond,
		MaxPages:       50,
		PageLimit:      0,
		SourcePriority: map[string]int{"alpha": 10, "beta": 20},
	}
	merger := merge.NewMerger(cfg.SourcePriority)
	return NewService(pool, merger, cfg), pool
}

func countRows(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

type goldenView struct {
	Version    int               `json:"version"`
	Fields     map[string]string `json:"fields"`
	Provenance map[string]string `json:"provenance"`
	Conflicts  map[string]string `json:"conflicts"` // field -> winning_source|reason
}

func loadGolden(t *testing.T, pool *pgxpool.Pool, recordKey string) goldenView {
	t.Helper()
	ctx := context.Background()
	g := goldenView{Provenance: map[string]string{}, Conflicts: map[string]string{}}

	var goldenID int64
	var fieldsRaw []byte
	err := pool.QueryRow(ctx, `SELECT id, version, fields FROM golden_records WHERE record_key = $1`, recordKey).
		Scan(&goldenID, &g.Version, &fieldsRaw)
	if err != nil {
		t.Fatalf("load golden %s: %v", recordKey, err)
	}
	if err := json.Unmarshal(fieldsRaw, &g.Fields); err != nil {
		t.Fatalf("decode fields: %v", err)
	}

	rows, err := pool.Query(ctx, `SELECT field, source FROM field_provenance WHERE golden_record_id = $1`, goldenID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var field, source string
		if err := rows.Scan(&field, &source); err != nil {
			t.Fatal(err)
		}
		g.Provenance[field] = source
	}
	rows.Close()

	crows, err := pool.Query(ctx, `SELECT field, COALESCE(winning_source, ''), COALESCE(reason, '') FROM merge_conflicts WHERE golden_record_id = $1`, goldenID)
	if err != nil {
		t.Fatal(err)
	}
	for crows.Next() {
		var field, winner, reason string
		if err := crows.Scan(&field, &winner, &reason); err != nil {
			t.Fatal(err)
		}
		g.Conflicts[field] = winner + "|" + reason
	}
	crows.Close()
	return g
}

func TestIngestIdempotentReplayAndMerge(t *testing.T) {
	ctx := context.Background()
	svc, pool := newTestService(t, 2)

	srv := httptest.NewServer(fakesource.NewHandler(fakesource.Options{PageSize: 3}))
	defer srv.Close()

	alphaInput := createRunInput{Source: "alpha", SchemaVersion: "v1", Mode: ModeHTTP, Location: srv.URL + "/export/alpha/v1"}
	betaInput := createRunInput{Source: "beta", SchemaVersion: "v1", Mode: ModeHTTP, Location: srv.URL + "/export/beta/v1"}

	// 1. First alpha run completes: 2 paginated pages, overlap duplicate
	// ignored, 5 distinct records landed, 1 invalid row rejected.
	run1, created, err := svc.CreateRun(ctx, "key-alpha", alphaInput)
	if err != nil {
		t.Fatalf("create alpha run: %v", err)
	}
	if !created {
		t.Fatal("first run should be created")
	}
	if run1.Status != StatusCompleted || run1.PagesFetched != 2 || run1.RecordsLanded != 5 || run1.RecordsRejected != 1 {
		t.Fatalf("alpha run = %+v", run1)
	}
	if n := countRows(t, pool, "raw_records"); n != 5 {
		t.Fatalf("raw rows after alpha = %d, want 5", n)
	}

	// 2. Replay with the same Idempotency-Key returns the same run and does
	// not execute again.
	replay, createdAgain, err := svc.CreateRun(ctx, "key-alpha", alphaInput)
	if err != nil {
		t.Fatalf("replay alpha run: %v", err)
	}
	if createdAgain || replay.ID != run1.ID || replay.PagesFetched != 2 || replay.RecordsLanded != 5 {
		t.Fatalf("replay = created:%v %+v, want same run %s", createdAgain, replay, run1.ID)
	}
	if n := countRows(t, pool, "raw_records"); n != 5 {
		t.Fatalf("raw rows after replay = %d, want 5", n)
	}

	// 3. Same key with a different payload is rejected.
	if _, _, err := svc.CreateRun(ctx, "key-alpha", betaInput); !errors.Is(err, idempotency.ErrConflict) {
		t.Fatalf("same key different payload err = %v, want ErrConflict", err)
	}

	// 4. Beta run merges on top: higher priority wins conflicts, missing
	// fields are filled from alpha.
	run2, _, err := svc.CreateRun(ctx, "key-beta", betaInput)
	if err != nil {
		t.Fatalf("create beta run: %v", err)
	}
	if run2.Status != StatusCompleted || run2.RecordsLanded != 4 || run2.RecordsRejected != 1 {
		t.Fatalf("beta run = %+v", run2)
	}
	if n := countRows(t, pool, "golden_records"); n != 6 {
		t.Fatalf("golden records = %d, want 6", n)
	}

	r1 := loadGolden(t, pool, "R-001")
	if r1.Fields["region"] != "south" || r1.Fields["tier"] != "gold" || r1.Fields["contact_email"] != "avery.stone@example.test" {
		t.Fatalf("R-001 fields = %v", r1.Fields)
	}
	if r1.Provenance["region"] != "beta" || r1.Provenance["contact_email"] != "alpha" {
		t.Fatalf("R-001 provenance = %v", r1.Provenance)
	}
	if r1.Conflicts["region"] != "beta|source_priority" {
		t.Fatalf("R-001 conflicts = %v", r1.Conflicts)
	}

	r2 := loadGolden(t, pool, "R-002")
	if r2.Fields["contact_email"] != "blake.rivera@example.test" {
		t.Fatalf("R-002 contact_email = %q, want beta fill", r2.Fields["contact_email"])
	}
	if len(r2.Conflicts) != 0 {
		t.Fatalf("R-002 unexpected conflicts: %v", r2.Conflicts)
	}

	r3 := loadGolden(t, pool, "R-003")
	if r3.Fields["tier"] != "bronze" {
		t.Fatalf("R-003 tier = %q, want bronze from higher-priority beta despite older timestamp", r3.Fields["tier"])
	}
	if r3.Conflicts["tier"] != "beta|source_priority" {
		t.Fatalf("R-003 conflicts = %v", r3.Conflicts)
	}

	// 5. Re-ingesting alpha with a new key lands nothing new and does not
	// bump golden versions or duplicate conflicts.
	before := loadGolden(t, pool, "R-001")
	run3, _, err := svc.CreateRun(ctx, "key-alpha-2", alphaInput)
	if err != nil {
		t.Fatalf("re-ingest alpha: %v", err)
	}
	if run3.Status != StatusCompleted || run3.RecordsLanded != 0 {
		t.Fatalf("re-ingest run = %+v, want 0 newly landed", run3)
	}
	if n := countRows(t, pool, "raw_records"); n != 9 {
		t.Fatalf("raw rows after re-ingest = %d, want 9", n)
	}
	after := loadGolden(t, pool, "R-001")
	if after.Version != before.Version {
		t.Fatalf("golden version changed on identical re-ingest: %d -> %d", before.Version, after.Version)
	}
	if n := countRows(t, pool, "merge_conflicts"); n != 2 {
		t.Fatalf("conflicts after re-ingest = %d, want 2", n)
	}

	// 6. Full re-merge from raw is idempotent.
	count, err := svc.RecomputeAll(ctx)
	if err != nil {
		t.Fatalf("RecomputeAll: %v", err)
	}
	if count != 6 {
		t.Fatalf("recomputed = %d, want 6", count)
	}
	if n := countRows(t, pool, "merge_conflicts"); n != 2 {
		t.Fatalf("conflicts after recompute = %d, want 2", n)
	}
	again := loadGolden(t, pool, "R-001")
	if again.Version != after.Version || again.Fields["region"] != "south" {
		t.Fatalf("recompute changed golden: before=%+v after=%+v", after, again)
	}
}

func TestResumeAfterFailureContinuesFromCheckpoint(t *testing.T) {
	ctx := context.Background()
	svc, pool := newTestService(t, 0) // no retries: page 2 fails the run

	base := fakesource.NewHandler(fakesource.Options{PageSize: 3})
	var failPage2 atomic.Bool
	failPage2.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failPage2.Load() && r.URL.Query().Get("cursor") == "2" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		base.ServeHTTP(w, r)
	}))
	defer srv.Close()

	input := createRunInput{Source: "alpha", SchemaVersion: "v1", Mode: ModeHTTP, Location: srv.URL + "/export/alpha/v1"}
	run, created, err := svc.CreateRun(ctx, "key-resume", input)
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	if !created || run.Status != StatusFailed {
		t.Fatalf("run = %+v, want FAILED after page 2 error", run)
	}
	if run.PagesFetched != 1 || run.RecordsLanded != 3 || run.Cursor != "2" || run.LastError == "" {
		t.Fatalf("checkpoint after failure = %+v", run)
	}

	// Source recovers; resume continues from cursor "2".
	failPage2.Store(false)
	resumed, err := svc.Resume(ctx, run.ID)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed.Status != StatusCompleted || resumed.PagesFetched != 2 || resumed.RecordsLanded != 5 || resumed.RecordsRejected != 1 {
		t.Fatalf("resumed run = %+v", resumed)
	}
	if n := countRows(t, pool, "raw_records"); n != 5 {
		t.Fatalf("raw rows after resume = %d, want 5 (no duplicates)", n)
	}
	if n := countRows(t, pool, "golden_records"); n != 5 {
		t.Fatalf("golden rows after resume = %d, want 5", n)
	}

	// Resuming a completed run is a no-op.
	before := loadGolden(t, pool, "R-001")
	again, err := svc.Resume(ctx, run.ID)
	if err != nil {
		t.Fatalf("resume completed: %v", err)
	}
	if again.Status != StatusCompleted || again.PagesFetched != 2 {
		t.Fatalf("completed run changed on resume: %+v", again)
	}
	after := loadGolden(t, pool, "R-001")
	if after.Version != before.Version || countRows(t, pool, "raw_records") != 5 {
		t.Fatal("resuming a completed run changed data")
	}
}

func TestFileModeV2CoexistsWithV1RawRecords(t *testing.T) {
	ctx := context.Background()
	svc, pool := newTestService(t, 0)

	// beta v1 via file, then alpha v2 via file: cross-version merge.
	betaFile := "../../fixtures/beta_v1.json"
	alphaV2File := "../../fixtures/alpha_v2.json"

	run1, _, err := svc.CreateRun(ctx, "key-beta-file", createRunInput{Source: "beta", SchemaVersion: SchemaV1, Mode: ModeFile, Location: betaFile})
	if err != nil || run1.Status != StatusCompleted {
		t.Fatalf("beta v1 file run = %+v, err=%v", run1, err)
	}
	run2, _, err := svc.CreateRun(ctx, "key-alpha-v2-file", createRunInput{Source: "alpha", SchemaVersion: SchemaV2, Mode: ModeFile, Location: alphaV2File})
	if err != nil || run2.Status != StatusCompleted {
		t.Fatalf("alpha v2 file run = %+v, err=%v", run2, err)
	}
	if run2.SchemaVersion != SchemaV2 || run2.PagesFetched != 1 || run2.RecordsLanded != 5 || run2.RecordsRejected != 1 {
		t.Fatalf("alpha v2 run = %+v", run2)
	}

	r1 := loadGolden(t, pool, "R-001")
	if r1.Fields["region"] != "south" || r1.Fields["contact_email"] != "avery.stone@example.test" || r1.Provenance["contact_email"] != "alpha" {
		t.Fatalf("cross-version merge R-001 = %+v", r1)
	}
	r2 := loadGolden(t, pool, "R-002")
	if r2.Fields["contact_email"] != "blake.rivera@example.test" || r2.Fields["region"] != "north" {
		t.Fatalf("cross-version merge R-002 = %v", r2.Fields)
	}
}
