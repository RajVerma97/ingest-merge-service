// Package metrics exposes the process-local Prometheus collectors.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Registry is process-local and served on /metrics.
var Registry = prometheus.NewRegistry()

func init() {
	// Go runtime (goroutines, heap, GC) and process (CPU, RSS, fds) metrics.
	Registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
}

// Fixed, low-cardinality label values used across the metrics.
const (
	RouteUnmatched = "unmatched"

	IngestOutcomeCompleted = "completed"
	IngestOutcomeFailed    = "failed"

	SourceOutcomeSuccess = "success"
	SourceOutcomeRetry   = "retry"
	SourceOutcomeError   = "error"

	IdempotencyOutcomeNew      = "new"
	IdempotencyOutcomeReplayed = "replayed"
	IdempotencyOutcomeConflict = "conflict"
)

var (
	HTTPRequestsTotal = promauto.With(Registry).NewCounterVec(prometheus.CounterOpts{
		Namespace: "app",
		Name:      "http_requests_total",
		Help:      "HTTP requests handled, by method, route and status.",
	}, []string{"method", "route", "status"})

	HTTPRequestDuration = promauto.With(Registry).NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "app",
		Name:      "http_request_duration_seconds",
		Help:      "HTTP request latency in seconds.",
		Buckets:   prometheus.DefBuckets,
	}, []string{"method", "route"})

	HTTPRequestsInFlight = promauto.With(Registry).NewGauge(prometheus.GaugeOpts{
		Namespace: "app",
		Name:      "http_requests_in_flight",
		Help:      "HTTP requests currently being served.",
	})

	IngestRunsTotal = promauto.With(Registry).NewCounterVec(prometheus.CounterOpts{
		Namespace: "app",
		Name:      "ingest_runs_total",
		Help:      "Ingest runs that reached a terminal state, by outcome.",
	}, []string{"outcome"})

	IngestRunDuration = promauto.With(Registry).NewHistogram(prometheus.HistogramOpts{
		Namespace: "app",
		Name:      "ingest_run_duration_seconds",
		Help:      "Wall-clock duration of ingest runs that reached a terminal state.",
		Buckets:   prometheus.DefBuckets,
	})

	IngestPagesFetchedTotal = promauto.With(Registry).NewCounter(prometheus.CounterOpts{
		Namespace: "app",
		Name:      "ingest_pages_fetched_total",
		Help:      "Source pages committed across ingest runs.",
	})

	IngestRecordsLandedTotal = promauto.With(Registry).NewCounter(prometheus.CounterOpts{
		Namespace: "app",
		Name:      "ingest_records_landed_total",
		Help:      "Raw records newly landed across ingest runs.",
	})

	IngestRecordsRejectedTotal = promauto.With(Registry).NewCounter(prometheus.CounterOpts{
		Namespace: "app",
		Name:      "ingest_records_rejected_total",
		Help:      "Records rejected during ingest (invalid or unmappable).",
	})

	SourceFetchAttemptsTotal = promauto.With(Registry).NewCounterVec(prometheus.CounterOpts{
		Namespace: "app",
		Name:      "source_fetch_attempts_total",
		Help:      "Source page fetch attempts, by outcome (success, retry, error).",
	}, []string{"outcome"})

	SourceFetchDuration = promauto.With(Registry).NewHistogram(prometheus.HistogramOpts{
		Namespace: "app",
		Name:      "source_fetch_duration_seconds",
		Help:      "Duration of a single source page fetch attempt in seconds.",
		Buckets:   prometheus.DefBuckets,
	})

	IdempotencyOutcomesTotal = promauto.With(Registry).NewCounterVec(prometheus.CounterOpts{
		Namespace: "app",
		Name:      "idempotency_outcomes_total",
		Help:      "Idempotency key claims by outcome (new, replayed, conflict).",
	}, []string{"outcome"})
)

// Handler returns the Prometheus HTTP handler for Registry.
func Handler() http.Handler {
	return promhttp.HandlerFor(Registry, promhttp.HandlerOpts{
		Timeout: 5 * time.Second,
	})
}
