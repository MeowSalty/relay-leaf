package database

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestUpstreamDefaultAuthAndCredentialInherit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store := openTestStore(t, ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "default_auth.db")}, ReadWriteCreate)
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}

	// Reject inherit on upstream default_authentication with FieldInputError.
	if _, err := store.CreateUpstream(ctx, UpstreamConfig{
		Connections: map[NativeInterface]UpstreamConnection{
			NativeOpenAI: {
				BaseURL:               "https://openai.test",
				DefaultAuthentication: &UpstreamAuth{Mode: UpstreamAuthInherit},
			},
		},
	}); err == nil || !errors.Is(err, ErrInvalidUpstream) {
		t.Fatalf("expected ErrInvalidUpstream for inherit default_authentication, got %v", err)
	} else {
		var fieldErr *FieldInputError
		if !errors.As(err, &fieldErr) || fieldErr.Field != "connections.openai.default_authentication" {
			t.Fatalf("expected FieldInputError on connections.openai.default_authentication, got %v", err)
		}
	}

	// Reject invalid concrete default_authentication (forbidden header, empty header, bearer with header).
	for _, bad := range []UpstreamAuth{
		{Mode: UpstreamAuthHeader, HeaderName: ""},
		{Mode: UpstreamAuthHeader, HeaderName: "Host"},
		{Mode: UpstreamAuthHeader, HeaderName: "OpenAI-Project"},
		{Mode: UpstreamAuthBearer, HeaderName: "Authorization"},
		{Mode: UpstreamAuthBearer, Prefix: "Token "},
	} {
		_, err := store.CreateUpstream(ctx, UpstreamConfig{
			Connections: map[NativeInterface]UpstreamConnection{
				NativeAnthropic: {BaseURL: "https://anthropic.test", DefaultAuthentication: &bad},
			},
		})
		var fieldErr *FieldInputError
		if !errors.Is(err, ErrInvalidUpstream) || !errors.As(err, &fieldErr) || fieldErr.Field != "connections.anthropic.default_authentication" {
			t.Fatalf("bad default_authentication %+v = %v", bad, err)
		}
	}

	// Create upstream with bearer default on openai, header default on anthropic, and nil default on gemini.
	defaultOpenAI := UpstreamAuth{Mode: UpstreamAuthBearer}
	defaultAnthropic := UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "x-api-key", Prefix: "Key "}
	upID, err := store.CreateUpstream(ctx, UpstreamConfig{
		Connections: map[NativeInterface]UpstreamConnection{
			NativeOpenAI: {
				BaseURL:               "https://openai.test",
				DefaultAuthentication: &defaultOpenAI,
				Endpoints:             map[NativeEndpoint]string{{NativeVersionV1, OperationResponses}: "/v1/responses"},
			},
			NativeAnthropic: {
				BaseURL:               "https://anthropic.test",
				DefaultAuthentication: &defaultAnthropic,
				Endpoints:             map[NativeEndpoint]string{{NativeVersionV1, OperationMessages}: "/v1/messages"},
			},
		},
	})
	if err != nil {
		t.Fatalf("create upstream: %v", err)
	}

	savedUp, upMarks, err := store.GetUpstreamForEdit(ctx, upID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(savedUp.Connections[NativeOpenAI].DefaultAuthentication, &defaultOpenAI) ||
		!reflect.DeepEqual(savedUp.Connections[NativeAnthropic].DefaultAuthentication, &defaultAnthropic) {
		t.Fatalf("unexpected read-back default auth: %+v", savedUp.Connections)
	}
	if upMarks.Connections[NativeOpenAI].DefaultAuthentication == "" ||
		upMarks.Connections[NativeGemini].DefaultAuthentication == "" {
		t.Fatalf("missing default_authentication edit marks: %+v", upMarks.Connections)
	}

	// Reject setting default_authentication on an unconfigured connection (gemini).
	geminiDefault := UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "x-goog-api-key"}
	if err := store.UpdateUpstream(ctx, upID, UpstreamEdit{
		Connections: map[NativeInterface]UpstreamConnectionEdit{
			NativeGemini: {
				DefaultAuthentication: &FieldEdit[*UpstreamAuth]{
					Baseline: upMarks.Connections[NativeGemini].DefaultAuthentication,
					Value:    &geminiDefault,
				},
			},
		},
	}); err == nil || !errors.Is(err, ErrInvalidUpstream) {
		t.Fatalf("expected error setting default_authentication on absent connection, got %v", err)
	}

	// Reject removing a connection while default_authentication is still set (even when endpoints are cleared).
	if err := store.UpdateUpstream(ctx, upID, UpstreamEdit{
		Connections: map[NativeInterface]UpstreamConnectionEdit{
			NativeOpenAI: {
				BaseURL: &FieldEdit[*string]{Baseline: upMarks.Connections[NativeOpenAI].BaseURL, Value: nil},
				Endpoints: map[NativeEndpoint]FieldEdit[*string]{
					{NativeVersionV1, OperationResponses}: {
						Baseline: upMarks.Connections[NativeOpenAI].Endpoints[NativeEndpoint{NativeVersionV1, OperationResponses}],
						Value:    nil,
					},
				},
			},
		},
	}); err == nil || !errors.Is(err, ErrInvalidUpstream) {
		t.Fatalf("expected error removing connection without clearing default_authentication, got %v", err)
	}

	// Create credential binding openai (inherit), anthropic (inherit), and gemini (inherit while gemini connection is absent).
	// Also test invalid inherit with non-empty header_name/prefix is rejected.
	if _, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{
		UpstreamID: upID,
		Material:   "tok-1",
		Authentication: map[NativeInterface]UpstreamAuth{
			NativeOpenAI: {Mode: UpstreamAuthInherit, HeaderName: "x-ignored"},
		},
	}); !errors.Is(err, ErrInvalidUpstreamCredential) {
		t.Fatalf("expected ErrInvalidUpstreamCredential for inherit with header_name, got %v", err)
	}

	credID, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{
		UpstreamID: upID,
		Material:   "tok-normal",
		Authentication: map[NativeInterface]UpstreamAuth{
			NativeOpenAI:    {Mode: UpstreamAuthInherit},
			NativeAnthropic: {Mode: UpstreamAuthInherit},
			NativeGemini:    {Mode: UpstreamAuthInherit},
		},
	})
	if err != nil {
		t.Fatalf("create inheriting credential: %v", err)
	}

	// Credential with whitespace material and inherit saves independently even though openai default is bearer.
	spaceCredID, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{
		UpstreamID: upID,
		Material:   "token with spaces",
		Authentication: map[NativeInterface]UpstreamAuth{
			NativeOpenAI:    {Mode: UpstreamAuthInherit},
			NativeAnthropic: {Mode: UpstreamAuthInherit},
		},
	})
	if err != nil {
		t.Fatalf("create inheriting credential with whitespace material: %v", err)
	}

	// Check effective_authentication views.
	view, credMarksBefore, err := store.GetUpstreamCredentialViewForEdit(ctx, credID)
	if err != nil {
		t.Fatal(err)
	}
	wantNormal := map[NativeInterface]EffectiveUpstreamAuth{
		NativeOpenAI:    {Inherited: true, Resolved: true, Mode: UpstreamAuthBearer},
		NativeAnthropic: {Inherited: true, Resolved: true, Mode: UpstreamAuthHeader, HeaderName: "x-api-key", Prefix: "Key "},
		NativeGemini:    {Inherited: true, Resolved: false, Issue: "missing_upstream_connection"},
	}
	if !reflect.DeepEqual(view.EffectiveAuthentication, wantNormal) {
		t.Fatalf("effective auth = %+v, want %+v", view.EffectiveAuthentication, wantNormal)
	}

	spaceView, err := store.GetUpstreamCredentialView(ctx, spaceCredID)
	if err != nil {
		t.Fatal(err)
	}
	wantSpace := map[NativeInterface]EffectiveUpstreamAuth{
		NativeOpenAI:    {Inherited: true, Resolved: false, Mode: UpstreamAuthBearer, Issue: "invalid_bearer_material"},
		NativeAnthropic: {Inherited: true, Resolved: true, Mode: UpstreamAuthHeader, HeaderName: "x-api-key", Prefix: "Key "},
	}
	if !reflect.DeepEqual(spaceView.EffectiveAuthentication, wantSpace) {
		t.Fatalf("space credential effective auth = %+v, want %+v", spaceView.EffectiveAuthentication, wantSpace)
	}

	// Check UpstreamCredentialViews lists both credentials with accurate effective auth.
	views, err := store.UpstreamCredentialViews(ctx, upID)
	if err != nil || len(views) != 2 || !reflect.DeepEqual(views[0].EffectiveAuthentication, wantNormal) || !reflect.DeepEqual(views[1].EffectiveAuthentication, wantSpace) {
		t.Fatalf("UpstreamCredentialViews = %+v, %v", views, err)
	}

	// Check qualification gaps for spaceCredID (openai invalid_bearer_material) and credID (gemini missing_upstream_default + endpoint).
	spaceQual, err := store.UpstreamAccessQualification(ctx, spaceCredID)
	if err != nil {
		t.Fatal(err)
	}
	wantSpaceGaps := []UpstreamAccessGap{
		{Native: NativeOpenAI, Kind: "authentication", Reason: "invalid_bearer_material"},
	}
	if !reflect.DeepEqual(spaceQual.Gaps, wantSpaceGaps) {
		t.Fatalf("space qualification gaps = %+v, want %+v", spaceQual.Gaps, wantSpaceGaps)
	}

	normalQual, err := store.UpstreamAccessQualification(ctx, credID)
	if err != nil {
		t.Fatal(err)
	}
	wantNormalGaps := []UpstreamAccessGap{
		{Native: NativeGemini, Kind: "endpoint"},
		{Native: NativeGemini, Kind: "authentication", Reason: "missing_upstream_default"},
	}
	if !reflect.DeepEqual(normalQual.Gaps, wantNormalGaps) {
		t.Fatalf("normal qualification gaps = %+v, want %+v", normalQual.Gaps, wantNormalGaps)
	}

	// Edit upstream: clear openai default_authentication, add gemini connection with default auth.
	// Verify upstream base_url mark didn't change, and credential HMAC marks are 100% invariant!
	geminiBase := "https://gemini.test"
	if err := store.UpdateUpstream(ctx, upID, UpstreamEdit{
		Connections: map[NativeInterface]UpstreamConnectionEdit{
			NativeOpenAI: {
				DefaultAuthentication: &FieldEdit[*UpstreamAuth]{
					Baseline: upMarks.Connections[NativeOpenAI].DefaultAuthentication,
					Value:    nil,
				},
			},
			NativeGemini: {
				BaseURL: &FieldEdit[*string]{
					Baseline: upMarks.Connections[NativeGemini].BaseURL,
					Value:    &geminiBase,
				},
				DefaultAuthentication: &FieldEdit[*UpstreamAuth]{
					Baseline: upMarks.Connections[NativeGemini].DefaultAuthentication,
					Value:    &geminiDefault,
				},
			},
		},
	}); err != nil {
		t.Fatalf("update upstream default auth: %v", err)
	}

	_, upMarksAfter, err := store.GetUpstreamForEdit(ctx, upID)
	if err != nil {
		t.Fatal(err)
	}
	if upMarksAfter.Connections[NativeOpenAI].BaseURL != upMarks.Connections[NativeOpenAI].BaseURL ||
		upMarksAfter.Connections[NativeAnthropic].DefaultAuthentication != upMarks.Connections[NativeAnthropic].DefaultAuthentication ||
		upMarksAfter.Connections[NativeOpenAI].DefaultAuthentication == upMarks.Connections[NativeOpenAI].DefaultAuthentication {
		t.Fatalf("unexpected upstream mark changes: before=%+v after=%+v", upMarks.Connections, upMarksAfter.Connections)
	}

	// Stale default_authentication baseline must fail with ErrEditBaseline.
	if err := store.UpdateUpstream(ctx, upID, UpstreamEdit{
		Connections: map[NativeInterface]UpstreamConnectionEdit{
			NativeOpenAI: {
				DefaultAuthentication: &FieldEdit[*UpstreamAuth]{
					Baseline: upMarks.Connections[NativeOpenAI].DefaultAuthentication,
					Value:    &defaultOpenAI,
				},
			},
		},
	}); !errors.Is(err, ErrEditBaseline) {
		t.Fatalf("expected ErrEditBaseline for stale default_authentication mark, got %v", err)
	}

	// Verify credential edit marks did NOT change when upstream default auth changed.
	viewAfter, credMarksAfter, err := store.GetUpstreamCredentialViewForEdit(ctx, credID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(credMarksBefore, credMarksAfter) {
		t.Fatalf("upstream default auth edit changed credential HMAC marks: before=%+v after=%+v", credMarksBefore, credMarksAfter)
	}
	if viewAfter.EffectiveAuthentication[NativeOpenAI].Resolved || viewAfter.EffectiveAuthentication[NativeOpenAI].Issue != "missing_upstream_default" {
		t.Fatalf("expected openai missing_upstream_default after clearing, got %+v", viewAfter.EffectiveAuthentication[NativeOpenAI])
	}
	if !viewAfter.EffectiveAuthentication[NativeGemini].Resolved || viewAfter.EffectiveAuthentication[NativeGemini].HeaderName != "x-goog-api-key" {
		t.Fatalf("expected gemini resolved after adding connection+default, got %+v", viewAfter.EffectiveAuthentication[NativeGemini])
	}

	// Credential PATCH using pre-upstream-change baseline must succeed.
	overrideOpenAI := UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "X-Custom-Auth"}
	if err := store.UpdateUpstreamCredential(ctx, credID, UpstreamCredentialEdit{
		Authentication: map[NativeInterface]FieldEdit[*UpstreamAuth]{
			NativeOpenAI: {Baseline: credMarksBefore.Authentication[NativeOpenAI], Value: &overrideOpenAI},
		},
	}); err != nil {
		t.Fatalf("credential edit with pre-upstream-change baseline failed: %v", err)
	}

	// Remove gemini connection by clearing BOTH base_url and default_authentication together.
	if err := store.UpdateUpstream(ctx, upID, UpstreamEdit{
		Connections: map[NativeInterface]UpstreamConnectionEdit{
			NativeGemini: {
				BaseURL: &FieldEdit[*string]{Baseline: upMarksAfter.Connections[NativeGemini].BaseURL, Value: nil},
				DefaultAuthentication: &FieldEdit[*UpstreamAuth]{
					Baseline: upMarksAfter.Connections[NativeGemini].DefaultAuthentication,
					Value:    nil,
				},
			},
		},
	}); err != nil {
		t.Fatalf("remove gemini connection with cleared default_authentication: %v", err)
	}
	afterRemove, err := store.GetUpstream(ctx, upID)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := afterRemove.Connections[NativeGemini]; exists {
		t.Fatalf("expected gemini connection removed, got %+v", afterRemove.Connections)
	}

	// Catalog source & preview validation tests.
	previewBad := UpstreamCatalogPreview{
		Native:         NativeOpenAI,
		BaseURL:        "https://openai.test",
		Authentication: UpstreamAuth{Mode: UpstreamAuthInherit},
		Material:       "tok-normal",
	}
	var catErr *CatalogInputError
	if err := previewBad.Validate(); !errors.As(err, &catErr) || catErr.Field != "authentication" || catErr.Reason != "invalid_authentication" {
		t.Fatalf("preview inherit validation = %v", err)
	}

	// spaceCredID on openai (where upstream default_authentication is now nil) -> missing_authentication on connections.openai.default_authentication.
	if _, err := store.UpstreamCatalogSource(ctx, spaceCredID, NativeOpenAI); !errors.As(err, &catErr) ||
		catErr.Field != "connections.openai.default_authentication" || catErr.Reason != "missing_authentication" {
		t.Fatalf("catalog source missing default auth = %v", err)
	}

	// Restore bearer default on openai and check spaceCredID -> invalid_material on material.
	_, upMarks3, err := store.GetUpstreamForEdit(ctx, upID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateUpstream(ctx, upID, UpstreamEdit{
		Connections: map[NativeInterface]UpstreamConnectionEdit{
			NativeOpenAI: {
				DefaultAuthentication: &FieldEdit[*UpstreamAuth]{
					Baseline: upMarks3.Connections[NativeOpenAI].DefaultAuthentication,
					Value:    &defaultOpenAI,
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpstreamCatalogSource(ctx, spaceCredID, NativeOpenAI); !errors.As(err, &catErr) ||
		catErr.Field != "material" || catErr.Reason != "invalid_material" {
		t.Fatalf("catalog source invalid bearer material = %v", err)
	}

	// spaceCredID on anthropic (inherits x-api-key header) -> resolves to concrete header auth.
	src, err := store.UpstreamCatalogSource(ctx, spaceCredID, NativeAnthropic)
	if err != nil || src.Authentication != defaultAnthropic {
		t.Fatalf("catalog source inherited header = %+v, %v", src, err)
	}
	// spaceCredID on gemini (unbound, connection absent) -> missing_connection first.
	if _, err := store.UpstreamCatalogSource(ctx, spaceCredID, NativeGemini); !errors.As(err, &catErr) ||
		catErr.Field != "connections.gemini" || catErr.Reason != "missing_connection" {
		t.Fatalf("catalog source missing connection = %v", err)
	}
}

func TestMinimalAccessWithInheritedAuth(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	store := openTestStore(t, ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "minimal_inherit.db")}, ReadWriteCreate)
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}

	// Failure: inherit when upstream has no default_authentication.
	_, _, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
		Upstream: UpstreamConfig{
			Connections: map[NativeInterface]UpstreamConnection{
				NativeOpenAI: {
					BaseURL:   "https://openai.test",
					Endpoints: map[NativeEndpoint]string{{NativeVersionV1, OperationResponses}: "/v1/responses"},
				},
			},
		},
		Credential: NewMinimalAccessCredential{
			Material:       "good-token",
			Authentication: map[NativeInterface]UpstreamAuth{NativeOpenAI: {Mode: UpstreamAuthInherit}},
		},
	})
	if !errors.Is(err, ErrMinimalAccessMissingEndpoint) {
		t.Fatalf("minimal access without upstream default auth = %v, want ErrMinimalAccessMissingEndpoint", err)
	}

	// Failure: inherit resolves to bearer with whitespace material.
	bearer := UpstreamAuth{Mode: UpstreamAuthBearer}
	_, _, err = store.CreateMinimalAccess(ctx, NewMinimalAccess{
		Upstream: UpstreamConfig{
			Connections: map[NativeInterface]UpstreamConnection{
				NativeOpenAI: {
					BaseURL:               "https://openai.test",
					DefaultAuthentication: &bearer,
					Endpoints:             map[NativeEndpoint]string{{NativeVersionV1, OperationResponses}: "/v1/responses"},
				},
			},
		},
		Credential: NewMinimalAccessCredential{
			Material:       "bad token",
			Authentication: map[NativeInterface]UpstreamAuth{NativeOpenAI: {Mode: UpstreamAuthInherit}},
		},
	})
	if !errors.Is(err, ErrMinimalAccessMissingEndpoint) {
		t.Fatalf("minimal access with invalid inherited bearer material = %v, want ErrMinimalAccessMissingEndpoint", err)
	}

	// Success: inherit resolves cleanly to upstream default bearer auth.
	ids, keyMaterial, err := store.CreateMinimalAccess(ctx, NewMinimalAccess{
		Upstream: UpstreamConfig{
			Connections: map[NativeInterface]UpstreamConnection{
				NativeOpenAI: {
					BaseURL:               "https://openai.test",
					DefaultAuthentication: &bearer,
					Endpoints:             map[NativeEndpoint]string{{NativeVersionV1, OperationResponses}: "/v1/responses"},
				},
			},
		},
		Credential: NewMinimalAccessCredential{
			Material:       "good-token",
			Authentication: map[NativeInterface]UpstreamAuth{NativeOpenAI: {Mode: UpstreamAuthInherit}},
		},
	})
	if err != nil || ids.UpstreamCredentialID <= 0 || keyMaterial == "" {
		t.Fatalf("minimal access with valid inherited auth = %+v, %v", ids, err)
	}
	view, err := store.GetUpstreamCredentialView(ctx, ids.UpstreamCredentialID)
	if err != nil || !view.EffectiveAuthentication[NativeOpenAI].Inherited || !view.EffectiveAuthentication[NativeOpenAI].Resolved || view.EffectiveAuthentication[NativeOpenAI].Mode != UpstreamAuthBearer {
		t.Fatalf("minimal access effective auth = %+v, %v", view.EffectiveAuthentication, err)
	}
}
