package observation

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// Keep small messages intact for the ordinary decoder and error diagnostics.
// For large ones, pass only a bounded projection to the same protocol code.
// In particular, json.Decoder.Token would allocate an entire skipped string.
const (
	inlineJSON     = 8 << 10
	maxMetadata    = 64 << 10
	maxJSONDepth   = 256
	maxMetadataKey = 256 // Even fully escaped protocol names fit.
)

type jsonPayload struct {
	raw        []byte
	projecting bool
	large      jsonProjection
}

func (c *Capture) appendData(b []byte) {
	d := &c.payload
	if !d.projecting {
		if len(b) <= inlineJSON-len(d.raw) {
			d.raw = append(d.raw, b...)
			return
		}
		d.projecting = true
		if d.large.fields == nil {
			d.large.fields = projectionFields(c.opKey(), c.stream)
		}
		d.large.write(d.raw)
	}
	d.large.write(b)
}

func (d *jsonPayload) result(stream bool) ([]byte, string) {
	if !d.projecting {
		return d.raw, ""
	}
	p := &d.large
	if !p.invalid && !p.limited && len(p.stack) == 0 && len(p.out) != 0 {
		return p.out, ""
	}
	if stream {
		if p.limited {
			return nil, "frame_limit"
		}
		return nil, "unrecognized_frame"
	}
	if p.limited {
		return nil, "entity_limit"
	}
	return nil, "malformed_json"
}

// object re-parses the bounded payload for duplicate detection; it fails for
// anything structurally incomplete or too large.
func (d *jsonPayload) object() (object, bool) {
	data, _ := d.result(false)
	return parseObject(data)
}

func (d *jsonPayload) reset() {
	if d.projecting {
		p := &d.large
		*p = jsonProjection{fields: p.fields, out: p.out[:0], stack: p.stack[:0], token: p.token[:0]}
		d.projecting = false
	}
	d.raw = d.raw[:0]
}

type jsonFields map[string]jsonFields

// Select the protocol's actual report locations. In particular, neither an
// output item nor a tool argument may contribute a model or usage counter.
func projectionFields(op string, stream bool) jsonFields {
	usage := jsonFields{}
	for _, field := range operationFields[op] {
		key, sub, nested := strings.Cut(field.path, ".")
		if !nested {
			usage[key] = nil
			continue
		}
		if usage[key] == nil {
			usage[key] = jsonFields{}
		}
		usage[key][sub] = nil
	}

	root := jsonFields{}
	if stream {
		root["type"] = nil
		root["error"] = jsonFields{"type": nil, "code": nil, "status": nil, "message": nil}
		root["code"], root["message"] = nil, nil
	}
	switch op {
	case "openai/responses_input_tokens", "anthropic/count_tokens", "gemini/count_tokens":
		return usage
	case "gemini/generate", "gemini/stream_generate_content":
		root["modelVersion"], root["usageMetadata"] = nil, usage
	case "openai/responses":
		if stream {
			root["response"] = jsonFields{"model": nil, "usage": usage, "error": root["error"]}
		} else {
			root["model"], root["usage"], root["status"] = nil, usage, nil
		}
	case "anthropic/messages":
		root["usage"] = usage
		if stream {
			root["message"] = jsonFields{"model": nil, "usage": usage}
		} else {
			root["model"] = nil
		}
	case "openai/chat_completions", "openai/embeddings":
		root["model"], root["usage"] = nil, usage
	case "openai/images_generations", "openai/audio_speech", "openai/responses_compact":
		root["usage"] = usage
	case "openai/moderations":
		root["model"] = nil
	}
	return root
}

type jsonPhase uint8

const (
	firstKey jsonPhase = iota
	nextKey
	colon
	firstElement
	value
	separator
)

type jsonLevel struct {
	fields         jsonFields
	phase          jsonPhase
	end            byte
	keep, wroteKey bool
}

// jsonProjection validates the structure of skipped values too. It emits only
// selected members, in order and including duplicates. Nothing is reported
// until the original root closes without trailing data.
type jsonProjection struct {
	fields                 jsonFields
	stringStart            int
	out                    []byte
	stack                  []jsonLevel
	next                   jsonFields
	keep                   bool
	token                  []byte
	inString, key, escaped bool
	hexLeft                int
	runeBuf                [utf8.UTFMax]byte
	runeLen                int
	invalid, limited       bool
}

func (p *jsonProjection) write(data []byte) {
	for _, b := range data {
		if p.invalid || p.limited {
			return
		}
		if p.inString {
			p.stringByte(b)
		} else {
			p.step(b)
		}
		if len(p.out) > maxMetadata {
			p.limited = true
		}
	}
}

func (p *jsonProjection) step(b byte) {
	space := b == ' ' || b == '\r' || b == '\n' || b == '\t'
	if len(p.token) > 0 {
		// A number or a literal. Check the entire token even inside a
		// discarded array, so an invalid prefix cannot yield valid usage.
		if !space && b != ',' && b != '}' && b != ']' {
			if len(p.token) >= maxMetadata {
				p.limited = true
				return
			}
			p.token = append(p.token, b)
			return
		}
		if !json.Valid(p.token) {
			p.invalid = true
			return
		}
		if p.keep {
			p.out = append(p.out, p.token...)
		}
		p.token = p.token[:0]
	}
	if space {
		return
	}
	if len(p.stack) == 0 {
		if len(p.out) != 0 || (b != '{' && b != '[') {
			p.invalid = true
			return
		}
		p.next, p.keep = p.fields, true
		p.open(b)
		return
	}
	top := &p.stack[len(p.stack)-1]
	if b == top.end && (top.phase == separator || top.phase == firstKey || top.phase == firstElement) {
		if top.keep {
			p.out = append(p.out, b)
		}
		p.stack = p.stack[:len(p.stack)-1]
		return
	}
	switch top.phase {
	case firstKey, nextKey:
		if b != '"' {
			p.invalid = true
			return
		}
		p.inString, p.key = true, true
		top.phase = colon
	case colon:
		if b != ':' {
			p.invalid = true
		}
		top.phase = value
	case firstElement, value:
		if top.end == ']' {
			// Gemini error arrays use only the first object.
			p.keep = len(p.stack) == 1 && top.phase == firstElement
			p.next = top.fields
		}
		top.phase = separator
		switch b {
		case '{', '[':
			p.open(b)
		case '"':
			p.inString = true
			p.stringStart = len(p.out)
			if p.keep {
				p.out = append(p.out, b)
			}
		case 'n', 't', 'f', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			p.token = append(p.token, b)
		default:
			p.invalid = true
		}
	case separator:
		if b != ',' {
			p.invalid = true
			return
		}
		if top.end == '}' {
			top.phase = nextKey
		} else {
			top.phase = value
		}
	}
}

func (p *jsonProjection) open(b byte) {
	if len(p.stack) >= maxJSONDepth {
		p.limited = true
		return
	}
	level := jsonLevel{phase: firstKey, end: '}', keep: p.keep}
	if b == '[' {
		level.phase, level.end = firstElement, ']'
	}
	if p.keep {
		level.fields = p.next
		p.out = append(p.out, b)
	}
	p.stack = append(p.stack, level)
}

func (p *jsonProjection) stringByte(b byte) {
	if p.key {
		if len(p.token) <= maxMetadataKey && p.stack[len(p.stack)-1].fields != nil {
			p.token = append(p.token, b)
		}
	} else if p.keep {
		if len(p.out)-p.stringStart >= inlineJSON {
			// No protocol accepts an empty model, event type or numeric string.
			// Keep the invalid type visible without losing valid siblings.
			p.out = append(p.out[:p.stringStart], '"', '"')
			p.keep = false
		} else {
			p.out = append(p.out, b)
		}
	}
	switch {
	case p.runeLen > 0 || b >= utf8.RuneSelf:
		if p.hexLeft != 0 || p.escaped {
			p.invalid = true
			return
		}
		p.runeBuf[p.runeLen] = b
		p.runeLen++
		raw := p.runeBuf[:p.runeLen]
		if utf8.FullRune(raw) {
			p.invalid = !utf8.Valid(raw)
			p.runeLen = 0
		}
	case p.hexLeft > 0:
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F') {
			p.invalid = true
		}
		p.hexLeft--
	case p.escaped:
		p.escaped = false
		switch b {
		case 'u':
			p.hexLeft = 4
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		default:
			p.invalid = true
		}
	case b == '\\':
		p.escaped = true
	case b < 0x20:
		p.invalid = true
	case b == '"':
		p.inString = false
		if p.key {
			p.selectField()
			p.key = false
			p.token = p.token[:0]
		}
	}
}

func (p *jsonProjection) selectField() {
	top := &p.stack[len(p.stack)-1]
	p.next, p.keep = nil, false
	if top.fields == nil || len(p.token) > maxMetadataKey {
		return
	}
	raw := p.token[:len(p.token)-1] // exclude closing quote
	if bytes.IndexByte(raw, '\\') >= 0 {
		var key string
		if json.Unmarshal(append([]byte{'"'}, p.token...), &key) != nil {
			p.invalid = true
			return
		}
		p.next, p.keep = top.fields[key]
	} else {
		p.next, p.keep = top.fields[string(raw)]
	}
	if p.keep {
		if top.wroteKey {
			p.out = append(p.out, ',')
		}
		top.wroteKey = true
		p.out = append(p.out, '"')
		p.out = append(p.out, p.token...)
		p.out = append(p.out, ':')
	}
}
