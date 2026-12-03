package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
)

const maxRequestBody = 16 << 20
const requestInspectionTimeout = 30 * time.Second

type operation struct {
	native    database.NativeInterface
	endpoint  database.NativeEndpoint
	pathModel string
}

func identifyOperation(req *http.Request) (operation, bool) {
	if req.Method != http.MethodPost {
		return operation{}, false
	}
	endpoint := database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationGenerate}
	switch req.URL.EscapedPath() {
	case "/v1/responses":
		return operation{database.NativeResponses, endpoint, ""}, true
	case "/v1/responses/compact":
		endpoint.Operation = database.OperationCompact
		return operation{database.NativeResponses, endpoint, ""}, true
	case "/v1/chat/completions":
		return operation{database.NativeChatCompletions, endpoint, ""}, true
	case "/v1/messages":
		return operation{database.NativeMessages, endpoint, ""}, true
	case "/v1/messages/count_tokens":
		endpoint.Operation = database.OperationCountTokens
		return operation{database.NativeMessages, endpoint, ""}, true
	}
	version, rest, found := strings.Cut(strings.TrimPrefix(req.URL.EscapedPath(), "/"), "/models/")
	if !found || (version != database.NativeVersionV1 && version != database.NativeVersionV1Beta) {
		return operation{}, false
	}
	name, verb, found := strings.Cut(rest, ":")
	if !found {
		return operation{}, false
	}
	model, err := url.PathUnescape(name)
	if err != nil || !validGeminiModel(model) {
		return operation{}, false
	}
	endpoint.Version = version
	switch verb {
	case "generateContent":
	case "streamGenerateContent":
		endpoint.Operation = database.OperationStreamGenerateContent
	case "countTokens":
		endpoint.Operation = database.OperationCountTokens
	default:
		return operation{}, false
	}
	return operation{database.NativeGemini, endpoint, model}, true
}

func validGeminiModel(model string) bool {
	if model == "" || strings.ContainsAny(model, "\\\x00\r\n") {
		return false
	}
	for part := range strings.SplitSeq(model, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func inboundKey(req *http.Request, op operation, query url.Values) (string, error) {
	values := req.Header.Values("Authorization")
	var other []string
	switch op.native {
	case database.NativeMessages:
		other = req.Header.Values("X-Api-Key")
	case database.NativeGemini:
		other = append(append([]string{}, req.Header.Values("X-Goog-Api-Key")...), query["key"]...)
	}
	if len(values)+len(other) != 1 {
		return "", ErrAuthentication
	}
	if len(other) != 0 && other[0] != "" && !strings.ContainsAny(other[0], " \t,") {
		return other[0], nil
	}
	if len(values) == 0 {
		return "", ErrAuthentication
	}
	scheme, material, found := strings.Cut(values[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || material == "" || strings.ContainsAny(material, " \t,") {
		return "", ErrAuthentication
	}
	return material, nil
}

var errRequestBodyLimit = errors.New("request body exceeds inspection budget")

type modelFact struct {
	value string
	state string
}

func availableModel(value string) modelFact { return modelFact{value: value, state: "available"} }

func (f modelFact) usable() bool { return f.state == "available" }

func readRequestBody(w http.ResponseWriter, req *http.Request) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	data, err := readRequestPrefix(req.Context(), w, req.Body)
	if len(data) > maxRequestBody {
		return nil, errRequestBodyLimit
	}
	return data, err
}

func readRequestPrefix(ctx context.Context, w http.ResponseWriter, reader io.Reader) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(requestInspectionTimeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(deadline); err == nil {
		defer controller.SetReadDeadline(time.Time{})
	} else if !errors.Is(err, http.ErrNotSupported) {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(reader, maxRequestBody+1))
}

type requestInspection struct {
	writer http.ResponseWriter
	body   io.ReadCloser
	data   []byte
	err    error
	read   bool
}

type requestReadFailure struct{ err error }

func (r requestReadFailure) Read([]byte) (int, error) { return 0, r.err }

func (r *requestInspection) inspect(ctx context.Context) ([]byte, error) {
	if r.read {
		return r.data, r.err
	}
	r.read = true
	data, err := readRequestPrefix(ctx, r.writer, r.body)
	if err != nil {
		r.body = &prefixedBody{Reader: io.MultiReader(bytes.NewReader(data), requestReadFailure{err}), closer: r.body}
		r.err = err
	} else if len(data) > maxRequestBody {
		r.body = &prefixedBody{Reader: io.MultiReader(bytes.NewReader(data), r.body), closer: r.body}
		r.err = errRequestBodyLimit
	} else {
		r.data = data
	}
	return r.data, r.err
}

func requestBodyError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errRequestBodyLimit):
		gatewayError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
	case errors.Is(err, os.ErrDeadlineExceeded):
		gatewayError(w, http.StatusRequestTimeout, "request_timeout", "request body inspection timed out")
	default:
		gatewayError(w, http.StatusBadRequest, "invalid_body", "request body cannot be read")
	}
}

func inspectModel(req *http.Request, op operation, encoded []byte) modelFact {
	if op.native == database.NativeGemini && op.endpoint.Operation != database.OperationCountTokens {
		return availableModel(op.pathModel)
	}
	document, err := policyBody(req.Header, encoded)
	if err != nil {
		return modelFact{state: "unavailable"}
	}
	if op.native != database.NativeGemini {
		value, present, valid := jsonMember(document, "model")
		switch {
		case !valid && present:
			return modelFact{state: "ambiguous"}
		case !valid:
			return modelFact{state: "unavailable"}
		case !present:
			return modelFact{state: "missing"}
		}
		model, valid := jsonModel(value)
		if !valid {
			return modelFact{state: "invalid"}
		}
		return availableModel(model)
	}
	fullRequest, present, valid := jsonMember(document, "generateContentRequest")
	if !valid {
		return modelFact{state: "unavailable"}
	}
	if present {
		wireValue, found, valid := jsonMember(fullRequest, "model")
		if !valid {
			return modelFact{state: "unavailable"}
		}
		if found {
			model, valid := jsonModel(wireValue)
			if !valid || (model != op.pathModel && strings.TrimPrefix(model, "models/") != op.pathModel) {
				return modelFact{state: "invalid"}
			}
		}
	}
	return availableModel(op.pathModel)
}

func readBounded(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxRequestBody+1))
	if len(data) > maxRequestBody {
		return nil, errRequestBodyLimit
	}
	return data, err
}

func jsonMember(document []byte, name string) (json.RawMessage, bool, bool) {
	decoder := json.NewDecoder(bytes.NewReader(document))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') {
		return nil, false, false
	}
	var result json.RawMessage
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, false, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false, false
		}
		if key == name {
			if result != nil {
				return nil, true, false
			}
			result = value
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false, false
	}
	_, err = decoder.Token()
	return result, result != nil, err == io.EOF
}

func jsonModel(value json.RawMessage) (string, bool) {
	var model string
	if !observation.ValidJSONString(value) || json.Unmarshal(value, &model) != nil || model == "" {
		return "", false
	}
	return model, true
}

func mapRequestModel(req *http.Request, op operation, body []byte, wire string) ([]byte, bool, error) {
	if op.native == database.NativeGemini && !validGeminiModel(wire) {
		return nil, false, errors.New("invalid mapped Gemini model resource")
	}
	if op.native == database.NativeGemini && op.endpoint.Operation != database.OperationCountTokens {
		return body, false, nil
	}
	decoded := body
	if strings.EqualFold(req.Header.Get("Content-Encoding"), "gzip") {
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, false, err
		}
		defer reader.Close()
		decoded, err = readBounded(reader)
		if err != nil {
			return nil, false, err
		}
	}
	if op.native != database.NativeGemini {
		value, _ := json.Marshal(wire)
		_, exists, valid := jsonMember(decoded, "model")
		if !valid {
			return nil, false, errors.New("ambiguous model mapping")
		}
		if !exists {
			document := bytes.TrimSpace(decoded)
			separator := ","
			if len(bytes.TrimSpace(document[1:len(document)-1])) == 0 {
				separator = ""
			}
			updated := bytes.Clone(document[:len(document)-1])
			updated = append(updated, separator+`"model":`...)
			updated = append(updated, value...)
			return append(updated, '}'), true, nil
		}
		mapped, found, err := replaceJSONField(decoded, "model", func([]byte) ([]byte, bool) { return value, true })
		return mapped, found, err
	}
	var nestedErr error
	if _, _, valid := jsonMember(decoded, "generateContentRequest"); !valid {
		return nil, false, errors.New("ambiguous Gemini countTokens body")
	}
	mapped, changed, err := replaceJSONField(decoded, "generateContentRequest", func(nested []byte) ([]byte, bool) {
		if _, _, valid := jsonMember(nested, "model"); !valid {
			nestedErr = errors.New("ambiguous Gemini nested model")
			return nil, false
		}
		var found bool
		nested, found, nestedErr = replaceJSONField(nested, "model", func(old []byte) ([]byte, bool) {
			oldModel, _ := jsonModel(old)
			newModel := wire
			if strings.HasPrefix(oldModel, "models/") && !strings.HasPrefix(wire, "models/") {
				newModel = "models/" + wire
			}
			value, _ := json.Marshal(newModel)
			return value, true
		})
		return nested, found
	})
	if nestedErr != nil {
		return nil, false, nestedErr
	}
	if !changed {
		return body, false, err
	}
	return mapped, true, err
}

// Input was fully validated by jsonMember before entering this function.
// InputOffset leaves punctuation and every other field in their original form.
func replaceJSONField(document []byte, key string, replace func([]byte) ([]byte, bool)) ([]byte, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(document))
	if _, err := decoder.Token(); err != nil {
		return nil, false, err
	}
	for decoder.More() {
		field, err := decoder.Token()
		if err != nil {
			return nil, false, err
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, false, err
		}
		if field != key {
			continue
		}
		value, changed := replace(raw)
		if !changed {
			return document, false, nil
		}
		end := int(decoder.InputOffset())
		start := end - len(raw)
		output := make([]byte, 0, len(document)-len(raw)+len(value))
		output = append(output, document[:start]...)
		output = append(output, value...)
		output = append(output, document[end:]...)
		return output, true, nil
	}
	return document, false, nil
}
