package observation

import (
	"bytes"
	"encoding/json"
	"html"
	"mime"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxExtractedErrorTextBytes = 2048
	maxHTMLScanBytes           = 16 << 10
)

// UpstreamErrorExtract holds Layer 2 (strictly whitelisted protocol error code)
// and Layer 3 (bounded human-readable error text for opt-in diagnostics).
type UpstreamErrorExtract struct {
	Code string
	Text string
}

var openaiErrorCodes = map[string]struct{}{
	"invalid_request_error":      {},
	"authentication_error":       {},
	"permission_error":           {},
	"not_found_error":            {},
	"rate_limit_error":           {},
	"server_error":               {},
	"api_error":                  {},
	"insufficient_quota":         {},
	"rate_limit_exceeded":        {},
	"context_length_exceeded":    {},
	"model_not_found":            {},
	"invalid_api_key":            {},
	"billing_hard_limit_reached": {},
	"billing_not_active":         {},
	"account_deactivated":        {},
	"content_policy_violation":   {},
	"content_filter":             {},
	"string_above_max_length":    {},
	"unsupported_value":          {},
	"invalid_value":              {},
	"missing_required_parameter": {},
	"invalid_image":              {},
	"invalid_image_format":       {},
	"service_unavailable":        {},
	"overloaded":                 {},
	"slow_down":                  {},
	"tokens":                     {},
	"requests":                   {},
}

var anthropicErrorCodes = map[string]struct{}{
	"invalid_request_error": {},
	"authentication_error":  {},
	"permission_error":      {},
	"not_found_error":       {},
	"request_too_large":     {},
	"rate_limit_error":      {},
	"api_error":             {},
	"overloaded_error":      {},
	"billing_error":         {},
	"timeout_error":         {},
}

var geminiErrorCodes = map[string]struct{}{
	"INVALID_ARGUMENT":    {},
	"FAILED_PRECONDITION": {},
	"OUT_OF_RANGE":        {},
	"UNAUTHENTICATED":     {},
	"PERMISSION_DENIED":   {},
	"NOT_FOUND":           {},
	"ABORTED":             {},
	"ALREADY_EXISTS":      {},
	"RESOURCE_EXHAUSTED":  {},
	"CANCELLED":           {},
	"DATA_LOSS":           {},
	"UNKNOWN":             {},
	"INTERNAL":            {},
	"NOT_IMPLEMENTED":     {},
	"UNAVAILABLE":         {},
	"DEADLINE_EXCEEDED":   {},
}

// ExtractUpstreamError extracts a strictly whitelisted protocol error code
// (Layer 2) and a bounded, clean error text snippet (Layer 3) from an upstream
// error response body or SSE error frame. Unknown custom codes are never
// promoted into Code.
func ExtractUpstreamError(native string, contentType string, body []byte) UpstreamErrorExtract {
	if len(body) == 0 {
		return UpstreamErrorExtract{}
	}
	kind, _, _ := mime.ParseMediaType(contentType)
	if isBinaryMediaType(kind) {
		return UpstreamErrorExtract{}
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return UpstreamErrorExtract{}
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		if ext, ok := extractJSONUpstreamError(native, trimmed); ok {
			return ext
		}
	}
	validBytes := trimIncompleteUTF8Tail(trimmed)
	if len(validBytes) == 0 || looksBinary(validBytes) {
		return UpstreamErrorExtract{}
	}
	rawText := string(validBytes)
	if strings.EqualFold(kind, "text/html") || looksLikeHTML(rawText) {
		return UpstreamErrorExtract{
			Text: boundExtractedText(extractHTMLText(rawText)),
		}
	}
	return UpstreamErrorExtract{
		Text: boundExtractedText(collapseWhitespace(rawText)),
	}
}

func extractJSONUpstreamError(native string, raw []byte) (UpstreamErrorExtract, bool) {
	var root map[string]json.RawMessage
	switch raw[0] {
	case '[':
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil || len(arr) == 0 {
			return UpstreamErrorExtract{}, false
		}
		if err := json.Unmarshal(arr[0], &root); err != nil || root == nil {
			return UpstreamErrorExtract{Text: compactErrorJSON(raw)}, true
		}
	case '{':
		if err := json.Unmarshal(raw, &root); err != nil || root == nil {
			return UpstreamErrorExtract{}, false
		}
	default:
		return UpstreamErrorExtract{}, false
	}

	errObj, flatEnvelope := locateErrorObject(native, root)
	if errObj == nil {
		// Valid JSON without a standard nested error object: no whitelisted
		// Code, but preserve a concise opt-in text representation.
		if msg := collapseWhitespace(jsonStringField(root, "error")); msg != "" {
			if detail := collapseWhitespace(jsonStringField(root, "message")); detail != "" && detail != msg {
				msg = msg + ": " + detail
			}
			return UpstreamErrorExtract{Text: boundExtractedText(msg)}, true
		}
		if msg := collapseWhitespace(jsonStringField(root, "message")); msg != "" {
			return UpstreamErrorExtract{Text: boundExtractedText(msg)}, true
		}
		if detail := collapseWhitespace(jsonStringField(root, "detail")); detail != "" {
			return UpstreamErrorExtract{Text: boundExtractedText(detail)}, true
		}
		return UpstreamErrorExtract{Text: compactErrorJSON(raw)}, true
	}

	code := matchWhitelistedErrorCode(native, errObj, flatEnvelope)
	text := formatStructuredErrorText(native, errObj, flatEnvelope, raw)
	return UpstreamErrorExtract{
		Code: code,
		Text: boundExtractedText(text),
	}, true
}

func locateErrorObject(native string, root map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	if obj := jsonObjectField(root, "error"); obj != nil {
		return obj, false
	}
	if native == "openai" {
		kind := jsonStringField(root, "type")
		if kind == "response.failed" {
			if resp := jsonObjectField(root, "response"); resp != nil {
				if obj := jsonObjectField(resp, "error"); obj != nil {
					return obj, false
				}
			}
		}
		if kind == "error" {
			return root, true
		}
	}
	return nil, false
}

func matchWhitelistedErrorCode(native string, errObj map[string]json.RawMessage, flatEnvelope bool) string {
	switch native {
	case "openai":
		if rawCode := jsonStringField(errObj, "code"); rawCode != "" {
			if _, ok := openaiErrorCodes[rawCode]; ok {
				return rawCode
			}
		}
		if !flatEnvelope {
			if rawType := jsonStringField(errObj, "type"); rawType != "" {
				if _, ok := openaiErrorCodes[rawType]; ok {
					return rawType
				}
			}
		}
	case "anthropic":
		if rawType := jsonStringField(errObj, "type"); rawType != "" {
			if _, ok := anthropicErrorCodes[rawType]; ok {
				return rawType
			}
		}
	case "gemini":
		if rawStatus := jsonStringField(errObj, "status"); rawStatus != "" {
			if _, ok := geminiErrorCodes[rawStatus]; ok {
				return rawStatus
			}
		}
	}
	return ""
}

func formatStructuredErrorText(native string, errObj map[string]json.RawMessage, flatEnvelope bool, raw []byte) string {
	msg := collapseWhitespace(jsonStringField(errObj, "message"))
	var prefix string
	switch native {
	case "openai":
		rawCode := collapseWhitespace(jsonStringField(errObj, "code"))
		rawType := ""
		if !flatEnvelope {
			rawType = collapseWhitespace(jsonStringField(errObj, "type"))
		}
		switch {
		case rawType != "" && rawCode != "" && rawType != rawCode:
			prefix = rawType + "/" + rawCode
		case rawCode != "":
			prefix = rawCode
		case rawType != "":
			prefix = rawType
		}
	case "anthropic":
		prefix = collapseWhitespace(jsonStringField(errObj, "type"))
	case "gemini":
		prefix = collapseWhitespace(jsonStringField(errObj, "status"))
	default:
		if rawCode := collapseWhitespace(jsonStringField(errObj, "code")); rawCode != "" {
			prefix = rawCode
		} else if rawType := collapseWhitespace(jsonStringField(errObj, "type")); rawType != "" && !flatEnvelope {
			prefix = rawType
		} else if rawStatus := collapseWhitespace(jsonStringField(errObj, "status")); rawStatus != "" {
			prefix = rawStatus
		}
	}

	if msg != "" {
		if prefix != "" && !strings.HasPrefix(msg, prefix+":") {
			return prefix + ": " + msg
		}
		return msg
	}
	return compactErrorJSON(raw)
}

func jsonObjectField(root map[string]json.RawMessage, key string) map[string]json.RawMessage {
	raw, ok := root[key]
	if !ok {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil
	}
	return obj
}

func jsonStringField(root map[string]json.RawMessage, key string) string {
	raw, ok := root[key]
	if !ok {
		return ""
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '"' {
		return ""
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return ""
	}
	return s
}

func compactErrorJSON(raw []byte) string {
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return boundExtractedText(collapseWhitespace(string(trimIncompleteUTF8Tail(raw))))
	}
	return boundExtractedText(collapseWhitespace(buf.String()))
}

func trimIncompleteUTF8Tail(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	// A bounded prefix read may split a multi-byte UTF-8 rune at the end.
	for cut := 1; cut <= 3 && cut <= len(b); cut++ {
		if utf8.Valid(b[:len(b)-cut]) {
			return b[:len(b)-cut]
		}
	}
	return nil
}

func looksBinary(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	control := 0
	sample := b[:min(len(b), 4096)]
	for _, c := range sample {
		if c == 0 {
			return true
		}
		if (c < 0x20 && c != '\t' && c != '\n' && c != '\r' && c != '\f') || c == 0x7f {
			control++
		}
	}
	return control*10 > len(sample)
}

func looksLikeHTML(s string) bool {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) < 5 || trimmed[0] != '<' {
		return false
	}
	lower := strings.ToLower(trimmed[:min(len(trimmed), 64)])
	return strings.HasPrefix(lower, "<!doctype html") ||
		strings.HasPrefix(lower, "<html") ||
		strings.HasPrefix(lower, "<head") ||
		strings.HasPrefix(lower, "<title") ||
		strings.HasPrefix(lower, "<body")
}

func extractHTMLText(raw string) string {
	if len(raw) > maxHTMLScanBytes {
		raw = boundTextUTF8(raw, maxHTMLScanBytes)
	}
	lower := strings.ToLower(raw)
	if start := strings.Index(lower, "<title"); start >= 0 {
		if openEnd := strings.IndexByte(lower[start:], '>'); openEnd >= 0 {
			contentStart := start + openEnd + 1
			if closeRel := strings.Index(lower[contentStart:], "</title"); closeRel >= 0 {
				title := collapseWhitespace(html.UnescapeString(raw[contentStart : contentStart+closeRel]))
				if title != "" {
					return title
				}
			}
		}
	}
	stripped := stripHTMLTags(raw)
	return collapseWhitespace(html.UnescapeString(stripped))
}

func stripHTMLTags(raw string) string {
	lower := strings.ToLower(raw)
	var b strings.Builder
	b.Grow(min(len(raw), maxExtractedErrorTextBytes))
	i := 0
	for i < len(raw) && b.Len() < maxExtractedErrorTextBytes*2 {
		if raw[i] != '<' {
			b.WriteByte(raw[i])
			i++
			continue
		}
		if strings.HasPrefix(lower[i:], "<script") {
			if end := strings.Index(lower[i:], "</script>"); end >= 0 {
				i += end + len("</script>")
				b.WriteByte(' ')
				continue
			}
			break
		}
		if strings.HasPrefix(lower[i:], "<style") {
			if end := strings.Index(lower[i:], "</style>"); end >= 0 {
				i += end + len("</style>")
				b.WriteByte(' ')
				continue
			}
			break
		}
		if end := strings.IndexByte(raw[i:], '>'); end >= 0 {
			i += end + 1
			b.WriteByte(' ')
			continue
		}
		break
	}
	return b.String()
}

func collapseWhitespace(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(s), maxExtractedErrorTextBytes))
	inSpace := true
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		b.WriteRune(r)
		inSpace = false
	}
	return strings.TrimRight(b.String(), " ")
}

func boundExtractedText(s string) string {
	return boundTextUTF8(s, maxExtractedErrorTextBytes)
}

func boundTextUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	limit := maxBytes
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return strings.TrimSpace(s[:limit])
}
