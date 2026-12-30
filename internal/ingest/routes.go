package ingest

import "github.com/gin-gonic/gin"

func RegisterRoutes(r gin.IRouter, h *Handler) {
	r.POST("/ingest/runs", h.CreateRun)
	r.GET("/ingest/runs/:id", h.GetRun)
	r.POST("/ingest/runs/:id/resume", h.ResumeRun)
}
