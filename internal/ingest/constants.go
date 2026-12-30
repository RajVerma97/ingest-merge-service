package ingest

const (
	StatusPending   = "PENDING"
	StatusRunning   = "RUNNING"
	StatusCompleted = "COMPLETED"
	StatusFailed    = "FAILED"

	ModeHTTP = "http"
	ModeFile = "file"

	idempotencyScope = "ingest:run"

	maxErrorLength = 500
)
