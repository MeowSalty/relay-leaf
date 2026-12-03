package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"relay-leaf/backend/internal/recovery"
	"relay-leaf/backend/internal/sessionkey"
)

func (r *Runtime) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	record := observation.Request{ID: rand.Text(), StartedAt: time.Now().UTC(), Stage: "operation",
		Delivery: &observation.Delivery{State: "none"}}
	clientContext := req.Context()
	defer func() {
		if clientContext.Err() != nil {
			record.Stage = "canceled"
		}
		select {
		case r.observations <- record:
		default:
			r.observationGaps.add(record, "queue_full")
		}
	}()
	op, supported := identifyOperation(req)
	if !supported {
		gatewayError(w, http.StatusNotFound, "operation_not_supported", "native operation is not supported")
		return
	}
	record.Operation = string(op.native) + "/" + op.endpoint.Version + "/" + string(op.endpoint.Operation)
	query, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil {
		gatewayError(w, http.StatusBadRequest, "invalid_query", "query encoding is invalid")
		return
	}
	if op.endpoint.Operation == database.OperationStreamGenerateContent {
		values := query["alt"]
		if len(values) != 1 || values[0] != "sse" {
			gatewayError(w, http.StatusBadRequest, "invalid_query", "streaming requires exactly one alt=sse")
			return
		}
	}
	material, err := inboundKey(req, op, query)
	record.Stage = "authentication"
	if err != nil {
		record.Authentication = "rejected"
		gatewayError(w, http.StatusUnauthorized, "authentication_required", err.Error())
		return
	}
	key, profile, err := r.pin(material)
	if errors.Is(err, ErrAuthentication) {
		record.Authentication = "rejected"
		gatewayError(w, http.StatusUnauthorized, "authentication_required", err.Error())
		return
	}
	record.Authentication = "accepted"
	record.CallerID = key.ID
	record.Stage = "configuration"
	if err != nil {
		gatewayError(w, http.StatusServiceUnavailable, "configuration_unavailable", err.Error())
		return
	}
	record.RequestProfileID = profile.id
	record.ProfileRevision = profile.revision
	record.Stage = "input"
	var body []byte
	var inspection *requestInspection
	pathModelOnly := op.native == database.NativeGemini && op.endpoint.Operation != database.OperationCountTokens
	if pathModelOnly && req.Body != nil && req.Body != http.NoBody {
		inspection = &requestInspection{writer: w, body: req.Body}
		if profile.routing.AllowRetries && req.ContentLength >= 0 && req.ContentLength <= maxRequestBody {
			body, _ = inspection.inspect(req.Context())
		}
	}
	if !pathModelOnly {
		body, err = readRequestBody(w, req)
	}
	if err != nil {
		requestBodyError(w, err)
		return
	}
	originalModel := inspectModel(req, op, body)
	model, modelUsable := originalModel.value, originalModel.usable()
	record.Model, record.ModelState = model, originalModel.state
	record.Stage = "routing"
	loadSessionBody := func() ([]byte, error) {
		if body == nil && inspection != nil {
			encoded, err := inspection.inspect(req.Context())
			if err != nil {
				return nil, err
			}
			body = encoded
		}
		return policyBody(req.Header, body)
	}
	var originalSession sessionkey.Fact
	if profile.needsMemorySession() {
		originalSession = resolveSession(req, query, loadSessionBody, profile.routing)
	}
	originalRequest := req
	var entryMemory *policyMemory
	var originalResponse responsesRequest
	isResponse := op.native == database.NativeResponses && op.endpoint.Operation == database.OperationGenerate
	if isResponse {
		originalResponse = inspectResponsesRequest(req, body)
	}
	if profile.routing.SessionHeader != "" || len(profile.routing.SessionSources) > 0 || profile.entryMemory.enabled || len(profile.targets) > 0 {
		entryMemory = &policyMemory{store: r.memory, scope: requestMemoryScope(originalSession, key.ID, op)}
		if profile.entryPolicy != nil {
			entryMemory.attachments = []policyAttachment{profile.entryMemory}
			entryMemory.slots = make([]memorySlot, 1)
		}
	}
	if profile.entryPolicy != nil {
		var requested *string
		req, body, requested, err = preparePolicy(req, op, body, inspection, query, profile.entryPolicy, originalModel, model, "entry", entryMemory, 0, nil)
		if err != nil {
			diagnosticPolicy{text: profile.routing.SavePolicyErrorText, secret: []string{material}, attachments: []policyAttachment{profile.entryMemory}}.add(&record, 0, policy.PrepareRequest, err, 0)
			gatewayError(w, http.StatusBadRequest, "policy_failure", "entry policy failed to prepare request")
			return
		}
		if requested != nil {
			modelUsable = *requested != ""
			if op.native == database.NativeGemini {
				op.pathModel = *requested
			}
			model = *requested
		}
	}
	var reference string
	var strict bool
	if isResponse {
		facts := inspectResponsesRequest(req, body)
		strict = profile.routing.TrackResponses && !facts.background
		if strict && (facts.invalid() || (!originalResponse.background && originalResponse.invalid())) {
			gatewayError(w, http.StatusBadRequest, "continuation_unavailable", "Responses reference cannot be verified")
			return
		}
		reference = facts.reference
		if originalResponse.reference != reference && !r.canReplaceResponseReference(req.Context(), key.ID, originalResponse.reference) {
			gatewayError(w, http.StatusBadRequest, "continuation_unavailable", "policy changed a bound Responses reference")
			return
		}
	}
	if !modelUsable && (!profile.routing.AllowModelIndependent || op.native == database.NativeGemini) {
		gatewayError(w, http.StatusBadRequest, "model_unavailable", "required model could not be determined")
		return
	}
	candidates := r.modelCandidates(key, profile, op, model, modelUsable)
	responseCandidates := candidates
	if reference != "" {
		var originalCandidates []candidateModel
		if originalResponse.reference != reference {
			originalRequest = nil
		} else if model != originalModel.value || modelUsable != originalModel.usable() {
			originalCandidates = r.modelCandidates(key, profile, op, originalModel.value, originalModel.usable())
		} else if !sameResponseContext(req, originalRequest) {
			originalCandidates = candidates
		} else {
			originalRequest = nil
		}
		lookup, cancel := context.WithTimeout(req.Context(), 5*time.Second)
		candidates, err = r.restrictResponseCandidates(lookup, key, reference, strict, req, candidates, originalRequest, originalCandidates)
		cancel()
		if err != nil {
			gatewayError(w, http.StatusServiceUnavailable, "continuation_unavailable", "Responses reference target cannot be verified")
			return
		}
	}
	if len(candidates) == 0 {
		gatewayError(w, http.StatusServiceUnavailable, "no_target", "no eligible upstream target")
		return
	}
	available := slices.DeleteFunc(slices.Clone(candidates), func(candidate candidateModel) bool {
		return !r.available(candidate.target, op, candidate.wire)
	})
	if len(available) == 0 {
		gatewayError(w, http.StatusServiceUnavailable, "no_target", "no currently available upstream target")
		return
	}
	var affinity affinityGuard
	if profile.routing.SoftAffinity {
		session := resolveSession(req, query, loadSessionBody, profile.routing)
		affinity = r.lockAffinity(session, key.ID, op, originalModel.value, originalModel.usable())
	}
	if affinity.unlock != nil {
		defer affinity.unlock()
	}
	selected, ok := r.selectWithAffinity(affinity, available, profile.routing)
	if !ok {
		gatewayError(w, http.StatusServiceUnavailable, "selection_unavailable", "multiple targets require an explicit selection policy")
		return
	}
	replayRequest, replayBody := req, body
	attempted := make(map[cooldownKey]bool)
	var cumulativeWait time.Duration
	var previous *failureFacts
	for ordinal := 1; ; ordinal++ {
		accept := func(next *continuation) bool {
			if (inspection != nil && body == nil && inspection.data == nil && next.repair == nil) ||
				ordinal >= profile.routing.AttemptLimit() || cumulativeWait+next.plan.Delay > 5*time.Second {
				return false
			}
			if deadline, hasDeadline := req.Context().Deadline(); hasDeadline && time.Until(deadline) <= next.plan.Delay {
				return false
			}
			for _, candidate := range candidates {
				same := securityKey(candidate.target, op, candidate.wire) == securityKey(selected.target, op, selected.wire)
				if (next.plan.Action == policy.RetrySame && !same) || (next.plan.Action == policy.Reselect && attempted[securityKey(candidate.target, op, candidate.wire)]) {
					continue
				}
				if r.permitted(key, candidate.target) && (next.plan.Delay > 0 || r.available(candidate.target, op, candidate.wire)) {
					return true
				}
			}
			return false
		}
		completed, next := r.prepareSend(w, replayRequest, key, profile, body, inspection, query, op, originalModel, model, selected, strict, affinity, &record, entryMemory, accept, previous, attempted, candidates, responseCandidates, reference)
		if completed || next == nil {
			return
		}
		previous = next.prior
		if body == nil && inspection != nil {
			body, replayBody = inspection.data, inspection.data
		}
		if affinity.unlock != nil {
			affinity.unlock()
			affinity.unlock = nil
		}
		cumulativeWait += next.plan.Delay
		timer := time.NewTimer(time.Until(next.ready))
		select {
		case <-req.Context().Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		if next.plan.Action == policy.Reselect {
			remaining := make([]candidateModel, 0, len(candidates))
			for _, candidate := range candidates {
				if !attempted[securityKey(candidate.target, op, candidate.wire)] && r.available(candidate.target, op, candidate.wire) {
					remaining = append(remaining, candidate)
				}
			}
			selected, ok = selectCandidate(remaining, profile.routing)
			if !ok {
				gatewayError(w, 503, "continuation_unavailable", "no currently eligible continuation target")
				return
			}
		}
		if !r.permitted(key, selected.target) || !r.available(selected.target, op, selected.wire) {
			gatewayError(w, 503, "continuation_unavailable", "continuation is unavailable")
			return
		}
		if next.repair != nil {
			nextBody := next.repair.Bytes
			modified := replayRequest.Clone(replayRequest.Context())
			clearEntityHeaders(modified.Header)
			repaired := inspectModel(modified, op, nextBody)
			if !repaired.usable() || repaired.value != model {
				gatewayError(w, 503, "continuation_unavailable", "repair changed the fixed routing facts")
				return
			}
			if op.native == database.NativeResponses && op.endpoint.Operation == database.OperationGenerate {
				before := inspectResponsesRequest(replayRequest, replayBody)
				after := inspectResponsesRequest(modified, nextBody)
				if before.invalid() || after.invalid() || before.reference != after.reference || before.background != after.background {
					gatewayError(w, 503, "continuation_unavailable", "repair changed a Responses continuation")
					return
				}
			}
			body, replayBody, replayRequest = nextBody, nextBody, modified
		}
	}
}

func (r *Runtime) modelCandidates(key database.ExecutionKey, profile *plan, op operation, model string, usable bool) []candidateModel {
	matches, registered := profile.models[model]
	if !registered && !profile.passthrough {
		return nil
	}
	var candidates []candidateModel
	for _, candidate := range profile.targets {
		if _, ok := candidate.upstream.Connections[op.native].Endpoints[op.endpoint]; !ok {
			continue
		}
		if _, ok := candidate.credential.Authentication[op.native]; !ok || !r.permitted(key, candidate) {
			continue
		}
		access := candidate.credential.ModelAccess[op.native]
		if !registered {
			if access.AllowsNative(model, usable) {
				candidates = append(candidates, candidateModel{candidate, model})
			}
			continue
		}
		for _, wire := range access.Models {
			for _, match := range matches {
				if match(wire) {
					candidates = append(candidates, candidateModel{candidate, wire})
					break
				}
			}
		}
	}
	return candidates
}

func (r *Runtime) canReplaceResponseReference(ctx context.Context, callerID int64, reference string) bool {
	if reference == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	bindings, err := r.responseBindings(ctx, callerID, reference)
	return err == nil && len(bindings) == 0
}

func (r *Runtime) prepareSend(w http.ResponseWriter, req *http.Request, key database.ExecutionKey, profile *plan, body []byte,
	inspection *requestInspection, query url.Values, op operation, originalModel modelFact, model string, selected candidateModel, strict bool, affinity affinityGuard, record *observation.Request, entryMemory *policyMemory, accept func(*continuation) bool, previous *failureFacts, attempted map[cooldownKey]bool, candidates, responseCandidates []candidateModel, fixedReference string,
) (bool, *continuation) {
	var err error
	originalRequest, originalBody := req, body
	copyQuery := make(url.Values, len(query))
	for name, values := range query {
		copyQuery[name] = slices.Clone(values)
	}
	query = copyQuery
	selectedModel := selected.wire
	wireModel := selected.wire
	if selected.wire != model {
		var modified bool
		body, modified, err = mapRequestModel(req, op, body, selected.wire)
		if err != nil {
			gatewayError(w, http.StatusBadRequest, "model_mapping_failed", "mapped model cannot be represented in request")
			return true, nil
		}
		if modified {
			req = req.Clone(req.Context())
			clearEntityHeaders(req.Header)
		}
	}
	if op.native == database.NativeGemini {
		op.pathModel = wireModel
	}
	var memory *policyMemory
	if entryMemory != nil {
		memory = &policyMemory{store: r.memory, scope: entryMemory.scope, attachments: append(slices.Clone(entryMemory.attachments), selected.policyMemory...)}
		memory.slots = make([]memorySlot, len(memory.attachments))
		copy(memory.slots, entryMemory.slots)
		modelState := "unavailable"
		if selected.wire != "" {
			modelState = "known"
		}
		memory.scope.Target = &recovery.Target{UpstreamID: selected.upstream.ID, CredentialID: selected.credential.ID,
			Native: string(op.native), Version: op.endpoint.Version, Model: selected.wire, ModelState: modelState,
			Context: responseBinding(req, selected.target).Source}
	}
	for index, program := range selected.policies {
		var requested *string
		memoryIndex := index
		if profile.entryPolicy != nil {
			memoryIndex++
		}
		req, body, requested, err = preparePolicy(req, op, body, inspection, query, program, originalModel, wireModel, "target", memory, memoryIndex, previous)
		if err != nil {
			diagnosticPolicy{text: profile.routing.SavePolicyErrorText, secret: []string{selected.credential.Material}, attachments: selected.policyMemory}.add(record, 0, policy.PrepareRequest, err, index)
			gatewayError(w, http.StatusBadRequest, "policy_failure", "target policy failed to produce an eligible request")
			return true, nil
		}
		if requested != nil {
			wireModel = *requested
			if op.native == database.NativeGemini {
				op.pathModel = wireModel
			}
		}
	}
	if wireModel != selected.wire {
		_, mapped := profile.models[model]
		access := selected.credential.ModelAccess[op.native]
		eligible := !mapped && profile.passthrough && (wireModel != "" || profile.routing.AllowModelIndependent) &&
			access.AllowsNative(wireModel, wireModel != "")
		if mapped || previous != nil {
			eligible = slices.ContainsFunc(candidates, func(candidate candidateModel) bool {
				return candidate.credential.ID == selected.credential.ID && candidate.wire == wireModel
			})
		}
		if !eligible && !mapped && previous != nil && previous.action == policy.RetrySame {
			eligible = access.AllowsNative(wireModel, wireModel != "") && attempted[securityKey(selected.target, op, wireModel)]
		}
		if !eligible {
			gatewayError(w, http.StatusBadRequest, "policy_failure", "target policy changed the model outside the eligible range")
			return true, nil
		}
	}
	if previous != nil && previous.action == policy.Reselect && attempted[securityKey(selected.target, op, wireModel)] {
		gatewayError(w, http.StatusServiceUnavailable, "continuation_unavailable", "target policy restored an already attempted send")
		return true, nil
	}
	selected.wire = wireModel
	if op.native == database.NativeResponses && op.endpoint.Operation == database.OperationGenerate && (len(selected.policies) > 0 || previous != nil) {
		after := inspectResponsesRequest(req, body)
		strict = profile.routing.TrackResponses && !after.background
		if (strict && after.invalid()) || (after.reference != fixedReference && !r.canReplaceResponseReference(req.Context(), key.ID, fixedReference)) {
			gatewayError(w, 400, "policy_failure", "policy changed a Responses continuation")
			return true, nil
		}
		if after.reference != "" && (after.reference != fixedReference || !sameResponseContext(req, originalRequest)) {
			var before *http.Request
			if original := inspectResponsesRequest(originalRequest, originalBody); original.reference == after.reference {
				before = originalRequest
			}
			candidates := []candidateModel{selected}
			if _, err := r.restrictResponseCandidates(req.Context(), key, after.reference, strict, req, candidates, before, candidates); err != nil {
				gatewayError(w, 400, "policy_failure", "policy changed a Responses continuation")
				return true, nil
			}
		}
	}
	query.Del("key")
	outbound, err := createOutbound(req, body, op, query, selected.target, selected.wire)
	if err != nil {
		gatewayError(w, http.StatusBadGateway, "invalid_target", "outbound request cannot be formed")
		return true, nil
	}
	if inspection != nil && body == nil {
		// HTTP/1 clients and providers can each make progress before the upload ends.
		_ = http.NewResponseController(w).EnableFullDuplex()
		outbound.Body = inspection.body
		outbound.ContentLength = req.ContentLength
	}
	if memory != nil {
		final := memory.scope
		finalTarget := *final.Target
		finalTarget.Model = wireModel
		if wireModel != "" {
			finalTarget.ModelState = "known"
		} else {
			finalTarget.ModelState = "unavailable"
		}
		finalTarget.Context = responseBinding(req, selected.target).Source
		final.Target = &finalTarget
		if !memory.verifyFinal(final) {
			gatewayError(w, 400, "policy_failure", "request no longer belongs to the selected recovery memory scope")
			return true, nil
		}
		memory.finalBody, _ = policyBody(req.Header, body)
	}
	var attachments []policyAttachment
	if profile.entryPolicy != nil {
		attachments = append(attachments, profile.entryMemory)
	}
	attachments = append(attachments, selected.policyMemory...)
	if originalBody == nil && inspection != nil {
		originalBody = inspection.data
	}
	replay, _ := policyBody(originalRequest.Header, originalBody)
	policies := responsePolicy{programs: responsePolicyPrograms(profile, selected.target), op: op, model: selected.wire,
		selectedModel: selectedModel, originalModel: originalModel, replay: replay, memory: memory, record: record,
		responseCandidates: responseCandidates,
		previous:           previous,
		diagnostics:        diagnosticPolicy{text: profile.routing.SavePolicyErrorText, secret: []string{selected.credential.Material}, attachments: attachments}}
	next := r.send(w, req, key, selected.target, outbound, strict, func() {
		if attempted != nil {
			attempted[securityKey(selected.target, op, selectedModel)] = true
			attempted[securityKey(selected.target, op, wireModel)] = true
		}
		r.rememberAffinity(affinity, selected)
	}, policies, record, profile.routing, accept)
	if next != nil && record != nil && len(record.Attempts) > 0 {
		attempt := record.Attempts[len(record.Attempts)-1]
		next.prior = &failureFacts{action: next.plan.Action, facts: map[string]any{"status": attempt.Status, "state": attempt.State, "sending": attempt.Sending,
			"upstream_id": attempt.UpstreamID, "credential_id": attempt.CredentialID, "wire_model": attempt.WireModel}}
		if attempt.TransportError != "" {
			next.prior.facts["transport_error"] = attempt.TransportError
		}
		if len(body) <= 2<<20 {
			next.prior.body, _ = policyBody(req.Header, body)
			if len(next.prior.body) > 2<<20 {
				next.prior.body = nil
			}
		}
	}
	return next == nil, next
}

func (r *Runtime) send(w http.ResponseWriter, request *http.Request, key database.ExecutionKey, selected target, outbound *http.Request, strict bool, onStart func(), policies responsePolicy, record *observation.Request, routing database.Routing, accept func(*continuation) bool) *continuation {
	ctx, release, err := r.begin(request.Context(), key, selected, policies.op, policies.model)
	if err != nil {
		gatewayError(w, http.StatusServiceUnavailable, "target_unavailable", "target is unavailable for this request")
		return nil
	}
	defer release()
	attempt := observation.Attempt{UpstreamID: selected.upstream.ID, CredentialID: selected.credential.ID,
		Native: string(policies.op.native), Version: policies.op.endpoint.Version, Operation: string(policies.op.endpoint.Operation), WireModel: policies.model, State: "started"}
	attempt.StartedAt = time.Now().UTC()
	attempt.Sending = "unknown"
	var written, connected, writeFailed atomic.Bool
	var deliveryComplete bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				written.Store(true)
			} else {
				writeFailed.Store(true)
			}
		},
	})
	ctx, cancelTransport := context.WithCancel(ctx)
	defer cancelTransport()
	if record != nil {
		record.Stage = "attempt"
		defer func() {
			attempt.FinishedAt = time.Now().UTC()
			if written.Load() {
				attempt.Sending = "sent"
			}
			policies.memory.adopt(record.ID+":"+strconv.Itoa(len(record.Attempts)+1), written.Load(), deliveryComplete)
			record.Attempts = append(record.Attempts, attempt)
		}()
	}
	if onStart != nil {
		onStart()
	}
	response, err := r.transport.RoundTrip(outbound.WithContext(ctx))
	policies.attemptFacts = map[string]any{"upstream_id": selected.upstream.ID, "credential_id": selected.credential.ID}
	if err != nil {
		failure := classifyTransportFailure(err, connected.Load(), writeFailed.Load())
		if failure.notSent {
			attempt.Sending = "not_sent"
		} else if written.Load() {
			attempt.Sending = "sent"
		}
		if ctx.Err() == nil {
			r.noteUpstreamOutcome(selected, policies.op, policies.model, 0)
		}
		attempt.State = "transport_failure"
		attempt.TransportError = failure.category
		policies.attemptFacts["attempt_state"] = attempt.State
		policies.attemptFacts["sending"] = attempt.Sending
		policies.attemptFacts["transport_error"] = failure.category
		if ctx.Err() == nil {
			decision, err := policies.run(ctx, policy.AttemptResult, &http.Response{}, nil)
			if err != nil {
				gatewayError(w, 502, "policy_failure", "transport failure policy could not be evaluated")
				return nil
			}
			if next := acceptedContinuation(routing, decision, failure); next != nil && accept(next) {
				return next
			}
		}
		if request.Context().Err() == nil {
			if ctx.Err() != nil {
				gatewayError(w, http.StatusServiceUnavailable, "upstream_aborted", "upstream invocation was aborted")
			} else {
				gatewayError(w, http.StatusBadGateway, "upstream_failure", "upstream transport failed")
			}
		}
		return nil
	}
	if record == nil {
		defer func() { _ = response.Body.Close() }()
	}
	attempt.Status = response.StatusCode
	attempt.Sending = "sent"
	policies.attemptFacts["attempt_state"] = "response_received"
	policies.attemptFacts["sending"] = attempt.Sending
	r.noteUpstreamOutcome(selected, policies.op, policies.model, response.StatusCode)
	if record != nil {
		observed := &capturedBody{ReadCloser: response.Body,
			capture: observation.NewCapture(attempt.Native, attempt.Operation, response.Header.Get("Content-Type"), response.Header.Get("Content-Encoding"))}
		response.Body = observed
		delivery := &responseDelivery{ResponseWriter: w}
		w = delivery
		defer func() {
			interrupted := ctx.Err() != nil
			cancelTransport()
			// A timed precommit read can still own the capture until body close
			// waits for its exit. Take the final report after that handoff.
			_ = response.Body.Close()
			attempt.Report = observed.capture.Finish(observed.complete)
			attempt.ReportedModel, attempt.Usage = attempt.Report.Model, attempt.Report.Usage
			attempt.State = "incomplete"
			if observed.complete {
				attempt.State = "ended"
			}
			if delivery.started {
				state := "partial"
				if delivery.complete && !delivery.failed && !interrupted {
					state = "committed"
					deliveryComplete = true
				}
				ordinal := len(record.Attempts) + 1
				if delivery.failed && !delivery.progress {
					ordinal, state = 0, "unknown"
				}
				record.Delivery = &observation.Delivery{Attempt: ordinal, State: state}
				record.Stage = "delivery"
			}
		}()
	}
	if response.StatusCode == http.StatusSwitchingProtocols {
		gatewayError(w, http.StatusBadGateway, "upstream_upgrade", "upstream requested unsupported transport upgrade")
		return nil
	}
	stream := strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream")
	headersResult, err := policies.run(ctx, policy.ResponseHeaders, response, nil)
	if err != nil {
		gatewayError(w, http.StatusBadGateway, "policy_failure", "response header policy failed")
		return nil
	}
	decision := headersResult
	if stream && headersResult.Buffer != nil {
		pending, err := policies.prepareStream(ctx, cancelTransport, response, &decision, routing, strict, streamDecisionTimeout)
		if err != nil {
			gatewayError(w, http.StatusBadGateway, "policy_failure", "response stream policy buffer failed")
			return nil
		}
		if pending != nil && accept(pending) {
			return pending
		}
	}
	var decisionBody []byte
	if !stream && headersResult.Buffer != nil {
		decoded, available, err := readResponseWindow(response, headersResult.Buffer, streamDecisionTimeout)
		if err != nil {
			gatewayError(w, http.StatusBadGateway, "policy_failure", "response policy buffer was unavailable")
			return nil
		}
		if !available {
			decision.Continue = &policy.ContinuePlan{Action: policy.Stop}
		} else {
			result, err := policies.run(ctx, policy.ResponseBody, response, decoded, decision.Continue)
			if err == nil {
				err = mergeDecision(&decision, result)
			}
			if err != nil {
				gatewayError(w, http.StatusBadGateway, "policy_failure", "response body policy failed")
				return nil
			}
			decisionBody = decoded
			if result.Body != nil {
				if strict {
					original, originalErr := responseJSONID(decoded)
					replacement, replacementErr := responseJSONID(result.Body.Bytes)
					if originalErr != nil || replacementErr != nil || (replacement != "" && original != replacement) {
						gatewayError(w, http.StatusBadGateway, "policy_failure", "policy changed a strict Responses identifier")
						return nil
					}
				}
				replaceResponseBody(response, result.Body.Bytes)
			}
		}
	}
	if !stream || headersResult.Buffer == nil {
		if err := policies.attemptResult(ctx, response, decisionBody, &decision); err != nil {
			gatewayError(w, 502, "policy_failure", "attempt result policy failed")
			return nil
		}
	}
	if ctx.Err() == nil {
		if next := acceptedContinuation(routing, decision, attemptFailure{status: response.StatusCode}); next != nil && accept(next) {
			return next
		}
	}
	if strict && response.StatusCode >= 200 && response.StatusCode < 300 {
		r.strictResponse(w, request.WithContext(ctx), response, key, selected, stream, policies)
		return nil
	}
	commitUpstream(w, response)
	if stream {
		if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return nil
		}
		if policies.has(policy.ResponseFrame) {
			policies.transformFrames(ctx, w, response)
			return nil
		}
		if _, err := io.Copy(flushWriter{w}, response.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
		finishDelivery(w)
		return nil
	}
	if _, err := io.Copy(w, response.Body); err != nil {
		panic(http.ErrAbortHandler)
	}
	finishDelivery(w)
	return nil
}

type prefixedBody struct {
	io.Reader
	closer io.Closer
}

func (body *prefixedBody) Close() error { return body.closer.Close() }

func createOutbound(in *http.Request, body []byte, op operation, query url.Values, selected target, model string) (*http.Request, error) {
	connection := selected.upstream.Connections[op.native]
	address, err := url.Parse(connection.BaseURL)
	if err != nil {
		return nil, err
	}
	path := connection.Endpoints[op.endpoint]
	if op.native == database.NativeGemini {
		parts := strings.Split(model, "/")
		for i, part := range parts {
			parts[i] = strings.ReplaceAll(url.PathEscape(part), ":", "%3A")
		}
		path = strings.Replace(path, "{model}", strings.Join(parts, "/"), 1)
	}
	address.RawPath = strings.TrimSuffix(address.EscapedPath(), "/") + "/" + strings.TrimPrefix(path, "/")
	address.Path, err = url.PathUnescape(address.RawPath)
	if err != nil {
		return nil, err
	}
	address.RawQuery = query.Encode()
	out, err := http.NewRequestWithContext(in.Context(), http.MethodPost, address.String(), nil)
	if err != nil {
		return nil, err
	}
	// Always stream a non-replayable body, including empty input. This keeps
	// transport implementations from treating an empty POST as a replayable call.
	out.Body = io.NopCloser(bytes.NewReader(body))
	if len(body) > 0 {
		out.ContentLength = int64(len(body))
	}
	copyHeaders(out.Header, in.Header)
	for _, name := range []string{"Authorization", "Proxy-Authorization", "X-Api-Key", "X-Goog-Api-Key", "Cookie", "Idempotency-Key", "X-Idempotency-Key"} {
		out.Header.Del(name)
	}
	// Preserve supplied idempotency semantics at the upstream. They do not make
	// the non-replayable request body available to the Go transport a second time.
	for _, name := range []string{"Idempotency-Key", "X-Idempotency-Key"} {
		for _, value := range in.Header.Values(name) {
			out.Header.Add(name, value)
		}
	}
	auth := selected.credential.Authentication[op.native]
	if auth.Mode == database.UpstreamAuthBearer {
		out.Header.Set("Authorization", "Bearer "+selected.credential.Material)
	} else {
		out.Header.Set(auth.HeaderName, auth.Prefix+selected.credential.Material)
	}
	return out, nil
}

func copyHeaders(dst, src http.Header) {
	for name, values := range src {
		for _, value := range values {
			dst.Add(name, value)
		}
	}
	for _, field := range src.Values("Connection") {
		for token := range strings.SplitSeq(field, ",") {
			dst.Del(strings.TrimSpace(token))
		}
	}
	for _, field := range []string{"Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Expect"} {
		dst.Del(field)
	}
}

type flushWriter struct{ http.ResponseWriter }

func (w flushWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		return n, err
	}
	err = http.NewResponseController(w.ResponseWriter).Flush()
	if errors.Is(err, http.ErrNotSupported) {
		err = nil
	}
	return n, err
}

func gatewayError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
