package logging

import (
	"log/slog"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Redacted replaces sensitive attribute values and matched secret patterns.
const Redacted = "[REDACTED]"

// The redactor runs three precompiled passes over a message and nothing else:
// credentials embedded in a URL, key/value secrets (AWS SigV4 header fields,
// presigned query parameters and JSON fields), and credentials that follow an
// auth scheme. Each pass is one ReplaceAllString, so no closure, submatch or
// temporary slice is allocated per match, and the patterns are compiled once at
// package initialisation.
var (
	urlCredentialsPattern = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@]+:[^\s/@]+@`)

	// Unchanged from the original redactor: the key/value secrets AccordRail
	// has always covered. The value class now stops at a quote, comma,
	// semicolon or ampersand so one redaction cannot swallow what follows it.
	secretKVPattern = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key|client[_-]?secret|access[_-]?token|refresh[_-]?token|s3[_-]?secret[_-]?access[_-]?key)(["']?\s*[:=]\s*["']?)[^"'\s,;&]+`)

	// The credential shapes AccordRail itself emits, folded into one pattern
	// that replaces the pass above when a marker word is present. A signature
	// header such as x-accordrail-signature-v1 carries a comma separated value,
	// so it is matched as a whole; the key/value alternative stops at a comma
	// so a redaction never swallows the fields after it.
	secretKVExtPattern = regexp.MustCompile(`(?i)(x-[a-z0-9-]*signature[a-z0-9-]*)(=)[^\s"'&]+|\b(password|passwd|secret|token|api[_-]?key|client[_-]?secret|access[_-]?token|refresh[_-]?token|s3[_-]?secret[_-]?access[_-]?key|signature(?:[_-]v\d+)?|credential|access[_-]?key)(["']?\s*[:=]\s*["']?)[^"'\s,;&]+`)

	authSchemePattern = regexp.MustCompile(`(?i)\b(bearer|basic)\s+("[^"]*"|'[^']*'|[A-Za-z0-9._~+/=-]+)`)

	whitespacePattern = regexp.MustCompile(`\s+`)
)

// signatureMarkers are the words that mean the signature pass has something to
// look at. A message without any of them skips that regex entirely.
var signatureMarkers = []string{"signature", "credential", "access_key", "access-key", "security-token"}

// sensitiveKeys holds whole normalised attribute names that are always redacted.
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
	"sessionid":          {},
	"dsn":                {},
	"databaseurl":        {},
	"s3secretaccesskey":  {},
	"credential":         {},
	"credentials":        {},
	"signature":          {},
	"presignedurl":       {},
}

// sensitiveKeySuffixes matches attribute names that end in a sensitive word,
// such as client_secret or x-amz-security-token.
var sensitiveKeySuffixes = []string{
	"password",
	"passwd",
	"secret",
	"token",
	"apikey",
	"privatekey",
	"dsn",
	"databaseurl",
	"secretaccesskey",
	"credential",
	"credentials",
	"signature",
	"presignedurl",
}

// Sanitize redacts embedded credentials/tokens, collapses whitespace into a
// single line, and optionally truncates to maxLen bytes on a valid UTF-8 rune
// boundary (when maxLen > 0).
func Sanitize(raw string, maxLen int) string {
	msg := strings.TrimSpace(raw)
	if msg == "" {
		return ""
	}
	if containsFold(msg, "://") {
		msg = urlCredentialsPattern.ReplaceAllString(msg, "${1}"+Redacted+"@")
	}
	if hasSignatureMarker(msg) {
		msg = secretKVExtPattern.ReplaceAllString(msg, "${1}${2}${3}${4}"+Redacted)
	} else {
		msg = secretKVPattern.ReplaceAllString(msg, "${1}${2}"+Redacted)
	}
	if containsFold(msg, "bearer") || containsFold(msg, "basic") {
		msg = authSchemePattern.ReplaceAllString(msg, "$1 "+Redacted)
	}
	msg = whitespacePattern.ReplaceAllString(msg, " ")
	msg = strings.TrimSpace(msg)
	if maxLen > 0 && len(msg) > maxLen {
		return truncateUTF8(msg, maxLen)
	}
	return msg
}

// hasSignatureMarker reports whether any signature marker appears in msg,
// ignoring ASCII case without allocating.
func hasSignatureMarker(msg string) bool {
	for _, marker := range signatureMarkers {
		if containsFold(msg, marker) {
			return true
		}
	}
	return false
}

// containsFold is strings.Contains with ASCII case folding and no allocation.
func containsFold(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	if len(sub) > len(s) {
		return false
	}
	first := lowerASCII(sub[0])
	for i := 0; i+len(sub) <= len(s); i++ {
		if lowerASCII(s[i]) != first {
			continue
		}
		match := true
		for j := 1; j < len(sub); j++ {
			if lowerASCII(s[i+j]) != lowerASCII(sub[j]) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func truncateUTF8(s string, maxLen int) string {
	if maxLen <= 3 {
		end := maxLen
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		return trimPartialMarker(s[:end])
	}
	end := maxLen - 3
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return trimPartialMarker(s[:end]) + "..."
}

// trimPartialMarker drops a redaction marker that the truncation boundary cut
// in half, so a stored diagnostic never ends in something like "[REDA".
func trimPartialMarker(s string) string {
	for cut := len(Redacted) - 1; cut > 0; cut-- {
		if cut <= len(s) && strings.HasSuffix(s, Redacted[:cut]) {
			return s[:len(s)-cut]
		}
	}
	return s
}

func normalizeKey(key string) string {
	var b strings.Builder
	b.Grow(len(key))
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c == '_' || c == '-' {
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
	// Header-style keys carry the sensitive word as one hyphenated segment,
	// such as x-accordrail-signature-v1. Underscored metric names such as
	// token_count stay untouched.
	if !strings.Contains(key, "-") {
		return false
	}
	for _, segment := range strings.Split(key, "-") {
		if _, ok := sensitiveKeys[strings.ToLower(segment)]; ok {
			return true
		}
	}
	return false
}

func redactAttr(_ []string, a slog.Attr) slog.Attr {
	if isSensitiveKey(a.Key) {
		return slog.String(a.Key, Redacted)
	}
	val := a.Value.Resolve()
	switch val.Kind() {
	case slog.KindString:
		return slog.String(a.Key, Sanitize(val.String(), 0))
	case slog.KindAny:
		if err, ok := val.Any().(error); ok && err != nil {
			return slog.String(a.Key, Sanitize(err.Error(), 0))
		}
	}
	return a
}
