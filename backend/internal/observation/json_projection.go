package observation

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const (
	inlineJSON     = 8 << 10
	maxMetadata    = 64 << 10
	maxJSONDepth   = 256
	maxMetadataKey = 256 // Even fully escaped protocol names fit.
)

type jsonPayload struct {
	// Keep a diagnostic prefix and defer small named unrelated events.
	// The final event field may arrive after data.
	raw        []byte
	rawSize    int
	projecting bool
	large      jsonProjection
}

func (c *Capture) appendData(b []byte) {
	d := &c.payload
	if d.large.fields == nil {
		key := projectionKey{c.opKey(), c.stream, c.httpError}
		d.large.fields = projectionSchemas[key]
		if d.large.fields == nil {
			d.large.fields = projectionFields(key.op, key.stream, key.httpError)
		}
	}
	if !d.projecting {
		deferNamed := c.stream && !c.observesEvent()
		if !deferNamed || len(b) > inlineJSON-d.rawSize {
			d.projecting = true
			d.large.write(d.raw)
		}
	}
	if d.projecting {
		d.large.write(b)
	}
	if len(d.raw) < inlineJSON {
		d.raw = append(d.raw, b[:min(len(b), inlineJSON-len(d.raw))]...)
	}
	d.rawSize += min(len(b), inlineJSON+1-d.rawSize)
}

func (d *jsonPayload) result(stream bool) (object, string) {
	if !d.projecting {
		d.projecting = true
		d.large.write(d.raw)
	}
	p := &d.large
	if !p.invalid && !p.limited && p.closed && len(p.stack) == 0 {
		if p.rootKind == '{' || stream && p.rootKind == '[' {
			return p.root, ""
		}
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

func (d *jsonPayload) errorObject() (object, bool) {
	root, issue := d.result(true)
	return root, issue == "" && root != nil
}

// Ordinary frames never rebuild JSON. Error diagnostics use the original
// small frame or serialize only the bounded metadata on demand.
func (d *jsonPayload) diagnosticData() []byte {
	if d.rawSize <= inlineJSON {
		return d.raw
	}
	p := &d.large
	if p.rootKind == '[' {
		if p.first.state == "" {
			return []byte("[]")
		}
		data := metadataValueJSON(p.first)
		return append(append([]byte{'['}, data...), ']')
	}
	return metadataObjectJSON(p.root)
}

func metadataValueJSON(value member) []byte {
	if value.obj != nil {
		return metadataObjectJSON(value.obj)
	}
	if len(value.raw) > 0 {
		return value.raw
	}
	return []byte("null")
}

func metadataObjectJSON(root object) []byte {
	values := make(map[string]json.RawMessage, len(root))
	for key, value := range root {
		values[key] = metadataValueJSON(value)
	}
	data, _ := json.Marshal(values) // Every retained value is valid JSON.
	return data
}

func (d *jsonPayload) reset() {
	p := &d.large
	for _, members := range p.objects[:p.usedObjects] {
		clear(members)
	}
	*p = jsonProjection{fields: p.fields, out: p.out[:0], stack: p.stack[:0], token: p.token[:0], objects: p.objects}
	d.projecting = false
	d.raw, d.rawSize = d.raw[:0], 0
}

type jsonFields map[string]jsonFields

type projectionKey struct {
	op                string
	stream, httpError bool
}

// Schemas are immutable and shared; result objects belong to one capture.
var projectionSchemas = func() map[projectionKey]jsonFields {
	operations := map[string]bool{
		"openai/moderations":          true,
		"gemini/embed_content":        true,
		"gemini/batch_embed_contents": true,
	}
	for op := range operationFields {
		operations[op] = true
	}
	schemas := make(map[projectionKey]jsonFields)
	for op := range operations {
		for _, stream := range []bool{false, true} {
			for _, httpError := range []bool{false, true} {
				schemas[projectionKey{op, stream, httpError}] = projectionFields(op, stream, httpError)
			}
		}
	}
	return schemas
}()

// Select only the protocol's actual report locations. An output item or tool
// argument cannot contribute a model or usage counter.
func projectionFields(op string, stream, httpError bool) jsonFields {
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
	errorFields := jsonFields{"type": nil, "code": nil, "status": nil, "message": nil}
	switch op {
	case "openai/responses_input_tokens", "anthropic/count_tokens", "gemini/count_tokens":
		root = usage
	case "gemini/generate", "gemini/stream_generate_content":
		root["modelVersion"], root["usageMetadata"] = nil, usage
	case "openai/responses":
		if stream {
			root["response"] = jsonFields{"model": nil, "usage": usage, "error": errorFields}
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
	if stream || httpError {
		for _, key := range []string{"type", "code", "status", "message"} {
			if _, exists := root[key]; !exists {
				root[key] = nil
			}
		}
		root["error"] = errorFields
		if httpError && op == "openai/responses" && !stream {
			root["response"] = jsonFields{"error": errorFields}
		}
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
	members        object
	field          string
	phase          jsonPhase
	end            byte
	keep, wroteKey bool
}

// jsonProjection validates discarded values too, and directly builds bounded
// metadata objects. Nothing is adopted before the original JSON root closes.
// metadataSize counts the equivalent projection, including duplicate fields;
// out is only an arena for retained scalar values, never a reconstructed body.
type jsonProjection struct {
	fields                     jsonFields
	root                       object
	first                      member
	objects                    []object
	usedObjects                int
	metadataSize               int
	rootKind                   byte
	closed                     bool
	out                        []byte
	stack                      []jsonLevel
	next                       jsonFields
	keep, collect              bool
	token                      []byte
	inString, key, escaped     bool
	stringStart, stringSize    int
	stringMetadataStart        int
	stringSelected, stringLong bool
	hexLeft                    int
	runeBuf                    [utf8.UTFMax]byte
	runeLen                    int
	invalid, limited           bool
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
		if p.metadataSize > maxMetadata {
			p.limited = true
		}
	}
}

func (p *jsonProjection) step(b byte) {
	space := b == ' ' || b == '\r' || b == '\n' || b == '\t'
	if len(p.token) > 0 {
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
			p.metadataSize += len(p.token)
			var raw []byte
			if p.collect {
				start := len(p.out)
				p.out = append(p.out, p.token...)
				raw = p.out[start:]
			}
			p.store(member{state: "valid", raw: raw})
		}
		p.token = p.token[:0]
	}
	if space {
		return
	}
	if len(p.stack) == 0 {
		if p.rootKind != 0 || (b != '{' && b != '[') {
			p.invalid = true
			return
		}
		p.rootKind = b
		p.next, p.keep = p.fields, true
		p.open(b)
		return
	}
	top := &p.stack[len(p.stack)-1]
	if b == top.end && (top.phase == separator || top.phase == firstKey || top.phase == firstElement) {
		if top.keep {
			p.metadataSize++
		}
		p.stack = p.stack[:len(p.stack)-1]
		p.closed = len(p.stack) == 0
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
			// Gemini error arrays use only the first value, while the
			// structure of the rest of the array is still validated.
			p.keep = len(p.stack) == 1 && top.phase == firstElement
			p.next = top.fields
		}
		top.phase = separator
		p.collect = p.keep && p.canStore()
		switch b {
		case '{', '[':
			p.open(b)
		case '"':
			p.inString = true
			p.stringSelected, p.stringLong = p.keep, false
			p.stringStart, p.stringSize = len(p.out), 0
			p.stringMetadataStart = p.metadataSize
			if p.keep {
				p.metadataSize++
				p.stringSize++
				if p.collect {
					p.out = append(p.out, b)
				}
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

func (p *jsonProjection) newObject() object {
	if p.usedObjects == len(p.objects) {
		p.objects = append(p.objects, make(object))
	}
	members := p.objects[p.usedObjects]
	p.usedObjects++
	return members
}

func (p *jsonProjection) canStore() bool {
	if len(p.stack) == 1 && p.stack[0].end == ']' {
		return true // The first element of a root error array.
	}
	top := &p.stack[len(p.stack)-1]
	return top.members != nil && top.members[top.field].state == ""
}

func (p *jsonProjection) store(v member) {
	if len(p.stack) == 1 && p.stack[0].end == ']' {
		p.first = v
		p.root = v.obj
		return
	}
	top := &p.stack[len(p.stack)-1]
	if top.members == nil {
		return
	}
	if top.members[top.field].state != "" {
		v = member{state: "duplicate"}
	}
	top.members[top.field] = v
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
		p.metadataSize++
		level.fields = p.next
		v := member{state: "valid", raw: []byte("[]")}
		if b == '{' {
			v.raw = []byte("{}")
			if len(p.stack) == 0 || p.canStore() {
				level.members = p.newObject()
				v.obj = level.members
			}
		}
		if len(p.stack) == 0 {
			p.root = level.members
		} else {
			p.store(v)
		}
	}
	p.stack = append(p.stack, level)
}

func (p *jsonProjection) stringByte(b byte) {
	if p.key {
		if len(p.token) <= maxMetadataKey && p.stack[len(p.stack)-1].fields != nil {
			p.token = append(p.token, b)
		}
	} else if p.keep {
		if p.stringSize >= inlineJSON {
			// Retain the invalid empty value without losing valid
			// siblings, as with the previous bounded projection.
			p.metadataSize = p.stringMetadataStart + 2
			if p.collect {
				p.out = p.out[:p.stringStart]
			}
			p.keep, p.stringLong = false, true
		} else {
			p.metadataSize++
			p.stringSize++
			if p.collect {
				p.out = append(p.out, b)
			}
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
		} else if p.stringSelected {
			var raw []byte
			if p.collect {
				if p.stringLong {
					raw = []byte("\"\"")
				} else {
					raw = p.out[p.stringStart:]
				}
			}
			p.store(member{state: "valid", raw: raw})
		}
	}
}

func (p *jsonProjection) selectField() {
	top := &p.stack[len(p.stack)-1]
	p.next, p.keep = nil, false
	if top.fields == nil || len(p.token) > maxMetadataKey {
		return
	}
	raw := p.token[:len(p.token)-1] // Exclude the closing quote.
	if bytes.IndexByte(raw, '\\') >= 0 {
		var key string
		if json.Unmarshal(append([]byte{'"'}, p.token...), &key) != nil {
			p.invalid = true
			return
		}
		p.next, p.keep = top.fields[key]
		if p.keep {
			top.field = key
		}
	} else {
		p.next, p.keep = top.fields[string(raw)]
		if p.keep {
			top.field = string(raw)
		}
	}
	if p.keep {
		if top.wroteKey {
			p.metadataSize++
		}
		top.wroteKey = true
		p.metadataSize += len(p.token) + 2 // Opening quote and colon.
	}
}
