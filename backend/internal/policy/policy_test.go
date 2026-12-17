package policy

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func compileTest(t *testing.T, lines ...string) *Program {
	t.Helper()
	program, err := Compile("test.star", strings.Join(lines, "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return program
}

func TestCompileReportsPositionAndRejectsExternalCapabilities(t *testing.T) {
	scripts := []string{
		"def prepare_request(ctx)\n  return None\n",
		"def prepare_request(ctx, other):\n  return None\n",
		"load(\"external.star\", \"remote\")\ndef prepare_request(ctx):\n  return remote(ctx)\n",
		"def prepare_request(ctx):\n  return open(\"file\")\n",
		"def prepare_request(ctx):\n  return network.get(\"example\")\n",
	}
	for _, source := range scripts {
		_, err := Compile("accepted-source.star", source)
		var policyError *Error
		if !errors.As(err, &policyError) || policyError.Phase != "compile" ||
			policyError.Line < 1 || policyError.Column < 1 || policyError.Filename != "accepted-source.star" {
			t.Fatalf("%q returned %v, want source position", source, err)
		}
	}
}

func TestPrepareUsesApprovedMultiValuesWithoutLoadingBody(t *testing.T) {
	program := compileTest(t,
		"def prepare_request(ctx):",
		"  if 'authorization' in ctx.headers or 'custom-secret' in ctx.headers or 'key' in ctx.query:",
		"    fail('unexpected material')",
		"  return {'headers': {'x-business': list(ctx.headers['x-business']) + ['third']},",
		"          'query': {'model_hint': list(ctx.query['model_hint'])}}",
	)
	got, err := program.Run(context.Background(), PrepareRequest, Input{
		Facts: map[string]any{"attempt": int64(1)},
		Headers: http.Header{
			"Authorization": {"hidden"},
			"Custom-Secret": {"hidden"},
			"X-Business":    {"first", "second"},
		},
		Query:           url.Values{"key": {"hidden"}, "model_hint": {"a", "b"}},
		ProtectedHeader: func(name string) bool { return name == "custom-secret" },
		Body: func(context.Context) ([]byte, error) {
			t.Fatal("loading a header-only request body")
			return nil, nil
		},
	}, Limits{})
	if err != nil || !reflect.DeepEqual(got.Headers["X-Business"], []string{"first", "second", "third"}) ||
		!reflect.DeepEqual(got.Query["model_hint"], []string{"a", "b"}) || got.Body != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	if program.Has(ResponseBody) {
		t.Fatal("a missing hook was reported")
	}
}

func TestBodyViewsKeepExactNumbersAndOfferExplicitFallback(t *testing.T) {
	program := compileTest(t,
		"def prepare_request(ctx):",
		"  data, err = ctx.json()",
		"  if err != None:",
		"    text, text_error = ctx.text()",
		"    if text_error != None:",
		"      fail(text_error)",
		"    return {'body': {'text': text}}",
		"  data['added'] = True",
		"  return {'body': {'json': data}}",
	)
	cases := map[string]string{
		"{\"n\":0.1000000000000000055511151231257827021181583404541015625}": "{\"n\":0.1000000000000000055511151231257827021181583404541015625,\"added\":true}",
		"{\"n\":9007199254740997,\"fraction\":0.25}":                        "{\"n\":9007199254740997,\"fraction\":0.25,\"added\":true}",
		"{\"n\":0.1}":             "{\"n\":0.1}",
		"{\"x\":1,\"\\u0078\":2}": "{\"x\":1,\"\\u0078\":2}",
		"{\"x\":\"\\ud800\"}":     "{\"x\":\"\\ud800\"}",
	}
	for source, want := range cases {
		calls := 0
		got, err := program.Run(context.Background(), PrepareRequest, Input{
			Body: func(context.Context) ([]byte, error) { calls++; return []byte(source), nil },
		}, Limits{})
		if err != nil || got.Body == nil || string(got.Body.Bytes) != want || calls != 1 {
			t.Fatalf("%q got %+v, calls=%d, error=%v", source, got.Body, calls, err)
		}
	}
}

func TestWindowResultIsAtomic(t *testing.T) {
	program := compileTest(t,
		"def prepare_request(ctx):",
		"  return {'headers': {'x-business': ['value']}, 'query': {'key': ['forbidden']}}",
		"def response_headers(ctx):",
		"  return {'body': {'text': 'early'}}",
		"def response_frame(ctx):",
		"  return {'body': {'text': 'data: one\\n\\ndata: two\\n\\n'}}",
	)
	for _, window := range []Window{PrepareRequest, ResponseHeaders, ResponseFrame} {
		got, err := program.Run(context.Background(), window, Input{}, Limits{})
		if !errors.Is(err, ErrOutput) || !reflect.DeepEqual(got, Result{}) {
			t.Fatalf("%s returned %+v, %v, want no edits", window, got, err)
		}
	}
}

func TestResponseFrameAndReplayUseIndependentViews(t *testing.T) {
	program := compileTest(t,
		"def response_frame(ctx):",
		"  data, err = ctx.json()",
		"  if err != None:",
		"    return None",
		"  replay, replay_err = ctx.replay_json()",
		"  if replay_err != None:",
		"    fail(replay_err)",
		"  final, final_err = ctx.final_json()",
		"  if final_err != None or final['model'] == replay['model']:",
		"    fail('final outbound body is separate from replay input')",
		"  replay['repaired'] = data['failure']",
		"  return {'body': {'json': {'fixed': True}}, 'repair': {'json': replay},",
		"          'continue': {'action': 'retry_same', 'delay_ms': 25}}",
	)
	raw := []byte("event: test\r\nid: n1\r\ndata: {\"failure\":\r\ndata: true}\r\n\r\n")
	got, err := program.Run(context.Background(), ResponseFrame, Input{
		Body:       func(context.Context) ([]byte, error) { return raw, nil },
		ReplayBody: func(context.Context) ([]byte, error) { return []byte("{\"model\":\"original\"}"), nil },
		FinalBody:  func(context.Context) ([]byte, error) { return []byte("{\"model\":\"mapped\"}"), nil },
	}, Limits{})
	if err != nil || got.Continue == nil || *got.Continue != (ContinuePlan{Action: RetrySame, Delay: 25 * time.Millisecond}) ||
		got.Repair == nil || string(got.Repair.Bytes) != "{\"model\":\"original\",\"repaired\":true}" {
		t.Fatalf("got %+v, %v", got, err)
	}
	frame, err := ApplyFrameEdit(raw, got.Body, 100)
	if err != nil || string(frame) != "event: test\nid: n1\ndata: {\"fixed\":true}\n\n" {
		t.Fatalf("unexpected output frame %q, %v", frame, err)
	}
	if _, err := MergeContinue(got.Continue, &ContinuePlan{Action: RetrySame, Delay: time.Second}); !errors.Is(err, ErrOutput) {
		t.Fatalf("conflicting proposal: got %v", err)
	}
}

func TestStepOutputAndCancellationBudgets(t *testing.T) {
	program := compileTest(t,
		"def prepare_request(ctx):",
		"  n = 0",
		"  for i in range(1000000000):",
		"    n += 1",
		"  return None",
		"def response_body(ctx):",
		"  return {'body': {'text': 'x' * 200}}",
	)
	if result, err := program.Run(context.Background(), PrepareRequest, Input{}, Limits{Steps: 100}); !errors.Is(err, ErrBudget) || !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("step limit: got %+v, %v", result, err)
	}
	if result, err := program.Run(context.Background(), ResponseBody, Input{}, Limits{OutputBytes: 100}); !errors.Is(err, ErrBudget) || !reflect.DeepEqual(result, Result{}) {
		t.Fatalf("output limit: got %+v, %v", result, err)
	}

	waitForCancel := compileTest(t,
		"def prepare_request(ctx):",
		"  text, err = ctx.text()",
		"  return {'body': {'text': 'late'}}",
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	done := make(chan error, 1)
	loaderExited := make(chan struct{})
	go func() {
		_, err := waitForCancel.Run(ctx, PrepareRequest, Input{
			Body: func(ctx context.Context) ([]byte, error) {
				close(started)
				<-ctx.Done()
				close(loaderExited)
				return nil, ctx.Err()
			},
		}, Limits{WallTime: time.Second})
		done <- err
	}()
	select {
	case <-started:
		cancel()
	case <-time.After(time.Second):
		t.Fatal("body loader did not start")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled hook returned %v", err)
		}
		select {
		case <-loaderExited:
		default:
			t.Fatal("hook returned before its loader exited")
		}
	case <-time.After(time.Second):
		t.Fatal("hook failed to exit")
	}
}

func TestRunHasFreshGlobalsAndReadOnlyFacts(t *testing.T) {
	program := compileTest(t,
		"shared = []",
		"def prepare_request(ctx):",
		"  shared.append('x')",
		"  return {'body': {'json': {'calls': len(shared)}}}",
		"def response_body(ctx):",
		"  ctx.facts['status'] = 403",
		"  return None",
	)
	for range 2 {
		got, err := program.Run(context.Background(), PrepareRequest, Input{}, Limits{})
		if err != nil || got.Body == nil || string(got.Body.Bytes) != "{\"calls\":1}" {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
	facts := map[string]any{"status": 200}
	got, err := program.Run(context.Background(), ResponseBody, Input{Facts: facts}, Limits{})
	if err == nil || !reflect.DeepEqual(got, Result{}) || facts["status"] != 200 {
		t.Fatalf("invalid fact edit gave %+v, %v", got, err)
	}
}

func TestRecoveryMemoryRequiresExplicitEnableAndAnExistingProposal(t *testing.T) {
	program := compileTest(t,
		"def prepare_request(ctx):",
		"  return {'memory': {'action': 'write', 'scope': 'target', 'evidence': 'original', 'data': {'seen': ctx.target_memory}}, 'use_target_memory': True}",
		"def attempt_result(ctx):",
		"  return {'confirm_memory': ctx.pending_memory['data']['seen'] == 7}",
	)
	got, err := program.Run(context.Background(), PrepareRequest, Input{MemoryEnabled: true, TargetMemory: []byte("7")}, Limits{})
	if err != nil || !got.UseTargetMemory || got.Memory == nil || string(got.Memory.Data) != "{\"seen\":7}" {
		t.Fatalf("got %+v, %v", got, err)
	}
	receipt, err := program.Run(context.Background(), AttemptResult, Input{MemoryEnabled: true, PendingMemory: got.Memory}, Limits{})
	if err != nil || receipt.ConfirmMemory == nil || !*receipt.ConfirmMemory {
		t.Fatalf("got %+v, %v", receipt, err)
	}
	if _, err := program.Run(context.Background(), PrepareRequest, Input{}, Limits{}); err == nil {
		t.Fatal("memory action ran without an enabled attachment")
	}
}

func TestRuntimeErrorKeepsOptInTextSeparate(t *testing.T) {
	program := compileTest(t, "def prepare_request(ctx):", "  fail('bounded private diagnostic')")
	_, err := program.Run(context.Background(), PrepareRequest, Input{}, Limits{})
	var failure *Error
	if !errors.As(err, &failure) || strings.Contains(failure.Message, "private diagnostic") ||
		!strings.Contains(failure.DiagnosticText(), "private diagnostic") {
		t.Fatalf("unexpected diagnostic classification: %v", err)
	}
}

func TestPreviousFailureAndAccumulatedContinueAreIndependentReadOnlyContext(t *testing.T) {
	program := compileTest(t,
		"def prepare_request(ctx):",
		"  if ctx.previous_failure == None:",
		"    return None",
		"  previous, err = ctx.previous_json()",
		"  if err != None:",
		"    fail(err)",
		"  return {'headers': {'X-Previous': [str(ctx.previous_failure['status']), previous['model']]}}",
		"def response_frame(ctx):",
		"  if ctx.continue_plan['action'] == 'retry_same' and ctx.continue_plan['delay_ms'] == 25:",
		"    return None",
		"  fail('missing continuation')",
		"def attempt_result(ctx):",
		"  ctx.continue_plan['action'] = 'stop'",
		"  return None",
	)
	if _, err := program.Run(context.Background(), PrepareRequest, Input{}, Limits{}); err != nil {
		t.Fatalf("first preparation: %v", err)
	}
	input := Input{
		PreviousFailure: map[string]any{"status": 429},
		PreviousBody:    func(context.Context) ([]byte, error) { return []byte("{\"model\":\"old\"}"), nil },
		Continue:        &ContinuePlan{Action: RetrySame, Delay: 25 * time.Millisecond},
	}
	got, err := program.Run(context.Background(), PrepareRequest, input, Limits{})
	if err != nil || !reflect.DeepEqual(got.Headers["X-Previous"], []string{"429", "old"}) {
		t.Fatalf("target preparation got %+v, %v", got, err)
	}
	if _, err := program.Run(context.Background(), ResponseFrame, input, Limits{}); err != nil {
		t.Fatalf("read current plan: %v", err)
	}
	if _, err := program.Run(context.Background(), AttemptResult, input, Limits{}); err == nil || input.Continue.Action != RetrySame {
		t.Fatalf("continuation should be immutable: plan=%+v, err=%v", input.Continue, err)
	}
}

func TestMaxContinueDelayDefaultAllows30sAndRejectsAbove(t *testing.T) {
	allow30s := compileTest(t,
		"def response_headers(ctx):",
		"  return {'continue': {'action': 'retry_same', 'delay_ms': 30000}}",
	)
	got, err := allow30s.Run(context.Background(), ResponseHeaders, Input{}, Limits{})
	if err != nil || got.Continue == nil || *got.Continue != (ContinuePlan{Action: RetrySame, Delay: 30 * time.Second}) {
		t.Fatalf("30000ms continue got %+v, %v", got, err)
	}

	rejectAbove := compileTest(t,
		"def response_headers(ctx):",
		"  return {'continue': {'action': 'retry_same', 'delay_ms': 30001}}",
	)
	if res, err := rejectAbove.Run(context.Background(), ResponseHeaders, Input{}, Limits{}); !errors.Is(err, ErrOutput) || !reflect.DeepEqual(res, Result{}) {
		t.Fatalf("30001ms continue got %+v, %v, want ErrOutput", res, err)
	}

	// Custom tighter limit is still respected.
	if _, err := allow30s.Run(context.Background(), ResponseHeaders, Input{}, Limits{MaxContinueDelay: 5 * time.Second}); !errors.Is(err, ErrOutput) {
		t.Fatalf("custom 5s MaxContinueDelay allowed 30000ms: %v", err)
	}
}

func TestHeadersReadOnlyInBodyFrameAndAttemptResultWindows(t *testing.T) {
	reader := compileTest(t,
		"def _check(ctx):",
		"  if 'authorization' in ctx.headers or 'set-cookie' in ctx.headers or 'x-api-key' in ctx.headers or 'x-custom-secret' in ctx.headers:",
		"    fail('protected header leaked')",
		"  if ctx.headers.get('retry-after') != ['12'] or ctx.headers.get('x-trace') != ['a', 'b']:",
		"    fail('unexpected headers: ' + str(ctx.headers))",
		"  return None",
		"def response_body(ctx):",
		"  return _check(ctx)",
		"def response_frame(ctx):",
		"  return _check(ctx)",
		"def attempt_result(ctx):",
		"  return _check(ctx)",
	)
	input := Input{
		Headers: http.Header{
			"Authorization":   {"Bearer secret"},
			"Set-Cookie":      {"sid=secret"},
			"X-Api-Key":       {"secret"},
			"X-Custom-Secret": {"secret"},
			"Retry-After":     {"12"},
			"X-Trace":         {"a", "b"},
		},
		ProtectedHeader: func(name string) bool { return name == "x-custom-secret" },
	}
	for _, w := range []Window{ResponseBody, ResponseFrame, AttemptResult} {
		if _, err := reader.Run(context.Background(), w, input, Limits{}); err != nil {
			t.Fatalf("window %s failed reading ctx.headers: %v", w, err)
		}
	}

	// Transport failure (nil Headers) exposes empty dict {}.
	emptyChecker := compileTest(t,
		"def attempt_result(ctx):",
		"  if ctx.headers != {}:",
		"    fail('expected empty headers dict, got ' + str(ctx.headers))",
		"  return None",
	)
	if _, err := emptyChecker.Run(context.Background(), AttemptResult, Input{}, Limits{}); err != nil {
		t.Fatalf("nil headers check failed: %v", err)
	}

	// Mutating ctx.headers fails at runtime in all three windows.
	mutator := compileTest(t,
		"def _mut(ctx):",
		"  ctx.headers['retry-after'] = ['0']",
		"  return None",
		"def response_body(ctx):",
		"  return _mut(ctx)",
		"def response_frame(ctx):",
		"  return _mut(ctx)",
		"def attempt_result(ctx):",
		"  return _mut(ctx)",
	)
	for _, w := range []Window{ResponseBody, ResponseFrame, AttemptResult} {
		if _, err := mutator.Run(context.Background(), w, input, Limits{}); err == nil {
			t.Fatalf("window %s allowed mutating ctx.headers", w)
		}
	}

	// Returning header edits is still forbidden in response_body, response_frame, and attempt_result.
	editor := compileTest(t,
		"def response_body(ctx):",
		"  return {'headers': {'X-Edit': ['1']}}",
		"def response_frame(ctx):",
		"  return {'headers': {'X-Edit': ['1']}}",
		"def attempt_result(ctx):",
		"  return {'headers': {'X-Edit': ['1']}}",
	)
	for _, w := range []Window{ResponseBody, ResponseFrame, AttemptResult} {
		if got, err := editor.Run(context.Background(), w, input, Limits{}); !errors.Is(err, ErrOutput) || !reflect.DeepEqual(got, Result{}) {
			t.Fatalf("window %s returned %+v, %v, want ErrOutput", w, got, err)
		}
	}
}
