package gateway

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
)

const streamDecisionTimeout = 5 * time.Second

var errStreamDecisionTimeout = errors.New("response stream decision timed out")

type streamRead struct {
	data []byte
	err  error
}

type timedStreamBody struct {
	io.ReadCloser
	deadline  <-chan time.Time
	pending   chan streamRead
	remaining []byte
	readErr   error
}

func (body *timedStreamBody) Read(p []byte) (int, error) {
	if len(body.remaining) != 0 {
		n := copy(p, body.remaining)
		body.remaining = body.remaining[n:]
		if len(body.remaining) == 0 {
			return n, body.readErr
		}
		return n, nil
	}
	if body.pending == nil && body.deadline == nil {
		return body.ReadCloser.Read(p)
	}
	if body.pending == nil {
		result := make(chan streamRead, 1)
		body.pending = result
		length := len(p)
		go func() {
			buffer := make([]byte, length)
			n, err := body.ReadCloser.Read(buffer)
			result <- streamRead{buffer[:n], err}
		}()
	}
	select {
	case result := <-body.pending:
		body.pending = nil
		n := copy(p, result.data)
		if n < len(result.data) {
			body.remaining, body.readErr = result.data[n:], result.err
			return n, nil
		}
		return n, result.err
	case <-body.deadline:
		body.deadline = nil
		return 0, errStreamDecisionTimeout
	}
}

func (body *timedStreamBody) Close() error {
	err := body.ReadCloser.Close()
	if body.pending != nil {
		<-body.pending
		body.pending = nil
	}
	return err
}

type streamWindow struct {
	original io.ReadCloser
	raw      bytes.Buffer
	output   bytes.Buffer
	frames   int
}

func readResponseWindow(response *http.Response, request *policy.BufferRequest, timeout time.Duration) ([]byte, bool, error) {
	expires := time.NewTimer(timeout)
	defer expires.Stop()
	original := &timedStreamBody{ReadCloser: response.Body, deadline: expires.C}
	response.Body = original
	limit := int64(request.MaxBytes)
	body, err := io.ReadAll(io.LimitReader(original, limit+1))
	original.deadline = nil
	canPreserve := err == nil || errors.Is(err, errStreamDecisionTimeout)
	if err == nil && int64(len(body)) > limit {
		err = errFrameTooLarge
	}
	var decoded []byte
	if err == nil {
		decoded, err = policyBody(response.Header, body)
		if err == nil && int64(len(decoded)) > limit {
			err = errFrameTooLarge
		}
	}
	if err != nil {
		if request.AllowPassthrough && canPreserve {
			response.Body = &prefixedBody{Reader: io.MultiReader(bytes.NewReader(body), original), closer: original}
			return nil, false, nil
		}
		return nil, false, err
	}
	_ = original.Close()
	response.Body = io.NopCloser(bytes.NewReader(body))
	return decoded, true, nil
}

// prepareStream evaluates only complete frames in the declared precommit
// window. Bytes already read into the reader are preserved on either exit.
func (p *responsePolicy) prepareStream(ctx context.Context, cancel context.CancelFunc, response *http.Response, decision *policy.Result, routing database.Routing, strict bool, timeout time.Duration, contCtx continuationContext) (*continuation, error) {
	request := decision.Buffer
	hasInitialDecision := decision.Continue != nil
	encoding := response.Header.Get("Content-Encoding")
	if encoding != "" && !strings.EqualFold(encoding, "identity") {
		if request.AllowPassthrough {
			if p.logger != nil && p.logger.Enabled(ctx, slog.LevelDebug) {
				p.logger.Debug("gateway.stream.passthrough",
					"mode", "stream",
					"attempt", p.attempt,
					"upstream_id", p.upstreamID,
					"reason", "non_identity_encoding",
					"max_bytes", request.MaxBytes,
				)
			}
			p.programs = nil
			decision.Continue = &policy.ContinuePlan{Action: policy.Stop}
			return nil, nil
		}
		return nil, errors.New("response stream policy requires an inspectable encoding")
	}
	expires := time.NewTimer(timeout)
	defer expires.Stop()
	original := &timedStreamBody{ReadCloser: response.Body, deadline: expires.C}
	response.Body = original
	state := streamWindow{original: original}
	limit := &io.LimitedReader{R: state.original, N: int64(request.MaxBytes) + 1}
	reader := bufio.NewReader(io.TeeReader(limit, &state.raw))
	for {
		frame, err := readSSEFrame(reader)
		if state.raw.Len() > request.MaxBytes || errors.Is(err, errFrameTooLarge) || errors.Is(err, errStreamDecisionTimeout) {
			if !request.AllowPassthrough {
				if errors.Is(err, errStreamDecisionTimeout) {
					cancel()
					return nil, err
				}
				return nil, errFrameTooLarge
			}
			reason := "buffer_limit_exceeded"
			if errors.Is(err, errStreamDecisionTimeout) {
				reason = "timeout"
			}
			if p.logger != nil && p.logger.Enabled(ctx, slog.LevelDebug) {
				p.logger.Debug("gateway.stream.passthrough",
					"mode", "stream",
					"attempt", p.attempt,
					"upstream_id", p.upstreamID,
					"reason", reason,
					"buffered_bytes", state.raw.Len(),
					"max_bytes", request.MaxBytes,
				)
			}
			original.deadline = nil
			response.Body = &prefixedBody{Reader: io.MultiReader(bytes.NewReader(state.raw.Bytes()), state.original), closer: state.original}
			p.programs = nil
			decision.Continue = &policy.ContinuePlan{Action: policy.Stop}
			return nil, nil
		}
		if err == io.EOF && len(frame) == 0 {
			original.deadline = nil
			state.replay(response, reader, p)
			if err := p.attemptResult(ctx, response, nil, decision); err != nil {
				return nil, err
			}
			return acceptedContinuation(routing, *decision, p.streamRetry.failure(response.StatusCode), contCtx), nil
		}
		if err != nil {
			return nil, err
		}
		p.streamRetry.observe(frame)
		result, err := p.run(ctx, policy.ResponseFrame, response, frame, decision)
		if err != nil {
			return nil, err
		}
		if err := mergeDecision(decision, result); err != nil {
			logPolicyFailure(p.logger, nil, -1, policy.ResponseFrame, err, p.effectiveAttempt())
			p.diagnostics.addScoped(p.record, p.effectiveAttempt(), policy.ResponseFrame, err, "response")
			return nil, err
		}
		if result.Body != nil && !result.Body.Drop {
			if strict {
				before, beforeErr := frameResponseID(frame)
				after, afterErr := frameResponseID(result.Body.Bytes)
				if beforeErr != nil || afterErr != nil || before != after {
					logPolicyFailure(p.logger, nil, -1, policy.ResponseFrame, policy.ErrOutput, p.effectiveAttempt())
					p.diagnostics.addScoped(p.record, p.effectiveAttempt(), policy.ResponseFrame, policy.ErrOutput, "response")
					return nil, policy.ErrOutput
				}
			}
			frame = result.Body.Bytes
		}
		if result.Body == nil || !result.Body.Drop {
			if state.output.Len()+len(frame) > request.MaxBytes {
				return nil, errFrameTooLarge
			}
			state.output.Write(frame)
			state.frames++
		}
		if !hasInitialDecision && (decision.Continue != nil || (p.streamRetry != nil && p.streamRetry.code != "")) {
			original.deadline = nil
			state.replay(response, reader, p)
			if err := p.attemptResult(ctx, response, nil, decision); err != nil {
				return nil, err
			}
			return acceptedContinuation(routing, *decision, p.streamRetry.failure(response.StatusCode), contCtx), nil
		}
	}
}

func (state *streamWindow) replay(response *http.Response, reader *bufio.Reader, p *responsePolicy) {
	var remaining []byte
	if reader.Buffered() > 0 {
		buffered, _ := reader.Peek(reader.Buffered())
		remaining = bytes.Clone(buffered)
	}
	response.Body = &prefixedBody{Reader: io.MultiReader(bytes.NewReader(state.output.Bytes()), bytes.NewReader(remaining), state.original), closer: state.original}
	response.Header.Del("Content-Length")
	p.skipFrames = state.frames
}
