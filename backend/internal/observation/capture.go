// Package observation extracts bounded, protocol-specific facts from the raw
// upstream entity. Capture never uses observation failures as transport errors.
package observation

import (
	"mime"
	"strings"
	"time"
)

// Non-stream HTTP error diagnostics keep their own bounded raw prefix.
const maxErrorPrefix = 256 << 10

type Capture struct {
	native, operation string
	contentType       string
	encoding          string
	stream            bool
	skipBody          bool
	httpError         bool
	prefix            []byte
	gzip              *gzipObserver
	sse               sseState
	payload           jsonPayload
	eventIndex        int
	coverageGap       bool
	firstEventAt      time.Time
	report            Report
	upstreamErr       UpstreamErrorExtract
	finished          bool
}

func (c *Capture) FirstEventAt() time.Time {
	return c.firstEventAt
}

func (c *Capture) UpstreamError() UpstreamErrorExtract {
	// Only the decoder may access the observation state during gzip input.
	if c.gzip != nil {
		return UpstreamErrorExtract{}
	}
	return c.upstreamErr
}

func (c *Capture) recordUpstreamError(ext UpstreamErrorExtract) {
	if c.upstreamErr.Code != "" || c.upstreamErr.Text != "" {
		return
	}
	if ext.Code != "" || ext.Text != "" {
		c.upstreamErr = ext
	}
}

func supportsStreamOperation(native, operation string) bool {
	switch native {
	case "openai":
		switch operation {
		case "responses", "chat_completions", "images_generations", "audio_speech":
			return true
		}
	case "anthropic":
		return operation == "messages"
	case "gemini":
		return operation == "stream_generate_content"
	}
	return false
}

func isBinaryMediaType(kind string) bool {
	kind = strings.ToLower(kind)
	return strings.HasPrefix(kind, "audio/") ||
		strings.HasPrefix(kind, "image/") ||
		strings.HasPrefix(kind, "video/") ||
		kind == "application/octet-stream"
}

func NewCapture(native, operation, contentType, encoding string, status int) *Capture {
	kind, _, _ := mime.ParseMediaType(contentType)
	stream := strings.EqualFold(kind, "text/event-stream") && supportsStreamOperation(native, operation)
	skipGeminiEmbed := native == "gemini" && (operation == "embed_content" || operation == "batch_embed_contents") && (status == 0 || status < 400)
	skipBody := !stream && (isBinaryMediaType(kind) || skipGeminiEmbed)
	return &Capture{
		native:      native,
		operation:   operation,
		contentType: contentType,
		encoding:    strings.ToLower(strings.TrimSpace(encoding)),
		stream:      stream,
		skipBody:    skipBody,
		httpError:   !stream && status >= 400,
		report:      Report{Native: native, Operation: operation, Observation: "observed"},
	}
}

func (c *Capture) Write(p []byte) (int, error) {
	if c.finished || c.skipBody || len(p) == 0 {
		return len(p), nil
	}
	switch c.encoding {
	case "", "identity":
		c.observe(p)
	case "gzip":
		if c.gzip == nil {
			c.gzip = newGzipObserver(c.observe)
		}
		c.gzip.write(p)
	default:
		c.note("unsupported_encoding")
	}
	return len(p), nil
}

func (c *Capture) observe(p []byte) {
	if c.httpError && len(c.prefix) < maxErrorPrefix {
		c.prefix = append(c.prefix, p[:min(len(p), maxErrorPrefix-len(c.prefix))]...)
	}
	if c.stream {
		c.observeSSE(p)
	} else {
		c.appendData(p)
	}
}

// Finish must be called even after cancellation. A gzip observer may still be
// consuming its last input, and must release the report before finalization.
func (c *Capture) Finish(complete bool, status int) Report {
	if c.finished {
		return c.report
	}
	c.finished = true
	if c.skipBody {
		if !complete {
			c.note("transport_incomplete")
			c.report.Observation = "partial"
		} else {
			c.report.Observation = "not_applicable"
		}
		return c.report
	}
	if c.encoding == "gzip" {
		if c.gzip == nil {
			c.note("gzip_decode")
		} else {
			issue := c.gzip.finish()
			c.gzip = nil
			if issue != "" {
				c.note(issue)
			}
		}
	}
	if !complete {
		c.note("transport_incomplete")
	}
	if c.stream {
		if c.sse.pending() {
			c.note("truncated_frame")
		}
	} else if c.payload.projecting || len(c.payload.raw) > 0 {
		if status >= 400 {
			ext := ExtractUpstreamError(c.native, c.contentType, c.prefix)
			// The same ambiguity rule as stream error frames applies.
			if ext.Code != "" {
				if root, ok := c.payload.errorObject(); !ok || ambiguousErrorEnvelope(root) {
					ext.Code = ""
				}
			}
			c.recordUpstreamError(ext)
		}
		root, issue := c.payload.result(false)
		if issue != "" {
			c.note(issue)
		} else {
			c.readJSONObject(root)
		}
	}
	c.finalizeUsage(complete)
	if c.report.Issue != "" {
		c.report.Observation = "partial"
		if c.report.Model == "" && c.report.Usage == nil && c.report.Terminal == "" {
			c.report.Observation = "unknown"
		}
	} else if c.report.Model == "" && c.report.Usage == nil && c.report.Terminal == "" {
		c.report.Observation = "missing"
	}
	c.prefix, c.sse, c.payload = nil, sseState{}, jsonPayload{}
	return c.report
}

func (c *Capture) note(issue string) {
	switch issue {
	case "transport_incomplete", "entity_limit", "frame_limit", "truncated_frame",
		"gzip_decode", "gzip_decoded_limit", "unrecognized_frame", "unsupported_encoding",
		"malformed_json", "malformed_response", "malformed_message", "invalid_usage", "no_valid_usage":
		c.coverageGap = true
	}
	if c.report.Issue == "" {
		c.report.Issue = issue
	}
}
