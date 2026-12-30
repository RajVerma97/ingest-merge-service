package bootstrap

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
	"github.com/RajVerma97/golang-boilerplate/internal/logger"
	"github.com/RajVerma97/golang-boilerplate/internal/metrics"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func (a *App) Router() *gin.Engine {
	if a.Config.Environment == logger.EnvProduction {
		gin.SetMode(gin.ReleaseMode)
	}

	router := gin.New()
	router.HandleMethodNotAllowed = true
	router.Use(
		requestContext(),
		recovery(),
		requestLogger(),
		metricsMiddleware(),
	)

	// Keep every error response in the JSON envelope, including routing errors.
	router.NoRoute(func(c *gin.Context) {
		httpx.WriteError(c, http.StatusNotFound, "NOT_FOUND", "route not found")
	})
	router.NoMethod(func(c *gin.Context) {
		httpx.WriteError(c, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
	})

	a.registerRoutes(router)
	return router
}

func metricsMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.URL.Path == "/metrics" {
			c.Next()
			return
		}
		start := time.Now()
		metrics.HTTPRequestsInFlight.Inc()
		defer metrics.HTTPRequestsInFlight.Dec()
		c.Next()

		route := c.FullPath()
		if route == "" {
			route = metrics.RouteUnmatched
		}
		method := c.Request.Method
		metrics.HTTPRequestsTotal.WithLabelValues(method, route, strconv.Itoa(c.Writer.Status())).Inc()
		metrics.HTTPRequestDuration.WithLabelValues(method, route).Observe(time.Since(start).Seconds())
	}
}

// requestLogger is deliberately PHI-safe: it logs the route template, never
// the raw path, query string, request body or response body.
func requestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next() // run the handler
		route := c.FullPath()
		if route == "" {
			route = metrics.RouteUnmatched
		}
		logger.Info("request",
			zap.String("method", c.Request.Method),
			zap.String("route", route),
			zap.Int("status", c.Writer.Status()),
			zap.Duration("duration", time.Since(start)),
			zap.String("request_id", c.GetString("request_id")),
			zap.String("trace_id", tracing.TraceID(c.Request.Context())),
		)
	}
}

func (a *App) health(c *gin.Context) {
	ctx, span := tracing.Start(c.Request.Context(), "bootstrap.Handler.Health")
	defer span.End()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	status := http.StatusOK
	body := gin.H{"status": "ok", "postgres": "ok"}
	if err := a.DB.Ping(ctx); err != nil {
		status = http.StatusServiceUnavailable
		body["status"] = "unavailable"
		body["postgres"] = "down"
	}
	c.JSON(status, body)
}
