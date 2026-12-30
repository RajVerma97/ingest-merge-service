package aco

import (
	"testing"
	"time"
)

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return parsed
}

func memberRowFixture(id int64, source, lastContact string, mutate func(*memberRow)) rawMember {
	row := memberRow{
		MbrID: "SYN-M-1", FirstName: "Ada", LastName: "Lovelace", Sex: "F",
		PreferredLanguage: "en", Phone: "555-0100", CareManager: "Gomez L.",
		RiskScore: ptrFloat(2.0), OpenGaps: []string{"GSD", "CBP"},
		OutreachConsent: "granted",
	}
	row.LastContactAt = &lastContact
	outcome := "no_answer"
	row.LastContactOutcome = &outcome
	if mutate != nil {
		mutate(&row)
	}
	et, _ := time.Parse(time.RFC3339, "2026-11-01T10:00:00Z")
	return rawMember{ID: id, Source: source, EventTime: et, Row: row}
}

func ptrFloat(f float64) *float64 { return &f }
func ptrStr(s string) *string     { return &s }

func TestMergeNewestEventTimeWinsPerField(t *testing.T) {
	older := memberRowFixture(1, SourceMembers, "2026-11-01T10:00:00Z", func(r *memberRow) {
		r.Phone = "555-0100"
		r.CareManager = "Dube N."
	})
	older.EventTime = mustTime(t, "2026-11-01T10:00:00Z")
	newer := memberRowFixture(2, SourceMembers, "2026-12-01T10:00:00Z", func(r *memberRow) {
		r.Phone = "555-0200"
		r.CareManager = "Gomez L."
	})
	newer.EventTime = mustTime(t, "2026-12-01T10:00:00Z")

	// Deliberately pass the newer row first to prove arrival order is irrelevant.
	state := mergeMember([]rawMember{newer, older}, nil, nil, nil, 2026)
	if state.Phone != "555-0200" || state.CareManager != "Gomez L." {
		t.Fatalf("expected newer values, got phone=%q care_manager=%q", state.Phone, state.CareManager)
	}
	if state.Provenance["phone"].Source != SourceMembers || state.Provenance["phone"].Reason == "" {
		t.Fatalf("expected provenance for phone, got %+v", state.Provenance["phone"])
	}
}

func TestMergeEmptyNeverOverwrites(t *testing.T) {
	older := memberRowFixture(1, SourceMembers, "2026-11-01T10:00:00Z", nil)
	newer := memberRowFixture(2, SourceMembers, "2026-12-01T10:00:00Z", func(r *memberRow) {
		r.FirstName = "  "
		r.BirthYear = nil
		r.RiskScore = nil
	})
	newer.EventTime = mustTime(t, "2026-12-01T10:00:00Z")
	state := mergeMember([]rawMember{older, newer}, nil, nil, nil, 2026)
	if state.FirstName != "Ada" {
		t.Fatalf("empty value overwrote first_name: %q", state.FirstName)
	}
	if state.RiskScore != 2.0 {
		t.Fatalf("missing risk_score overwrote populated value: %v", state.RiskScore)
	}
}

func TestMergeTieBreakSourcePriorityThenRecordID(t *testing.T) {
	at := "2026-11-01T10:00:00Z"
	low := memberRowFixture(5, "low_priority", at, func(r *memberRow) { r.Phone = "555-low" })
	highOldID := memberRowFixture(1, "high_priority", at, func(r *memberRow) { r.Phone = "555-high-old" })
	highNewID := memberRowFixture(2, "high_priority", at, func(r *memberRow) { r.Phone = "555-high-new" })
	priorities := map[string]int{"low_priority": 10, "high_priority": 20}

	state := mergeMember([]rawMember{low, highOldID, highNewID}, nil, nil, priorities, 2026)
	if state.Phone != "555-high-new" {
		t.Fatalf("expected high priority, highest id to win, got %q", state.Phone)
	}
	if state.Provenance["phone"].Reason != "tie_break_record_id" {
		t.Fatalf("expected tie_break_record_id, got %q", state.Provenance["phone"].Reason)
	}
}

func TestMergeRevokedConsentAndDeceasedOverride(t *testing.T) {
	base := memberRowFixture(1, SourceMembers, "2026-12-01T10:00:00Z", func(r *memberRow) {
		r.OutreachConsent = "granted"
		r.FirstName = "Ada"
	})
	deceased := memberRowFixture(2, SourceMembers, "2026-10-01T10:00:00Z", func(r *memberRow) {
		r.OutreachConsent = "granted"
		r.DeceasedDate = ptrStr("2026-10-02")
		r.FirstName = "Augusta"
	})
	deceased.EventTime = mustTime(t, "2026-10-01T10:00:00Z")
	revokedOld := memberRowFixture(3, SourceMembers, "2026-09-01T10:00:00Z", func(r *memberRow) {
		r.OutreachConsent = "revoked"
	})
	revokedOld.EventTime = mustTime(t, "2026-09-01T10:00:00Z")

	state := mergeMember([]rawMember{base, deceased, revokedOld}, nil, nil, nil, 2026)
	if !state.Suppressed || state.WorklistEligible {
		t.Fatalf("expected suppressed and not worklist eligible: suppressed=%v eligible=%v", state.Suppressed, state.WorklistEligible)
	}
	if state.OutreachConsent != "revoked" || state.DeceasedDate == nil || *state.DeceasedDate != "2026-10-02" {
		t.Fatalf("expected revoked + deceased, got consent=%q deceased=%v", state.OutreachConsent, state.DeceasedDate)
	}
	if state.FirstName != "Ada" {
		t.Fatalf("deceased date must not freeze other field-level merges: first_name=%q", state.FirstName)
	}
	if len(state.SuppressionReasons) != 2 {
		t.Fatalf("expected two suppression reasons, got %v", state.SuppressionReasons)
	}

	// unknown is not opt-out and an older granted row does not override revoked.
	unknownOnly := memberRowFixture(9, SourceMembers, "2026-12-01T10:00:00Z", func(r *memberRow) {
		r.OutreachConsent = "unknown"
	})
	st := mergeMember([]rawMember{unknownOnly}, nil, nil, nil, 2026)
	if st.Suppressed || !st.WorklistEligible {
		t.Fatalf("unknown consent must remain contactable: suppressed=%v eligible=%v", st.Suppressed, st.WorklistEligible)
	}
	st2 := mergeMember([]rawMember{revokedOld, base}, nil, nil, nil, 2026)
	if st2.OutreachConsent != "revoked" || !st2.Suppressed {
		t.Fatalf("revoked should override newer granted: consent=%q suppressed=%v", st2.OutreachConsent, st2.Suppressed)
	}
}

func TestMergeClaimsCloseOnlyMatchingSnapshotGaps(t *testing.T) {
	row := memberRowFixture(1, SourceMembers, "2026-12-01T10:00:00Z", func(r *memberRow) {
		r.OpenGaps = []string{"GSD", "CBP", "GSD"}
		r.FirstName = "Ada"
	})
	row.SnapshotDate = ptrTime(2026, 12, 23)
	claims := []rawClaim{
		{ID: 1, Row: claimRow{MbrID: "SYN-M-1", Code: "GSD", ServiceDate: "2026-12-27", Note: "closes_gap"}, ServiceDate: mustDate(t, "2026-12-27")},
		{ID: 2, Row: claimRow{MbrID: "SYN-M-1", Code: "FLU", ServiceDate: "2026-11-01", Note: "informational"}, ServiceDate: mustDate(t, "2026-11-01")},
		{ID: 3, Row: claimRow{MbrID: "SYN-M-1", Code: "CBP", ServiceDate: "2025-12-30", Note: "closes_gap"}, ServiceDate: mustDate(t, "2025-12-30")},
	}
	state := mergeMember([]rawMember{row}, claims, nil, nil, 2026)
	if len(state.SnapshotOpenGaps) != 2 || state.SnapshotOpenGaps[0] != "CBP" || state.SnapshotOpenGaps[1] != "GSD" {
		t.Fatalf("snapshot gaps must be a deduplicated sorted set, got %v", state.SnapshotOpenGaps)
	}
	if len(state.OpenGaps) != 1 || state.OpenGaps[0] != "CBP" {
		t.Fatalf("expected GSD closed and CBP still open (2025 claim out of year), got %v", state.OpenGaps)
	}
	if state.FirstName != "Ada" {
		t.Fatalf("claims must never change demographics: first_name=%q", state.FirstName)
	}
	closed := 0
	for _, c := range state.Claims {
		if c.ClosesGap {
			closed++
		}
	}
	if closed != 1 {
		t.Fatalf("expected exactly one applied claim, got %d", closed)
	}
}

func TestMergeWorklistEligibilityAndPriorityOrder(t *testing.T) {
	never := memberRowFixture(1, SourceMembers, "2026-11-01T10:00:00Z", func(r *memberRow) {
		r.LastContactAt = nil
		r.LastContactOutcome = nil
		r.RiskScore = ptrFloat(1.0)
		r.OpenGaps = []string{"CBP"}
	})
	recent := memberRowFixture(2, SourceMembers, "2026-12-20T10:00:00Z", func(r *memberRow) {
		r.RiskScore = ptrFloat(1.0)
		r.OpenGaps = []string{"CBP"}
	})
	never.SnapshotDate = ptrTime(2026, 12, 23)
	recent.SnapshotDate = ptrTime(2026, 12, 23)
	a := mergeMember([]rawMember{never}, nil, nil, nil, 2026)
	b := mergeMember([]rawMember{recent}, nil, nil, nil, 2026)
	if !a.WorklistEligible || a.PriorityScore <= b.PriorityScore {
		t.Fatalf("never-contacted member should rank higher: never=%.4f recent=%.4f", a.PriorityScore, b.PriorityScore)
	}
	closed := memberRowFixture(3, SourceMembers, "2026-12-20T10:00:00Z", func(r *memberRow) {
		r.OpenGaps = []string{"GSD"}
	})
	closed.SnapshotDate = ptrTime(2026, 12, 23)
	c := mergeMember([]rawMember{closed}, []rawClaim{{ID: 1, Row: claimRow{Code: "GSD", ServiceDate: "2026-12-24"}, ServiceDate: mustDate(t, "2026-12-24")}}, nil, nil, 2026)
	if c.WorklistEligible {
		t.Fatal("member with no open gaps should not be worklist eligible")
	}
}

func TestMergeNewestOutcomeBecomesLastContact(t *testing.T) {
	row := memberRowFixture(1, SourceMembers, "2026-11-01T10:00:00Z", nil)
	row.EventTime = mustTime(t, "2026-11-01T10:00:00Z")
	outcomes := []rawOutcome{
		{ID: 1, Outcome: "voicemail", OccurredAt: mustTime(t, "2026-12-29T18:00:00Z")},
		{ID: 2, Outcome: "no_answer", OccurredAt: mustTime(t, "2026-12-01T18:00:00Z")},
	}
	state := mergeMember([]rawMember{row}, nil, outcomes, map[string]int{SourceMembers: 20, SourceOutcome: 30}, 2026)
	if state.LastContactOutcome == nil || *state.LastContactOutcome != "voicemail" {
		t.Fatalf("expected newest outcome voicemail, got %v", state.LastContactOutcome)
	}
	if state.LastContactAt == nil || !state.LastContactAt.Equal(mustTime(t, "2026-12-29T18:00:00Z")) {
		t.Fatalf("expected newest outcome timestamp, got %v", state.LastContactAt)
	}
	if state.Provenance["last_contact_outcome"].Source != SourceOutcome {
		t.Fatalf("expected outcome provenance, got %q", state.Provenance["last_contact_outcome"].Source)
	}
	// A stale outcome must not beat a newer snapshot contact.
	stale := []rawOutcome{{ID: 3, Outcome: "unreachable", OccurredAt: mustTime(t, "2026-10-01T18:00:00Z")}}
	state2 := mergeMember([]rawMember{row}, nil, stale, map[string]int{SourceMembers: 20, SourceOutcome: 30}, 2026)
	if state2.LastContactOutcome == nil || *state2.LastContactOutcome != "no_answer" {
		t.Fatalf("older outcome should not overwrite snapshot contact: %v", state2.LastContactOutcome)
	}
}

func ptrTime(y int, m time.Month, d int) *time.Time {
	t := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return &t
}

func mustDate(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		t.Fatalf("parse date %q: %v", s, err)
	}
	return d
}
