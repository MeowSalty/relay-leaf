package database

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func TestCatalogPreviewLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &Store{}
		owner := AdminAuthorization{AccountID: "editor", Generation: 1, TokenID: 3}
		ctx := WithAdminAuthorization(t.Context(), owner)
		input := UpstreamCatalogPreview{
			Native: NativeOpenAI, BaseURL: "https://fixture.test", Material: "fixture",
			Authentication: UpstreamAuth{Mode: UpstreamAuthBearer},
		}
		fetch := func(context.Context, UpstreamCatalogPreview, *ExecutionOutboundProxy) ([]string, error) {
			return []string{"draft"}, nil
		}
		_, token, err := store.PreviewUpstreamCatalog(ctx, input, fetch)
		requireMaintenanceError(t, err, nil)
		other := owner
		other.TokenID++
		_, err = store.CatalogPreviewModels(WithAdminAuthorization(ctx, other), input.Native, token)
		requireMaintenanceError(t, err, ErrCatalogChanged)
		_, err = store.CatalogPreviewModels(ctx, NativeGemini, token)
		requireMaintenanceError(t, err, ErrCatalogChanged)
		time.Sleep(30*time.Minute - time.Second)
		_, err = store.CatalogPreviewModels(ctx, input.Native, token)
		requireMaintenanceError(t, err, nil)
		time.Sleep(time.Second)
		_, err = store.CatalogPreviewModels(ctx, input.Native, token)
		requireMaintenanceError(t, err, ErrCatalogChanged)
	})
}

func TestCatalogPreviewSuperseded(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		const native = NativeOpenAI
		auth := UpstreamAuth{Mode: UpstreamAuthBearer}
		base := "https://fixture.test"
		group, err := store.CreateUpstreamAccessGroup(ctx, UpstreamConfig{
			DefaultBaseURL: &base, Connections: map[NativeInterface]UpstreamConnection{native: {}},
		}, []NewUpstreamCredential{{
			Material: "fixture", Authentication: map[NativeInterface]UpstreamAuth{native: auth},
			ModelAccess: map[NativeInterface]ModelAccess{native: {CatalogFilter: &CatalogFilter{Mode: "all"}}},
		}})
		requireMaintenanceError(t, err, nil)
		id := group.CredentialIDs[0]
		input := UpstreamCatalogPreview{Native: native, BaseURL: base, Authentication: auth, CredentialID: strconv.FormatInt(id, 10)}
		preview := func() string {
			t.Helper()
			_, token, err := store.PreviewUpstreamCatalog(ctx, input, func(context.Context, UpstreamCatalogPreview, *ExecutionOutboundProxy) ([]string, error) {
				return []string{"draft"}, nil
			})
			requireMaintenanceError(t, err, nil)
			return token
		}
		old := preview()
		// Finish an older request after its replacement has already failed.
		_, late, err := store.PreviewUpstreamCatalog(ctx, input, func(context.Context, UpstreamCatalogPreview, *ExecutionOutboundProxy) ([]string, error) {
			_, err := store.CatalogPreviewModels(ctx, native, old)
			requireMaintenanceError(t, err, ErrCatalogChanged)
			failure := errors.New("upstream unavailable")
			_, _, err = store.PreviewUpstreamCatalog(ctx, input, func(context.Context, UpstreamCatalogPreview, *ExecutionOutboundProxy) ([]string, error) {
				return nil, failure
			})
			requireMaintenanceError(t, err, failure)
			return []string{"late"}, nil
		})
		requireMaintenanceError(t, err, ErrCatalogChanged)
		if late != "" {
			t.Fatal("superseded preview issued an adoption token")
		}

		_, marks, err := store.GetUpstreamCredentialForEdit(ctx, id)
		requireMaintenanceError(t, err, nil)
		edit := UpstreamCredentialEdit{
			DisplayName:     patchField(marks.DisplayName, strPtr("draft name")),
			CatalogPreviews: map[NativeInterface]string{native: preview()},
		}
		source, err := store.UpstreamCatalogSource(ctx, id, native)
		requireMaintenanceError(t, err, nil)
		requireMaintenanceError(t, store.SaveUpstreamCatalog(ctx, source, []string{"newer"}), nil)
		requireMaintenanceError(t, store.UpdateUpstreamCredential(ctx, id, edit), ErrCatalogChanged)
		cred, err := store.GetUpstreamCredential(ctx, id)
		requireMaintenanceError(t, err, nil)
		if cred.DisplayName != nil {
			t.Fatal("a rejected preview partially saved the credential")
		}
		check := func(want string) {
			t.Helper()
			snapshot, err := store.ReadUpstreamCatalogModels(ctx, id, native)
			requireMaintenanceError(t, err, nil)
			if !slices.Equal(snapshot.Models, []string{want}) {
				t.Fatalf("saved catalog = %v, want [%s]", snapshot.Models, want)
			}
		}
		check("newer")
		edit.CatalogPreviews[native] = preview()
		// The saved credential overrides this default, so its preview is still valid.
		_, upstreamMarks, err := store.GetUpstreamForEdit(ctx, group.UpstreamID)
		requireMaintenanceError(t, err, nil)
		header := &UpstreamAuth{Mode: UpstreamAuthHeader, HeaderName: "X-Api-Key"}
		requireMaintenanceError(t, store.UpdateUpstream(ctx, group.UpstreamID, UpstreamEdit{
			Connections: map[NativeInterface]UpstreamConnectionEdit{native: {
				DefaultAuthentication: patchField(upstreamMarks.Connections[native].DefaultAuthentication, header),
			}},
		}), nil)
		requireMaintenanceError(t, store.UpdateUpstreamCredential(ctx, id, edit), nil)
		requireMaintenanceError(t, store.SaveUpstreamCatalog(ctx, source, []string{"late"}), ErrCatalogChanged)
		check("draft")
	})
}
