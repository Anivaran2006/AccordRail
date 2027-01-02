package logging

import (
	"log/slog"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Redacted replaces sensitive attribute values and matched secret patterns.
const Redacted = "[REDACTED]"

// maxKeyLen bounds how far the key scan walks back from a separator, so a line
// of prose with a colon in it costs nothing more than a short backwards scan.
const maxKeyLen = 64

// The regexes here cover the shapes where the credential itself is the value:
// credentials inside a URL, and a credential following an auth scheme. Key/value
// secrets are found by scanning rather than by pattern, because a Go regular
// expression cannot see inside an underscore-prefixed name such as
// webhook_secret: `_` is a word character, so \bsecret never matches there.
var (
	urlCredentialsPattern = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@]+:[^\s/@]+@`)

	// The value may be quoted, escaped-quoted (\"), or unbalanced, which is what
	// a JWT inside a JSON-escaped message looks like.
	authSchemePattern = regexp.MustCompile(`(?i)\b(bearer|basic)\s+\\?["']?[^\s"']+\\?["']?`)

	whitespacePattern = regexp.MustCompile(`\s+`)
)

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

// sensitiveKeySuffixes matches names that end in a sensitive word, which is what
// covers webhook_secret, aws_secret_access_key, security_token and the like.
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
	// The auth scheme runs before the key/value scan: "Authorization: Bearer
	// \"abc\"" would otherwise have the scheme consumed as the header value,
	// leaving the credential itself in place.
	if containsFold(msg, "bearer") || containsFold(msg, "basic") {
		msg = redactAuthScheme(msg)
	}
	msg = redactKeyValues(msg)
	msg = whitespacePattern.ReplaceAllString(msg, " ")
	msg = strings.TrimSpace(msg)
	if maxLen > 0 && len(msg) > maxLen {
		return truncateUTF8(msg, maxLen)
	}
	return msg
}

// redactKeyValues walks the message once, and for every `=` or `:` looks back at
// the name in front of it. When that name is sensitive the value is replaced.
// Doing it this way rather than with a pattern means an underscore-prefixed name
// is handled the same as a bare one, and that the attribute and message paths
// agree on what counts as sensitive.
func redactKeyValues(msg string) string {
	var out strings.Builder
	out.Grow(len(msg))
	last := 0
	for i := 0; i < len(msg); i++ {
		sep := msg[i]
		if sep != '=' && sep != ':' {
			continue
		}
		keyStart := i
		// A JSON key is quoted: step over the closing quote first, then walk the
		// name, then pull the opening quote in, so {"password":"x"} reads as
		// password rather than as the empty name.
		if keyStart > last && (msg[keyStart-1] == '"' || msg[keyStart-1] == '\'') {
			keyStart--
		}
		for keyStart > last && i-keyStart < maxKeyLen && isKeyByte(msg[keyStart-1]) {
			keyStart--
		}
		if keyStart > last && (msg[keyStart-1] == '"' || msg[keyStart-1] == '\'') {
			keyStart--
		}
		name := strings.Trim(msg[keyStart:i], `"'`)
		if name == "" || !isSensitiveKey(name) {
			continue
		}

		valueStart := i + 1
		for valueStart < len(msg) && (msg[valueStart] == ' ' || msg[valueStart] == '\t') {
			valueStart++
		}
		if valueStart < len(msg) && (msg[valueStart] == '"' || msg[valueStart] == '\'') {
			valueStart++
		}
		valueEnd := scanValueEnd(msg, valueStart, isWholeValueKey(name))
		if valueEnd == valueStart {
			continue
		}

		out.WriteString(msg[last:keyStart])
		out.WriteString(msg[keyStart : i+1])
		out.WriteString(msg[i+1 : valueStart])
		out.WriteString(Redacted)
		last = valueEnd
		i = valueEnd - 1
	}
	if last == 0 {
		return msg
	}
	out.WriteString(msg[last:])
	return out.String()
}

// scanValueEnd returns the end of the value that starts at start. A signature
// header carries a comma separated value, so for those the value runs to the
// whitespace; everything else stops at a quote or a delimiter so that redacting
// one parameter cannot swallow the ones after it.
func scanValueEnd(msg string, start int, wholeValue bool) int {
	if wholeValue && start < len(msg) && (msg[start] == '[' || msg[start] == '{') {
		// A signature header logged inside a structured value keeps its
		// brackets: run to the matching closer so the whole value goes.
		closer := byte(']')
		if msg[start] == '{' {
			closer = '}'
		}
		if idx := strings.IndexByte(msg[start:], closer); idx >= 0 {
			return start + idx + 1
		}
	}
	end := start
	for end < len(msg) {
		c := msg[end]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			break
		}
		if c == '"' || c == '\'' {
			break
		}
		if !wholeValue && (c == ',' || c == ';' || c == '&') {
			break
		}
		end++
	}
	return end
}

// isWholeValueKey reports whether a sensitive name carries a comma separated
// value, as the AccordRail and AWS signature headers do.
func isWholeValueKey(name string) bool {
	// Only the versioned signature headers carry a comma separated value. The
	// AWS query parameters stop at &, or redacting one would swallow the rest
	// of the query string.
	return strings.Contains(normalizeKey(name), "signaturev")
}

// redactAuthScheme replaces the credential after Bearer or Basic, keeping the
// scheme word and dropping any quote or escape that surrounded the value.
func redactAuthScheme(msg string) string {
	return authSchemePattern.ReplaceAllStringFunc(msg, func(match string) string {
		idx := strings.IndexAny(match, " \t")
		if idx < 0 {
			return Redacted
		}
		return match[:idx] + " " + Redacted
	})
}

func isKeyByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	case c == '_' || c == '-' || c == '.' || c == '@' || c == '/':
		return true
	}
	return false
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

// trimPartialMarker drops a redaction marker that the truncation boundary cut in
// half, so a stored diagnostic never ends in something like "[REDA". A trailing
// "[" that is ordinary text is left alone: only a marker prefix is trimmed, and
// a lone "[" is not treated as one.
func trimPartialMarker(s string) string {
	for cut := len(Redacted) - 1; cut >= 1; cut-- {
		if cut > len(s) || !strings.HasSuffix(s, Redacted[:cut]) {
			continue
		}
		// Only trim when the text before it looks like the value a marker was
		// replacing, so a legitimate trailing "[" survives.
		prefix := s[:len(s)-cut]
		if prefix != "" && strings.ContainsAny(prefix[len(prefix)-1:], "=:\"' \t") {
			return prefix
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
	// Header names such as x-amz-signature or x-accordrail-signature-v1 carry
	// the sensitive word as one hyphenated segment. The rule is limited to the
	// x- namespace so that diagnostics such as signature-version or
	// credential-id are not treated as secrets.
	lower := strings.ToLower(key)
	if !strings.HasPrefix(lower, "x-") {
		return false
	}
	for _, segment := range strings.Split(lower, "-") {
		if _, ok := sensitiveKeys[segment]; ok {
			return true
		}
	}
	return false
}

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
