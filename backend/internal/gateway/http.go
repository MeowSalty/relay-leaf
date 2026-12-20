package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"relay-leaf/backend/internal/recovery"
	"relay-leaf/backend/internal/sessionkey"
)

const (
	// maxCumulativeRetryWait caps total pure sleep backoff across all retries of a single request.
	// It excludes upstream dial, send, and response durations.
	maxCumulativeRetryWait = 60 * time.Second
)

var waitRetryDelay = func(ctx context.Context, ready time.Time) bool {
	timer := time.NewTimer(time.Until(ready))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (r *Runtime) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	started := time.Now()
	reqID := logging.RequestIDFromContext(req.Context())
	if reqID == "" {
		reqID = rand.Text()
	}
	reqLogger := r.gatewayLogger().With("request_id", reqID)
	ctx := logging.WithLogger(logging.WithRequestID(req.Context(), reqID), reqLogger)
	req = req.WithContext(ctx)
	tracker := &responseTracker{ResponseWriter: w}
	w = tracker
	if ep, ok := identifyModelsEndpoint(req); ok {
		r.serveModelsEndpoint(tracker, req, ep, started, reqLogger)
		return
	}
	record := observation.Request{ID: reqID, StartedAt: started.UTC(), Stage: "operation",
		Delivery: &observation.Delivery{State: "none"}}
	activeReq := r.inFlight.register(reqID, started)
	clientContext := req.Context()
	defer func() {
		r.inFlight.unregister(reqID)
		record.FinishedAt = time.Now().UTC()
		if clientContext.Err() != nil {
			record.Stage = "canceled"
		}
		if tracker.errorCode != "" {
			record.ErrorCode = tracker.errorCode
			record.ErrorStatus = tracker.errorStatus
		}
		deliveryState := "none"
		if record.Delivery != nil && record.Delivery.State != "" {
			deliveryState = record.Delivery.State
		}
		level := slog.LevelInfo
		if tracker.status == http.StatusUnauthorized || tracker.status >= http.StatusInternalServerError ||
			(clientContext.Err() == nil && (deliveryState == "partial" || deliveryState == "unknown")) {
			level = slog.LevelWarn
		}
		attrs := make([]slog.Attr, 0, 14)
		attrs = append(attrs, slog.String("operation", record.Operation))
		if record.CallerID > 0 {
			attrs = append(attrs, slog.Int64("caller_id", record.CallerID))
		}
		if record.RequestProfileID > 0 {
			attrs = append(attrs, slog.Int64("profile_id", record.RequestProfileID))
		}
		attrs = append(attrs,
			slog.String("profile_revision", record.ProfileRevision),
			slog.String("model", record.Model),
			slog.String("model_state", record.ModelState),
			slog.String("stage", record.Stage),
			slog.String("auth", record.Authentication),
			slog.Int("attempts", len(record.Attempts)),
			slog.String("delivery_state", deliveryState),
		)
		if tracker.status > 0 {
			attrs = append(attrs, slog.Int("status", tracker.status))
		}
		if tracker.errorCode != "" {
			attrs = append(attrs, slog.String("error_code", tracker.errorCode))
		}
		attrs = append(attrs, slog.Int64("duration_ms", time.Since(started).Milliseconds()))
		reqLogger.LogAttrs(clientContext, level, "gateway.request.completed", attrs...)

		select {
		case r.observations <- record:
		default:
			r.observationGaps.add(record, "queue_full")
			if emit, suppressed := r.throttler.Allow("observation_queue_full", time.Now()); emit {
				r.observationLogger().Warn("observation.queue_dropped",
					"request_id", record.ID,
					"suppressed_count", suppressed,
				)
			}
		}
	}()
	op, supported := identifyOperation(req)
	if !supported {
		gatewayError(w, http.StatusNotFound, "operation_not_supported", "native operation is not supported")
		return
	}
	record.Operation = string(op.native) + "/" + op.endpoint.Version + "/" + string(op.endpoint.Operation)
	activeReq.setOperation(record.Operation)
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
	activeReq.setStage("authentication")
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
	activeReq.setCaller(key.ID, "configuration")
	if err != nil {
		gatewayError(w, http.StatusServiceUnavailable, "configuration_unavailable", err.Error())
		return
	}
	record.RequestProfileID = profile.id
	record.ProfileRevision = profile.revision
	record.Stage = "input"
	activeReq.setProfile(profile.id, "input")
	var body []byte
	var inspection *requestInspection
	pathModelOnly := op.native == database.NativeGemini && !geminiNeedsBodyModelCheck(op)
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
	if body != nil {
		record.ReasoningEffort = inspectReasoningEffort(req, op, body)
		activeReq.setReasoningEffort(record.ReasoningEffort)
	}
	record.Stage = "routing"
	activeReq.setModel(model, "routing")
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
	isResponse := op.native == database.NativeOpenAI && op.endpoint.Operation == database.OperationResponses
	if isResponse {
		originalResponse = inspectResponsesRequest(req, body)
	}
	if profile.routing.SessionHeader != "" || len(profile.routing.SessionSources) > 0 || profile.needsMemorySession() || len(profile.targets) > 0 {
		entryMemory = &policyMemory{logger: reqLogger, store: r.memory, scope: requestMemoryScope(originalSession, key.ID, op)}
		if len(profile.entryPolicies) > 0 {
			entryMemory.attachments = slices.Clone(profile.entryMemory)
			entryMemory.slots = make([]memorySlot, len(profile.entryMemory))
		}
	}
	entryBudget := newPolicyUnitBudget()
	for index, program := range profile.entryPolicies {
		var requested *string
		req, body, requested, err = preparePolicy(req, op, body, inspection, query, program, originalModel, model, "entry", entryMemory, index, nil, nil, nil, entryBudget)
		if err != nil {
			diag := diagnosticPolicy{text: profile.routing.SavePolicyErrorText, secret: []string{material}, attachments: profile.entryMemory, active: activeReq}
			if errors.Is(err, policy.ErrUnitBudget) {
				logPolicyFailure(reqLogger, nil, -1, policy.PrepareRequest, err, 0)
				diag.addScoped(&record, 0, policy.PrepareRequest, err, "request_profile")
			} else {
				logPolicyFailure(reqLogger, profile.entryMemory, index, policy.PrepareRequest, err, 0)
				diag.add(&record, 0, policy.PrepareRequest, err, index)
			}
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
	var session sessionkey.Fact
	if profile.routing.SoftAffinity {
		session = resolveSession(req, query, loadSessionBody, profile.routing)
	}
	selected, currentPermit, affinity, admErr := r.acquireFirstAdmission(req.Context(), key, profile, op, originalModel, session, candidates, activeReq, reqLogger)
	if admErr != nil {
		gatewayError(w, admErr.status, admErr.code, admErr.message)
		return
	}
	if currentPermit == nil {
		return
	}
	defer func() { currentPermit.release() }()
	if affinity.unlock != nil {
		defer affinity.unlock()
	}
	replayRequest, replayBody := req, body
	if profile.routing.SSEKeepAlivePrecommit {
		if interval := sseKeepAliveInterval(profile.routing); interval > 0 && isStreamingRequest(op, req, body) {
			if inspection != nil && body == nil {
				_ = http.NewResponseController(w).EnableFullDuplex()
			}
			delay := sseKeepAlivePrecommitDelay(profile.routing)
			if delay <= 0 {
				delay = interval
			}
			precommit := startPrecommitSSE(w, op, delay, interval)
			defer precommit.Close()
			w = precommit
		}
	}
	attempted := make(map[cooldownKey]int)
	var cumulativeWait time.Duration
	var previous *failureFacts
	for ordinal := 1; ; ordinal++ {
		accept := func(next *continuation) bool {
			if (inspection != nil && body == nil && inspection.data == nil && next.repair == nil) ||
				ordinal >= profile.routing.AttemptLimit() || cumulativeWait+next.plan.Delay > maxCumulativeRetryWait {
				return false
			}
			if deadline, hasDeadline := req.Context().Deadline(); hasDeadline && time.Until(deadline) <= next.plan.Delay {
				return false
			}
			for _, candidate := range candidates {
				same := securityKey(candidate.target, op, candidate.wire) == securityKey(selected.target, op, selected.wire)
				if (next.plan.Action == policy.RetrySame && !same) || (next.plan.Action == policy.Reselect && attempted[securityKey(candidate.target, op, candidate.wire)] > 0) {
					continue
				}
				if r.permitted(key, candidate.target) && (next.plan.Delay > 0 || r.available(candidate.target, op, candidate.wire)) {
					return true
				}
			}
			return false
		}
		attemptPermit := currentPermit
		currentPermit = nil
		completed, next := r.prepareSendWithPermit(w, replayRequest, key, material, profile, body, inspection, query, op, originalModel, model, selected, strict, affinity, &record, entryMemory, accept, previous, attempted, candidates, responseCandidates, reference, attemptPermit)
		if completed || next == nil {
			return
		}
		reqLogger.Info("gateway.attempt.continuing",
			"attempt", ordinal,
			"action", string(next.plan.Action),
			"delay_ms", next.plan.Delay.Milliseconds(),
		)
		previous = next.prior
		if body == nil && inspection != nil {
			body, replayBody = inspection.data, inspection.data
		}
		if affinity.unlock != nil {
			affinity.unlock()
			affinity.unlock = nil
		}
		cumulativeWait += next.plan.Delay
		activeReq.setStage("waiting_retry")
		if !waitRetryDelay(req.Context(), next.ready) {
			return
		}
		activeReq.setStage("routing")
		if next.plan.Action == policy.Reselect {
			unattempted := make([]candidateModel, 0, len(candidates))
			for _, candidate := range candidates {
				if attempted[securityKey(candidate.target, op, candidate.wire)] == 0 {
					unattempted = append(unattempted, candidate)
				}
			}
			var acqState acquireOutcome
			selected, currentPermit, acqState = r.acquireImmediateNoAffinity(req.Context(), key, profile, op, unattempted)
			if acqState == acquireCanceled {
				return
			}
			if acqState != acquireSucceeded {
				gatewayError(w, 503, "continuation_unavailable", "no currently eligible continuation target")
				return
			}
		} else {
			var acqState acquireOutcome
			_, currentPermit, acqState = r.acquireImmediateNoAffinity(req.Context(), key, profile, op, []candidateModel{selected})
			if acqState == acquireCanceled {
				return
			}
			if acqState != acquireSucceeded {
				gatewayError(w, 503, "continuation_unavailable", "continuation is unavailable")
				return
			}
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
			if op.native == database.NativeOpenAI && op.endpoint.Operation == database.OperationResponses {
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
	if !usable {
		if !profile.routing.AllowModelIndependent || op.native == database.NativeGemini {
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
			candidates = append(candidates, candidateModel{candidate, model})
		}
		return candidates
	}
	matches, registered := profile.models[model]
	mode := profile.passthroughMode.Effective()
	if !registered && mode == database.NativePassthroughDisabled {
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
		if !registered {
			switch mode {
			case database.NativePassthroughAny:
				candidates = append(candidates, candidateModel{candidate, model})
			case database.NativePassthroughCredentialModels:
				if slices.Contains(candidate.credential.ModelAccess[op.native].Models, model) {
					candidates = append(candidates, candidateModel{candidate, model})
				}
			}
			continue
		}
		access := candidate.credential.ModelAccess[op.native]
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

func (r *Runtime) prepareSend(w http.ResponseWriter, req *http.Request, key database.ExecutionKey, clientMaterial string, profile *plan, body []byte,
	inspection *requestInspection, query url.Values, op operation, originalModel modelFact, model string, selected candidateModel, strict bool, affinity affinityGuard, record *observation.Request, entryMemory *policyMemory, accept func(*continuation) bool, previous *failureFacts, attempted map[cooldownKey]int, candidates, responseCandidates []candidateModel, fixedReference string,
) (bool, *continuation) {
	return r.prepareSendWithPermit(w, req, key, clientMaterial, profile, body, inspection, query, op, originalModel, model, selected, strict, affinity, record, entryMemory, accept, previous, attempted, candidates, responseCandidates, fixedReference, nil)
}

func (r *Runtime) prepareSendWithPermit(w http.ResponseWriter, req *http.Request, key database.ExecutionKey, clientMaterial string, profile *plan, body []byte,
	inspection *requestInspection, query url.Values, op operation, originalModel modelFact, model string, selected candidateModel, strict bool, affinity affinityGuard, record *observation.Request, entryMemory *policyMemory, accept func(*continuation) bool, previous *failureFacts, attempted map[cooldownKey]int, candidates, responseCandidates []candidateModel, fixedReference string, permit *attemptPermit,
) (bool, *continuation) {
	defer permit.release()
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
	reqLogger := r.requestLogger(req.Context(), record)
	var activeReq *activeRequest
	if record != nil {
		activeReq = r.inFlight.get(record.ID)
	}
	attemptNum := 1
	if record != nil {
		attemptNum = len(record.Attempts) + 1
	}
	var memory *policyMemory
	if entryMemory != nil {
		memory = &policyMemory{logger: reqLogger, store: r.memory, scope: entryMemory.scope, attachments: append(slices.Clone(entryMemory.attachments), selected.policyMemory...)}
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
	memoryOffset := 0
	if entryMemory != nil {
		memoryOffset = len(entryMemory.attachments)
	}
	selKey := securityKey(selected.target, op, selectedModel)
	countRemainingCandidates := func() int {
		count := 0
		for _, candidate := range candidates {
			ck := securityKey(candidate.target, op, candidate.wire)
			if ck == selKey || attempted[ck] > 0 {
				continue
			}
			if r.permitted(key, candidate.target) && r.available(candidate.target, op, candidate.wire) {
				count++
			}
		}
		return count
	}
	maxAttempts := profile.routing.AttemptLimit()
	targetBudget := newPolicyUnitBudget()
	for index, program := range selected.policies {
		var requested *string
		memoryIndex := index + memoryOffset
		var targetHealth *policy.RuntimeHealthView
		var targetFacts map[string]any
		if program.Has(policy.PrepareRequest) {
			targetHealth = r.targetHealthView(selected.target, op, wireModel)
			sameTargetAttempts := 1
			if attempted != nil {
				sameTargetAttempts = attempted[selKey] + 1
			}
			targetFacts = map[string]any{
				"attempt":              attemptNum,
				"max_attempts":         maxAttempts,
				"same_target_attempts": sameTargetAttempts,
				"remaining_candidates": countRemainingCandidates(),
			}
		}
		req, body, requested, err = preparePolicy(req, op, body, inspection, query, program, originalModel, wireModel, "target", memory, memoryIndex, previous, targetHealth, targetFacts, targetBudget)
		if err != nil {
			diag := diagnosticPolicy{
				text:        profile.routing.SavePolicyErrorText,
				secret:      targetSecrets(clientMaterial, selected.target),
				attachments: selected.policyMemory,
				active:      activeReq,
			}
			if errors.Is(err, policy.ErrUnitBudget) {
				logPolicyFailure(reqLogger, nil, -1, policy.PrepareRequest, err, attemptNum)
				diag.addScoped(record, attemptNum, policy.PrepareRequest, err, "target")
			} else {
				logPolicyFailure(reqLogger, selected.policyMemory, index, policy.PrepareRequest, err, attemptNum)
				diag.add(record, attemptNum, policy.PrepareRequest, err, index)
			}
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
		passthroughAllowed := false
		if !mapped {
			if wireModel == "" {
				passthroughAllowed = profile.routing.AllowModelIndependent && op.native != database.NativeGemini
			} else {
				switch profile.passthroughMode.Effective() {
				case database.NativePassthroughAny:
					passthroughAllowed = true
				case database.NativePassthroughCredentialModels:
					passthroughAllowed = slices.Contains(selected.credential.ModelAccess[op.native].Models, wireModel)
				}
			}
		}
		eligible := passthroughAllowed
		if mapped || previous != nil {
			eligible = slices.ContainsFunc(candidates, func(candidate candidateModel) bool {
				return candidate.credential.ID == selected.credential.ID && candidate.wire == wireModel
			})
		}
		if !eligible && passthroughAllowed && previous != nil && previous.action == policy.RetrySame {
			eligible = attempted[securityKey(selected.target, op, wireModel)] > 0
		}
		if !eligible {
			gatewayError(w, http.StatusBadRequest, "policy_failure", "target policy changed the model outside the eligible range")
			return true, nil
		}
	}
	if previous != nil && previous.action == policy.Reselect && attempted[securityKey(selected.target, op, wireModel)] > 0 {
		gatewayError(w, http.StatusServiceUnavailable, "continuation_unavailable", "target policy restored an already attempted send")
		return true, nil
	}
	selected.wire = wireModel
	if op.native == database.NativeOpenAI && op.endpoint.Operation == database.OperationResponses && (len(selected.policies) > 0 || previous != nil) {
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
	streamingReq := isStreamingRequest(op, req, body)
	if p := findPrecommit(w); p != nil {
		if !streamingReq {
			p.cancelIfIdle()
		} else {
			outbound.Header.Set("Accept-Encoding", "identity")
		}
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
		if failIndex, ok := memory.verifyFinal(final); !ok {
			logPolicyFailure(reqLogger, memory.attachments, failIndex, policy.PrepareRequest, policy.ErrOutput, attemptNum)
			diagnosticPolicy{
				text:        profile.routing.SavePolicyErrorText,
				secret:      targetSecrets(clientMaterial, selected.target),
				attachments: memory.attachments,
				active:      activeReq,
			}.add(record, attemptNum, policy.PrepareRequest, policy.ErrOutput, failIndex)
			gatewayError(w, 400, "policy_failure", "request no longer belongs to the selected recovery memory scope")
			return true, nil
		}
		memory.finalBody, _ = policyBody(req.Header, body)
	}
	var attachments []policyAttachment
	attachments = append(attachments, profile.entryMemory...)
	attachments = append(attachments, selected.policyMemory...)
	if originalBody == nil && inspection != nil {
		originalBody = inspection.data
	}
	replay, _ := policyBody(originalRequest.Header, originalBody)
	attemptReasoningEffort := ""
	if body != nil {
		if record != nil && len(profile.entryPolicies) == 0 && len(selected.policies) == 0 && previous == nil {
			attemptReasoningEffort = record.ReasoningEffort
		} else {
			attemptReasoningEffort = inspectReasoningEffort(req, op, body)
		}
	}
	wireKey := securityKey(selected.target, op, wireModel)
	policies := responsePolicy{runtime: r, selected: selected.target, logger: reqLogger, attempt: attemptNum, maxAttempts: maxAttempts,
		sameTargetAttempts: func() int {
			if attempted == nil {
				return 1
			}
			return max(attempted[selKey], 1)
		},
		remainingCandidates: countRemainingCandidates,
		upstreamID:          selected.upstream.ID, credentialID: selected.credential.ID,
		streamingRequest: streamingReq,
		programs:         responsePolicyPrograms(profile, selected.target), op: op, model: selected.wire, reasoningEffort: attemptReasoningEffort,
		selectedModel: selectedModel, originalModel: originalModel, replay: replay, memory: memory, record: record,
		responseCandidates: responseCandidates,
		previous:           previous,
		diagnostics:        diagnosticPolicy{text: profile.routing.SavePolicyErrorText, secret: targetSecrets(clientMaterial, selected.target), attachments: attachments, active: activeReq}}
	contCtx := continuationContext{
		currentAttempts: func() int {
			if attempted == nil {
				return 1
			}
			return attempted[selKey]
		},
		hasReselectCandidate: func() bool {
			return countRemainingCandidates() > 0
		},
		currentBlock: func() (time.Duration, bool) {
			return r.targetBlockRemaining(selected.target, op, selectedModel, time.Now())
		},
	}
	next := r.sendWithPermit(w, req, key, selected.target, outbound, strict, func() {
		if attempted != nil {
			attempted[selKey]++
			if wireKey != selKey {
				attempted[wireKey]++
			}
		}
		r.rememberAffinity(affinity, selected)
	}, policies, record, profile.routing, accept, contCtx, permit)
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

func (r *Runtime) send(w http.ResponseWriter, request *http.Request, key database.ExecutionKey, selected target, outbound *http.Request, strict bool, onStart func(), policies responsePolicy, record *observation.Request, routing database.Routing, accept func(*continuation) bool, contCtx continuationContext) *continuation {
	return r.sendWithPermit(w, request, key, selected, outbound, strict, onStart, policies, record, routing, accept, contCtx, nil)
}

func (r *Runtime) sendWithPermit(w http.ResponseWriter, request *http.Request, key database.ExecutionKey, selected target, outbound *http.Request, strict bool, onStart func(), policies responsePolicy, record *observation.Request, routing database.Routing, accept func(*continuation) bool, contCtx continuationContext, permit *attemptPermit) *continuation {
	attemptNum := policies.attempt
	if attemptNum <= 0 {
		attemptNum = 1
		if record != nil {
			attemptNum = len(record.Attempts) + 1
		}
		policies.attempt = attemptNum
	}
	if policies.maxAttempts <= 0 {
		policies.maxAttempts = routing.AttemptLimit()
	}
	reqLogger := policies.logger
	if reqLogger == nil {
		reqLogger = r.requestLogger(request.Context(), record)
		policies.logger = reqLogger
	}
	policies.upstreamID = selected.upstream.ID
	policies.credentialID = selected.credential.ID
	parentCtx, release, err := r.confirmPermit(request.Context(), permit, key, selected, policies.op, policies.model)
	if err != nil {
		if errors.Is(err, ErrRestricted) {
			reqLogger.Warn("gateway.attempt.rejected",
				"attempt", attemptNum,
				"upstream_id", selected.upstream.ID,
				"credential_id", selected.credential.ID,
				"wire_model", policies.model,
				"reason", "target_restricted_or_busy",
			)
		} else if reqLogger.Enabled(request.Context(), slog.LevelDebug) {
			reqLogger.Debug("gateway.attempt.rejected",
				"attempt", attemptNum,
				"upstream_id", selected.upstream.ID,
				"credential_id", selected.credential.ID,
				"wire_model", policies.model,
				"reason", "context_canceled",
			)
		}
		gatewayError(w, http.StatusServiceUnavailable, "target_unavailable", "target is unavailable for this request")
		return nil
	}
	defer release()
	attempt := observation.Attempt{UpstreamID: selected.upstream.ID, CredentialID: selected.credential.ID,
		Native: string(policies.op.native), Version: policies.op.endpoint.Version, Operation: string(policies.op.endpoint.Operation),
		WireModel: policies.model, ReasoningEffort: policies.reasoningEffort, State: "started"}
	attemptStart := time.Now()
	attempt.StartedAt = attemptStart.UTC()
	attempt.Sending = "unknown"
	var written, connected, writeFailed atomic.Bool
	var deliveryComplete bool
	var transportCooldownNoted bool
	parentCtx = httptrace.WithClientTrace(parentCtx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				written.Store(true)
			} else {
				writeFailed.Store(true)
			}
		},
	})
	transportCtx, cancelTransport := context.WithCancel(parentCtx)
	defer cancelTransport()
	var firstByteTimer, nonStreamTimer *attemptTimer
	if policies.streamingRequest {
		firstByteTimer = newAttemptTimer(streamFirstByteTimeout(routing), cancelTransport)
		defer firstByteTimer.Disarm()
	} else {
		nonStreamTimer = newAttemptTimer(nonStreamTimeout(routing), cancelTransport)
		defer nonStreamTimer.Disarm()
	}
	policies.nonStreamTimer = nonStreamTimer
	if record != nil {
		record.Stage = "attempt"
	}
	var activeReq *activeRequest
	if record != nil {
		activeReq = r.inFlight.get(record.ID)
	}
	activeReq.beginAttempt(attemptNum, attemptStart, selected.upstream.ID, selected.credential.ID, attempt.Native, attempt.Version, attempt.Operation, attempt.WireModel)
	activeReq.setAttemptReasoningEffort(attempt.ReasoningEffort)
	defer func() {
		attempt.FinishedAt = time.Now().UTC()
		if request.Context().Err() != nil {
			attempt.Canceled = true
		}
		if written.Load() {
			attempt.Sending = "sent"
		}
		activeReq.finishAttempt(attempt)
		if record != nil {
			policies.memory.adopt(record.ID+":"+strconv.Itoa(len(record.Attempts)+1), written.Load(), deliveryComplete)
			record.Attempts = append(record.Attempts, attempt)
		}
		r.health.record(attempt)
		r.dynamicHealth.record(attempt)
	}()
	if onStart != nil {
		onStart()
	}
	handlePrecommitTransportFailure := func(err error, timedOut bool, timeoutReason string, afterHeaders bool) *continuation {
		if !afterHeaders {
			attempt.ResponseMode = "none"
		}
		var failure attemptFailure
		if afterHeaders {
			if timedOut {
				failure = attemptFailure{category: "timeout", detail: timeoutReason, notSent: false}
			} else {
				failure = classifyTransportFailure(err, true, false, selected.proxy != nil)
			}
			attempt.Sending = "sent"
		} else {
			failure = classifyTransportFailure(err, connected.Load(), writeFailed.Load(), selected.proxy != nil)
			if timedOut {
				failure.category = "timeout"
				failure.detail = timeoutReason
				if !connected.Load() && !written.Load() && !writeFailed.Load() {
					failure.notSent = true
				}
			}
			if failure.notSent {
				written.Store(false)
				attempt.Sending = "not_sent"
			} else if written.Load() {
				attempt.Sending = "sent"
			}
		}
		reqLogger.Warn("gateway.attempt.transport_failed",
			"attempt", attemptNum,
			"upstream_id", selected.upstream.ID,
			"credential_id", selected.credential.ID,
			"wire_model", policies.model,
			"failure_class", failure.category,
			"failure_detail", failure.detail,
			"sent", written.Load() || afterHeaders,
			"sending", attempt.Sending,
			"duration_ms", time.Since(attemptStart).Milliseconds(),
			"err", sanitizeTargetError(err, targetSecrets("", selected)...),
		)
		if parentCtx.Err() == nil {
			transportCooldownNoted = true
			r.noteUpstreamOutcome(selected, policies.op, policies.model, 0)
		}
		attempt.State = "transport_failure"
		attempt.TransportError = failure.category
		attempt.TransportErrorDetail = failure.detail
		policies.attemptFacts["attempt_state"] = attempt.State
		policies.attemptFacts["sending"] = attempt.Sending
		policies.attemptFacts["transport_error"] = failure.category
		if parentCtx.Err() == nil {
			decision, err := policies.run(parentCtx, policy.AttemptResult, &http.Response{}, nil)
			if err != nil {
				gatewayError(w, 502, "policy_failure", "transport failure policy could not be evaluated")
				return nil
			}
			if next := acceptedContinuation(routing, decision, failure, contCtx); next != nil && accept(next) {
				return next
			}
		}
		if request.Context().Err() == nil {
			if parentCtx.Err() != nil {
				gatewayError(w, http.StatusServiceUnavailable, "upstream_aborted", "upstream invocation was aborted")
			} else if timedOut {
				gatewayError(w, http.StatusGatewayTimeout, "upstream_timeout", "upstream request timed out")
			} else {
				gatewayError(w, http.StatusBadGateway, "upstream_failure", "upstream transport failed")
			}
		}
		return nil
	}
	roundTripTimer := nonStreamTimer
	if policies.streamingRequest {
		roundTripTimer = firstByteTimer
	}
	var response *http.Response
	if selected.managed != nil {
		selected.managed.acquire()
		defer selected.managed.release()
		response, err = selected.managed.roundTrip(outbound.WithContext(transportCtx))
	} else if selected.proxy != nil {
		transport, buildErr := r.newProxyTransport(*selected.proxy)
		if buildErr != nil {
			err = buildErr
		} else {
			defer transport.CloseIdleConnections()
			transient := &managedTransport{sig: proxySignature(selected.proxy), transport: transport}
			response, err = transient.roundTrip(outbound.WithContext(transportCtx))
		}
	} else {
		response, err = r.transport.RoundTrip(outbound.WithContext(transportCtx))
	}
	policies.attemptFacts = map[string]any{"upstream_id": selected.upstream.ID, "credential_id": selected.credential.ID}
	if err != nil {
		timedOut := parentCtx.Err() == nil && roundTripTimer.Fired()
		timeoutReason := ""
		if timedOut {
			if policies.streamingRequest {
				timeoutReason = "first_byte_timeout"
			} else {
				timeoutReason = "attempt_timeout"
			}
		}
		return handlePrecommitTransportFailure(err, timedOut, timeoutReason, false)
	}
	attempt.Status = response.StatusCode
	attempt.Sending = "sent"
	ttfb := max(int64(0), time.Since(attemptStart).Milliseconds())
	attempt.TTFBMs = &ttfb
	if kind, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type")); strings.EqualFold(kind, "text/event-stream") {
		attempt.ResponseMode = "sse"
	} else {
		attempt.ResponseMode = "non_stream"
	}
	activeReq.setResponseHeaders(response.StatusCode, attempt.ResponseMode, ttfb)
	stream := attempt.ResponseMode == "sse"
	if firstByteTimer != nil {
		if stream && response.StatusCode >= 200 && response.StatusCode < 300 {
			peeked, eof, peekErr := peekFirstChunk(response.Body)
			if peekErr != nil {
				_ = response.Body.Close()
				timedOut := parentCtx.Err() == nil && firstByteTimer.Fired()
				timeoutReason := ""
				if timedOut {
					timeoutReason = "first_byte_timeout"
				}
				return handlePrecommitTransportFailure(peekErr, timedOut, timeoutReason, true)
			}
			if !eof && !firstByteTimer.Disarm() {
				_ = response.Body.Close()
				timedOut := parentCtx.Err() == nil
				timeoutReason := ""
				if timedOut {
					timeoutReason = "first_byte_timeout"
				}
				return handlePrecommitTransportFailure(context.DeadlineExceeded, timedOut, timeoutReason, true)
			}
			firstByteTimer.Disarm()
			response.Body = peeked
		} else if !firstByteTimer.Disarm() {
			_ = response.Body.Close()
			timedOut := parentCtx.Err() == nil
			timeoutReason := ""
			if timedOut {
				timeoutReason = "first_byte_timeout"
			}
			return handlePrecommitTransportFailure(context.DeadlineExceeded, timedOut, timeoutReason, true)
		}
	}
	policies.attemptFacts["attempt_state"] = "response_received"
	policies.attemptFacts["sending"] = attempt.Sending
	r.noteUpstreamOutcome(selected, policies.op, policies.model, response.StatusCode)
	var idleBody *idleTimeoutBody
	if stream {
		if wrapped := newIdleTimeoutBody(response.Body, streamIdleTimeout(routing), cancelTransport); wrapped != nil {
			idleBody = wrapped
			response.Body = wrapped
		}
	}
	var bodyCompleted bool
	var failoverTriggered bool
	var failoverExtracted observation.UpstreamErrorExtract
	if record == nil {
		defer func() {
			nonStreamTimer.Disarm()
			idleBody.Disable()
			cancelTransport()
			_ = response.Body.Close()
			if !bodyCompleted && parentCtx.Err() == nil && (nonStreamTimer.Fired() || idleBody.Fired()) && !transportCooldownNoted {
				transportCooldownNoted = true
				r.noteUpstreamOutcome(selected, policies.op, policies.model, 0)
			}
		}()
	} else {
		observed := &capturedBody{
			ReadCloser: response.Body,
			capture:    observation.NewCaptureWithStatus(attempt.Native, attempt.Operation, response.Header.Get("Content-Type"), response.Header.Get("Content-Encoding"), response.StatusCode),
		}
		if attempt.ResponseMode == "sse" && activeReq != nil {
			observed.onFirstEvent = func(firstAt time.Time) {
				activeReq.setFirstEvent(max(int64(0), firstAt.Sub(attemptStart).Milliseconds()))
			}
		}
		response.Body = observed
		delivery := &responseDelivery{
			ResponseWriter: w,
			onCommit: func() {
				activeReq.setDelivering()
			},
		}
		w = delivery
		defer func() {
			interrupted := parentCtx.Err() != nil || (transportCtx.Err() != nil && !delivery.complete)
			nonStreamTimer.Disarm()
			idleBody.Disable()
			cancelTransport()
			// A timed precommit read can still own the capture until body close
			// waits for its exit. Take the final report after that handoff.
			_ = response.Body.Close()
			attempt.Report = observed.capture.FinishWithStatus(observed.complete, response.StatusCode)
			if attempt.ResponseMode == "sse" {
				if firstAt := observed.capture.FirstEventAt(); !firstAt.IsZero() {
					ttft := max(int64(0), firstAt.Sub(attemptStart).Milliseconds())
					attempt.TTFTMs = &ttft
				}
			}
			attempt.ReportedModel, attempt.Usage = attempt.Report.Model, attempt.Report.Usage
			extracted := failoverExtracted
			if extracted.Code == "" && extracted.Text == "" {
				extracted = observed.capture.UpstreamError()
			}
			attempt.UpstreamErrorCode = extracted.Code
			r.noteUpstreamErrorCode(selected, policies.op, policies.model, response.StatusCode, extracted.Code)
			attempt.State = "incomplete"
			if observed.complete {
				attempt.State = "ended"
			} else if parentCtx.Err() == nil && (nonStreamTimer.Fired() || idleBody.Fired()) {
				attempt.TransportError = "timeout"
				if idleBody.Fired() {
					attempt.TransportErrorDetail = "idle_timeout"
				} else {
					attempt.TransportErrorDetail = "attempt_timeout"
				}
				if !transportCooldownNoted {
					transportCooldownNoted = true
					r.noteUpstreamOutcome(selected, policies.op, policies.model, 0)
				}
			} else if !failoverTriggered && parentCtx.Err() == nil && observed.readErr != nil {
				attempt.TransportErrorDetail = classifyTransportDetail(observed.readErr, selected.proxy != nil, true, false, "")
			}
			isUpstreamHTTPError := response.StatusCode >= 400
			isUpstreamSSEError := attempt.ResponseMode == "sse" &&
				(attempt.Report.Terminal == "error" || (attempt.Report.Terminal == "failed" && (extracted.Code != "" || extracted.Text != "")))
			if routing.SaveUpstreamErrorText && (isUpstreamHTTPError || isUpstreamSSEError) {
				window := "response"
				if failoverTriggered {
					window = "failover"
				}
				appendUpstreamErrorDiagnostic(record, activeReq, attemptNum, response.StatusCode, isUpstreamSSEError && !isUpstreamHTTPError, window, extracted, policies.diagnostics.secret)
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
	headersResult, err := policies.run(parentCtx, policy.ResponseHeaders, response, nil)
	if err != nil {
		gatewayError(w, http.StatusBadGateway, "policy_failure", "response header policy failed")
		return nil
	}
	decision := headersResult
	if stream && headersResult.Buffer != nil {
		pending, err := policies.prepareStream(parentCtx, cancelTransport, response, &decision, routing, strict, streamDecisionTimeout, contCtx)
		if err != nil {
			gatewayError(w, http.StatusBadGateway, "policy_failure", "response stream policy buffer failed")
			return nil
		}
		if pending != nil && accept(pending) {
			failoverTriggered = true
			return pending
		}
	}
	var decisionBody []byte
	if !stream && headersResult.Buffer != nil && !isBinaryContentType(response.Header.Get("Content-Type")) {
		decoded, available, err := readResponseWindow(response, headersResult.Buffer, streamDecisionTimeout)
		if err != nil {
			if parentCtx.Err() == nil && nonStreamTimer.Fired() {
				gatewayError(w, http.StatusGatewayTimeout, "upstream_timeout", "upstream request timed out")
			} else {
				gatewayError(w, http.StatusBadGateway, "policy_failure", "response policy buffer was unavailable")
			}
			return nil
		}
		if !available {
			if reqLogger.Enabled(parentCtx, slog.LevelDebug) {
				reqLogger.Debug("gateway.stream.passthrough",
					"mode", "body",
					"attempt", attemptNum,
					"upstream_id", selected.upstream.ID,
					"reason", "buffer_unavailable",
					"max_bytes", headersResult.Buffer.MaxBytes,
				)
			}
			decision.Continue = &policy.ContinuePlan{Action: policy.Stop}
		} else {
			result, err := policies.run(parentCtx, policy.ResponseBody, response, decoded, &decision)
			if err == nil {
				if mergeErr := mergeDecision(&decision, result); mergeErr != nil {
					err = mergeErr
					logPolicyFailure(reqLogger, nil, -1, policy.ResponseBody, err, attemptNum)
					policies.diagnostics.addScoped(record, attemptNum, policy.ResponseBody, err, "response")
				}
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
						logPolicyFailure(reqLogger, nil, -1, policy.ResponseBody, policy.ErrOutput, attemptNum)
						policies.diagnostics.addScoped(record, attemptNum, policy.ResponseBody, policy.ErrOutput, "response")
						gatewayError(w, http.StatusBadGateway, "policy_failure", "policy changed a strict Responses identifier")
						return nil
					}
				}
				replaceResponseBody(response, result.Body.Bytes)
			}
		}
	}
	if !stream || headersResult.Buffer == nil {
		if err := policies.attemptResult(parentCtx, response, decisionBody, &decision); err != nil {
			gatewayError(w, 502, "policy_failure", "attempt result policy failed")
			return nil
		}
	}
	if parentCtx.Err() == nil {
		if next := acceptedContinuation(routing, decision, attemptFailure{status: response.StatusCode}, contCtx); next != nil && accept(next) {
			failoverTriggered = true
			nonStreamTimer.Disarm()
			if record != nil && response.StatusCode >= 400 {
				if decisionBody != nil {
					failoverExtracted = observation.ExtractUpstreamError(attempt.Native, response.Header.Get("Content-Type"), decisionBody)
				} else if routing.SaveUpstreamErrorText && !isBinaryContentType(response.Header.Get("Content-Type")) {
					failoverExtracted = peekFailoverUpstreamError(response, attempt.Native, cancelTransport)
				}
			}
			return next
		}
	}
	idleBody.Enable()
	if strict && response.StatusCode >= 200 && response.StatusCode < 300 {
		if !stream {
			if p := findPrecommit(w); p != nil && p.handleNonStreamResponse(response) {
				return nil
			}
		}
		r.strictResponse(w, request.WithContext(parentCtx), response, key, selected, stream, policies, routing)
		idleBody.Disable()
		nonStreamTimer.Disarm()
		bodyCompleted = true
		return nil
	}
	if stream && response.StatusCode >= 200 && response.StatusCode < 300 {
		var streamWriter io.Writer
		closeKeepAlive := func() {}
		precommitted := false
		if p := findPrecommit(w); p != nil {
			var bodyReader io.Reader
			var closeBody func()
			var ok bool
			streamWriter, bodyReader, closeBody, precommitted, ok = p.handoff(w, response)
			defer closeBody()
			if !ok {
				return nil
			}
			if precommitted {
				activeReq.setDelivering()
				closeKeepAlive = p.Close
				if bodyReader != response.Body {
					response.Body = &prefixedBody{Reader: bodyReader, closer: response.Body}
				}
			}
		}
		if !precommitted {
			commitUpstream(w, response)
			if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return nil
			}
			streamWriter, closeKeepAlive = newSSEStreamWriter(w, response.Header, routing)
		}
		defer closeKeepAlive()
		if policies.has(policy.ResponseFrame) {
			policies.transformFrames(parentCtx, w, streamWriter, closeKeepAlive, response)
			idleBody.Disable()
			bodyCompleted = true
			return nil
		}
		if _, err := io.Copy(streamWriter, response.Body); err != nil {
			reason := "response_aborted"
			if errors.Is(err, errUpstreamIdleTimeout) || (parentCtx.Err() == nil && idleBody.Fired()) {
				reason = "stream_idle_timeout"
			}
			logDeliveryAborted(reqLogger, attemptNum, selected.upstream.ID, reason, "stream_copy")
			panic(http.ErrAbortHandler)
		}
		idleBody.Disable()
		bodyCompleted = true
		closeKeepAlive()
		finishDelivery(w)
		return nil
	}
	if p := findPrecommit(w); p != nil && p.handleNonStreamResponse(response) {
		return nil
	}
	commitUpstream(w, response)
	if stream {
		if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return nil
		}
		streamWriter, closeKeepAlive := newSSEStreamWriter(w, response.Header, routing)
		defer closeKeepAlive()
		if policies.has(policy.ResponseFrame) {
			policies.transformFrames(parentCtx, w, streamWriter, closeKeepAlive, response)
			idleBody.Disable()
			bodyCompleted = true
			return nil
		}
		if _, err := io.Copy(streamWriter, response.Body); err != nil {
			reason := "response_aborted"
			if errors.Is(err, errUpstreamIdleTimeout) || (parentCtx.Err() == nil && idleBody.Fired()) {
				reason = "stream_idle_timeout"
			}
			logDeliveryAborted(reqLogger, attemptNum, selected.upstream.ID, reason, "stream_copy")
			panic(http.ErrAbortHandler)
		}
		idleBody.Disable()
		bodyCompleted = true
		closeKeepAlive()
		finishDelivery(w)
		return nil
	}
	if _, err := io.Copy(w, response.Body); err != nil {
		reason := "response_aborted"
		if parentCtx.Err() == nil && nonStreamTimer.Fired() {
			reason = "non_stream_timeout"
		}
		logDeliveryAborted(reqLogger, attemptNum, selected.upstream.ID, reason, "body_copy")
		panic(http.ErrAbortHandler)
	}
	nonStreamTimer.Disarm()
	bodyCompleted = true
	finishDelivery(w)
	return nil
}

type prefixedBody struct {
	io.Reader
	closer io.Closer
}

func (body *prefixedBody) Close() error { return body.closer.Close() }

func isBinaryContentType(contentType string) bool {
	kind, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	kind = strings.ToLower(kind)
	return strings.HasPrefix(kind, "audio/") ||
		strings.HasPrefix(kind, "image/") ||
		strings.HasPrefix(kind, "video/") ||
		kind == "application/octet-stream"
}

func createOutbound(in *http.Request, body []byte, op operation, query url.Values, selected target, model string) (*http.Request, error) {
	connection := selected.upstream.Connections[op.native]
	path := connection.Endpoints[op.endpoint]
	if op.native == database.NativeGemini {
		parts := strings.Split(model, "/")
		for i, part := range parts {
			parts[i] = strings.ReplaceAll(url.PathEscape(part), ":", "%3A")
		}
		path = strings.Replace(path, "{model}", strings.Join(parts, "/"), 1)
	}
	address, err := database.UpstreamEndpointURL(connection.BaseURL, path)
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
	auth, ok := selected.credential.Authentication[op.native]
	if !ok {
		return nil, ErrRestricted
	}
	switch auth.Mode {
	case database.UpstreamAuthBearer:
		out.Header.Set("Authorization", "Bearer "+selected.credential.Material)
	case database.UpstreamAuthHeader:
		out.Header.Set(auth.HeaderName, auth.Prefix+selected.credential.Material)
	default:
		return nil, ErrRestricted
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
	if p := findPrecommit(w); p != nil && p.writeGatewayError(status, code, message) {
		return
	}
	recordGatewayError(w, status, code)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

type responseTracker struct {
	http.ResponseWriter
	status      int
	errorCode   string
	errorStatus int
}

func (t *responseTracker) WriteHeader(status int) {
	if t.status == 0 {
		t.status = status
	}
	t.ResponseWriter.WriteHeader(status)
}

func (t *responseTracker) Write(p []byte) (int, error) {
	if t.status == 0 {
		t.status = http.StatusOK
	}
	return t.ResponseWriter.Write(p)
}

func (t *responseTracker) Unwrap() http.ResponseWriter { return t.ResponseWriter }

func recordGatewayError(w http.ResponseWriter, status int, code string) {
	recordGatewayErrorWithStatus(w, status, status, code)
}

func recordPrecommitGatewayError(w http.ResponseWriter, logicalStatus int, code string) {
	recordGatewayErrorWithStatus(w, http.StatusOK, logicalStatus, code)
}

func recordGatewayErrorWithStatus(w http.ResponseWriter, wireStatus, logicalStatus int, code string) {
	for cur := w; cur != nil; {
		if tracker, ok := cur.(*responseTracker); ok {
			tracker.status = wireStatus
			tracker.errorCode = code
			tracker.errorStatus = logicalStatus
			return
		}
		unwrapper, ok := cur.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		cur = unwrapper.Unwrap()
	}
}

func sanitizeTargetError(err error, secrets ...string) string {
	msg := logging.SanitizeError(err)
	for _, s := range secrets {
		if s != "" {
			msg = strings.ReplaceAll(msg, s, "[redacted]")
		}
	}
	return msg
}

func logDeliveryAborted(logger *slog.Logger, attempt int, upstreamID int64, reason, stage string) {
	logging.Ensure(logger).Warn("gateway.delivery.aborted",
		"attempt", attempt,
		"upstream_id", upstreamID,
		"reason", reason,
		"stage", stage,
	)
}
