package httpapi

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/Raizeo/AccordRail/internal/platform/logging"
)

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

type responseTracker struct {
	http.ResponseWriter
	wroteHeader bool
}

func (rt *responseTracker) WriteHeader(code int) {
	rt.wroteHeader = true
	rt.ResponseWriter.WriteHeader(code)
}

func (rt *responseTracker) Write(p []byte) (int, error) {
	rt.wroteHeader = true
	return rt.ResponseWriter.Write(p)
}

func (rt *responseTracker) Unwrap() http.ResponseWriter {
	return rt.ResponseWriter
}

func recoverPanic(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tracker := &responseTracker{ResponseWriter: w}
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				log := logger
				if log == nil {
					log = slog.Default()
				}
				log.Error("http handler panic",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", logging.Sanitize(fmt.Sprint(rec), 0),
				)
				if !tracker.wroteHeader {
					WriteError(w, r, http.StatusInternalServerError, "internal_error", "an internal error occurred")
				}
			}()
			next.ServeHTTP(tracker, r)
		})
	}
}

type errorInterceptWriter struct {
	http.ResponseWriter
	decided     bool
	intercepted bool
	status      int
}

func (e *errorInterceptWriter) WriteHeader(code int) {
	if !e.decided {
		e.decided = true
		if (code == http.StatusNotFound || code == http.StatusMethodNotAllowed) && isPlainTextContentType(e.ResponseWriter.Header().Get("Content-Type")) {
			e.intercepted = true
			e.status = code
			return
		}
	}
	if e.intercepted {
		return
	}
	e.ResponseWriter.WriteHeader(code)
}

func (e *errorInterceptWriter) Write(p []byte) (int, error) {
	if !e.decided {
		e.decided = true
	}
	if e.intercepted {
		return len(p), nil
	}
	return e.ResponseWriter.Write(p)
}

func (e *errorInterceptWriter) Unwrap() http.ResponseWriter {
	return e.ResponseWriter
}

func isPlainTextContentType(ct string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "text/plain")
}

// interceptMuxErrors converts http.ServeMux's default text/plain 404 and 405
// responses into structured JSON errors while preserving headers such as Allow
// and passing handler-authored JSON 404/405 responses through unmodified.
func interceptMuxErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		iw := &errorInterceptWriter{ResponseWriter: w}
		next.ServeHTTP(iw, r)
		if !iw.intercepted {
			return
		}
		if iw.status == http.StatusMethodNotAllowed {
			WriteError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
			return
		}
		WriteError(w, r, http.StatusNotFound, "not_found", "resource not found")
	})
}
