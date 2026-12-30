package ingest

import (
	"errors"
	"net/http"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
	"github.com/RajVerma97/golang-boilerplate/internal/idempotency"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type Handler struct {
	service *Service
}

func NewHandler(service *Service) *Handler {
	return &Handler{service: service}
}

func (h *Handler) CreateRun(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "ingest.Handler.CreateRun")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	key := c.GetHeader("Idempotency-Key")
	if key == "" {
		httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "Idempotency-Key header is required")
		return
	}

	var req createRunRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}

	resp, created, err := h.service.CreateRun(ctx, key, createRunInput{
		Source:        req.Source,
		SchemaVersion: req.SchemaVersion,
		Mode:          req.Mode,
		Location:      req.Location,
	})
	if err != nil {
		if errors.Is(err, idempotency.ErrConflict) {
			httpx.WriteError(c, http.StatusConflict, "IDEMPOTENCY_CONFLICT", err.Error())
			return
		}
		httpx.FailureResponse(c, err)
		return
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	httpx.SuccessResponse(c, status, resp)
}

func (h *Handler) GetRun(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "ingest.Handler.GetRun")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	if _, err := uuid.Parse(c.Param("id")); err != nil {
		httpx.WriteError(c, http.StatusNotFound, "INGEST_RUN_NOT_FOUND", "ingest run not found")
		return
	}
	resp, err := h.service.GetRun(ctx, c.Param("id"))
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, resp)
}

func (h *Handler) ResumeRun(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "ingest.Handler.ResumeRun")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	if _, err := uuid.Parse(c.Param("id")); err != nil {
		httpx.WriteError(c, http.StatusNotFound, "INGEST_RUN_NOT_FOUND", "ingest run not found")
		return
	}
	resp, err := h.service.Resume(ctx, c.Param("id"))
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, resp)
}
