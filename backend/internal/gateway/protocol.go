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
	"strconv"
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

// IsDataPlanePath reports whether an escaped HTTP request path belongs to the
// AI data plane (prefixed by a version segment such as /v1/, /v1beta/,
// /v1alpha/, or /v2/) rather than ordinary site or scanner paths. If a future
// native protocol introduces a non-/v<digits>.../ prefix, update this function
// alongside identifyOperation.
func IsDataPlanePath(path string) bool {
	if !strings.HasPrefix(path, "/") {
		return false
	}
	segment, _, hasSlash := strings.Cut(path[1:], "/")
	if !hasSlash || len(segment) < 2 || segment[0] != 'v' {
		return false
	}
	if segment[1] < '0' || segment[1] > '9' {
		return false
	}
	for i := 2; i < len(segment); i++ {
		c := segment[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z')) {
			return false
		}
	}
	return true
}

func identifyOperation(req *http.Request) (operation, bool) {
	if req.Method != http.MethodPost {
		return operation{}, false
	}
	switch req.URL.EscapedPath() {
	case "/v1/responses":
		return operation{database.NativeOpenAI, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationResponses}, ""}, true
	case "/v1/responses/compact":
		return operation{database.NativeOpenAI, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationResponsesCompact}, ""}, true
	case "/v1/responses/input_tokens":
		return operation{database.NativeOpenAI, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationResponsesInputTokens}, ""}, true
	case "/v1/chat/completions":
		return operation{database.NativeOpenAI, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationChatCompletions}, ""}, true
	case "/v1/embeddings":
		return operation{database.NativeOpenAI, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationEmbeddings}, ""}, true
	case "/v1/images/generations":
		return operation{database.NativeOpenAI, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationImagesGenerations}, ""}, true
	case "/v1/audio/speech":
		return operation{database.NativeOpenAI, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationAudioSpeech}, ""}, true
	case "/v1/moderations":
		return operation{database.NativeOpenAI, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationModerations}, ""}, true
	case "/v1/messages":
		return operation{database.NativeAnthropic, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationMessages}, ""}, true
	case "/v1/messages/count_tokens":
		return operation{database.NativeAnthropic, database.NativeEndpoint{Version: database.NativeVersionV1, Operation: database.OperationCountTokens}, ""}, true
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
	endpoint := database.NativeEndpoint{Version: version}
	switch verb {
	case "generateContent":
		endpoint.Operation = database.OperationGenerate
	case "streamGenerateContent":
		endpoint.Operation = database.OperationStreamGenerateContent
	case "countTokens":
		endpoint.Operation = database.OperationCountTokens
	case "embedContent":
		endpoint.Operation = database.OperationEmbedContent
	case "batchEmbedContents":
		endpoint.Operation = database.OperationBatchEmbedContents
	default:
		return operation{}, false
	}
	return operation{database.NativeGemini, endpoint, model}, true
}

func geminiNeedsBodyModelCheck(op operation) bool {
	if op.native != database.NativeGemini {
		return false
	}
	switch op.endpoint.Operation {
	case database.OperationCountTokens, database.OperationEmbedContent, database.OperationBatchEmbedContents:
		return true
	default:
		return false
	}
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
	case database.NativeAnthropic:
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
	if op.native == database.NativeGemini && !geminiNeedsBodyModelCheck(op) {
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
	switch op.endpoint.Operation {
	case database.OperationCountTokens:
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
				if !valid || !matchesGeminiModel(model, op.pathModel) {
					return modelFact{state: "invalid"}
				}
			}
		}
		return availableModel(op.pathModel)
	case database.OperationEmbedContent:
		wireValue, found, valid := jsonMember(document, "model")
		if !valid {
			return modelFact{state: "unavailable"}
		}
		if found {
			model, valid := jsonModel(wireValue)
			if !valid || !matchesGeminiModel(model, op.pathModel) {
				return modelFact{state: "invalid"}
			}
		}
		return availableModel(op.pathModel)
	case database.OperationBatchEmbedContents:
		requestsRaw, found, valid := jsonMember(document, "requests")
		if !valid {
			return modelFact{state: "unavailable"}
		}
		if found {
			elements, ok := jsonArrayElements(requestsRaw)
			if !ok {
				return modelFact{state: "invalid"}
			}
			for _, elem := range elements {
				wireValue, hasModel, valid := jsonMember(elem, "model")
				if !valid {
					return modelFact{state: "unavailable"}
				}
				if hasModel {
					model, valid := jsonModel(wireValue)
					if !valid || !matchesGeminiModel(model, op.pathModel) {
						return modelFact{state: "invalid"}
					}
				}
			}
		}
		return availableModel(op.pathModel)
	default:
		return availableModel(op.pathModel)
	}
}

func matchesGeminiModel(model, pathModel string) bool {
	return model == pathModel || strings.TrimPrefix(model, "models/") == pathModel
}

func jsonArrayElements(raw []byte) ([]json.RawMessage, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('[') {
		return nil, false
	}
	var elements []json.RawMessage
	for decoder.More() {
		var elem json.RawMessage
		if err := decoder.Decode(&elem); err != nil {
			return nil, false
		}
		elements = append(elements, elem)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false
	}
	_, err = decoder.Token()
	return elements, err == io.EOF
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

func jsonInt(value json.RawMessage) (int64, bool) {
	raw := bytes.TrimSpace(value)
	if len(raw) == 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func inspectReasoningEffort(req *http.Request, op operation, encoded []byte) string {
	if len(encoded) == 0 {
		return ""
	}
	var header http.Header
	if req != nil {
		header = req.Header
	}
	switch {
	case op.native == database.NativeOpenAI && op.endpoint.Operation == database.OperationResponses:
		document, err := policyBody(header, encoded)
		if err != nil {
			return ""
		}
		reasoning, present, valid := jsonMember(document, "reasoning")
		if !present || !valid {
			return ""
		}
		effortRaw, present, valid := jsonMember(reasoning, "effort")
		if !present || !valid {
			return ""
		}
		effort, ok := jsonModel(effortRaw)
		if !ok {
			return ""
		}
		return effort
	case op.native == database.NativeOpenAI && op.endpoint.Operation == database.OperationChatCompletions:
		document, err := policyBody(header, encoded)
		if err != nil {
			return ""
		}
		effortRaw, present, valid := jsonMember(document, "reasoning_effort")
		if !present || !valid {
			return ""
		}
		effort, ok := jsonModel(effortRaw)
		if !ok {
			return ""
		}
		return effort
	case op.native == database.NativeAnthropic && op.endpoint.Operation == database.OperationMessages:
		document, err := policyBody(header, encoded)
		if err != nil {
			return ""
		}
		if outputConfig, present, valid := jsonMember(document, "output_config"); present && valid {
			if effortRaw, present, valid := jsonMember(outputConfig, "effort"); present && valid {
				if effort, ok := jsonModel(effortRaw); ok {
					return effort
				}
			}
		}
		thinking, present, valid := jsonMember(document, "thinking")
		if !present || !valid {
			return ""
		}
		typeRaw, present, valid := jsonMember(thinking, "type")
		if !present || !valid {
			return ""
		}
		thinkingType, ok := jsonModel(typeRaw)
		if !ok {
			return ""
		}
		switch thinkingType {
		case "disabled", "adaptive":
			return thinkingType
		case "enabled":
			if budgetRaw, present, valid := jsonMember(thinking, "budget_tokens"); present && valid {
				if budget, ok := jsonInt(budgetRaw); ok {
					return "budget:" + strconv.FormatInt(budget, 10)
				}
			}
			return "enabled"
		default:
			return ""
		}
	case op.native == database.NativeGemini && (op.endpoint.Operation == database.OperationGenerate || op.endpoint.Operation == database.OperationStreamGenerateContent):
		document, err := policyBody(header, encoded)
		if err != nil {
			return ""
		}
		genConfig, present, valid := jsonMember(document, "generationConfig")
		if !present || !valid {
			return ""
		}
		thinkingConfig, present, valid := jsonMember(genConfig, "thinkingConfig")
		if !present || !valid {
			return ""
		}
		if levelRaw, present, valid := jsonMember(thinkingConfig, "thinkingLevel"); present && valid {
			if level, ok := jsonModel(levelRaw); ok {
				return level
			}
		}
		if budgetRaw, present, valid := jsonMember(thinkingConfig, "thinkingBudget"); present && valid {
			if budget, ok := jsonInt(budgetRaw); ok {
				return "budget:" + strconv.FormatInt(budget, 10)
			}
		}
		return ""
	default:
		return ""
	}
}

func mapRequestModel(req *http.Request, op operation, body []byte, wire string) ([]byte, bool, error) {
	if op.native == database.NativeGemini && !validGeminiModel(wire) {
		return nil, false, errors.New("invalid mapped Gemini model resource")
	}
	if op.native == database.NativeGemini && !geminiNeedsBodyModelCheck(op) {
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
	switch op.endpoint.Operation {
	case database.OperationCountTokens:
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
				return encodeMappedGeminiModel(oldModel, wire), true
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
	case database.OperationEmbedContent:
		_, exists, valid := jsonMember(decoded, "model")
		if !valid {
			return nil, false, errors.New("ambiguous Gemini embedContent body")
		}
		if !exists {
			return body, false, nil
		}
		var modelErr error
		mapped, changed, err := replaceJSONField(decoded, "model", func(old []byte) ([]byte, bool) {
			oldModel, ok := jsonModel(old)
			if !ok {
				modelErr = errors.New("invalid Gemini embedContent model")
				return nil, false
			}
			return encodeMappedGeminiModel(oldModel, wire), true
		})
		if modelErr != nil {
			return nil, false, modelErr
		}
		if !changed {
			return body, false, err
		}
		return mapped, true, err
	case database.OperationBatchEmbedContents:
		_, exists, valid := jsonMember(decoded, "requests")
		if !valid {
			return nil, false, errors.New("ambiguous Gemini batchEmbedContents body")
		}
		if !exists {
			return body, false, nil
		}
		var nestedErr error
		mapped, changed, err := replaceJSONField(decoded, "requests", func(requestsRaw []byte) ([]byte, bool) {
			var replaced []byte
			var anyChanged bool
			replaced, anyChanged, nestedErr = replaceJSONArrayElements(requestsRaw, func(elem []byte) ([]byte, bool, error) {
				_, hasModel, valid := jsonMember(elem, "model")
				if !valid {
					return nil, false, errors.New("ambiguous Gemini batchEmbedContents element")
				}
				if !hasModel {
					return elem, false, nil
				}
				var itemErr error
				updated, found, err := replaceJSONField(elem, "model", func(old []byte) ([]byte, bool) {
					oldModel, ok := jsonModel(old)
					if !ok {
						itemErr = errors.New("invalid Gemini batchEmbedContents element model")
						return nil, false
					}
					return encodeMappedGeminiModel(oldModel, wire), true
				})
				if itemErr != nil {
					return nil, false, itemErr
				}
				return updated, found, err
			})
			return replaced, anyChanged
		})
		if nestedErr != nil {
			return nil, false, nestedErr
		}
		if !changed {
			return body, false, err
		}
		return mapped, true, err
	default:
		return body, false, nil
	}
}

func encodeMappedGeminiModel(oldModel, wire string) []byte {
	newModel := wire
	if strings.HasPrefix(oldModel, "models/") && !strings.HasPrefix(wire, "models/") {
		newModel = "models/" + wire
	}
	value, _ := json.Marshal(newModel)
	return value
}

func replaceJSONArrayElements(document []byte, replace func([]byte) ([]byte, bool, error)) ([]byte, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(document))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('[') {
		return nil, false, errors.New("expected JSON array")
	}
	var output []byte
	last := 0
	changedAny := false
	for decoder.More() {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, false, err
		}
		end := int(decoder.InputOffset())
		start := end - len(raw)
		if start < last || end > len(document) || !bytes.Equal(document[start:end], raw) {
			return nil, false, errors.New("invalid JSON array element span")
		}
		value, changed, err := replace(raw)
		if err != nil {
			return nil, false, err
		}
		if changed {
			if !changedAny {
				output = make([]byte, 0, len(document))
				changedAny = true
			}
			output = append(output, document[last:start]...)
			output = append(output, value...)
			last = end
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, false, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, false, errors.New("unexpected trailing tokens after JSON array")
	}
	if !changedAny {
		return document, false, nil
	}
	output = append(output, document[last:]...)
	return output, true, nil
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
