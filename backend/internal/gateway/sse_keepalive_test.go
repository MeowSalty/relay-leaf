package gateway

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
)

type syncResponseRecorder struct {
	mu       sync.Mutex
	header   http.Header
	body     bytes.Buffer
	flushes  int
	status   int
	writeErr error
}

func newSyncResponseRecorder() *syncResponseRecorder {
	return &syncResponseRecorder{header: make(http.Header)}
}

func (r *syncResponseRecorder) Header() http.Header { return r.header }

func (r *syncResponseRecorder) WriteHeader(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status == 0 {
		r.status = status
	}
}

func (r *syncResponseRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.writeErr != nil {
		return 0, r.writeErr
	}
	return r.body.Write(p)
}

func (r *syncResponseRecorder) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushes++
}

func (r *syncResponseRecorder) BodyString() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

func (r *syncResponseRecorder) Flushes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flushes
}

func TestSSEBoundaryTracker(t *testing.T) {
	var tracker sseBoundaryTracker
	if !tracker.safe() {
		t.Fatal("expected initial state before first byte to be safe")
	}

	tracker.advance([]byte("data: {\"partial\":"))
	if tracker.safe() {
		t.Fatal("expected mid-line chunk to be unsafe")
	}

	tracker.advance([]byte("1}\n"))
	if tracker.safe() {
		t.Fatal("expected single LF to be unsafe")
	}

	tracker.advance([]byte("\n"))
	if !tracker.safe() {
		t.Fatal("expected double LF across chunks to be safe")
	}

	// Split CRLFCRLF across chunks: ending on trailing CR must stay unsafe.
	tracker.advance([]byte("data: ok\r"))
	if tracker.safe() {
		t.Fatal("expected single CR to be unsafe")
	}
	tracker.advance([]byte("\n\r"))
	if tracker.safe() {
		t.Fatal("expected CRLF+CR with pending LF to be unsafe")
	}
	tracker.advance([]byte("\n"))
	if !tracker.safe() {
		t.Fatal("expected completed CRLFCRLF to be safe")
	}
}

func TestSSEKeepAliveWriterInjectsAtBoundaryAndSkipsMidFrame(t *testing.T) {
	rec := newSyncResponseRecorder()
	writer := startSSEKeepAliveWriter(rec, 25*time.Millisecond)
	defer writer.Close()

	// Idle before first upstream event should inject at least one keep-alive comment.
	time.Sleep(70 * time.Millisecond)
	beforeFirst := rec.BodyString()
	if !strings.Contains(beforeFirst, ": keep-alive\n\n") {
		t.Fatalf("expected keep-alive before first event, got %q", beforeFirst)
	}
	if rec.Flushes() == 0 {
		t.Fatal("expected keep-alive to flush response writer")
	}

	// Mid-frame stall must NOT inject keep-alive.
	if _, err := writer.Write([]byte("data: {\"text\":\"hel")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(70 * time.Millisecond)
	if _, err := writer.Write([]byte("lo\"}\n\n")); err != nil {
		t.Fatal(err)
	}

	got := rec.BodyString()
	if !strings.Contains(got, "data: {\"text\":\"hello\"}\n\n") {
		t.Fatalf("mid-frame keep-alive corrupted SSE event: %q", got)
	}

	// Idle after complete event should inject another keep-alive.
	countBefore := strings.Count(got, ": keep-alive\n\n")
	time.Sleep(70 * time.Millisecond)
	writer.Close()

	afterClose := rec.BodyString()
	if strings.Count(afterClose, ": keep-alive\n\n") <= countBefore {
		t.Fatalf("expected keep-alive after complete event, got %q", afterClose)
	}
	// Ensure no writes happen after Close().
	time.Sleep(50 * time.Millisecond)
	if rec.BodyString() != afterClose {
		t.Fatalf("unexpected write after Close(): %q vs %q", rec.BodyString(), afterClose)
	}
}

func TestNewSSEStreamWriterRespectsEncodingAndSetting(t *testing.T) {
	prev := sseKeepAliveInterval
	sseKeepAliveInterval = func(routing database.Routing) time.Duration {
		if routing.SSEKeepAliveIntervalSec <= 0 {
			return 0
		}
		return 20 * time.Millisecond
	}
	t.Cleanup(func() { sseKeepAliveInterval = prev })

	t.Run("disabled when zero", func(t *testing.T) {
		rec := httptest.NewRecorder()
		w, closeFn := newSSEStreamWriter(rec, http.Header{}, database.Routing{})
		defer closeFn()
		if _, ok := w.(*sseKeepAliveWriter); ok {
			t.Fatal("expected plain flushWriter when keep-alive is disabled")
		}
	})

	t.Run("disabled for gzip", func(t *testing.T) {
		rec := httptest.NewRecorder()
		headers := http.Header{"Content-Encoding": []string{"gzip"}}
		w, closeFn := newSSEStreamWriter(rec, headers, database.Routing{SSEKeepAliveIntervalSec: 15})
		defer closeFn()
		if _, ok := w.(*sseKeepAliveWriter); ok {
			t.Fatal("expected plain flushWriter for gzip-encoded SSE stream")
		}
	})

	t.Run("enabled for identity", func(t *testing.T) {
		rec := newSyncResponseRecorder()
		headers := http.Header{"Content-Encoding": []string{"identity"}}
		w, closeFn := newSSEStreamWriter(rec, headers, database.Routing{SSEKeepAliveIntervalSec: 15})
		defer closeFn()
		if _, ok := w.(*sseKeepAliveWriter); !ok {
			t.Fatal("expected sseKeepAliveWriter for identity-encoded SSE stream")
		}
	})
}
