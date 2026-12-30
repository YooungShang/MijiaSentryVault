package main

import (
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Error text from this helper can end up in a persistent log file
// (run-once.ps1 captures the child's stderr). Upstream api/auth errors embed
// signed request URLs and sometimes raw response bodies, so every error that
// leaves events-export goes through sanitizeError before it is printed or
// returned. Only diagnostics are kept; credentials and signed query/fragment
// values are replaced with <redacted>.
const (
	maxErrorTextRunes   = 500
	redactedPlaceholder = "<redacted>"
	truncationMarker    = " ...[truncated]... "
)

// sensitiveKeys is the case-insensitive key list used for key=value,
// key: value, JSON string values and header-style values. data is included
// because the eventlist query carries its signed payload under that name.
const sensitiveKeys = `ssecurity|signature|_?nonce|pass[-_]?token|service[-_]?token|set[-_]?cookie|cookie|authorization|access[-_]?token|refresh[-_]?token|session[-_]?id|c[-_]?user[-_]?id|user[-_]?id|device[-_]?id|token|session|password|passwd|pwd|data`

var (
	urlPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.\-]*://[^\s"'<>]+`)
	// bareQueryPattern handles query strings whose URL could not be matched as
	// a whole (e.g. relative paths or fragments already separated from a URL).
	bareQueryPattern = regexp.MustCompile(`\?[^\s"'<>]+`)

	jsonSecretPattern             = regexp.MustCompile(`(?i)"(` + sensitiveKeys + `)"\s*:\s*"(?:[^"\\]|\\.)*"`)
	singleQuotedJSONSecretPattern = regexp.MustCompile(`(?i)'(` + sensitiveKeys + `)'\s*:\s*'(?:[^'\\]|\\.)*'`)

	cookieHeaderPattern        = regexp.MustCompile(`(?i)\b(set[-_]?cookie|cookie)\s*[:=]\s*[^\r\n]+`)
	authorizationHeaderPattern = regexp.MustCompile(`(?i)\b(authorization)\s*[:=]\s*[^\r\n]+`)
	bearerPattern              = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/\-=]+`)

	quotedValuePattern       = regexp.MustCompile(`(?i)\b(` + sensitiveKeys + `)\b(\s*[=:]\s*)"(?:[^"\\]|\\.)*"`)
	singleQuotedValuePattern = regexp.MustCompile(`(?i)\b(` + sensitiveKeys + `)\b(\s*[=:]\s*)'(?:[^'\\]|\\.)*'`)
	keyValuePattern          = regexp.MustCompile(`(?i)\b(` + sensitiveKeys + `)\b(\s*[=:]\s*)[^\s&"',;}\])]+`)
)

// sanitizeText redacts URLs, sensitive values and over-long error text. It is
// idempotent for its own output and never panics on arbitrary input.
func sanitizeText(s string) string {
	// 1. Signed URLs: keep scheme://host/path, drop userinfo, query, fragment.
	s = urlPattern.ReplaceAllStringFunc(s, redactURL)
	// 2. Any query fragment left over (relative paths, truncated URLs).
	s = bareQueryPattern.ReplaceAllString(s, "?"+redactedPlaceholder)
	// 3. Structured sensitive values: JSON and header-like forms first so the
	//    generic key=value pass cannot leave part of a value behind.
	s = jsonSecretPattern.ReplaceAllString(s, `"${1}":"`+redactedPlaceholder+`"`)
	s = singleQuotedJSONSecretPattern.ReplaceAllString(s, `'${1}':'`+redactedPlaceholder+`'`)
	s = cookieHeaderPattern.ReplaceAllString(s, `${1}: `+redactedPlaceholder)
	s = authorizationHeaderPattern.ReplaceAllString(s, `${1}: `+redactedPlaceholder)
	s = bearerPattern.ReplaceAllString(s, `${1} `+redactedPlaceholder)
	s = quotedValuePattern.ReplaceAllString(s, `${1}${2}"`+redactedPlaceholder+`"`)
	s = singleQuotedValuePattern.ReplaceAllString(s, `${1}${2}'`+redactedPlaceholder+`'`)
	s = keyValuePattern.ReplaceAllString(s, `${1}${2}`+redactedPlaceholder)
	// 4. One error per line keeps stderr/log output predictable and stops a
	//    multi-line response body from forging extra log records.
	s = strings.NewReplacer("\r\n", " | ", "\r", " | ", "\n", " | ").Replace(s)
	return truncateErrorText(s, maxErrorTextRunes)
}

// redactURL keeps scheme://host/path (plus any userinfo replaced by
// <redacted>@) and replaces query/fragment values with placeholders.
func redactURL(raw string) string {
	sep := strings.Index(raw, "://")
	if sep < 0 {
		return raw
	}
	scheme := raw[:sep+3]
	rest := raw[sep+3:]
	// Strip credentials from the authority only; '@' in a path is not
	// userinfo and is left alone.
	authEnd := strings.IndexAny(rest, "/?#")
	if authEnd < 0 {
		authEnd = len(rest)
	}
	if at := strings.LastIndexByte(rest[:authEnd], '@'); at >= 0 {
		rest = redactedPlaceholder + "@" + rest[at+1:]
	}
	if q := strings.IndexByte(rest, '?'); q >= 0 {
		// A trailing '?' means the query was already replaced (the URL match
		// stops before "<redacted>"); leave it alone so sanitizing twice is
		// stable and never yields "<redacted><redacted>".
		if q == len(rest)-1 {
			return scheme + rest
		}
		return scheme + rest[:q] + "?" + redactedPlaceholder
	}
	if h := strings.IndexByte(rest, '#'); h >= 0 {
		if h == len(rest)-1 {
			return scheme + rest
		}
		return scheme + rest[:h] + "#" + redactedPlaceholder
	}
	return scheme + rest
}

// truncateErrorText bounds the message in runes so multi-byte diagnostics are
// still <= max characters. The head keeps the error category/HTTP status and
// the tail keeps the trailing cause (e.g. "TLS handshake timeout").
func truncateErrorText(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	marker := []rune(truncationMarker)
	if max <= len(marker)+2 {
		return string(r[:max])
	}
	remaining := max - len(marker)
	head := remaining * 2 / 3
	tail := remaining - head
	return string(r[:head]) + truncationMarker + string(r[len(r)-tail:])
}

// sanitizedError keeps the original error reachable for errors.Is/As but only
// ever exposes the sanitized message through Error().
type sanitizedError struct {
	msg   string
	cause error
}

func (e *sanitizedError) Error() string { return e.msg }
func (e *sanitizedError) Unwrap() error { return e.cause }

// sanitizeError wraps err with a sanitized message. nil stays nil so callers
// can keep using err != nil to decide the exit code.
func sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*sanitizedError); ok {
		return err
	}
	return &sanitizedError{msg: sanitizeText(err.Error()), cause: err}
}

// printFatalError is the single stderr entry point for a failed run.
func printFatalError(w io.Writer, err error) {
	fmt.Fprintln(w, "events-export:", sanitizeError(err))
}
