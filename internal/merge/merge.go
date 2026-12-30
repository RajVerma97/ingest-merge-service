// Package merge turns raw records from multiple sources into one golden
// record per entity.
//
// The package is deliberately policy-only: it knows nothing about HTTP, the
// database or a particular domain. Callers hand it every raw candidate for a
// record key and persist the resulting fields, provenance and conflicts.
package merge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"
)

// Candidate is one raw record version for an entity, after schema
// normalization.
type Candidate struct {
	RawRecordID     int64
	Source          string
	SourceRecordKey string
	SchemaVersion   string
	UpdatedAt       time.Time
	Fields          map[string]string
}

// Provenance says which raw record supplied a golden field.
type Provenance struct {
	Field           string    `json:"field"`
	RawRecordID     int64     `json:"-"`
	Source          string    `json:"source"`
	SourceRecordKey string    `json:"source_record_key"`
	Value           string    `json:"value"`
	SourceUpdatedAt time.Time `json:"source_updated_at"`
}

// ConflictCandidate is one competing value for a conflicting field.
type ConflictCandidate struct {
	RawRecordID     int64     `json:"-"`
	Source          string    `json:"source"`
	SourceRecordKey string    `json:"source_record_key"`
	Value           string    `json:"value"`
	SourceUpdatedAt time.Time `json:"source_updated_at"`
}

// Conflict records that sources disagreed about a field and which value won.
type Conflict struct {
	Field              string              `json:"field"`
	Fingerprint        string              `json:"fingerprint"`
	Candidates         []ConflictCandidate `json:"candidates"`
	WinningRawRecordID int64               `json:"-"`
	WinningSource      string              `json:"winning_source"`
	Reason             string              `json:"reason"`
}

// Result is the merged view of one entity.
type Result struct {
	Fields     map[string]string     `json:"fields"`
	Provenance map[string]Provenance `json:"provenance"`
	Conflicts  []Conflict            `json:"conflicts"`
}

// Merger applies a fixed survivorship policy:
//
//  1. higher source priority wins (missing source = priority 0)
//  2. then newer source UpdatedAt
//  3. then higher RawRecordID (keeps re-runs deterministic)
//
// Empty or missing field values never overwrite another source's value. Any
// field where surviving candidates disagree produces a Conflict.
type Merger struct {
	priority map[string]int
}

func NewMerger(sourcePriority map[string]int) *Merger {
	p := make(map[string]int, len(sourcePriority))
	for k, v := range sourcePriority {
		p[k] = v
	}
	return &Merger{priority: p}
}

func (m *Merger) Merge(candidates []Candidate) Result {
	res := Result{
		Fields:     map[string]string{},
		Provenance: map[string]Provenance{},
	}
	if len(candidates) == 0 {
		return res
	}

	fieldSet := map[string]struct{}{}
	for _, c := range candidates {
		for f, v := range c.Fields {
			if v != "" {
				fieldSet[f] = struct{}{}
			}
		}
	}
	fields := make([]string, 0, len(fieldSet))
	for f := range fieldSet {
		fields = append(fields, f)
	}
	sort.Strings(fields)

	for _, field := range fields {
		applicable := make([]Candidate, 0, len(candidates))
		for _, c := range candidates {
			if c.Fields[field] != "" {
				applicable = append(applicable, c)
			}
		}
		if len(applicable) == 0 {
			continue
		}
		m.sortBestFirst(applicable)
		win := applicable[0]
		value := win.Fields[field]
		res.Fields[field] = value
		res.Provenance[field] = Provenance{
			Field:           field,
			RawRecordID:     win.RawRecordID,
			Source:          win.Source,
			SourceRecordKey: win.SourceRecordKey,
			Value:           value,
			SourceUpdatedAt: win.UpdatedAt,
		}

		// Only the best record per source takes part in conflict detection:
		// older revisions of the same source are history, not a disagreement.
		// applicable is sorted best-first, so the first record per source wins.
		bySource := make([]Candidate, 0, len(applicable))
		seenSource := make(map[string]struct{}, len(applicable))
		for _, c := range applicable {
			if _, ok := seenSource[c.Source]; ok {
				continue
			}
			seenSource[c.Source] = struct{}{}
			bySource = append(bySource, c)
		}
		distinct := map[string]struct{}{}
		for _, c := range bySource {
			distinct[c.Fields[field]] = struct{}{}
		}
		if len(distinct) <= 1 {
			continue
		}
		res.Conflicts = append(res.Conflicts, m.conflict(field, bySource, win))
	}
	return res
}

func (m *Merger) sortBestFirst(cs []Candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		return m.better(cs[i], cs[j])
	})
}

func (m *Merger) better(a, b Candidate) bool {
	if pa, pb := m.priority[a.Source], m.priority[b.Source]; pa != pb {
		return pa > pb
	}
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	return a.RawRecordID > b.RawRecordID
}

func sameCandidate(a, b Candidate) bool {
	return a.RawRecordID == b.RawRecordID && a.Source == b.Source && a.SourceRecordKey == b.SourceRecordKey
}

func (m *Merger) conflict(field string, applicable []Candidate, win Candidate) Conflict {
	// One entry per distinct value, deterministic order, so the fingerprint
	// is stable across re-runs and re-orderings of raw records.
	seen := map[string]Candidate{}
	for _, c := range applicable {
		v := c.Fields[field]
		existing, ok := seen[v]
		if !ok || m.better(c, existing) {
			seen[v] = c
		}
	}
	cands := make([]ConflictCandidate, 0, len(seen))
	for v, c := range seen {
		cands = append(cands, ConflictCandidate{
			RawRecordID:     c.RawRecordID,
			Source:          c.Source,
			SourceRecordKey: c.SourceRecordKey,
			Value:           v,
			SourceUpdatedAt: c.UpdatedAt,
		})
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].Value != cands[j].Value {
			return cands[i].Value < cands[j].Value
		}
		if cands[i].Source != cands[j].Source {
			return cands[i].Source < cands[j].Source
		}
		return cands[i].RawRecordID < cands[j].RawRecordID
	})

	return Conflict{
		Field:              field,
		Fingerprint:        fingerprint(field, cands),
		Candidates:         cands,
		WinningRawRecordID: win.RawRecordID,
		WinningSource:      win.Source,
		Reason:             m.reason(field, applicable, win),
	}
}

// reason explains which rule decided the field, compared with the best
// candidate holding a different value.
func (m *Merger) reason(field string, applicable []Candidate, win Candidate) string {
	winValue := win.Fields[field]
	var runner *Candidate
	for i := range applicable {
		c := applicable[i]
		if sameCandidate(c, win) {
			continue
		}
		if c.Fields[field] != winValue {
			runner = &c
			break
		}
	}
	if runner == nil {
		return "no_competing_value"
	}
	if m.priority[win.Source] != m.priority[runner.Source] {
		return "source_priority"
	}
	if !win.UpdatedAt.Equal(runner.UpdatedAt) {
		return "recency"
	}
	return "raw_record_id"
}

func fingerprint(field string, cands []ConflictCandidate) string {
	b, _ := json.Marshal(struct {
		Field      string              `json:"field"`
		Candidates []ConflictCandidate `json:"candidates"`
	}{Field: field, Candidates: cands})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
