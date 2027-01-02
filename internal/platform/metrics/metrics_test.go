package metrics

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRegistryExposeFormatAndCumulativeHistogram(t *testing.T) {
	reg := NewRegistry()

	reg.RecordHTTPRequest("GET", "/healthz", http.StatusOK, 4*time.Millisecond)
	reg.RecordHTTPRequest("GET", "/healthz", http.StatusOK, 20*time.Millisecond)
	reg.RecordHTTPRequest("GET", "/healthz", http.StatusOK, 15*time.Second)

	reg.AddOutboxClaimed(3)
	reg.IncOutboxClaimErrors()
	reg.IncOutboxInFlight()
	reg.RecordOutboxOutcome(OutcomeSucceeded, 8*time.Millisecond)
	reg.DecOutboxInFlight()

	out := reg.Expose()

	wantSnippets := []string{
		"# HELP accordrail_http_requests_total",
		"# TYPE accordrail_http_requests_total counter",
		`accordrail_http_requests_total{method="GET",route="/healthz",status_class="2xx"} 3`,
		"# TYPE accordrail_http_request_duration_seconds histogram",
		// 4ms <= 0.005 (1); 20ms <= 0.025 (2 cumulative); 15s > 10 (+Inf = 3)
		`accordrail_http_request_duration_seconds_bucket{method="GET",route="/healthz",status_class="2xx",le="0.005"} 1`,
		`accordrail_http_request_duration_seconds_bucket{method="GET",route="/healthz",status_class="2xx",le="0.01"} 1`,
		`accordrail_http_request_duration_seconds_bucket{method="GET",route="/healthz",status_class="2xx",le="0.025"} 2`,
		`accordrail_http_request_duration_seconds_bucket{method="GET",route="/healthz",status_class="2xx",le="10"} 2`,
		`accordrail_http_request_duration_seconds_bucket{method="GET",route="/healthz",status_class="2xx",le="+Inf"} 3`,
		`accordrail_http_request_duration_seconds_sum{method="GET",route="/healthz",status_class="2xx"} 15.024`,
		`accordrail_http_request_duration_seconds_count{method="GET",route="/healthz",status_class="2xx"} 3`,
		"# TYPE accordrail_outbox_events_claimed_total counter",
		"accordrail_outbox_events_claimed_total 3",
		"# TYPE accordrail_outbox_claim_errors_total counter",
		"accordrail_outbox_claim_errors_total 1",
		"# TYPE accordrail_outbox_events_in_flight gauge",
		"accordrail_outbox_events_in_flight 0",
		`accordrail_outbox_events_processed_total{outcome="succeeded"} 1`,
		`accordrail_outbox_event_processing_duration_seconds_count{outcome="succeeded"} 1`,
	}

	for _, snippet := range wantSnippets {
		if !strings.Contains(out, snippet) {
			t.Errorf("Expose() missing %q\nGot:\n%s", snippet, out)
		}
	}
}

func TestRegistryBoundedCardinality(t *testing.T) {
	reg := NewRegistry()

	forbiddenValues := []string{
		"org-12345",
		"evt-98765",
		"req-abcdef",
		"/api/v1/agreements/550e8400-e29b-41d4-a716-446655440000",
		"CUSTOM_METHOD_UNBOUNDED",
		"boom: secret database password",
	}

	reg.RecordHTTPRequest("CUSTOM_METHOD_UNBOUNDED", "/api/v1/agreements/550e8400-e29b-41d4-a716-446655440000", 999, time.Millisecond)
	reg.RecordOutboxOutcome("boom: secret database password", time.Millisecond)
	reg.RecordOutboxOutcome("org-12345", time.Millisecond)
	reg.RecordOutboxOutcome("evt-98765", time.Millisecond)
	reg.RecordOutboxOutcome("req-abcdef", time.Millisecond)

	out := reg.Expose()

	for _, bad := range forbiddenValues {
		if strings.Contains(out, bad) {
			t.Fatalf("Expose() leaked forbidden/unbounded value %q in:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, `accordrail_http_requests_total{method="OTHER",route="unmatched",status_class="other"} 1`) {
		t.Fatalf("expected normalized HTTP labels in output:\n%s", out)
	}
	if !strings.Contains(out, `accordrail_outbox_events_processed_total{outcome="store_error"} 4`) {
		t.Fatalf("expected normalized outbox outcome in output:\n%s", out)
	}
}

func TestRegistryConcurrentUpdates(t *testing.T) {
	reg := NewRegistry()
	const goroutines = 16
	const iterations = 50

	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				reg.RecordHTTPRequest("GET", "/healthz", http.StatusOK, time.Millisecond)
				reg.AddOutboxClaimed(1)
				reg.IncOutboxInFlight()
				reg.RecordOutboxOutcome(OutcomeSucceeded, 2*time.Millisecond)
				reg.DecOutboxInFlight()
			}
		}()
	}
	wg.Wait()

	out := reg.Expose()
	if !strings.Contains(out, `accordrail_http_requests_total{method="GET",route="/healthz",status_class="2xx"} 800`) {
		t.Fatalf("unexpected concurrent HTTP count in:\n%s", out)
	}
	if !strings.Contains(out, "accordrail_outbox_events_claimed_total 800") {
		t.Fatalf("unexpected concurrent claimed count in:\n%s", out)
	}
	if !strings.Contains(out, "accordrail_outbox_events_in_flight 0") {
		t.Fatalf("expected in-flight gauge to return to 0 in:\n%s", out)
	}
	if !strings.Contains(out, `accordrail_outbox_events_processed_total{outcome="succeeded"} 800`) {
		t.Fatalf("unexpected concurrent processed count in:\n%s", out)
	}
}

func TestNewServerMetricsEndpoint(t *testing.T) {
	reg := NewRegistry()
	reg.AddOutboxClaimed(2)

	srv := NewServer(":0", reg)

	// GET /metrics succeeds with Prometheus 0.0.4 content type.
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get("Content-Type"); got != ContentType {
		t.Fatalf("Content-Type = %q, want %q", got, ContentType)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if !strings.Contains(rec.Body.String(), "accordrail_outbox_events_claimed_total 2") {
		t.Fatalf("GET /metrics body missing outbox claimed metric:\n%s", rec.Body.String())
	}

	// Non-GET/HEAD methods are rejected.
	postReq := httptest.NewRequest(http.MethodPost, "/metrics", nil)
	postRec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics status = %d, want %d", postRec.Code, http.StatusMethodNotAllowed)
	}
}

func TestNilRegistryExposeReturnsEmpty(t *testing.T) {
	var reg *Registry
	if got := reg.Expose(); got != "" {
		t.Fatalf("(*Registry)(nil).Expose() = %q, want empty string", got)
	}
}
