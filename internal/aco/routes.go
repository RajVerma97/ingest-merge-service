package aco

import "github.com/gin-gonic/gin"

// RegisterRoutes mounts the tenant-scoped ingest and golden-member API.
func RegisterRoutes(router *gin.Engine, h *Handler) {
	v1 := router.Group("/v1")
	v1.POST("/ingest/members", h.IngestMembers)
	v1.POST("/ingest/claims", h.IngestClaims)
	v1.GET("/runs/:id", h.GetRun)

	v1.GET("/members", h.ListMembers)
	v1.GET("/members/:mbr_id", h.GetMember)
	v1.POST("/outcomes", h.LogOutcome)
	v1.POST("/members/:mbr_id/outcomes", h.LogOutcome)
	v1.GET("/worklist", h.Worklist)
	v1.GET("/care-managers", h.CareManagers)

	v1.GET("/admin/status", h.AdminStatus)
	v1.GET("/admin", h.AdminView)
	router.GET("/admin", h.AdminView)
	router.GET("/", h.Home)
	router.GET("/ready", h.Ready)
}
