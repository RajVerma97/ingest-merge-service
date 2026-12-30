package golden

import (
	"net/http"
	"strconv"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const (
	defaultListLimit = 50
	maxListLimit     = 200
)

type Handler struct {
	service  *Service
	remerger Remerger
}

func NewHandler(service *Service, remerger Remerger) *Handler {
	return &Handler{service: service, remerger: remerger}
}

func (h *Handler) GetRecord(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "golden.Handler.GetRecord")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	if _, err := uuid.Parse(c.Param("id")); err != nil {
		httpx.WriteError(c, http.StatusNotFound, "RECORD_NOT_FOUND", "golden record not found")
		return
	}
	resp, err := h.service.Get(ctx, c.Param("id"))
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, resp)
}

func (h *Handler) ListRecords(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "golden.Handler.ListRecords")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	after := int64(0)
	if raw := c.Query("after"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "after must be a non-negative integer")
			return
		}
		after = parsed
	}
	limit := defaultListLimit
	if raw := c.Query("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxListLimit {
			httpx.WriteError(c, http.StatusBadRequest, "BAD_REQUEST", "limit must be between 1 and 200")
			return
		}
		limit = parsed
	}

	resp, err := h.service.List(ctx, after, limit)
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, resp)
}

func (h *Handler) Recompute(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "golden.Handler.Recompute")
	defer span.End()
	c.Request = c.Request.WithContext(ctx)

	count, err := h.service.RecomputeAll(ctx, h.remerger)
	if err != nil {
		httpx.FailureResponse(c, err)
		return
	}
	httpx.SuccessResponse(c, http.StatusOK, gin.H{"recomputed": count})
}
