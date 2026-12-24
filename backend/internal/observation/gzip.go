package observation

import (
	"compress/gzip"
	"io"
	"sync"
)

const maxGzipDecoded = 64 << 20

// The decoder owns the observation state until finish returns. Call finish
// even on cancellation so a decoder waiting for more input sees EOF.
type gzipObserver struct {
	input *io.PipeWriter
	done  sync.WaitGroup
	issue string
}

func newGzipObserver(observe func([]byte)) *gzipObserver {
	return newGzipObserverWithLimit(observe, maxGzipDecoded)
}

func newGzipObserverWithLimit(observe func([]byte), limit int) *gzipObserver {
	reader, writer := io.Pipe()
	g := &gzipObserver{input: writer}
	g.done.Go(func() {
		defer reader.Close() // Unblock a pending write on early decoder exit.
		g.issue = observeGzip(reader, observe, limit)
	})
	return g
}

func (g *gzipObserver) write(p []byte) {
	// The pipe consumes p synchronously. Only finish reports decoder failures.
	_, _ = g.input.Write(p)
}

func (g *gzipObserver) finish() string {
	_ = g.input.Close()
	g.done.Wait()
	return g.issue
}

func observeGzip(input io.Reader, observe func([]byte), remaining int) string {
	reader, err := gzip.NewReader(input)
	if err != nil {
		return "gzip_decode"
	}
	defer reader.Close()

	var buf [32 << 10]byte
	for {
		// Probe one byte beyond the budget to distinguish exact EOF from overflow.
		n, err := reader.Read(buf[:min(len(buf), remaining+1)])
		if size := min(n, remaining); size > 0 {
			observe(buf[:size])
		}
		if n > remaining {
			return "gzip_decoded_limit"
		}
		remaining -= n
		if err == io.EOF {
			return ""
		}
		if err != nil {
			return "gzip_decode"
		}
	}
}
