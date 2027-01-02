package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
)

// DefaultMaxJSONBodyBytes caps decoded JSON request bodies at 1 MiB when no
// explicit limit is provided to DecodeJSON.
const DefaultMaxJSONBodyBytes int64 = 1 << 20

// ErrorResponse is the standard JSON error envelope returned by the HTTP API.
type ErrorResponse struct {
	Error APIError `json:"error"`
}

// APIError contains a stable machine-readable code, a safe public message,
// and an optional validated correlation request_id when present.
type APIError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id,omitempty"`
}

// RequestError represents a safe, client-facing HTTP error returned by helpers
// such as DecodeJSON. It never embeds raw parser, struct, or internal details.
type RequestError struct {
	Status  int
	Code    string
	Message string
}

func (e *RequestError) Error() string {
	return e.Code + ": " + e.Message
}

// WriteError writes a structured JSON error response with safe public fields,
// including a validated request_id when already present on the response/request
// and omitting it otherwise (does not generate a request ID). An invalid
// error status discards the caller's details and yields a generic 500.
func WriteError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if status < 400 || status > 599 {
		status = http.StatusInternalServerError
		code = "internal_error"
		message = "an internal error occurred"
	}
	if strings.TrimSpace(code) == "" {
		code = "request_error"
	}
	if strings.TrimSpace(message) == "" {
		message = http.StatusText(status)
		if message == "" {
			message = "request failed"
		}
	}

	reqID := ""
	if id := w.Header().Get("X-Request-ID"); isValidRequestID(id) {
		reqID = id
	} else if r != nil {
		if id := r.Header.Get("X-Request-ID"); isValidRequestID(id) {
			reqID = id
		}
	}
	writeJSON(w, status, ErrorResponse{
		Error: APIError{
			Code:      code,
			Message:   message,
			RequestID: reqID,
		},
	})
}

// DecodeJSON validates Content-Type, bounds the request body, disallows unknown
// fields, rejects empty or multi-value bodies, and returns safe *RequestError
// values on failure so handlers never expose internal decoding details.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if r == nil || r.Body == nil {
		return &RequestError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_json",
			Message: "request body is required",
		}
	}

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return &RequestError{
			Status:  http.StatusUnsupportedMediaType,
			Code:    "unsupported_media_type",
			Message: "Content-Type must be application/json",
		}
	}

	if maxBytes <= 0 {
		maxBytes = DefaultMaxJSONBodyBytes
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return &RequestError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "payload_too_large",
				Message: "request body exceeds maximum allowed size",
			}
		}
		return &RequestError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_json",
			Message: "request body must be valid JSON matching the expected schema",
		}
	}

	var trailing struct{}
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return &RequestError{
				Status:  http.StatusRequestEntityTooLarge,
				Code:    "payload_too_large",
				Message: "request body exceeds maximum allowed size",
			}
		}
		return &RequestError{
			Status:  http.StatusBadRequest,
			Code:    "invalid_json",
			Message: "request body must contain a single JSON value",
		}
	}

	return nil
}
