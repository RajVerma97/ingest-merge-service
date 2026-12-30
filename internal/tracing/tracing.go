// Package tracing configures OpenTelemetry tracing for the service.
//
// It is complete but optional-by-endpoint:
//   - W3C trace context (traceparent) is extracted from incoming requests and
//     injected into outbound source fetches.
//   - A span is created for every HTTP request and every source page fetch.
//   - Trace and span IDs are available for structured logs (see TraceID /
//     SpanID and the logger *Ctx helpers).
//   - When an OTLP/HTTP endpoint is configured (OTEL_EXPORTER_OTLP_ENDPOINT or
//     OTEL_EXPORTER_OTLP_TRACES_ENDPOINT), spans are batched and exported to
//     it. Without an endpoint, spans are still sampled and propagate IDs, but
//     nothing leaves the process.
package tracing

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

const TracerName = "golang-boilerplate"

// Config is loaded from OTEL_* environment variables by the config package.
type Config struct {
	ServiceName string
	// Endpoint is the OTLP/HTTP base endpoint, e.g. http://localhost:4318.
	// Empty disables export (spans, trace IDs and propagation still work).
	Endpoint string
	// SampleRatio is 0..1. 1 keeps everything, 0 drops all new traces.
	SampleRatio float64
	// Disabled turns tracing into a no-op (OTEL_SDK_DISABLED=true).
	Disabled bool
}

// Init installs the global W3C propagator and tracer provider. The returned
// function flushes and shuts down the provider; call it on graceful shutdown.
func Init(ctx context.Context, cfg Config) (func(context.Context) error, error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	if cfg.Disabled {
		otel.SetTracerProvider(noop.NewTracerProvider())
		return func(context.Context) error { return nil }, nil
	}

	serviceName := cfg.ServiceName
	if serviceName == "" {
		serviceName = "golang-boilerplate"
	}
	res, err := resource.Merge(
		resource.Default(),
		resource.NewSchemaless(attribute.String("service.name", serviceName)),
	)
	if err != nil {
		return nil, fmt.Errorf("build tracing resource: %w", err)
	}

	opts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler(cfg.SampleRatio)),
	}
	if cfg.Endpoint != "" {
		// otlptracehttp also honours OTEL_EXPORTER_OTLP_HEADERS, timeout,
		// compression and insecure settings from the environment.
		endpoint, err := otlpTracesURL(cfg.Endpoint)
		if err != nil {
			return nil, err
		}
		exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint))
		if err != nil {
			return nil, fmt.Errorf("create otlp trace exporter: %w", err)
		}
		opts = append(opts, sdktrace.WithBatcher(exporter))
	}
	tp := sdktrace.NewTracerProvider(opts...)
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// otlpTracesURL accepts a base collector URL (http://host:4318) or a full
// traces URL and returns the URL ending in /v1/traces.
func otlpTracesURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("invalid OTLP traces endpoint %q", raw)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/v1/traces"
	}
	return u.String(), nil
}

func sampler(ratio float64) sdktrace.Sampler {
	switch {
	case ratio >= 1:
		return sdktrace.ParentBased(sdktrace.AlwaysSample())
	case ratio <= 0:
		return sdktrace.ParentBased(sdktrace.NeverSample())
	default:
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))
	}
}

// Tracer returns the service tracer from the global provider.
func Tracer() trace.Tracer {
	return otel.Tracer(TracerName)
}

// Start begins a named span as a child of the span in ctx. Use it to expose
// handler, service and repository layers as nested spans in a trace.
func Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return Tracer().Start(ctx, name, trace.WithAttributes(attrs...))
}

// Extract reads W3C trace context (traceparent, tracestate, baggage) from
// incoming headers into ctx.
func Extract(ctx context.Context, h http.Header) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, propagation.HeaderCarrier(h))
}

// Inject writes W3C trace context from ctx into outgoing headers.
func Inject(ctx context.Context, h http.Header) {
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(h))
}

// TraceID returns the 32-hex trace ID in ctx, or "" when there is none.
func TraceID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return sc.TraceID().String()
}

// SpanID returns the 16-hex span ID in ctx, or "" when there is none.
func SpanID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return sc.SpanID().String()
}
