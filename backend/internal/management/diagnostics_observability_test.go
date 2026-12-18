package management

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/observation"
)

func TestProfileSaveUpstreamErrorTextPatchAndInFlightDiagnosticsAPI(t *testing.T) {
	ctx := t.Context()
	store, err := database.Open(ctx, database.Config{SQLitePath: filepath.Join(t.TempDir(), "diag_api.db")}, database.ReadWriteCreate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Initialize(ctx, "keeper", []byte("keeper-password")); err != nil {
		t.Fatal(err)
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		runtime.Observe(workerCtx)
	}()
	t.Cleanup(func() {
		stopWorker()
		<-workerDone
	})

	admin := New(store, runtime)
	login := adminCall(admin, http.MethodPost, "/session", `{"username":"keeper","password":"keeper-password"}`, nil)
	if login.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", login.Code, login.Body)
	}
	cookie := login.Result().Cookies()[0]

	const (
		upstreamSecret = "UPSTREAM_CRED_SECRET_MGMT_987"
		errSnippet     = "UPSTREAM_QUOTA_DETAIL_FOR_MGMT_TEST"
	)
	inBackup := make(chan struct{})
	releaseBackup := make(chan struct{})

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"`+errSnippet+` token `+upstreamSecret+`"}}`)
	}))
	t.Cleanup(primary.Close)

	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(inBackup)
		<-releaseBackup
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"resp_mgmt","model":"gpt-4o","status":"completed"}`)
	}))
	t.Cleanup(backup.Close)

	createUpstream := func(url string) string {
		t.Helper()
		resp := adminCall(admin, http.MethodPost, "/upstream-access", `{
			"upstream":{"connections":{"openai":{"base_url":"`+url+`","endpoints":{"v1/responses":"/v1/responses"}}}},
			"credentials":[{"authentication":{"openai":{"mode":"bearer"}},"material":"`+upstreamSecret+`","model_access":{"openai":{"mode":"discovery","models":["gpt-4o"]}}}]
		}`, cookie)
		if resp.Code != http.StatusCreated {
			t.Fatalf("create upstream failed: %d %s", resp.Code, resp.Body)
		}
		var out struct {
			UpstreamID string `json:"upstream_id"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.UpstreamID
	}
	primaryID := createUpstream(primary.URL)
	backupID := createUpstream(backup.URL)

	// Create profile with save_upstream_error_text=false (default).
	createProfileBody := `{
		"display_name": "Diag Profile",
		"native_passthrough_mode": "any",
		"target_selection": {
			"upstream": {"allow_mode": "all", "allow": [], "exclude": []},
			"credential": {"allow_mode": "all", "allow": [], "exclude": []}
		},
		"routing": {
			"selection": "priority",
			"upstream_priorities": {"` + primaryID + `": 10, "` + backupID + `": 1},
			"allow_retries": true,
			"max_attempts": 2,
			"failover_statuses": [429]
		}
	}`
	createdProf := adminCall(admin, http.MethodPost, "/request-profiles", createProfileBody, cookie)
	if createdProf.Code != http.StatusCreated {
		t.Fatalf("create profile failed: %d %s", createdProf.Code, createdProf.Body)
	}
	var profCreated struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(createdProf.Body.Bytes(), &profCreated)

	// GET profile -> verify save_upstream_error_text is false, then PATCH to true!
	getProf := adminCall(admin, http.MethodGet, "/request-profiles/"+profCreated.ID, "", cookie)
	if getProf.Code != http.StatusOK {
		t.Fatalf("get profile failed: %d %s", getProf.Code, getProf.Body)
	}
	var profDetail struct {
		Item struct {
			Routing database.Routing `json:"routing"`
		} `json:"item"`
		Marks map[string]any `json:"marks"`
	}
	if err := json.Unmarshal(getProf.Body.Bytes(), &profDetail); err != nil {
		t.Fatal(err)
	}
	if profDetail.Item.Routing.SaveUpstreamErrorText {
		t.Fatal("expected save_upstream_error_text=false initially")
	}

	nextRouting := profDetail.Item.Routing
	nextRouting.SaveUpstreamErrorText = true
	patchBody, _ := json.Marshal(map[string]any{
		"routing": map[string]any{
			"baseline": profDetail.Marks["routing"],
			"value":    nextRouting,
		},
	})
	patched := adminCall(admin, http.MethodPatch, "/request-profiles/"+profCreated.ID, string(patchBody), cookie)
	if patched.Code != http.StatusOK {
		t.Fatalf("patch profile failed: %d %s", patched.Code, patched.Body)
	}
	getProf2 := adminCall(admin, http.MethodGet, "/request-profiles/"+profCreated.ID, "", cookie)
	var profDetail2 struct {
		Item struct {
			Routing database.Routing `json:"routing"`
		} `json:"item"`
	}
	_ = json.Unmarshal(getProf2.Body.Bytes(), &profDetail2)
	if !profDetail2.Item.Routing.SaveUpstreamErrorText {
		t.Fatalf("expected save_upstream_error_text=true after PATCH, got %s", getProf2.Body)
	}

	// Create gateway key bound to the profile.
	keyResp := adminCall(admin, http.MethodPost, "/gateway-keys", `{"request_profile_id":"`+profCreated.ID+`"}`, cookie)
	if keyResp.Code != http.StatusCreated {
		t.Fatalf("create gateway key failed: %d %s", keyResp.Code, keyResp.Body)
	}
	var keyOut struct {
		Material string `json:"material"`
	}
	_ = json.Unmarshal(keyResp.Body.Bytes(), &keyOut)

	gw := httptest.NewServer(runtime)
	t.Cleanup(gw.Close)

	reqDone := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, gw.URL+"/v1/responses", strings.NewReader(`{"model":"gpt-4o"}`))
		if err != nil {
			reqDone <- err
			return
		}
		req.Header.Set("Authorization", "Bearer "+keyOut.Material)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			reqDone <- err
			return
		}
		defer func() { _ = resp.Body.Close() }()
		_, err = io.Copy(io.Discard, resp.Body)
		reqDone <- err
	}()

	<-inBackup

	// 1. GET /runtime/in-flight exposes completed_attempts without leaking raw text.
	inFlightResp := adminCall(admin, http.MethodGet, "/runtime/in-flight", "", cookie)
	if inFlightResp.Code != http.StatusOK {
		t.Fatalf("GET /runtime/in-flight failed: %d %s", inFlightResp.Code, inFlightResp.Body)
	}
	if strings.Contains(inFlightResp.Body.String(), errSnippet) || strings.Contains(inFlightResp.Body.String(), upstreamSecret) {
		t.Fatalf("GET /runtime/in-flight leaked diagnostic text: %s", inFlightResp.Body)
	}
	var snap gateway.InFlightSnapshot
	if err := json.Unmarshal(inFlightResp.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Total != 1 || len(snap.Items) != 1 || len(snap.Items[0].CompletedAttempts) != 1 ||
		snap.Items[0].CompletedAttempts[0].Status != 429 ||
		snap.Items[0].CompletedAttempts[0].UpstreamErrorCode != "rate_limit_exceeded" ||
		!snap.Items[0].CompletedAttempts[0].HasDiagnosticText ||
		snap.Items[0].DiagnosticCount != 1 || !snap.Items[0].HasDiagnosticText {
		t.Fatalf("unexpected in-flight snapshot: %+v", snap)
	}
	reqID := snap.Items[0].ID

	// 2. GET /runtime/in-flight/{id}/diagnostics invalid text param -> 400.
	if bad := adminCall(admin, http.MethodGet, "/runtime/in-flight/"+reqID+"/diagnostics?text=maybe", "", cookie); bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid text param, got %d %s", bad.Code, bad.Body)
	}

	// 3. GET /runtime/in-flight/{id}/diagnostics (default) strips text.
	diagDefault := adminCall(admin, http.MethodGet, "/runtime/in-flight/"+reqID+"/diagnostics", "", cookie)
	if diagDefault.Code != http.StatusOK {
		t.Fatalf("in-flight diagnostics default failed: %d %s", diagDefault.Code, diagDefault.Body)
	}
	var diagOutDefault struct {
		Items []observation.Diagnostic `json:"items"`
	}
	if err := json.Unmarshal(diagDefault.Body.Bytes(), &diagOutDefault); err != nil {
		t.Fatal(err)
	}
	if len(diagOutDefault.Items) != 1 || diagOutDefault.Items[0].Text != "" || diagOutDefault.Items[0].Source != "upstream" ||
		diagOutDefault.Items[0].Status != 429 || diagOutDefault.Items[0].ErrorCode != "rate_limit_exceeded" ||
		diagOutDefault.Items[0].TextState != "recorded" {
		t.Fatalf("unexpected default in-flight diagnostics: %+v", diagOutDefault.Items)
	}

	// 4. GET /runtime/in-flight/{id}/diagnostics?text=true returns redacted text.
	diagText := adminCall(admin, http.MethodGet, "/runtime/in-flight/"+reqID+"/diagnostics?text=true", "", cookie)
	if diagText.Code != http.StatusOK {
		t.Fatalf("in-flight diagnostics text=true failed: %d %s", diagText.Code, diagText.Body)
	}
	var diagOutText struct {
		Items []observation.Diagnostic `json:"items"`
	}
	if err := json.Unmarshal(diagText.Body.Bytes(), &diagOutText); err != nil {
		t.Fatal(err)
	}
	if len(diagOutText.Items) != 1 || !strings.Contains(diagOutText.Items[0].Text, errSnippet) ||
		!strings.Contains(diagOutText.Items[0].Text, "[redacted]") || strings.Contains(diagOutText.Items[0].Text, upstreamSecret) {
		t.Fatalf("unexpected text=true in-flight diagnostics: %+v", diagOutText.Items)
	}

	// 4b. Revoked admin session cannot read in-flight diagnostics (DeliverAdmin check).
	createTemp := adminCall(admin, http.MethodPost, "/accounts", `{"username":"tempdiag","password":"temp-password"}`, cookie)
	if createTemp.Code != http.StatusCreated {
		t.Fatalf("create temp admin failed: %d %s", createTemp.Code, createTemp.Body)
	}
	var tempOut struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(createTemp.Body.Bytes(), &tempOut)
	tempLogin := adminCall(admin, http.MethodPost, "/session", `{"username":"tempdiag","password":"temp-password"}`, nil)
	if tempLogin.Code != http.StatusOK {
		t.Fatalf("temp login failed: %d %s", tempLogin.Code, tempLogin.Body)
	}
	tempCookie := tempLogin.Result().Cookies()[0]
	if disable := adminCall(admin, http.MethodPost, "/accounts/"+tempOut.ID+"/state", `{"enabled":false}`, cookie); disable.Code != http.StatusOK {
		t.Fatalf("disable temp admin failed: %d %s", disable.Code, disable.Body)
	}
	revokedDiag := adminCall(admin, http.MethodGet, "/runtime/in-flight/"+reqID+"/diagnostics?text=true", "", tempCookie)
	if revokedDiag.Code != http.StatusUnauthorized || strings.Contains(revokedDiag.Body.String(), errSnippet) {
		t.Fatalf("expected 401 for revoked admin session on in-flight diagnostics, got %d %s", revokedDiag.Code, revokedDiag.Body)
	}

	// Finish request.
	close(releaseBackup)
	if err := <-reqDone; err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}

	// 5. After completion, GET /runtime/in-flight/{id}/diagnostics returns 404 not_found.
	deadline := time.Now().Add(3 * time.Second)
	for {
		afterDone := adminCall(admin, http.MethodGet, "/runtime/in-flight/"+reqID+"/diagnostics", "", cookie)
		if afterDone.Code == http.StatusNotFound && strings.Contains(afterDone.Body.String(), `"not_found"`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected 404 not_found after completion, got %d %s", afterDone.Code, afterDone.Body)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 6. Once persisted, GET /observations/{id}/diagnostics?text=true returns persisted upstream diagnostic,
	//    while GET /observations list never contains raw text.
	deadline = time.Now().Add(3 * time.Second)
	for {
		obsDiag := adminCall(admin, http.MethodGet, "/observations/"+reqID+"/diagnostics?text=true", "", cookie)
		if obsDiag.Code == http.StatusOK {
			var persisted struct {
				Items []observation.Diagnostic `json:"items"`
			}
			if err := json.Unmarshal(obsDiag.Body.Bytes(), &persisted); err != nil {
				t.Fatal(err)
			}
			if len(persisted.Items) != 1 || persisted.Items[0].Source != "upstream" ||
				persisted.Items[0].Status != 429 || persisted.Items[0].ErrorCode != "rate_limit_exceeded" ||
				!strings.Contains(persisted.Items[0].Text, errSnippet) || strings.Contains(persisted.Items[0].Text, upstreamSecret) {
				t.Fatalf("unexpected persisted observation diagnostics: %+v", persisted.Items)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for persisted observation diagnostics: %d %s", obsDiag.Code, obsDiag.Body)
		}
		time.Sleep(20 * time.Millisecond)
	}

	obsList := adminCall(admin, http.MethodGet, "/observations?limit=10", "", cookie)
	if obsList.Code != http.StatusOK || strings.Contains(obsList.Body.String(), errSnippet) || strings.Contains(obsList.Body.String(), upstreamSecret) {
		t.Fatalf("GET /observations leaked diagnostic text or failed: %d %s", obsList.Code, obsList.Body)
	}
}
