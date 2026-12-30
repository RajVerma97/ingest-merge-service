package bootstrap

import (
	"github.com/RajVerma97/golang-boilerplate/internal/golden"
	"github.com/RajVerma97/golang-boilerplate/internal/ingest"
	"github.com/RajVerma97/golang-boilerplate/internal/metrics"
	"github.com/gin-gonic/gin"
)

func (a *App) registerRoutes(router *gin.Engine) {
	handlers := a.initHandlers()

	router.GET("/health", a.health)
	router.GET("/metrics", gin.WrapH(metrics.Handler()))
	ingest.RegisterRoutes(router, handlers.Ingest)
	golden.RegisterRoutes(router, handlers.Golden)
}
