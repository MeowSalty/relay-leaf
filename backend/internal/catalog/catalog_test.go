package catalog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type modelsDevTransport struct{ body io.Reader }

func (rt modelsDevTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(rt.body)}, nil
}

type interruptedBody struct{}

func (interruptedBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestModelsDevDownloadFailure(t *testing.T) {
	dir := t.TempDir()
	for _, tt := range []struct {
		reader io.Reader
		kind   UpstreamFailureKind
	}{
		{io.MultiReader(strings.NewReader(modelsDevFixture), interruptedBody{}), UpstreamInvalidResponse},
		{strings.NewReader(strings.Repeat("x", maxCatalogBytes+1)), UpstreamResponseTooLarge},
	} {
		_, err := FetchModelsDev(t.Context(), &http.Client{Transport: modelsDevTransport{tt.reader}}, dir)
		var failure *UpstreamFailure
		if !errors.As(err, &failure) || failure.Kind != tt.kind {
			t.Fatalf("expected %s, got %v", tt.kind, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("files left after failed download: %v, %v", entries, err)
		}
	}
	blocked := filepath.Join(dir, "file")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: modelsDevTransport{strings.NewReader(modelsDevFixture)}}
	if _, err := FetchModelsDev(t.Context(), client, blocked); err == nil {
		t.Fatal("accepted non-directory cache path")
	}
}

const modelsDevFixture = `{
	"models":{
		"lab/Family/model":{"id":"lab/Family/model","name":"My Model"},
		"empty/base":{"id":"empty/base","name":"Empty"}
	},
	"providers":{
		"lab":{"id":"lab","models":{"Family/model":{"id":"Family/model","name":"Same"}}},
		"alias":{"id":"alias","models":{
			"FAMILY/model":{"id":"FAMILY/model","name":"Different","canonical_model_id":"lab/Family/model"},
			"raw/model@v1":{"id":"raw/model@v1","canonical_model_id":"lab/Family/model"},
			"another":{"id":"another","name":"My Model"}
		}}
	}
}`

func TestModelsDevKeepsCanonicalAndExactProviderIDs(t *testing.T) {
	snapshot, err := ParseModelsDev([]byte(modelsDevFixture))
	if err != nil {
		t.Fatal(err)
	}
	if found := snapshot.Find("my model", 1); len(found) != 1 || found[0].ID != "lab/Family/model" {
		t.Fatalf("unexpected search result: %+v", found)
	}
	ids, exists := snapshot.Members("lab/Family/model")
	if !exists || !reflect.DeepEqual(ids, []string{"FAMILY/model", "Family/model", "raw/model@v1"}) {
		t.Fatalf("unexpected IDs: %v, %v", ids, exists)
	}
	if ids, exists := snapshot.Members("empty/base"); !exists || len(ids) != 0 {
		t.Fatalf("known empty base: %v, %v", ids, exists)
	}
	if _, exists := snapshot.Members("lab/family/model"); exists {
		t.Fatal("canonical membership must use the exact identifier")
	}
	for _, text := range []string{
		modelsDevFixture + "{}",
		strings.Replace(modelsDevFixture, `"id":"FAMILY/model"`, `"id":"wrong"`, 1),
		strings.Replace(modelsDevFixture, `"canonical_model_id":"lab/Family/model"`, `"canonical_model_id":3`, 1),
		strings.Replace(modelsDevFixture, `"providers":{`, `"providers":{},"providers":{`, 1),
	} {
		if _, err := ParseModelsDev([]byte(text)); err == nil {
			t.Errorf("malformed source was accepted: %q", text)
		}
	}
}

func TestAnthropicFetchRequiresEveryPageAndKeepsExactIDs(t *testing.T) {
	pageTwo := `{"data":[{"id":"Other@x"}],"has_more":false}`
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		calls++
		if request.Method != "GET" || request.URL.EscapedPath() != "/proxy%2Ftenant/models%2Dlist" || request.Header.Get("X-Api-Key") != "test" {
			t.Errorf("unexpected authorized request: %s %s", request.Method, request.URL.EscapedPath())
		}
		switch request.URL.Query().Get("after_id") {
		case "":
			_, _ = io.WriteString(w, `{"data":[{"id":"Family/m+"}],"last_id":"Family/m+","has_more":true}`)
		case "Family/m+":
			_, _ = io.WriteString(w, pageTwo)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	request := Request{BaseURL: server.URL + "/proxy%2Ftenant/", Path: "/models%2Dlist", Format: Anthropic, Header: http.Header{"X-Api-Key": {"test"}}}
	values, err := FetchUpstream(context.Background(), server.Client(), request)
	if err != nil || calls != 2 || !reflect.DeepEqual(values, []string{"Family/m+", "Other@x"}) {
		t.Fatalf("values=%v calls=%d error=%v", values, calls, err)
	}
	truncated := []string{
		`{"data":[{"id":"Earlier"}],"has_more":true}`,
		`{"data":[{"id":"Family/m+"}],"last_id":"Family/m+","has_more":true}`,
		`{"data":[{"id":"Earlier"}]`,
	}
	for _, malformed := range truncated {
		pageTwo = malformed
		values, err = FetchUpstream(context.Background(), server.Client(), request)
		if err == nil || values != nil {
			t.Fatalf("an incomplete catalog returned values=%v error=%v", values, err)
		}
	}
}

func TestGeminiPaginationTreatsTokenOnlyAsQueryValue(t *testing.T) {
	const cursor = "https://unrelated.example/list?x=1&y=2"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.EscapedPath() != "/proxy%2Ftenant/v1beta/models" || request.URL.Query().Get("tenant") != "one&two+3" {
			t.Error("wrong listing route")
		}
		switch request.URL.Query().Get("pageToken") {
		case "":
			fmt.Fprintf(w, `{"models":[{"name":"models/Exact/Model"}],"nextPageToken":%q}`, cursor)
		case cursor:
			_, _ = io.WriteString(w, `{"models":[{"name":"models/other"}]}`)
		default:
			t.Error("pagination token changed")
		}
	}))
	defer server.Close()
	query := url.Values{"tenant": {"one&two+3"}}
	values, err := FetchUpstream(context.Background(), nil, Request{BaseURL: server.URL + "/proxy%2Ftenant", Format: Gemini, Query: query})
	if query.Has("pageToken") {
		t.Error("pagination modified the caller's static parameters")
	}
	if err != nil || !reflect.DeepEqual(values, []string{"Exact/Model", "other"}) {
		t.Fatalf("catalog values %v, error %v", values, err)
	}
}

func TestRejectInvalidEscapedCatalogPaths(t *testing.T) {
	for _, path := range []string{"/broken%", "/prefix/%2e%2e/models", "/prefix%2f..%2fmodels", "/invalid%5Cmodels", "/invalid%0D%0Amodels", "//models"} {
		if _, err := listURL(Request{BaseURL: "https://catalog.test", Format: OpenAI, Path: path}); err == nil {
			t.Errorf("invalid listing path accepted: %s", path)
		}
	}
	if _, err := listURL(Request{BaseURL: "https://catalog.test/invalid%0D%0Aprefix", Format: OpenAI}); err == nil {
		t.Fatal("catalog base URL with an invalid escaped prefix was accepted")
	}
}

func TestRejectRedirectAndExplicitlyIncompleteOpenAIList(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		t.Error("catalog redirect was followed")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		http.Redirect(w, request, destination.URL+"/models", http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	if values, err := FetchUpstream(context.Background(), nil, Request{
		BaseURL: origin.URL, Format: OpenAI, Header: http.Header{"Authorization": {"Bearer fixture"}},
	}); err == nil || values != nil {
		t.Fatalf("redirect returned values %v, error %v", values, err)
	}
	for _, invalid := range []string{
		`{"data":[{"id":"m"}],"has_more":true}`,
		`{"data":[{"id":"m"}],"links":{"next":"/unknown"}}`,
		`{"data":[{"id":"m"}],"total_count":2}`,
		`{"data":[{"id":"\ud800"}]}`,
	} {
		if _, _, err := parsePage(OpenAI, []byte(invalid)); err == nil {
			t.Errorf("unsupported response was accepted: %s", invalid)
		}
	}
}

func TestFetchUpstreamDefaultClientIgnoresEnvProxy(t *testing.T) {
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("direct FetchUpstream unexpectedly routed through env proxy: %s %s", req.Method, req.URL)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer trap.Close()
	t.Setenv("HTTP_PROXY", trap.URL)
	t.Setenv("HTTPS_PROXY", trap.URL)
	t.Setenv("NO_PROXY", "")

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"direct-model"}]}`)
	}))
	defer origin.Close()

	values, err := FetchUpstream(context.Background(), nil, Request{BaseURL: origin.URL, Format: OpenAI})
	if err != nil || !reflect.DeepEqual(values, []string{"direct-model"}) {
		t.Fatalf("FetchUpstream with env proxy returned values=%v err=%v", values, err)
	}
}
