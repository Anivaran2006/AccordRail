package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestRateLimiterBurstRefillAndHeaders(t *testing.T) {
	now := time.Unix(1700000000, 0)
	rl := NewRateLimiter(RateLimitConfig{
		RPS:        2,
		Burst:      2,
		MaxEntries: 16,
		Now:        func() time.Time { return now },
	})

	handler := rl.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	doReq := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/items", nil)
		req.RemoteAddr = "203.0.113.10:12345"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	if got := doReq().Code; got != http.StatusOK {
		t.Fatalf("first burst request: got %d, want 200", got)
	}
	if got := doReq().Code; got != http.StatusOK {
		t.Fatalf("second burst request: got %d, want 200", got)
	}

	limited := doReq()
	if limited.Code != http.StatusTooManyRequests {
		t.Fatalf("third request: got %d, want 429", limited.Code)
	}
	ra, err := strconv.Atoi(limited.Header().Get("Retry-After"))
	if err != nil || ra < 1 {
		t.Fatalf("expected positive integer Retry-After, got %q", limited.Header().Get("Retry-After"))
	}
	var env ErrorResponse
	if err := json.Unmarshal(limited.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON error envelope: %v", err)
	}
	if env.Error.Code != "rate_limited" {
		t.Fatalf("got error code %q, want rate_limited", env.Error.Code)
	}

	// Advance clock by 500ms at 2 RPS -> 1 token refilled.
	now = now.Add(500 * time.Millisecond)
	if got := doReq().Code; got != http.StatusOK {
		t.Fatalf("after refill: got %d, want 200", got)
	}
}

func TestRateLimiterLRUBoundedMemory(t *testing.T) {
	rl := NewRateLimiter(RateLimitConfig{
		RPS:        10,
		Burst:      1,
		MaxEntries: 128,
	})
	for i := 0; i < 10_000; i++ {
		rl.Allow(fmt.Sprintf("client-%d", i))
	}
	if got := rl.Len(); got > 128 {
		t.Fatalf("tracked entries exceeded maxEntries: got %d, want <= 128", got)
	}
}

func TestClientIPIgnoresSpoofedXFF(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.5:4321"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")

	if got := ClientIP(req, nil); got != "198.51.100.5" {
		t.Fatalf("untrusted XFF should be ignored: got %q", got)
	}

	trusted := []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
	if got := ClientIP(req, trusted); got != "1.2.3.4" {
		t.Fatalf("trusted proxy XFF should be honored: got %q", got)
	}
}

func TestInFlightSheddingAndProbeExemption(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})

	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(entered)
			<-release
		}
		w.WriteHeader(http.StatusOK)
	})
	handler := InFlightMiddleware(1, 0)(base)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		req := httptest.NewRequest(http.MethodGet, "/slow", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
	}()

	<-entered

	// Second non-probe request must be shed with 503.
	shedReq := httptest.NewRequest(http.MethodGet, "/api/v1/work", nil)
	shedRec := httptest.NewRecorder()
	handler.ServeHTTP(shedRec, shedReq)
	if shedRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("saturated request: got %d, want 503", shedRec.Code)
	}
	if shedRec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 503")
	}

	// Probes must stay exempt.
	for _, probe := range []string{"/healthz", "/readyz"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, probe, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("probe %s: got %d, want 200", probe, rec.Code)
		}
	}

	close(release)
	wg.Wait()
}

func TestRateLimiterConcurrentStress(t *testing.T) {
	rl := NewRateLimiter(RateLimitConfig{
		RPS:        100,
		Burst:      10,
		MaxEntries: 64,
	})
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				rl.Allow(fmt.Sprintf("tenant-%d", (id+i)%128))
			}
		}(g)
	}
	wg.Wait()
	if rl.Len() > 64 {
		t.Fatalf("bounded memory violated: got %d", rl.Len())
	}
}
