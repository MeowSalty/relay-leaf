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
	"password":        {},
	"secret":          {},
	"token":           {},
	"material":        {},
	"authorization":   {},
	"cookie":          {},
	"set-cookie":      {},
	"dsn":             {},
	"api_key":         {},
	"apikey":          {},
	"x-api-key":       {},
	"x-goog-api-key":  {},
	"session_key":     {},
	"diagnostic_text": {},
	"body":            {},
	"raw_query":       {},
}

var sensitiveSuffixes = []string{
	"_password",
	"_secret",
	"_token",
	"_material",
	"_cookie",
	"_dsn",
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

// SanitizeError returns a safe error string that strips URL credentials and
// query parameters if the error wraps a *url.Error.
func SanitizeError(err error) string {
	if err == nil {
		return ""
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		safeURL := SanitizeURL(urlErr.URL)
		if urlErr.Err != nil {
			return fmt.Sprintf("%s %q: %v", urlErr.Op, safeURL, urlErr.Err)
		}
		return fmt.Sprintf("%s %q", urlErr.Op, safeURL)
	}
	return err.Error()
}
