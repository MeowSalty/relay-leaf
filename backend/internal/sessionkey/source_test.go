package sessionkey

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestMissingFallbackInvalidStopsAndBodyIsLazy(t *testing.T) {
	sources := []Source{
		{ID: "partner-header", Kind: Header, Name: "X-Partner-Session", Group: "partner"},
		{ID: "partner-json", Kind: JSON, Name: "metadata.session", Group: "partner"},
		{ID: "query", Kind: Query, Name: "session"},
	}
	for _, tt := range []struct {
		header, body                    string
		state, source, namespace, value string
		loads                           int
	}{
		{"  ABC ", "{broken", Available, "partner-header", "group:partner", "  ABC ", 0},
		{"", `{"metadata":{"session":"AbC","unknown":{"large":true}}}`, Available, "partner-json", "group:partner", "AbC", 1},
		{"", `{"metadata":{"session":null}}`, Available, "query", "source:query", "Q", 1},
		{"", `{"metadata":{"session":""}}`, Available, "query", "source:query", "Q", 1},
		{"", `{"metadata":{"session":4}}`, Invalid, "partner-json", "", "", 1},
		{"", `{"metadata":{"session":"A"},"metadata":{}}`, Invalid, "partner-json", "", "", 1},
		{"", `{"metadata":{"session":"A","\u0073ession":"B"}}`, Invalid, "partner-json", "", "", 1},
		{"", `{"metadata":{"session":"\ud800"}}`, Invalid, "partner-json", "", "", 1},
		{"", `{"metadata":{"session":"A"}}{}`, Invalid, "partner-json", "", "", 1},
	} {
		calls := 0
		fact := Resolve(sources, Input{
			Headers: http.Header{"X-Partner-Session": {tt.header}},
			Query:   url.Values{"session": {"Q"}},
			Body:    func() ([]byte, error) { calls++; return []byte(tt.body), nil },
		})
		if fact != (Fact{tt.state, tt.source, tt.namespace, tt.value}) || calls != tt.loads {
			t.Errorf("%q got %+v and %d body reads", tt.body, fact, calls)
		}
	}
}

func TestFinalBodyResolutionPreservesExplicitNamespaceRules(t *testing.T) {
	initial := []Source{{ID: "header", Kind: Header, Name: "X-Session"}, {ID: "json", Kind: JSON, Name: "session"}}
	input := Input{
		Headers: http.Header{"X-Session": {"id"}},
		Body:    func() ([]byte, error) { return []byte(`{"session":"id"}`), nil },
	}
	origin := Resolve(initial, input)
	input.Headers = nil
	final := Resolve(initial, input)
	if origin.Value != final.Value || origin.Namespace == final.Namespace {
		t.Fatalf("distinct sources were merged: %+v %+v", origin, final)
	}
	initial[0].Group, initial[1].Group = "same-scheme", "same-scheme"
	input.Headers = http.Header{"X-Session": {"id"}}
	origin = Resolve(initial, input)
	input.Headers = nil
	final = Resolve(initial, input)
	if origin.Namespace != final.Namespace || final.SourceID != "json" {
		t.Fatalf("explicit equivalent sources failed: %+v %+v", origin, final)
	}
}

func TestRejectsProtectedReservedAndAmbiguousSources(t *testing.T) {
	for _, source := range []Source{
		{ID: "credential", Kind: Header, Name: "Authorization"},
		{ID: "credential", Kind: Query, Name: "key"},
		{ID: "reference", Kind: JSON, Name: "previous_response_id"},
	} {
		if Validate([]Source{source}) == nil {
			t.Errorf("allowed %+v", source)
		}
	}
	header := Source{ID: "x", Kind: Header, Name: "X-Session"}
	query := Source{ID: "y", Kind: Query, Name: "session"}
	sources := []Source{header, query}
	result := Resolve(sources, Input{Headers: http.Header{"X-Session": {"same", "same"}}, Query: url.Values{"session": {"valid"}}})
	if result.State != Invalid || result.SourceID != "x" {
		t.Fatalf("ambiguous source incorrectly fell back: %+v", result)
	}
	sources[0] = Source{ID: "x", Kind: JSON, Name: "metadata.key_id"}
	for _, load := range []func() ([]byte, error){
		func() ([]byte, error) { return nil, errors.New("read failure") },
		func() ([]byte, error) { return []byte(strings.Repeat("x", maxBody+1)), nil },
	} {
		if fact := Resolve(sources, Input{Body: load, Query: url.Values{"session": {"valid"}}}); fact.State != Invalid {
			t.Fatalf("unavailable source fell back: %+v", fact)
		}
	}
}
