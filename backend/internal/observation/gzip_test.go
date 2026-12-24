package observation

import (
	"bytes"
	"compress/gzip"
	"testing"
	"testing/synctest"
)

func TestGzipObserverStreamsBeforeFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var wire, got bytes.Buffer
		zw, err := gzip.NewWriterLevel(&wire, gzip.NoCompression)
		if err != nil {
			t.Fatal(err)
		}
		first := bytes.Repeat([]byte("data: x\n\n"), 32<<10)
		if _, err := zw.Write(first); err != nil {
			t.Fatal(err)
		}
		if err := zw.Flush(); err != nil {
			t.Fatal(err)
		}
		g := newGzipObserver(func(p []byte) { got.Write(p) })
		defer g.finish()
		g.write(wire.Bytes())
		clear(wire.Bytes())
		wire.Reset()
		synctest.Wait()
		if !bytes.Equal(got.Bytes(), first) {
			t.Fatalf("decoded %d bytes before trailer, want %d", got.Len(), len(first))
		}
		const tail = "data: [DONE]\n\n"
		if _, err := zw.Write([]byte(tail)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		for _, b := range wire.Bytes() {
			g.write([]byte{b})
		}
		if issue := g.finish(); issue != "" || !bytes.Equal(got.Bytes(), append(first, tail...)) {
			t.Fatalf("decoded %d bytes, issue %q", got.Len(), issue)
		}
	})
}

func TestGzipObserverCompletion(t *testing.T) {
	member := func(body string) []byte {
		t.Helper()
		var wire bytes.Buffer
		zw := gzip.NewWriter(&wire)
		if _, err := zw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return wire.Bytes()
	}
	abc := member("abc")
	badCRC := bytes.Clone(abc)
	badCRC[len(badCRC)-8] ^= 1
	multi := bytes.Join([][]byte{abc, member(""), member("def")}, nil)
	for _, tc := range []struct {
		name  string
		wire  []byte
		limit int
		want  string
		issue string
	}{
		{"no input", nil, 3, "", "gzip_decode"},
		{"short header", abc[:3], 3, "", "gzip_decode"},
		{"bad header", make([]byte, 8192), 3, "", "gzip_decode"},
		{"truncated trailer", abc[:len(abc)-1], 3, "abc", "gzip_decode"},
		{"invalid checksum", badCRC, 3, "abc", "gzip_decode"},
		{"exact limit", multi, 6, "abcdef", ""},
		{"limit across members", multi, 5, "abcde", "gzip_decoded_limit"},
		{"limit before more input", multi, 2, "ab", "gzip_decoded_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var got bytes.Buffer
				g := newGzipObserverWithLimit(func(p []byte) { got.Write(p) }, tc.limit)
				if len(tc.wire) > 0 {
					g.write(tc.wire[:len(tc.wire)-1])
					g.write(tc.wire[len(tc.wire)-1:])
				}
				if issue := g.finish(); issue != tc.issue || got.String() != tc.want {
					t.Fatalf("decoded %q, issue %q, want %q, %q", got.String(), issue, tc.want, tc.issue)
				}
			})
		})
	}
}
