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
	// Hide bytes.Buffer.ReadFrom so io.CopyBuffer honors the requested splits.
	if _, err := io.CopyBuffer(struct{ io.Writer }{&delivered}, tee, make([]byte, size)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(delivered.Bytes(), raw) {
		t.Fatal("observation changed the delivered bytes")
	}
	return capture.Finish(complete, 0)
}

func TestNativeJSONReportsAndSeparateCounting(t *testing.T) {
	cases := []struct {
		native, operation, body, model, role, counter, value string
	}{
		{"openai", "responses", "{\"model\":\"r\",\"status\":\"completed\",\"usage\":{\"input_tokens\":9007199254740997,\"output_tokens\":0,\"total_tokens\":9007199254740997},\"other\":{\"keep\":true}}", "r", "generation", "input", "9007199254740997"},
		{"openai", "responses_compact", "{\"model\":\"not_reported\",\"usage\":{\"input_tokens\":1,\"output_tokens\":0,\"total_tokens\":1}}", "", "compact", "output", "0"},
		{"openai", "responses_input_tokens", "{\"object\":\"response.input_tokens\",\"input_tokens\":42}", "", "count", "input_count", "42"},
		{"openai", "embeddings", "{\"model\":\"text-embedding-3-small\",\"usage\":{\"prompt_tokens\":8,\"total_tokens\":8}}", "text-embedding-3-small", "embedding", "input", "8"},
		{"openai", "images_generations", "{\"created\":123,\"usage\":{\"input_tokens\":5,\"output_tokens\":10,\"total_tokens\":15}}", "", "image", "total", "15"},
		{"gemini", "count_tokens", "{\"modelVersion\":\"not_reported\",\"totalTokens\":12,\"cachedContentTokenCount\":2}", "", "count", "total_count", "12"},
		{"anthropic", "count_tokens", "{\"model\":\"not_reported\",\"input_tokens\":0}", "", "count", "input_count", "0"},
	}
	for _, tt := range cases {
		t.Run(tt.native+"/"+tt.operation, func(t *testing.T) {
			result := observeChunks(t, NewCapture(tt.native, tt.operation, "application/json", "", 0), []byte(tt.body), 7, true)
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
	result := observeChunks(t, NewCapture("openai", "chat_completions", "application/json", "gzip", 0), compressed.Bytes(), 3, true)
	if result.Model != "z" || result.Usage.Counters["total"].Value != "3" {
		t.Fatalf("gzip report %+v", result)
	}
	result = observeChunks(t, NewCapture("openai", "chat_completions", "application/json", "gzip", 0), []byte("unreadable"), 3, true)
	if result.Observation != "unknown" || result.Issue != "gzip_decode" {
		t.Fatalf("gzip error report %+v", result)
	}
}

func TestStreamingCumulationAndGeminiPreviousEvidence(t *testing.T) {
	messages := "event: message_start\r\ndata: {\"message\":{\"model\":\"m\",\"usage\":{\"input_tokens\":12,\"output_tokens\":0,\"cache_read_input_tokens\":8}}}\r\n\r\n" +
		"event: message_delta\ndata: {\"usage\":{\"output_tokens\":4}}\n\n" +
		"event: message_delta\ndata: {\"usage\":{\"output_tokens\":6}}\n\n" +
		"event: message_stop\ndata: {}\n\n"
	msg := observeChunks(t, NewCapture("anthropic", "messages", "text/event-stream", "", 0), []byte(messages), 1, true)
	if msg.Model != "m" || msg.Terminal != "stopped" || msg.Usage.Completeness != "complete" ||
		msg.Usage.Counters["output"].Value != "6" || msg.Usage.Counters["output"].Event != 3 ||
		msg.Usage.Counters["input"].Event != 1 || msg.Usage.Counters["cache_read_input"].Value != "8" {
		t.Fatalf("Messages report %+v, usage %+v", msg, msg.Usage)
	}

	gemini := "data: {\"modelVersion\":\"m\",\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":2}}\n\n" +
		"data: {\"usageMetadata\":{\"candidatesTokenCount\":4}}\n\n" +
		"data: {\"usageMetadata\":{\"promptTokenCount\":-2}}\n\n"
	gem := observeChunks(t, NewCapture("gemini", "stream_generate_content", "text/event-stream; charset=utf-8", "", 0), []byte(gemini), 2, true)
	if gem.Terminal != "" || gem.Usage.Completeness != "partial" || gem.Usage.Counters["input"].Value != "" ||
		gem.Usage.Counters["output"].Value != "4" || gem.Usage.Previous["input"].Value != "10" || gem.Usage.Previous["input"].Event != 1 {
		t.Fatalf("Gemini report %+v, usage %+v", gem, gem.Usage)
	}
}

func TestStreamsDistinguishReportProtocolAndObservationGaps(t *testing.T) {
	chat := NewCapture("openai", "chat_completions", "text/event-stream", "", 0)
	result := observeChunks(t, chat, []byte("data: {\"model\":\"m\",\"usage\":null}\n\ndata: [DONE]\n\n"), 4, true)
	if result.Terminal != "done" || result.Model != "m" || result.Usage == nil || result.Usage.Completeness != "null" {
		t.Fatalf("terminal without usage %+v", result)
	}

	responses := NewCapture("openai", "responses", "text/event-stream", "", 0)
	raw := "event: " + strings.Repeat("x", maxEventName+1) + "\ndata: {}\n\n" +
		"event: response.incomplete\ndata: {\"response\":{\"model\":\"late\",\"usage\":{\"input_tokens\":7,\"output_tokens\":0,\"total_tokens\":7}}}\n\n"
	result = observeChunks(t, responses, []byte(raw), 97, true)
	if result.Issue != "frame_limit" || result.Observation != "partial" || result.Terminal != "incomplete" ||
		result.Model != "late" || result.Usage.Counters["output"].Value != "0" || !result.Usage.Counters["output"].Incomplete || result.Usage.Completeness != "partial" {
		t.Fatalf("recovered framing report %+v, usage %+v", result, result.Usage)
	}

	chat = NewCapture("openai", "chat_completions", "text/event-stream", "", 0)
	result = observeChunks(t, chat, []byte("data: {\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":0,\"total_tokens\":7}}\n\n"+
		"data: [DO"), 4, false)
	if result.Terminal != "" || result.Issue != "transport_incomplete" || result.Usage.Completeness != "partial" || !result.Usage.Counters["output"].Incomplete {
		t.Fatalf("incomplete transport %+v, usage %+v", result, result.Usage)
	}
}

func TestUsageViewsKeepDeliveryAndCompatibleSubtotalsIndependent(t *testing.T) {
	sample := func(native, operation, raw string) Attempt {
		c := NewCapture(native, operation, "application/json", "", 0)
		_, _ = c.Write([]byte(raw))
		return Attempt{Native: native, Operation: operation, Report: c.Finish(true, 0)}
	}
	request := Request{StartedAt: time.Now(), Attempts: []Attempt{
		sample("openai", "responses", "{\"usage\":{\"input_tokens\":0,\"output_tokens\":0,\"total_tokens\":0}}"),
		sample("openai", "chat_completions", "{\"usage\":{\"completion_tokens\":3,\"total_tokens\":3}}"),
		sample("anthropic", "count_tokens", "{\"input_tokens\":99}"),
		{},
	}, Delivery: &Delivery{State: "committed", Attempt: 2}}
	view := request.UsageViews()
	if view.Delivery == nil || view.Delivery.Counters["output"].Value != "3" || !view.Competing || view.Unclassified != 1 {
		t.Fatalf("views %+v", view)
	}
	openAI := view.Groups[1]
	if openAI.Semantics != "openai_generation" || openAI.Counters["input"] != (Subtotal{Value: "0", Completeness: "partial"}) ||
		openAI.Counters["output"] != (Subtotal{Value: "3", Completeness: "complete"}) ||
		view.Groups[0].Semantics != "anthropic/count_tokens" || view.Groups[0].Counters["input_count"].Value != "99" {
		t.Fatalf("grouped sums %+v", view.Groups)
	}
}

func TestAuxiliaryOperationsAndBinarySkipObservation(t *testing.T) {
	t.Run("moderations_model_without_usage_no_issue", func(t *testing.T) {
		report := observeChunks(t, NewCapture("openai", "moderations", "application/json", "", 0), []byte(`{"id":"modr-1","model":"omni-moderation-latest","results":[{"flagged":false}]}`), 11, true)
		if report.Observation != "observed" || report.Model != "omni-moderation-latest" || report.Usage != nil || report.Issue != "" {
			t.Fatalf("moderations report = %+v", report)
		}
	})

	t.Run("images_generations_json_without_usage_no_issue", func(t *testing.T) {
		report := observeChunks(t, NewCapture("openai", "images_generations", "application/json", "", 0), []byte(`{"created":1,"data":[{"url":"https://example.test/1.png"}]}`), 11, true)
		if report.Observation != "missing" || report.Usage != nil || report.Issue != "" {
			t.Fatalf("images without usage report = %+v", report)
		}
	})

	t.Run("images_generations_sse_completed_and_error", func(t *testing.T) {
		stream := "event: image_generation.partial_image\ndata: {\"b64_json\":\"abc\"}\n\n" +
			"event: image_generation.completed\ndata: {\"type\":\"image_generation.completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":20,\"total_tokens\":30}}\n\n"
		report := observeChunks(t, NewCapture("openai", "images_generations", "text/event-stream", "", 0), []byte(stream), 7, true)
		if report.Terminal != "completed" || report.Observation != "observed" || report.Usage == nil ||
			report.Usage.Role != "image" || report.Usage.Completeness != "complete" ||
			report.Usage.Counters["input"].Value != "10" || report.Usage.Counters["output"].Value != "20" || report.Usage.Counters["total"].Value != "30" {
			t.Fatalf("images sse report = %+v, usage = %+v", report, report.Usage)
		}
		errReport := observeChunks(t, NewCapture("openai", "images_generations", "text/event-stream", "", 0), []byte("event: error\ndata: {\"type\":\"error\",\"code\":\"failed\"}\n\n"), 7, true)
		if errReport.Terminal != "error" || errReport.Observation != "observed" || errReport.Issue != "" {
			t.Fatalf("images sse error report = %+v", errReport)
		}
	})

	t.Run("audio_speech_sse_done_and_error", func(t *testing.T) {
		stream := "event: speech.audio.delta\ndata: {\"audio\":\"AAAA\"}\n\n" +
			"event: speech.audio.done\ndata: {\"type\":\"speech.audio.done\",\"usage\":{\"input_tokens\":12,\"output_tokens\":34,\"total_tokens\":46}}\n\n"
		report := observeChunks(t, NewCapture("openai", "audio_speech", "text/event-stream", "", 0), []byte(stream), 9, true)
		if report.Terminal != "done" || report.Observation != "observed" || report.Usage == nil ||
			report.Usage.Role != "audio" || report.Usage.Completeness != "complete" ||
			report.Usage.Counters["input"].Value != "12" || report.Usage.Counters["output"].Value != "34" || report.Usage.Counters["total"].Value != "46" {
			t.Fatalf("audio sse report = %+v, usage = %+v", report, report.Usage)
		}
		errReport := observeChunks(t, NewCapture("openai", "audio_speech", "text/event-stream", "", 0), []byte("event: error\ndata: {\"type\":\"error\",\"code\":\"failed\"}\n\n"), 9, true)
		if errReport.Terminal != "error" || errReport.Observation != "observed" || errReport.Issue != "" {
			t.Fatalf("audio sse error report = %+v", errReport)
		}
	})

	t.Run("binary_and_gemini_embeddings_skip_body_zero_buffer", func(t *testing.T) {
		bigBinary := bytes.Repeat([]byte{0xff, 0xfb, 0x90, 0x00}, (maxErrorPrefix/4)+1024)
		cases := []struct {
			name, native, op, contentType string
		}{
			{"audio_mpeg", "openai", "audio_speech", "audio/mpeg"},
			{"audio_wav_params", "openai", "audio_speech", "AUDIO/WAV; charset=binary"},
			{"octet_stream", "openai", "audio_speech", "application/octet-stream"},
			{"image_png", "openai", "images_generations", "image/png"},
			{"video_mp4", "openai", "audio_speech", "video/mp4"},
			{"gemini_embed", "gemini", "embed_content", "application/json"},
			{"gemini_batch_embed", "gemini", "batch_embed_contents", "application/json"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c := NewCapture(tc.native, tc.op, tc.contentType, "gzip", 0)
				if !c.skipBody {
					t.Fatalf("expected skipBody=true for %s/%s (%s)", tc.native, tc.op, tc.contentType)
				}
				n, err := c.Write(bigBinary)
				if err != nil || n != len(bigBinary) {
					t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(bigBinary))
				}
				if len(c.prefix) != 0 {
					t.Fatalf("expected zero prefix buffering, got %d bytes", len(c.prefix))
				}
				report := c.Finish(true, 0)
				if report.Observation != "not_applicable" || report.Issue != "" || report.Usage != nil {
					t.Fatalf("complete skipBody report = %+v", report)
				}

				cIncomplete := NewCapture(tc.native, tc.op, tc.contentType, "", 0)
				_, _ = cIncomplete.Write(bigBinary[:128])
				incReport := cIncomplete.Finish(false, 0)
				if incReport.Observation != "partial" || incReport.Issue != "transport_incomplete" {
					t.Fatalf("incomplete skipBody report = %+v", incReport)
				}
			})
		}
	})

	t.Run("non_stream_operations_ignore_sse_content_type", func(t *testing.T) {
		for _, tc := range []struct{ native, op string }{
			{"openai", "responses_compact"},
			{"openai", "responses_input_tokens"},
			{"openai", "embeddings"},
			{"openai", "moderations"},
			{"anthropic", "count_tokens"},
			{"gemini", "generate"},
			{"gemini", "count_tokens"},
			{"gemini", "embed_content"},
			{"gemini", "batch_embed_contents"},
		} {
			c := NewCapture(tc.native, tc.op, "text/event-stream", "", 0)
			if c.stream {
				t.Fatalf("expected stream=false for %s/%s", tc.native, tc.op)
			}
		}
	})
}

func TestAllTwelveSemanticsGroups(t *testing.T) {
	cases := []struct {
		native, operation, wantKey string
		body, contentType          string
		wantCounter                string
		wantValue                  string
		expectEmptyCounters        bool
	}{
		{"openai", "responses", "openai_generation", `{"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`, "application/json", "total", "3", false},
		{"openai", "chat_completions", "openai_generation", `{"usage":{"prompt_tokens":4,"completion_tokens":5,"total_tokens":9}}`, "application/json", "total", "9", false},
		{"anthropic", "messages", "anthropic_generation", `{"usage":{"input_tokens":6,"output_tokens":7}}`, "application/json", "output", "7", false},
		{"gemini", "generate", "gemini_generation", `{"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":9,"totalTokenCount":17}}`, "application/json", "total", "17", false},
		{"gemini", "stream_generate_content", "gemini_generation", `data: {"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2,"totalTokenCount":3}}` + "\n\n", "text/event-stream", "total", "3", false},
		{"openai", "responses_compact", "openai/responses_compact", `{"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`, "application/json", "total", "12", false},
		{"openai", "responses_input_tokens", "openai/responses_input_tokens", `{"input_tokens":55}`, "application/json", "input_count", "55", false},
		{"openai", "embeddings", "openai/embeddings", `{"model":"text-embedding-3-small","usage":{"prompt_tokens":11,"total_tokens":11}}`, "application/json", "input", "11", false},
		{"openai", "images_generations", "openai/images_generations", `{"created":1,"data":[]}`, "application/json", "", "", true},
		{"openai", "audio_speech", "openai/audio_speech", "binary-audio", "audio/mpeg", "", "", true},
		{"openai", "moderations", "openai/moderations", `{"model":"omni-moderation-latest","results":[]}`, "application/json", "", "", true},
		{"anthropic", "count_tokens", "anthropic/count_tokens", `{"input_tokens":21}`, "application/json", "input_count", "21", false},
		{"gemini", "count_tokens", "gemini/count_tokens", `{"totalTokens":33}`, "application/json", "total_count", "33", false},
		{"gemini", "embed_content", "gemini/embeddings", `{"embedding":{"values":[0.1,0.2]}}`, "application/json", "", "", true},
		{"gemini", "batch_embed_contents", "gemini/embeddings", `{"embeddings":[{"values":[0.1]}]}`, "application/json", "", "", true},
	}
	seenKeys := make(map[string]bool)
	for _, tc := range cases {
		t.Run(tc.native+"/"+tc.operation, func(t *testing.T) {
			c := NewCapture(tc.native, tc.operation, tc.contentType, "", 0)
			_, _ = c.Write([]byte(tc.body))
			attempt := Attempt{Native: tc.native, Operation: tc.operation, Report: c.Finish(true, 0)}
			group, ok := attempt.UsageGroup()
			if !ok {
				t.Fatalf("expected UsageGroup for %s/%s", tc.native, tc.operation)
			}
			if group.Semantics != tc.wantKey {
				t.Fatalf("semantics = %q, want %q", group.Semantics, tc.wantKey)
			}
			seenKeys[group.Semantics] = true
			if tc.expectEmptyCounters {
				if len(group.Counters) != 0 {
					t.Fatalf("expected empty counters for %s, got %+v", tc.wantKey, group.Counters)
				}
			} else if group.Counters[tc.wantCounter].Value != tc.wantValue {
				t.Fatalf("counter %q = %+v, want %q", tc.wantCounter, group.Counters[tc.wantCounter], tc.wantValue)
			}
		})
	}
	if len(seenKeys) != 12 {
		t.Fatalf("covered %d distinct semantics keys, want 12: %v", len(seenKeys), seenKeys)
	}
}

func TestUnfinalizedCompletenessAndAggregation(t *testing.T) {
	geminiEOF := observeChunks(t, NewCapture("gemini", "stream_generate_content", "text/event-stream", "", 0),
		[]byte("data: {\"modelVersion\":\"gemini-2.5-pro\",\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":5,\"totalTokenCount\":15}}\n\n"), 8, true)
	if geminiEOF.Usage == nil || geminiEOF.Usage.Completeness != "unfinalized" {
		t.Fatalf("gemini EOF usage = %+v, want completeness=unfinalized", geminiEOF.Usage)
	}
	for name, counter := range geminiEOF.Usage.Counters {
		if counter.Incomplete {
			t.Fatalf("gemini EOF counter %q unexpectedly marked incomplete: %+v", name, counter)
		}
	}

	geminiIncomplete := observeChunks(t, NewCapture("gemini", "stream_generate_content", "text/event-stream", "", 0),
		[]byte("data: {\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":5,\"totalTokenCount\":15}}\n\n"), 8, false)
	if geminiIncomplete.Usage == nil || geminiIncomplete.Usage.Completeness != "partial" || !geminiIncomplete.Usage.Counters["total"].Incomplete {
		t.Fatalf("gemini transport_incomplete usage = %+v, want partial with Incomplete=true", geminiIncomplete.Usage)
	}

	geminiJSON := observeChunks(t, NewCapture("gemini", "generate", "application/json", "", 0),
		[]byte(`{"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":3,"totalTokenCount":5}}`), 8, true)

	// complete + unfinalized => unfinalized
	reqUnfinalized := Request{StartedAt: time.Now(), Attempts: []Attempt{
		{Native: "gemini", Operation: "generate", Report: geminiJSON},
		{Native: "gemini", Operation: "stream_generate_content", Report: geminiEOF},
	}}
	viewUnfinalized := reqUnfinalized.UsageViews()
	if len(viewUnfinalized.Groups) != 1 || viewUnfinalized.Groups[0].Counters["total"] != (Subtotal{Value: "20", Completeness: "unfinalized"}) {
		t.Fatalf("complete+unfinalized groups = %+v", viewUnfinalized.Groups)
	}

	// unfinalized + partial => partial
	reqPartial := Request{StartedAt: time.Now(), Attempts: []Attempt{
		{Native: "gemini", Operation: "stream_generate_content", Report: geminiEOF},
		{Native: "gemini", Operation: "stream_generate_content", Report: geminiIncomplete},
	}}
	viewPartial := reqPartial.UsageViews()
	if len(viewPartial.Groups) != 1 || viewPartial.Groups[0].Counters["total"] != (Subtotal{Value: "30", Completeness: "partial"}) {
		t.Fatalf("unfinalized+partial groups = %+v", viewPartial.Groups)
	}
}
