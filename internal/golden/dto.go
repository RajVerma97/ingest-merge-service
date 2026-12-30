package golden

import (
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/merge"
)

type recordResponse struct {
	ID         string               `json:"id"`
	RecordKey  string               `json:"record_key"`
	Fields     map[string]string    `json:"fields"`
	Version    int                  `json:"version"`
	UpdatedAt  time.Time            `json:"updated_at"`
	Provenance []provenanceResponse `json:"provenance,omitempty"`
	Conflicts  []conflictResponse   `json:"conflicts,omitempty"`
}

type provenanceResponse struct {
	Field           string    `json:"field"`
	Source          string    `json:"source"`
	SourceRecordKey string    `json:"source_record_key"`
	Value           string    `json:"value"`
	SourceUpdatedAt time.Time `json:"source_updated_at"`
}

type conflictResponse struct {
	Field         string                    `json:"field"`
	WinningSource string                    `json:"winning_source"`
	Reason        string                    `json:"reason"`
	Candidates    []merge.ConflictCandidate `json:"candidates"`
}

type listItem struct {
	ID        string    `json:"id"`
	RecordKey string    `json:"record_key"`
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	after     int64     // internal keyset cursor, never serialized
}

type listResponse struct {
	Items     []listItem `json:"items"`
	NextAfter *int64     `json:"next_after"`
}
