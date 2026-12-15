package gateway

import (
	"bytes"
	"context"
	"errors"
	"net"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
	"slices"
	"time"
)

type continuation struct {
	prior  *failureFacts
	ready  time.Time
	plan   policy.ContinuePlan
	repair *policy.BodyEdit
}

type failureFacts struct {
	action policy.ContinueAction
	facts  map[string]any
	body   []byte
}

func (previous *failureFacts) into(input *policy.Input) {
	if previous == nil {
		return
	}
	input.PreviousFailure = previous.facts
	if previous.body != nil {
		input.PreviousBody = func(context.Context) ([]byte, error) { return previous.body, nil }
	}
}

func mergeDecision(decision *policy.Result, next policy.Result) error {
	merged, err := policy.MergeContinue(decision.Continue, next.Continue)
	if err != nil {
		return err
	}
	if next.Repair != nil {
		if decision.Repair != nil && !bytes.Equal(decision.Repair.Bytes, next.Repair.Bytes) {
			return policy.ErrOutput
		}
		decision.Repair = next.Repair
	}
	decision.Continue = merged
	return nil
}

type attemptFailure struct {
	status   int
	category string
	notSent  bool
}

func classifyTransportFailure(err error, connected, writeFailed, usesProxy bool) attemptFailure {
	var proxyAuthErr *proxyAuthError
	if errors.As(err, &proxyAuthErr) {
		return attemptFailure{category: "connect", notSent: true}
	}
	var networkError net.Error
	if usesProxy && !connected && !writeFailed {
		category := "connect"
		if errors.As(err, &networkError) && networkError.Timeout() {
			category = "timeout"
		}
		return attemptFailure{category: category, notSent: true}
	}
	var opErr *net.OpError
	var dnsErr *net.DNSError
	notSent := !connected &&
		((errors.As(err, &opErr) && opErr.Op == "dial") || errors.As(err, &dnsErr))
	category := "other"
	switch {
	case errors.As(err, &networkError) && networkError.Timeout():
		category = "timeout"
	case notSent:
		category = "connect"
	case writeFailed:
		category = "write"
	case connected:
		category = "response"
	}
	return attemptFailure{category: category, notSent: notSent}
}

type continuationContext struct {
	currentAttempts      func() int
	hasReselectCandidate func() bool
}

func acceptedContinuation(routing database.Routing, decision policy.Result, failure attemptFailure, ctx continuationContext) *continuation {
	if !routing.AllowRetries {
		return nil
	}
	if decision.Continue != nil {
		if decision.Continue.Action == policy.Stop || (!failure.notSent && !routing.AllowPossibleDuplicate) {
			return nil
		}
		return &continuation{plan: *decision.Continue, repair: decision.Repair, ready: time.Now().Add(decision.Continue.Delay)}
	}
	if failure.status != 0 {
		if !slices.Contains(routing.FailoverStatuses, failure.status) {
			return nil
		}
	} else {
		if !routing.FailoverTransportFailure && !slices.Contains(routing.FailoverTransportErrors, failure.category) {
			return nil
		}
		if !failure.notSent && !slices.Contains(routing.FailoverDuplicateTransportErrors, failure.category) {
			return nil
		}
	}
	reselectPlan := func() *continuation {
		return &continuation{plan: policy.ContinuePlan{Action: policy.Reselect}, repair: decision.Repair, ready: time.Now()}
	}
	if !routing.SameTargetRetry {
		return reselectPlan()
	}
	delay := time.Duration(routing.SameTargetRetryDelayMs) * time.Millisecond
	attempts := 0
	if ctx.currentAttempts != nil {
		attempts = ctx.currentAttempts()
	}
	canRetrySame := attempts < routing.PerTargetAttemptLimit()
	retrySamePlan := func() *continuation {
		return &continuation{
			plan:   policy.ContinuePlan{Action: policy.RetrySame, Delay: delay},
			repair: decision.Repair,
			ready:  time.Now().Add(delay),
		}
	}
	if routing.RetryOrder == database.RetryOrderSameTargetFirst {
		if canRetrySame {
			return retrySamePlan()
		}
		if ctx.hasReselectCandidate != nil && ctx.hasReselectCandidate() {
			return reselectPlan()
		}
		return nil
	}
	if ctx.hasReselectCandidate != nil && ctx.hasReselectCandidate() {
		return reselectPlan()
	}
	if canRetrySame {
		return retrySamePlan()
	}
	return nil
}
