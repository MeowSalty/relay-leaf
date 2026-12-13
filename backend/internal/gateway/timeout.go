package gateway

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"relay-leaf/backend/internal/database"
)

const firstChunkPeekSize = 4 << 10

var (
	errUpstreamIdleTimeout = errors.New("upstream stream idle timeout")

	streamFirstByteTimeout = func(routing database.Routing) time.Duration {
		return routing.StreamFirstByteTimeout()
	}
	streamIdleTimeout = func(routing database.Routing) time.Duration {
		return routing.StreamIdleTimeout()
	}
	nonStreamTimeout = func(routing database.Routing) time.Duration {
		return routing.NonStreamTimeout()
	}
)

// attemptTimer triggers an expiration callback once after a duration unless
// disarmed first. Disarm returns false if expiration already fired.
type attemptTimer struct {
	mu      sync.Mutex
	timer   *time.Timer
	fired   atomic.Bool
	stopped bool
}

func newAttemptTimer(d time.Duration, onExpire func()) *attemptTimer {
	if d <= 0 {
		return nil
	}
	t := &attemptTimer{}
	t.timer = time.AfterFunc(d, func() {
		t.mu.Lock()
		if t.stopped {
			t.mu.Unlock()
			return
		}
		t.fired.Store(true)
		t.mu.Unlock()
		onExpire()
	})
	return t
}

func (t *attemptTimer) Disarm() bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.fired.Load() {
		return false
	}
	t.stopped = true
	if t.timer != nil {
		t.timer.Stop()
	}
	return true
}

func (t *attemptTimer) Fired() bool {
	return t != nil && t.fired.Load()
}

// firstChunkBody replays an initial peeked chunk and any accompanying error or
// EOF before delegating subsequent reads to the original body.
type firstChunkBody struct {
	chunk  []byte
	err    error
	eof    bool
	closer io.ReadCloser
}

func (b *firstChunkBody) Read(p []byte) (int, error) {
	if len(b.chunk) > 0 {
		n := copy(p, b.chunk)
		b.chunk = b.chunk[n:]
		if len(b.chunk) == 0 && b.err != nil {
			err := b.err
			b.err = nil
			return n, err
		}
		return n, nil
	}
	if b.err != nil {
		err := b.err
		b.err = nil
		return 0, err
	}
	if b.eof {
		return 0, io.EOF
	}
	return b.closer.Read(p)
}

func (b *firstChunkBody) Close() error {
	return b.closer.Close()
}

// peekFirstChunk reads until at least one non-empty byte or terminal EOF/error
// arrives. It returns the wrapped body, whether EOF was already reached, and
// any non-EOF error encountered before any bytes arrived.
func peekFirstChunk(body io.ReadCloser) (io.ReadCloser, bool, error) {
	buf := make([]byte, firstChunkPeekSize)
	const maxEmptyReads = 100
	for range maxEmptyReads {
		n, err := body.Read(buf)
		if n > 0 {
			isEOF := errors.Is(err, io.EOF)
			return &firstChunkBody{
				chunk:  buf[:n],
				err:    err,
				eof:    isEOF,
				closer: body,
			}, isEOF, nil
		}
		if errors.Is(err, io.EOF) {
			return &firstChunkBody{
				err:    io.EOF,
				eof:    true,
				closer: body,
			}, true, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
	return nil, false, io.ErrNoProgress
}

// idleTimeoutBody enforces a per-Read upstream idle timeout once enabled.
// It only runs while blocked reading from the upstream body, so slow client
// writes and outbound SSE keep-alive frames cannot trigger or reset it.
type idleTimeoutBody struct {
	io.ReadCloser
	timeout time.Duration
	cancel  context.CancelFunc
	enabled atomic.Bool
	fired   atomic.Bool
}

func newIdleTimeoutBody(body io.ReadCloser, timeout time.Duration, cancel context.CancelFunc) *idleTimeoutBody {
	if timeout <= 0 {
		return nil
	}
	return &idleTimeoutBody{
		ReadCloser: body,
		timeout:    timeout,
		cancel:     cancel,
	}
}

func (b *idleTimeoutBody) Enable() {
	if b != nil {
		b.enabled.Store(true)
	}
}

func (b *idleTimeoutBody) Disable() {
	if b != nil {
		b.enabled.Store(false)
	}
}

func (b *idleTimeoutBody) Fired() bool {
	return b != nil && b.fired.Load()
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	if !b.enabled.Load() {
		return b.ReadCloser.Read(p)
	}
	if b.fired.Load() {
		return 0, errUpstreamIdleTimeout
	}
	t := newAttemptTimer(b.timeout, func() {
		if b.fired.CompareAndSwap(false, true) {
			b.cancel()
		}
	})
	n, err := b.ReadCloser.Read(p)
	disarmed := t.Disarm()
	if (!disarmed || b.fired.Load()) && err != nil && !errors.Is(err, io.EOF) {
		return n, errUpstreamIdleTimeout
	}
	return n, err
}
