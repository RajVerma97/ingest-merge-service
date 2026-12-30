package config

import (
	"reflect"
	"testing"
	"time"
)

func TestLoadParsesDurationsAndLoggerConfig(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	t.Setenv("SERVER_SHUTDOWN_TIMEOUT", "12s")
	t.Setenv("DB_TIMEOUT", "3s")
	t.Setenv("DB_MAX_CONNS", "25")
	t.Setenv("SOURCE_HTTP_TIMEOUT", "4s")
	t.Setenv("SOURCE_MAX_RETRIES", "5")
	t.Setenv("SOURCE_RETRY_BACKOFF", "50ms")
	t.Setenv("MAX_PAGES_PER_RUN", "20")
	t.Setenv("SOURCE_PAGE_LIMIT", "25")
	t.Setenv("SOURCE_PRIORITIES", "alpha:10, beta:20, broken, :5")
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("LOG_FORMAT", "console")

	cfg := Load()
	if cfg.Environment != "development" {
		t.Fatalf("environment = %q", cfg.Environment)
	}
	if cfg.Server.ShutdownTimeout != 12*time.Second {
		t.Fatalf("shutdown timeout = %v", cfg.Server.ShutdownTimeout)
	}
	if cfg.Database.Timeout != 3*time.Second {
		t.Fatalf("db timeout = %v", cfg.Database.Timeout)
	}
	if cfg.Database.MaxConns != 25 {
		t.Fatalf("db max conns = %d", cfg.Database.MaxConns)
	}
	if cfg.Logger.LogLevel != "debug" || cfg.Logger.Format != "console" {
		t.Fatalf("logger config = %+v", cfg.Logger)
	}
	in := cfg.Ingest
	if in.HTTPTimeout != 4*time.Second || in.MaxRetries != 5 ||
		in.RetryBackoff != 50*time.Millisecond || in.MaxPages != 20 || in.PageLimit != 25 {
		t.Fatalf("ingest config = %+v", in)
	}
	want := map[string]int{"alpha": 10, "beta": 20}
	if !reflect.DeepEqual(in.SourcePriority, want) {
		t.Fatalf("source priority = %#v", in.SourcePriority)
	}
}

func TestDatabaseURLOverride(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://u:p@managed.example:5432/prod?sslmode=require")
	cfg := Load()
	if got, want := cfg.Database.URL(), "postgres://u:p@managed.example:5432/prod?sslmode=require"; got != want {
		t.Fatalf("URL() = %q, want %q", got, want)
	}
	if got, want := cfg.Database.RedactedDatabaseURL(), "postgres://u:xxxxx@managed.example:5432/prod?sslmode=require"; got != want {
		t.Fatalf("RedactedDatabaseURL() = %q, want %q", got, want)
	}
}

func TestDatabaseURLFromParts(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DB_HOST", "localhost")
	t.Setenv("DB_PORT", "54322")
	t.Setenv("DB_USER", "postgres")
	t.Setenv("DB_PASSWORD", "secret")
	t.Setenv("DB_NAME", "app")
	t.Setenv("DB_SSLMODE", "disable")
	cfg := Load()
	if got, want := cfg.Database.URL(), "postgres://postgres:secret@localhost:54322/app?sslmode=disable"; got != want {
		t.Fatalf("URL() = %q, want %q", got, want)
	}
}

func TestParsePriorities(t *testing.T) {
	got := parsePriorities(" a:1 , b:2 ")
	want := map[string]int{"a": 1, "b": 2}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsePriorities = %#v", got)
	}
	if got := parsePriorities(""); len(got) != 0 {
		t.Fatalf("empty = %#v", got)
	}
}

func TestLoadTracingConfig(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "billing-api")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://collector:4318")
	t.Setenv("OTEL_TRACES_SAMPLER_ARG", "0.25")
	t.Setenv("OTEL_SDK_DISABLED", "false")

	cfg := Load().Tracing
	if cfg.ServiceName != "billing-api" || cfg.OTLPEndpoint != "http://collector:4318" ||
		cfg.SampleRatio != 0.25 || cfg.Disabled {
		t.Fatalf("tracing config = %+v", cfg)
	}

	// The traces-specific endpoint takes precedence over the generic one.
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "http://traces:4318")
	t.Setenv("OTEL_SDK_DISABLED", "true")
	cfg = Load().Tracing
	if cfg.OTLPEndpoint != "http://traces:4318" || !cfg.Disabled {
		t.Fatalf("tracing config precedence = %+v", cfg)
	}
}
