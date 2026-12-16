// Package observation extracts bounded, protocol-specific facts from the raw
// upstream entity. Capture never uses observation failures as transport errors.
package observation

import (
	"bytes"
	"compress/gzip"
	"io"
	"mime"
	"strings"
	"time"
)

const (
	maxEntity = 256 << 10
	maxFrame  = 64 << 10
	maxFacts  = 4096
)

type Capture struct {
	native, operation string
	contentType       string
	encoding          string
	stream            bool
	skipBody          bool
	prefix            []byte
	overLimit         bool
	line, data        []byte
	event             string
	eventIndex        int
	coverageGap       bool
	dropping          bool
	awaitingLF        bool
	firstEventAt      time.Time
	report            Report
	upstreamErr       UpstreamErrorExtract
	finished          bool
}

func (c *Capture) FirstEventAt() time.Time {
	return c.firstEventAt
}

func (c *Capture) UpstreamError() UpstreamErrorExtract {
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

func NewCapture(native, operation, contentType, encoding string) *Capture {
	return NewCaptureWithStatus(native, operation, contentType, encoding, 0)
}

func NewCaptureWithStatus(native, operation, contentType, encoding string, status int) *Capture {
	kind, _, _ := mime.ParseMediaType(contentType)
	stream := strings.EqualFold(kind, "text/event-stream") && supportsStreamOperation(native, operation)
	skipGeminiEmbed := native == "gemini" && (operation == "embed_content" || operation == "batch_embed_contents") && (status == 0 || status < 400)
	skipBody := !stream && (isBinaryMediaType(kind) || skipGeminiEmbed)
	return &Capture{
		native: native, operation: operation, contentType: contentType, encoding: strings.ToLower(strings.TrimSpace(encoding)),
		stream:   stream,
		skipBody: skipBody,
		report:   Report{Native: native, Operation: operation, Observation: "observed"},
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
		c.keepPrefix(p)
	default:
		c.note("unsupported_encoding")
	}
	return len(p), nil
}

func (c *Capture) keepPrefix(p []byte) {
	available := maxEntity - len(c.prefix)
	if len(p) > available {
		c.overLimit = true
		p = p[:available]
	}
	c.prefix = append(c.prefix, p...)
}

func (c *Capture) observe(p []byte) {
	if !c.stream {
		c.keepPrefix(p)
		return
	}
	for _, b := range p {
		if c.awaitingLF {
			c.awaitingLF = false
			if b == '\n' {
				continue
			}
		}
		switch b {
		case '\r', '\n':
			c.endLine()
			c.awaitingLF = b == '\r'
		default:
			if c.dropping && len(c.line) > 0 {
				continue
			}
			if len(c.line)+len(c.data)+len(c.event) >= maxFrame {
				c.dropping = true
				c.note("frame_limit")
				if len(c.line) == 0 {
					c.line = append(c.line, b)
				}
				continue
			}
			c.line = append(c.line, b)
		}
	}
}

func (c *Capture) endLine() {
	if len(c.line) == 0 {
		if !c.dropping && (len(c.data) != 0 || c.event != "") {
			c.eventIndex++
			if c.eventIndex <= maxFacts {
				if c.stream && c.encoding != "gzip" && !c.finished && c.firstEventAt.IsZero() {
					c.firstEventAt = time.Now().UTC()
				}
				c.readFrame(c.event, bytes.TrimSuffix(c.data, []byte("\n")))
			} else {
				c.note("observation_limit")
			}
		}
		c.data = c.data[:0]
		c.event = ""
		c.dropping = false
	} else if !c.dropping {
		field, value, _ := bytes.Cut(c.line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			c.event = string(value)
		case "data":
			c.data = append(c.data, value...)
			c.data = append(c.data, '\n')
		}
	}
	c.line = c.line[:0]
}

func (c *Capture) Finish(complete bool) Report {
	return c.FinishWithStatus(complete, 0)
}

func (c *Capture) FinishWithStatus(complete bool, status int) Report {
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
		c.prefix, c.line, c.data = nil, nil, nil
		return c.report
	}
	if c.encoding == "gzip" {
		c.finishGzip()
	}
	if !complete {
		c.note("transport_incomplete")
	}
	if c.overLimit {
		c.note("entity_limit")
	}
	if c.stream {
		if status >= 400 && c.upstreamErr.Code == "" && c.upstreamErr.Text == "" {
			if len(c.data) > 0 {
				c.recordUpstreamError(ExtractUpstreamError(c.native, "application/json", bytes.TrimSuffix(c.data, []byte("\n"))))
			} else if len(c.line) > 0 {
				c.recordUpstreamError(ExtractUpstreamError(c.native, c.contentType, c.line))
			}
		}
		if len(c.line)+len(c.data) != 0 || c.dropping {
			c.note("truncated_frame")
		}
	} else {
		if status >= 400 && len(c.prefix) > 0 {
			c.recordUpstreamError(ExtractUpstreamError(c.native, c.contentType, c.prefix))
		}
		if !c.overLimit && len(c.prefix) > 0 {
			c.readJSON(c.prefix)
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
	c.prefix, c.line, c.data = nil, nil, nil
	return c.report
}

func (c *Capture) finishGzip() {
	prefix := c.prefix
	c.prefix = nil
	reader, err := gzip.NewReader(bytes.NewReader(prefix))
	if err != nil {
		c.note("gzip_decode")
		return
	}
	defer reader.Close()
	var buf [4096]byte
	remaining := maxEntity + 1
	for remaining > 0 {
		n, err := reader.Read(buf[:min(len(buf), remaining)])
		c.observe(buf[:n])
		remaining -= n
		if err != nil {
			if err != io.EOF {
				c.note("gzip_decode")
			}
			return
		}
	}
	c.note("gzip_decoded_limit")
}

func (c *Capture) note(issue string) {
	switch issue {
	case "transport_incomplete", "entity_limit", "frame_limit", "observation_limit", "truncated_frame",
		"gzip_decode", "gzip_decoded_limit", "unrecognized_frame", "unsupported_encoding",
		"malformed_json", "malformed_response", "malformed_message", "invalid_usage", "no_valid_usage":
		c.coverageGap = true
	}
	if c.report.Issue == "" {
		c.report.Issue = issue
	}
}
