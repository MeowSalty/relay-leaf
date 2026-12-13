package gateway

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"relay-leaf/backend/internal/database"
)

var (
	sseKeepAliveFrame    = []byte(": keep-alive\n\n")
	sseKeepAliveInterval = func(routing database.Routing) time.Duration {
		return routing.SSEKeepAliveInterval()
	}
)

func canInjectSSEKeepAlive(headers http.Header) bool {
	encoding := strings.TrimSpace(headers.Get("Content-Encoding"))
	return encoding == "" || strings.EqualFold(encoding, "identity")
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
