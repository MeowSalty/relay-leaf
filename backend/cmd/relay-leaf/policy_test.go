package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/policy"
)

func TestProgramHooksOrder(t *testing.T) {
	src := strings.Join([]string{
		"def attempt_result(ctx):",
		"  return None",
		"def response_headers(ctx):",
		"  return None",
		"def prepare_request(ctx):",
		"  return None",
	}, "\n") + "\n"
	program, err := policy.Compile("order.star", src)
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	want := []policy.Window{policy.PrepareRequest, policy.ResponseHeaders, policy.AttemptResult}
	if got := program.Hooks(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Hooks() = %v, want %v", got, want)
	}
	var nilProg *policy.Program
	if got := nilProg.Hooks(); got != nil {
		t.Fatalf("nil.Hooks() = %v, want nil", got)
	}
}

func TestPolicyCheckCLI(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "valid.star")
	validSrc := strings.Join([]string{
		"def response_headers(ctx):",
		"  return None",
		"def prepare_request(ctx):",
		"  return {'headers': {'X-Test': ['1']}}",
	}, "\n") + "\n"
	if err := os.WriteFile(validPath, []byte(validSrc), 0600); err != nil {
		t.Fatal(err)
	}

	invalidPath := filepath.Join(dir, "invalid.star")
	invalidSrc := "def prepare_request(ctx):\n  return {\n"
	if err := os.WriteFile(invalidPath, []byte(invalidSrc), 0600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	cfg := database.Config{Engine: "postgres", PostgresURL: "postgres://invalid-must-not-be-touched"}
	noPrompt := func() ([]byte, error) {
		t.Fatal("unexpected password read")
		return nil, nil
	}

	// Plain text success
	t.Run("plain_ok", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "check", validPath}, cfg, noPrompt, nil, &stdout, &stderr)
		want := "ok (hooks: prepare_request, response_headers)\n"
		if code != 0 || stdout.String() != want || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q; want 0 %q", code, stdout.String(), stderr.String(), want)
		}
	})

	// Flag ordering: --json before and after positional file
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"json_before", []string{"policy", "check", "--json", validPath}},
		{"json_after", []string{"policy", "check", validPath, "--json"}},
		{"json_equals_true", []string{"policy", "check", "--json=true", validPath}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runWithInput(ctx, tc.args, cfg, noPrompt, nil, &stdout, &stderr)
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
			var out policyCheckOutput
			if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
				t.Fatalf("invalid JSON %q: %v", stdout.String(), err)
			}
			if !out.OK || out.File != validPath || !reflect.DeepEqual(out.Hooks, []string{"prepare_request", "response_headers"}) || out.Error != nil {
				t.Fatalf("unexpected output: %+v", out)
			}
		})
	}

	// Stdin source with "-"
	t.Run("stdin_ok", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "check", "--json", "-"}, cfg, noPrompt, strings.NewReader(validSrc), &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyCheckOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !out.OK || out.File != "<stdin>" {
			t.Fatalf("unexpected stdin output: %+v", out)
		}
		if strings.Contains(stdout.String(), `\u003c`) {
			t.Fatalf("expected unescaped <stdin> in JSON output, got:\n%s", stdout.String())
		}
	})

	// "--" terminates flag parsing so filenames starting with "-" are accepted
	t.Run("double_dash_positional", func(t *testing.T) {
		dashFile := filepath.Join(dir, "-leading.star")
		if err := os.WriteFile(dashFile, []byte(validSrc), 0600); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "check", "--json", "--", "-leading.star"}, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	})

	// Compile error: plain stderr vs --json stdout
	t.Run("compile_error_plain", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "check", invalidPath}, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), invalidPath+":") {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	})

	t.Run("compile_error_json", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "check", invalidPath, "--json"}, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 1 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyCheckOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if out.OK || out.File != invalidPath || out.Error == nil {
			t.Fatalf("unexpected error output: %+v", out)
		}
		if out.Error.Phase != "compile" || out.Error.Kind != "compile" || out.Error.Line == 0 || out.Error.Filename != invalidPath {
			t.Fatalf("unexpected error detail: %+v", out.Error)
		}
	})

	// Missing file -> exit 1
	t.Run("missing_file_json", func(t *testing.T) {
		missing := filepath.Join(dir, "nope.star")
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "check", "--json", missing}, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 1 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyCheckOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if out.OK || out.Error == nil || out.Error.Kind != "io" || out.Error.Phase != "io" {
			t.Fatalf("unexpected missing file output: %+v", out)
		}
	})

	// Usage errors -> exit 2
	for _, args := range [][]string{
		{"policy"},
		{"policy", "unknown"},
		{"policy", "check"},
		{"policy", "check", "--unknown", validPath},
		{"policy", "check", validPath, "extra.star"},
		{"policy", "check", "--json=maybe", validPath},
	} {
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, args, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("args %v: code=%d stdout=%q stderr=%q; want exit 2", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestPolicyTestCLI(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	cfg := database.Config{Engine: "postgres", PostgresURL: "postgres://invalid-must-not-be-touched"}
	noPrompt := func() ([]byte, error) {
		t.Fatal("unexpected password read")
		return nil, nil
	}

	writeFile := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// 1. PrepareRequest: facts (int vs float), headers/query (string & list), protected fields, body JSON edit, header deletion
	prepareScript := writeFile("prepare.star", strings.Join([]string{
		"def prepare_request(ctx):",
		"  if type(ctx.facts['status']) != 'int':",
		"    fail('expected int status, got ' + type(ctx.facts['status']))",
		"  if type(ctx.facts['ratio']) != 'float':",
		"    fail('expected float ratio, got ' + type(ctx.facts['ratio']))",
		"  if 'authorization' in ctx.headers:",
		"    fail('protected header leaked')",
		"  if 'key' in ctx.query or 'alt' in ctx.query:",
		"    fail('protected query leaked')",
		"  body, err = ctx.json()",
		"  if err != None:",
		"    fail('body json err: ' + err)",
		"  body['injected'] = ctx.headers['x-trace'][0] + ':' + ctx.query['tag'][1]",
		"  return {",
		"    'headers': {'X-Out': ['ok'], 'X-Drop': None},",
		"    'query': {'mode': ['fast'], 'old': None},",
		"    'body': {'json': body},",
		"  }",
	}, "\n")+"\n")

	prepareFixture := writeFile("prepare.json", `{
		"facts": {"status": 429, "ratio": 0.5, "nested": {"count": 3}},
		"headers": {"Authorization": "Bearer secret", "X-Trace": "tr-1"},
		"query": {"key": "secret-key", "alt": "sse", "tag": ["a", "b"]},
		"body": {"model": "gpt-4o", "messages": []}
	}`)

	// Verify both flag orderings work
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"file_before_flags", []string{"policy", "test", prepareScript, "--window", "prepare_request", "--input", prepareFixture}},
		{"flags_before_file", []string{"policy", "test", "--window=prepare_request", "--input=" + prepareFixture, prepareScript}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runWithInput(ctx, tc.args, cfg, noPrompt, nil, &stdout, &stderr)
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
			var raw map[string]any
			if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			if raw["ok"] != true || raw["hook_defined"] != true || raw["window"] != "prepare_request" {
				t.Fatalf("unexpected envelope: %+v", raw)
			}
			res := raw["result"].(map[string]any)
			headers := res["headers"].(map[string]any)
			if headers["X-Drop"] != nil {
				t.Fatalf("expected X-Drop null, got %#v", headers["X-Drop"])
			}
			if _, exists := headers["X-Drop"]; !exists {
				t.Fatalf("expected X-Drop key present as null")
			}
			query := res["query"].(map[string]any)
			if query["old"] != nil {
				t.Fatalf("expected old query null, got %#v", query["old"])
			}
			body := res["body"].(map[string]any)
			if body["kind"] != "json" {
				t.Fatalf("expected json body kind, got %#v", body)
			}
			bodyJSON := body["json"].(map[string]any)
			if bodyJSON["injected"] != "tr-1:b" {
				t.Fatalf("unexpected injected body value: %#v", bodyJSON)
			}
			usage := raw["usage"].(map[string]any)
			if usage["steps"].(float64) <= 0 || usage["input_bytes"].(float64) <= 0 || usage["output_bytes"].(float64) <= 0 {
				t.Fatalf("expected positive usage metrics, got %#v", usage)
			}
		})
	}

	// 2. Protected header edit rejected as output error
	t.Run("protected_header_edit_rejected", func(t *testing.T) {
		script := writeFile("bad_header.star", "def prepare_request(ctx):\n  return {'headers': {'Authorization': ['Bearer x']}}\n")
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "test", script, "--window", "prepare_request"}, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 1 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyTestOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if out.OK || out.Error == nil || out.Error.Kind != "output" || out.Error.Phase != "result" || out.Usage == nil {
			t.Fatalf("unexpected output: %+v", out)
		}
	})

	// 3. Hook not defined -> ok=true, hook_defined=false, result={}
	t.Run("hook_not_defined_empty_result_object", func(t *testing.T) {
		script := writeFile("only_prepare.star", "def prepare_request(ctx):\n  return None\n")
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "test", script, "--window", "response_body"}, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), `"result": {}`) {
			t.Fatalf("expected empty result object {}, got:\n%s", stdout.String())
		}
		var out policyTestOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !out.OK || out.HookDefined == nil || *out.HookDefined {
			t.Fatalf("expected ok=true hook_defined=false, got %+v", out)
		}
	})

	// 4. Memory + RuntimeHealth + Continue + Isolate + PendingMemory in attempt_result
	t.Run("memory_health_continue_isolate", func(t *testing.T) {
		script := writeFile("attempt.star", strings.Join([]string{
			"def attempt_result(ctx):",
			"  if ctx.runtime_health['error_rate'] < 0.2:",
			"    fail('unexpected error_rate')",
			"  if ctx.memory['seen'] != 1 or ctx.pending_memory['action'] != 'write':",
			"    fail('unexpected memory context')",
			"  if ctx.continue_plan['action'] != 'retry_same' or ctx.continue_plan['delay_ms'] != 500:",
			"    fail('unexpected continue_plan')",
			"  return {",
			"    'continue': {'action': 'reselect', 'delay_ms': 1000},",
			"    'confirm_memory': True,",
			"    'memory': {'action': 'write', 'scope': 'target', 'evidence': 'written', 'require_delivery': True, 'data': {'seen': 2}},",
			"    'isolate': {'scope': 'target', 'mode': 'cooldown', 'duration_ms': 30000, 'reason': 'rate_limit'},",
			"  }",
		}, "\n")+"\n")
		fixtureJSON := `{
			"continue_plan": {"action": "retry_same", "delay_ms": 500},
			"runtime_health": {
				"error_rate": 0.4,
				"smoothed_ttfb_ms": 1200,
				"tokens_per_sec": 35.5,
				"in_flight": 2,
				"tier": "degraded",
				"cooldown": false,
				"suspended": false,
				"sample_count": 10
			},
			"memory": {"seen": 1},
			"pending_memory": {
				"action": "write",
				"scope": "independent",
				"evidence": "original",
				"require_delivery": false,
				"data": {"k": "v"}
			}
		}`
		var stdout, stderr bytes.Buffer
		// Read fixture from stdin and enable memory via CLI flag
		code := runWithInput(ctx, []string{"policy", "test", script, "--window", "attempt_result", "--input", "-", "--memory-enabled"}, cfg, noPrompt, strings.NewReader(fixtureJSON), &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyTestOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !out.OK || out.Result == nil {
			t.Fatalf("unexpected output: %+v", out)
		}
		if out.Result.Continue == nil || out.Result.Continue.Action != "reselect" || out.Result.Continue.DelayMs != 1000 {
			t.Fatalf("unexpected continue: %+v", out.Result.Continue)
		}
		if out.Result.ConfirmMemory == nil || !*out.Result.ConfirmMemory {
			t.Fatalf("expected confirm_memory=true")
		}
		if out.Result.Memory == nil || out.Result.Memory.Action != "write" || out.Result.Memory.Scope != "target" || !out.Result.Memory.RequireDelivery {
			t.Fatalf("unexpected memory: %+v", out.Result.Memory)
		}
		if out.Result.Isolate == nil || out.Result.Isolate.Scope != "target" || out.Result.Isolate.Mode != "cooldown" || out.Result.Isolate.DurationMs != 30000 || out.Result.Isolate.Reason != "rate_limit" {
			t.Fatalf("unexpected isolate: %+v", out.Result.Isolate)
		}
	})

	// 5. SSE response_frame drop & text body_text
	t.Run("response_frame_drop", func(t *testing.T) {
		script := writeFile("frame.star", strings.Join([]string{
			"def response_frame(ctx):",
			"  data, err = ctx.json()",
			"  if err == None and data.get('drop'):",
			"    return {'body': {'drop': True}}",
			"  return None",
		}, "\n")+"\n")
		fixtureJSON := `{"body_text": "data: {\"drop\": true}\n\n"}`
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "test", script, "--window", "response_frame", "--input", "-"}, cfg, noPrompt, strings.NewReader(fixtureJSON), &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyTestOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !out.OK || out.Result == nil || out.Result.Body == nil || out.Result.Body.Kind != "drop" {
			t.Fatalf("unexpected frame drop output: %+v", out)
		}
	})

	// 5b. Response headers buffer + repair + replay/final/previous bodies + previous_failure
	t.Run("response_headers_buffer_repair_and_views", func(t *testing.T) {
		script := writeFile("headers.star", strings.Join([]string{
			"def response_headers(ctx):",
			"  rb, rerr = ctx.replay_json()",
			"  fb, ferr = ctx.final_text()",
			"  pb, perr = ctx.previous_json()",
			"  if rerr != None or rb['orig'] != 1:",
			"    fail('replay mismatch')",
			"  if ferr != None or fb != 'final-raw':",
			"    fail('final mismatch')",
			"  if perr != None or pb['prev'] != True:",
			"    fail('previous mismatch')",
			"  if ctx.previous_failure['status'] != 503:",
			"    fail('previous_failure mismatch')",
			"  return {",
			"    'buffer': {'max_bytes': 4096, 'allow_passthrough': True},",
			"    'repair': {'text': 'repaired-text'},",
			"  }",
		}, "\n")+"\n")
		fixturePath := writeFile("headers.json", `{
			"replay_body": {"orig": 1},
			"final_body_text": "final-raw",
			"previous_body": {"prev": true},
			"previous_failure": {"status": 503, "reason": "upstream_unavailable"}
		}`)
		// Also test reading script from stdin while reading fixture from file
		srcBytes, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "test", "-", "--window", "response_headers", "--input", fixturePath}, cfg, noPrompt, bytes.NewReader(srcBytes), &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyTestOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !out.OK || out.File != "<stdin>" || out.Result == nil {
			t.Fatalf("unexpected output: %+v", out)
		}
		if out.Result.Buffer == nil || out.Result.Buffer.MaxBytes != 4096 || !out.Result.Buffer.AllowPassthrough {
			t.Fatalf("unexpected buffer: %+v", out.Result.Buffer)
		}
		if out.Result.Repair == nil || out.Result.Repair.Kind != "text" || out.Result.Repair.Text == nil || *out.Result.Repair.Text != "repaired-text" {
			t.Fatalf("unexpected repair: %+v", out.Result.Repair)
		}
	})

	// 5c. PrepareRequest model + use_target_memory via fixture memory_enabled
	t.Run("model_and_target_memory", func(t *testing.T) {
		script := writeFile("model.star", strings.Join([]string{
			"def prepare_request(ctx):",
			"  if ctx.target_memory['fallback'] != 'gpt-4o-mini':",
			"    fail('target_memory mismatch')",
			"  return {'model': ctx.target_memory['fallback'], 'use_target_memory': True}",
		}, "\n")+"\n")
		fixtureJSON := `{"memory_enabled": true, "target_memory": {"fallback": "gpt-4o-mini"}}`
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "test", script, "--window", "prepare_request", "--input", "-"}, cfg, noPrompt, strings.NewReader(fixtureJSON), &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyTestOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !out.OK || out.Result == nil || out.Result.Model == nil || *out.Result.Model != "gpt-4o-mini" || !out.Result.UseTargetMemory {
			t.Fatalf("unexpected output: %+v", out)
		}
	})

	// 5d. ResponseFrame JSON edit sets frame_data=true
	t.Run("response_frame_json_edit", func(t *testing.T) {
		script := writeFile("frame_json.star", strings.Join([]string{
			"def response_frame(ctx):",
			"  data, err = ctx.json()",
			"  if err != None:",
			"    fail(err)",
			"  data['patched'] = True",
			"  return {'body': {'json': data}}",
		}, "\n")+"\n")
		fixtureJSON := `{"body_text": "event: message\ndata: {\"delta\": \"hi\"}\n\n"}`
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "test", script, "--window", "response_frame", "--input", "-"}, cfg, noPrompt, strings.NewReader(fixtureJSON), &stdout, &stderr)
		if code != 0 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyTestOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if !out.OK || out.Result == nil || out.Result.Body == nil || out.Result.Body.Kind != "json" || !out.Result.Body.FrameData {
			t.Fatalf("unexpected frame json output: %+v", out)
		}
	})

	// 6. Runtime error includes diagnostic & line number
	t.Run("runtime_error_diagnostic", func(t *testing.T) {
		script := writeFile("boom.star", "def prepare_request(ctx):\n  fail('custom boom')\n")
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "test", script, "--window", "prepare_request"}, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 1 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyTestOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if out.OK || out.Error == nil || out.Error.Kind != "runtime" || out.Error.Line != 2 || !strings.Contains(out.Error.Diagnostic, "custom boom") {
			t.Fatalf("unexpected runtime error: %+v", out)
		}
	})

	// 7. Budget exhaustion classified as "budget"
	t.Run("budget_error", func(t *testing.T) {
		script := writeFile("spin.star", "def prepare_request(ctx):\n  x = 0\n  for i in range(200000):\n    x += i\n  return None\n")
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, []string{"policy", "test", script, "--window", "prepare_request"}, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 1 || stderr.Len() != 0 {
			t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		var out policyTestOutput
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON: %v", err)
		}
		if out.OK || out.Error == nil || out.Error.Kind != "budget" || out.Usage == nil || out.Usage.Steps == 0 {
			t.Fatalf("unexpected budget error: %+v", out)
		}
	})

	// 8. Fixture validation errors -> exit 1 with kind="input"
	for _, tc := range []struct {
		name    string
		fixture string
	}{
		{"unknown_field", `{"facts": {}, "typo_field": 1}`},
		{"mutually_exclusive_body", `{"body": {"a": 1}, "body_text": "raw"}`},
		{"invalid_header_type", `{"headers": {"X-A": 123}}`},
		{"invalid_header_list_elem", `{"headers": {"X-A": ["ok", 42]}}`},
		{"invalid_query_type", `{"query": {"q": {"nested": true}}}`},
		{"malformed_json", `{not json`},
	} {
		t.Run("fixture_err_"+tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runWithInput(ctx, []string{"policy", "test", prepareScript, "--window", "prepare_request", "--input", "-"}, cfg, noPrompt, strings.NewReader(tc.fixture), &stdout, &stderr)
			if code != 1 || stderr.Len() != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
			var out policyTestOutput
			if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			if out.OK || out.Error == nil || out.Error.Kind != "input" || out.Error.Phase != "input" {
				t.Fatalf("unexpected fixture error: %+v", out)
			}
		})
	}

	// 9. Usage errors -> exit 2
	for _, args := range [][]string{
		{"policy", "test"},
		{"policy", "test", prepareScript},
		{"policy", "test", prepareScript, "--window", "bogus"},
		{"policy", "test", "-", "--window", "prepare_request", "--input", "-"},
		{"policy", "test", prepareScript, "--window", "prepare_request", "extra.star"},
		{"policy", "test", prepareScript, "--window"},
		{"policy", "test", prepareScript, "--window", "prepare_request", "--input"},
		{"policy", "test", prepareScript, "--window", "prepare_request", "--unknown"},
	} {
		var stdout, stderr bytes.Buffer
		code := runWithInput(ctx, args, cfg, noPrompt, nil, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("args %v: code=%d stdout=%q stderr=%q; want exit 2", args, code, stdout.String(), stderr.String())
		}
	}
}
