// Package source fetches raw export pages. It only deals with transport
// (HTTP retries, files, size limits); envelope decoding and schema mapping
// live in the ingest package.
package source

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/metrics"
	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// MaxBodyBytes caps a single source response (page or file) so a broken
// source cannot exhaust memory.
const MaxBodyBytes = 10 << 20 // 10 MiB

// HTTPClient fetches paginated source pages over HTTP.
type HTTPClient struct {
	client     *http.Client
	maxRetries int
	backoff    time.Duration
}

func NewHTTPClient(timeout, backoff time.Duration, maxRetries int) *HTTPClient {
	if maxRetries < 0 {
		maxRetries = 0
	}
	return &HTTPClient{
		client:     &http.Client{Timeout: timeout},
		maxRetries: maxRetries,
		backoff:    backoff,
	}
}

// FetchPage requests location with optional cursor and limit query
// parameters. Network errors, 429 and 5xx are retried with exponential
// backoff; other 4xx responses fail immediately. Response bodies are never
// included in returned errors so they cannot leak into logs.
func (c *HTTPClient) FetchPage(ctx context.Context, location, cursor string, limit int) ([]byte, error) {
	u, err := url.Parse(location)
	if err != nil {
		return nil, fmt.Errorf("invalid source url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("invalid source url: unsupported scheme %q", u.Scheme)
	}
	q := u.Query()
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	u.RawQuery = q.Encode()

	var lastErr error
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if attempt > 0 {
			delay := c.backoff << (attempt - 1)
			if err := sleep(ctx, delay); err != nil {
				metrics.SourceFetchAttemptsTotal.WithLabelValues(metrics.SourceOutcomeError).Inc()
				return nil, err
			}
		}
		start := time.Now()
		body, retryable, err := c.fetchOnce(ctx, u.String())
		metrics.SourceFetchDuration.Observe(time.Since(start).Seconds())
		if err == nil {
			metrics.SourceFetchAttemptsTotal.WithLabelValues(metrics.SourceOutcomeSuccess).Inc()
			return body, nil
		}
		lastErr = err
		if !retryable || ctx.Err() != nil {
			metrics.SourceFetchAttemptsTotal.WithLabelValues(metrics.SourceOutcomeError).Inc()
			break
		}
		if attempt < c.maxRetries {
			metrics.SourceFetchAttemptsTotal.WithLabelValues(metrics.SourceOutcomeRetry).Inc()
		} else {
			metrics.SourceFetchAttemptsTotal.WithLabelValues(metrics.SourceOutcomeError).Inc()
		}
	}
	return nil, lastErr
}

func (c *HTTPClient) fetchOnce(ctx context.Context, target string) (body []byte, retryable bool, err error) {
	ctx, span := tracing.Tracer().Start(ctx, "source.fetch",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("http.request.method", http.MethodGet)),
	)
	defer span.End()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		span.RecordError(err)
		return nil, false, fmt.Errorf("build source request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	tracing.Inject(ctx, req.Header)

	resp, err := c.client.Do(req)
	if err != nil {
		span.RecordError(err)
		return nil, true, fmt.Errorf("fetch source page: %w", err)
	}
	defer resp.Body.Close()
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	if resp.StatusCode != http.StatusOK {
		span.SetStatus(codes.Error, fmt.Sprintf("source returned status %d", resp.StatusCode))
	}

	limited := io.LimitReader(resp.Body, MaxBodyBytes+1)
	b, err := io.ReadAll(limited)
	if err != nil {
		return nil, true, fmt.Errorf("read source page: %w", err)
	}
	if int64(len(b)) > MaxBodyBytes {
		return nil, false, fmt.Errorf("source page exceeds %d bytes", MaxBodyBytes)
	}

	switch {
	case resp.StatusCode == http.StatusOK:
		return b, false, nil
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return nil, true, fmt.Errorf("source returned status %d", resp.StatusCode)
	default:
		return nil, false, fmt.Errorf("source returned status %d", resp.StatusCode)
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
