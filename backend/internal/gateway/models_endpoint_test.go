package gateway

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database"
)

func TestModelsEndpointThreeFamiliesAndSingleLookup(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "models_families.db")

	// Attach a failing entry policy to prove local synthesized model endpoints never execute Starlark policies.
	policyID, err := store.CreatePolicy(ctx, database.PolicyInput{
		Source: "def prepare_request(ctx):\n    fail(\"policy must not run on /models\")\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	const dummyBase = "http://127.0.0.1:1"
	// Target 1: OpenAI v1 + Anthropic v1 + Gemini v1 (generate + stream) + Gemini v1beta (stream + countTokens).
	if _, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		DefaultBaseURL: new(dummyBase),
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeOpenAI: {
				Endpoints: map[database.NativeEndpoint]string{
					{Version: "v1", Operation: database.OperationChatCompletions}: "/v1/chat/completions",
				},
			},
			database.NativeAnthropic: {
				Endpoints: map[database.NativeEndpoint]string{
					{Version: "v1", Operation: database.OperationMessages}: "/v1/messages",
				},
			},
			database.NativeGemini: {
				Endpoints: map[database.NativeEndpoint]string{
					{Version: "v1", Operation: database.OperationGenerate}:                  "/v1/models/{model}:generateContent",
					{Version: "v1", Operation: database.OperationStreamGenerateContent}:     "/v1/models/{model}:streamGenerateContent",
					{Version: "v1beta", Operation: database.OperationStreamGenerateContent}: "/v1beta/models/{model}:streamGenerateContent",
					{Version: "v1beta", Operation: database.OperationCountTokens}:           "/v1beta/models/{model}:countTokens",
				},
			},
		},
	}, []database.NewUpstreamCredential{{
		Material: "upstream-secret-1",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeOpenAI:    {Mode: database.UpstreamAuthBearer},
			database.NativeAnthropic: {Mode: database.UpstreamAuthBearer},
			database.NativeGemini:    {Mode: database.UpstreamAuthBearer},
		},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeOpenAI:    {Mode: database.ModelAccessDiscovery, Models: []string{"gpt-wire", "tencent/hy4-flash", "hy4-flash:free"}},
			database.NativeAnthropic: {Mode: database.ModelAccessDiscovery, Models: []string{"claude-wire", "claude-raw"}},
			database.NativeGemini:    {Mode: database.ModelAccessDiscovery, Models: []string{"gemini-wire", "gemini-raw"}},
		},
	}}); err != nil {
		t.Fatal(err)
	}

	// Target 2: Gemini v1beta only (embedContent + batchEmbedContents), matching gemini-wire as well, to test method merging & version isolation.
	if _, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		DefaultBaseURL: new(dummyBase),
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeGemini: {
				Endpoints: map[database.NativeEndpoint]string{
					{Version: "v1beta", Operation: database.OperationEmbedContent}:       "/v1beta/models/{model}:embedContent",
					{Version: "v1beta", Operation: database.OperationBatchEmbedContents}: "/v1beta/models/{model}:batchEmbedContents",
				},
			},
		},
	}, []database.NewUpstreamCredential{{
		Material: "upstream-secret-2",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeGemini: {Mode: database.UpstreamAuthBearer},
		},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeGemini: {Mode: database.ModelAccessDiscovery, Models: []string{"gemini-wire", "gemini-beta-only"}},
		},
	}}); err != nil {
		t.Fatal(err)
	}

	// Public models: one with DisplayName, one without DisplayName (falls back to ID).
	pubMainID, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "pub-alpha",
		DisplayName: new("Public Alpha"),
		Rules: []database.NewModelRule{
			{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "gpt-wire"}, Enabled: new(true)},
			{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "claude-wire"}, Enabled: new(true)},
			{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "gemini-wire"}, Enabled: new(true)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "pub-unnamed",
		Rules: []database.NewModelRule{
			{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "claude-wire"}, Enabled: new(true)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Public model with zero matches (must not appear).
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "pub-unmatched",
		Rules: []database.NewModelRule{
			{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "non-existent-wire"}, Enabled: new(true)},
		},
	}); err != nil {
		t.Fatal(err)
	}

	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		PolicyBindings:         []database.PolicyBinding{{PolicyID: strconv.FormatInt(policyID, 10), Enabled: true}},
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
		// ModelListMode omitted -> defaults to public_and_passthrough_models.
	})
	if err != nil {
		t.Fatal(err)
	}
	_, keyMaterial, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}

	logger, logBuf := newJSONTestLogger(slog.LevelDebug)
	runtime := NewRuntime(store)
	runtime.SetLogger(logger)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	logBuf.Reset()

	// 1. OpenAI list & single lookup (including /, %2F, :, case sensitivity, 404).
	t.Run("openai_list_and_single", func(t *testing.T) {
		logBuf.Reset()
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+keyMaterial)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type=%q, want application/json", ct)
		}
		var out struct {
			Object string `json:"object"`
			Data   []struct {
				ID      string `json:"id"`
				Object  string `json:"object"`
				Created int64  `json:"created"`
				OwnedBy string `json:"owned_by"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		wantIDs := []string{"gpt-wire", "hy4-flash:free", "pub-alpha", "tencent/hy4-flash"}
		gotIDs := make([]string, len(out.Data))
		for i, item := range out.Data {
			gotIDs[i] = item.ID
			if item.Object != "model" || item.Created != 0 || item.OwnedBy != "relay-leaf" {
				t.Fatalf("unexpected openai item: %+v", item)
			}
		}
		if out.Object != "list" || !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("object=%q ids=%v want %v", out.Object, gotIDs, wantIDs)
		}

		// Verify structured completion log & secret redaction.
		logs := findLogsByMsg(logBuf.entries(t), "gateway.request.completed")
		if len(logs) != 1 || logs[0]["operation"] != "openai/v1/models_list" || logs[0]["model_count"] != float64(4) || logs[0]["auth"] != "accepted" || logs[0]["status"] != float64(200) {
			t.Fatalf("unexpected openai list log: %#v", logs)
		}
		if strings.Contains(logBuf.String(), keyMaterial) {
			t.Fatal("gateway key leaked in slog output")
		}

		// Single lookups: raw '/', escaped '%2F', raw ':', escaped '%3A', and case-mismatch 404.
		for _, tc := range []struct {
			path   string
			wantID string
		}{
			{"/v1/models/pub-alpha", "pub-alpha"},
			{"/v1/models/tencent/hy4-flash", "tencent/hy4-flash"},
			{"/v1/models/tencent%2Fhy4-flash", "tencent/hy4-flash"},
			{"/v1/models/hy4-flash:free", "hy4-flash:free"},
			{"/v1/models/hy4-flash%3Afree", "hy4-flash:free"},
		} {
			logBuf.Reset()
			r := httptest.NewRequest(http.MethodGet, tc.path, nil)
			r.Header.Set("Authorization", "Bearer "+keyMaterial)
			w := httptest.NewRecorder()
			runtime.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("GET %s status=%d body=%s", tc.path, w.Code, w.Body.String())
			}
			var item openAIModel
			if err := json.Unmarshal(w.Body.Bytes(), &item); err != nil {
				t.Fatal(err)
			}
			if item.ID != tc.wantID || item.Object != "model" || item.Created != 0 || item.OwnedBy != "relay-leaf" {
				t.Fatalf("GET %s got %+v", tc.path, item)
			}
			getLogs := findLogsByMsg(logBuf.entries(t), "gateway.request.completed")
			if len(getLogs) != 1 || getLogs[0]["operation"] != "openai/v1/model_get" || getLogs[0]["model"] != tc.wantID {
				t.Fatalf("unexpected single get log for %s: %#v", tc.path, getLogs)
			}
		}

		// Case-sensitive mismatch and unknown model return 404 model_not_found.
		for _, missing := range []string{"/v1/models/PUB-ALPHA", "/v1/models/HY4-FLASH:free", "/v1/models/nonexistent"} {
			r := httptest.NewRequest(http.MethodGet, missing, nil)
			r.Header.Set("Authorization", "Bearer "+keyMaterial)
			w := httptest.NewRecorder()
			runtime.ServeHTTP(w, r)
			if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `"model_not_found"`) {
				t.Fatalf("GET %s status=%d body=%s, want 404 model_not_found", missing, w.Code, w.Body.String())
			}
		}
	})

	// 2. Anthropic via X-Api-Key and via Authorization: Bearer + Anthropic-Version.
	t.Run("anthropic_both_auth_forms_and_single", func(t *testing.T) {
		for _, form := range []struct {
			name string
			set  func(*http.Request)
		}{
			{"x_api_key", func(r *http.Request) { r.Header.Set("X-Api-Key", keyMaterial) }},
			{"bearer_with_version", func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+keyMaterial)
				r.Header.Set("Anthropic-Version", "2023-06-01")
			}},
		} {
			t.Run(form.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
				form.set(req)
				rec := httptest.NewRecorder()
				runtime.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
				}
				var out struct {
					Data    []anthropicModel `json:"data"`
					FirstID *string          `json:"first_id"`
					LastID  *string          `json:"last_id"`
					HasMore bool             `json:"has_more"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Fatal(err)
				}
				want := []anthropicModel{
					{ID: "claude-raw", Type: "model", DisplayName: "claude-raw", CreatedAt: "1970-01-01T00:00:00Z"},
					{ID: "claude-wire", Type: "model", DisplayName: "claude-wire", CreatedAt: "1970-01-01T00:00:00Z"},
					{ID: "pub-alpha", Type: "model", DisplayName: "Public Alpha", CreatedAt: "1970-01-01T00:00:00Z"},
					{ID: "pub-unnamed", Type: "model", DisplayName: "pub-unnamed", CreatedAt: "1970-01-01T00:00:00Z"},
				}
				if !slices.Equal(out.Data, want) {
					t.Fatalf("anthropic data=%+v\nwant %+v", out.Data, want)
				}
				if out.FirstID == nil || *out.FirstID != "claude-raw" || out.LastID == nil || *out.LastID != "pub-unnamed" || out.HasMore {
					t.Fatalf("unexpected pagination fields: first=%v last=%v has_more=%v", out.FirstID, out.LastID, out.HasMore)
				}

				singleReq := httptest.NewRequest(http.MethodGet, "/v1/models/pub-alpha", nil)
				form.set(singleReq)
				singleRec := httptest.NewRecorder()
				runtime.ServeHTTP(singleRec, singleReq)
				if singleRec.Code != http.StatusOK {
					t.Fatalf("single status=%d body=%s", singleRec.Code, singleRec.Body.String())
				}
				var item anthropicModel
				if err := json.Unmarshal(singleRec.Body.Bytes(), &item); err != nil {
					t.Fatal(err)
				}
				if item != (anthropicModel{ID: "pub-alpha", Type: "model", DisplayName: "Public Alpha", CreatedAt: "1970-01-01T00:00:00Z"}) {
					t.Fatalf("unexpected anthropic single: %+v", item)
				}
			})
		}
	})

	// 3. Gemini v1 vs v1beta strict version isolation and supportedGenerationMethods merging & order.
	t.Run("gemini_v1_and_v1beta_isolation_and_methods", func(t *testing.T) {
		// v1 via X-Goog-Api-Key: only Target 1 has v1 endpoints (generate + stream -> deduplicated ["generateContent"]).
		// gemini-beta-only belongs to Target 2 (v1beta only), so it MUST NOT appear in v1!
		reqV1 := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		reqV1.Header.Set("X-Goog-Api-Key", keyMaterial)
		recV1 := httptest.NewRecorder()
		runtime.ServeHTTP(recV1, reqV1)
		if recV1.Code != http.StatusOK {
			t.Fatalf("v1 status=%d body=%s", recV1.Code, recV1.Body.String())
		}
		var outV1 geminiModelList
		if err := json.Unmarshal(recV1.Body.Bytes(), &outV1); err != nil {
			t.Fatal(err)
		}
		if len(outV1.Models) != 3 {
			t.Fatalf("v1 models=%+v, want 3 models", outV1.Models)
		}
		if outV1.Models[0].Name != "models/gemini-raw" || !slices.Equal(outV1.Models[0].SupportedGenerationMethods, []string{"generateContent"}) ||
			outV1.Models[1].Name != "models/gemini-wire" || !slices.Equal(outV1.Models[1].SupportedGenerationMethods, []string{"generateContent"}) ||
			outV1.Models[2].Name != "models/pub-alpha" || outV1.Models[2].DisplayName != "Public Alpha" || !slices.Equal(outV1.Models[2].SupportedGenerationMethods, []string{"generateContent"}) {
			t.Fatalf("unexpected gemini v1 models: %+v", outV1.Models)
		}

		// v1 single query via ?key= query param, verify secret is not leaked in logs.
		logBuf.Reset()
		reqV1Single := httptest.NewRequest(http.MethodGet, "/v1/models/pub-alpha?key="+keyMaterial, nil)
		recV1Single := httptest.NewRecorder()
		runtime.ServeHTTP(recV1Single, reqV1Single)
		if recV1Single.Code != http.StatusOK {
			t.Fatalf("v1 single status=%d body=%s", recV1Single.Code, recV1Single.Body.String())
		}
		if strings.Contains(logBuf.String(), keyMaterial) {
			t.Fatal("gateway key from ?key= query leaked in slog output")
		}
		// gemini-beta-only is 404 on v1!
		reqV1Miss := httptest.NewRequest(http.MethodGet, "/v1/models/gemini-beta-only?key="+keyMaterial, nil)
		recV1Miss := httptest.NewRecorder()
		runtime.ServeHTTP(recV1Miss, reqV1Miss)
		if recV1Miss.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for v1beta-only model on v1, got %d %s", recV1Miss.Code, recV1Miss.Body.String())
		}

		// v1beta via Authorization: Bearer (v1beta is unconditionally Gemini):
		// Target 1 has streamGenerateContent + countTokens; Target 2 has embedContent + batchEmbedContents.
		// pub-alpha and gemini-wire match BOTH Target 1 & Target 2 -> all 4 methods in fixed order!
		// gemini-beta-only matches ONLY Target 2 -> ["embedContent", "batchEmbedContents"]!
		// gemini-raw matches ONLY Target 1 -> ["generateContent", "countTokens"]!
		reqBeta := httptest.NewRequest(http.MethodGet, "/v1beta/models", nil)
		reqBeta.Header.Set("Authorization", "Bearer "+keyMaterial)
		recBeta := httptest.NewRecorder()
		runtime.ServeHTTP(recBeta, reqBeta)
		if recBeta.Code != http.StatusOK {
			t.Fatalf("v1beta status=%d body=%s", recBeta.Code, recBeta.Body.String())
		}
		var outBeta geminiModelList
		if err := json.Unmarshal(recBeta.Body.Bytes(), &outBeta); err != nil {
			t.Fatal(err)
		}
		wantBeta := []geminiModel{
			{Name: "models/gemini-beta-only", DisplayName: "gemini-beta-only", SupportedGenerationMethods: []string{"embedContent", "batchEmbedContents"}},
			{Name: "models/gemini-raw", DisplayName: "gemini-raw", SupportedGenerationMethods: []string{"generateContent", "countTokens"}},
			{Name: "models/gemini-wire", DisplayName: "gemini-wire", SupportedGenerationMethods: []string{"generateContent", "countTokens", "embedContent", "batchEmbedContents"}},
			{Name: "models/pub-alpha", DisplayName: "Public Alpha", SupportedGenerationMethods: []string{"generateContent", "countTokens", "embedContent", "batchEmbedContents"}},
		}
		if len(outBeta.Models) != len(wantBeta) {
			t.Fatalf("v1beta models=%+v\nwant %+v", outBeta.Models, wantBeta)
		}
		for i := range wantBeta {
			if outBeta.Models[i].Name != wantBeta[i].Name ||
				outBeta.Models[i].DisplayName != wantBeta[i].DisplayName ||
				!slices.Equal(outBeta.Models[i].SupportedGenerationMethods, wantBeta[i].SupportedGenerationMethods) {
				t.Fatalf("v1beta model[%d]=%+v, want %+v", i, outBeta.Models[i], wantBeta[i])
			}
		}

		// v1beta single query
		reqBetaSingle := httptest.NewRequest(http.MethodGet, "/v1beta/models/gemini-beta-only", nil)
		reqBetaSingle.Header.Set("X-Goog-Api-Key", keyMaterial)
		recBetaSingle := httptest.NewRecorder()
		runtime.ServeHTTP(recBetaSingle, reqBetaSingle)
		if recBetaSingle.Code != http.StatusOK {
			t.Fatalf("v1beta single status=%d body=%s", recBetaSingle.Code, recBetaSingle.Body.String())
		}
		var singleBeta geminiModel
		if err := json.Unmarshal(recBetaSingle.Body.Bytes(), &singleBeta); err != nil {
			t.Fatal(err)
		}
		if singleBeta.Name != "models/gemini-beta-only" || !slices.Equal(singleBeta.SupportedGenerationMethods, []string{"embedContent", "batchEmbedContents"}) {
			t.Fatalf("unexpected v1beta single: %+v", singleBeta)
		}
	})

	// 4. Updating public model DisplayName refreshes runtime plan and updates displayName output.
	t.Run("display_name_refresh_updates_plan", func(t *testing.T) {
		_, marks, err := store.PublicModel(ctx, pubMainID)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdatePublicModel(ctx, pubMainID, database.ModelEdit{
			DisplayName: &database.FieldEdit[*string]{Baseline: marks.DisplayName, Value: new("Alpha Renamed")},
		}); err != nil {
			t.Fatal(err)
		}
		if err := runtime.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/v1/models/pub-alpha", nil)
		req.Header.Set("X-Api-Key", keyMaterial)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var item anthropicModel
		if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil {
			t.Fatal(err)
		}
		if item.DisplayName != "Alpha Renamed" {
			t.Fatalf("display_name=%q, want Alpha Renamed", item.DisplayName)
		}
	})

	// 5. Verify zero observations written and never registered in inFlight (even while responding).
	if got := len(runtime.observations); got != 0 {
		t.Fatalf("expected 0 observations from local model endpoints, got %d", got)
	}
	inFlightDuringWrite := -1
	probeRec := httptest.NewRecorder()
	probeReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	probeReq.Header.Set("Authorization", "Bearer "+keyMaterial)
	runtime.ServeHTTP(&inFlightProbeWriter{
		ResponseWriter: probeRec,
		onWrite: func() {
			inFlightDuringWrite = runtime.InFlight(time.Now(), InFlightQuery{}).Total
		},
	}, probeReq)
	if probeRec.Code != http.StatusOK {
		t.Fatalf("probe status=%d body=%s", probeRec.Code, probeRec.Body.String())
	}
	if inFlightDuringWrite != 0 {
		t.Fatalf("expected 0 in-flight entries during /v1/models response write, got %d", inFlightDuringWrite)
	}
	if got := len(runtime.observations); got != 0 {
		t.Fatalf("expected 0 observations after probe, got %d", got)
	}

	// 6. Closed-loop interoperability with catalog.FetchUpstream across all 3 families & Gemini v1/v1beta.
	t.Run("catalog_fetch_upstream_interop", func(t *testing.T) {
		server := httptest.NewServer(runtime)
		t.Cleanup(server.Close)

		cases := []struct {
			name    string
			req     catalog.Request
			wantIDs []string
		}{
			{
				name: "openai_v1",
				req: catalog.Request{
					BaseURL: server.URL,
					Format:  catalog.OpenAI,
					Version: "v1",
					Header:  http.Header{"Authorization": {"Bearer " + keyMaterial}},
				},
				wantIDs: []string{"gpt-wire", "hy4-flash:free", "pub-alpha", "tencent/hy4-flash"},
			},
			{
				name: "anthropic_v1_x_api_key",
				req: catalog.Request{
					BaseURL: server.URL,
					Format:  catalog.Anthropic,
					Version: "v1",
					Header:  http.Header{"X-Api-Key": {keyMaterial}},
				},
				wantIDs: []string{"claude-raw", "claude-wire", "pub-alpha", "pub-unnamed"},
			},
			{
				name: "anthropic_v1_bearer_version",
				req: catalog.Request{
					BaseURL: server.URL,
					Format:  catalog.Anthropic,
					Version: "v1",
					Header: http.Header{
						"Authorization":     {"Bearer " + keyMaterial},
						"Anthropic-Version": {"2023-06-01"},
					},
				},
				wantIDs: []string{"claude-raw", "claude-wire", "pub-alpha", "pub-unnamed"},
			},
			{
				name: "gemini_v1",
				req: catalog.Request{
					BaseURL: server.URL,
					Format:  catalog.Gemini,
					Version: "v1",
					Header:  http.Header{"X-Goog-Api-Key": {keyMaterial}},
				},
				wantIDs: []string{"gemini-raw", "gemini-wire", "pub-alpha"},
			},
			{
				name: "gemini_v1beta",
				req: catalog.Request{
					BaseURL: server.URL,
					Format:  catalog.Gemini,
					Version: "v1beta",
					Header:  http.Header{"X-Goog-Api-Key": {keyMaterial}},
				},
				wantIDs: []string{"gemini-beta-only", "gemini-raw", "gemini-wire", "pub-alpha"},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ids, err := catalog.FetchUpstream(ctx, server.Client(), tc.req)
				if err != nil {
					t.Fatalf("FetchUpstream failed: %v", err)
				}
				if !slices.Equal(ids, tc.wantIDs) {
					t.Fatalf("FetchUpstream ids=%v, want %v", ids, tc.wantIDs)
				}
			})
		}
		if got := len(runtime.observations); got != 0 {
			t.Fatalf("expected 0 observations after FetchUpstream interop, got %d", got)
		}
	})
}

func TestModelsEndpointAuthConflictsAndInvalidPaths(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "models_auth_conflicts.db")

	_, keyMaterial, err := store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
		Upstream: database.UpstreamConfig{
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeOpenAI: {
					BaseURL:   "http://127.0.0.1:1",
					Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationResponses}: "/v1/responses"},
				},
			},
		},
		Credential: database.NewMinimalAccessCredential{
			Material:       "u-secret",
			Authentication: map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
			ModelAccess:    map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {Mode: database.ModelAccessDiscovery, Models: []string{"m1"}}},
		},
		NativePassthroughMode: database.NativePassthroughAny,
	})
	if err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		method     string
		path       string
		headers    http.Header
		wantStatus int
		wantCode   string
	}{
		{
			name:       "v1_conflict_goog_key_and_anthropic_version",
			method:     http.MethodGet,
			path:       "/v1/models",
			headers:    http.Header{"X-Goog-Api-Key": {keyMaterial}, "Anthropic-Version": {"2023-06-01"}},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:       "v1_conflict_query_key_and_anthropic_version",
			method:     http.MethodGet,
			path:       "/v1/models?key=" + keyMaterial,
			headers:    http.Header{"Anthropic-Version": {"2023-06-01"}},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_request",
		},
		{
			name:       "v1_missing_auth",
			method:     http.MethodGet,
			path:       "/v1/models",
			wantStatus: http.StatusUnauthorized,
			wantCode:   "authentication_required",
		},
		{
			name:       "v1_multi_auth_bearer_and_x_api_key",
			method:     http.MethodGet,
			path:       "/v1/models",
			headers:    http.Header{"Authorization": {"Bearer " + keyMaterial}, "X-Api-Key": {keyMaterial}},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "authentication_required",
		},
		{
			name:       "v1_multi_auth_x_api_key_and_x_goog_api_key",
			method:     http.MethodGet,
			path:       "/v1/models",
			headers:    http.Header{"X-Api-Key": {keyMaterial}, "X-Goog-Api-Key": {keyMaterial}},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "authentication_required",
		},
		{
			name:       "v1_multi_auth_bearer_and_query_key",
			method:     http.MethodGet,
			path:       "/v1/models?key=" + keyMaterial,
			headers:    http.Header{"Authorization": {"Bearer " + keyMaterial}},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "authentication_required",
		},
		{
			name:       "v1_duplicate_query_keys",
			method:     http.MethodGet,
			path:       "/v1/models?key=" + keyMaterial + "&key=" + keyMaterial,
			wantStatus: http.StatusUnauthorized,
			wantCode:   "authentication_required",
		},
		{
			name:       "v1_bad_bearer_scheme",
			method:     http.MethodGet,
			path:       "/v1/models",
			headers:    http.Header{"Authorization": {"Basic " + keyMaterial}},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "authentication_required",
		},
		{
			name:       "v1_invalid_query_encoding",
			method:     http.MethodGet,
			path:       "/v1/models?foo=%ZZ",
			headers:    http.Header{"Authorization": {"Bearer " + keyMaterial}},
			wantStatus: http.StatusBadRequest,
			wantCode:   "invalid_query",
		},
		{
			name:       "v1beta_multi_auth",
			method:     http.MethodGet,
			path:       "/v1beta/models?key=" + keyMaterial,
			headers:    http.Header{"X-Goog-Api-Key": {keyMaterial}},
			wantStatus: http.StatusUnauthorized,
			wantCode:   "authentication_required",
		},
		{
			name:       "trailing_slash_list_falls_back_404",
			method:     http.MethodGet,
			path:       "/v1/models/",
			headers:    http.Header{"Authorization": {"Bearer " + keyMaterial}},
			wantStatus: http.StatusNotFound,
			wantCode:   "operation_not_supported",
		},
		{
			name:       "trailing_slash_model_falls_back_404",
			method:     http.MethodGet,
			path:       "/v1/models/m1/",
			headers:    http.Header{"Authorization": {"Bearer " + keyMaterial}},
			wantStatus: http.StatusNotFound,
			wantCode:   "operation_not_supported",
		},
		{
			name:       "dotdot_segment_falls_back_404",
			method:     http.MethodGet,
			path:       "/v1/models/a/..%2Fb",
			headers:    http.Header{"Authorization": {"Bearer " + keyMaterial}},
			wantStatus: http.StatusNotFound,
			wantCode:   "operation_not_supported",
		},
		{
			name:       "post_models_falls_back_404",
			method:     http.MethodPost,
			path:       "/v1/models",
			headers:    http.Header{"Authorization": {"Bearer " + keyMaterial}},
			wantStatus: http.StatusNotFound,
			wantCode:   "operation_not_supported",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			for k, vals := range tc.headers {
				for _, v := range vals {
					req.Header.Add(k, v)
				}
			}
			rec := httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus || !strings.Contains(rec.Body.String(), `"`+tc.wantCode+`"`) {
				t.Fatalf("status=%d body=%s, want %d %s", rec.Code, rec.Body.String(), tc.wantStatus, tc.wantCode)
			}
			// Requests handled by modelsEndpoint never queue observations; only fallback paths do.
			if tc.wantCode != "operation_not_supported" && len(runtime.observations) != 0 {
				t.Fatalf("expected 0 observations for %s, got %d", tc.name, len(runtime.observations))
			}
			for len(runtime.observations) > 0 {
				<-runtime.observations
			}
		})
	}
}

func TestModelsEndpointModesPassthroughAndAntiShadowing(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "models_modes.db")

	if _, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
		DefaultBaseURL: new("http://127.0.0.1:1"),
		Connections: map[database.NativeInterface]database.UpstreamConnection{
			database.NativeOpenAI: {
				Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationChatCompletions}: "/v1/chat/completions"},
			},
			database.NativeAnthropic: {
				Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationMessages}: "/v1/messages"},
			},
			database.NativeGemini: {
				Endpoints: map[database.NativeEndpoint]string{{Version: "v1beta", Operation: database.OperationGenerate}: "/v1beta/models/{model}:generateContent"},
			},
		},
	}, []database.NewUpstreamCredential{{
		Material: "upstream-secret",
		Authentication: map[database.NativeInterface]database.UpstreamAuth{
			database.NativeOpenAI:    {Mode: database.UpstreamAuthBearer},
			database.NativeAnthropic: {Mode: database.UpstreamAuthBearer},
			database.NativeGemini:    {Mode: database.UpstreamAuthBearer},
		},
		ModelAccess: map[database.NativeInterface]database.ModelAccess{
			database.NativeOpenAI: {
				Mode:   database.ModelAccessDiscovery,
				Models: []string{"mapped-wire", "shadowed-public", "raw-passthrough"},
			},
		},
	}}); err != nil {
		t.Fatal(err)
	}

	// Matched public model.
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "pub-visible",
		Rules:       []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "mapped-wire"}, Enabled: new(true)}},
	}); err != nil {
		t.Fatal(err)
	}
	// Anti-shadowing test: registered public model "shadowed-public" has ZERO matches (rule matches "something-else"),
	// even though credential's ModelAccess.Models literally contains "shadowed-public"!
	if _, err := store.CreatePublicModel(ctx, database.NewPublicModel{
		RequestName: "shadowed-public",
		Rules:       []database.NewModelRule{{ModelMatch: database.ModelMatch{Mode: "exact", Pattern: "something-else"}, Enabled: new(true)}},
	}); err != nil {
		t.Fatal(err)
	}

	makeKey := func(passthroughMode database.NativePassthroughMode, mode string) string {
		t.Helper()
		profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
			NativePassthroughMode: passthroughMode,
			TargetSelection: &database.NewTargetSelection{
				Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
				Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
			},
			Routing: database.Routing{ModelListMode: mode},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, secret, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}

	keyDisabled := makeKey(database.NativePassthroughAny, database.ModelListModeDisabled)
	keyPublicOnly := makeKey(database.NativePassthroughAny, database.ModelListModePublicOnly)
	keyBothExplicit := makeKey(database.NativePassthroughAny, database.ModelListModePublicAndPassthrough)
	keyBothDefault := makeKey(database.NativePassthroughAny, "")
	keyCredModels := makeKey(database.NativePassthroughCredentialModels, database.ModelListModePublicAndPassthrough)
	keyNoPassthrough := makeKey(database.NativePassthroughDisabled, database.ModelListModePublicAndPassthrough)

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	listIDs := func(key string) []string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out openAIModelList
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(out.Data))
		for i, item := range out.Data {
			ids[i] = item.ID
		}
		return ids
	}

	// 1. disabled -> 404 model_list_disabled on BOTH list and single lookup.
	for _, path := range []string{"/v1/models", "/v1/models/pub-visible"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+keyDisabled)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"model_list_disabled"`) {
			t.Fatalf("GET %s disabled status=%d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	// 2. public_only -> only matched public models.
	if got := listIDs(keyPublicOnly); !slices.Equal(got, []string{"pub-visible"}) {
		t.Fatalf("public_only got=%v, want [pub-visible]", got)
	}

	// 3. public_and_passthrough_models (explicit and omitted default) with passthrough=true:
	// includes pub-visible, mapped-wire, raw-passthrough, and MUST NOT leak shadowed-public!
	wantWithPassthrough := []string{"mapped-wire", "pub-visible", "raw-passthrough"}
	if got := listIDs(keyBothExplicit); !slices.Equal(got, wantWithPassthrough) {
		t.Fatalf("explicit public_and_passthrough got=%v, want %v", got, wantWithPassthrough)
	}
	if got := listIDs(keyBothDefault); !slices.Equal(got, wantWithPassthrough) {
		t.Fatalf("default omitted mode got=%v, want %v", got, wantWithPassthrough)
	}

	// Single query for shadowed-public must also return 404 model_not_found.
	shadowReq := httptest.NewRequest(http.MethodGet, "/v1/models/shadowed-public", nil)
	shadowReq.Header.Set("Authorization", "Bearer "+keyBothExplicit)
	shadowRec := httptest.NewRecorder()
	runtime.ServeHTTP(shadowRec, shadowReq)
	if shadowRec.Code != http.StatusNotFound || !strings.Contains(shadowRec.Body.String(), `"model_not_found"`) {
		t.Fatalf("shadowed-public lookup status=%d body=%s", shadowRec.Code, shadowRec.Body.String())
	}

	// 4. public_and_passthrough_models with profile NativePassthroughMode=credential_models merges passthrough models,
	// while NativePassthroughMode=disabled behaves like public_only.
	if got := listIDs(keyCredModels); !slices.Equal(got, wantWithPassthrough) {
		t.Fatalf("passthrough=credential_models got=%v, want %v", got, wantWithPassthrough)
	}
	// Single query for raw-passthrough under credential_models succeeds, and under disabled returns 404.
	credSingleReq := httptest.NewRequest(http.MethodGet, "/v1/models/raw-passthrough", nil)
	credSingleReq.Header.Set("Authorization", "Bearer "+keyCredModels)
	credSingleRec := httptest.NewRecorder()
	runtime.ServeHTTP(credSingleRec, credSingleReq)
	if credSingleRec.Code != http.StatusOK {
		t.Fatalf("credential_models /v1/models/raw-passthrough status=%d body=%s", credSingleRec.Code, credSingleRec.Body.String())
	}
	disabledSingleReq := httptest.NewRequest(http.MethodGet, "/v1/models/raw-passthrough", nil)
	disabledSingleReq.Header.Set("Authorization", "Bearer "+keyNoPassthrough)
	disabledSingleRec := httptest.NewRecorder()
	runtime.ServeHTTP(disabledSingleRec, disabledSingleReq)
	if disabledSingleRec.Code != http.StatusNotFound || !strings.Contains(disabledSingleRec.Body.String(), `"model_not_found"`) {
		t.Fatalf("disabled /v1/models/raw-passthrough status=%d body=%s", disabledSingleRec.Code, disabledSingleRec.Body.String())
	}
	if got := listIDs(keyNoPassthrough); !slices.Equal(got, []string{"pub-visible"}) {
		t.Fatalf("passthrough=disabled got=%v, want [pub-visible]", got)
	}

	// 5. Empty list serialization across all three families uses [] rather than null.
	for _, tc := range []struct {
		name      string
		path      string
		headers   http.Header
		wantExact string
	}{
		{
			name:      "anthropic_empty",
			path:      "/v1/models",
			headers:   http.Header{"X-Api-Key": {keyBothExplicit}},
			wantExact: `{"data":[],"first_id":null,"last_id":null,"has_more":false}`,
		},
		{
			name:      "gemini_empty",
			path:      "/v1beta/models",
			headers:   http.Header{"X-Goog-Api-Key": {keyBothExplicit}},
			wantExact: `{"models":[]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Header = tc.headers.Clone()
			rec := httptest.NewRecorder()
			runtime.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != tc.wantExact {
				t.Fatalf("status=%d body=%s, want %s", rec.Code, strings.TrimSpace(rec.Body.String()), tc.wantExact)
			}
		})
	}
}

func TestModelsEndpointRealtimeRestrictionVsCooldownAndConcurrency(t *testing.T) {
	ctx := t.Context()
	store, _ := openGatewayTestStore(t, "models_restrictions.db")

	createGroup := func(model string) (int64, int64) {
		t.Helper()
		res, err := store.CreateUpstreamAccessGroup(ctx, database.UpstreamConfig{
			DefaultBaseURL: new("http://127.0.0.1:1"),
			Connections: map[database.NativeInterface]database.UpstreamConnection{
				database.NativeOpenAI: {
					Endpoints: map[database.NativeEndpoint]string{{Version: "v1", Operation: database.OperationChatCompletions}: "/v1/chat/completions"},
				},
			},
			RuntimeSettings: database.UpstreamRuntime{
				ConcurrencyLimit:     1,
				CooldownMilliseconds: 60_000,
				CooldownStatuses:     []int{http.StatusServiceUnavailable},
			},
		}, []database.NewUpstreamCredential{{
			Material:         "secret-" + model,
			ConcurrencyLimit: 1,
			Authentication:   map[database.NativeInterface]database.UpstreamAuth{database.NativeOpenAI: {Mode: database.UpstreamAuthBearer}},
			ModelAccess:      map[database.NativeInterface]database.ModelAccess{database.NativeOpenAI: {Mode: database.ModelAccessDiscovery, Models: []string{model}}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return res.UpstreamID, res.CredentialIDs[0]
	}

	upstreamA, credA := createGroup("model-a")
	upstreamB, credB := createGroup("model-b")

	profileID, err := store.CreateRequestProfile(ctx, database.NewRequestProfile{
		NativePassthroughMode: database.NativePassthroughAny,
		TargetSelection: &database.NewTargetSelection{
			Upstream:   database.NewTargetRange{AllowMode: database.TargetAllowAll},
			Credential: database.NewTargetRange{AllowMode: database.TargetAllowAll},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, keyMaterial, err := store.CreateGatewayKey(ctx, database.NewGatewayKey{RequestProfileID: profileID})
	if err != nil {
		t.Fatal(err)
	}

	runtime := NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	listOpenAI := func() []string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+keyMaterial)
		rec := httptest.NewRecorder()
		runtime.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out openAIModelList
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(out.Data))
		for i, item := range out.Data {
			ids[i] = item.ID
		}
		return ids
	}

	if got := listOpenAI(); !slices.Equal(got, []string{"model-a", "model-b"}) {
		t.Fatalf("initial models=%v, want [model-a model-b]", got)
	}

	// Put target A into cooldown AND fill target B's concurrency slots (limit=1).
	// Neither cooldown nor concurrency saturation may hide models from /v1/models!
	key, profile, err := runtime.pin(keyMaterial)
	if err != nil {
		t.Fatal(err)
	}
	op := operation{native: database.NativeOpenAI, endpoint: database.NativeEndpoint{Version: "v1", Operation: database.OperationChatCompletions}}
	var targetA, targetB target
	for _, tgt := range profile.targets {
		if tgt.credential.ID == credA {
			targetA = tgt
		}
		if tgt.credential.ID == credB {
			targetB = tgt
		}
	}
	runtime.noteUpstreamOutcome(targetA, op, "model-a", http.StatusServiceUnavailable)
	if runtime.available(targetA, op, "model-a") {
		t.Fatal("expected targetA to be in cooldown")
	}
	_, releaseB, err := runtime.begin(ctx, key, targetB, op, "model-b")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseB()
	if runtime.available(targetB, op, "model-b") {
		t.Fatal("expected targetB concurrency to be saturated")
	}
	if got := listOpenAI(); !slices.Equal(got, []string{"model-a", "model-b"}) {
		t.Fatalf("cooldown/busy must not hide models, got=%v", got)
	}

	// Disabling credential A immediately removes model-a from /v1/models.
	_, credAMarks, err := store.GetUpstreamCredentialForEdit(ctx, credA)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := runtime.SetRestriction(ctx, database.Restriction{
		Kind:     database.RestrictCredential,
		ID:       credA,
		Baseline: credAMarks.Enabled,
	}, false, false); err != nil {
		t.Fatal(err)
	}
	if got := listOpenAI(); !slices.Equal(got, []string{"model-b"}) {
		t.Fatalf("after disabling credA got=%v, want [model-b]", got)
	}

	// Disabling upstream B immediately removes model-b -> empty array [] (not null).
	_, upstreamBMarks, err := store.GetUpstreamForEdit(ctx, upstreamB)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := runtime.SetRestriction(ctx, database.Restriction{
		Kind:     database.RestrictUpstream,
		ID:       upstreamB,
		Baseline: upstreamBMarks.Enabled,
	}, false, false); err != nil {
		t.Fatal(err)
	}
	reqEmpty := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	reqEmpty.Header.Set("Authorization", "Bearer "+keyMaterial)
	recEmpty := httptest.NewRecorder()
	runtime.ServeHTTP(recEmpty, reqEmpty)
	if recEmpty.Code != http.StatusOK || strings.TrimSpace(recEmpty.Body.String()) != `{"object":"list","data":[]}` {
		t.Fatalf("expected empty OpenAI list JSON, got %d %s", recEmpty.Code, recEmpty.Body.String())
	}

	// Re-enabling upstream A / credential A restores model-a.
	_, credAMarks2, err := store.GetUpstreamCredentialForEdit(ctx, credA)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := runtime.SetRestriction(ctx, database.Restriction{
		Kind:     database.RestrictCredential,
		ID:       credA,
		Baseline: credAMarks2.Enabled,
	}, true, false); err != nil {
		t.Fatal(err)
	}
	if got := listOpenAI(); !slices.Equal(got, []string{"model-a"}) {
		t.Fatalf("after re-enabling credA got=%v, want [model-a]", got)
	}
	// Deleting upstream A immediately removes model-a as well.
	if _, err := runtime.DeleteTarget(ctx, database.Restriction{Kind: database.RestrictUpstream, ID: upstreamA}); err != nil {
		t.Fatal(err)
	}
	if got := listOpenAI(); len(got) != 0 {
		t.Fatalf("after deleting upstreamA got=%v, want empty", got)
	}
}

type inFlightProbeWriter struct {
	http.ResponseWriter
	onWrite func()
}

func (w *inFlightProbeWriter) WriteHeader(status int) {
	if w.onWrite != nil {
		w.onWrite()
		w.onWrite = nil
	}
	w.ResponseWriter.WriteHeader(status)
}
