package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubPinger struct { err error }
func (s stubPinger) Ping(context.Context) error { return s.err }

func TestHealthz(t *testing.T) {
	srv := NewServer(stubPinger{})
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK { t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK) }
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") { t.Fatalf("Content-Type = %q", ct) }
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" { t.Fatalf("nosniff = %q", got) }
	if got := rec.Header().Get("Cache-Control"); got != "no-store" { t.Fatalf("Cache-Control = %q", got) }
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil { t.Fatal(err) }
	if body["status"] != "ok" { t.Fatalf("status body = %q", body["status"]) }
}

func TestReadyz(t *testing.T) {
	tests := []struct { name string; pinger Pinger; wantCode int; wantStatus string }{
		{"ready", stubPinger{}, http.StatusOK, "ready"},
		{"ping error", stubPinger{errors.New("connection refused")}, http.StatusServiceUnavailable, "not_ready"},
		{"nil pinger", nil, http.StatusServiceUnavailable, "not_ready"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			NewServer(tc.pinger).Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			if rec.Code != tc.wantCode { t.Fatalf("status = %d, want %d", rec.Code, tc.wantCode) }
			var body map[string]string
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil { t.Fatal(err) }
			if body["status"] != tc.wantStatus { t.Fatalf("body status = %q, want %q", body["status"], tc.wantStatus) }
		})
	}
}

func TestMuxErrorsAreJSONAndHardened(t *testing.T) {
	for _, tc := range []struct { method, path, code string; status int }{
		{http.MethodGet, "/does-not-exist", "not_found", http.StatusNotFound},
		{http.MethodPost, "/healthz", "method_not_allowed", http.StatusMethodNotAllowed},
	} {
		rec := httptest.NewRecorder()
		NewServer(stubPinger{}).Handler.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status { t.Fatalf("%s %s status = %d", tc.method, tc.path, rec.Code) }
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Cache-Control") != "no-store" { t.Fatalf("missing security headers: %v", rec.Header()) }
		var body errorEnvelope
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil { t.Fatal(err) }
		if body.Error.Code != tc.code { t.Fatalf("code = %q, want %q", body.Error.Code, tc.code) }
	}
}

func TestDecodeJSON(t *testing.T) {
	type payload struct { Name string `json:"name"` }
	tests := []struct { name, contentType, body string; limit int64; want int }{
		{"valid", "application/json", `{"name":"ok"}`, 100, 0},
		{"oversized", "application/json", `{"name":"a very long value"}`, 8, http.StatusRequestEntityTooLarge},
		{"wrong content type", "text/plain", `{"name":"ok"}`, 100, http.StatusUnsupportedMediaType},
		{"unknown field", "application/json", `{"other":"x"}`, 100, http.StatusBadRequest},
		{"malformed", "application/json", `{"name":`, 100, http.StatusBadRequest},
		{"trailing token", "application/json", `{"name":"ok"} {"name":"bad"}`, 100, http.StatusBadRequest},
		{"trailing junk", "application/json", `{"name":"ok"} garbage`, 100, http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			rec := httptest.NewRecorder()
			var dst payload
			err := DecodeJSON(rec, req, tc.limit, &dst)
			if tc.want == 0 {
				if err != nil { t.Fatalf("DecodeJSON error: %v", err) }
				if dst.Name != "ok" { t.Fatalf("decoded name = %q", dst.Name) }
			} else if err == nil || rec.Code != tc.want { t.Fatalf("error=%v status=%d want=%d", err, rec.Code, tc.want) }
		})
	}
}

func TestPanicRecoverySanitizesResponse(t *testing.T) {
	handler := securityHeaders(recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("database password=hunter2")
	})))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError { t.Fatalf("status = %d", rec.Code) }
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Cache-Control") != "no-store" { t.Fatal("missing security headers") }
	if strings.Contains(rec.Body.String(), "hunter2") || strings.Contains(rec.Body.String(), "database") { t.Fatalf("panic leaked: %s", rec.Body.String()) }
	if !strings.Contains(rec.Body.String(), "internal_error") { t.Fatalf("missing error envelope: %s", rec.Body.String()) }
}

func TestRequestIDMiddleware(t *testing.T) {
	for _, tc := range []struct { input, want string }{
		{"req-123_abc.456:789", "req-123_abc.456:789"}, {"", ""}, {strings.Repeat("a", 129), ""}, {strings.Repeat("a", 128), strings.Repeat("a", 128)}, {"bad id; drop", ""}, {"req-é", ""},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		if tc.input != "" { req.Header.Set("X-Request-ID", tc.input) }
		NewServer(stubPinger{}).Handler.ServeHTTP(rec, req)
		if got := rec.Header().Get("X-Request-ID"); got != tc.want { t.Fatalf("X-Request-ID = %q, want %q", got, tc.want) }
	}
}
