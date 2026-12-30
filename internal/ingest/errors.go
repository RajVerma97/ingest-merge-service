package ingest

import (
	"net/http"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
)

var (
	ErrRunNotFound          = httpx.NewError(http.StatusNotFound, "INGEST_RUN_NOT_FOUND", "ingest run not found")
	ErrUnknownSchemaVersion = httpx.NewError(http.StatusBadRequest, "UNKNOWN_SCHEMA_VERSION", "unsupported schema_version")
)
