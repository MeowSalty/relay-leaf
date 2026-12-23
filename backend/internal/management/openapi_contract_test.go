package management

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
)

func assertProblemContentType(t *testing.T, res *httptest.ResponseRecorder) {
	t.Helper()
	ct := res.Header().Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || mediaType != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want application/problem+json (status=%d body=%s)", ct, res.Code, res.Body.String())
	}
}

func decodeProblemResponse(t *testing.T, res *httptest.ResponseRecorder, wantStatus int, wantCode ProblemCode) Problem {
	t.Helper()
	if res.Code != wantStatus {
		t.Fatalf("status = %d, want %d (body=%s)", res.Code, wantStatus, res.Body.String())
	}
	assertProblemContentType(t, res)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(res.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode problem JSON object failed: %v (body=%s)", err, res.Body.String())
	}
	if _, hasNestedError := raw["error"]; hasNestedError {
		t.Fatalf("response used nested error envelope instead of flat RFC 9457 Problem: %s", res.Body.String())
	}
	var prob Problem
	if err := json.Unmarshal(res.Body.Bytes(), &prob); err != nil {
		t.Fatalf("decode RFC 9457 Problem failed: %v (body=%s)", err, res.Body.String())
	}
	if prob.Type != "about:blank" || prob.Title == "" || prob.Status != wantStatus || prob.Detail == "" {
		t.Fatalf("incomplete RFC 9457 Problem: %+v (body=%s)", prob, res.Body.String())
	}
	if wantCode != "" && prob.Code != wantCode {
		t.Fatalf("problem.code = %q, want %q (body=%s)", prob.Code, wantCode, res.Body.String())
	}
	return prob
}

func assertJSONEmptyObject(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	trimmed := bytes.TrimSpace(raw)
	if !bytes.Equal(trimmed, []byte("{}")) {
		t.Fatalf("%s = %s, want empty JSON object {}", label, string(trimmed))
	}
}

func assertJSONEmptyArray(t *testing.T, label string, raw json.RawMessage) {
	t.Helper()
	trimmed := bytes.TrimSpace(raw)
	if !bytes.Equal(trimmed, []byte("[]")) {
		t.Fatalf("%s = %s, want empty JSON array []", label, string(trimmed))
	}
}

func TestOpenAPISpecCompleteness(t *testing.T) {
	spec := OpenAPISpec()
	if spec == nil {
		t.Fatal("OpenAPISpec() returned nil")
	}
	if spec.OpenAPI != "3.1.0" {
		t.Fatalf("OpenAPI version = %q, want 3.1.0", spec.OpenAPI)
	}

	raw, err := json.Marshal(spec)
	if err != nil || len(raw) == 0 {
		t.Fatalf("json.Marshal(OpenAPISpec()) failed: %v (len=%d)", err, len(raw))
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("OpenAPI JSON is not valid JSON: %v", err)
	}
	if doc["openapi"] != "3.1.0" {
		t.Fatalf("marshaled openapi = %v, want 3.1.0", doc["openapi"])
	}

	opCount := 0
	seenOpIDs := make(map[string]string)
	for path, item := range spec.Paths {
		if item == nil {
			continue
		}
		methods := []struct {
			name string
			op   *huma.Operation
		}{
			{http.MethodGet, item.Get},
			{http.MethodPost, item.Post},
			{http.MethodPut, item.Put},
			{http.MethodPatch, item.Patch},
			{http.MethodDelete, item.Delete},
			{http.MethodHead, item.Head},
			{http.MethodOptions, item.Options},
			{http.MethodTrace, item.Trace},
		}
		for _, m := range methods {
			if m.op == nil {
				continue
			}
			opCount++
			key := m.name + " " + path
			if m.op.OperationID == "" {
				t.Errorf("operation %s missing OperationID", key)
			} else if prev, dup := seenOpIDs[m.op.OperationID]; dup {
				t.Errorf("duplicate OperationID %q on %s and %s", m.op.OperationID, prev, key)
			} else {
				seenOpIDs[m.op.OperationID] = key
			}
			if len(m.op.Security) == 0 {
				t.Errorf("operation %s has empty Security requirement list", key)
			}
		}
	}
	const wantOperations = 88
	if opCount != wantOperations {
		t.Fatalf("OpenAPI operation count = %d, want %d", opCount, wantOperations)
	}

	requiredPaths := []string{
		"/session",
		"/status",
		"/accounts",
		"/admin-tokens",
		"/admin-tokens/current",
		"/upstreams",
		"/upstreams/{id}",
		"/credentials",
		"/request-profiles",
		"/gateway-keys",
		"/proxies",
		"/models",
		"/models/{id}/rules/{rule_id}",
		"/policies",
		"/observations",
		"/observations/analytics",
		"/observations/{id}/diagnostics",
		"/runtime/health",
		"/runtime/in-flight/{id}/diagnostics",
		"/runtime/cooldowns/clear",
		"/runtime/log-level",
		"/system/settings",
		"/system/overview",
		"/system/maintenance/cleanup",
		"/catalog",
		"/catalog/refresh",
		"/upstream-models/preview",
		"/upstream-models/filter-preview",
		"/minimal-access",
		"/upstream-access",
		"/labels/rename-preview",
		"/labels/rename",
		"/publication",
	}
	for _, path := range requiredPaths {
		if spec.Paths[path] == nil {
			t.Errorf("OpenAPI spec missing required path %q", path)
		}
	}

	if spec.Components == nil {
		t.Fatal("OpenAPI spec missing Components")
	}
	for _, scheme := range []string{"sessionCookie", "adminToken"} {
		if spec.Components.SecuritySchemes[scheme] == nil {
			t.Errorf("OpenAPI Components.SecuritySchemes missing %q", scheme)
		}
	}

	if spec.Components.Schemas == nil {
		t.Fatal("OpenAPI Components.Schemas is nil")
	}
	problemSchema := spec.Components.Schemas.Map()["Problem"]
	if problemSchema == nil {
		t.Fatal("OpenAPI Components.Schemas missing Problem schema")
	}
	for _, prop := range []string{"type", "title", "status", "detail", "code"} {
		if problemSchema.Properties[prop] == nil {
			t.Errorf("OpenAPI Problem schema missing property %q", prop)
		}
	}
}

func TestRFC9457ErrorResponsesAndStrictJSON(t *testing.T) {
	store := newManagementTestStore(t)
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)
	session := managementTestSession(t, admin)

	tokRes := adminCall(admin, http.MethodPost, "/admin-tokens", `{"display_name":"contract-token","scopes":["read","config:write"]}`, session)
	if tokRes.Code != http.StatusCreated {
		t.Fatalf("create contract token: %d %s", tokRes.Code, tokRes.Body)
	}
	var tokOut struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(tokRes.Body.Bytes(), &tokOut); err != nil || tokOut.Token == "" {
		t.Fatalf("decode contract token: %v %s", err, tokRes.Body)
	}

	t.Run("unauthenticated", func(t *testing.T) {
		res := adminCall(admin, http.MethodGet, "/upstreams", "", nil)
		decodeProblemResponse(t, res, http.StatusUnauthorized, CodeAuthenticationRequired)
	})

	t.Run("unknown_json_field", func(t *testing.T) {
		res := adminCall(admin, http.MethodPost, "/upstreams", `{"display_name":"x","bogus_field":123}`, session)
		decodeProblemResponse(t, res, http.StatusBadRequest, CodeInvalidInput)
	})

	t.Run("trailing_json_garbage", func(t *testing.T) {
		res := adminCall(admin, http.MethodPost, "/upstreams", `{}{}`, session)
		decodeProblemResponse(t, res, http.StatusBadRequest, CodeInvalidInput)
	})

	t.Run("invalid_content_type", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+Prefix+"/upstreams", strings.NewReader(`{"display_name":"x"}`))
		req.Header.Set("Content-Type", "text/plain")
		req.AddCookie(session)
		rec := httptest.NewRecorder()
		admin.ServeHTTP(rec, req)
		decodeProblemResponse(t, rec, http.StatusBadRequest, CodeInvalidInput)
	})

	t.Run("wrong_method_unauthenticated_no_allow_leak", func(t *testing.T) {
		res := adminCall(admin, http.MethodPut, "/system/settings", `{}`, nil)
		decodeProblemResponse(t, res, http.StatusUnauthorized, CodeAuthenticationRequired)
		if allow := res.Header().Get("Allow"); allow != "" {
			t.Fatalf("unauthenticated PUT /system/settings leaked Allow=%q", allow)
		}
	})

	t.Run("wrong_method_bearer_no_allow_leak", func(t *testing.T) {
		res := bearerCall(admin, http.MethodPut, "/system/settings", `{}`, "Bearer "+tokOut.Token, nil, nil)
		decodeProblemResponse(t, res, http.StatusForbidden, CodeForbidden)
		if allow := res.Header().Get("Allow"); allow != "" {
			t.Fatalf("bearer PUT /system/settings leaked Allow=%q", allow)
		}
	})

	t.Run("wrong_method_session_405_with_allow", func(t *testing.T) {
		res := adminCall(admin, http.MethodPut, "/system/settings", `{}`, session)
		decodeProblemResponse(t, res, http.StatusMethodNotAllowed, CodeMethodNotAllowed)
		if allow := res.Header().Get("Allow"); allow == "" {
			t.Fatalf("authenticated session PUT /system/settings missing Allow header")
		}
	})

	t.Run("unknown_path_session_404", func(t *testing.T) {
		res := adminCall(admin, http.MethodGet, "/no-such-route", "", session)
		decodeProblemResponse(t, res, http.StatusNotFound, CodeNotFound)
	})

	t.Run("management_panic_recovery", func(t *testing.T) {
		handler := logging.HTTPMiddleware(logging.Discard(), "management", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("boom")
		}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+Prefix+"/status", nil))
		decodeProblemResponse(t, rec, http.StatusInternalServerError, CodeInternalError)
	})
}

func TestNormalizedJSONShapes(t *testing.T) {
	store := newManagementTestStore(t)
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	admin := New(store, runtime)
	session := managementTestSession(t, admin)

	t.Run("uniform_empty_body_post", func(t *testing.T) {
		tokRes := adminCall(admin, http.MethodPost, "/admin-tokens", `{"display_name":"revoke-shape-test","scopes":["read"]}`, session)
		if tokRes.Code != http.StatusCreated {
			t.Fatalf("create token: %d %s", tokRes.Code, tokRes.Body)
		}
		var tokOut struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(tokRes.Body.Bytes(), &tokOut); err != nil || tokOut.ID == "" {
			t.Fatalf("decode token id: %v %s", err, tokRes.Body)
		}

		// Empty body without Content-Type succeeds.
		revokePath := "/admin-tokens/" + tokOut.ID + "/revoke"
		if res := adminCall(admin, http.MethodPost, revokePath, "", session); res.Code != http.StatusOK {
			t.Fatalf("POST %s with empty body = %d %s, want 200", revokePath, res.Code, res.Body)
		}
		// Empty JSON object `{}` with application/json succeeds (idempotent).
		if res := adminCall(admin, http.MethodPost, revokePath, `{}`, session); res.Code != http.StatusOK {
			t.Fatalf("POST %s with {} = %d %s, want 200", revokePath, res.Code, res.Body)
		}
		// Unknown field rejected with 400 invalid_input.
		badRevoke := adminCall(admin, http.MethodPost, revokePath, `{"unknown":1}`, session)
		decodeProblemResponse(t, badRevoke, http.StatusBadRequest, CodeInvalidInput)

		// Stub models.dev client so POST /catalog/refresh performs no external network I/O.
		previousClient := http.DefaultClient
		http.DefaultClient = &http.Client{Transport: modelsDevFixture(`{"models":{"lab/base":{"id":"lab/base"}},"providers":{}}`)}
		t.Cleanup(func() { http.DefaultClient = previousClient })

		if res := adminCall(admin, http.MethodPost, "/catalog/refresh", "", session); res.Code != http.StatusOK {
			t.Fatalf("POST /catalog/refresh with empty body = %d %s, want 200", res.Code, res.Body)
		}
		if res := adminCall(admin, http.MethodPost, "/catalog/refresh", `{}`, session); res.Code != http.StatusOK {
			t.Fatalf("POST /catalog/refresh with {} = %d %s, want 200", res.Code, res.Body)
		}
		badRefresh := adminCall(admin, http.MethodPost, "/catalog/refresh", `{"unknown":1}`, session)
		decodeProblemResponse(t, badRefresh, http.StatusBadRequest, CodeInvalidInput)
	})

	t.Run("uniform_observation_coverage_object", func(t *testing.T) {
		ts := time.Now().UTC().Truncate(time.Second)
		obsID := "obs-coverage-check"
		obsRaw, err := json.Marshal(observation.Request{
			ID:        obsID,
			StartedAt: ts,
			CallerID:  1,
			Stage:     "delivery",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveObservation(t.Context(), obsID, ts, 1, obsRaw); err != nil {
			t.Fatal(err)
		}

		endpoints := []string{
			"/observations",
			"/observations/stats?view=delivery",
			"/observations/attempts",
			"/observations/attempts/stats",
			"/observations/analytics",
			"/observations/" + obsID + "/diagnostics",
		}
		for _, ep := range endpoints {
			res := adminCall(admin, http.MethodGet, ep, "", session)
			if res.Code != http.StatusOK {
				t.Fatalf("GET %s = %d %s, want 200", ep, res.Code, res.Body)
			}
			var doc map[string]json.RawMessage
			if err := json.Unmarshal(res.Body.Bytes(), &doc); err != nil {
				t.Fatalf("GET %s decode object: %v (%s)", ep, err, res.Body)
			}
			covRaw := bytes.TrimSpace(doc["coverage"])
			if len(covRaw) == 0 || covRaw[0] != '{' {
				t.Fatalf("GET %s coverage = %s, want JSON object", ep, string(covRaw))
			}
			var covFields map[string]json.RawMessage
			if err := json.Unmarshal(covRaw, &covFields); err != nil {
				t.Fatalf("GET %s decode coverage fields: %v (%s)", ep, err, string(covRaw))
			}
			gapsRaw := bytes.TrimSpace(covFields["known_gaps"])
			if len(gapsRaw) == 0 || gapsRaw[0] != '[' {
				t.Fatalf("GET %s coverage.known_gaps = %s, want non-null JSON array", ep, string(gapsRaw))
			}
			var cov ObservationCoverage
			if err := json.Unmarshal(covRaw, &cov); err != nil {
				t.Fatalf("GET %s decode ObservationCoverage: %v (%s)", ep, err, string(covRaw))
			}
			if cov.State != "unverified" || cov.Scope != "global" || cov.KnownGaps == nil {
				t.Fatalf("GET %s unexpected coverage: %+v", ep, cov)
			}
		}
	})

	t.Run("non_null_empty_collections_on_upstream_and_credential", func(t *testing.T) {
		// Upstream with no labels, connections, or policy_bindings.
		upEmptyRes := adminCall(admin, http.MethodPost, "/upstreams", `{"display_name":"empty-collections"}`, session)
		if upEmptyRes.Code != http.StatusCreated {
			t.Fatalf("POST /upstreams empty: %d %s", upEmptyRes.Code, upEmptyRes.Body)
		}
		var upEmptyID struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(upEmptyRes.Body.Bytes(), &upEmptyID); err != nil || upEmptyID.ID == "" {
			t.Fatalf("decode empty upstream id: %v %s", err, upEmptyRes.Body)
		}
		upGet := adminCall(admin, http.MethodGet, "/upstreams/"+upEmptyID.ID, "", session)
		if upGet.Code != http.StatusOK {
			t.Fatalf("GET /upstreams/%s: %d %s", upEmptyID.ID, upGet.Code, upGet.Body)
		}
		var upDetail struct {
			Item map[string]json.RawMessage `json:"item"`
		}
		if err := json.Unmarshal(upGet.Body.Bytes(), &upDetail); err != nil {
			t.Fatalf("decode empty upstream detail: %v (%s)", err, upGet.Body)
		}
		assertJSONEmptyArray(t, "upstream.item.labels", upDetail.Item["labels"])
		assertJSONEmptyArray(t, "upstream.item.policy_bindings", upDetail.Item["policy_bindings"])
		assertJSONEmptyObject(t, "upstream.item.connections", upDetail.Item["connections"])
		assertJSONEmptyObject(t, "upstream.item.effective_connections", upDetail.Item["effective_connections"])

		// Upstream with a connection that has no endpoints.
		upConnRes := adminCall(admin, http.MethodPost, "/upstreams", `{"display_name":"empty-endpoints","connections":{"openai":{"base_url":"https://api.example.com"}}}`, session)
		if upConnRes.Code != http.StatusCreated {
			t.Fatalf("POST /upstreams conn: %d %s", upConnRes.Code, upConnRes.Body)
		}
		var upConnID struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(upConnRes.Body.Bytes(), &upConnID); err != nil || upConnID.ID == "" {
			t.Fatalf("decode conn upstream id: %v %s", err, upConnRes.Body)
		}
		upConnGet := adminCall(admin, http.MethodGet, "/upstreams/"+upConnID.ID, "", session)
		if upConnGet.Code != http.StatusOK {
			t.Fatalf("GET /upstreams/%s: %d %s", upConnID.ID, upConnGet.Code, upConnGet.Body)
		}
		var upConnDetail struct {
			Item struct {
				Connections          map[string]map[string]json.RawMessage `json:"connections"`
				EffectiveConnections map[string]map[string]json.RawMessage `json:"effective_connections"`
			} `json:"item"`
		}
		if err := json.Unmarshal(upConnGet.Body.Bytes(), &upConnDetail); err != nil {
			t.Fatalf("decode conn upstream detail: %v (%s)", err, upConnGet.Body)
		}
		assertJSONEmptyObject(t, "upstream.item.connections.openai.endpoints", upConnDetail.Item.Connections["openai"]["endpoints"])
		assertJSONEmptyObject(t, "upstream.item.effective_connections.openai.urls", upConnDetail.Item.EffectiveConnections["openai"]["urls"])

		// Credential with no labels, authentication, model_access, or policy_bindings.
		credRes := adminCall(admin, http.MethodPost, "/credentials", fmt.Sprintf(`{"upstream_id":%q,"material":"sk-empty-maps-credential"}`, upEmptyID.ID), session)
		if credRes.Code != http.StatusCreated {
			t.Fatalf("POST /credentials: %d %s", credRes.Code, credRes.Body)
		}
		var credID struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(credRes.Body.Bytes(), &credID); err != nil || credID.ID == "" {
			t.Fatalf("decode credential id: %v %s", err, credRes.Body)
		}
		credGet := adminCall(admin, http.MethodGet, "/credentials/"+credID.ID, "", session)
		if credGet.Code != http.StatusOK {
			t.Fatalf("GET /credentials/%s: %d %s", credID.ID, credGet.Code, credGet.Body)
		}
		var credDetail struct {
			Item map[string]json.RawMessage `json:"item"`
		}
		if err := json.Unmarshal(credGet.Body.Bytes(), &credDetail); err != nil {
			t.Fatalf("decode credential detail: %v (%s)", err, credGet.Body)
		}
		assertJSONEmptyArray(t, "credential.item.labels", credDetail.Item["labels"])
		assertJSONEmptyArray(t, "credential.item.policy_bindings", credDetail.Item["policy_bindings"])
		assertJSONEmptyObject(t, "credential.item.authentication", credDetail.Item["authentication"])
		assertJSONEmptyObject(t, "credential.item.model_access", credDetail.Item["model_access"])
	})
}
