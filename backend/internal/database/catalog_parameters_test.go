package database

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestCatalogParameterValidation(t *testing.T) {
	headers := []CatalogParameter{{"User-Agent", "Relay Example/1"}, {"OpenAI-Project", "p"}, {"anthropic-beta", "beta"}}
	query := []CatalogParameter{{"api-version", "v1"}, {"filter[family]", "A & B"}, {"API-Version", "v2"}}
	if err := validateCatalogParameters("", headers, query); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Authorization", "cOOkie", "X-Api-Key", "api-key", "X-Goog-Api-Key", "Host", "Connection",
		"Transfer-Encoding", "Content-Length", "Accept", "Anthropic-Version", "Proxy-Authorization", "Bad Header", "Key-Test"} {
		if err := validateCatalogParameters("", []CatalogParameter{{name, "fixture"}}, nil); err == nil {
			t.Errorf("accepted header %q", name)
		}
	}
	for _, name := range []string{"key", "api_key", "access_token", "after_id", "before_id", "pageToken", "limit", "pageSize",
		"pageToken[]", "after_id[x]", "query&other", "a=b", "%6Bey", ""} {
		if err := validateCatalogParameters("", nil, []CatalogParameter{{name, "fixture"}}); err == nil {
			t.Errorf("accepted query %q", name)
		}
	}
	for _, test := range []struct {
		headers, query []CatalogParameter
		field          string
	}{
		{[]CatalogParameter{{"X-Test", "a"}, {"X-tesT", "b"}}, nil, "catalog_headers.1.name"},
		{nil, []CatalogParameter{{"channel", "a"}, {"channel", "b"}}, "catalog_query.1.name"},
		{[]CatalogParameter{{"X-Test", " leading"}}, nil, "catalog_headers.0.value"},
		{nil, []CatalogParameter{{"channel", "a\x00b"}}, "catalog_query.0.value"},
		{nil, []CatalogParameter{{"channel", ""}}, "catalog_query.0.value"},
		{[]CatalogParameter{{strings.Repeat("a", 129), "x"}}, nil, "catalog_headers.0.name"},
		{nil, []CatalogParameter{{"channel", strings.Repeat("界", 1366)}}, "catalog_query.0.value"},
		{make([]CatalogParameter, 33), nil, "catalog_headers"},
	} {
		_, err := normalizeModelDeclaration(NativeOpenAI, ModelAccess{CatalogHeaders: test.headers, CatalogQuery: test.query})
		var field *FieldInputError
		if !errors.As(err, &field) || field.Field != "model_access.openai."+test.field || !errors.Is(err, ErrInvalidUpstreamCredential) {
			t.Errorf("expected error at %s, got %v", test.field, err)
		}
	}
}

func TestCatalogHeaderConflictWithInheritedAuth(t *testing.T) {
	ctx := t.Context()
	store := openTestStore(t, ctx, Config{SQLitePath: filepath.Join(t.TempDir(), "catalog-auth.db")}, ReadWriteCreate)
	if err := store.Initialize(ctx, "admin", []byte("fixture-password")); err != nil {
		t.Fatal(err)
	}
	const native = NativeOpenAI
	group, err := store.CreateUpstreamAccessGroup(ctx, UpstreamConfig{
		Connections: map[NativeInterface]UpstreamConnection{native: {
			BaseURL: "https://example.test", DefaultAuthentication: &UpstreamAuth{Mode: UpstreamAuthBearer},
		}},
	}, []NewUpstreamCredential{{
		Material: "fixture-token", Authentication: map[NativeInterface]UpstreamAuth{native: {Mode: UpstreamAuthInherit}},
		ModelAccess: map[NativeInterface]ModelAccess{native: {
			CatalogHeaders: []CatalogParameter{{"X-Team", "demo"}}, CatalogFilter: &CatalogFilter{Mode: "all"},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	id := group.CredentialIDs[0]
	source, err := store.UpstreamCatalogSource(ctx, id, native)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveUpstreamCatalog(ctx, source, []string{"prior"}); err != nil {
		t.Fatal(err)
	}
	_, marks, err := store.GetUpstreamForEdit(ctx, group.UpstreamID)
	if err != nil {
		t.Fatal(err)
	}
	auth := UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "x-team"}
	if err := store.UpdateUpstream(ctx, group.UpstreamID, UpstreamEdit{
		Connections: map[NativeInterface]UpstreamConnectionEdit{native: {
			DefaultAuthentication: &FieldEdit[*UpstreamAuth]{Baseline: marks.Connections[native].DefaultAuthentication, Value: &auth},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	checkConflict := func(err error) {
		t.Helper()
		var field *FieldInputError
		if !errors.As(err, &field) || field.Field != "model_access.openai.catalog_headers.0.name" {
			t.Fatalf("expected conflicting header error, got %v", err)
		}
	}
	changed, err := store.UpstreamCatalogSource(ctx, id, native)
	if err != nil {
		t.Fatal(err)
	}
	_, err = changed.ListingRequest()
	checkConflict(err)
	checkConflict(store.SaveUpstreamCatalog(ctx, changed, []string{"wrong"}))
	cred, baseline, err := store.GetUpstreamCredentialForEdit(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	checkConflict(store.UpdateUpstreamCredential(ctx, id, UpstreamCredentialEdit{
		ModelAccess: &FieldEdit[map[NativeInterface]ModelAccess]{Baseline: baseline.ModelAccess, Value: cred.ModelAccess},
	}))
	_, err = store.CreateUpstreamCredential(ctx, NewUpstreamCredential{
		UpstreamID: group.UpstreamID, Material: "other-token", Authentication: cred.Authentication, ModelAccess: cred.ModelAccess,
	})
	checkConflict(err)
	if saved, err := store.ReadUpstreamCatalogModels(ctx, id, native); err != nil || len(saved.Models) != 1 || saved.Models[0] != "prior" {
		t.Fatalf("original snapshot lost: %+v, %v", saved, err)
	}
}
