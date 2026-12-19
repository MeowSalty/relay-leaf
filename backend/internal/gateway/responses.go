package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/policy"
	"slices"
	"time"
)

const responseBindingTTL = 24 * time.Hour

type referenceKey struct {
	caller int64
	id     [sha256.Size]byte
}

type invalidReferenceKey struct {
	referenceKey
	access database.ResponseAccess
}

func (r *Runtime) responseBindings(ctx context.Context, caller int64, ref string) ([]database.ResponseBinding, error) {
	key := referenceKey{caller, sha256.Sum256([]byte(ref))}
	lock := &r.referenceLocks[key.id[0]]
	lock.Lock()
	defer lock.Unlock()
	now := time.Now()
	bindings, err := r.store.ResponseBindings(ctx, caller, ref, now)
	r.mu.Lock()
	defer r.mu.Unlock()
	if errors.Is(err, database.ErrResponseAmbiguous) {
		delete(r.verifiedReferences, key)
		return nil, err
	}
	if err == nil {
		r.cacheResponseBindings(key, bindings)
	} else {
		bindings = slices.Clone(r.verifiedReferences[key])
		bindings = slices.DeleteFunc(bindings, func(binding database.ResponseBinding) bool { return !binding.ExpiresAt.After(now) })
		if len(bindings) == 0 {
			delete(r.verifiedReferences, key)
			return nil, err
		}
		r.responsesLogger(ctx).Warn("responses.bindings_fallback",
			"caller_id", caller,
			"cached_count", len(bindings),
			"err", logging.SanitizeError(err),
		)
	}
	for i, binding := range bindings {
		// A late conflict blocks only the observed source and only its old lease.
		if expiry := r.invalidReferences[invalidReferenceKey{key, binding.Access()}]; expiry.After(now) && expiry.Equal(binding.ExpiresAt) {
			bindings[i].Invalid = true
		}
	}
	return bindings, nil
}

func (r *Runtime) cacheResponseBindings(key referenceKey, bindings []database.ResponseBinding) {
	delete(r.verifiedReferences, key)
	if len(bindings) > 0 && len(r.verifiedReferences) < 16384 {
		r.verifiedReferences[key] = slices.Clone(bindings)
	}
}

func (r *Runtime) invalidateResponse(ctx context.Context, caller int64, ref string, binding database.ResponseBinding) {
	key := referenceKey{caller, sha256.Sum256([]byte(ref))}
	lock := &r.referenceLocks[key.id[0]]
	lock.Lock()
	defer lock.Unlock()
	if !binding.ExpiresAt.After(time.Now()) {
		return
	}
	invalid := invalidReferenceKey{key, binding.Access()}
	r.mu.Lock()
	r.invalidReferences[invalid] = binding.ExpiresAt
	for i, cached := range r.verifiedReferences[key] {
		if cached.SameAccess(binding) && cached.ExpiresAt.Equal(binding.ExpiresAt) {
			r.verifiedReferences[key][i].Invalid = true
		}
	}
	r.mu.Unlock()
	invalidate, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := r.store.InvalidateResponse(invalidate, caller, ref, binding); err == nil {
		r.mu.Lock()
		delete(r.invalidReferences, invalid)
		r.mu.Unlock()
	} else {
		r.responsesLogger(ctx).Warn("responses.invalidate_persist_failed",
			"caller_id", caller,
			"upstream_id", binding.UpstreamID,
			"credential_id", binding.CredentialID,
			"err", logging.SanitizeError(err),
		)
	}
}

func responseBinding(req *http.Request, candidate target) database.ResponseBinding {
	shared := candidate.credential.ModelAccess[database.NativeOpenAI].ResponseScope
	credential := candidate.credential.ID
	if shared != "" {
		credential = 0
	}
	org, project := responseContext(req)
	encoded, _ := json.Marshal([]any{org, project, shared})
	digest := sha256.Sum256(encoded)
	return database.ResponseBinding{UpstreamID: candidate.upstream.ID, CredentialID: credential, Source: hex.EncodeToString(digest[:])}
}

func responseContext(req *http.Request) ([]string, []string) {
	return req.Header.Values("OpenAI-Organization"), req.Header.Values("OpenAI-Project")
}

func sameResponseContext(a, b *http.Request) bool {
	aOrg, aProject := responseContext(a)
	bOrg, bProject := responseContext(b)
	return slices.Equal(aOrg, bOrg) && slices.Equal(aProject, bProject)
}

func (r *Runtime) responseCandidateAccess(key database.ExecutionKey, req *http.Request, candidates []candidateModel) map[database.ResponseAccess]bool {
	result := make(map[database.ResponseAccess]bool)
	for _, candidate := range candidates {
		if r.permitted(key, candidate.target) {
			result[responseBinding(req, candidate.target).Access()] = true
		}
	}
	return result
}

func (r *Runtime) restrictResponseCandidates(ctx context.Context, key database.ExecutionKey, ref string, strict bool, req *http.Request,
	candidates []candidateModel, originalReq *http.Request, originalCandidates []candidateModel,
) ([]candidateModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	bindings, err := r.responseBindings(ctx, key.ID, ref)
	if err != nil {
		return nil, err
	}
	if len(bindings) == 0 && !strict {
		return candidates, nil
	}
	allowed := r.responseCandidateAccess(key, req, candidates)
	var matching *database.ResponseBinding
	for i, binding := range bindings {
		if !allowed[binding.Access()] {
			continue
		}
		if matching != nil || binding.Invalid {
			return nil, database.ErrResponseAmbiguous
		}
		matching = &bindings[i]
	}
	if matching == nil {
		return nil, database.ErrResponseAmbiguous
	}
	if originalReq != nil {
		original := r.responseCandidateAccess(key, originalReq, originalCandidates)
		if !original[matching.Access()] {
			for _, binding := range bindings {
				if original[binding.Access()] {
					return nil, database.ErrResponseAmbiguous
				}
			}
		}
	}
	result := make([]candidateModel, 0, len(candidates))
	for _, candidate := range candidates {
		if matching.SameAccess(responseBinding(req, candidate.target)) && r.permitted(key, candidate.target) {
			result = append(result, candidate)
		}
	}
	if len(result) == 0 {
		return nil, database.ErrResponseAmbiguous
	}
	return result, nil
}

type responsesRequest struct {
	reference       string
	background      bool
	referenceValid  bool
	backgroundValid bool
}

func (r responsesRequest) invalid() bool { return !r.referenceValid || !r.backgroundValid }

func inspectResponsesRequest(req *http.Request, body []byte) responsesRequest {
	data, err := policyBody(req.Header, body)
	if err != nil {
		return responsesRequest{}
	}
	var result responsesRequest
	if previous, present, valid := jsonMember(data, "previous_response_id"); valid {
		if !present || bytes.Equal(previous, []byte("null")) {
			result.referenceValid = true
		} else {
			result.reference, result.referenceValid = jsonModel(previous)
		}
	}
	if value, present, valid := jsonMember(data, "background"); valid {
		switch {
		case bytes.Equal(value, []byte("true")):
			result.background, result.backgroundValid = true, true
		case !present || bytes.Equal(value, []byte("false")) || bytes.Equal(value, []byte("null")):
			result.backgroundValid = true
		}
	}
	return result
}

func (r *Runtime) persistResponseID(ctx context.Context, callerID int64, binding database.ResponseBinding, value string,
	candidates map[database.ResponseAccess]bool,
) (database.ResponseBinding, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	key := referenceKey{callerID, sha256.Sum256([]byte(value))}
	lock := &r.referenceLocks[key.id[0]]
	lock.Lock()
	defer lock.Unlock()
	r.mu.Lock()
	for source := range candidates {
		if r.invalidReferences[invalidReferenceKey{key, source}].After(time.Now()) {
			r.mu.Unlock()
			return database.ResponseBinding{}, database.ErrResponseAmbiguous
		}
	}
	r.mu.Unlock()
	ttl := time.Duration(r.SystemSettings().Lifetimes.ResponseBindingTTLSec) * time.Second
	if ttl <= 0 {
		ttl = responseBindingTTL
	}
	bindings, err := r.store.EstablishResponse(ctx, callerID, value, binding, time.Now().Add(ttl), candidates)
	if errors.Is(err, database.ErrCommitOutcomeUnknown) {
		r.responsesLogger(ctx).Warn("responses.persist_commit_unknown",
			"caller_id", callerID,
			"upstream_id", binding.UpstreamID,
			"credential_id", binding.CredentialID,
		)
		// Only a fresh durable read can resolve an unacknowledged commit.
		bindings, err = r.store.ResponseBindings(ctx, callerID, value, time.Now())
	}
	if err != nil {
		if !errors.Is(err, database.ErrResponseAmbiguous) {
			r.mu.Lock()
			delete(r.verifiedReferences, key)
			r.mu.Unlock()
			r.responsesLogger(ctx).Warn("responses.persist_failed",
				"caller_id", callerID,
				"upstream_id", binding.UpstreamID,
				"credential_id", binding.CredentialID,
				"err", logging.SanitizeError(err),
			)
		}
		return database.ResponseBinding{}, err
	}
	r.mu.Lock()
	r.cacheResponseBindings(key, bindings)
	r.mu.Unlock()
	var proven database.ResponseBinding
	for _, row := range bindings {
		if row.SameAccess(binding) && !row.Invalid {
			proven = row
		} else if candidates[row.Access()] {
			return database.ResponseBinding{}, database.ErrResponseAmbiguous
		}
	}
	if !proven.ExpiresAt.After(time.Now()) {
		return database.ResponseBinding{}, database.ErrResponseAmbiguous
	}
	return proven, nil
}

func responseJSONID(document []byte) (string, error) {
	value, present, valid := jsonMember(document, "id")
	if !valid {
		return "", errors.New("unverified Responses ID")
	}
	if !present || bytes.Equal(value, []byte("null")) {
		return "", errors.New("Responses ID is missing")
	}
	id, valid := jsonModel(value)
	if !valid {
		return "", errors.New("unusable Responses ID")
	}
	return id, nil
}

var errFrameTooLarge = errors.New("response frame exceeds inspection limit")

func readSSEFrame(reader *bufio.Reader) ([]byte, error) {
	const maxFrame = 1 << 20
	var result []byte
	for {
		line, err := reader.ReadSlice('\n')
		if len(result)+len(line) > maxFrame {
			return nil, errFrameTooLarge
		}
		result = append(result, line...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil || len(bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))) == 0 {
			return result, err
		}
	}
}

func sseData(frame []byte) []byte {
	var data []byte
	for _, line := range bytes.Split(frame, []byte{'\n'}) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		value, present := bytes.CutPrefix(line, []byte("data:"))
		if !present {
			continue
		}
		value = bytes.TrimPrefix(value, []byte(" "))
		if data != nil {
			data = append(data, '\n')
		}
		data = append(data, value...)
	}
	return data
}

func (r *Runtime) strictResponse(w http.ResponseWriter, req *http.Request, response *http.Response, key database.ExecutionKey, selected target, stream bool, policies responsePolicy, routing database.Routing) {
	if stream {
		r.strictStreamResponse(w, req, response, key, selected, policies, routing, streamDecisionTimeout)
		return
	}
	r.strictJSONResponse(w, req, response, key, selected, policies, streamDecisionTimeout)
}

func (r *Runtime) strictJSONResponse(w http.ResponseWriter, req *http.Request, response *http.Response, key database.ExecutionKey, selected target, policies responsePolicy, timeout time.Duration) {
	window, cancel := context.WithTimeout(req.Context(), timeout)
	defer cancel()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	response.Body = &timedStreamBody{ReadCloser: response.Body, deadline: timer.C}
	binding := responseBinding(req, selected)
	body, err := readBounded(response.Body)
	if err == nil {
		err = window.Err()
	}
	if err == nil {
		var decoded []byte
		decoded, err = policyBody(response.Header, body)
		if err == nil {
			var id string
			id, err = responseJSONID(decoded)
			if err == nil && id != "" {
				candidates := r.responseCandidateAccess(key, req, policies.responseCandidates)
				_, err = r.persistResponseID(window, key.ID, binding, id, candidates)
			}
		}
	}
	if err != nil {
		if req.Context().Err() == nil && policies.nonStreamTimer.Fired() {
			gatewayError(w, http.StatusGatewayTimeout, "upstream_timeout", "upstream request timed out")
			return
		}
		gatewayError(w, http.StatusBadGateway, "continuation_unavailable", "Responses reference cannot be delivered reliably")
		return
	}
	policies.nonStreamTimer.Disarm()
	commitUpstream(w, response)
	if _, err := w.Write(body); err == nil {
		finishDelivery(w)
	}
}

func (r *Runtime) strictStreamResponse(w http.ResponseWriter, req *http.Request, response *http.Response, key database.ExecutionKey, selected target, policies responsePolicy, routing database.Routing, firstIDWait time.Duration) {
	if encoding := response.Header.Get("Content-Encoding"); encoding != "" && encoding != "identity" {
		gatewayError(w, http.StatusBadGateway, "continuation_unavailable", "strict streaming requires an inspectable response encoding")
		return
	}
	window, cancel := context.WithTimeout(req.Context(), firstIDWait)
	defer cancel()
	timer := time.NewTimer(firstIDWait)
	defer timer.Stop()
	// send closes this wrapper, which joins an in-flight read if the deadline
	// stopped the handler while the upstream was silent.
	stream := &timedStreamBody{ReadCloser: response.Body, deadline: timer.C}
	response.Body = stream
	reader := bufio.NewReader(stream)
	binding := responseBinding(req, selected)
	var seen string
	committed := false
	var streamWriter io.Writer
	closeKeepAlive := func() {}
	defer func() { closeKeepAlive() }()
	for {
		frame, err := readSSEFrame(reader)
		conflicted := false
		if err == nil && seen == "" {
			err = window.Err()
		}
		if err == nil && len(frame) > 0 {
			if policies.skipFrames > 0 {
				policies.skipFrames--
			} else if policies.has(policy.ResponseFrame) {
				original := frame
				result, policyErr := policies.run(req.Context(), policy.ResponseFrame, response, frame)
				if policyErr != nil || result.Continue != nil {
					if policyErr == nil {
						logPolicyFailure(policies.logger, nil, -1, policy.ResponseFrame, policy.ErrOutput, policies.effectiveAttempt())
						policies.diagnostics.addScoped(policies.record, policies.effectiveAttempt(), policy.ResponseFrame, policy.ErrOutput, "response")
					}
					err = policy.ErrOutput
				}
				if err == nil && result.Body != nil {
					if result.Body.Drop {
						continue
					}
					frame = result.Body.Bytes
					before, beforeErr := frameResponseID(original)
					after, afterErr := frameResponseID(frame)
					if beforeErr != nil || afterErr != nil || before != after {
						logPolicyFailure(policies.logger, nil, -1, policy.ResponseFrame, policy.ErrOutput, policies.effectiveAttempt())
						policies.diagnostics.addScoped(policies.record, policies.effectiveAttempt(), policy.ResponseFrame, policy.ErrOutput, "response")
						err = policy.ErrOutput
						conflicted = before != "" && after != "" && before != after
					}
				}
			}
			if err == nil {
				var id string
				id, err = frameResponseID(frame)
				if err == nil && id != "" && id != seen {
					if seen != "" {
						err = errors.New("response ID changed during stream")
						conflicted = true
					} else {
						candidates := r.responseCandidateAccess(key, req, policies.responseCandidates)
						binding, err = r.persistResponseID(window, key.ID, binding, id, candidates)
						if err == nil {
							seen = id
							stream.deadline = nil
							timer.Stop()
							cancel()
						}
					}
				}
			}
			if err == nil {
				if !committed {
					precommitted := false
					if p := findPrecommit(w); p != nil {
						var ok bool
						streamWriter, _, _, precommitted, ok = p.handoff(w, response)
						if !ok {
							return
						}
						if precommitted {
							closeKeepAlive = p.Close
							committed = true
						}
					}
					if !precommitted {
						commitUpstream(w, response)
						committed = true
						streamWriter, closeKeepAlive = newSSEStreamWriter(w, response.Header, routing)
					}
				}
				if _, err := streamWriter.Write(frame); err != nil {
					return
				}
			}
		}
		if err == io.EOF && len(frame) == 0 {
			if !committed {
				gatewayError(w, 502, "continuation_unavailable", "upstream ended before a response was available")
			} else if seen == "" {
				logDeliveryAborted(policies.logger, policies.attempt, selected.upstream.ID, "response_aborted", "missing_response_id")
				panic(http.ErrAbortHandler)
			} else {
				closeKeepAlive()
				finishDelivery(w)
			}
			return
		}
		if err != nil {
			if conflicted {
				r.responsesLogger(req.Context()).Warn("responses.stream_id_conflict",
					"caller_id", key.ID,
					"upstream_id", selected.upstream.ID,
					"credential_id", selected.credential.ID,
					"attempt", policies.attempt,
					"invalidated", seen != "",
				)
			}
			if seen != "" && conflicted {
				r.invalidateResponse(req.Context(), key.ID, seen, binding)
			}
			if committed {
				reason := "response_aborted"
				if errors.Is(err, errUpstreamIdleTimeout) {
					reason = "stream_idle_timeout"
				}
				logDeliveryAborted(policies.logger, policies.attempt, selected.upstream.ID, reason, "strict_stream_error")
				panic(http.ErrAbortHandler)
			}
			if req.Context().Err() == nil && errors.Is(err, errUpstreamIdleTimeout) {
				gatewayError(w, http.StatusGatewayTimeout, "upstream_timeout", "upstream stream idle timeout")
				return
			}
			gatewayError(w, http.StatusBadGateway, "continuation_unavailable", "Responses event cannot be delivered reliably")
			return
		}
	}
}

func frameResponseID(frame []byte) (string, error) {
	data := sseData(frame)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return "", nil
	}
	value, present, valid := jsonMember(data, "response")
	if !valid {
		return "", errors.New("unverified Responses event")
	}
	if !present {
		value, _, valid := jsonMember(data, "type")
		if !valid {
			return "", errors.New("unverified Responses event type")
		}
		kind, _ := jsonModel(value)
		if responseObjectEvent(kind) || responseObjectEvent(sseEventName(frame)) {
			return "", errors.New("Responses event is missing its response object")
		}
		return "", nil
	}
	return responseJSONID(value)
}

func responseObjectEvent(kind string) bool {
	switch kind {
	case "response.created", "response.queued", "response.in_progress", "response.completed", "response.incomplete", "response.failed":
		return true
	}
	return false
}

func sseEventName(frame []byte) string {
	var name []byte
	for line := range bytes.SplitSeq(frame, []byte{'\n'}) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if value, present := bytes.CutPrefix(line, []byte("event:")); present {
			name = bytes.TrimPrefix(value, []byte(" "))
		} else if bytes.Equal(line, []byte("event")) {
			name = nil
		}
	}
	return string(name)
}
