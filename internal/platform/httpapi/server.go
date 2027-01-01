package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/raizeo/accordrail/internal/platform/logging"
)

const defaultMaxJSONBytes int64 = 1 << 20

// Pinger checks readiness of an underlying dependency such as PostgreSQL.
type Pinger interface {
	Ping(context.Context) error
}

type errorEnvelope struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
}

// WriteError writes the stable public error envelope. Callers must pass a safe,
// client-facing message; internal errors should be logged, not returned.
func WriteError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if status < 400 || status > 599 {
		status = http.StatusInternalServerError
		code = "internal_error"
		message = "An internal error occurred."
	}
	if strings.TrimSpace(code) == "" {
		code = "request_error"
	}
	if strings.TrimSpace(message) == "" {
		message = http.StatusText(status)
	}
	requestID := ""
	if r != nil {
		requestID = r.Header.Get("X-Request-ID")
		if !isValidRequestID(requestID) {
			requestID = ""
		}
	}
	writeJSON(w, status, errorEnvelope{Error: errorDetail{
		Code: code, Message: message, RequestID: requestID,
	}})
}

// DecodeJSON strictly decodes one JSON object, enforcing the supplied body limit.
// It writes a safe JSON error response and returns the underlying decoding error.
func DecodeJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, dst any) error {
	if r == nil || r.Body == nil {
		WriteError(w, r, http.StatusBadRequest, "invalid_json", "A valid JSON request body is required.")
		return errors.New("missing request body")
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		WriteError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json.")
		return errors.New("unsupported content type")
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxJSONBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			WriteError(w, r, http.StatusRequestEntityTooLarge, "request_too_large", "The request body is too large.")
		} else {
			WriteError(w, r, http.StatusBadRequest, "invalid_json", "The request body must contain one valid JSON object.")
		}
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		WriteError(w, r, http.StatusBadRequest, "invalid_json", "The request body must contain exactly one JSON value.")
		return err
	}
	return nil
}

// NewServer builds the initial operational API surface.
func NewServer(pool Pinger) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if pool == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})
	handler := securityHeaders(recoverPanics(muxJSONErrors(mux)))
	return &http.Server{Addr: "", Handler: requestID(handler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("http handler panic", "panic", logging.SanitizeString(fmt.Sprint(recovered)))
				WriteError(w, r, http.StatusInternalServerError, "internal_error", "An internal error occurred.")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

type responseCapture struct {
	header http.Header
	status int
	body bytes.Buffer
}

func newResponseCapture() *responseCapture {
	return &responseCapture{header: make(http.Header)}
}
func (c *responseCapture) Header() http.Header { return c.header }
func (c *responseCapture) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}
func (c *responseCapture) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(p)
}

func muxJSONErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capture := newResponseCapture()
		next.ServeHTTP(capture, r)
		status := capture.status
		if status == 0 {
			status = http.StatusOK
		}
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
			code := "not_found"
			message := "The requested resource was not found."
			if status == http.StatusMethodNotAllowed {
				code = "method_not_allowed"
				message = "The HTTP method is not allowed for this resource."
			}
			WriteError(w, r, status, code, message)
			return
		}
		for key, values := range capture.header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write(capture.body.Bytes())
	})
}

func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := r.Header.Get("X-Request-ID"); isValidRequestID(id) {
			w.Header().Set("X-Request-ID", id)
		}
		next.ServeHTTP(w, r)
	})
}

func isValidRequestID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' && c != '.' && c != ':' {
			return false
		}
	}
	return true
}
