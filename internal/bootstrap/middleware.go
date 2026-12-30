package bootstrap

import (
	"fmt"
	"net/http"
	"runtime/debug"

	"github.com/RajVerma97/golang-boilerplate/internal/httpx"
	"github.com/RajVerma97/golang-boilerplate/internal/logger"
	"github.com/RajVerma97/golang-boilerplate/internal/metrics"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// requestContext assigns a request ID (or propagates X-Request-ID) and a W3C
// trace context (or propagates traceparent), exposes both to handlers/logs,
// and returns them in response headers.
func requestContext() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Continue an incoming W3C trace, or start a new one.
		ctx := tracing.Extract(c.Request.Context(), c.Request.Header)
		route := c.FullPath()
		if route == "" {
			route = metrics.RouteUnmatched
		}
		ctx, span := tracing.Tracer().Start(ctx, c.Request.Method+" "+route,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(
				attribute.String("http.request.method", c.Request.Method),
				attribute.String("http.route", route),
			),
		)
		defer func() {
			status := c.Writer.Status()
			span.SetAttributes(attribute.Int("http.response.status_code", status))
			if status >= http.StatusInternalServerError {
				span.SetStatus(codes.Error, http.StatusText(status))
			}
			span.End()
		}()
		c.Request = c.Request.WithContext(ctx)

		id := c.GetHeader("X-Request-ID")
		if id == "" {
			id = uuid.NewString()
		}
		c.Set("request_id", id)
		c.Header("X-Request-ID", id)
		if tid := tracing.TraceID(ctx); tid != "" {
			c.Header("X-Trace-ID", tid)
		}

		c.Next()
	}
}

// recovery converts panics into structured logs and a JSON 500 response.
func recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				panicErr := fmt.Errorf("%v", rec)
				span := trace.SpanFromContext(c.Request.Context())
				span.RecordError(panicErr)
				span.SetStatus(codes.Error, "panic")
				logger.Error("panic recovered", panicErr,
					zap.String("method", c.Request.Method),
					zap.String("route", c.FullPath()),
					zap.String("request_id", c.GetString("request_id")),
					zap.String("trace_id", tracing.TraceID(c.Request.Context())),
					zap.ByteString("stack", debug.Stack()),
				)
				httpx.WriteError(c, http.StatusInternalServerError, "INTERNAL", "internal error")
				c.Abort()
			}
		}()
		c.Next()
	}
}
