package gateway

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
)

type firstBodyFlush struct {
	*httptest.ResponseRecorder
	ready chan struct{}
}

func (w *firstBodyFlush) Flush() {
	w.ResponseRecorder.Flush()
	if w.ready != nil && w.Body.Len() > 0 {
		close(w.ready)
		w.ready = nil
	}
}

func TestResponsesLargeUsageThroughGateway(t *testing.T) {
	response := func(size int) string {
		return `{"output":[{"type":"message","content":[{"type":"output_text","text":"` + strings.Repeat("x", size) +
			`"}]}],"model":"reported","status":"completed","usage":{"input_tokens":17,"output_tokens":25,"total_tokens":42}}`
	}
	completed := func(size int) string {
		return "event: response.completed\ndata: " + `{"type":"response.completed","response":` + response(size) + "}\n\n"
	}
	const delta = "event: response.output_text.delta\ndata: " + `{"type":"response.output_text.delta","delta":"x"}` + "\n\n"
	const unnamedDelta = "data: " + `{"type":"response.output_text.delta","delta":"x"}` + "\n\n"
	for _, tc := range []struct {
		name, body         string
		stream, compressed bool
		splitAt            int
	}{
		{name: "long_sse", stream: true, body: strings.Repeat(delta, 4097) + completed(1)},
		{name: "long_unnamed_sse", stream: true, body: strings.Repeat(unnamedDelta, 4097) + completed(1)},
		{name: "large_completed", stream: true, body: completed(80 << 10), splitAt: 16 << 10},
		{name: "large_json", body: response(300 << 10)},
		{name: "gzip_sse", stream: true, compressed: true, body: strings.Repeat(delta, 3200) + completed(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			wire := []byte(tc.body)
			if tc.compressed {
				var buf bytes.Buffer
				zw := gzip.NewWriter(&buf)
				if _, err := zw.Write(wire); err != nil {
					t.Fatal(err)
				}
				if err := zw.Close(); err != nil {
					t.Fatal(err)
				}
				wire = buf.Bytes()
			}
			flushed := make(chan struct{})
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				if tc.compressed {
					w.Header().Set("Content-Encoding", "gzip")
				}
				if tc.splitAt > 0 {
					// The client must see the first bytes before the upstream
					// sends the rest of this event, including its usage.
					_, _ = w.Write(wire[:tc.splitAt])
					w.(http.Flusher).Flush()
					select {
					case <-flushed:
					case <-r.Context().Done():
						return
					case <-time.After(3 * time.Second):
						t.Error("gateway held the stream until the end of the event")
					}
				}
				_, _ = w.Write(wire[tc.splitAt:])
			}))
			t.Cleanup(upstream.Close)
			store, _ := openGatewayTestStore(t, "observations.db")
			_, key, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
				Upstream: database.UpstreamConfig{Connections: map[database.NativeInterface]database.UpstreamConnection{
					database.NativeOpenAI: {BaseURL: upstream.URL, Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationResponses}: "/v1/responses"}},
				}},
				Credential: database.NewMinimalAccessCredential{
					Material:       "fixture-token",
					Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
					ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {}},
				},
				NativePassthroughMode: database.NativePassthroughAny,
			})
			if err != nil {
				t.Fatal(err)
			}
			rt := NewRuntime(store)
			t.Cleanup(rt.transport.CloseIdleConnections)
			if err := rt.Refresh(ctx); err != nil {
				t.Fatal(err)
			}
			body := `{"model":"wire"}`
			if tc.stream {
				body = `{"model":"wire","stream":true}`
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Content-Type", "application/json")
			if tc.compressed {
				req.Header.Set("Accept-Encoding", "gzip")
			}
			out := &firstBodyFlush{httptest.NewRecorder(), flushed}
			rt.ServeHTTP(out, req)
			if out.Code != http.StatusOK || !bytes.Equal(out.Body.Bytes(), wire) {
				t.Fatalf("response changed: status=%d bytes=%d want=%d", out.Code, out.Body.Len(), len(wire))
			}
			if tc.compressed && out.Header().Get("Content-Encoding") != "gzip" {
				t.Fatal("lost gzip content encoding")
			}

			rt.flushObservationBatch(ctx, []observation.Request{drainObservation(t, rt)})
			items, err := store.Observations(ctx, database.ObservationQuery{Limit: 2})
			if err != nil || len(items) != 1 {
				t.Fatalf("saved observations=%d err=%v", len(items), err)
			}
			var saved struct {
				observation.Request
				Views observation.UsageViews `json:"usage_views"`
			}
			if err := json.Unmarshal(items[0], &saved); err != nil {
				t.Fatal(err)
			}
			if len(saved.Attempts) != 1 {
				t.Fatalf("attempts=%d, want 1", len(saved.Attempts))
			}
			a := saved.Attempts[0]
			if a.ReportedModel != "reported" || a.Report.Terminal != "completed" || a.Report.Observation != "observed" || a.Report.Issue != "" {
				t.Fatalf("reported model=%q report=%+v", a.ReportedModel, a.Report)
			}
			if u := a.Usage; u == nil || u.Completeness != "complete" || u.Counters["input"].Value != "17" || u.Counters["output"].Value != "25" || u.Counters["total"].Value != "42" {
				t.Fatalf("saved usage=%+v", u)
			}
			v := saved.Views
			if v.Delivery == nil || v.Delivery.Counters["total"].Value != "42" || len(v.Groups) != 1 || v.Groups[0].Counters["total"] != (observation.Subtotal{Value: "42", Completeness: "complete"}) {
				t.Fatalf("saved usage views=%+v", v)
			}
		})
	}
}
