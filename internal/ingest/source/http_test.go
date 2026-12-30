package source

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RajVerma97/golang-boilerplate/internal/tracing"
)

func TestFetchPageRetriesTransientErrorsAndPassesCursor(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("cursor") != "page-2" {
			t.Errorf("cursor = %q, want page-2", r.URL.Query().Get("cursor"))
		}
		if r.URL.Query().Get("limit") != "25" {
			t.Errorf("limit = %q, want 25", r.URL.Query().Get("limit"))
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	c := NewHTTPClient(2*time.Second, time.Millisecond, 2)
	body, err := c.FetchPage(context.Background(), srv.URL, "page-2", 25)
	if err != nil {
		t.Fatalf("FetchPage: %v", err)
	}
	if string(body) != `{"items":[]}` {
		t.Fatalf("body = %q", body)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls = %d, want 2 (one retry)", got)
	}
}

func TestFetchPageDoesNotRetryClientErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`sensitive body that must not leak`))
	}))
	defer srv.Close()

	c := NewHTTPClient(2*time.Second, time.Millisecond, 3)
	_, err := c.FetchPage(context.Background(), srv.URL, "", 0)
	if err == nil {
		t.Fatal("expected error for 404")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
	if contains(err.Error(), "sensitive") {
		t.Fatalf("error leaked response body: %v", err)
	}
}

func TestFetchPageGivesUpAfterRetries(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	c := NewHTTPClient(2*time.Second, time.Millisecond, 2)
	if _, err := c.FetchPage(context.Background(), srv.URL, "", 0); err == nil {
		t.Fatal("expected error after retries exhausted")
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("calls = %d, want 3 (1 initial + 2 retries)", got)
	}
}

func TestFetchPagePropagatesTraceparent(t *testing.T) {
	shutdown, err := tracing.Init(context.Background(), tracing.Config{ServiceName: "test", SampleRatio: 1})
	if err != nil {
		t.Fatalf("tracing.Init: %v", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	ctx, span := tracing.Tracer().Start(context.Background(), "test-parent")
	defer span.End()

	var gotHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("traceparent")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	c := NewHTTPClient(2*time.Second, time.Millisecond, 0)
	if _, err := c.FetchPage(ctx, srv.URL, "", 0); err != nil {
		t.Fatalf("FetchPage: %v", err)
	}
	// The span started above gets a random trace id; the outbound header must
	// continue that same trace with a fresh child span.
	if gotHeader == "" || !strings.HasPrefix(gotHeader, "00-"+tracing.TraceID(ctx)+"-") {
		t.Fatalf("traceparent = %q, want trace %s", gotHeader, tracing.TraceID(ctx))
	}
}

func TestReadFileRejectsMissingFile(t *testing.T) {
	if _, err := ReadFile("/definitely/not/here.json"); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
