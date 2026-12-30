package golden

import (
	"net/http"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
)

var ErrRecordNotFound = httpx.NewError(http.StatusNotFound, "RECORD_NOT_FOUND", "golden record not found")
