package aco

import (
	"math"
	"sort"
	"strings"
	"time"
)

type rawMember struct {
	ID               int64
	Source           string
	EventTime        time.Time
	ConsentEventTime *time.Time
	SnapshotDate     *time.Time
	Row              memberRow
}

type rawClaim struct {
	ID          int64
	Row         claimRow
	ServiceDate time.Time
}

type rawOutcome struct {
	ID         int64
	Outcome    string
	OccurredAt time.Time
}

// goldenState is the materialized golden member record plus per-field
// provenance and the claims that affected it.
type goldenState struct {
	FirstName          string
	LastName           string
	Sex                string
	BirthYear          *int
	PreferredLanguage  string
	Phone              string
	CareManager        string
	RiskScore          float64
	OpenGaps           []string
	SnapshotOpenGaps   []string
	LastContactAt      *time.Time
	LastContactOutcome *string
	OutreachConsent    string
	DeceasedDate       *string
	Suppressed         bool
	SuppressionReasons []string
	PriorityScore      float64
	WorklistEligible   bool
	SnapshotDate       *string
	Provenance         map[string]provenanceResponse
	Claims             []claimResponse
	Outcomes           []outcomeResponse
}

type pickMeta struct {
	RawID     int64
	Source    string
	Priority  int
	EventTime time.Time
	Reason    string
}

func priorityFor(priorities map[string]int, source string) int {
	if priorities == nil {
		return 0
	}
	return priorities[source]
}

// betterCandidate decides whether a new candidate beats the current winner.
// Order: newest event time, higher source priority, higher raw record id.
func betterCandidate(et time.Time, prio int, rawID int64, best pickMeta, hasBest bool) (bool, string) {
	if !hasBest {
		return true, "only_non_empty_candidate"
	}
	if et.After(best.EventTime) {
		return true, "newest_event_time"
	}
	if et.Equal(best.EventTime) {
		if prio > best.Priority {
			return true, "tie_break_source_priority"
		}
		if prio == best.Priority && rawID > best.RawID {
			return true, "tie_break_record_id"
		}
	}
	return false, ""
}

// mergeMember builds one golden record from all raw member rows and raw
// claims for a member.
//
// Rules (from the kickoff):
//   - field-by-field winner: newest event time, never arrival order
//   - deterministic tie-break: source priority, then raw record id
//   - empty/missing values never overwrite a populated one
//   - outreach_consent=revoked and any populated deceased_date override all
//   - claims never change demographics; a qualifying claim (code is a snapshot
//     open measure and service_date is in the measure year) closes that gap
func mergeMember(rows []rawMember, claims []rawClaim, outcomes []rawOutcome, priorities map[string]int, measureYear int) goldenState {
	out := goldenState{
		OutreachConsent:  "unknown",
		Provenance:       map[string]provenanceResponse{},
		OpenGaps:         []string{},
		SnapshotOpenGaps: []string{},
	}

	strFields := []struct {
		name string
		get  func(memberRow) string
		set  func(string)
		val  func() any
	}{
		{"first_name", func(r memberRow) string { return r.FirstName }, func(v string) { out.FirstName = v }, func() any { return out.FirstName }},
		{"last_name", func(r memberRow) string { return r.LastName }, func(v string) { out.LastName = v }, func() any { return out.LastName }},
		{"sex", func(r memberRow) string { return r.Sex }, func(v string) { out.Sex = v }, func() any { return out.Sex }},
		{"preferred_language", func(r memberRow) string { return r.PreferredLanguage }, func(v string) { out.PreferredLanguage = v }, func() any { return out.PreferredLanguage }},
		{"phone", func(r memberRow) string { return r.Phone }, func(v string) { out.Phone = v }, func() any { return out.Phone }},
		{"care_manager", func(r memberRow) string { return r.CareManager }, func(v string) { out.CareManager = v }, func() any { return out.CareManager }},
	}
	for _, f := range strFields {
		var bestMeta pickMeta
		hasBest := false
		var bestVal string
		for _, r := range rows {
			v := strings.TrimSpace(f.get(r.Row))
			if v == "" {
				continue
			}
			meta := pickMeta{RawID: r.ID, Source: r.Source, Priority: priorityFor(priorities, r.Source), EventTime: r.EventTime}
			ok, reason := betterCandidate(meta.EventTime, meta.Priority, meta.RawID, bestMeta, hasBest)
			if ok {
				meta.Reason = reason
				bestMeta, bestVal, hasBest = meta, v, true
			}
		}
		if hasBest {
			f.set(bestVal)
			out.Provenance[f.name] = provenanceResponse{
				Field: f.name, Source: bestMeta.Source, Value: bestVal,
				EventTime: timePtr(bestMeta.EventTime), Reason: bestMeta.Reason,
			}
		}
	}

	// birth_year
	{
		var bestMeta pickMeta
		hasBest := false
		var best *int
		for _, r := range rows {
			if r.Row.BirthYear == nil {
				continue
			}
			meta := pickMeta{RawID: r.ID, Source: r.Source, Priority: priorityFor(priorities, r.Source), EventTime: r.EventTime}
			ok, reason := betterCandidate(meta.EventTime, meta.Priority, meta.RawID, bestMeta, hasBest)
			if ok {
				meta.Reason = reason
				bestMeta, best, hasBest = meta, r.Row.BirthYear, true
			}
		}
		if hasBest {
			out.BirthYear = best
			out.Provenance["birth_year"] = provenanceResponse{
				Field: "birth_year", Source: bestMeta.Source, Value: *best,
				EventTime: timePtr(bestMeta.EventTime), Reason: bestMeta.Reason,
			}
		}
	}

	// risk_score
	{
		var bestMeta pickMeta
		hasBest := false
		var best float64
		for _, r := range rows {
			if r.Row.RiskScore == nil {
				continue
			}
			meta := pickMeta{RawID: r.ID, Source: r.Source, Priority: priorityFor(priorities, r.Source), EventTime: r.EventTime}
			ok, reason := betterCandidate(meta.EventTime, meta.Priority, meta.RawID, bestMeta, hasBest)
			if ok {
				meta.Reason = reason
				bestMeta, best, hasBest = meta, *r.Row.RiskScore, true
			}
		}
		if hasBest {
			out.RiskScore = best
			out.Provenance["risk_score"] = provenanceResponse{
				Field: "risk_score", Source: bestMeta.Source, Value: best,
				EventTime: timePtr(bestMeta.EventTime), Reason: bestMeta.Reason,
			}
		}
	}

	// last_contact_at + last_contact_outcome: the newest contact event wins.
	// Candidates are member snapshot rows that carry a last_contact_at and
	// locally persisted outreach outcomes; both fields come from the winner.
	{
		var bestMeta pickMeta
		hasBest := false
		var bestAt time.Time
		var bestOutcome string
		for _, r := range rows {
			if r.Row.LastContactAt == nil || strings.TrimSpace(*r.Row.LastContactAt) == "" {
				continue
			}
			t, err := time.Parse(time.RFC3339, strings.TrimSpace(*r.Row.LastContactAt))
			if err != nil {
				continue
			}
			meta := pickMeta{RawID: r.ID, Source: r.Source, Priority: priorityFor(priorities, r.Source), EventTime: t.UTC()}
			if ok, reason := betterCandidate(meta.EventTime, meta.Priority, meta.RawID, bestMeta, hasBest); ok {
				meta.Reason = reason
				bestMeta, bestAt, hasBest = meta, t.UTC(), true
				bestOutcome = ""
				if r.Row.LastContactOutcome != nil {
					bestOutcome = strings.TrimSpace(*r.Row.LastContactOutcome)
				}
			}
		}
		for _, o := range outcomes {
			oc := strings.TrimSpace(o.Outcome)
			if oc == "" {
				continue
			}
			meta := pickMeta{RawID: o.ID, Source: SourceOutcome, Priority: priorityFor(priorities, SourceOutcome), EventTime: o.OccurredAt.UTC()}
			if ok, reason := betterCandidate(meta.EventTime, meta.Priority, meta.RawID, bestMeta, hasBest); ok {
				meta.Reason = reason
				bestMeta, bestAt, bestOutcome, hasBest = meta, o.OccurredAt.UTC(), oc, true
			}
		}
		if hasBest {
			tc := bestAt
			out.LastContactAt = &tc
			out.Provenance["last_contact_at"] = provenanceResponse{
				Field: "last_contact_at", Source: bestMeta.Source, Value: tc.Format(time.RFC3339),
				EventTime: timePtr(tc), Reason: bestMeta.Reason,
			}
			if bestOutcome != "" {
				oc := bestOutcome
				out.LastContactOutcome = &oc
				out.Provenance["last_contact_outcome"] = provenanceResponse{
					Field: "last_contact_outcome", Source: bestMeta.Source, Value: oc,
					EventTime: timePtr(tc), Reason: bestMeta.Reason,
				}
			}
		}
		for _, o := range outcomes {
			out.Outcomes = append(out.Outcomes, outcomeResponse{ID: o.ID, Outcome: o.Outcome, OccurredAt: o.OccurredAt.UTC()})
		}
	}

	// open_gaps from the winning snapshot row (normalized as a sorted set).
	{
		var bestMeta pickMeta
		hasBest := false
		var best []string
		for _, r := range rows {
			if r.Row.OpenGaps == nil {
				continue
			}
			meta := pickMeta{RawID: r.ID, Source: r.Source, Priority: priorityFor(priorities, r.Source), EventTime: r.EventTime}
			ok, reason := betterCandidate(meta.EventTime, meta.Priority, meta.RawID, bestMeta, hasBest)
			if ok {
				meta.Reason = reason
				bestMeta, best, hasBest = meta, normalizeGaps(r.Row.OpenGaps), true
			}
		}
		if hasBest {
			out.SnapshotOpenGaps = best
			out.Provenance["open_gaps"] = provenanceResponse{
				Field: "open_gaps", Source: bestMeta.Source, Value: best,
				EventTime: timePtr(bestMeta.EventTime), Reason: bestMeta.Reason,
			}
		}
	}

	// outreach_consent: newest event time wins, except "revoked" overrides everything.
	{
		var bestMeta pickMeta
		hasBest := false
		best := "unknown"
		revokedMeta := pickMeta{}
		revoked := false
		for _, r := range rows {
			consent := strings.ToLower(strings.TrimSpace(r.Row.OutreachConsent))
			// Empty and "unknown"/NOT_RECORDED are not recorded values: they
			// never overwrite a populated consent (e.g. v1 granted).
			if consent == "" || consent == "unknown" {
				continue
			}
			consentTime := r.EventTime
			if r.ConsentEventTime != nil {
				consentTime = *r.ConsentEventTime
			}
			meta := pickMeta{RawID: r.ID, Source: r.Source, Priority: priorityFor(priorities, r.Source), EventTime: consentTime}
			if consent == "revoked" {
				if !revoked || betterRevoked(meta, revokedMeta) {
					revoked, revokedMeta = true, meta
				}
				continue
			}
			ok, reason := betterCandidate(meta.EventTime, meta.Priority, meta.RawID, bestMeta, hasBest)
			if ok {
				meta.Reason = reason
				bestMeta, best, hasBest = meta, consent, true
			}
		}
		if revoked {
			revokedMeta.Reason = "override_consent_revoked"
			out.OutreachConsent = "revoked"
			out.Provenance["outreach_consent"] = provenanceResponse{
				Field: "outreach_consent", Source: revokedMeta.Source, Value: "revoked",
				EventTime: timePtr(revokedMeta.EventTime), Reason: revokedMeta.Reason,
			}
		} else if hasBest {
			out.OutreachConsent = best
			out.Provenance["outreach_consent"] = provenanceResponse{
				Field: "outreach_consent", Source: bestMeta.Source, Value: best,
				EventTime: timePtr(bestMeta.EventTime), Reason: bestMeta.Reason,
			}
		}
	}

	// deceased_date: any populated value overrides everything.
	{
		var decMeta pickMeta
		decSet := false
		var decVal string
		for _, r := range rows {
			if r.Row.DeceasedDate == nil || strings.TrimSpace(*r.Row.DeceasedDate) == "" {
				continue
			}
			meta := pickMeta{RawID: r.ID, Source: r.Source, Priority: priorityFor(priorities, r.Source), EventTime: r.EventTime}
			if !decSet || betterDec(meta, decMeta) {
				decMeta, decVal, decSet = meta, strings.TrimSpace(*r.Row.DeceasedDate), true
			}
		}
		if decSet {
			decMeta.Reason = "override_deceased"
			out.DeceasedDate = &decVal
			out.Provenance["deceased_date"] = provenanceResponse{
				Field: "deceased_date", Source: decMeta.Source, Value: decVal,
				EventTime: timePtr(decMeta.EventTime), Reason: decMeta.Reason,
			}
		}
	}

	// Suppression: revoked consent or deceased.
	reasons := []string{}
	if out.OutreachConsent == "revoked" {
		reasons = append(reasons, "outreach_consent_revoked")
	}
	if out.DeceasedDate != nil && *out.DeceasedDate != "" {
		reasons = append(reasons, "deceased")
	}
	sort.Strings(reasons)
	out.SuppressionReasons = reasons
	out.Suppressed = len(reasons) > 0

	// Claims: close gaps only; no demographic writes.
	gapSet := map[string]bool{}
	for _, g := range out.SnapshotOpenGaps {
		gapSet[g] = true
	}
	closed := map[string]rawClaim{}
	for _, c := range claims {
		code := strings.ToUpper(strings.TrimSpace(c.Row.Code))
		// only CBP/GSD (the ACO measures) close gaps in the measure year;
		// other codes (FLU, A1C-LAB) are informational.
		if code != "CBP" && code != "GSD" {
			continue
		}
		if c.ServiceDate.Year() != measureYear {
			continue
		}
		if gapSet[code] {
			if existing, ok := closed[code]; !ok || c.ServiceDate.After(existing.ServiceDate) {
				closed[code] = c
			}
		}
	}
	open := []string{}
	for _, g := range out.SnapshotOpenGaps {
		if _, ok := closed[g]; !ok {
			open = append(open, g)
		}
	}
	out.OpenGaps = open
	for _, c := range claims {
		code := strings.ToUpper(strings.TrimSpace(c.Row.Code))
		_, applied := closed[code]
		out.Claims = append(out.Claims, claimResponse{
			Code: code, ServiceDate: c.ServiceDate.Format("2006-01-02"),
			ReceivedDate: c.Row.ReceivedDate, Note: c.Row.Note, ClosesGap: applied,
		})
	}

	// Worklist eligibility + deterministic priority score.
	out.WorklistEligible = !out.Suppressed && len(out.OpenGaps) > 0
	snapshot := snapshotDateOf(rows)
	out.SnapshotDate = snapshot
	out.PriorityScore = priorityScore(out, snapshot)
	return out
}

func (p provenanceResponse) meta() pickMeta {
	m := pickMeta{Source: p.Source}
	if p.EventTime != nil {
		m.EventTime = *p.EventTime
	}
	return m
}

func timePtr(t time.Time) *time.Time { return &t }

func betterRevoked(a, b pickMeta) bool {
	if a.EventTime.After(b.EventTime) {
		return true
	}
	if a.EventTime.Equal(b.EventTime) {
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		return a.RawID > b.RawID
	}
	return false
}

func betterDec(a, b pickMeta) bool { return betterRevoked(a, b) }

func normalizeGaps(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, g := range in {
		x := strings.ToUpper(strings.TrimSpace(g))
		if x == "" || seen[x] {
			continue
		}
		seen[x] = true
		out = append(out, x)
	}
	sort.Strings(out)
	return out
}

func snapshotDateOf(rows []rawMember) *string {
	var best time.Time
	var bestStr string
	for _, r := range rows {
		if r.SnapshotDate == nil {
			continue
		}
		if bestStr == "" || r.SnapshotDate.After(best) {
			best = *r.SnapshotDate
			bestStr = best.Format("2006-01-02")
		}
	}
	if bestStr == "" {
		return nil
	}
	return &bestStr
}

// priorityScore is a documented, deterministic score:
//
//	risk_score + 0.5 * open_gap_count + 0.25 * staleness
//
// where staleness is 1 for never-contacted members, otherwise
// min(days since last contact / 90, 1), measured against snapshot_date.
func priorityScore(g goldenState, snapshotDate *string) float64 {
	base := g.RiskScore + 0.5*float64(len(g.OpenGaps))
	staleness := 1.0
	if g.LastContactAt != nil && snapshotDate != nil {
		snap, err := time.Parse("2006-01-02", *snapshotDate)
		if err == nil {
			days := snap.Sub(*g.LastContactAt).Hours() / 24
			if days < 0 {
				days = 0
			}
			staleness = math.Min(days/90, 1)
		}
	} else if g.LastContactAt != nil {
		staleness = 0
	}
	return math.Round((base+0.25*staleness)*10000) / 10000
}
