package golden

import "github.com/gin-gonic/gin"

func RegisterRoutes(r gin.IRouter, h *Handler) {
	r.GET("/golden", h.ListRecords)
	r.GET("/golden/:id", h.GetRecord)
	r.POST("/golden/remerge", h.Recompute)
}
