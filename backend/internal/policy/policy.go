// Package policy compiles deployment-controlled Starlark and executes one
// policy window at a time. Returned edits and plans still require the gateway's
// protocol, routing, and authorization checks.
package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"
)

type Window string

const (
	PrepareRequest  Window = "prepare_request"
	ResponseHeaders Window = "response_headers"
	ResponseBody    Window = "response_body"
	ResponseFrame   Window = "response_frame"
	AttemptResult   Window = "attempt_result"
)

var windows = [...]Window{PrepareRequest, ResponseHeaders, ResponseBody, ResponseFrame, AttemptResult}

const maxSourceBytes = 128 << 10

type UnitBudget struct {
	Steps       uint64
	InputBytes  int
	OutputBytes int
	WallTime    time.Duration
}

func DefaultUnitBudget() *UnitBudget {
	return &UnitBudget{
		Steps:       400_000,
		InputBytes:  1 << 20,
		OutputBytes: 1 << 20,
		WallTime:    500 * time.Millisecond,
	}
}

type Limits struct {
	Steps            uint64
	InputBytes       int
	OutputBytes      int
	WallTime         time.Duration
	MaxContinueDelay time.Duration
	Unit             *UnitBudget
}

func (l Limits) defaults() Limits {
	if l.Steps == 0 {
		l.Steps = 100_000
	}
	if l.InputBytes == 0 {
		l.InputBytes = 256 << 10
	}
	if l.OutputBytes == 0 {
		l.OutputBytes = 256 << 10
	}
	if l.WallTime == 0 {
		l.WallTime = 250 * time.Millisecond
	}
	if l.MaxContinueDelay == 0 {
		l.MaxContinueDelay = 30 * time.Second
	}
	return l
}

type Input struct {
	// Facts must contain only approved business data. The host copies it into
	// read-only values before execution. Body and ReplayBody fetch the current
	// entity and the pre-target request for a possible next attempt respectively.
	Facts      map[string]any
	Headers    http.Header
	Query      url.Values
	Body       func(context.Context) ([]byte, error)
	ReplayBody func(context.Context) ([]byte, error)
	FinalBody  func(context.Context) ([]byte, error)
	// PreviousFailure and PreviousBody describe the preceding actual attempt.
	// Callers supply only authorized failure facts and redacted business data.
	PreviousFailure map[string]any
	PreviousBody    func(context.Context) ([]byte, error)
	// Continue is the proposal already accumulated in the current decision.
	Continue        *ContinuePlan
	ProtectedHeader func(string) bool
	ProtectedQuery  func(string) bool
	MemoryEnabled   bool
	Memory          json.RawMessage
	TargetMemory    json.RawMessage
	PendingMemory   *MemoryProposal
	RuntimeHealth   *RuntimeHealthView
}

type RuntimeHealthView struct {
	ErrorRate      float64
	SmoothedTTFBMs *int64
	TokensPerSec   *float64
	InFlight       int
	Tier           string
	Cooldown       bool
	Suspended      bool
	SampleCount    int
}

type IsolateAction struct {
	Scope      string
	Mode       string
	DurationMs int64
	Reason     string
}

type BodyEdit struct {
	Bytes     []byte
	Drop      bool
	FrameData bool
}

type ContinueAction string

const (
	Stop      ContinueAction = "stop"
	RetrySame ContinueAction = "retry_same"
	Reselect  ContinueAction = "reselect"
)

type ContinuePlan struct {
	Action ContinueAction
	Delay  time.Duration
}

type BufferRequest struct {
	MaxBytes         int
	AllowPassthrough bool
}

// A proposal contains policy data. It grants no write, delivery, or retry
// authority until the gateway has associated it with actual attempt evidence.
type MemoryProposal struct {
	Action          string
	Scope           string
	Evidence        string
	RequireDelivery bool
	Data            json.RawMessage
}

type Result struct {
	// Each header or query edit replaces all values. A nil list deletes the field.
	Headers         map[string][]string
	Query           map[string][]string
	Body            *BodyEdit
	Model           *string
	Continue        *ContinuePlan
	Buffer          *BufferRequest
	Repair          *BodyEdit
	Memory          *MemoryProposal
	ConfirmMemory   *bool
	UseTargetMemory bool
	Isolate         *IsolateAction
}

var (
	ErrBudget      = errors.New("policy execution budget exhausted")
	ErrUnitBudget  = fmt.Errorf("%w: execution unit budget exhausted", ErrBudget)
	ErrInput       = errors.New("invalid policy input")
	ErrOutput      = errors.New("invalid policy result")
	ErrViewUnknown = errors.New("policy body view unavailable")
)

type Error struct {
	Phase    string
	Message  string
	Filename string
	Line     int
	Column   int
	Cause    error
}

func (e *Error) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s:%d:%d: %s", e.Filename, e.Line, e.Column, e.Message)
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Cause }

// DiagnosticText is for an explicitly enabled diagnostic sink. It can
// include application data and must not be used for routine error reporting.
func (e *Error) DiagnosticText() string {
	var evaluation *starlark.EvalError
	if errors.As(e.Cause, &evaluation) {
		return shortError(evaluation.Msg)
	}
	return e.Message
}

type Program struct {
	code  *starlark.Program
	hooks map[Window]syntax.Position
}

func Compile(filename, source string) (*Program, error) {
	if filename == "" {
		filename = "policy.star"
	}
	if len(source) > maxSourceBytes || !utf8.ValidString(source) {
		return nil, &Error{Phase: "compile", Filename: filename, Message: "source exceeds the size limit or is not UTF-8"}
	}
	_, code, err := starlark.SourceProgramOptions(&syntax.FileOptions{}, filename, source, func(string) bool { return false })
	if err != nil {
		return nil, compileError(filename, err)
	}
	if code.NumLoads() != 0 {
		_, position := code.Load(0)
		return nil, positionedError("compile", position, "load is unavailable in policy source", nil)
	}

	ctx, cancel := context.WithTimeout(context.Background(), Limits{}.defaults().WallTime)
	defer cancel()
	thread := executionThread("compile", Limits{}.defaults())
	stop := context.AfterFunc(ctx, func() { thread.Cancel("context ended") })
	defer stop()
	globals, err := code.Init(thread, nil)
	if err != nil {
		return nil, compileError(filename, executionCause(context.Background(), ctx, thread, err, false, false))
	}
	if err := ctx.Err(); err != nil {
		return nil, compileError(filename, err)
	}

	hooks := make(map[Window]syntax.Position)
	for _, window := range windows {
		value, exists := globals[string(window)]
		if !exists {
			continue
		}
		fn, ok := value.(*starlark.Function)
		if !ok {
			return nil, &Error{Phase: "compile", Filename: filename, Message: string(window) + " must be a function accepting one context"}
		}
		if fn.NumParams() != 1 || fn.ParamDefault(0) != nil || fn.HasVarargs() || fn.HasKwargs() {
			return nil, positionedError("compile", fn.Position(), string(window)+" must accept one required context argument", nil)
		}
		hooks[window] = fn.Position()
	}
	if len(hooks) == 0 {
		return nil, &Error{Phase: "compile", Filename: filename, Message: "policy source must define a supported hook"}
	}
	return &Program{code: code, hooks: hooks}, nil
}

func (p *Program) Has(window Window) bool {
	if p == nil {
		return false
	}
	_, ok := p.hooks[window]
	return ok
}

func (p *Program) Hooks() []Window {
	if p == nil || len(p.hooks) == 0 {
		return nil
	}
	defined := make([]Window, 0, len(p.hooks))
	for _, window := range windows {
		if _, ok := p.hooks[window]; ok {
			defined = append(defined, window)
		}
	}
	return defined
}

func (p *Program) Run(ctx context.Context, window Window, input Input, limits Limits) (Result, error) {
	if !p.Has(window) {
		return Result{}, nil
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	limits = limits.defaults()
	if limits.InputBytes < 1 || limits.OutputBytes < 1 || limits.WallTime < 0 || limits.MaxContinueDelay < 0 {
		return Result{}, fmt.Errorf("%w: invalid limits", ErrBudget)
	}
	eff := limits
	unit := limits.Unit
	var cappedSteps, cappedInput, cappedOutput, cappedWall bool
	if unit != nil {
		if unit.Steps == 0 || unit.InputBytes <= 0 || unit.OutputBytes <= 0 || unit.WallTime <= 0 {
			return Result{}, positionedError("budget", p.hooks[window], ErrUnitBudget.Error(), ErrUnitBudget)
		}
		if unit.Steps < eff.Steps {
			eff.Steps = unit.Steps
			cappedSteps = true
		}
		if unit.InputBytes < eff.InputBytes {
			eff.InputBytes = unit.InputBytes
			cappedInput = true
		}
		if unit.OutputBytes < eff.OutputBytes {
			eff.OutputBytes = unit.OutputBytes
			cappedOutput = true
		}
		if unit.WallTime < eff.WallTime {
			eff.WallTime = unit.WallTime
			cappedWall = true
		}
	}
	started := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, eff.WallTime)
	defer cancel()
	thread := executionThread(string(window), eff)
	stop := context.AfterFunc(runCtx, func() { thread.Cancel("context ended") })
	defer stop()

	inputBudget := byteBudget{remaining: eff.InputBytes, singleLimit: limits.InputBytes, unitCapped: cappedInput}
	if unit != nil {
		defer func() {
			usedSteps := thread.ExecutionSteps()
			if usedSteps >= unit.Steps {
				unit.Steps = 0
			} else {
				unit.Steps -= usedSteps
			}
			usedInput := eff.InputBytes - inputBudget.remaining
			if usedInput >= unit.InputBytes {
				unit.InputBytes = 0
			} else if usedInput > 0 {
				unit.InputBytes -= usedInput
			}
			elapsed := time.Since(started)
			if elapsed >= unit.WallTime {
				unit.WallTime = 0
			} else if elapsed > 0 {
				unit.WallTime -= elapsed
			}
		}()
	}

	windowInput, err := makeContext(runCtx, window, input, &inputBudget)
	if err != nil {
		if errors.Is(err, ErrUnitBudget) && unit != nil {
			unit.InputBytes = 0
		}
		return Result{}, positionedError("input", p.hooks[window], err.Error(), err)
	}
	globals, err := p.code.Init(thread, nil)
	if err != nil {
		return Result{}, runtimeError(p.hooks[window], ctx, runCtx, thread, err, cappedSteps, cappedWall)
	}
	value, err := starlark.Call(thread, globals[string(window)], starlark.Tuple{windowInput}, nil)
	if err != nil {
		return Result{}, runtimeError(p.hooks[window], ctx, runCtx, thread, err, cappedSteps, cappedWall)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if runCtx.Err() != nil {
		cause := ErrBudget
		if cappedWall {
			cause = ErrUnitBudget
		}
		return Result{}, positionedError("execute", p.hooks[window], cause.Error(), cause)
	}
	result, outputSpent, err := readResult(window, input, eff, limits.InputBytes, cappedOutput, value)
	if unit != nil {
		if outputSpent >= unit.OutputBytes {
			unit.OutputBytes = 0
		} else if outputSpent > 0 {
			unit.OutputBytes -= outputSpent
		}
	}
	if err != nil {
		if errors.Is(err, ErrUnitBudget) && unit != nil {
			unit.OutputBytes = 0
		}
		return Result{}, positionedError("result", p.hooks[window], err.Error(), err)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if runCtx.Err() != nil {
		cause := ErrBudget
		if cappedWall {
			cause = ErrUnitBudget
		}
		return Result{}, positionedError("execute", p.hooks[window], cause.Error(), cause)
	}
	return result, nil
}

func executionThread(name string, limits Limits) *starlark.Thread {
	thread := &starlark.Thread{
		Name:  name,
		Print: func(*starlark.Thread, string) {},
	}
	thread.SetMaxExecutionSteps(limits.Steps)
	thread.SetLocal("max_steps", limits.Steps)
	return thread
}

func compileError(filename string, err error) *Error {
	var syntaxError syntax.Error
	var resolutionError resolve.Error
	var resolutionErrors resolve.ErrorList
	var evalError *starlark.EvalError
	switch {
	case errors.As(err, &syntaxError):
		return positionedError("compile", syntaxError.Pos, syntaxError.Msg, nil)
	case errors.As(err, &resolutionError):
		return positionedError("compile", resolutionError.Pos, resolutionError.Msg, nil)
	case errors.As(err, &resolutionErrors) && len(resolutionErrors) != 0:
		return positionedError("compile", resolutionErrors[0].Pos, resolutionErrors[0].Msg, nil)
	case errors.As(err, &evalError):
		return positionedError("compile", framePosition(evalError, syntax.Position{}), evalError.Msg, nil)
	default:
		return &Error{Phase: "compile", Filename: filename, Message: shortError(err.Error()), Cause: err}
	}
}

func executionCause(parentCtx, runCtx context.Context, thread *starlark.Thread, err error, cappedSteps, cappedWall bool) error {
	if parentCtx.Err() != nil {
		return parentCtx.Err()
	}
	if runCtx.Err() != nil {
		if cappedWall {
			return ErrUnitBudget
		}
		return ErrBudget
	}
	if thread.ExecutionSteps() >= thread.Local("max_steps").(uint64) {
		if cappedSteps {
			return ErrUnitBudget
		}
		return ErrBudget
	}
	if errors.Is(err, ErrUnitBudget) {
		return ErrUnitBudget
	}
	if errors.Is(err, ErrBudget) {
		return ErrBudget
	}
	return err
}

func runtimeError(position syntax.Position, parentCtx, runCtx context.Context, thread *starlark.Thread, err error, cappedSteps, cappedWall bool) *Error {
	cause := executionCause(parentCtx, runCtx, thread, err, cappedSteps, cappedWall)
	message := "script evaluation failed"
	if cause != err {
		message = cause.Error()
	}
	var evaluation *starlark.EvalError
	if errors.As(err, &evaluation) {
		position = framePosition(evaluation, position)
	}
	return positionedError("execute", position, message, cause)
}

func framePosition(err *starlark.EvalError, fallback syntax.Position) syntax.Position {
	for i := len(err.CallStack) - 1; i >= 0; i-- {
		if position := err.CallStack[i].Pos; position.Line > 0 {
			return position
		}
	}
	return fallback
}

func positionedError(phase string, pos syntax.Position, message string, cause error) *Error {
	return &Error{
		Phase: phase, Message: shortError(message), Filename: pos.Filename(),
		Line: int(pos.Line), Column: int(pos.Col), Cause: cause,
	}
}

func shortError(text string) string {
	const max = 256
	if len(text) <= max {
		return text
	}
	end := max
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "…"
}

func makeContext(ctx context.Context, window Window, input Input, budget *byteBudget) (starlark.Value, error) {
	facts, err := goValue(input.Facts, budget, 0)
	if err != nil {
		return nil, err
	}
	values := starlark.StringDict{"facts": facts, "window": starlark.String(window)}
	previousFailure, err := goValue(nil, budget, 0)
	if input.PreviousFailure != nil {
		previousFailure, err = goValue(input.PreviousFailure, budget, 0)
	}
	if err != nil {
		return nil, err
	}
	values["previous_failure"] = previousFailure
	values["previous_text"], values["previous_json"] = bodyViews(ctx, input.PreviousBody, budget, false)
	runtimeHealth, err := runtimeHealthValue(input.RuntimeHealth, budget)
	if err != nil {
		return nil, err
	}
	values["runtime_health"] = runtimeHealth
	headers, err := goValue(visibleFields(input.Headers, input.ProtectedHeader, true), budget, 0)
	if err != nil {
		return nil, err
	}
	values["headers"] = headers
	if window == PrepareRequest {
		query, err := goValue(visibleFields(input.Query, input.ProtectedQuery, false), budget, 0)
		if err != nil {
			return nil, err
		}
		values["query"] = query
	}
	switch window {
	case PrepareRequest, ResponseBody, ResponseFrame:
		values["text"], values["json"] = bodyViews(ctx, input.Body, budget, window == ResponseFrame)
	case AttemptResult:
		values["text"], values["json"] = bodyViews(ctx, input.Body, budget, false)
	}
	if window != PrepareRequest {
		values["replay_text"], values["replay_json"] = bodyViews(ctx, input.ReplayBody, budget, false)
		values["final_text"], values["final_json"] = bodyViews(ctx, input.FinalBody, budget, false)
		values["continue_plan"] = starlark.None
		if input.Continue != nil {
			plan, err := goValue(map[string]any{
				"action": string(input.Continue.Action), "delay_ms": int64(input.Continue.Delay / time.Millisecond),
			}, budget, 0)
			if err != nil {
				return nil, err
			}
			values["continue_plan"] = plan
		}
	}
	if input.MemoryEnabled {
		if err := memoryContext(values, input, budget); err != nil {
			return nil, err
		}
	}
	value := starlarkstruct.FromStringDict(starlark.String("policy_context"), values)
	value.Freeze()
	return value, nil
}
