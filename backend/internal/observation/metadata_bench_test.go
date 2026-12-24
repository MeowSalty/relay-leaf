package observation

import (
	"strings"
	"testing"
)

// These fixtures exercise the read path, including many small events where
// constructing JSON decoders can cost more than scanning the generated text.
func BenchmarkCaptureMetadata(b *testing.B) {
	response := func(size int) string {
		return `{"output":[{"content":[{"text":"` + strings.Repeat("x", size) + `"}]}],"model":"reported","status":"completed","usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":40},"output_tokens":300,"output_tokens_details":{"reasoning_tokens":125},"total_tokens":400}}`
	}
	completed := func(size int) string {
		return "event: response.completed\ndata: " + `{"type":"response.completed","response":` + response(size) + "}\n\n"
	}
	const delta = `data: {"type":"response.output_text.delta","sequence_number":17,"item_id":"msg_abc","output_index":0,"content_index":0,"delta":"Hello"}` + "\n\n"
	const chat = `data: {"model":"reported","choices":[{"delta":{"content":"Hello"}}],"usage":null}` + "\n\n"
	for _, tc := range []struct {
		name, native, operation, kind, body string
	}{
		{"responses_small", "openai", "responses", "text/event-stream", completed(512)},
		{"responses_80KiB", "openai", "responses", "text/event-stream", completed(80 << 10)},
		{"responses_2MiB", "openai", "responses", "text/event-stream", completed(2 << 20)},
		{"responses_1000_named", "openai", "responses", "text/event-stream", strings.Repeat("event: response.output_text.delta\n"+delta, 1000) + completed(512)},
		{"responses_1000_unnamed", "openai", "responses", "text/event-stream", strings.Repeat(delta, 1000) + completed(512)},
		{"json_small", "openai", "responses", "application/json", response(512)},
		{"json_2MiB", "openai", "responses", "application/json", response(2 << 20)},
		{"chat_1000_chunks", "openai", "chat_completions", "text/event-stream", strings.Repeat(chat, 1000) + `data: {"usage":{"prompt_tokens":100,"completion_tokens":300,"total_tokens":400}}` + "\n\ndata: [DONE]\n\n"},
	} {
		body := []byte(tc.body)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			var report Report
			for b.Loop() {
				c := NewCapture(tc.native, tc.operation, tc.kind, "", 200)
				for offset := 0; offset < len(body); {
					end := min(offset+4096, len(body))
					_, _ = c.Write(body[offset:end])
					offset = end
				}
				report = c.Finish(true, 200)
			}
			if report.Issue != "" || report.Usage == nil || report.Usage.Counters["total"].Value != "400" || report.Usage.Completeness != "complete" {
				b.Fatalf("unexpected report: %+v usage=%+v", report, report.Usage)
			}
		})
	}
}
