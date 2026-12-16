package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
)

const (
	failoverErrorPeekMaxBytes             = 4 << 10
	failoverErrorPeekDecompressedMaxBytes = 8 << 10
	failoverErrorPeekTimeout              = 100 * time.Millisecond
	maxPolicyDiagnostics                  = 8
	maxTotalDiagnostics                   = 32
	maxDiagnosticTextBytes                = 512
	maxRequestDiagnosticTextBudget        = 4096
)

var (
	reInlineBearerToken = regexp.MustCompile(`(?i)\b(bearer)\s+([^\s"',;}\]]+)`)
	reInlineAPIKey      = regexp.MustCompile(`\b(?:sk-(?:ant-|proj-|svcacct-)?[A-Za-z0-9_-]{12,}|AIza[0-9A-Za-z_-]{20,})`)
	reInlineKVSecret    = regexp.MustCompile(`(?i)\b(api[_-]?key|access[_-]?token|authorization)(\s*[:=]\s*)([^\s"',;}\]]+)`)
)

func diagnosticTimestamp(startedAt time.Time) time.Time {
	now := time.Now().UTC()
	if !startedAt.IsZero() && now.Before(startedAt) {
		return startedAt
	}
	return now
}

func truncateUTF8(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	limit := maxBytes
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit], true
}

func sanitizeUpstreamErrorText(raw string, secrets []string) (string, bool) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", false
	}
	text = logging.SanitizeText(text)
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	text = reInlineBearerToken.ReplaceAllStringFunc(text, func(match string) string {
		parts := reInlineBearerToken.FindStringSubmatch(match)
		if len(parts) < 3 || parts[2] == "[redacted]" {
			return match
		}
		return parts[1] + " [redacted]"
	})
	text = reInlineAPIKey.ReplaceAllString(text, "[redacted]")
	text = reInlineKVSecret.ReplaceAllStringFunc(text, func(match string) string {
		parts := reInlineKVSecret.FindStringSubmatch(match)
		if len(parts) < 4 || parts[3] == "[redacted]" || strings.EqualFold(parts[3], "bearer") {
			return match
		}
		return parts[1] + parts[2] + "[redacted]"
	})
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false
	}
	return truncateUTF8(text, maxDiagnosticTextBytes)
}

func peekFailoverUpstreamError(response *http.Response, native string, cancelTransport context.CancelFunc) observation.UpstreamErrorExtract {
	if response == nil || response.Body == nil {
		return observation.UpstreamErrorExtract{}
	}
	if isBinaryContentType(response.Header.Get("Content-Type")) {
		return observation.UpstreamErrorExtract{}
	}
	encoding := strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding")))
	if encoding != "" && encoding != "identity" && encoding != "gzip" {
		return observation.UpstreamErrorExtract{}
	}
	peekTimer := time.AfterFunc(failoverErrorPeekTimeout, cancelTransport)
	defer peekTimer.Stop()
	raw, _ := io.ReadAll(io.LimitReader(response.Body, failoverErrorPeekMaxBytes))
	if len(raw) == 0 {
		return observation.UpstreamErrorExtract{}
	}
	body := raw
	if encoding == "gzip" {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return observation.UpstreamErrorExtract{}
		}
		decompressed, _ := io.ReadAll(io.LimitReader(gz, failoverErrorPeekDecompressedMaxBytes))
		_ = gz.Close()
		if len(decompressed) == 0 {
			return observation.UpstreamErrorExtract{}
		}
		body = decompressed
	}
	return observation.ExtractUpstreamError(native, response.Header.Get("Content-Type"), body)
}

func appendUpstreamErrorDiagnostic(record *observation.Request, activeReq *activeRequest, attemptNum, status int, sseError bool, window string, extracted observation.UpstreamErrorExtract, secrets []string) {
	if record == nil || len(record.Diagnostics) >= maxTotalDiagnostics {
		return
	}
	category := "upstream_error"
	if sseError {
		category = "upstream_sse_error"
	}
	entry := observation.Diagnostic{
		Source:    "upstream",
		Attempt:   attemptNum,
		Status:    status,
		ErrorCode: extracted.Code,
		Window:    window,
		Category:  category,
		At:        diagnosticTimestamp(record.StartedAt),
	}
	sanitized, truncated := sanitizeUpstreamErrorText(extracted.Text, secrets)
	if sanitized == "" {
		entry.TextState = "unavailable"
	} else {
		used := 0
		for _, existing := range record.Diagnostics {
			used += len(existing.Text)
		}
		remaining := maxRequestDiagnosticTextBudget - used
		if remaining <= 0 {
			entry.TextState = "omitted"
		} else {
			if len(sanitized) > remaining {
				sanitized, _ = truncateUTF8(sanitized, remaining)
				truncated = true
			}
			if sanitized == "" {
				entry.TextState = "omitted"
			} else {
				entry.Text = sanitized
				entry.Truncated = truncated
				entry.TextState = "recorded"
			}
		}
	}
	record.Diagnostics = append(record.Diagnostics, entry)
	activeReq.addDiagnostic(entry)
}
