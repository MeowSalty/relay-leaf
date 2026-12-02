package database

import (
	"errors"
	"slices"
	"testing"
)

func TestDecodeTargetLabels(t *testing.T) {
	for _, tc := range []struct {
		name    string
		data    []byte
		want    []string
		invalid bool
	}{
		{"SQL NULL", nil, nil, false},
		{"empty array", []byte("[]"), nil, false},
		{"JSON null", []byte("null"), nil, true},
		{"scalar", []byte("42"), nil, true},
		{"null label", []byte("[null]"), nil, true},
		{"invalid UTF-8", []byte{'[', '"', 0xff, '"', ']'}, nil, true},
		{"high surrogate", []byte("[\"\\ud800\"]"), nil, true},
		{"low surrogate", []byte("[\"\\udfff\"]"), nil, true},
		{"split across labels", []byte("[\"\\ud800\",\"\\udc00\"]"), nil, true},
		{"high then ordinary", []byte("[\"\\ud800\\u0041\"]"), nil, true},
		{"replacement and bad surrogate", []byte("[\"�\",\"\\udc00\"]"), nil, true},
		{"literal and escaped replacement", []byte("[\"�\",\"\\uFFfd\"]"), []string{"�"}, false},
		{"escaped backslash", []byte("[\"�\\\\ud800\"]"), []string{"�\\ud800"}, false},
		{"paired surrogates", []byte("[\"�\\uD83D\\uDE00好\"]"), []string{"�😀好"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			labels, err := decodeTargetLabels(tc.data)
			if tc.invalid {
				if !errors.Is(err, ErrUnverifiedDatabase) {
					t.Fatalf("decode = %v, want ErrUnverifiedDatabase", err)
				}
				return
			}
			if err != nil || !slices.Equal(labels, tc.want) || (labels == nil) != (tc.want == nil) {
				t.Fatalf("decode = %#v, %v, want %#v", labels, err, tc.want)
			}
		})
	}
}
