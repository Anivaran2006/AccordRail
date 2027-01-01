package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Raizeo/AccordRail/internal/platform/logging"
)

type stubPinger struct {
	err error
}

func (s stubPinger) Ping(context.Context) error {
	return s.err
}

func TestHealthz(t *testing.T) {
	srv := NewServer(stubPinger{})
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	srv.Handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json prefix", ct)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	var body map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["status"] != "ok" {
		t.Fatalf("status = %q, want ok", body["status"])
	}
}

func TestReadyz(t *testing.T) {
	tests := []struct {
		name       string
		pinger     Pinger
		wantCode   int
		wantStatus string
	}{
		{name: "ready", pinger: stubPinger{}, wantCode: http.StatusOK, wantStatus: "ready"},
		{name: "ping error", pinger: stubPinger{err: errors.New("connection refused")}, wantCode: http.StatusServiceUnavailable, wantStatus: "not_ready"},
		{name: "nil pinger", pinger: nil, wantCode: http.StatusServiceUnavailable, wantStatus: "not_ready"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := NewServer(tc.pinger)
			req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
			rec := httptest.NewRecorder()

			srv.Handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("GET /readyz status = %d, want %d", rec.Code, tc.wantCode)
			}
			var body map[string]string
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if body["status"] != tc.wantStatus {
				t.Fatalf("body status = %q, want %q", body["status"], tc.wantStatus)
			}
		})
	}
}

func TestRequestIDMiddleware(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		wantID string
	}{
		{name: "valid correlation id", input: "req-123_abc.456:789", wantID: "req-123_abc.456:789"},
		{name: "empty header", input: "", wantID: ""},
		{name: "too long", input: strings.Repeat("a", 129), wantID: ""},
		{name: "max length", input: strings.Repeat("a", 128), wantID: strings.Repeat("a", 128)},
		{name: "rejects spaces and punctuation", input: "bad id; drop", wantID: ""},
		{name: "rejects non-ascii", input: "req-é", wantID: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := NewServer(stubPinger{})
			req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			if tc.input != "" {
				req.Header.Set("X-Request-ID", tc.input)
			}
			rec := httptest.NewRecorder()

			srv.Handler.ServeHTTP(rec, req)

			if got := rec.Header().Get("X-Request-ID"); got != tc.wantID {
				t.Fatalf("X-Request-ID = %q, want %q", got, tc.wantID)
			}
		})
	}
}

func assertSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	want := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'",
		"Cache-Control":           "no-store",
	}
	for k, v := range want {
		if got := h.Get(k); got != v {
			t.Fatalf("header %s = %q, want %q", k, got, v)
		}
	}
}

func decodeErrorBody(t *testing.T, rec *httptest.ResponseRecorder) ErrorResponse {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json prefix", ct)
	}
	var resp ErrorResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode error envelope: %v (body=%q)", err, rec.Body.String())
	}
	return resp
}

func TestSecurityHeadersOnAllResponses(t *testing.T) {
	var logBuf bytes.Buffer
	logger := logging.NewWithWriter(&logBuf, "error")
	srv := newServer(stubPinger{}, logger)

	cases := []struct {
		name   string
		method string
		path   string
		want   int
	}{
		{name: "healthz 200", method: http.MethodGet, path: "/healthz", want: http.StatusOK},
		{name: "readyz 200", method: http.MethodGet, path: "/readyz", want: http.StatusOK},
		{name: "not found 404", method: http.MethodGet, path: "/missing", want: http.StatusNotFound},
		{name: "method not allowed 405", method: http.MethodPost, path: "/healthz", want: http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			rec := httptest.NewRecorder()
			srv.Handler.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s %s status = %d, want %d", tc.method, tc.path, rec.Code, tc.want)
			}
			assertSecurityHeaders(t, rec.Header())
		})
	}
}

func TestNotFoundAndMethodNotAllowedJSON(t *testing.T) {
	srv := NewServer(stubPinger{})

	t.Run("404 JSON", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/does-not-exist", nil)
		req.Header.Set("X-Request-ID", "req-404-abc")
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		assertSecurityHeaders(t, rec.Header())
		resp := decodeErrorBody(t, rec)
		if resp.Error.Code != "not_found" || resp.Error.Message == "" || resp.Error.RequestID != "req-404-abc" {
			t.Fatalf("error body = %+v, want not_found with request_id req-404-abc", resp)
		}
	})

	t.Run("404 omits request_id when absent or invalid", func(t *testing.T) {
		for _, id := range []string{"", "bad id; drop"} {
			req := httptest.NewRequest(http.MethodGet, "/does-not-exist", nil)
			if id != "" {
				req.Header.Set("X-Request-ID", id)
			}
			rec := httptest.NewRecorder()
			srv.Handler.ServeHTTP(rec, req)

			var raw map[string]map[string]any
			if err := json.NewDecoder(rec.Body).Decode(&raw); err != nil {
				t.Fatalf("decode raw error body: %v", err)
			}
			if _, exists := raw["error"]["request_id"]; exists {
				t.Fatalf("expected request_id omitted for input %q, got %v", id, raw["error"]["request_id"])
			}
		}
	})

	t.Run("405 JSON preserves Allow", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
		req.Header.Set("X-Request-ID", "req-405-xyz")
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 405", rec.Code)
		}
		assertSecurityHeaders(t, rec.Header())
		if allow := rec.Header().Get("Allow"); !strings.Contains(allow, http.MethodGet) {
			t.Fatalf("Allow header = %q, want to include GET", allow)
		}
		resp := decodeErrorBody(t, rec)
		if resp.Error.Code != "method_not_allowed" || resp.Error.Message == "" || resp.Error.RequestID != "req-405-xyz" {
			t.Fatalf("error body = %+v, want method_not_allowed with request_id req-405-xyz", resp)
		}
	})

	t.Run("handler JSON 404 passes through", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /custom", func(w http.ResponseWriter, r *http.Request) {
			WriteError(w, r, http.StatusNotFound, "agreement_not_found", "agreement does not exist")
		})
		handler := securityHeaders(interceptMuxErrors(mux))

		req := httptest.NewRequest(http.MethodGet, "/custom", nil)
		req.Header.Set("X-Request-ID", "req-custom-1")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		resp := decodeErrorBody(t, rec)
		if resp.Error.Code != "agreement_not_found" || resp.Error.Message != "agreement does not exist" || resp.Error.RequestID != "req-custom-1" {
			t.Fatalf("error body = %+v, want custom handler JSON with request_id", resp)
		}
	})
}

func TestRecoverPanic(t *testing.T) {
	t.Run("recovers panic, redacts log, returns safe 500", func(t *testing.T) {
		var buf bytes.Buffer
		logger := logging.NewWithWriter(&buf, "error")
		h := securityHeaders(recoverPanic(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("boom postgres://user:topsecret@db:5432/app")
		})))

		req := httptest.NewRequest(http.MethodGet, "/boom", nil)
		req.Header.Set("X-Request-ID", "req-panic-500")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		assertSecurityHeaders(t, rec.Header())
		if strings.Contains(rec.Body.String(), "topsecret") || strings.Contains(rec.Body.String(), "boom") {
			t.Fatalf("response leaked panic details: %s", rec.Body.String())
		}
		resp := decodeErrorBody(t, rec)
		if resp.Error.Code != "internal_error" || resp.Error.RequestID != "req-panic-500" {
			t.Fatalf("error body = %+v, want internal_error with request_id req-panic-500", resp)
		}
		logged := buf.String()
		if strings.Contains(logged, "topsecret") || !strings.Contains(logged, logging.Redacted) {
			t.Fatalf("panic log not redacted properly: %s", logged)
		}
	})

	t.Run("re-panics http.ErrAbortHandler", func(t *testing.T) {
		var buf bytes.Buffer
		logger := logging.NewWithWriter(&buf, "error")
		h := recoverPanic(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}))

		defer func() {
			if rec := recover(); rec != http.ErrAbortHandler {
				t.Fatalf("recovered %v, want http.ErrAbortHandler", rec)
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
	})

	t.Run("does not overwrite already-written response", func(t *testing.T) {
		var buf bytes.Buffer
		logger := logging.NewWithWriter(&buf, "error")
		h := recoverPanic(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			panic("late panic")
		}))

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/late", nil))
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (must not overwrite written status)", rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("body = %q, want empty", rec.Body.String())
		}
	})
}

func TestDecodeJSON(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}

	tests := []struct {
		name        string
		contentType string
		body        string
		maxBytes    int64
		wantStatus  int
		wantCode    string
	}{
		{name: "valid", contentType: "application/json; charset=utf-8", body: `{"name":"ok"}`, wantStatus: 0},
		{name: "missing content-type", contentType: "", body: `{"name":"ok"}`, wantStatus: http.StatusUnsupportedMediaType, wantCode: "unsupported_media_type"},
		{name: "text/plain", contentType: "text/plain", body: `{"name":"ok"}`, wantStatus: http.StatusUnsupportedMediaType, wantCode: "unsupported_media_type"},
		{name: "empty body", contentType: "application/json", body: ``, wantStatus: http.StatusBadRequest, wantCode: "invalid_json"},
		{name: "malformed json", contentType: "application/json", body: `{bad`, wantStatus: http.StatusBadRequest, wantCode: "invalid_json"},
		{name: "unknown field", contentType: "application/json", body: `{"name":"ok","internal_secret":1}`, wantStatus: http.StatusBadRequest, wantCode: "invalid_json"},
		{name: "trailing token", contentType: "application/json", body: `{"name":"a"}{"name":"b"}`, wantStatus: http.StatusBadRequest, wantCode: "invalid_json"},
		{name: "too large", contentType: "application/json", body: `{"name":"` + strings.Repeat("x", 64) + `"}`, maxBytes: 32, wantStatus: http.StatusRequestEntityTooLarge, wantCode: "payload_too_large"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/decode", strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rec := httptest.NewRecorder()
			var dst payload
			err := DecodeJSON(rec, req, &dst, tc.maxBytes)

			if tc.wantStatus == 0 {
				if err != nil {
					t.Fatalf("DecodeJSON() error = %v, want nil", err)
				}
				if dst.Name != "ok" {
					t.Fatalf("dst.Name = %q, want ok", dst.Name)
				}
				return
			}
			var reqErr *RequestError
			if !errors.As(err, &reqErr) {
				t.Fatalf("DecodeJSON() error = %v, want *RequestError", err)
			}
			if reqErr.Status != tc.wantStatus || reqErr.Code != tc.wantCode {
				t.Fatalf("RequestError = %+v, want status=%d code=%q", reqErr, tc.wantStatus, tc.wantCode)
			}
			if strings.Contains(reqErr.Message, "internal_secret") || strings.Contains(reqErr.Message, "payload") {
				t.Fatalf("RequestError leaked internal detail: %q", reqErr.Message)
			}
		})
	}
}
