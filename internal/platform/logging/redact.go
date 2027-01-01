package logging

import (
	"log/slog"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Redacted replaces sensitive attribute values and matched secret patterns.
const Redacted = "[REDACTED]"

var (
	urlCredentialsPattern = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@]+:[^\s/@]+@`)
	secretKVPattern       = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key|client[_-]?secret|access[_-]?token|refresh[_-]?token|s3[_-]?secret[_-]?access[_-]?key)\s*[:=]\s*[^\s,;]+`)
	authSchemePattern     = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]+`)
	whitespacePattern     = regexp.MustCompile(`\s+`)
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
	"sessionid":          {},
	"dsn":                {},
	"databaseurl":        {},
	"s3secretaccesskey":  {},
	"credential":         {},
	"credentials":        {},
	"signature":          {},
}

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
}

// Sanitize redacts embedded credentials/tokens, collapses whitespace into a
// single line, and optionally truncates to maxLen bytes on a valid UTF-8 rune
// boundary (when maxLen > 0).
func Sanitize(raw string, maxLen int) string {
	msg := strings.TrimSpace(raw)
	if msg == "" {
		return ""
	}
	msg = urlCredentialsPattern.ReplaceAllString(msg, "${1}"+Redacted+"@")
	msg = secretKVPattern.ReplaceAllString(msg, "$1="+Redacted)
	msg = authSchemePattern.ReplaceAllString(msg, "$1 "+Redacted)
	msg = whitespacePattern.ReplaceAllString(msg, " ")
	msg = strings.TrimSpace(msg)
	if maxLen > 0 && len(msg) > maxLen {
		return truncateUTF8(msg, maxLen)
	}
	return msg
}

func truncateUTF8(s string, maxLen int) string {
	if maxLen <= 3 {
		end := maxLen
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		return s[:end]
	}
	end := maxLen - 3
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "..."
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
