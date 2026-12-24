package observation

import (
	"bytes"
	"time"
)

type sseField uint8

const maxEventName = 256

const (
	fieldName sseField = iota
	eventField
	dataField
	ignoredField
)

// Only the two relevant field names need to survive a split across reads.
// A data line may be arbitrarily long, so feed its value to the JSON observer
// as it arrives. Only dispatch a frame once its blank line has arrived.
type sseState struct {
	name                  [len("event")]byte
	n                     int
	field                 sseField
	trimSpace, afterCR    bool
	event                 []byte
	hasData, eventTooLong bool
	classified, relevant  bool
}

func (s *sseState) pending() bool {
	return s.n > 0 || s.field != fieldName || s.hasData || len(s.event) != 0 || s.eventTooLong
}

func (c *Capture) observeSSE(p []byte) {
	s := &c.sse
	for len(p) > 0 {
		if s.afterCR {
			s.afterCR = false
			if p[0] == '\n' {
				p = p[1:]
				continue
			}
		}
		i := bytes.IndexAny(p, "\r\n")
		if i < 0 {
			c.linePart(p)
			return
		}
		if i > 0 {
			c.linePart(p[:i])
		}
		s.afterCR = p[i] == '\r'
		p = p[i+1:]
		if s.field == fieldName && s.n == 0 {
			c.dispatchEvent()
			continue
		}
		if s.field == fieldName {
			c.beginValue() // A field with no colon has an empty value.
		}
		s.field, s.n = fieldName, 0
	}
}

func (c *Capture) linePart(p []byte) {
	s := &c.sse
	if s.field == fieldName {
		name, value, colon := bytes.Cut(p, []byte(":"))
		if len(name) > len(s.name)-s.n {
			s.field = ignoredField
			return
		}
		s.n += copy(s.name[s.n:], name)
		if !colon {
			return
		}
		c.beginValue()
		p = value
	}
	if len(p) == 0 {
		return
	}
	if s.trimSpace {
		p = bytes.TrimPrefix(p, []byte(" "))
		s.trimSpace = false
	}
	switch s.field {
	case eventField:
		s.classified = false
		if len(p) > maxEventName-len(s.event) {
			s.eventTooLong = true
			s.field = ignoredField
			return
		}
		s.event = append(s.event, p...)
	case dataField:
		c.appendData(p)
	}
}

func (c *Capture) beginValue() {
	s := &c.sse
	s.trimSpace = true
	switch string(s.name[:s.n]) {
	case "event":
		s.field = eventField
		s.event = s.event[:0]
		s.eventTooLong = false
		s.classified = false
	case "data":
		s.field = dataField
		if s.hasData {
			c.appendData([]byte{'\n'})
		}
		s.hasData = true
	default:
		s.field = ignoredField
	}
}

func (c *Capture) observesEvent() bool {
	s := &c.sse
	if !s.classified {
		s.relevant = len(s.event) == 0 || c.operation == "chat_completions" ||
			c.native == "gemini" || knownEvent(c.opKey(), string(s.event))
		s.classified = true
	}
	return s.relevant
}

func (c *Capture) dispatchEvent() {
	s := &c.sse
	if !s.hasData && len(s.event) == 0 && !s.eventTooLong {
		return
	}
	c.eventIndex++
	if c.encoding != "gzip" && c.firstEventAt.IsZero() {
		c.firstEventAt = time.Now().UTC()
	}
	// A named text delta need not be decoded. Chat and Gemini may report
	// usage on ordinary chunks, and unnamed events may use a JSON type.
	switch {
	case s.eventTooLong:
		c.note("frame_limit")
	case c.observesEvent():
		if c.payload.rawSize == 0 {
			break
		}
		if c.opKey() == "openai/chat_completions" && c.payload.rawSize <= inlineJSON &&
			bytes.Equal(c.payload.raw, []byte("[DONE]")) {
			c.report.Terminal = "done"
			break
		}
		if root, issue := c.payload.result(true); issue != "" {
			c.note(issue)
		} else if c.payload.large.rootKind == '[' {
			if c.native == "gemini" {
				ext := ExtractUpstreamError(c.native, "application/json", c.payload.diagnosticData())
				if ext.Code != "" && ambiguousErrorEnvelope(root) {
					ext.Code = ""
				}
				if ext.Code != "" || ext.Text != "" {
					c.report.Terminal = "error"
					c.recordUpstreamError(ext)
				} else {
					c.note("unrecognized_frame")
				}
			} else {
				c.note("unrecognized_frame")
			}
		} else {
			c.readFrameObject(string(s.event), root)
		}
	}
	c.payload.reset()
	s.event = s.event[:0]
	s.hasData, s.eventTooLong = false, false
	s.classified, s.relevant = false, false
}
