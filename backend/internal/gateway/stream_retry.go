package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"relay-leaf/backend/internal/database"
)

const maxStreamRetryBytes = 256 << 10

// streamRetryWindow observes original complete frames before any policy edit.
// Anything other than known empty Responses metadata ends this opportunity.
type streamRetryWindow struct {
	codes     []string
	inspected int
	open      bool
	code      string
}

func newStreamRetryWindow(op operation, routing database.Routing, response *http.Response, attempt int) *streamRetryWindow {
	if op.native != database.NativeOpenAI || op.endpoint.Operation != database.OperationResponses ||
		response.StatusCode < 200 || response.StatusCode >= 300 || !routing.StreamRetriesEnabled() || attempt >= routing.AttemptLimit() {
		return nil
	}
	if encoding := response.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return nil
	}
	codes := slices.Clone(routing.FailoverStreamErrors)
	for _, rule := range routing.RetryRules {
		codes = append(codes, rule.StreamErrors...)
	}
	return &streamRetryWindow{codes: codes, open: true}
}

func (window *streamRetryWindow) failure(status int) attemptFailure {
	failure := attemptFailure{status: status}
	if window != nil {
		failure.streamError = window.code
	}
	return failure
}

func (window *streamRetryWindow) observe(frame []byte) bool {
	if window == nil || !window.open {
		return false
	}
	window.inspected += len(frame)
	if window.inspected > maxStreamRetryBytes {
		window.open = false
		return false
	}
	code, metadata := streamRetryFrame(frame)
	if code != "" && slices.Contains(window.codes, code) {
		window.code = code
	}
	window.open = metadata
	return metadata
}

// peekStreamRetry always restores every consumed byte, including a partial
// frame and bufio read-ahead. Its timeout releases the stream without canceling
// the upstream read, whose result timedStreamBody transfers to the next reader.
func peekStreamRetry(response *http.Response, window *streamRetryWindow, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	original := &timedStreamBody{ReadCloser: response.Body, deadline: timer.C}
	var raw bytes.Buffer
	reader := bufio.NewReader(io.TeeReader(io.LimitReader(original, maxStreamRetryBytes+1), &raw))
	defer func() {
		original.deadline = nil
		response.Body = &prefixedBody{Reader: io.MultiReader(bytes.NewReader(raw.Bytes()), original), closer: original}
	}()
	for {
		frame, err := readSSEFrame(reader)
		if raw.Len() > maxStreamRetryBytes || errors.Is(err, errStreamDecisionTimeout) || errors.Is(err, errFrameTooLarge) {
			window.open = false
			return nil
		}
		if errors.Is(err, io.EOF) {
			window.open = false
			return nil
		}
		if err != nil {
			return err
		}
		if !window.observe(frame) {
			return nil
		}
	}
}

func streamRetryFrame(frame []byte) (code string, metadata bool) {
	data := sseData(frame)
	hasData := false
	for line := range bytes.SplitSeq(frame, []byte{'\n'}) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if bytes.HasPrefix(line, []byte("data:")) || bytes.Equal(line, []byte("data")) {
			hasData = true
			break
		}
	}
	if !hasData {
		return "", true // Comments and SSE control fields carry no output.
	}
	root, ok := uniqueStreamObject(data)
	if !ok {
		return "", false
	}
	kind, ok := jsonModel(root["type"])
	if !ok || (sseEventName(frame) != "" && sseEventName(frame) != kind) {
		return "", false
	}
	if kind == "error" {
		code, _ = jsonModel(root["code"])
		return code, false
	}
	switch kind {
	case "response.created", "response.queued", "response.in_progress", "response.failed":
	default:
		return "", false
	}
	response, ok := uniqueStreamObject(root["response"])
	if !ok {
		return "", false
	}
	if output, present := response["output"]; present {
		var items []json.RawMessage
		if json.Unmarshal(output, &items) != nil || len(items) != 0 {
			return "", false
		}
	}
	if kind != "response.failed" {
		if errValue, present := response["error"]; present && !bytes.Equal(bytes.TrimSpace(errValue), []byte("null")) {
			return "", false
		}
		return "", true
	}
	if status, present := response["status"]; present {
		value, ok := jsonModel(status)
		if !ok || value != "failed" {
			return "", false
		}
	}
	errObject, ok := uniqueStreamObject(response["error"])
	if !ok {
		return "", false
	}
	code, _ = jsonModel(errObject["code"])
	return code, false
}

// Decisions reject duplicate keys in each relevant object instead of adopting
// encoding/json's last value for an ambiguous provider error envelope.
func uniqueStreamObject(document []byte) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(document))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return nil, false
	}
	object := make(map[string]json.RawMessage)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		name, ok := key.(string)
		if !ok {
			return nil, false
		}
		if _, duplicate := object[name]; duplicate {
			return nil, false
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, false
		}
		object[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false
	}
	_, err = decoder.Token()
	return object, err == io.EOF
}
