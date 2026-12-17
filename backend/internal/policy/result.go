package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"go.starlark.net/starlark"
)

func readResult(window Window, input Input, limits Limits, maxBufferBytes int, cappedOutput bool, value starlark.Value) (Result, int, error) {
	if value == starlark.None {
		return Result{}, 0, nil
	}
	dict, ok := value.(*starlark.Dict)
	if !ok {
		return Result{}, 0, resultError("hook must return a dict or None")
	}
	budget := byteBudget{remaining: limits.OutputBytes, unitCapped: cappedOutput}
	if dict.Len() > 12 {
		return Result{}, 0, resultError("too many result fields")
	}
	var result Result
	for _, entry := range dict.Items() {
		key, ok := starlark.AsString(entry[0])
		if !ok || len(key) > 24 {
			return Result{}, limits.OutputBytes - budget.remaining, resultError("invalid result field")
		}
		if err := budget.spend(len(key)); err != nil {
			return Result{}, limits.OutputBytes - budget.remaining, err
		}
		value := entry[1]
		var err error
		switch {
		case key == "headers" && (window == PrepareRequest || window == ResponseHeaders):
			result.Headers, err = fieldEdits(value, input.ProtectedHeader, true, &budget)
		case key == "query" && window == PrepareRequest:
			result.Query, err = fieldEdits(value, input.ProtectedQuery, false, &budget)
		case key == "body" && (window == PrepareRequest || window == ResponseBody || window == ResponseFrame):
			result.Body, err = readBodyEdit(value, window == ResponseFrame, &budget)
		case key == "model" && window == PrepareRequest:
			var model string
			model, err = boundedString(value, &budget)
			if err == nil && len(model) == 0 {
				err = resultError("model must be nonempty")
			}
			result.Model = &model
		case key == "continue" && window != PrepareRequest:
			result.Continue, err = readContinue(value, limits.MaxContinueDelay)
		case key == "repair" && window != PrepareRequest:
			result.Repair, err = readBodyEdit(value, false, &budget)
		case key == "buffer" && window == ResponseHeaders:
			result.Buffer, err = readBuffer(value, maxBufferBytes)
		case key == "memory" && input.MemoryEnabled:
			result.Memory, err = readMemoryProposal(value, &budget)
		case key == "confirm_memory" && input.MemoryEnabled && window != PrepareRequest && input.PendingMemory != nil:
			confirm, valid := value.(starlark.Bool)
			if !valid {
				err = resultError("confirm_memory must be a boolean")
			} else {
				accepted := bool(confirm)
				result.ConfirmMemory = &accepted
			}
		case key == "use_target_memory" && input.MemoryEnabled && window == PrepareRequest && len(input.TargetMemory) > 0:
			used, valid := value.(starlark.Bool)
			if !valid {
				err = resultError("use_target_memory must be a boolean")
			} else {
				result.UseTargetMemory = bool(used)
			}
		case key == "isolate" && window != PrepareRequest:
			result.Isolate, err = readIsolate(value, &budget)
		default:
			err = resultError("result field is unavailable in this window")
		}
		if err != nil {
			return Result{}, limits.OutputBytes - budget.remaining, err
		}
	}
	if result.Model != nil && result.Body != nil {
		return Result{}, limits.OutputBytes - budget.remaining, resultError("use a model edit or explicit body replacement within one hook")
	}
	return result, limits.OutputBytes - budget.remaining, nil
}

func resultError(message string) error { return fmt.Errorf("%w: %s", ErrOutput, message) }

const maxIsolateDurationMs = 3600000
const maxIsolateReasonLen = 64

func readIsolate(value starlark.Value, b *byteBudget) (*IsolateAction, error) {
	if value == starlark.None {
		return nil, nil
	}
	dict, ok := value.(*starlark.Dict)
	if !ok {
		return nil, resultError("isolate must be a dictionary or None")
	}
	var action IsolateAction
	var hasDuration bool
	for _, entry := range dict.Items() {
		key, ok := starlark.AsString(entry[0])
		if !ok {
			return nil, resultError("invalid isolate field")
		}
		if err := b.spend(len(key)); err != nil {
			return nil, err
		}
		switch key {
		case "scope":
			s, err := boundedString(entry[1], b)
			if err != nil {
				return nil, err
			}
			action.Scope = s
		case "mode":
			s, err := boundedString(entry[1], b)
			if err != nil {
				return nil, err
			}
			action.Mode = s
		case "reason":
			s, err := boundedString(entry[1], b)
			if err != nil {
				return nil, err
			}
			action.Reason = s
		case "duration_ms":
			if entry[1] == starlark.None {
				continue
			}
			v, ok := entry[1].(starlark.Int)
			if !ok {
				return nil, resultError("isolate duration_ms must be an integer")
			}
			ms, ok := v.Int64()
			if !ok {
				return nil, resultError("isolate duration_ms out of range")
			}
			action.DurationMs = ms
			hasDuration = true
		default:
			return nil, resultError("unknown isolate field")
		}
	}
	switch action.Scope {
	case "target", "credential", "upstream":
	default:
		return nil, resultError("isolate scope must be target, credential, or upstream")
	}
	if action.Reason == "" || len(action.Reason) > maxIsolateReasonLen {
		return nil, resultError("isolate reason must be a nonempty string up to 64 bytes")
	}
	switch action.Mode {
	case "cooldown":
		if !hasDuration || action.DurationMs <= 0 {
			return nil, resultError("isolate cooldown requires positive duration_ms")
		}
		if action.DurationMs > maxIsolateDurationMs {
			action.DurationMs = maxIsolateDurationMs
		}
	case "suspend":
		if hasDuration && action.DurationMs != 0 {
			return nil, resultError("isolate suspend does not accept non-zero duration_ms")
		}
		action.DurationMs = 0
	default:
		return nil, resultError("isolate mode must be cooldown or suspend")
	}
	return &action, nil
}

func boundedString(value starlark.Value, b *byteBudget) (string, error) {
	text, ok := starlark.AsString(value)
	if !ok || !utf8.ValidString(text) {
		return "", resultError("expected a UTF-8 string")
	}
	return text, b.spend(len(text))
}

func fieldEdits(value starlark.Value, protected func(string) bool, header bool, b *byteBudget) (map[string][]string, error) {
	dict, ok := value.(*starlark.Dict)
	if !ok {
		return nil, resultError("headers and query edits must be dictionaries")
	}
	if dict.Len() > b.remaining {
		return nil, b.exceedErr()
	}
	result := make(map[string][]string, dict.Len())
	for _, entry := range dict.Items() {
		name, err := boundedString(entry[0], b)
		if err != nil {
			return nil, err
		}
		if name == "" || fieldProtected(name, protected, header) {
			return nil, resultError("cannot edit a protected or empty field name")
		}
		if header {
			if !validHeaderName(name) {
				return nil, resultError("invalid header name")
			}
			name = http.CanonicalHeaderKey(name)
		}
		if _, duplicate := result[name]; duplicate {
			return nil, resultError("duplicate header edit")
		}
		if entry[1] == starlark.None {
			result[name] = nil
			continue
		}
		values, ok := entry[1].(starlark.Indexable)
		if !ok || (values.Type() != "list" && values.Type() != "tuple") || values.Len() == 0 {
			return nil, resultError("field edit must be a nonempty list or None")
		}
		if values.Len() > b.remaining {
			return nil, b.exceedErr()
		}
		items := make([]string, 0, values.Len())
		for i := range values.Len() {
			if err := b.spend(1); err != nil {
				return nil, err
			}
			text, err := boundedString(values.Index(i), b)
			if err != nil {
				return nil, err
			}
			if header && !validHeaderValue(text) {
				return nil, resultError("invalid header value")
			}
			items = append(items, text)
		}
		result[name] = items
	}
	return result, nil
}

func validHeaderName(text string) bool {
	for i := range len(text) {
		c := text[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_|~", rune(c))) {
			return false
		}
	}
	return true
}

func validHeaderValue(text string) bool {
	for i := range len(text) {
		if (text[i] < ' ' && text[i] != '\t') || text[i] == 127 {
			return false
		}
	}
	return true
}

func readBodyEdit(value starlark.Value, canDrop bool, budget *byteBudget) (*BodyEdit, error) {
	if value == starlark.None {
		return nil, nil
	}
	dict, ok := value.(*starlark.Dict)
	if !ok || dict.Len() != 1 {
		return nil, resultError("body edit must contain one of text, json, or drop")
	}
	entry := dict.Items()[0]
	switch entry[0] {
	case starlark.String("text"):
		text, err := boundedString(entry[1], budget)
		if err != nil {
			return nil, err
		}
		data := []byte(text)
		if canDrop {
			if _, err := frameLines(data); err != nil {
				return nil, resultError("text edit must contain one complete SSE frame")
			}
		}
		return &BodyEdit{Bytes: data}, nil
	case starlark.String("json"):
		var output bytes.Buffer
		if err := encodeJSON(&output, entry[1], budget, 0); err != nil {
			return nil, err
		}
		return &BodyEdit{Bytes: output.Bytes(), FrameData: canDrop}, nil
	case starlark.String("drop"):
		if canDrop && entry[1] == starlark.True {
			return &BodyEdit{Drop: true}, nil
		}
	}
	return nil, resultError("unsupported body edit")
}

func encodeJSON(output *bytes.Buffer, value starlark.Value, b *byteBudget, depth int) error {
	if depth > maxDepth {
		return resultError("JSON exceeds nesting limit or has a cycle")
	}
	write := func(text string) error {
		if err := b.spend(len(text)); err != nil {
			return err
		}
		output.WriteString(text)
		return nil
	}
	writeString := func(value string) error {
		if !utf8.ValidString(value) {
			return resultError("invalid UTF-8 in JSON")
		}
		if len(value) > b.remaining {
			return b.exceedErr()
		}
		quoted, err := json.Marshal(value)
		if err != nil {
			return err
		}
		return write(string(quoted))
	}
	switch value := value.(type) {
	case starlark.NoneType:
		return write("null")
	case starlark.String:
		return writeString(string(value))
	case starlark.Bool:
		if bool(value) {
			return write("true")
		}
		return write("false")
	case starlark.Int:
		if value.BigInt().BitLen()/4 > b.remaining {
			return b.exceedErr()
		}
		return write(value.String())
	case starlark.Float:
		if value == 0 && math.Signbit(float64(value)) {
			return write("-0")
		}
		number := new(big.Rat).SetFloat64(float64(value))
		if number == nil {
			return resultError("invalid JSON number")
		}
		// Binary floats have power-of-two denominators. An exact decimal
		// representation preserves the value of unchanged JSON numbers.
		if number.IsInt() {
			return write(number.Num().String())
		}
		places := number.Denom().BitLen() - 1
		return write(strings.TrimRight(number.FloatString(places), "0"))
	case *starlark.Dict:
		if value.Len() > b.remaining {
			return b.exceedErr()
		}
		if err := write("{"); err != nil {
			return err
		}
		for index, item := range value.Items() {
			key, ok := starlark.AsString(item[0])
			if !ok {
				return resultError("JSON keys must be strings")
			}
			if index > 0 {
				if err := write(","); err != nil {
					return err
				}
			}
			if err := writeString(key); err != nil {
				return err
			}
			if err := write(":"); err != nil {
				return err
			}
			if err := encodeJSON(output, item[1], b, depth+1); err != nil {
				return err
			}
		}
		return write("}")
	case *starlark.List, starlark.Tuple:
		items := value.(starlark.Indexable)
		if err := write("["); err != nil {
			return err
		}
		for i := range items.Len() {
			if i > 0 {
				if err := write(","); err != nil {
					return err
				}
			}
			if err := encodeJSON(output, items.Index(i), b, depth+1); err != nil {
				return err
			}
		}
		return write("]")
	default:
		return resultError("value cannot be encoded as JSON")
	}
}

func readContinue(value starlark.Value, maxDelay time.Duration) (*ContinuePlan, error) {
	dict, ok := value.(*starlark.Dict)
	if !ok || dict.Len() < 1 || dict.Len() > 2 {
		return nil, resultError("continue must specify an action and optional delay_ms")
	}
	var plan ContinuePlan
	for _, entry := range dict.Items() {
		switch entry[0] {
		case starlark.String("action"):
			action, _ := starlark.AsString(entry[1])
			plan.Action = ContinueAction(action)
		case starlark.String("delay_ms"):
			value, err := starlark.AsInt32(entry[1])
			if err != nil || value < 0 || time.Duration(value)*time.Millisecond > maxDelay {
				return nil, resultError("continue delay is outside its budget")
			}
			plan.Delay = time.Duration(value) * time.Millisecond
		default:
			return nil, resultError("unknown continue field")
		}
	}
	switch plan.Action {
	case Stop:
		if plan.Delay != 0 {
			return nil, resultError("stop does not take a delay")
		}
	case RetrySame, Reselect:
	default:
		return nil, resultError("unknown continue action")
	}
	return &plan, nil
}

func readBuffer(value starlark.Value, max int) (*BufferRequest, error) {
	dict, ok := value.(*starlark.Dict)
	if !ok || dict.Len() != 2 {
		return nil, resultError("buffer must specify max_bytes and allow_passthrough")
	}
	var buffer BufferRequest
	for _, entry := range dict.Items() {
		switch entry[0] {
		case starlark.String("max_bytes"):
			bytes, err := starlark.AsInt32(entry[1])
			if err != nil || bytes < 1 || int(bytes) > max {
				return nil, resultError("buffer size is outside its budget")
			}
			buffer.MaxBytes = int(bytes)
		case starlark.String("allow_passthrough"):
			allowed, ok := entry[1].(starlark.Bool)
			if !ok {
				return nil, resultError("allow_passthrough must be a boolean")
			}
			buffer.AllowPassthrough = bool(allowed)
		default:
			return nil, resultError("unknown buffer field")
		}
	}
	return &buffer, nil
}

// MergeContinue combines proposals before the gateway freezes the attempt decision.
func MergeContinue(current, proposed *ContinuePlan) (*ContinuePlan, error) {
	if proposed == nil {
		return current, nil
	}
	if current == nil {
		plan := *proposed
		return &plan, nil
	}
	if *current != *proposed {
		return nil, resultError("conflicting continuation proposals")
	}
	return current, nil
}
