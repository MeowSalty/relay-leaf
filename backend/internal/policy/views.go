package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.starlark.net/starlark"
)

const maxDepth = 48

type byteBudget struct {
	remaining   int
	singleLimit int
	unitCapped  bool
}

func (b *byteBudget) exceedErr() error {
	if b.unitCapped {
		b.remaining = 0
		return ErrUnitBudget
	}
	return ErrBudget
}

func (b *byteBudget) spend(size int) error {
	if size > b.remaining {
		return b.exceedErr()
	}
	b.remaining -= size
	return nil
}

func visibleFields(values map[string][]string, protected func(string) bool, header bool) map[string][]string {
	result := make(map[string][]string, len(values))
	for key, value := range values {
		if fieldProtected(key, protected, header) {
			continue
		}
		if header {
			key = strings.ToLower(key)
		}
		result[key] = append(result[key], value...)
	}
	return result
}

func fieldProtected(key string, protected func(string) bool, header bool) bool {
	lower := strings.ToLower(key)
	if protected != nil && protected(lower) {
		return true
	}
	if !header {
		switch lower {
		case "key", "api_key", "apikey", "access_token", "token":
			return true
		}
		return false
	}
	switch lower {
	case "authorization", "proxy-authorization", "proxy-authenticate", "www-authenticate", "cookie", "set-cookie",
		"host", "connection", "proxy-connection", "content-encoding", "content-length", "content-type",
		"transfer-encoding", "keep-alive", "te", "trailer", "upgrade", "x-api-key", "api-key", "x-goog-api-key":
		return true
	default:
		return false
	}
}

func runtimeHealthValue(view *RuntimeHealthView, b *byteBudget) (starlark.Value, error) {
	if view == nil {
		return starlark.None, nil
	}
	m := map[string]any{
		"error_rate":       view.ErrorRate,
		"smoothed_ttfb_ms": nil,
		"tokens_per_sec":   nil,
		"in_flight":        view.InFlight,
		"tier":             view.Tier,
		"cooldown":         view.Cooldown,
		"suspended":        view.Suspended,
		"sample_count":     view.SampleCount,
	}
	if view.SmoothedTTFBMs != nil {
		m["smoothed_ttfb_ms"] = *view.SmoothedTTFBMs
	}
	if view.TokensPerSec != nil {
		m["tokens_per_sec"] = *view.TokensPerSec
	}
	val, err := goDict(m, b, 0)
	if err != nil {
		return nil, err
	}
	val.Freeze()
	return val, nil
}

func goValue(value any, b *byteBudget, depth int) (starlark.Value, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("%w: input exceeds nesting limit", ErrInput)
	}
	if err := b.spend(1); err != nil {
		return nil, err
	}
	switch value := value.(type) {
	case nil:
		return starlark.None, nil
	case string:
		if !utf8.ValidString(value) {
			return nil, fmt.Errorf("%w: string is not UTF-8", ErrInput)
		}
		return starlark.String(value), b.spend(len(value))
	case bool:
		return starlark.Bool(value), nil
	case int:
		return starlark.MakeInt(value), b.spend(8)
	case int64:
		return starlark.MakeInt64(value), b.spend(8)
	case uint64:
		return starlark.MakeUint64(value), b.spend(8)
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil, fmt.Errorf("%w: non-finite number", ErrInput)
		}
		return starlark.Float(value), b.spend(8)
	case []any:
		return goList(value, b, depth)
	case []string:
		return goList(value, b, depth)
	case map[string]any:
		return goDict(value, b, depth)
	case map[string][]string:
		return goDict(value, b, depth)
	case map[string]string:
		return goDict(value, b, depth)
	default:
		return nil, fmt.Errorf("%w: unsupported fact type %T", ErrInput, value)
	}
}

func goList[T any](values []T, b *byteBudget, depth int) (starlark.Value, error) {
	if len(values) > b.remaining {
		return nil, b.exceedErr()
	}
	list := make([]starlark.Value, 0, len(values))
	for _, value := range values {
		item, err := goValue(value, b, depth+1)
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	return starlark.NewList(list), nil
}

func goDict[T any](values map[string]T, b *byteBudget, depth int) (starlark.Value, error) {
	if len(values) > b.remaining {
		return nil, b.exceedErr()
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	dict := starlark.NewDict(len(keys))
	for _, key := range keys {
		starlarkKey, err := goValue(key, b, depth+1)
		if err != nil {
			return nil, err
		}
		item, err := goValue(values[key], b, depth+1)
		if err != nil {
			return nil, err
		}
		if err := dict.SetKey(starlarkKey, item); err != nil {
			return nil, err
		}
	}
	return dict, nil
}

func bodyViews(ctx context.Context, load func(context.Context) ([]byte, error), b *byteBudget, frame bool) (*starlark.Builtin, *starlark.Builtin) {
	var data []byte
	var loadError error
	var loaded bool
	view := func() ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !loaded {
			loaded = true
			if load == nil {
				loadError = ErrViewUnknown
			} else {
				raw, err := load(ctx)
				switch {
				case err != nil:
					loadError = ErrViewUnknown
				case !utf8.Valid(raw):
					loadError = ErrViewUnknown
				case len(raw) > b.remaining:
					if b.unitCapped && len(raw) <= b.singleLimit {
						loadError = b.exceedErr()
					} else {
						loadError = ErrViewUnknown
					}
				default:
					_ = b.spend(len(raw))
					data = bytes.Clone(raw)
				}
			}
		}
		return data, loadError
	}

	makeView := func(name string, decode func([]byte) (starlark.Value, error)) *starlark.Builtin {
		return starlark.NewBuiltin(name, func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if err := starlark.UnpackArgs(name, args, kwargs); err != nil {
				return nil, err
			}
			raw, err := view()
			if err == nil {
				value, decodeErr := decode(raw)
				if decodeErr == nil {
					return starlark.Tuple{value, starlark.None}, nil
				}
				err = decodeErr
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, ErrUnitBudget) {
				return nil, err
			}
			return starlark.Tuple{starlark.None, starlark.String(shortError(err.Error()))}, nil
		})
	}
	return makeView("text", func(raw []byte) (starlark.Value, error) {
			return starlark.String(string(raw)), nil
		}), makeView("json", func(raw []byte) (starlark.Value, error) {
			if frame {
				data, err := frameData(raw)
				if err != nil {
					return nil, err
				}
				raw = data
			}
			return parseJSON(raw)
		})
}

func parseJSON(raw []byte) (starlark.Value, error) {
	if !validJSONUnicode(raw) {
		return nil, fmt.Errorf("%w: JSON contains an invalid Unicode escape", ErrViewUnknown)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := decodeJSON(decoder, 0)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: expected one JSON value", ErrViewUnknown)
	}
	return value, nil
}

func decodeJSON(decoder *json.Decoder, depth int) (starlark.Value, error) {
	if depth > maxDepth {
		return nil, fmt.Errorf("%w: JSON exceeds nesting limit", ErrViewUnknown)
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, fmt.Errorf("%w: invalid JSON", ErrViewUnknown)
	}
	switch token := token.(type) {
	case nil:
		return starlark.None, nil
	case bool:
		return starlark.Bool(token), nil
	case string:
		return starlark.String(token), nil
	case json.Number:
		return exactNumber(token.String())
	case json.Delim:
		switch token {
		case '{':
			dict := starlark.NewDict(0)
			for decoder.More() {
				keyToken, err := decoder.Token()
				key, ok := keyToken.(string)
				if err != nil || !ok {
					return nil, fmt.Errorf("%w: invalid JSON object key", ErrViewUnknown)
				}
				starlarkKey := starlark.String(key)
				if _, found, _ := dict.Get(starlarkKey); found {
					return nil, fmt.Errorf("%w: duplicate JSON object key", ErrViewUnknown)
				}
				value, err := decodeJSON(decoder, depth+1)
				if err != nil {
					return nil, err
				}
				if err := dict.SetKey(starlarkKey, value); err != nil {
					return nil, err
				}
			}
			if _, err := decoder.Token(); err == nil {
				return dict, nil
			}
		case '[':
			var values []starlark.Value
			for decoder.More() {
				value, err := decodeJSON(decoder, depth+1)
				if err != nil {
					return nil, err
				}
				values = append(values, value)
			}
			if _, err := decoder.Token(); err == nil {
				return starlark.NewList(values), nil
			}
		}
	}
	return nil, fmt.Errorf("%w: invalid JSON value", ErrViewUnknown)
}

func exactNumber(text string) (starlark.Value, error) {
	if len(text) <= 256 {
		if !strings.ContainsAny(text, ".eE") && text != "-0" {
			if value, ok := new(big.Int).SetString(text, 10); ok {
				return starlark.MakeBigInt(value), nil
			}
		}
		if v, err := strconv.ParseFloat(text, 64); err == nil && !math.IsInf(v, 0) {
			if exponent := strings.IndexAny(text, "eE"); exponent >= 0 {
				factor, err := strconv.Atoi(text[exponent+1:])
				if err != nil || factor < -1024 || factor > 1024 {
					return nil, fmt.Errorf("%w: JSON number exponent exceeds representation limit", ErrViewUnknown)
				}
			}
			if value, parsed := new(big.Rat).SetString(text); parsed && value.Cmp(new(big.Rat).SetFloat64(v)) == 0 {
				return starlark.Float(v), nil
			}
		}
	}
	return nil, fmt.Errorf("%w: JSON number cannot be represented exactly", ErrViewUnknown)
}

func validJSONUnicode(raw []byte) bool {
	var quoted bool
	for i := 0; i < len(raw); i++ {
		switch {
		case raw[i] == '"':
			quoted = !quoted
		case quoted && raw[i] == '\\':
			i++
			if i >= len(raw) || raw[i] != 'u' {
				continue
			}
			value, ok := hexEscape(raw, i+1)
			if !ok || (value >= 0xDC00 && value <= 0xDFFF) {
				return false
			}
			i += 4
			if value >= 0xD800 && value <= 0xDBFF {
				if i+2 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
					return false
				}
				second, ok := hexEscape(raw, i+3)
				if !ok || second < 0xDC00 || second > 0xDFFF {
					return false
				}
				i += 6
			}
		}
	}
	return true
}

func hexEscape(raw []byte, start int) (uint64, bool) {
	if start+4 > len(raw) {
		return 0, false
	}
	value, err := strconv.ParseUint(string(raw[start:start+4]), 16, 16)
	return value, err == nil
}
