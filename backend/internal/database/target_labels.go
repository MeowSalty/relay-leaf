package database

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// decodeTargetLabels reads labels from an optional JSON column. An absent set
// uses the zero value in the Store API.
func decodeTargetLabels(data []byte) ([]string, error) {
	if data == nil {
		return nil, nil
	}
	var values []string
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%w: stored target labels are invalid", ErrUnverifiedDatabase)
	}
	if err := json.Unmarshal(data, &values); err != nil || values == nil {
		return nil, fmt.Errorf("%w: stored target labels are invalid", ErrUnverifiedDatabase)
	}
	for _, value := range values {
		if strings.ContainsRune(value, utf8.RuneError) {
			if !pairedJSONSurrogates(data) {
				return nil, fmt.Errorf("%w: stored target labels contain an unpaired surrogate", ErrUnverifiedDatabase)
			}
			break
		}
	}
	labels, err := normalizeTargetLabels(values)
	if err != nil {
		return nil, fmt.Errorf("%w: stored target labels are invalid", ErrUnverifiedDatabase)
	}
	if len(labels) == 0 {
		return nil, nil
	}
	return labels, nil
}

// pairedJSONSurrogates checks syntactically valid JSON after Unmarshal, which
// substitutes U+FFFD for lone surrogate escapes without reporting an error.
func pairedJSONSurrogates(data []byte) bool {
	for {
		index := bytes.IndexByte(data, '\\')
		if index < 0 {
			return true
		}
		data = data[index+1:]
		if data[0] != 'u' {
			data = data[1:]
			continue
		}
		unit, _ := strconv.ParseUint(string(data[1:5]), 16, 16)
		data = data[5:]
		if unit < 0xd800 || unit > 0xdfff {
			continue
		}
		if unit > 0xdbff || len(data) < 6 || !bytes.HasPrefix(data, []byte("\\u")) {
			return false
		}
		low, _ := strconv.ParseUint(string(data[2:6]), 16, 16)
		if low < 0xdc00 || low > 0xdfff {
			return false
		}
		data = data[6:]
	}
}
