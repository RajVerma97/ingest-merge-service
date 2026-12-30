package bootstrap

import (
	"github.com/RajVerma97/golang-boilerplate/internal/aco"
	"github.com/RajVerma97/golang-boilerplate/internal/metrics"
	"github.com/gin-gonic/gin"
)

func (a *App) registerRoutes(router *gin.Engine) {
	handlers := a.initHandlers()

	router.GET("/health", a.health)
	router.GET("/metrics", gin.WrapH(metrics.Handler()))
	aco.RegisterRoutes(router, handlers.ACO)
}
