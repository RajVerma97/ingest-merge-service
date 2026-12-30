package ingest

import "time"

type createRunRequest struct {
	Source        string `json:"source" binding:"required"`
	SchemaVersion string `json:"schema_version"`
	Mode          string `json:"mode" binding:"required,oneof=http file"`
	Location      string `json:"location" binding:"required"`
}

type runResponse struct {
	ID              string     `json:"id"`
	Source          string     `json:"source"`
	SchemaVersion   string     `json:"schema_version"`
	Mode            string     `json:"mode"`
	Status          string     `json:"status"`
	Cursor          string     `json:"cursor"`
	PagesFetched    int        `json:"pages_fetched"`
	RecordsLanded   int        `json:"records_landed"`
	RecordsRejected int        `json:"records_rejected"`
	LastError       string     `json:"last_error,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
}

// run is the internal row representation.
type run struct {
	ID              int64
	PublicID        string
	Source          string
	SchemaVersion   string
	Mode            string
	Location        string
	Status          string
	Cursor          string
	PagesFetched    int
	RecordsLanded   int
	RecordsRejected int
	LastError       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	CompletedAt     *time.Time
}

func (r run) response() runResponse {
	return runResponse{
		ID:              r.PublicID,
		Source:          r.Source,
		SchemaVersion:   r.SchemaVersion,
		Mode:            r.Mode,
		Status:          r.Status,
		Cursor:          r.Cursor,
		PagesFetched:    r.PagesFetched,
		RecordsLanded:   r.RecordsLanded,
		RecordsRejected: r.RecordsRejected,
		LastError:       r.LastError,
		CreatedAt:       r.CreatedAt,
		UpdatedAt:       r.UpdatedAt,
		CompletedAt:     r.CompletedAt,
	}
}

// savedRunRef is what gets stored against an idempotency key. Only the public
// ID is stored; replays re-read the run so they see its current status.
type savedRunRef struct {
	ID string `json:"id"`
}
