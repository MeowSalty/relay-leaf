package observation

import (
	"bytes"
	"compress/gzip"
	"reflect"
	"strings"
	"testing"
)

func TestResponsesLargeEventAcrossWrites(t *testing.T) {
	c := NewCapture("openai", "responses", "text/event-stream", "", 200)
	write := func(p []byte) {
		t.Helper()
		if n, err := c.Write(p); n != len(p) || err != nil {
			t.Fatalf("wrote %d/%d, err=%v", n, len(p), err)
		}
	}
	write([]byte(": ping\r\n\r\nevent: response.output_text.delta\r\ndata: {}\r\n\r\n"))
	if c.FirstEventAt().IsZero() {
		t.Fatal("ordinary deltas still count for the first event time")
	}
	write([]byte(`data: {"response":{"output":[{"usage":{"total_tokens":999},"text":"`))
	chunk := bytes.Repeat([]byte(`{\"usage\":null} \\ \u4e00 ☘`), 128)
	for range 512 {
		write(chunk)
	}
	// None of the multi-megabyte string or its nested lookalike keys should
	// fill the projection. The event itself is still in progress.
	if c.report.Usage != nil || len(c.payload.raw) > inlineJSON || len(c.payload.large.out) > 128 || len(c.prefix) > 0 {
		t.Fatalf("usage=%+v raw=%d projected=%d error prefix=%d", c.report.Usage, len(c.payload.raw), len(c.payload.large.out), len(c.prefix))
	}
	tail := `"}],"mo\u0064el":"模型\uD83C\uDF31",` + "\r\ndata: " +
		`"us\u0061ge":{"input_tokens":9007199254740997,"input_tokens_details":{"cached_tokens":0},"output_tokens":3,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":9007199254741000}},"type":"response.completed"}` + "\r\n"
	for i := range len(tail) {
		write([]byte{tail[i]})
	}
	if c.report.Usage != nil || c.report.Terminal != "" {
		t.Fatal("published an event before the blank line")
	}
	write([]byte("\r\n"))
	r := c.Finish(true, 200)
	if r.Issue != "" || r.Terminal != "completed" || r.Model != "模型🌱" || r.ModelEvent != 2 ||
		r.Usage == nil || r.Usage.Completeness != "complete" || r.Usage.Event != 2 {
		t.Fatalf("report=%+v usage=%+v", r, r.Usage)
	}
	for role, want := range map[string]string{"input": "9007199254740997", "output": "3", "total": "9007199254741000", "cached_input": "0", "reasoning": "1"} {
		if got := r.Usage.Counters[role]; got.Value != want || got.Incomplete {
			t.Errorf("%s=%+v want %s", role, got, want)
		}
	}
}

func TestLargeAndSmallReportsAgree(t *testing.T) {
	const sse = "text/event-stream"
	const jsonType = "application/json"
	padding := strings.Repeat(`中文\"\\\u4e00`, 5000)
	for _, tc := range []struct {
		native, op, kind, wire string
	}{
		{"openai", "responses", jsonType, `{"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3,"extra":"@"},"message":"@","output":[null,1.23e-5,true,{"usage":null}],"status":"completed","model":"m"}`},
		{"openai", "responses", sse, "data: " + `{"response":{"usage":{"total_tokens":0,"input_tokens":0,"output_tokens":0},"output":["@"]}}` + "\r\nevent: response.incomplete\r\n\r\n"},
		{"openai", "responses", sse, "event: response.failed\ndata: " + `{"response":{"output":["@"],"usage":null,"error":{"code":"server_error","message":"failed"}},"type":"response.failed"}` + "\n\n"},
		{"openai", "chat_completions", sse, "data: " + `{"model":"m","choices":[{"delta":{"content":"@"}}],"usage":null}` + "\n\ndata: " + `{"choices":[],"usage":{"prompt_tokens":6,"completion_tokens":4,"total_tokens":10}}` + "\n\ndata: [DONE]\n\n"},
		{"anthropic", "messages", sse, "data: " + `{"type":"message_start","message":{"model":"m","content":["@"],"usage":{"input_tokens":7,"output_tokens":0}}}` + "\n\ndata: " + `{"delta":{"text":"@"},"usage":{"output_tokens":5},"type":"message_delta"}` + "\n\ndata: " + `{"type":"message_stop"}` + "\n\n"},
		{"gemini", "stream_generate_content", sse, "data: " + `{"candidates":[{"text":"@"}],"modelVersion":"m","usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3,"totalTokenCount":5}}` + "\n\n"},
		{"openai", "images_generations", sse, "event: image_generation.completed\ndata: " + `{"b64_json":"@","usage":{"input_tokens":3,"output_tokens":5,"total_tokens":8}}` + "\n\n"},
		{"openai", "audio_speech", sse, "data: " + `{"audio":"@","type":"speech.audio.done","usage":{"total_tokens":8}}` + "\n\n"},
		{"openai", "embeddings", jsonType, `{"data":[{"embedding":[1,2,3],"other":"@"}],"model":"embed","usage":{"prompt_tokens":2,"total_tokens":2}}`},
		{"gemini", "count_tokens", jsonType, `{"extra":"@","totalTokens":2,"cachedContentTokenCount":1}`},
	} {
		t.Run(tc.native+"/"+tc.op, func(t *testing.T) {
			observe := func(fill string) (Report, UpstreamErrorExtract) {
				c := NewCapture(tc.native, tc.op, tc.kind, "", 200)
				body := []byte(strings.ReplaceAll(tc.wire, "@", fill))
				return observeChunks(t, c, body, 7, true), c.UpstreamError()
			}
			want, wantErr := observe("")
			got, gotErr := observe(padding)
			if want.Usage == nil || got.Issue != "" || !reflect.DeepEqual(got, want) || gotErr != wantErr {
				t.Fatalf("large=%+v usage=%+v err=%+v\nsmall=%+v usage=%+v err=%+v", got, got.Usage, gotErr, want, want.Usage, wantErr)
			}
		})
	}
}

func TestLargeGzipJSONAndChecksum(t *testing.T) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"output":["` + strings.Repeat("x", 300<<10) + `"],"status":"completed","usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5}}`
	if _, err := zw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, corrupt := range []bool{false, true} {
		wire := buf.Bytes()
		if corrupt {
			wire[len(wire)-8] ^= 1
		}
		c := NewCapture("openai", "responses", "application/json", "gzip", 200)
		r := observeChunks(t, c, wire, 373, true)
		issue, state := "", "complete"
		if corrupt {
			issue, state = "gzip_decode", "partial"
		}
		if r.Issue != issue || r.Usage == nil || r.Usage.Counters["total"].Value != "5" || r.Usage.Completeness != state {
			t.Fatalf("corrupt=%t report=%+v usage=%+v", corrupt, r, r.Usage)
		}
	}
}

func TestLargeResponseRequiresCompleteUnambiguousJSON(t *testing.T) {
	pad := strings.Repeat("x", inlineJSON+1)
	const valid = `"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}`
	prefix := `{` + valid + `,"output":["` + pad + `"`
	for _, suffix := range []string{``, `]}{}`, `]x}`, `,1e]}`, `,01]}`, `,no]}`, `,]}`, `,{"text":true,}]}`, `,"\z"]}`, `,"\u02yy"]}`, ",\"\xff\"]}"} {
		r := observeChunks(t, NewCapture("openai", "responses", "application/json", "", 200), []byte(prefix+suffix), 13, true)
		if r.Issue != "malformed_json" || r.Usage != nil || r.Observation != "unknown" {
			t.Errorf("malformed suffix %q produced %+v", suffix, r)
		}
	}

	duplicate := prefix + `],"usa\u0067e":{"total_tokens":999}}`
	r := observeChunks(t, NewCapture("openai", "responses", "application/json", "", 200), []byte(duplicate), 3, true)
	if r.Issue != "invalid_usage" || r.Usage == nil || len(r.Usage.Counters) != 0 {
		t.Fatalf("duplicate usage: %+v", r)
	}
	for _, bad := range []string{`"input_tokens":"` + strings.Repeat("x", 80<<10) + `"`, `"input_tokens":3,"input_\u0074okens":4`} {
		body := `{"output":["` + pad + `"],"usage":{` + bad + `,"output_tokens":2,"total_tokens":3}}`
		r := observeChunks(t, NewCapture("openai", "responses", "application/json", "", 200), []byte(body), 17, true)
		if r.Issue != "invalid_usage_count" || r.Usage == nil || r.Usage.Completeness != "partial" ||
			r.Usage.Unknown["input"] != "invalid" || r.Usage.Counters["total"].Value != "3" || r.Usage.Counters["output"].Value != "2" {
			t.Fatalf("invalid field: %+v usage=%+v", r, r.Usage)
		}
	}
}

func TestLargeFrameGapsAndRecovery(t *testing.T) {
	pad := strings.Repeat("a", inlineJSON+1)
	deep := strings.Repeat("[", maxJSONDepth) + strings.Repeat("]", maxJSONDepth)
	tooMuch := strings.Repeat(`"model":"sample",`, 5000)
	good := "data: " + `{"response":{"output":["` + pad + `"],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}},"type":"response.completed"}`
	for _, tc := range []struct{ wire, issue string }{
		{"data: " + `{"text":"` + pad + `","nested":` + deep + `}`, "frame_limit"},
		{"data: " + `{"response":{` + tooMuch + `"usage":null},"type":"response.failed"}`, "frame_limit"},
		{"data: " + `{"junk":"` + pad + `","not_valid":1e}`, "unrecognized_frame"},
	} {
		c := NewCapture("openai", "responses", "text/event-stream", "", 200)
		r := observeChunks(t, c, []byte(tc.wire+"\n\n"+good+"\n\n"), 37, true)
		if r.Issue != tc.issue || r.Terminal != "completed" || r.Usage == nil || r.Usage.Event != 2 ||
			r.Usage.Counters["total"].Value != "3" || r.Usage.Completeness != "partial" {
			t.Fatalf("issue %q: %+v usage=%+v", tc.issue, r, r.Usage)
		}
	}
	c := NewCapture("openai", "responses", "text/event-stream", "", 200)
	r := observeChunks(t, c, []byte(good+"\n"), 17, true)
	if r.Issue != "truncated_frame" || r.Usage != nil || r.Terminal != "" {
		t.Fatalf("published truncated frame: %+v", r)
	}
}

func TestNoSSEContentInHTTPErrorFallback(t *testing.T) {
	const ordinary = "event: response.output_text.delta\ndata: " + `{"delta":"ordinary output"}`
	for _, suffix := range []string{"", "\n", "\n\n"} {
		c := NewCapture("openai", "responses", "text/event-stream", "", 503)
		_, _ = c.Write([]byte(ordinary + suffix))
		c.Finish(true, 503)
		if got := c.UpstreamError(); got != (UpstreamErrorExtract{}) {
			t.Fatalf("ordinary SSE data entered error diagnostics: %+v", got)
		}
	}
}

func TestNonStreamHTTPErrorAmbiguousCode(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"distinct_code", `{"error":{"code":"insufficient_quota","message":"failed"}}`, "insufficient_quota"},
		{"duplicate_code", `{"error":{"code":"insufficient_quota","co\u0064e":"server_error"}}`, ""},
	} {
		c := NewCapture("openai", "chat_completions", "application/json", "", 402)
		_, _ = c.Write([]byte(tc.body))
		c.Finish(true, 402)
		if ext := c.UpstreamError(); ext.Code != tc.want {
			t.Fatalf("%s: code=%q want %q", tc.name, ext.Code, tc.want)
		}
	}
}

func TestLargeFailedEventRejectsAmbiguousErrorCode(t *testing.T) {
	frame := `data: {"type":"response.failed","response":{"output":["` + strings.Repeat("x", 80<<10) + `"],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3},"error":{"code":"server_error","co\u0064e":"insufficient_quota","message":"failed"}}}` + "\n\n"
	c := NewCapture("openai", "responses", "text/event-stream", "", 200)
	r := observeChunks(t, c, []byte(frame), 111, true)
	if r.Terminal != "failed" || r.Usage == nil || r.Usage.Counters["total"].Value != "3" || c.UpstreamError().Code != "" {
		t.Fatalf("report=%+v usage=%+v error=%+v", r, r.Usage, c.UpstreamError())
	}
}
