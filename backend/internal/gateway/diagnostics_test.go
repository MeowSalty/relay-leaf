package gateway

import (
	"net/http"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"strings"
	"testing"
)

func TestPolicyDiagnosticsOptInAndRedaction(t *testing.T) {
	program, err := policy.Compile("diagnostics.star", `def response_headers(ctx):
    fail("diagnostic allowed-secret")
`)
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		var record observation.Request
		host := responsePolicy{programs: []*policy.Program{program}, record: &record,
			diagnostics: diagnosticPolicy{text: enabled, secret: []string{"allowed-secret"}}}
		if _, err := host.run(t.Context(), policy.ResponseHeaders, &http.Response{StatusCode: 200}, nil); err == nil {
			t.Fatal("expected scripted error")
		}
		if len(record.Diagnostics) != 1 || record.Diagnostics[0].Window != string(policy.ResponseHeaders) {
			t.Fatalf("diagnostics %#v", record.Diagnostics)
		}
		text := record.Diagnostics[0].Text
		if (!enabled && text != "") || (enabled && (!strings.Contains(text, "diagnostic") || !strings.Contains(text, "[redacted]") || strings.Contains(text, "allowed-secret"))) {
			t.Fatalf("explicit diagnostic selection=%t rendered %q", enabled, text)
		}
	}
}
