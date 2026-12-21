package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/policy"
)

const (
	policyUsage      = "Usage: relay-leaf policy check [--json] <FILE|-> | relay-leaf policy test <FILE|-> --window WINDOW [--input FILE|-] [--memory-enabled]"
	policyCheckUsage = "Usage: relay-leaf policy check [--json] <FILE|->"
	policyTestUsage  = "Usage: relay-leaf policy test <FILE|-> --window WINDOW [--input FILE|-] [--memory-enabled]"
	stdinDisplayName = "<stdin>"
)

type policyErrorOutput struct {
	Phase      string `json:"phase"`
	Kind       string `json:"kind"`
	Message    string `json:"message"`
	Diagnostic string `json:"diagnostic,omitempty"`
	Filename   string `json:"filename,omitempty"`
	Line       int    `json:"line,omitempty"`
	Column     int    `json:"column,omitempty"`
}

type policyCheckOutput struct {
	OK    bool               `json:"ok"`
	File  string             `json:"file"`
	Hooks []string           `json:"hooks,omitempty"`
	Error *policyErrorOutput `json:"error,omitempty"`
}

type policyUsageOutput struct {
	Steps       uint64  `json:"steps"`
	InputBytes  int     `json:"input_bytes"`
	OutputBytes int     `json:"output_bytes"`
	WallMs      float64 `json:"wall_ms"`
}

type policyBodyEditOutput struct {
	Kind      string          `json:"kind"`
	JSON      json.RawMessage `json:"json,omitempty"`
	Text      *string         `json:"text,omitempty"`
	FrameData bool            `json:"frame_data,omitempty"`
}

type policyContinueOutput struct {
	Action  string `json:"action"`
	DelayMs int64  `json:"delay_ms,omitempty"`
}

type policyBufferOutput struct {
	MaxBytes         int  `json:"max_bytes"`
	AllowPassthrough bool `json:"allow_passthrough"`
}

type policyIsolateOutput struct {
	Scope      string `json:"scope"`
	Mode       string `json:"mode"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	Reason     string `json:"reason"`
}

type policyMemoryProposalOutput struct {
	Action          string          `json:"action"`
	Scope           string          `json:"scope"`
	Evidence        string          `json:"evidence,omitempty"`
	RequireDelivery bool            `json:"require_delivery,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
}

type policyResultOutput struct {
	Headers         map[string]any              `json:"headers,omitempty"`
	Query           map[string]any              `json:"query,omitempty"`
	Body            *policyBodyEditOutput       `json:"body,omitempty"`
	Model           *string                     `json:"model,omitempty"`
	Continue        *policyContinueOutput       `json:"continue,omitempty"`
	Buffer          *policyBufferOutput         `json:"buffer,omitempty"`
	Repair          *policyBodyEditOutput       `json:"repair,omitempty"`
	Isolate         *policyIsolateOutput        `json:"isolate,omitempty"`
	Memory          *policyMemoryProposalOutput `json:"memory,omitempty"`
	ConfirmMemory   *bool                       `json:"confirm_memory,omitempty"`
	UseTargetMemory bool                        `json:"use_target_memory,omitempty"`
}

type policyTestOutput struct {
	OK          bool                `json:"ok"`
	File        string              `json:"file"`
	Window      string              `json:"window"`
	HookDefined *bool               `json:"hook_defined,omitempty"`
	Result      *policyResultOutput `json:"result,omitempty"`
	Usage       *policyUsageOutput  `json:"usage,omitempty"`
	Error       *policyErrorOutput  `json:"error,omitempty"`
}

type policyTestFixture struct {
	Facts            map[string]any           `json:"facts"`
	Headers          map[string]any           `json:"headers"`
	Query            map[string]any           `json:"query"`
	Body             json.RawMessage          `json:"body"`
	BodyText         *string                  `json:"body_text"`
	ReplayBody       json.RawMessage          `json:"replay_body"`
	ReplayBodyText   *string                  `json:"replay_body_text"`
	FinalBody        json.RawMessage          `json:"final_body"`
	FinalBodyText    *string                  `json:"final_body_text"`
	PreviousBody     json.RawMessage          `json:"previous_body"`
	PreviousBodyText *string                  `json:"previous_body_text"`
	PreviousFailure  map[string]any           `json:"previous_failure"`
	ContinuePlan     *fixtureContinuePlan     `json:"continue_plan"`
	RuntimeHealth    *fixtureRuntimeHealth    `json:"runtime_health"`
	MemoryEnabled    bool                     `json:"memory_enabled"`
	Memory           json.RawMessage          `json:"memory"`
	TargetMemory     json.RawMessage          `json:"target_memory"`
	PendingMemory    *fixturePendingMemory    `json:"pending_memory"`
}

type fixtureContinuePlan struct {
	Action  string `json:"action"`
	DelayMs int64  `json:"delay_ms"`
}

type fixtureRuntimeHealth struct {
	ErrorRate      float64  `json:"error_rate"`
	SmoothedTTFBMs *int64   `json:"smoothed_ttfb_ms"`
	TokensPerSec   *float64 `json:"tokens_per_sec"`
	InFlight       int      `json:"in_flight"`
	Tier           string   `json:"tier"`
	Cooldown       bool     `json:"cooldown"`
	Suspended      bool     `json:"suspended"`
	SampleCount    int      `json:"sample_count"`
}

type fixturePendingMemory struct {
	Action          string          `json:"action"`
	Scope           string          `json:"scope"`
	Evidence        string          `json:"evidence"`
	RequireDelivery bool            `json:"require_delivery"`
	Data            json.RawMessage `json:"data"`
}

func runPolicy(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, policyUsage)
		return 2
	}
	switch args[0] {
	case "check":
		return runPolicyCheck(args[1:], stdin, stdout, stderr)
	case "test":
		return runPolicyTest(ctx, args[1:], stdin, stdout, stderr)
	default:
		fmt.Fprintln(stderr, policyUsage)
		return 2
	}
}

func runPolicyCheck(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	jsonMode, fileArg, err := parsePolicyCheckArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n%s\n", err, policyCheckUsage)
		return 2
	}

	filename := displayFileName(fileArg)
	source, err := readSourceFile(fileArg, stdin)
	if err != nil {
		return writePolicyCheckError(jsonMode, filename, &policyErrorOutput{
			Phase:   "io",
			Kind:    "io",
			Message: err.Error(),
		}, err, stdout, stderr)
	}

	program, err := policy.Compile(filename, string(source))
	if err != nil {
		return writePolicyCheckError(jsonMode, filename, policyErrorToOutput(err, "compile"), err, stdout, stderr)
	}

	hooks := windowNames(program.Hooks())
	if jsonMode {
		if err := writeIndentedJSON(stdout, policyCheckOutput{
			OK:    true,
			File:  filename,
			Hooks: hooks,
		}); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if _, err := fmt.Fprintf(stdout, "ok (hooks: %s)\n", strings.Join(hooks, ", ")); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func writePolicyCheckError(jsonMode bool, filename string, errOut *policyErrorOutput, rawErr error, stdout, stderr io.Writer) int {
	if jsonMode {
		if err := writeIndentedJSON(stdout, policyCheckOutput{
			OK:    false,
			File:  filename,
			Error: errOut,
		}); err != nil {
			fmt.Fprintln(stderr, err)
		}
		return 1
	}
	fmt.Fprintln(stderr, rawErr)
	return 1
}

func runPolicyTest(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	opts, err := parsePolicyTestArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n%s\n", err, policyTestUsage)
		return 2
	}

	filename := displayFileName(opts.file)
	source, err := readSourceFile(opts.file, stdin)
	if err != nil {
		return writePolicyTestError(stdout, stderr, policyTestOutput{
			OK:     false,
			File:   filename,
			Window: string(opts.window),
			Error: &policyErrorOutput{
				Phase:   "io",
				Kind:    "io",
				Message: err.Error(),
			},
		})
	}

	program, err := policy.Compile(filename, string(source))
	if err != nil {
		return writePolicyTestError(stdout, stderr, policyTestOutput{
			OK:     false,
			File:   filename,
			Window: string(opts.window),
			Error:  policyErrorToOutput(err, "compile"),
		})
	}

	var fixture policyTestFixture
	if opts.inputFile != "" {
		rawFixture, err := readSourceFile(opts.inputFile, stdin)
		if err != nil {
			return writePolicyTestError(stdout, stderr, policyTestOutput{
				OK:     false,
				File:   filename,
				Window: string(opts.window),
				Error: &policyErrorOutput{
					Phase:   "io",
					Kind:    "io",
					Message: err.Error(),
				},
			})
		}
		fixture, err = decodeFixture(rawFixture)
		if err != nil {
			return writePolicyTestError(stdout, stderr, policyTestOutput{
				OK:     false,
				File:   filename,
				Window: string(opts.window),
				Error: &policyErrorOutput{
					Phase:   "input",
					Kind:    "input",
					Message: err.Error(),
				},
			})
		}
	}

	input, err := buildPolicyInput(fixture, opts.memoryEnabled)
	if err != nil {
		return writePolicyTestError(stdout, stderr, policyTestOutput{
			OK:     false,
			File:   filename,
			Window: string(opts.window),
			Error: &policyErrorOutput{
				Phase:   "input",
				Kind:    "input",
				Message: err.Error(),
			},
		})
	}

	hookDefined := program.Has(opts.window)
	unit := policy.DefaultUnitBudget()
	before := *unit
	started := time.Now()
	result, err := program.Run(ctx, opts.window, input, policy.Limits{Unit: unit})
	elapsed := time.Since(started)
	usageOut := &policyUsageOutput{
		Steps:       before.Steps - unit.Steps,
		InputBytes:  before.InputBytes - unit.InputBytes,
		OutputBytes: before.OutputBytes - unit.OutputBytes,
		WallMs:      roundWallMs(elapsed),
	}

	if err != nil {
		return writePolicyTestError(stdout, stderr, policyTestOutput{
			OK:          false,
			File:        filename,
			Window:      string(opts.window),
			HookDefined: &hookDefined,
			Usage:       usageOut,
			Error:       policyErrorToOutput(err, "execute"),
		})
	}

	resultOut := serializePolicyResult(result)
	if err := writeIndentedJSON(stdout, policyTestOutput{
		OK:          true,
		File:        filename,
		Window:      string(opts.window),
		HookDefined: &hookDefined,
		Result:      resultOut,
		Usage:       usageOut,
	}); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func writePolicyTestError(stdout, stderr io.Writer, out policyTestOutput) int {
	if err := writeIndentedJSON(stdout, out); err != nil {
		fmt.Fprintln(stderr, err)
	}
	return 1
}

type policyTestOptions struct {
	file          string
	window        policy.Window
	inputFile     string
	memoryEnabled bool
}

func parsePolicyCheckArgs(args []string) (jsonMode bool, file string, err error) {
	var positionals []string
	flagsDone := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !flagsDone && arg == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && isFlagToken(arg) {
			name, val, hasVal := splitFlagToken(arg)
			switch name {
			case "json":
				if hasVal {
					b, parseErr := strconv.ParseBool(val)
					if parseErr != nil {
						return false, "", fmt.Errorf("invalid boolean value %q for --json", val)
					}
					jsonMode = b
				} else {
					jsonMode = true
				}
			default:
				return false, "", fmt.Errorf("unknown flag: %s", arg)
			}
			continue
		}
		positionals = append(positionals, arg)
	}
	if len(positionals) == 0 {
		return false, "", errors.New("missing policy file")
	}
	if len(positionals) > 1 {
		return false, "", fmt.Errorf("unexpected argument: %s", positionals[1])
	}
	return jsonMode, positionals[0], nil
}

func parsePolicyTestArgs(args []string) (policyTestOptions, error) {
	var opts policyTestOptions
	var windowRaw string
	var positionals []string
	flagsDone := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !flagsDone && arg == "--" {
			flagsDone = true
			continue
		}
		if !flagsDone && isFlagToken(arg) {
			name, val, hasVal := splitFlagToken(arg)
			switch name {
			case "window":
				if !hasVal {
					if i+1 >= len(args) {
						return opts, errors.New("missing value for --window")
					}
					i++
					val = args[i]
				}
				windowRaw = val
			case "input":
				if !hasVal {
					if i+1 >= len(args) {
						return opts, errors.New("missing value for --input")
					}
					i++
					val = args[i]
				}
				if val == "" {
					return opts, errors.New("missing value for --input")
				}
				opts.inputFile = val
			case "memory-enabled":
				if hasVal {
					b, parseErr := strconv.ParseBool(val)
					if parseErr != nil {
						return opts, fmt.Errorf("invalid boolean value %q for --memory-enabled", val)
					}
					opts.memoryEnabled = b
				} else {
					opts.memoryEnabled = true
				}
			default:
				return opts, fmt.Errorf("unknown flag: %s", arg)
			}
			continue
		}
		positionals = append(positionals, arg)
	}

	if len(positionals) == 0 {
		return opts, errors.New("missing policy file")
	}
	if len(positionals) > 1 {
		return opts, fmt.Errorf("unexpected argument: %s", positionals[1])
	}
	opts.file = positionals[0]

	if windowRaw == "" {
		return opts, errors.New("missing required flag --window")
	}
	window, ok := parseWindow(windowRaw)
	if !ok {
		return opts, fmt.Errorf("invalid --window %q", windowRaw)
	}
	opts.window = window

	if opts.file == "-" && opts.inputFile == "-" {
		return opts, errors.New("cannot read both policy file and --input from stdin")
	}
	return opts, nil
}

func isFlagToken(arg string) bool {
	return len(arg) > 1 && arg[0] == '-'
}

func splitFlagToken(arg string) (name, value string, hasValue bool) {
	trimmed := strings.TrimPrefix(arg, "--")
	if len(trimmed) == len(arg) {
		trimmed = strings.TrimPrefix(arg, "-")
	}
	if idx := strings.IndexByte(trimmed, '='); idx >= 0 {
		return trimmed[:idx], trimmed[idx+1:], true
	}
	return trimmed, "", false
}

func parseWindow(raw string) (policy.Window, bool) {
	switch policy.Window(raw) {
	case policy.PrepareRequest, policy.ResponseHeaders, policy.ResponseBody, policy.ResponseFrame, policy.AttemptResult:
		return policy.Window(raw), true
	default:
		return "", false
	}
}

func displayFileName(path string) string {
	if path == "-" {
		return stdinDisplayName
	}
	return path
}

func readSourceFile(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		if stdin == nil {
			return nil, errors.New("standard input is unavailable")
		}
		return io.ReadAll(stdin)
	}
	return os.ReadFile(path)
}

func decodeFixture(raw []byte) (policyTestFixture, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return policyTestFixture{}, errors.New("invalid fixture JSON: top-level value must be a JSON object")
	}
	var fixture policyTestFixture
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fixture); err != nil {
		return policyTestFixture{}, fmt.Errorf("invalid fixture JSON: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return policyTestFixture{}, errors.New("invalid fixture JSON: trailing data after JSON object")
	}
	return fixture, nil
}

func buildPolicyInput(fixture policyTestFixture, cliMemoryEnabled bool) (policy.Input, error) {
	facts, err := normalizeFixtureMap(fixture.Facts)
	if err != nil {
		return policy.Input{}, fmt.Errorf("invalid fixture facts: %w", err)
	}
	previousFailure, err := normalizeFixtureMap(fixture.PreviousFailure)
	if err != nil {
		return policy.Input{}, fmt.Errorf("invalid fixture previous_failure: %w", err)
	}
	headers, err := parseStringMultiMap(fixture.Headers, "headers")
	if err != nil {
		return policy.Input{}, err
	}
	query, err := parseStringMultiMap(fixture.Query, "query")
	if err != nil {
		return policy.Input{}, err
	}
	bodyLoader, err := buildBodyLoader("body", fixture.Body, "body_text", fixture.BodyText)
	if err != nil {
		return policy.Input{}, err
	}
	replayLoader, err := buildBodyLoader("replay_body", fixture.ReplayBody, "replay_body_text", fixture.ReplayBodyText)
	if err != nil {
		return policy.Input{}, err
	}
	finalLoader, err := buildBodyLoader("final_body", fixture.FinalBody, "final_body_text", fixture.FinalBodyText)
	if err != nil {
		return policy.Input{}, err
	}
	previousLoader, err := buildBodyLoader("previous_body", fixture.PreviousBody, "previous_body_text", fixture.PreviousBodyText)
	if err != nil {
		return policy.Input{}, err
	}

	input := policy.Input{
		Facts:           facts,
		Headers:         http.Header(headers),
		Query:           url.Values(query),
		Body:            bodyLoader,
		ReplayBody:      replayLoader,
		FinalBody:       finalLoader,
		PreviousFailure: previousFailure,
		PreviousBody:    previousLoader,
		ProtectedHeader: gateway.ProtectedHeader,
		ProtectedQuery:  gateway.ProtectedQuery,
		MemoryEnabled:   fixture.MemoryEnabled || cliMemoryEnabled,
	}

	if fixture.ContinuePlan != nil {
		action := policy.ContinueAction(fixture.ContinuePlan.Action)
		switch action {
		case policy.Stop:
			if fixture.ContinuePlan.DelayMs != 0 {
				return policy.Input{}, errors.New("invalid fixture continue_plan: stop does not take a non-zero delay_ms")
			}
		case policy.RetrySame, policy.Reselect:
			if fixture.ContinuePlan.DelayMs < 0 {
				return policy.Input{}, errors.New("invalid fixture continue_plan: delay_ms must be non-negative")
			}
		default:
			return policy.Input{}, fmt.Errorf("invalid fixture continue_plan action %q", fixture.ContinuePlan.Action)
		}
		input.Continue = &policy.ContinuePlan{
			Action: action,
			Delay:  time.Duration(fixture.ContinuePlan.DelayMs) * time.Millisecond,
		}
	}
	if fixture.RuntimeHealth != nil {
		input.RuntimeHealth = &policy.RuntimeHealthView{
			ErrorRate:      fixture.RuntimeHealth.ErrorRate,
			SmoothedTTFBMs: fixture.RuntimeHealth.SmoothedTTFBMs,
			TokensPerSec:   fixture.RuntimeHealth.TokensPerSec,
			InFlight:       fixture.RuntimeHealth.InFlight,
			Tier:           fixture.RuntimeHealth.Tier,
			Cooldown:       fixture.RuntimeHealth.Cooldown,
			Suspended:      fixture.RuntimeHealth.Suspended,
			SampleCount:    fixture.RuntimeHealth.SampleCount,
		}
	}
	if trimmed := trimNonNullRaw(fixture.Memory); len(trimmed) > 0 {
		input.Memory = trimmed
	}
	if trimmed := trimNonNullRaw(fixture.TargetMemory); len(trimmed) > 0 {
		input.TargetMemory = trimmed
	}
	if fixture.PendingMemory != nil {
		input.PendingMemory = &policy.MemoryProposal{
			Action:          fixture.PendingMemory.Action,
			Scope:           fixture.PendingMemory.Scope,
			Evidence:        fixture.PendingMemory.Evidence,
			RequireDelivery: fixture.PendingMemory.RequireDelivery,
			Data:            trimNonNullRaw(fixture.PendingMemory.Data),
		}
	}
	return input, nil
}

func normalizeFixtureMap(m map[string]any) (map[string]any, error) {
	if m == nil {
		return nil, nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		normalized, err := normalizeFixtureValue(v)
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", k, err)
		}
		out[k] = normalized
	}
	return out, nil
}

func normalizeFixtureValue(v any) (any, error) {
	switch val := v.(type) {
	case nil, bool, string:
		return val, nil
	case json.Number:
		s := val.String()
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i, nil
			}
			if u, err := strconv.ParseUint(s, 10, 64); err == nil {
				return u, nil
			}
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("invalid number %q", s)
		}
		return f, nil
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			normalized, err := normalizeFixtureValue(item)
			if err != nil {
				return nil, err
			}
			out[i] = normalized
		}
		return out, nil
	case map[string]any:
		return normalizeFixtureMap(val)
	default:
		return nil, fmt.Errorf("unsupported JSON value type %T", v)
	}
}

func parseStringMultiMap(raw map[string]any, field string) (map[string][]string, error) {
	if raw == nil {
		return nil, nil
	}
	out := make(map[string][]string, len(raw))
	for k, v := range raw {
		switch typed := v.(type) {
		case string:
			out[k] = []string{typed}
		case []any:
			items := make([]string, len(typed))
			for i, elem := range typed {
				s, ok := elem.(string)
				if !ok {
					return nil, fmt.Errorf("fixture %s[%q][%d] must be a string", field, k, i)
				}
				items[i] = s
			}
			out[k] = items
		default:
			return nil, fmt.Errorf("fixture %s[%q] must be a string or list of strings", field, k)
		}
	}
	return out, nil
}

func buildBodyLoader(jsonField string, rawJSON json.RawMessage, textField string, rawText *string) (func(context.Context) ([]byte, error), error) {
	trimmedJSON := bytes.TrimSpace(rawJSON)
	hasJSON := len(trimmedJSON) > 0 && !bytes.Equal(trimmedJSON, []byte("null"))
	hasText := rawText != nil
	if hasJSON && hasText {
		return nil, fmt.Errorf("fixture cannot specify both %q and %q", jsonField, textField)
	}
	if hasJSON {
		data := bytes.Clone(trimmedJSON)
		return func(context.Context) ([]byte, error) { return data, nil }, nil
	}
	if hasText {
		data := []byte(*rawText)
		return func(context.Context) ([]byte, error) { return data, nil }, nil
	}
	return nil, nil
}

func trimNonNullRaw(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return bytes.Clone(trimmed)
}

func serializePolicyResult(result policy.Result) *policyResultOutput {
	out := &policyResultOutput{
		Model:           result.Model,
		ConfirmMemory:   result.ConfirmMemory,
		UseTargetMemory: result.UseTargetMemory,
	}
	if len(result.Headers) > 0 {
		out.Headers = serializeFieldEdits(result.Headers)
	}
	if len(result.Query) > 0 {
		out.Query = serializeFieldEdits(result.Query)
	}
	if result.Body != nil {
		out.Body = serializeBodyEdit(result.Body)
	}
	if result.Repair != nil {
		out.Repair = serializeBodyEdit(result.Repair)
	}
	if result.Continue != nil {
		out.Continue = &policyContinueOutput{
			Action:  string(result.Continue.Action),
			DelayMs: int64(result.Continue.Delay / time.Millisecond),
		}
	}
	if result.Buffer != nil {
		out.Buffer = &policyBufferOutput{
			MaxBytes:         result.Buffer.MaxBytes,
			AllowPassthrough: result.Buffer.AllowPassthrough,
		}
	}
	if result.Isolate != nil {
		out.Isolate = &policyIsolateOutput{
			Scope:      result.Isolate.Scope,
			Mode:       result.Isolate.Mode,
			DurationMs: result.Isolate.DurationMs,
			Reason:     result.Isolate.Reason,
		}
	}
	if result.Memory != nil {
		out.Memory = &policyMemoryProposalOutput{
			Action:          result.Memory.Action,
			Scope:           result.Memory.Scope,
			Evidence:        result.Memory.Evidence,
			RequireDelivery: result.Memory.RequireDelivery,
			Data:            result.Memory.Data,
		}
	}
	return out
}

func serializeFieldEdits(edits map[string][]string) map[string]any {
	out := make(map[string]any, len(edits))
	for k, v := range edits {
		if v == nil {
			out[k] = nil
		} else {
			out[k] = v
		}
	}
	return out
}

func serializeBodyEdit(edit *policy.BodyEdit) *policyBodyEditOutput {
	if edit.Drop {
		return &policyBodyEditOutput{Kind: "drop"}
	}
	trimmed := bytes.TrimSpace(edit.Bytes)
	if len(trimmed) > 0 && json.Valid(trimmed) {
		return &policyBodyEditOutput{
			Kind:      "json",
			JSON:      json.RawMessage(bytes.Clone(trimmed)),
			FrameData: edit.FrameData,
		}
	}
	text := string(edit.Bytes)
	return &policyBodyEditOutput{Kind: "text", Text: &text}
}

func policyErrorToOutput(err error, defaultPhase string) *policyErrorOutput {
	out := &policyErrorOutput{
		Phase:   defaultPhase,
		Kind:    classifyPolicyErrorKind(err, defaultPhase),
		Message: err.Error(),
	}
	var policyErr *policy.Error
	if errors.As(err, &policyErr) {
		if policyErr.Phase != "" {
			out.Phase = policyErr.Phase
		}
		out.Kind = classifyPolicyErrorKind(err, out.Phase)
		out.Message = policyErr.Message
		out.Filename = policyErr.Filename
		out.Line = policyErr.Line
		out.Column = policyErr.Column
		if diag := policyErr.DiagnosticText(); diag != "" && diag != policyErr.Message {
			out.Diagnostic = diag
		}
	}
	return out
}

func classifyPolicyErrorKind(err error, phase string) string {
	switch {
	case errors.Is(err, policy.ErrUnitBudget):
		return "unit_budget"
	case errors.Is(err, policy.ErrBudget):
		return "budget"
	case errors.Is(err, policy.ErrOutput):
		return "output"
	case errors.Is(err, policy.ErrInput):
		return "input"
	case errors.Is(err, policy.ErrViewUnknown):
		return "view_unknown"
	case phase == "compile":
		return "compile"
	case phase == "io":
		return "io"
	default:
		return "runtime"
	}
}

func windowNames(windows []policy.Window) []string {
	out := make([]string, len(windows))
	for i, w := range windows {
		out[i] = string(w)
	}
	return out
}

func roundWallMs(d time.Duration) float64 {
	return math.Round(float64(d.Microseconds())/10) / 100
}

func writeIndentedJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}
