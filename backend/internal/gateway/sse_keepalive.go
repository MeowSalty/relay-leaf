package gateway

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"relay-leaf/backend/internal/database"
)

const maxPrecommitErrorBody = 64 << 10

var (
	sseKeepAliveFrame    = []byte(": keep-alive\n\n")
	sseKeepAliveInterval = func(routing database.Routing) time.Duration {
		return routing.SSEKeepAliveInterval()
	}
	sseKeepAlivePrecommitDelay = func(routing database.Routing) time.Duration {
		if !routing.SSEKeepAlivePrecommitEnabled() {
			return 0
		}
		if routing.SSEKeepAlivePrecommitDelaySec > 0 {
			return time.Duration(routing.SSEKeepAlivePrecommitDelaySec) * time.Second
		}
		return sseKeepAliveInterval(routing)
	}
)

func canInjectSSEKeepAlive(headers http.Header) bool {
	encoding := strings.TrimSpace(headers.Get("Content-Encoding"))
	return encoding == "" || strings.EqualFold(encoding, "identity")
}

func isStreamingRequest(op operation, req *http.Request, body []byte) bool {
	if op.native == database.NativeGemini {
		return op.endpoint.Operation == database.OperationStreamGenerateContent
	}
	if len(body) == 0 {
		return false
	}
	switch op.native {
	case database.NativeOpenAI:
		switch op.endpoint.Operation {
		case database.OperationResponses, database.OperationChatCompletions, database.OperationImagesGenerations:
			return jsonBoolTrue(req, body, "stream")
		case database.OperationAudioSpeech:
			return jsonStringEquals(req, body, "stream_format", "sse")
		default:
			return false
		}
	case database.NativeAnthropic:
		if op.endpoint.Operation != database.OperationMessages {
			return false
		}
		return jsonBoolTrue(req, body, "stream")
	default:
		return false
	}
}

func jsonBoolTrue(req *http.Request, body []byte, field string) bool {
	decoded, err := policyBody(req.Header, body)
	if err != nil {
		return false
	}
	value, present, valid := jsonMember(decoded, field)
	return valid && present && bytes.Equal(value, []byte("true"))
}

func jsonStringEquals(req *http.Request, body []byte, field, want string) bool {
	decoded, err := policyBody(req.Header, body)
	if err != nil {
		return false
	}
	value, present, valid := jsonMember(decoded, field)
	if !valid || !present {
		return false
	}
	got, ok := jsonModel(value)
	return ok && got == want
}

// sseBoundaryTracker tracks whether the last written upstream SSE bytes end on
// a complete event boundary (before any body bytes, or after a blank line).
type sseBoundaryTracker struct {
	started    bool
	lineBreaks int
	pendingCR  bool
}

func (t *sseBoundaryTracker) advance(p []byte) {
	if len(p) == 0 {
		return
	}
	t.started = true
	for _, b := range p {
		switch b {
		case '\n':
			if t.pendingCR {
				t.pendingCR = false
			} else if t.lineBreaks < 2 {
				t.lineBreaks++
			}
		case '\r':
			t.pendingCR = true
			if t.lineBreaks < 2 {
				t.lineBreaks++
			}
		default:
			t.pendingCR = false
			t.lineBreaks = 0
		}
	}
}

func (t *sseBoundaryTracker) safe() bool {
	return !t.started || (t.lineBreaks >= 2 && !t.pendingCR)
}

type sseKeepAliveWriter struct {
	dst      flushWriter
	interval time.Duration

	mu           sync.Mutex
	boundary     sseBoundaryTracker
	lastActivity time.Time
	closed       bool
	failed       bool

	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func newSSEStreamWriter(w http.ResponseWriter, headers http.Header, routing database.Routing) (io.Writer, func()) {
	interval := sseKeepAliveInterval(routing)
	if interval <= 0 || !canInjectSSEKeepAlive(headers) {
		return flushWriter{w}, func() {}
	}
	writer := startSSEKeepAliveWriter(w, interval)
	return writer, writer.Close
}

func startSSEKeepAliveWriter(w http.ResponseWriter, interval time.Duration) *sseKeepAliveWriter {
	writer := &sseKeepAliveWriter{
		dst:          flushWriter{w},
		interval:     interval,
		lastActivity: time.Now(),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
	}
	go writer.loop()
	return writer
}

func (w *sseKeepAliveWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.dst.Write(p)
	if n > 0 {
		w.boundary.advance(p[:n])
		w.lastActivity = time.Now()
	}
	if err != nil {
		w.failed = true
	}
	return n, err
}

func (w *sseKeepAliveWriter) Close() {
	w.closeOnce.Do(func() {
		w.mu.Lock()
		w.closed = true
		w.mu.Unlock()
		close(w.stop)
		<-w.done
	})
}

func (w *sseKeepAliveWriter) loop() {
	defer close(w.done)
	timer := time.NewTimer(w.interval)
	defer timer.Stop()
	for {
		select {
		case <-w.stop:
			return
		case <-timer.C:
			nextDelay, ok := w.tick()
			if !ok {
				return
			}
			timer.Reset(nextDelay)
		}
	}
}

func (w *sseKeepAliveWriter) tick() (time.Duration, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.failed {
		return 0, false
	}
	elapsed := time.Since(w.lastActivity)
	if elapsed < w.interval {
		return w.interval - elapsed, true
	}
	if w.boundary.safe() {
		if _, err := w.dst.Write(sseKeepAliveFrame); err != nil {
			w.failed = true
			return 0, false
		}
		w.lastActivity = time.Now()
	}
	return w.interval, true
}

type precommitState int

const (
	precommitIdle precommitState = iota
	precommitActive
	precommitStreaming
	precommitClosed
)

// precommitSSE coordinates request-scoped precommit SSE keep-alive across
// upstream attempts. Before the timer fires, no bytes are sent to the client
// and normal transparent forwarding/error handling applies unchanged. Once the
// timer fires, it commits HTTP 200 text/event-stream and periodically flushes
// ": keep-alive\n\n" until either a successful upstream SSE attempt takes over
// the stream or the request terminates with a protocol SSE error event.
type precommitSSE struct {
	http.ResponseWriter
	op       operation
	delay    time.Duration
	interval time.Duration

	mu           sync.Mutex
	state        precommitState
	boundary     sseBoundaryTracker
	lastActivity time.Time
	delivery     *responseDelivery
	failed       bool

	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func startPrecommitSSE(w http.ResponseWriter, op operation, delay, interval time.Duration) *precommitSSE {
	if delay <= 0 {
		delay = interval
	}
	p := &precommitSSE{
		ResponseWriter: w,
		op:             op,
		delay:          delay,
		interval:       interval,
		state:          precommitIdle,
		lastActivity:   time.Now(),
		stop:           make(chan struct{}),
		done:           make(chan struct{}),
	}
	go p.loop()
	return p
}

func (p *precommitSSE) Unwrap() http.ResponseWriter { return p.ResponseWriter }

func findPrecommit(w http.ResponseWriter) *precommitSSE {
	for cur := w; cur != nil; {
		if p, ok := cur.(*precommitSSE); ok {
			return p
		}
		unwrapper, ok := cur.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		cur = unwrapper.Unwrap()
	}
	return nil
}

func findDelivery(w http.ResponseWriter) *responseDelivery {
	for cur := w; cur != nil; {
		if d, ok := cur.(*responseDelivery); ok {
			return d
		}
		unwrapper, ok := cur.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		cur = unwrapper.Unwrap()
	}
	return nil
}

func (p *precommitSSE) stopLoop() {
	p.closeOnce.Do(func() {
		close(p.stop)
		<-p.done
	})
}

func (p *precommitSSE) Close() {
	p.mu.Lock()
	p.state = precommitClosed
	p.mu.Unlock()
	p.stopLoop()
}

// cancelIfIdle stops the precommit timer if headers have not yet been sent.
// It returns true if precommit was already triggered and cannot be undone.
func (p *precommitSSE) cancelIfIdle() bool {
	p.mu.Lock()
	if p.state == precommitIdle {
		p.state = precommitClosed
		p.mu.Unlock()
		p.stopLoop()
		return false
	}
	already := p.state == precommitActive || p.state == precommitStreaming
	p.mu.Unlock()
	return already
}

// handoff transitions a precommitted stream to an upstream attempt that is
// ready to deliver a 2xx text/event-stream response. If precommit has not fired
// yet, it cancels the precommit timer and returns (nil, false, true) so the
// caller performs normal commitUpstream + post-commit keep-alive. If precommit has
// fired and the upstream body uses an unsupported compression encoding, it
// writes an SSE error event and returns (nil, true, false) so the caller stops.
func (p *precommitSSE) handoff(w http.ResponseWriter, response *http.Response) (io.Writer, io.Reader, func(), bool, bool) {
	p.mu.Lock()
	switch p.state {
	case precommitIdle:
		p.state = precommitClosed
		p.mu.Unlock()
		p.stopLoop()
		return nil, response.Body, func() {}, false, true
	case precommitActive:
		reader, closeBody, err := preparePrecommittedBody(response)
		if err != nil {
			p.state = precommitClosed
			p.mu.Unlock()
			p.stopLoop()
			p.mu.Lock()
			defer p.mu.Unlock()
			if !p.failed {
				frame := formatPrecommitSSEError(p.op, http.StatusBadGateway, "upstream_encoding", err.Error(), nil)
				_, _ = (flushWriter{p.ResponseWriter}).Write(frame)
			}
			recordPrecommitGatewayError(p.ResponseWriter, http.StatusBadGateway, "upstream_encoding")
			return nil, nil, func() {}, true, false
		}
		delivery := findDelivery(w)
		if delivery != nil {
			delivery.started = true
		}
		p.delivery = delivery
		p.state = precommitStreaming
		p.mu.Unlock()
		return precommitStreamWriter{p}, reader, closeBody, true, true
	default:
		p.mu.Unlock()
		return nil, response.Body, func() {}, false, false
	}
}

type precommitStreamWriter struct{ p *precommitSSE }

func (w precommitStreamWriter) Write(data []byte) (int, error) {
	return w.p.writeStream(data)
}

func (p *precommitSSE) writeStream(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed {
		return 0, io.ErrClosedPipe
	}
	n, err := (flushWriter{p.ResponseWriter}).Write(data)
	if n > 0 {
		p.boundary.advance(data[:n])
		p.lastActivity = time.Now()
		if p.delivery != nil {
			p.delivery.progress = true
		}
	}
	if err != nil {
		p.failed = true
		if p.delivery != nil {
			p.delivery.failed = true
		}
	}
	return n, err
}

// writeGatewayError writes a protocol SSE error event if precommit already
// committed HTTP 200 to the client. If precommit has not fired yet, it cancels
// the precommit timer and returns false so gatewayError can write the normal
// HTTP status and JSON body.
func (p *precommitSSE) writeGatewayError(status int, code, message string) bool {
	p.mu.Lock()
	switch p.state {
	case precommitIdle:
		p.state = precommitClosed
		p.mu.Unlock()
		p.stopLoop()
		return false
	case precommitActive:
		p.state = precommitClosed
		p.mu.Unlock()
		p.stopLoop()
		p.mu.Lock()
		defer p.mu.Unlock()
		if !p.failed {
			frame := formatPrecommitSSEError(p.op, status, code, message, nil)
			_, _ = (flushWriter{p.ResponseWriter}).Write(frame)
		}
		recordPrecommitGatewayError(p.ResponseWriter, status, code)
		return true
	case precommitStreaming:
		p.mu.Unlock()
		return true
	default:
		p.mu.Unlock()
		return false
	}
}

// handleNonStreamResponse handles an upstream response that cannot be relayed
// as a 2xx text/event-stream (for example 4xx/5xx or non-SSE body). If
// precommit has not fired yet, it cancels the timer and returns false so the
// caller commits the real upstream status and body unchanged.
func (p *precommitSSE) handleNonStreamResponse(response *http.Response) bool {
	p.mu.Lock()
	switch p.state {
	case precommitIdle:
		p.state = precommitClosed
		p.mu.Unlock()
		p.stopLoop()
		return false
	case precommitActive:
		p.state = precommitClosed
		p.mu.Unlock()
		p.stopLoop()
		body := readBoundedUpstreamErrorBody(response)
		status := response.StatusCode
		code := "upstream_error"
		message := http.StatusText(status)
		if status >= 200 && status < 300 {
			code = "unexpected_response_content_type"
			message = "upstream returned a non-SSE response after SSE keep-alive precommit"
		}
		if message == "" {
			message = "upstream request failed"
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if !p.failed {
			frame := formatPrecommitSSEError(p.op, status, code, message, body)
			_, _ = (flushWriter{p.ResponseWriter}).Write(frame)
		}
		logicalStatus := status
		if logicalStatus < 400 {
			logicalStatus = http.StatusBadGateway
		}
		recordPrecommitGatewayError(p.ResponseWriter, logicalStatus, code)
		return true
	default:
		p.mu.Unlock()
		return false
	}
}

func (p *precommitSSE) loop() {
	defer close(p.done)
	timer := time.NewTimer(p.delay)
	defer timer.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-timer.C:
			nextDelay, ok := p.tick()
			if !ok {
				return
			}
			timer.Reset(nextDelay)
		}
	}
}

func (p *precommitSSE) tick() (time.Duration, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state == precommitClosed || p.failed {
		return 0, false
	}
	if p.state == precommitIdle {
		elapsed := time.Since(p.lastActivity)
		if elapsed < p.delay {
			return p.delay - elapsed, true
		}
		header := p.ResponseWriter.Header()
		header.Set("Content-Type", "text/event-stream; charset=utf-8")
		header.Set("Cache-Control", "no-cache")
		header.Set("X-Accel-Buffering", "no")
		p.ResponseWriter.WriteHeader(http.StatusOK)
		p.state = precommitActive
		if _, err := (flushWriter{p.ResponseWriter}).Write(sseKeepAliveFrame); err != nil {
			p.failed = true
			return 0, false
		}
		p.lastActivity = time.Now()
		return p.interval, true
	}
	elapsed := time.Since(p.lastActivity)
	if elapsed < p.interval {
		return p.interval - elapsed, true
	}
	if p.boundary.safe() {
		if _, err := (flushWriter{p.ResponseWriter}).Write(sseKeepAliveFrame); err != nil {
			p.failed = true
			if p.delivery != nil {
				p.delivery.failed = true
			}
			return 0, false
		}
		p.lastActivity = time.Now()
	}
	return p.interval, true
}

func readBoundedUpstreamErrorBody(response *http.Response) []byte {
	if response == nil || response.Body == nil {
		return nil
	}
	var reader io.Reader = response.Body
	if strings.EqualFold(strings.TrimSpace(response.Header.Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(response.Body)
		if err != nil {
			return nil
		}
		defer func() { _ = gz.Close() }()
		reader = gz
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxPrecommitErrorBody+1))
	if err != nil || len(data) == 0 || len(data) > maxPrecommitErrorBody {
		return nil
	}
	return data
}

func preparePrecommittedBody(response *http.Response) (io.Reader, func(), error) {
	encoding := strings.TrimSpace(response.Header.Get("Content-Encoding"))
	if encoding == "" || strings.EqualFold(encoding, "identity") {
		return response.Body, func() {}, nil
	}
	if strings.EqualFold(encoding, "gzip") {
		gz, err := gzip.NewReader(response.Body)
		if err != nil {
			return nil, func() {}, err
		}
		return gz, func() { _ = gz.Close() }, nil
	}
	return nil, func() {}, errors.New("unsupported compressed SSE after precommit")
}

func compactJSONObject(raw []byte) ([]byte, map[string]json.RawMessage) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || len(obj) == 0 {
		return nil, nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, nil
	}
	return compact.Bytes(), obj
}

func formatPrecommitSSEError(op operation, status int, code, message string, upstreamBody []byte) []byte {
	if status <= 0 {
		status = http.StatusBadGateway
	}
	if code == "" {
		code = "upstream_error"
	}
	if message == "" {
		message = "upstream request failed"
	}
	compact, obj := compactJSONObject(upstreamBody)
	switch op.native {
	case database.NativeGemini:
		if compact != nil && obj["error"] != nil {
			return append(append([]byte("data: "), compact...), '\n', '\n')
		}
		payload, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"code":    status,
				"message": message,
				"status":  strings.ToUpper(strings.ReplaceAll(code, " ", "_")),
			},
		})
		return append(append([]byte("data: "), payload...), '\n', '\n')
	case database.NativeAnthropic:
		if compact != nil && bytes.Equal(bytes.TrimSpace(obj["type"]), []byte(`"error"`)) && obj["error"] != nil {
			return append(append([]byte("event: error\ndata: "), compact...), '\n', '\n')
		}
		payload, _ := json.Marshal(map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    code,
				"message": message,
			},
		})
		return append(append([]byte("event: error\ndata: "), payload...), '\n', '\n')
	case database.NativeOpenAI:
		if op.endpoint.Operation == database.OperationChatCompletions {
			// OpenAI Chat Completions: emit structured error chunk without [DONE].
			if compact != nil && obj["error"] != nil {
				return append(append([]byte("data: "), compact...), '\n', '\n')
			}
			payload, _ := json.Marshal(map[string]any{
				"error": map[string]any{
					"message": message,
					"type":    code,
					"code":    code,
				},
			})
			return append(append([]byte("data: "), payload...), '\n', '\n')
		}
		// OpenAI Responses / Images Generations / Audio Speech SSE: event: error frame.
		if compact != nil && bytes.Equal(bytes.TrimSpace(obj["type"]), []byte(`"error"`)) {
			return append(append([]byte("event: error\ndata: "), compact...), '\n', '\n')
		}
		payload, _ := json.Marshal(map[string]any{
			"type":    "error",
			"code":    code,
			"message": message,
		})
		return append(append([]byte("event: error\ndata: "), payload...), '\n', '\n')
	default:
		if compact != nil && obj["error"] != nil {
			return append(append([]byte("data: "), compact...), '\n', '\n')
		}
		payload, _ := json.Marshal(map[string]any{
			"error": map[string]any{
				"message": message,
				"type":    code,
				"code":    code,
			},
		})
		return append(append([]byte("data: "), payload...), '\n', '\n')
	}
}
