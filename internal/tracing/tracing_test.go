package tracing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
)

func TestExtractAndInjectPreserveTraceContext(t *testing.T) {
	shutdown, err := Init(context.Background(), Config{ServiceName: "test", SampleRatio: 1})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	const wantTrace = "4bf92f3577b34da6a3ce929d0e0e4736"
	parent := http.Header{}
	parent.Set("traceparent", "00-"+wantTrace+"-00f067aa0ba902b7-01")

	extracted := Extract(context.Background(), parent)
	ctx, span := Tracer().Start(extracted, "test-op")
	defer span.End()

	if got := TraceID(ctx); got != wantTrace {
		t.Fatalf("TraceID = %q, want %q", got, wantTrace)
	}
	if SpanID(ctx) == "" {
		t.Fatal("SpanID is empty for a recording span")
	}

	out := http.Header{}
	Inject(ctx, out)
	tp := out.Get("traceparent")
	if !strings.HasPrefix(tp, "00-"+wantTrace+"-") || !strings.HasSuffix(tp, "-01") {
		t.Fatalf("injected traceparent = %q", tp)
	}
	if tp == parent.Get("traceparent") {
		t.Fatal("injected traceparent reused the parent span id instead of a child span")
	}
}

func TestInitExportsSpansToOTLPEndpoint(t *testing.T) {
	var got atomic.Int32
	var path atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		got.Add(1)
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	shutdown, err := Init(context.Background(), Config{
		ServiceName: "test-export",
		Endpoint:    srv.URL,
		SampleRatio: 1,
	})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}

	_, span := Tracer().Start(context.Background(), "exported-op")
	span.End()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if got.Load() == 0 {
		t.Fatal("OTLP exporter sent no requests to the configured endpoint")
	}
	if p, _ := path.Load().(string); p != "/v1/traces" {
		t.Fatalf("OTLP export path = %q, want /v1/traces", p)
	}
}

func TestDisabledTracingIsNoop(t *testing.T) {
	shutdown, err := Init(context.Background(), Config{Disabled: true})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	ctx, span := Tracer().Start(context.Background(), "noop-op")
	defer span.End()
	if TraceID(ctx) != "" || SpanID(ctx) != "" {
		t.Fatalf("disabled tracing produced ids: trace=%q span=%q", TraceID(ctx), SpanID(ctx))
	}
}

func TestZeroSampleRatioDropsSpans(t *testing.T) {
	shutdown, err := Init(context.Background(), Config{ServiceName: "test", SampleRatio: 0})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	_, span := Tracer().Start(context.Background(), "unsampled-op")
	defer span.End()
	if span.SpanContext().IsSampled() || span.IsRecording() {
		t.Fatalf("0 ratio should not sample new traces: %+v", span.SpanContext())
	}
}

func TestTraceIDOnEmptyContextIsEmpty(t *testing.T) {
	if TraceID(context.Background()) != "" || TraceID(nil) != "" {
		t.Fatal("empty context must not produce a trace id")
	}
	var sc trace.SpanContext
	if sc.IsValid() {
		t.Fatal("sanity check failed")
	}
}
