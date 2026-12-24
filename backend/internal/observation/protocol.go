package observation

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

type countField struct {
	role, path string
	required   bool
}

var operationFields = map[string][]countField{
	"openai/responses": {
		{"input", "input_tokens", true}, {"output", "output_tokens", true}, {"total", "total_tokens", true},
		{"cached_input", "input_tokens_details.cached_tokens", false}, {"reasoning", "output_tokens_details.reasoning_tokens", false},
	},
	"openai/responses_compact": {
		{"input", "input_tokens", true}, {"output", "output_tokens", true}, {"total", "total_tokens", true},
		{"cached_input", "input_tokens_details.cached_tokens", false}, {"reasoning", "output_tokens_details.reasoning_tokens", false},
	},
	"openai/responses_input_tokens": {
		{"input_count", "input_tokens", true},
	},
	"openai/chat_completions": {
		{"input", "prompt_tokens", true}, {"output", "completion_tokens", true}, {"total", "total_tokens", true},
		{"cached_input", "prompt_tokens_details.cached_tokens", false}, {"reasoning", "completion_tokens_details.reasoning_tokens", false},
	},
	"openai/embeddings": {
		{"input", "prompt_tokens", true}, {"total", "total_tokens", true},
	},
	"openai/images_generations": {
		{"input", "input_tokens", false}, {"output", "output_tokens", false}, {"total", "total_tokens", false},
	},
	"openai/audio_speech": {
		{"input", "input_tokens", false}, {"output", "output_tokens", false}, {"total", "total_tokens", false},
	},
	"anthropic/messages": {
		{"input", "input_tokens", true}, {"output", "output_tokens", true},
		{"cache_creation_input", "cache_creation_input_tokens", false}, {"cache_read_input", "cache_read_input_tokens", false},
		{"thinking_output", "output_tokens_details.thinking_tokens", false},
	},
	"anthropic/count_tokens": {
		{"input_count", "input_tokens", true},
	},
	"gemini/generate": {
		{"input", "promptTokenCount", true}, {"output", "candidatesTokenCount", true}, {"total", "totalTokenCount", true},
		{"cached_input", "cachedContentTokenCount", false}, {"thoughts", "thoughtsTokenCount", false},
		{"tool_use_prompt", "toolUsePromptTokenCount", false},
	},
	"gemini/stream_generate_content": {
		{"input", "promptTokenCount", true}, {"output", "candidatesTokenCount", true}, {"total", "totalTokenCount", true},
		{"cached_input", "cachedContentTokenCount", false}, {"thoughts", "thoughtsTokenCount", false},
		{"tool_use_prompt", "toolUsePromptTokenCount", false},
	},
	"gemini/count_tokens": {
		{"total_count", "totalTokens", true}, {"cached_input_count", "cachedContentTokenCount", false},
	},
}

func (c *Capture) opKey() string {
	return c.native + "/" + c.operation
}

func (c *Capture) readJSON(data []byte) {
	root, ok := parseObject(data)
	if !ok {
		c.note("malformed_json")
		return
	}
	switch c.opKey() {
	case "openai/responses":
		c.readTypical(root, "", false)
		c.report.Terminal = responseStatus(root)
	case "openai/responses_compact":
		c.readUsage(root, "usage", "compact", "openai.responses_compact.usage", false)
	case "openai/responses_input_tokens":
		c.recordUsage(root, "count", "openai.responses_input_tokens", operationFields["openai/responses_input_tokens"], false)
	case "openai/chat_completions":
		c.readTypical(root, "", false)
	case "openai/embeddings":
		c.observeModel(root, "model", "model")
		c.readUsage(root, "usage", "embedding", "usage", false)
	case "openai/images_generations":
		c.readUsage(root, "usage", "image", "usage", false)
	case "openai/audio_speech":
		c.readUsage(root, "usage", "audio", "usage", false)
	case "openai/moderations":
		c.observeModel(root, "model", "model")
	case "anthropic/messages":
		c.readTypical(root, "", false)
	case "anthropic/count_tokens":
		c.recordUsage(root, "count", "anthropic.count_tokens", operationFields["anthropic/count_tokens"], false)
	case "gemini/generate", "gemini/stream_generate_content":
		c.readTypical(root, "", false)
	case "gemini/count_tokens":
		c.recordUsage(root, "count", "gemini.count_tokens", operationFields["gemini/count_tokens"], false)
	}
}

func (c *Capture) readFrame(event string, data []byte) {
	if len(data) == 0 {
		return
	}
	opKey := c.opKey()
	if opKey == "openai/chat_completions" && bytes.Equal(data, []byte("[DONE]")) {
		c.report.Terminal = "done"
		return
	}
	root, ok := parseObject(data)
	if !ok {
		if c.native == "gemini" && bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
			if ext := ExtractUpstreamError(c.native, "application/json", data); ext.Code != "" || ext.Text != "" {
				c.report.Terminal = "error"
				c.recordUpstreamError(ext)
				return
			}
		}
		c.note("unrecognized_frame")
		return
	}
	if event == "" {
		event, _ = root.string("type")
	}
	switch opKey {
	case "openai/responses":
		switch event {
		case "response.completed", "response.failed", "response.incomplete":
			c.report.Terminal = strings.TrimPrefix(event, "response.")
			if event == "response.failed" {
				c.recordFrameError(root, data)
			}
			response, ok := root.object("response")
			if !ok {
				c.note("malformed_response")
				return
			}
			c.readTypical(response, event+".response.", false)
		case "error":
			c.report.Terminal = "error"
			c.recordFrameError(root, data)
		}
	case "openai/chat_completions", "gemini/stream_generate_content":
		if event == "error" || (root["error"].state == "valid" && !bytes.Equal(root["error"].raw, []byte("null"))) {
			c.report.Terminal = "error"
			c.recordFrameError(root, data)
		}
		c.readTypical(root, "chunk.", false)
	case "openai/images_generations":
		switch event {
		case "image_generation.completed":
			c.report.Terminal = "completed"
			c.readUsage(root, "usage", "image", event+".usage", false)
		case "error":
			c.report.Terminal = "error"
			c.recordFrameError(root, data)
		}
	case "openai/audio_speech":
		switch event {
		case "speech.audio.done":
			c.report.Terminal = "done"
			c.readUsage(root, "usage", "audio", event+".usage", false)
		case "error":
			c.report.Terminal = "error"
			c.recordFrameError(root, data)
		}
	case "anthropic/messages":
		switch event {
		case "message_start":
			message, ok := root.object("message")
			if !ok {
				c.note("malformed_message")
				return
			}
			c.observeModel(message, "model", "message_start.message.model")
			c.readUsage(message, "usage", "generation", "message_start.message.usage", true)
		case "message_delta":
			c.readUsage(root, "usage", "generation", "message_delta.usage", true)
		case "message_stop":
			c.report.Terminal = "stopped"
		case "error":
			c.report.Terminal = "error"
			c.recordFrameError(root, data)
		}
	}
}

func (c *Capture) recordFrameError(root object, data []byte) {
	ext := ExtractUpstreamError(c.native, "application/json", data)
	// The diagnostic extractor uses JSON maps, where the last duplicate
	// wins. An ambiguous code must not trigger automatic suspension.
	if ext.Code != "" && ambiguousErrorEnvelope(root) {
		ext.Code = ""
	}
	c.recordUpstreamError(ext)
}

func ambiguousErrorEnvelope(root object) bool {
	if root["type"].state == "duplicate" || root["response"].state == "duplicate" || root["error"].state == "duplicate" {
		return true
	}
	envelope, nested := root.object("error")
	if !nested {
		envelope = root
		if kind, _ := root.string("type"); kind == "response.failed" {
			response, _ := root.object("response")
			if response["error"].state == "duplicate" {
				return true
			}
			envelope, _ = response.object("error")
		}
	}
	return envelope["code"].state == "duplicate" || envelope["type"].state == "duplicate" || envelope["status"].state == "duplicate"
}

func knownEvent(opKey, event string) bool {
	switch opKey {
	case "openai/responses":
		switch event {
		case "response.completed", "response.failed", "response.incomplete", "error":
			return true
		}
	case "openai/images_generations":
		switch event {
		case "image_generation.completed", "error":
			return true
		}
	case "openai/audio_speech":
		switch event {
		case "speech.audio.done", "error":
			return true
		}
	case "anthropic/messages":
		switch event {
		case "message_start", "message_delta", "message_stop", "error":
			return true
		}
	}
	return false
}

func responseStatus(root object) string {
	status, _ := root.string("status")
	switch status {
	case "completed", "failed", "incomplete", "cancelled", "queued", "in_progress":
		return status
	default:
		return ""
	}
}

func (c *Capture) readTypical(root object, source string, cumulative bool) {
	if c.native == "gemini" {
		c.observeModel(root, "modelVersion", source+"modelVersion")
		c.readUsage(root, "usageMetadata", "generation", source+"usageMetadata", cumulative)
		return
	}
	if len(operationFields[c.opKey()]) > 0 {
		c.observeModel(root, "model", source+"model")
		c.readUsage(root, "usage", "generation", source+"usage", cumulative)
	}
}

func (c *Capture) observeModel(root object, key, source string) {
	value, valid := root.string(key)
	if valid && value != "" {
		c.report.Model, c.report.ModelSource, c.report.ModelEvent = value, source, c.eventIndex
	} else if root[key].state != "" && !bytes.Equal(root[key].raw, []byte("null")) {
		c.note("invalid_model")
	}
}

func (c *Capture) readUsage(root object, field, role, source string, cumulative bool) {
	member := root[field]
	if member.state == "" {
		return
	}
	if member.state == "valid" && bytes.Equal(member.raw, []byte("null")) {
		if c.report.Usage == nil {
			c.report.Usage = &Usage{Source: source, Role: role, Event: c.eventIndex, Completeness: "null"}
		}
		return
	}
	payload, ok := root.object(field)
	if !ok {
		c.note("invalid_usage")
		if c.report.Usage == nil {
			c.report.Usage = &Usage{Source: source, Role: role, Event: c.eventIndex, Completeness: "unknown"}
		}
		return
	}
	c.recordUsage(payload, role, source, operationFields[c.opKey()], cumulative)
}

func (c *Capture) recordUsage(payload object, role, source string, fields []countField, cumulative bool) {
	if len(fields) == 0 {
		return
	}
	current := &Usage{Role: role, Source: source, Event: c.eventIndex, Counters: make(map[string]Counter), Unknown: make(map[string]string)}
	previous := c.report.Usage
	if cumulative && previous != nil {
		for name, counter := range previous.Counters {
			current.Counters[name] = counter
		}
		for name, issue := range previous.Unknown {
			current.Unknown[name] = issue
		}
	}
	valid := 0
	invalid := false
	for _, field := range fields {
		member := payload.find(field.path)
		value, ok := decimal(member.raw)
		switch {
		case member.state == "valid" && ok:
			current.Counters[field.role] = Counter{Value: value, Source: source + "." + field.path, Event: c.eventIndex}
			delete(current.Unknown, field.role)
			valid++
		case member.state != "":
			invalid = true
			current.Unknown[field.role] = "invalid"
		case field.required && current.Counters[field.role].Value == "":
			current.Unknown[field.role] = "missing"
		}
	}
	switch {
	case invalid:
		c.note("invalid_usage_count")
	case valid == 0 && len(current.Counters) == 0:
		c.note("no_valid_usage")
	}
	if !cumulative && previous != nil && len(previous.Counters) > 0 {
		if valid == 0 {
			c.note("no_valid_usage")
			for name := range current.Unknown {
				if previous.Unknown == nil {
					previous.Unknown = make(map[string]string)
				}
				previous.Unknown[name] = current.Unknown[name]
			}
			return
		}
		rememberPrevious(current, previous)
	}
	current.Completeness = "partial"
	if valid == 0 && len(current.Counters) == 0 {
		current.Completeness = "unknown"
	} else if len(current.Unknown) == 0 {
		current.Completeness = "complete"
	}
	c.report.Usage = current
}

func rememberPrevious(current, previous *Usage) {
	current.Previous = make(map[string]Counter)
	for name, counter := range previous.Previous {
		current.Previous[name] = counter
	}
	for name, counter := range previous.Counters {
		current.Previous[name] = counter
	}
	for name := range current.Counters {
		delete(current.Previous, name)
	}
}

func (c *Capture) finalizeUsage(complete bool) {
	usage := c.report.Usage
	if usage == nil || len(usage.Counters) == 0 {
		return
	}
	transportComplete := complete && !c.coverageGap
	protocolFinal := true
	opKey := c.opKey()
	if opKey == "openai/responses" {
		protocolFinal = protocolFinal && c.report.Terminal != "in_progress" && c.report.Terminal != "queued"
	}
	if c.stream {
		switch opKey {
		case "openai/responses":
			protocolFinal = protocolFinal && c.report.Terminal == "completed"
		case "openai/chat_completions":
			protocolFinal = protocolFinal && c.report.Terminal == "done"
		case "openai/images_generations":
			protocolFinal = protocolFinal && c.report.Terminal == "completed"
		case "openai/audio_speech":
			protocolFinal = protocolFinal && c.report.Terminal == "done"
		case "anthropic/messages":
			protocolFinal = protocolFinal && c.report.Terminal == "stopped"
		case "gemini/stream_generate_content":
			protocolFinal = false
		}
	}
	for name, counter := range usage.Counters {
		counter.Incomplete = !transportComplete || usage.Unknown[name] != ""
		usage.Counters[name] = counter
	}
	if usage.Completeness == "complete" {
		if !transportComplete {
			usage.Completeness = "partial"
		} else if !protocolFinal {
			usage.Completeness = "unfinalized"
		}
	}
}

type member struct {
	raw   json.RawMessage
	state string
}

type object map[string]member

func parseObject(raw []byte) (object, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, false
	}
	result := make(object)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key := token.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		if result[key].state != "" {
			result[key] = member{state: "duplicate"}
		} else {
			result[key] = member{raw: value, state: "valid"}
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	_, err = dec.Token()
	return result, err == io.EOF
}

func (o object) object(key string) (object, bool) {
	value := o[key]
	if value.state != "valid" {
		return nil, false
	}
	return parseObject(value.raw)
}

func (o object) string(key string) (string, bool) {
	value := o[key]
	if value.state != "valid" || !ValidJSONString(value.raw) {
		return "", false
	}
	var result string
	err := json.Unmarshal(value.raw, &result)
	return result, err == nil
}

func (o object) find(path string) member {
	parent, child, nested := strings.Cut(path, ".")
	if !nested {
		return o[parent]
	}
	if o[parent].state == "" || bytes.Equal(o[parent].raw, []byte("null")) {
		return member{}
	}
	value, ok := o.object(parent)
	if !ok {
		return member{state: "invalid"}
	}
	return value[child]
}

func decimal(raw []byte) (string, bool) {
	if len(raw) == 0 || len(raw) > 128 {
		return "", false
	}
	for _, char := range raw {
		if char < '0' || char > '9' {
			return "", false
		}
	}
	return string(raw), true
}

// ValidJSONString checks that decoding a JSON string would preserve its
// Unicode scalars. Callers still need to check the decoded value's domain.
func ValidJSONString(raw []byte) bool {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' || !utf8.Valid(raw) {
		return false
	}
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		value, ok := hexEscape(raw, i+1)
		if !ok || (value >= 0xDC00 && value <= 0xDFFF) {
			return false
		}
		i += 4
		if value >= 0xD800 && value <= 0xDBFF {
			if i+2 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			second, ok := hexEscape(raw, i+3)
			if !ok || second < 0xDC00 || second > 0xDFFF {
				return false
			}
			i += 6
		}
	}
	return true
}

func hexEscape(raw []byte, start int) (uint64, bool) {
	if start+4 > len(raw)-1 {
		return 0, false
	}
	value, err := strconv.ParseUint(string(raw[start:start+4]), 16, 16)
	return value, err == nil
}
