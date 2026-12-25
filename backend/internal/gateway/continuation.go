package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
	"slices"
	"syscall"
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
	status      int
	streamError string
	category    string
	detail      string
	notSent     bool
}

func classifyTransportFailure(err error, connected, writeFailed, usesProxy bool) attemptFailure {
	detail := classifyTransportDetail(err, usesProxy, connected, writeFailed, "")
	var proxyAuthErr *proxyAuthError
	if errors.As(err, &proxyAuthErr) {
		return attemptFailure{category: "connect", detail: detail, notSent: true}
	}
	var networkError net.Error
	if usesProxy && !connected && !writeFailed {
		category := "connect"
		if errors.As(err, &networkError) && networkError.Timeout() {
			category = "timeout"
		}
		return attemptFailure{category: category, detail: detail, notSent: true}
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
	return attemptFailure{category: category, detail: detail, notSent: notSent}
}

func classifyTransportDetail(err error, usesProxy, connected, writeFailed bool, timeoutReason string) string {
	if timeoutReason != "" {
		return timeoutReason
	}
	if err == nil {
		return ""
	}
	var proxyAuthErr *proxyAuthError
	if errors.As(err, &proxyAuthErr) {
		return "proxy_auth"
	}
	var netErr net.Error
	isNetTimeout := errors.As(err, &netErr) && netErr.Timeout()
	if usesProxy && !connected && !writeFailed && !isNetTimeout {
		return "proxy_connect"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns"
	}
	if isTLSError(err) {
		return "tls"
	}
	if isNetTimeout {
		return "transport_timeout"
	}
	if isConnRefusedError(err) {
		return "connect_refused"
	}
	if isConnResetError(err) {
		return "connection_reset"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "eof"
	}
	return ""
}

func isTLSError(err error) bool {
	var unknownAuthErr x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthErr) {
		return true
	}
	var hostnameErr x509.HostnameError
	if errors.As(err, &hostnameErr) {
		return true
	}
	var certInvalidErr x509.CertificateInvalidError
	if errors.As(err, &certInvalidErr) {
		return true
	}
	var sysRootsErr x509.SystemRootsError
	if errors.As(err, &sysRootsErr) {
		return true
	}
	var recordHeaderErr tls.RecordHeaderError
	if errors.As(err, &recordHeaderErr) {
		return true
	}
	var alertErr tls.AlertError
	if errors.As(err, &alertErr) {
		return true
	}
	var certVerifyErr *tls.CertificateVerificationError
	return errors.As(err, &certVerifyErr)
}

func isConnRefusedError(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.Errno(10061))
}

func isConnResetError(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.Errno(10054))
}

type continuationContext struct {
	currentAttempts      func() int
	hasReselectCandidate func() bool
	currentBlock         func() (time.Duration, bool)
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

	var mode string
	var perTargetLimit int
	var delay time.Duration

	var matchedRule *database.RetryRule
	for i := range routing.RetryRules {
		rule := &routing.RetryRules[i]
		if failure.streamError != "" {
			if slices.Contains(rule.StreamErrors, failure.streamError) {
				matchedRule = rule
				break
			}
		} else if failure.status != 0 {
			if slices.Contains(rule.Statuses, failure.status) {
				matchedRule = rule
				break
			}
		} else {
			if slices.Contains(rule.TransportErrors, failure.category) {
				if !failure.notSent && !slices.Contains(routing.FailoverDuplicateTransportErrors, failure.category) {
					return nil
				}
				matchedRule = rule
				break
			}
		}
	}

	if matchedRule != nil {
		mode = matchedRule.Mode
		perTargetLimit = routing.EffectiveSameTargetMaxAttempts(*matchedRule)
		delay = time.Duration(routing.EffectiveSameTargetRetryDelayMs(*matchedRule)) * time.Millisecond
	} else {
		if failure.streamError != "" {
			if !slices.Contains(routing.FailoverStreamErrors, failure.streamError) {
				return nil
			}
		} else if failure.status != 0 {
			if !slices.Contains(routing.FailoverStatuses, failure.status) {
				return nil
			}
		} else {
			if !slices.Contains(routing.FailoverTransportErrors, failure.category) {
				return nil
			}
			if !failure.notSent && !slices.Contains(routing.FailoverDuplicateTransportErrors, failure.category) {
				return nil
			}
		}
		mode = routing.EffectiveRetryMode()
		if mode != database.RetryModeFailoverOnly {
			perTargetLimit = routing.PerTargetAttemptLimit()
			delay = time.Duration(routing.SameTargetRetryDelayMs) * time.Millisecond
		}
	}

	hasReselect := func() bool {
		return ctx.hasReselectCandidate != nil && ctx.hasReselectCandidate()
	}
	reselectPlan := func() *continuation {
		return &continuation{plan: policy.ContinuePlan{Action: policy.Reselect}, repair: decision.Repair, ready: time.Now()}
	}
	retrySamePlan := func() *continuation {
		return &continuation{
			plan:   policy.ContinuePlan{Action: policy.RetrySame, Delay: delay},
			repair: decision.Repair,
			ready:  time.Now().Add(delay),
		}
	}

	attempts := 0
	if ctx.currentAttempts != nil {
		attempts = ctx.currentAttempts()
	}
	var remaining time.Duration
	var suspended bool
	if ctx.currentBlock != nil {
		remaining, suspended = ctx.currentBlock()
	}
	canRetrySame := attempts < perTargetLimit && !suspended && remaining <= delay
	if failure.streamError != "" && delay <= 0 {
		canRetrySame = false
	}

	switch mode {
	case database.RetryModeFailoverOnly:
		if hasReselect() {
			return reselectPlan()
		}
		return nil
	case database.RetryModeSameTargetOnly:
		if canRetrySame {
			return retrySamePlan()
		}
		return nil
	case database.RetryModeSameTargetFirst:
		if canRetrySame {
			return retrySamePlan()
		}
		if hasReselect() {
			return reselectPlan()
		}
		return nil
	case database.RetryModeFailoverFirst:
		if hasReselect() {
			return reselectPlan()
		}
		if canRetrySame {
			return retrySamePlan()
		}
		return nil
	default:
		return nil
	}
}
