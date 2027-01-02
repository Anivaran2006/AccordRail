// Package audit provides an append-only audit event model and PostgreSQL store
// for attributable business actions across organizations.
package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	// MaxIDLength bounds identifier fields such as event ID, organization ID, actor ID, and resource ID.
	MaxIDLength = 256
	// MaxActionLength bounds the action name.
	MaxActionLength = 256
	// MaxResourceTypeLength bounds the resource type name.
	MaxResourceTypeLength = 128
	// MaxMetadataKeyLength bounds individual metadata object keys.
	MaxMetadataKeyLength = 128
	// MaxMetadataDepth bounds nested objects and arrays inside metadata.
	MaxMetadataDepth = 8
	// MaxMetadataBytes bounds the canonical JSON representation of metadata (16 KiB).
	MaxMetadataBytes = 16 * 1024
)

var (
	urlCredentialsPattern = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s/@]+:[^\s/@]+@`)
	secretKVPattern       = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key|client[_-]?secret|access[_-]?token|refresh[_-]?token|s3[_-]?secret[_-]?access[_-]?key)\s*[:=]\s*[^\s,;]+`)
	authSchemePattern     = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]+`)
)

var sensitiveKeys = map[string]struct{}{
	"authorization":      {},
	"proxyauthorization": {},
	"cookie":             {},
	"setcookie":          {},
	"password":           {},
	"passwd":             {},
	"secret":             {},
	"token":              {},
	"apikey":             {},
	"xapikey":            {},
	"accesstoken":        {},
	"refreshtoken":       {},
	"idtoken":            {},
	"clientsecret":       {},
	"privatekey":         {},
	"secretkey":          {},
	"signingkey":         {},
	"encryptionkey":      {},
	"sessionid":          {},
	"dsn":                {},
	"databaseurl":        {},
	"s3secretaccesskey":  {},
	"credential":         {},
	"credentials":        {},
	"signature":          {},
	"jwt":                {},
	"bearer":             {},
}

var sensitiveKeySuffixes = []string{
	"password",
	"passwd",
	"secret",
	"token",
	"apikey",
	"privatekey",
	"secretkey",
	"signingkey",
	"encryptionkey",
	"dsn",
	"databaseurl",
	"secretaccesskey",
	"credential",
	"credentials",
}

// Event represents an immutable, append-only audit record for a business action.
type Event struct {
	ID             string
	OrganizationID string
	ActorID        string
	Action         string
	ResourceType   string
	ResourceID     string
	OccurredAt     time.Time
	RecordedAt     time.Time
	Metadata       map[string]any
}

// NewEvent constructs and validates an audit Event, normalizing OccurredAt to UTC
// and defensively cloning Metadata.
func NewEvent(
	id string,
	organizationID string,
	actorID string,
	action string,
	resourceType string,
	resourceID string,
	occurredAt time.Time,
	metadata map[string]any,
) (Event, error) {
	ev := Event{
		ID:             id,
		OrganizationID: organizationID,
		ActorID:        actorID,
		Action:         action,
		ResourceType:   resourceType,
		ResourceID:     resourceID,
		OccurredAt:     occurredAt.UTC(),
		Metadata:       metadata,
	}
	normalized, _, err := ev.validateAndEncodeMetadata()
	if err != nil {
		return Event{}, err
	}
	ev.Metadata = normalized
	return ev, nil
}

// Validate checks that all required identifiers, timestamps, and metadata
// constraints are satisfied.
func (e Event) Validate() error {
	_, _, err := e.validateAndEncodeMetadata()
	return err
}

func (e Event) validateAndEncodeMetadata() (map[string]any, []byte, error) {
	if err := validateRequiredString("id", e.ID, MaxIDLength); err != nil {
		return nil, nil, err
	}
	if err := validateRequiredString("organization_id", e.OrganizationID, MaxIDLength); err != nil {
		return nil, nil, err
	}
	if err := validateRequiredString("actor_id", e.ActorID, MaxIDLength); err != nil {
		return nil, nil, err
	}
	if err := validateRequiredString("action", e.Action, MaxActionLength); err != nil {
		return nil, nil, err
	}
	if err := validateRequiredString("resource_type", e.ResourceType, MaxResourceTypeLength); err != nil {
		return nil, nil, err
	}
	if err := validateRequiredString("resource_id", e.ResourceID, MaxIDLength); err != nil {
		return nil, nil, err
	}
	if e.OccurredAt.IsZero() {
		return nil, nil, fmt.Errorf("%w: occurred_at is required", ErrInvalidEvent)
	}
	return normalizeAndValidateMetadata(e.Metadata)
}

func validateRequiredString(name, value string, maxLen int) error {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fmt.Errorf("%w: %s is required", ErrInvalidEvent, name)
	}
	if len(value) > maxLen {
		return fmt.Errorf("%w: %s exceeds maximum length of %d bytes", ErrInvalidEvent, name, maxLen)
	}
	return nil
}

func normalizeAndValidateMetadata(metadata map[string]any) (map[string]any, []byte, error) {
	if len(metadata) == 0 {
		return map[string]any{}, []byte("{}"), nil
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w: encode metadata: %v", ErrInvalidEvent, ErrInvalidMetadata, err)
	}
	if len(raw) > MaxMetadataBytes {
		return nil, nil, fmt.Errorf(
			"%w: %w: metadata exceeds maximum size of %d bytes (got %d)",
			ErrInvalidEvent,
			ErrMetadataTooLarge,
			MaxMetadataBytes,
			len(raw),
		)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded map[string]any
	if err := dec.Decode(&decoded); err != nil {
		return nil, nil, fmt.Errorf("%w: %w: decode metadata object: %v", ErrInvalidEvent, ErrInvalidMetadata, err)
	}
	if decoded == nil {
		decoded = map[string]any{}
	}
	if err := inspectMetadataObject(decoded, "", 1); err != nil {
		return nil, nil, err
	}
	return decoded, raw, nil
}

func inspectMetadataObject(obj map[string]any, prefix string, depth int) error {
	if depth > MaxMetadataDepth {
		return fmt.Errorf("%w: %w: metadata nesting exceeds maximum depth of %d", ErrInvalidEvent, ErrInvalidMetadata, MaxMetadataDepth)
	}
	for k, v := range obj {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("%w: %w: metadata key cannot be blank", ErrInvalidEvent, ErrInvalidMetadata)
		}
		if len(k) > MaxMetadataKeyLength {
			return fmt.Errorf("%w: %w: metadata key exceeds maximum length of %d bytes", ErrInvalidEvent, ErrInvalidMetadata, MaxMetadataKeyLength)
		}
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if isSensitiveKey(k) {
			return fmt.Errorf("%w: %w: metadata field %q is not allowed", ErrInvalidEvent, ErrSensitiveMetadata, path)
		}
		if err := inspectMetadataValue(v, path, depth); err != nil {
			return err
		}
	}
	return nil
}

func inspectMetadataValue(v any, path string, depth int) error {
	switch typed := v.(type) {
	case map[string]any:
		return inspectMetadataObject(typed, path, depth+1)
	case []any:
		if depth+1 > MaxMetadataDepth {
			return fmt.Errorf("%w: %w: metadata nesting exceeds maximum depth of %d", ErrInvalidEvent, ErrInvalidMetadata, MaxMetadataDepth)
		}
		for i, elem := range typed {
			elemPath := fmt.Sprintf("%s[%d]", path, i)
			if err := inspectMetadataValue(elem, elemPath, depth+1); err != nil {
				return err
			}
		}
		return nil
	case string:
		if containsEmbeddedCredential(typed) {
			return fmt.Errorf("%w: %w: metadata field %q contains credential-like content", ErrInvalidEvent, ErrSensitiveMetadata, path)
		}
		return nil
	default:
		return nil
	}
}

func normalizeKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c == '_' || c == '-' || c == '.' || c == ' ' {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

func isSensitiveKey(key string) bool {
	norm := normalizeKey(key)
	if _, ok := sensitiveKeys[norm]; ok {
		return true
	}
	for _, suffix := range sensitiveKeySuffixes {
		if strings.HasSuffix(norm, suffix) {
			return true
		}
	}
	return false
}

func containsEmbeddedCredential(value string) bool {
	return urlCredentialsPattern.MatchString(value) ||
		secretKVPattern.MatchString(value) ||
		authSchemePattern.MatchString(value)
}
