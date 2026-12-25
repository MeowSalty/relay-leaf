package gateway

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"strconv"
	"strings"
)

var newPolicyUnitBudget = policy.DefaultUnitBudget

func responsePolicyPrograms(profile *plan, selected target) []*policy.Program {
	result := make([]*policy.Program, 0, len(profile.entryPolicies)+len(selected.policies))
	result = append(result, profile.entryPolicies...)
	return append(result, selected.policies...)
}

type responsePolicy struct {
	runtime             *Runtime
	selected            target
	logger              *slog.Logger
	attempt             int
	maxAttempts         int
	sameTargetAttempts  func() int
	remainingCandidates func() int
	upstreamID          int64
	credentialID        int64
	streamingRequest    bool
	nonStreamTimer      *attemptTimer
	responseCandidates  []candidateModel
	previous            *failureFacts
	skipFrames          int
	streamRetry         *streamRetryWindow
	programs            []*policy.Program
	op                  operation
	model               string
	reasoningEffort     string
	selectedModel       string
	originalModel       modelFact
	attemptFacts        map[string]any
	replay              []byte
	memory              *policyMemory
	record              *observation.Request
	diagnostics         diagnosticPolicy
}

func (p responsePolicy) effectiveAttempt() int {
	if p.attempt > 0 {
		return p.attempt
	}
	return len(p.recordAttempts()) + 1
}

func (p responsePolicy) run(ctx context.Context, window policy.Window, response *http.Response, body []byte, prior ...*policy.Result) (policy.Result, error) {
	var combined policy.Result
	var activeContinue *policy.ContinuePlan
	var activeRepair *policy.BodyEdit
	if len(prior) != 0 && prior[0] != nil {
		activeContinue = prior[0].Continue
		activeRepair = prior[0].Repair
	}
	unitBudget := newPolicyUnitBudget()
	attemptNum := p.effectiveAttempt()
	for index, program := range p.programs {
		if !program.Has(window) {
			continue
		}
		headers := response.Header.Clone()
		for name := range headers {
			if protectedHeader(name) {
				headers.Del(name)
			}
		}
		maxAttempts := p.maxAttempts
		if maxAttempts <= 0 {
			maxAttempts = database.Routing{}.AttemptLimit()
		}
		sameTargetAttempts := 1
		if p.sameTargetAttempts != nil {
			sameTargetAttempts = max(p.sameTargetAttempts(), 1)
		}
		remainingCandidates := 0
		if p.remainingCandidates != nil {
			remainingCandidates = max(p.remainingCandidates(), 0)
		}
		facts := map[string]any{
			"native_interface":     string(p.op.native),
			"operation":            string(p.op.endpoint.Operation),
			"version":              p.op.endpoint.Version,
			"wire_model":           p.model,
			"selected_wire_model":  p.selectedModel,
			"original_model":       p.originalModel.value,
			"original_model_state": p.originalModel.state,
			"attempt":              attemptNum,
			"max_attempts":         maxAttempts,
			"same_target_attempts": sameTargetAttempts,
			"remaining_candidates": remainingCandidates,
		}
		if response.StatusCode != 0 {
			facts["status"] = response.StatusCode
		}
		for name, value := range p.attemptFacts {
			facts[name] = value
		}
		input := policy.Input{
			Facts:   facts,
			Headers: headers, ProtectedHeader: protectedHeader,
		}
		if p.runtime != nil && p.selected.credential.ID > 0 && p.model != "" {
			input.RuntimeHealth = p.runtime.targetHealthView(p.selected, p.op, p.model)
		}
		if body != nil {
			input.Body = func(context.Context) ([]byte, error) { return body, nil }
		}
		if p.replay != nil {
			input.ReplayBody = func(context.Context) ([]byte, error) { return p.replay, nil }
		}
		p.previous.into(&input)
		input.Continue = activeContinue
		slot := p.memory.responseInput(index, &input)
		result, err := program.Run(ctx, window, input, policy.Limits{Unit: unitBudget})
		if err != nil {
			if errors.Is(err, policy.ErrUnitBudget) {
				logPolicyFailure(p.logger, nil, -1, window, err, attemptNum)
				p.diagnostics.addScoped(p.record, attemptNum, window, err, "response")
			} else {
				logPolicyFailure(p.logger, p.diagnostics.attachments, index, window, err, attemptNum)
				p.diagnostics.add(p.record, attemptNum, window, err, index)
			}
			return policy.Result{}, err
		}
		if slot != nil && result.ConfirmMemory != nil {
			slot.confirmed = *result.ConfirmMemory
		}
		if slot != nil && result.Memory != nil {
			slot.propose(result.Memory, result.ConfirmMemory != nil && *result.ConfirmMemory)
		}
		applyHeaderEdits(response.Header, result.Headers)
		dropped := false
		if result.Body != nil {
			combined.Body = result.Body
			if window == policy.ResponseFrame {
				body, err = policy.ApplyFrameEdit(body, result.Body, 1<<20)
				if err != nil {
					logPolicyFailure(p.logger, p.diagnostics.attachments, index, window, err, attemptNum)
					p.diagnostics.add(p.record, attemptNum, window, err, index)
					return policy.Result{}, err
				}
				combined.Body = &policy.BodyEdit{Bytes: body, Drop: result.Body.Drop}
				dropped = result.Body.Drop
			} else {
				body = result.Body.Bytes
			}
		}
		if result.Continue != nil {
			activeContinue, err = policy.MergeContinue(activeContinue, result.Continue)
			if err != nil {
				logPolicyFailure(p.logger, nil, -1, window, err, attemptNum)
				p.diagnostics.addScoped(p.record, attemptNum, window, err, "response")
				return policy.Result{}, err
			}
			combined.Continue = activeContinue
		}
		if result.Repair != nil {
			if activeRepair != nil && !bytes.Equal(activeRepair.Bytes, result.Repair.Bytes) {
				logPolicyFailure(p.logger, nil, -1, window, policy.ErrOutput, attemptNum)
				p.diagnostics.addScoped(p.record, attemptNum, window, policy.ErrOutput, "response")
				return policy.Result{}, policy.ErrOutput
			}
			activeRepair = result.Repair
			combined.Repair = result.Repair
		}
		if result.Buffer != nil {
			if combined.Buffer == nil {
				combined.Buffer = result.Buffer
			} else {
				combined.Buffer = &policy.BufferRequest{MaxBytes: min(combined.Buffer.MaxBytes, result.Buffer.MaxBytes),
					AllowPassthrough: combined.Buffer.AllowPassthrough && result.Buffer.AllowPassthrough}
			}
		}
		if result.Isolate != nil {
			if p.runtime != nil {
				p.runtime.installPolicyIsolation(p.selected, p.op, p.model, result.Isolate)
			}
			combined.Isolate = result.Isolate
		}
		if dropped {
			return combined, nil
		}
	}
	return combined, nil
}

func (p responsePolicy) attemptResult(ctx context.Context, response *http.Response, body []byte, decision *policy.Result) error {
	result, err := p.run(ctx, policy.AttemptResult, response, body, decision)
	if err != nil {
		return err
	}
	if err := mergeDecision(decision, result); err != nil {
		logPolicyFailure(p.logger, nil, -1, policy.AttemptResult, err, p.effectiveAttempt())
		p.diagnostics.addScoped(p.record, p.effectiveAttempt(), policy.AttemptResult, err, "response")
		return err
	}
	return nil
}

func (p responsePolicy) recordAttempts() []observation.Attempt {
	if p.record == nil {
		return nil
	}
	return p.record.Attempts
}

func (p responsePolicy) has(window policy.Window) bool {
	for _, program := range p.programs {
		if program.Has(window) {
			return true
		}
	}
	return false
}

func (p responsePolicy) transformFrames(ctx context.Context, w http.ResponseWriter, dst io.Writer, closeKeepAlive func(), response *http.Response) {
	reader := bufio.NewReader(response.Body)
	for {
		frame, err := readSSEFrame(reader)
		if err == io.EOF && len(frame) == 0 {
			closeKeepAlive()
			finishDelivery(w)
			return
		}
		if err != nil {
			reason := "response_aborted"
			if errors.Is(err, errUpstreamIdleTimeout) {
				reason = "stream_idle_timeout"
			}
			logDeliveryAborted(p.logger, p.attempt, p.upstreamID, reason, "frame_read")
			panic(http.ErrAbortHandler)
		}
		if p.skipFrames > 0 {
			p.skipFrames--
			if _, err := dst.Write(frame); err != nil {
				return
			}
			continue
		}
		result, err := p.run(ctx, policy.ResponseFrame, response, frame)
		if err != nil || result.Continue != nil {
			if err == nil {
				logPolicyFailure(p.logger, nil, -1, policy.ResponseFrame, policy.ErrOutput, p.effectiveAttempt())
				p.diagnostics.addScoped(p.record, p.effectiveAttempt(), policy.ResponseFrame, policy.ErrOutput, "response")
			}
			logDeliveryAborted(p.logger, p.attempt, p.upstreamID, "response_aborted", "frame_policy")
			panic(http.ErrAbortHandler)
		}
		if result.Body != nil {
			if result.Body.Drop {
				continue
			}
			frame = result.Body.Bytes
		}
		if _, err := dst.Write(frame); err != nil {
			return
		}
	}
}

func preparePolicy(req *http.Request, op operation, body []byte, inspection *requestInspection, query url.Values, program *policy.Program, original modelFact, model, scope string, memory *policyMemory, index int, previous *failureFacts, runtimeHealth *policy.RuntimeHealthView, extraFacts map[string]any, unit *policy.UnitBudget) (*http.Request, []byte, *string, error) {
	if !program.Has(policy.PrepareRequest) {
		return req, body, nil, nil
	}
	headers := req.Header.Clone()
	for name := range headers {
		if protectedHeader(name) {
			headers.Del(name)
		}
	}
	safeQuery := make(url.Values, len(query))
	for name, values := range query {
		if !protectedQuery(name) {
			safeQuery[name] = values
		}
	}
	facts := map[string]any{"native_interface": string(op.native), "version": op.endpoint.Version,
		"operation": string(op.endpoint.Operation), "model": model, "scope": scope, "original_model": original.value, "original_model_state": original.state}
	for name, value := range extraFacts {
		facts[name] = value
	}
	input := policy.Input{
		Facts:   facts,
		Headers: headers, Query: safeQuery,
		Body: func(ctx context.Context) ([]byte, error) {
			if body == nil && inspection != nil {
				encoded, err := inspection.inspect(ctx)
				if err != nil {
					return nil, err
				}
				body = encoded
			}
			return policyBody(req.Header, body)
		},
		ProtectedHeader: protectedHeader, ProtectedQuery: protectedQuery,
		RuntimeHealth: runtimeHealth,
	}
	previous.into(&input)
	slot := memory.input(index, &input)
	result, err := program.Run(req.Context(), policy.PrepareRequest, input, policy.Limits{Unit: unit})
	if err != nil {
		return nil, nil, nil, err
	}
	if slot != nil {
		slot.propose(result.Memory, false)
		slot.usedTarget = result.UseTargetMemory
		if result.UseTargetMemory && !slot.targeted.Compatible(memory.scope) {
			return nil, nil, nil, policy.ErrOutput
		}
	}
	if result.Body == nil && result.Model == nil && len(result.Headers) == 0 && len(result.Query) == 0 {
		return req, body, nil, nil
	}
	change := req.Clone(req.Context())
	applyHeaderEdits(change.Header, result.Headers)
	for name, values := range result.Query {
		if values == nil {
			query.Del(name)
		} else {
			query[name] = values
		}
	}
	if result.Body != nil {
		body = result.Body.Bytes
		clearEntityHeaders(change.Header)
	}
	if result.Model != nil {
		if op.native == database.NativeGemini && !validGeminiModel(*result.Model) {
			return nil, nil, nil, policy.ErrOutput
		}
		mapped, changed, err := mapRequestModel(change, op, body, *result.Model)
		if err != nil {
			return nil, nil, nil, err
		}
		if changed {
			body = mapped
			clearEntityHeaders(change.Header)
		}
	}
	if geminiNeedsBodyModelCheck(op) && (result.Body != nil || result.Model != nil) {
		candidate := op
		if result.Model != nil {
			candidate.pathModel = *result.Model
		}
		if !inspectModel(change, candidate, body).usable() {
			return nil, nil, nil, policy.ErrOutput
		}
	}
	if op.native != database.NativeGemini && result.Body != nil {
		value, present, reliable := jsonMember(body, "model")
		if !reliable {
			return nil, nil, nil, policy.ErrOutput
		}
		var writtenModel string
		if present {
			writtenModel, _ = jsonModel(value)
		}
		result.Model = &writtenModel
	}
	return change, body, result.Model, nil
}

func applyHeaderEdits(headers http.Header, edits map[string][]string) {
	for name, values := range edits {
		headers.Del(name)
		for _, value := range values {
			headers.Add(name, value)
		}
	}
}

func clearEntityHeaders(headers http.Header) {
	for _, name := range []string{"Content-Encoding", "Content-Length", "Content-MD5", "Digest", "Content-Digest", "Repr-Digest", "Signature", "Signature-Input"} {
		headers.Del(name)
	}
}

func policyBody(headers http.Header, body []byte) ([]byte, error) {
	switch encoding := headers.Get("Content-Encoding"); {
	case encoding == "" || strings.EqualFold(encoding, "identity"):
		return body, nil
	case strings.EqualFold(encoding, "gzip"):
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		return readBounded(reader)
	default:
		return nil, errors.New("unsupported content encoding")
	}
}

func ProtectedHeader(name string) bool { return protectedHeader(name) }

func protectedHeader(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "x-api-key", "x-goog-api-key", "proxy-authorization", "proxy-authenticate", "cookie", "set-cookie",
		"host", "connection", "upgrade", "content-length", "content-type", "content-encoding", "transfer-encoding", "te", "trailer":
		return true
	}
	return false
}

func ProtectedQuery(name string) bool { return protectedQuery(name) }

func protectedQuery(name string) bool { return name == "key" || name == "alt" }

func replaceResponseBody(response *http.Response, body []byte) {
	_ = response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(body))
	clearEntityHeaders(response.Header)
}

func policyFailureCategory(err error) string {
	switch {
	case errors.Is(err, policy.ErrBudget):
		return "budget"
	case errors.Is(err, policy.ErrOutput):
		return "invalid_output"
	case errors.Is(err, policy.ErrInput):
		return "invalid_input"
	default:
		return "policy_error"
	}
}

func logPolicyFailure(logger *slog.Logger, attachments []policyAttachment, index int, window policy.Window, err error, attempt int) {
	var policyID string
	if index >= 0 && index < len(attachments) && attachments[index].owner.PolicyID > 0 {
		policyID = strconv.FormatInt(attachments[index].owner.PolicyID, 10)
	}
	logging.Ensure(logger).Warn("gateway.policy.failed",
		"policy_id", policyID,
		"window", string(window),
		"category", policyFailureCategory(err),
		"attempt", attempt,
	)
}
