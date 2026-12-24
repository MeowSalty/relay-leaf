package observation

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// The standard decoder is an independent oracle for ordinary metadata values.
// It materializes every object and does not share the incremental scanner.
func referenceMetadataObject(raw []byte) (object, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, false
	}
	result := make(object)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		key := token.(string)
		var rawValue json.RawMessage
		if err := decoder.Decode(&rawValue); err != nil {
			return nil, false
		}
		value := member{state: "valid", raw: rawValue}
		if bytes.HasPrefix(bytes.TrimSpace(rawValue), []byte("{")) {
			value.obj, _ = referenceMetadataObject(rawValue)
		}
		if result[key].state != "" {
			value = member{state: "duplicate"}
		}
		result[key] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false
	}
	_, err = decoder.Token()
	return result, err == io.EOF
}

func TestMetadataMatchesStandardDecoder(t *testing.T) {
	for _, fields := range []string{
		"",
		`"usage":null,`,
		`"usage":{},`,
		`"usage":true,`,
		`"usage":[],`,
		`"usage":"wrong",`,
		`"usage":{"input_tokens":0,"output_tokens":2,"total_tokens":2},`,
		`"usage":{"input_tokens":9007199254740997,"output_tokens":2,"total_tokens":9007199254740999},`,
		`"usage":{"input_tokens":1e2,"output_tokens":2,"total_tokens":102},`,
		`"usage":{"input_tokens":-1,"output_tokens":2,"total_tokens":1},`,
		`"usage":{"input_tokens":1,"input_\u0074okens":3,"input_tokens":4,"output_tokens":2,"total_tokens":3},`,
		`"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3,"input_tokens_details":null},`,
		`"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3,"input_tokens_details":true},`,
		`"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":1}},`,
		`"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3,"input_tokens_details":{"cached_tokens":0},"input_tokens_\u0064etails":{"cached_tokens":1}},`,
		`"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3},"usa\u0067e":{"total_tokens":9},"usage":null,`,
		`"model":"first","mo\u0064el":"second",`,
	} {
		for _, size := range []int{0, inlineJSON + 17} {
			body := []byte(`{"response":{` + fields + `"output":[{"usage":{"total_tokens":999},"text":"` +
				strings.Repeat("x", size) + `"}]},"type":"response.completed"}`)
			root, ok := referenceMetadataObject(body)
			if !ok {
				t.Fatalf("invalid fixture: %s", fields)
			}
			reference := NewCapture("openai", "responses", "text/event-stream", "", 200)
			reference.eventIndex = 1
			reference.readFrameObject("", root)
			want := reference.Finish(true, 200)
			capture := NewCapture("openai", "responses", "text/event-stream", "", 200)
			got := observeChunks(t, capture, append(append([]byte("data: "), body...), '\n', '\n'), 3, true)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("size=%d fields=%s\n got=%+v usage=%+v\nwant=%+v usage=%+v", size, fields, got, got.Usage, want, want.Usage)
			}
		}
	}
}

func TestMetadataUsesFinalSSEEventName(t *testing.T) {
	for _, size := range []int{0, inlineJSON + 17} {
		body := `{"response":{"output":["` + strings.Repeat("x", size) +
			`"],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`
		for _, tc := range []struct {
			fields string
			usage  bool
		}{
			{"data: " + body + "\nevent: response.completed\n\n", true},
			{"event: response.output_text.delta\ndata: " + body + "\nevent: response.completed\n\n", true},
			{"event: response.completed\ndata: " + body + "\nevent: response.output_text.delta\n\n", false},
			{"event: response.completed\nevent: response.output_text.delta\ndata: " + body + "\nevent: response.completed\n\n", true},
		} {
			c := NewCapture("openai", "responses", "text/event-stream", "", 200)
			got := observeChunks(t, c, []byte(tc.fields), 1, true)
			if got.Issue != "" || (got.Usage != nil) != tc.usage || c.FirstEventAt().IsZero() {
				t.Fatalf("size=%d usage=%t report=%+v", size, tc.usage, got)
			}
			if tc.usage && (got.Terminal != "completed" || got.Usage.Counters["total"].Value != "3") {
				t.Fatalf("size=%d report=%+v usage=%+v", size, got, got.Usage)
			}
		}
	}
}

func TestMetadataRetainedReportsSurviveBufferReuse(t *testing.T) {
	c := NewCapture("openai", "responses", "text/event-stream", "", 200)
	frame := func(model, counts string) []byte {
		return []byte("data: " + `{"type":"response.completed","response":{"model":"` + model + `","usage":` + counts + "}}\n\n")
	}
	_, _ = c.Write(frame(`first\uD83C\uDF31`, `{"input_tokens":1,"output_tokens":2,"total_tokens":3}`))
	saved := c.report
	before, err := json.Marshal(saved)
	if err != nil || saved.Model != "first🌱" || saved.Usage == nil {
		t.Fatalf("initial report=%+v err=%v", saved, err)
	}
	_, _ = c.Write(frame("second-longer", `{"input_tokens":111,"output_tokens":222,"total_tokens":333}`))
	current := c.Finish(true, 200)
	after, err := json.Marshal(saved)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("saved report changed: before=%s after=%s err=%v", before, after, err)
	}
	if current.Model != "second-longer" || current.Usage.Counters["total"].Value != "333" {
		t.Fatalf("current report=%+v usage=%+v", current, current.Usage)
	}
}

func TestSmallMetadataDoesNotAdoptBeforeFrameValidation(t *testing.T) {
	body := `{"type":"response.completed","response":{"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`
	for _, suffix := range []string{"", "{}", "x"} {
		c := NewCapture("openai", "responses", "text/event-stream", "", 200)
		_, _ = c.Write([]byte("data: " + body))
		if c.report.Usage != nil || c.report.Terminal != "" {
			t.Fatalf("premature report=%+v", c.report)
		}
		_, _ = c.Write([]byte(suffix + "\n\n"))
		got := c.Finish(true, 200)
		if suffix == "" {
			if got.Usage == nil || got.Usage.Counters["total"].Value != "3" {
				t.Fatalf("valid report=%+v usage=%+v", got, got.Usage)
			}
		} else if got.Usage != nil || got.Issue != "unrecognized_frame" {
			t.Fatalf("suffix=%q report=%+v", suffix, got)
		}
	}
}

func TestMetadataValidatesDiscardedSmallValues(t *testing.T) {
	for _, discarded := range []string{
		"null", "true", "1e9999", "-0", "[]",
		`{"nested":[1,true,null]}`, `"\uD800"`, `"🌱"`, `"\\\""`,
		"01", "+1", "-", "1e", "undefined", "[,]", `{"a":1,}`,
		`"\uZZZZ"`, `"\z"`, "true false", "\"\xff\"",
	} {
		body := []byte(`{"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3},"discarded":` + discarded + "}")
		valid := json.Valid(body) && utf8.Valid(body)
		for _, size := range []int{1, 7, len(body)} {
			c := NewCapture("openai", "responses", "application/json", "", 200)
			got := observeChunks(t, c, body, size, true)
			if valid {
				if got.Issue != "" || got.Usage == nil || got.Usage.Counters["total"].Value != "3" {
					t.Fatalf("valid discarded=%q size=%d report=%+v usage=%+v", discarded, size, got, got.Usage)
				}
			} else if got.Issue != "malformed_json" || got.Usage != nil {
				t.Fatalf("invalid discarded=%q size=%d report=%+v", discarded, size, got)
			}
		}
	}
}

func TestMetadataErrorCodesRequireUnambiguousValidatedObjects(t *testing.T) {
	deep := strings.Repeat("[", maxJSONDepth+1) + strings.Repeat("]", maxJSONDepth+1)
	for _, tc := range []struct {
		name, native, op, kind, body, code, issue string
		status                                    int
	}{
		{"http_duplicate_deep", "openai", "responses", "application/json",
			`{"error":{"code":"server_error","co\u0064e":"insufficient_quota"},"junk":` + deep + `}`, "", "entity_limit", 402},
		{"http_valid_code_deep", "openai", "responses", "application/json",
			`{"error":{"code":"insufficient_quota"},"junk":` + deep + `}`, "", "entity_limit", 402},
		{"http_duplicate_large", "openai", "responses", "application/json",
			`{"junk":"` + strings.Repeat("x", 80<<10) + `","error":{"code":"server_error","co\u0064e":"insufficient_quota","message":"failed"}}`, "", "", 402},
		{"http_valid_large", "openai", "responses", "application/json",
			`{"junk":"` + strings.Repeat("x", 80<<10) + `","error":{"code":"insufficient_quota","message":"failed"}}`, "insufficient_quota", "", 402},
		{"gemini_http_array", "gemini", "generate", "application/json",
			`[{"error":{"status":"NOT_FOUND","message":"failed"}}]`, "NOT_FOUND", "malformed_json", 404},
		{"gemini_http_duplicate_array", "gemini", "generate", "application/json",
			`[{"error":{"status":"INTERNAL","sta\u0074us":"NOT_FOUND","message":"failed"}}]`, "", "malformed_json", 404},
		{"gemini_sse_array", "gemini", "stream_generate_content", "text/event-stream",
			`data: [{"error":{"status":"NOT_FOUND","message":"failed"}}]` + "\n\n", "NOT_FOUND", "", 200},
		{"gemini_sse_duplicate_array", "gemini", "stream_generate_content", "text/event-stream",
			`data: [{"error":{"status":"INTERNAL","sta\u0074us":"NOT_FOUND","message":"failed"}}]` + "\n\n", "", "", 200},
		{"gemini_sse_large_array", "gemini", "stream_generate_content", "text/event-stream",
			`data: [{"junk":"` + strings.Repeat("x", 80<<10) + `","error":{"status":"NOT_FOUND","message":"failed"}},{"status":"INTERNAL"}]` + "\n\n", "NOT_FOUND", "", 200},
		{"gemini_sse_invalid_array_tail", "gemini", "stream_generate_content", "text/event-stream",
			`data: [{"error":{"status":"NOT_FOUND","message":"failed"}},invalid]` + "\n\n", "", "unrecognized_frame", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewCapture(tc.native, tc.op, tc.kind, "", tc.status)
			wire := []byte(tc.body)
			for offset := 0; offset < len(wire); {
				end := min(offset+13, len(wire))
				_, _ = c.Write(wire[offset:end])
				offset = end
			}
			got := c.Finish(true, tc.status)
			if ext := c.UpstreamError(); ext.Code != tc.code || got.Issue != tc.issue || tc.status >= 400 && ext.Text == "" {
				t.Fatalf("report=%+v error=%+v want code=%q issue=%q", got, ext, tc.code, tc.issue)
			}
		})
	}
}
