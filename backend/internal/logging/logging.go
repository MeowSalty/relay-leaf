package logging

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
)

const (
	FormatText = "text"
	FormatJSON = "json"
)

type Config struct {
	Level     slog.Level
	Format    string
	AddSource bool
}

func ParseConfig(levelRaw, formatRaw, sourceRaw string) (Config, error) {
	cfg := Config{
		Level:  slog.LevelInfo,
		Format: FormatText,
	}
	if raw := strings.TrimSpace(levelRaw); raw != "" {
		switch strings.ToLower(raw) {
		case "debug":
			cfg.Level = slog.LevelDebug
		case "info":
			cfg.Level = slog.LevelInfo
		case "warn", "warning":
			cfg.Level = slog.LevelWarn
		case "error":
			cfg.Level = slog.LevelError
		default:
			return Config{}, fmt.Errorf("invalid log level %q: use debug, info, warn, or error", raw)
		}
	}
	if raw := strings.TrimSpace(formatRaw); raw != "" {
		switch strings.ToLower(raw) {
		case FormatText:
			cfg.Format = FormatText
		case FormatJSON:
			cfg.Format = FormatJSON
		default:
			return Config{}, fmt.Errorf("invalid log format %q: use text or json", raw)
		}
	}
	if raw := strings.TrimSpace(sourceRaw); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, fmt.Errorf("invalid RELAY_LEAF_LOG_SOURCE %q: use true or false", raw)
		}
		cfg.AddSource = parsed
	}
	return cfg, nil
}

func New(cfg Config, output io.Writer) *slog.Logger {
	if output == nil {
		return Discard()
	}
	opts := &slog.HandlerOptions{
		Level:       cfg.Level,
		AddSource:   cfg.AddSource,
		ReplaceAttr: redactAttr,
	}
	var handler slog.Handler
	if cfg.Format == FormatJSON {
		handler = slog.NewJSONHandler(output, opts)
	} else {
		handler = slog.NewTextHandler(output, opts)
	}
	return slog.New(handler)
}

func Discard() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func Ensure(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return Discard()
	}
	return logger
}

var exactSensitiveKeys = map[string]struct{}{
	"password":            {},
	"secret":              {},
	"token":               {},
	"material":            {},
	"authorization":       {},
	"cookie":              {},
	"set-cookie":          {},
	"dsn":                 {},
	"api_key":             {},
	"apikey":              {},
	"x-api-key":           {},
	"x-goog-api-key":      {},
	"session_key":         {},
	"diagnostic_text":     {},
	"body":                {},
	"raw_query":           {},
	"proxy":               {},
	"proxy_url":           {},
	"http_proxy":          {},
	"https_proxy":         {},
	"proxy_authorization": {},
	"proxy-authorization": {},
	"proxy_auth":          {},
}

var sensitiveSuffixes = []string{
	"_password",
	"_secret",
	"_token",
	"_material",
	"_cookie",
	"_dsn",
	"_proxy",
	"_proxy_url",
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if _, ok := exactSensitiveKeys[lower]; ok {
		return true
	}
	for _, suffix := range sensitiveSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func redactAttr(_ []string, attr slog.Attr) slog.Attr {
	if isSensitiveKey(attr.Key) {
		return slog.String(attr.Key, "[redacted]")
	}
	return attr
}

// SanitizeURL strips credentials, query parameters, and fragments from a URL
// so it can be logged safely without leaking API keys or DSN passwords.
func SanitizeURL(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil {
		return "[invalid_url]"
	}
	cleaned := url.URL{
		Scheme: parsed.Scheme,
		Host:   parsed.Host,
		Path:   parsed.Path,
	}
	return cleaned.String()
}

const maxSanitizeErrorDepth = 32

// SanitizeError returns a safe error string that strips URL credentials, query
// parameters, and fragments from *url.Error values (including nested or wrapped
// ones) as well as any embedded URLs in the resulting error message.
func SanitizeError(err error) string {
	if err == nil {
		return ""
	}
	return scrubEmbeddedURLs(sanitizeError(err, 0))
}

// SanitizeText returns a safe string with credentials, query parameters, and
// fragments stripped from any embedded URLs.
func SanitizeText(s string) string {
	if s == "" {
		return ""
	}
	return scrubEmbeddedURLs(s)
}

func sanitizeError(err error, depth int) string {
	if err == nil {
		return ""
	}
	if urlErr, ok := err.(*url.Error); ok {
		if urlErr == nil {
			return ""
		}
		safeURL := SanitizeURL(urlErr.URL)
		if urlErr.Err != nil {
			if depth >= maxSanitizeErrorDepth {
				return fmt.Sprintf("%s %q: %s", urlErr.Op, safeURL, urlErr.Err.Error())
			}
			return fmt.Sprintf("%s %q: %s", urlErr.Op, safeURL, sanitizeError(urlErr.Err, depth+1))
		}
		return fmt.Sprintf("%s %q", urlErr.Op, safeURL)
	}

	raw := err.Error()
	if depth >= maxSanitizeErrorDepth {
		return raw
	}

	if unwrapper, ok := err.(interface{ Unwrap() error }); ok {
		if inner := unwrapper.Unwrap(); inner != nil {
			rawInner := inner.Error()
			safeInner := sanitizeError(inner, depth+1)
			if rawInner != "" && safeInner != rawInner && strings.Contains(raw, rawInner) {
				return strings.ReplaceAll(raw, rawInner, safeInner)
			}
		}
		return raw
	}

	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		out := raw
		for _, inner := range multi.Unwrap() {
			if inner == nil {
				continue
			}
			rawInner := inner.Error()
			safeInner := sanitizeError(inner, depth+1)
			if rawInner != "" && safeInner != rawInner && strings.Contains(out, rawInner) {
				out = strings.ReplaceAll(out, rawInner, safeInner)
			}
		}
		return out
	}

	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr != nil {
		rawURL := urlErr.Error()
		safeURL := sanitizeError(urlErr, depth+1)
		if rawURL != "" && safeURL != rawURL && strings.Contains(raw, rawURL) {
			return strings.ReplaceAll(raw, rawURL, safeURL)
		}
	}

	return raw
}

func scrubEmbeddedURLs(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))

	pos := 0
	for pos < len(s) {
		rel := strings.Index(s[pos:], "://")
		if rel < 0 {
			b.WriteString(s[pos:])
			break
		}

		authStart := pos + rel + 3
		b.WriteString(s[pos:authStart])

		authEnd := authStart
		for authEnd < len(s) && !isAuthorityStop(s[authEnd]) {
			authEnd++
		}
		auth := s[authStart:authEnd]
		if at := strings.LastIndexByte(auth, '@'); at >= 0 {
			b.WriteString(auth[at+1:])
		} else {
			b.WriteString(auth)
		}

		p := authEnd
		if p < len(s) && s[p] == '/' {
			pathEnd := p
			for pathEnd < len(s) && !isPathStop(s[pathEnd]) {
				pathEnd++
			}
			if strings.Contains(s[p:pathEnd], "://") {
				pos = p
				continue
			}
			b.WriteString(s[p:pathEnd])
			p = pathEnd
		}

		if p < len(s) && (s[p] == '?' || s[p] == '#') {
			qfEnd := p
			for qfEnd < len(s) && !isQueryFragStop(s, qfEnd) {
				qfEnd++
			}
			p = trimTrailingPunctuation(s, p, qfEnd)
		}

		pos = p
	}

	return b.String()
}

func isURLDelimiter(c byte) bool {
	if c <= 0x20 || c == 0x7f {
		return true
	}
	switch c {
	case '"', '\'', '`', '<', '>':
		return true
	}
	return false
}

func isAuthorityStop(c byte) bool {
	return c == '/' || c == '?' || c == '#' || isURLDelimiter(c)
}

func isPathStop(c byte) bool {
	return c == '?' || c == '#' || isURLDelimiter(c)
}

func isQueryFragStop(s string, i int) bool {
	c := s[i]
	if isURLDelimiter(c) {
		return true
	}
	if c == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\'') {
		return true
	}
	return false
}

func trimTrailingPunctuation(s string, start, end int) int {
	for end > start+1 {
		switch s[end-1] {
		case ':', ',', ';', '.':
			end--
		case ')':
			if strings.Count(s[start:end], ")") > strings.Count(s[start:end], "(") {
				end--
				continue
			}
			return end
		case ']':
			if strings.Count(s[start:end], "]") > strings.Count(s[start:end], "[") {
				end--
				continue
			}
			return end
		default:
			return end
		}
	}
	return end
}
