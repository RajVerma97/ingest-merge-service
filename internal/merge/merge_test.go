package merge

import (
	"testing"
	"time"
)

func ts(day int) time.Time {
	return time.Date(2026, 1, day, 0, 0, 0, 0, time.UTC)
}

func TestSourcePriorityWinsAndRecordsConflict(t *testing.T) {
	m := NewMerger(map[string]int{"alpha": 10, "beta": 20})
	res := m.Merge([]Candidate{
		{
			RawRecordID: 1, Source: "alpha", SourceRecordKey: "R-1", UpdatedAt: ts(10),
			Fields: map[string]string{"name": "Avery Stone", "region": "north"},
		},
		{
			RawRecordID: 2, Source: "beta", SourceRecordKey: "R-1", UpdatedAt: ts(2),
			Fields: map[string]string{"region": "south"},
		},
	})

	if res.Fields["name"] != "Avery Stone" {
		t.Fatalf("name = %q, want alpha value", res.Fields["name"])
	}
	if res.Fields["region"] != "south" {
		t.Fatalf("region = %q, want beta value (higher priority despite older)", res.Fields["region"])
	}
	if res.Provenance["region"].Source != "beta" || res.Provenance["region"].RawRecordID != 2 {
		t.Fatalf("region provenance = %+v", res.Provenance["region"])
	}
	if len(res.Conflicts) != 1 || res.Conflicts[0].Field != "region" {
		t.Fatalf("conflicts = %+v", res.Conflicts)
	}
	c := res.Conflicts[0]
	if c.Reason != "source_priority" || c.WinningSource != "beta" || len(c.Candidates) != 2 {
		t.Fatalf("conflict = %+v", c)
	}
}

func TestSamePriorityFallsBackToRecencyThenRawID(t *testing.T) {
	m := NewMerger(nil)

	newer := m.Merge([]Candidate{
		{RawRecordID: 1, Source: "a", UpdatedAt: ts(1), Fields: map[string]string{"tier": "silver"}},
		{RawRecordID: 2, Source: "b", UpdatedAt: ts(5), Fields: map[string]string{"tier": "gold"}},
	})
	if newer.Fields["tier"] != "gold" || newer.Conflicts[0].Reason != "recency" {
		t.Fatalf("recency not applied: fields=%v conflicts=%+v", newer.Fields, newer.Conflicts)
	}

	tie := m.Merge([]Candidate{
		{RawRecordID: 1, Source: "a", UpdatedAt: ts(5), Fields: map[string]string{"tier": "silver"}},
		{RawRecordID: 2, Source: "b", UpdatedAt: ts(5), Fields: map[string]string{"tier": "gold"}},
	})
	if tie.Fields["tier"] != "gold" || tie.Conflicts[0].Reason != "raw_record_id" {
		t.Fatalf("raw id tiebreak not applied: fields=%v conflicts=%+v", tie.Fields, tie.Conflicts)
	}
}

func TestEmptyFieldDoesNotOverwriteAnotherSource(t *testing.T) {
	m := NewMerger(map[string]int{"beta": 20})
	res := m.Merge([]Candidate{
		{RawRecordID: 1, Source: "alpha", UpdatedAt: ts(1), Fields: map[string]string{"email": "x@example.test"}},
		{RawRecordID: 2, Source: "beta", UpdatedAt: ts(5), Fields: map[string]string{"email": "", "display_name": "Avery"}},
	})
	if res.Fields["email"] != "x@example.test" {
		t.Fatalf("email = %q, want alpha value", res.Fields["email"])
	}
	if res.Fields["display_name"] != "Avery" {
		t.Fatalf("display_name = %q", res.Fields["display_name"])
	}
	if len(res.Conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %+v", res.Conflicts)
	}
}

func TestAgreementIsNotAConflictAndFingerprintIsStable(t *testing.T) {
	m := NewMerger(map[string]int{"alpha": 10, "beta": 20})
	cands := []Candidate{
		{RawRecordID: 1, Source: "alpha", UpdatedAt: ts(1), Fields: map[string]string{"region": "north"}},
		{RawRecordID: 2, Source: "beta", UpdatedAt: ts(2), Fields: map[string]string{"region": "north"}},
	}
	if res := m.Merge(cands); len(res.Conflicts) != 0 {
		t.Fatalf("agreeing values produced a conflict: %+v", res.Conflicts)
	}

	conflicting := []Candidate{
		{RawRecordID: 3, Source: "alpha", UpdatedAt: ts(1), Fields: map[string]string{"region": "north"}},
		{RawRecordID: 4, Source: "beta", UpdatedAt: ts(2), Fields: map[string]string{"region": "south"}},
	}
	first := m.Merge(conflicting).Conflicts[0].Fingerprint
	// Same data, different order and different raw row ids: same fingerprint
	// is not required across different ids, but the same input order must be
	// stable. Re-merge the same slice and compare.
	if again := m.Merge(conflicting).Conflicts[0].Fingerprint; again != first {
		t.Fatalf("fingerprint unstable: %s vs %s", first, again)
	}
}

func TestMergeWithManyCandidatesPicksBestPerField(t *testing.T) {
	m := NewMerger(map[string]int{"alpha": 10, "beta": 20})
	res := m.Merge([]Candidate{
		{RawRecordID: 1, Source: "alpha", UpdatedAt: ts(3), Fields: map[string]string{"name": "old", "region": "north", "tier": "gold"}},
		{RawRecordID: 2, Source: "alpha", UpdatedAt: ts(9), Fields: map[string]string{"name": "new", "region": "east", "tier": "gold"}},
		{RawRecordID: 3, Source: "beta", UpdatedAt: ts(1), Fields: map[string]string{"tier": "silver"}},
	})
	if res.Fields["name"] != "new" {
		t.Fatalf("name = %q, want newest alpha", res.Fields["name"])
	}
	if res.Fields["region"] != "east" {
		t.Fatalf("region = %q, want newest alpha", res.Fields["region"])
	}
	if res.Fields["tier"] != "silver" {
		t.Fatalf("tier = %q, want beta by priority", res.Fields["tier"])
	}
	// Older revisions of the same source are not conflicts; only the
	// disagreeing tier between alpha and beta is.
	if len(res.Conflicts) != 1 || res.Conflicts[0].Field != "tier" {
		t.Fatalf("want 1 conflict on tier, got %+v", res.Conflicts)
	}
}
