package observation

import (
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"testing"
	"time"
)

func observeChunks(t *testing.T, capture *Capture, raw []byte, size int, complete bool) Report {
	t.Helper()
	var delivered bytes.Buffer
	tee := io.TeeReader(bytes.NewReader(raw), capture)
	if _, err := io.CopyBuffer(&delivered, struct{ io.Reader }{tee}, make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(delivered.Bytes(), raw) {
		t.Fatal("observation changed the delivered bytes")
	}
	return capture.Finish(complete)
}

func TestNativeJSONReportsAndSeparateCounting(t *testing.T) {
	cases := []struct {
		native, operation, body, model, role, counter, value string
	}{
		{"responses", "generate", "{\"model\":\"r\",\"status\":\"completed\",\"usage\":{\"input_tokens\":9007199254740997,\"output_tokens\":0,\"total_tokens\":9007199254740997},\"other\":{\"keep\":true}}", "r", "generation", "input", "9007199254740997"},
		{"responses", "compact", "{\"model\":\"not_reported\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0,\"total_tokens\":1}}", "", "compact", "output", "0"},
		{"gemini", "count_tokens", "{\"modelVersion\":\"not_reported\",\"totalTokens\":12,\"cachedContentTokenCount\":2}", "", "count", "total_count", "12"},
		{"messages", "count_tokens", "{\"model\":\"not_reported\",\"input_tokens\":0}", "", "count", "input_count", "0"},
	}
	for _, tt := range cases {
		t.Run(tt.native+"/"+tt.operation, func(t *testing.T) {
			result := observeChunks(t, NewCapture(tt.native, tt.operation, "application/json", ""), []byte(tt.body), 7, true)
			if result.Model != tt.model || result.Usage == nil || result.Usage.Role != tt.role ||
				result.Usage.Counters[tt.counter].Value != tt.value || result.Usage.Completeness != "complete" {
				t.Fatalf("report %+v, usage %+v", result, result.Usage)
			}
		})
	}
}

func TestGzipObservationDoesNotAlterEntity(t *testing.T) {
	var compressed bytes.Buffer
	zipper := gzip.NewWriter(&compressed)
	_, _ = io.WriteString(zipper, "{\"model\":\"z\",\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":2,\"total_tokens\":3}}")
	if err := zipper.Close(); err != nil {
		t.Fatal(err)
	}
	result := observeChunks(t, NewCapture("chat_completions", "generate", "application/json", "gzip"), compressed.Bytes(), 3, true)
	if result.Model != "z" || result.Usage.Counters["total"].Value != "3" {
		t.Fatalf("gzip report %+v", result)
	}
	result = observeChunks(t, NewCapture("chat_completions", "generate", "application/json", "gzip"), []byte("unreadable"), 3, true)
	if result.Observation != "unknown" || result.Issue != "gzip_decode" {
		t.Fatalf("gzip error report %+v", result)
	}
}

func TestStreamingCumulationAndGeminiPreviousEvidence(t *testing.T) {
	messages := "event: message_start\r\ndata: {\"message\":{\"model\":\"m\",\"usage\":{\"input_tokens\":12,\"output_tokens\":0,\"cache_read_input_tokens\":8}}}\r\n\r\n" +
		"event: message_delta\ndata: {\"usage\":{\"output_tokens\":4}}\n\n" +
		"event: message_delta\ndata: {\"usage\":{\"output_tokens\":6}}\n\n" +
		"event: message_stop\ndata: {}\n\n"
	msg := observeChunks(t, NewCapture("messages", "generate", "text/event-stream", ""), []byte(messages), 1, true)
	if msg.Model != "m" || msg.Terminal != "stopped" || msg.Usage.Completeness != "complete" ||
		msg.Usage.Counters["output"].Value != "6" || msg.Usage.Counters["output"].Event != 3 ||
		msg.Usage.Counters["input"].Event != 1 || msg.Usage.Counters["cache_read_input"].Value != "8" {
		t.Fatalf("Messages report %+v, usage %+v", msg, msg.Usage)
	}

	gemini := "data: {\"modelVersion\":\"m\",\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":2}}\n\n" +
		"data: {\"usageMetadata\":{\"candidatesTokenCount\":4}}\n\n" +
		"data: {\"usageMetadata\":{\"promptTokenCount\":-2}}\n\n"
	gem := observeChunks(t, NewCapture("gemini", "stream_generate_content", "text/event-stream; charset=utf-8", ""), []byte(gemini), 2, true)
	if gem.Terminal != "" || gem.Usage.Completeness != "partial" || gem.Usage.Counters["input"].Value != "" ||
		gem.Usage.Counters["output"].Value != "4" || gem.Usage.Previous["input"].Value != "10" || gem.Usage.Previous["input"].Event != 1 {
		t.Fatalf("Gemini report %+v, usage %+v", gem, gem.Usage)
	}
}

func TestStreamsDistinguishReportProtocolAndObservationGaps(t *testing.T) {
	chat := NewCapture("chat_completions", "generate", "text/event-stream", "")
	result := observeChunks(t, chat, []byte("data: {\"model\":\"m\",\"usage\":null}\n\ndata: [DONE]\n\n"), 4, true)
	if result.Terminal != "done" || result.Model != "m" || result.Usage == nil || result.Usage.Completeness != "null" {
		t.Fatalf("terminal without usage %+v", result)
	}

	responses := NewCapture("responses", "generate", "text/event-stream", "")
	raw := "data: " + strings.Repeat("x", maxFrame+10) + "\n\n" +
		"event: response.incomplete\ndata: {\"response\":{\"model\":\"late\",\"usage\":{\"input_tokens\":7,\"output_tokens\":0,\"total_tokens\":7}}}\n\n"
	result = observeChunks(t, responses, []byte(raw), 97, true)
	if result.Issue != "frame_limit" || result.Observation != "partial" || result.Terminal != "incomplete" ||
		result.Model != "late" || result.Usage.Counters["output"].Value != "0" || result.Usage.Completeness != "partial" {
		t.Fatalf("recovered framing report %+v, usage %+v", result, result.Usage)
	}

	chat = NewCapture("chat_completions", "generate", "text/event-stream", "")
	result = observeChunks(t, chat, []byte("data: {\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":0,\"total_tokens\":7}}\n\n"+
		"data: [DO"), 4, false)
	if result.Terminal != "" || result.Issue != "transport_incomplete" || result.Usage.Completeness != "partial" {
		t.Fatalf("incomplete transport %+v, usage %+v", result, result.Usage)
	}
}

func TestUsageViewsKeepDeliveryAndCompatibleSubtotalsIndependent(t *testing.T) {
	sample := func(native, operation, raw string) Attempt {
		c := NewCapture(native, operation, "application/json", "")
		_, _ = c.Write([]byte(raw))
		return Attempt{Native: native, Operation: operation, Report: c.Finish(true)}
	}
	request := Request{StartedAt: time.Now(), Attempts: []Attempt{
		sample("responses", "generate", "{\"usage\":{\"input_tokens\":0,\"output_tokens\":0,\"total_tokens\":0}}"),
		sample("chat_completions", "generate", "{\"usage\":{\"completion_tokens\":3,\"total_tokens\":3}}"),
		sample("messages", "count_tokens", "{\"input_tokens\":99}"),
		{},
	}, Delivery: &Delivery{State: "committed", Attempt: 2}}
	view := request.UsageViews()
	if view.Delivery == nil || view.Delivery.Counters["output"].Value != "3" || !view.Competing || view.Unclassified != 1 {
		t.Fatalf("views %+v", view)
	}
	openAI := view.Groups[1]
	if openAI.Semantics != "openai_generation" || openAI.Counters["input"] != (Subtotal{Value: "0", Completeness: "partial"}) ||
		openAI.Counters["output"] != (Subtotal{Value: "3", Completeness: "complete"}) || view.Groups[0].Counters["input_count"].Value != "99" {
		t.Fatalf("grouped sums %+v", view.Groups)
	}
}
