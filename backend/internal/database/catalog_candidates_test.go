package database

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func TestCatalogRefreshIsolatedByInterface(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		base := "https://fixture.test"
		up, err := store.CreateUpstream(ctx, UpstreamConfig{DefaultBaseURL: &base,
			Connections: map[NativeInterface]UpstreamConnection{NativeOpenAI: {}, NativeGemini: {}}})
		requireMaintenanceError(t, err, nil)
		access := map[NativeInterface]ModelAccess{
			NativeOpenAI: {AutoUpdate: true, CatalogFilter: &CatalogFilter{Mode: "selected", Selected: []string{"a", "b"}}},
			NativeGemini: {Models: []string{"old"}, CatalogFilter: &CatalogFilter{Mode: "all"}},
		}
		id, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: up, Material: "fixture",
			Authentication: map[NativeInterface]UpstreamAuth{NativeOpenAI: {Mode: UpstreamAuthBearer}, NativeGemini: {Mode: UpstreamAuthBearer}},
			ModelAccess:    access})
		requireMaintenanceError(t, err, nil)
		saveDeclarations := func() {
			t.Helper()
			_, marks, err := store.GetUpstreamCredentialForEdit(ctx, id)
			requireMaintenanceError(t, err, nil)
			requireMaintenanceError(t, store.UpdateUpstreamCredential(ctx, id, UpstreamCredentialEdit{
				ModelAccess: patchField(marks.ModelAccess, access),
			}), nil)
		}

		// First give OpenAI a saved revision. Management edits supply only public fields.
		geminiSource, err := store.UpstreamCatalogSource(ctx, id, NativeGemini)
		requireMaintenanceError(t, err, nil)
		openAI := access[NativeOpenAI]
		openAI.Models = []string{"x", "y"}
		access[NativeOpenAI] = openAI
		saveDeclarations()
		openAISource, err := store.UpstreamCatalogSource(ctx, id, NativeOpenAI)
		requireMaintenanceError(t, err, nil)
		requireMaintenanceError(t, store.SaveUpstreamCatalog(ctx, geminiSource, []string{"prior"}), nil)

		// Equivalent spellings of the OpenAI declaration must survive a Gemini edit.
		openAI.Models = []string{"y", "x", "y"}
		openAI.CatalogFilter = &CatalogFilter{Mode: "selected", Selected: []string{"b", "a"}}
		openAI.CatalogExclude = []string{}
		openAI.CatalogHeaders = []CatalogParameter{}
		openAI.CatalogQuery = []CatalogParameter{}
		access[NativeOpenAI] = openAI
		gemini := access[NativeGemini]
		gemini.Models = []string{"new"}
		access[NativeGemini] = gemini
		saveDeclarations()
		requireMaintenanceError(t, store.SaveUpstreamCatalog(ctx, openAISource, []string{"a"}), nil)
		requireMaintenanceError(t, store.SaveUpstreamCatalog(ctx, geminiSource, []string{"late"}), ErrCatalogChanged)
		for native, want := range map[NativeInterface]string{NativeOpenAI: "a", NativeGemini: "prior"} {
			snapshot, err := store.ReadUpstreamCatalogModels(ctx, id, native)
			requireMaintenanceError(t, err, nil)
			if !slices.Equal(snapshot.Models, []string{want}) {
				t.Fatalf("%s catalog = %v, want [%s]", native, snapshot.Models, want)
			}
		}
	})
}

func TestPausedCatalogRejectsEarlierResult(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		native := NativeOpenAI
		base := "https://fixture.test"
		up, err := store.CreateUpstream(ctx, UpstreamConfig{DefaultBaseURL: &base, Connections: map[NativeInterface]UpstreamConnection{native: {}}})
		requireMaintenanceError(t, err, nil)
		access := ModelAccess{AutoUpdate: true, Models: []string{"manual"},
			CatalogFilter: &CatalogFilter{Mode: "all"}, CatalogExclude: []string{"manual"}}
		id, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: up, Material: "fixture",
			Authentication: map[NativeInterface]UpstreamAuth{native: {Mode: UpstreamAuthBearer}}, ModelAccess: map[NativeInterface]ModelAccess{native: access}})
		requireMaintenanceError(t, err, nil)
		source, err := store.UpstreamCatalogSource(ctx, id, native)
		requireMaintenanceError(t, err, nil)
		requireMaintenanceError(t, store.SaveUpstreamCatalog(ctx, source, []string{"manual", "prior"}), nil)

		setAutomatic := func(enabled bool) {
			t.Helper()
			_, marks, err := store.GetUpstreamCredentialForEdit(ctx, id)
			requireMaintenanceError(t, err, nil)
			access.AutoUpdate = enabled
			requireMaintenanceError(t, store.UpdateUpstreamCredential(ctx, id, UpstreamCredentialEdit{
				ModelAccess: &FieldEdit[map[NativeInterface]ModelAccess]{Baseline: marks.ModelAccess, Value: map[NativeInterface]ModelAccess{native: access}},
			}), nil)
		}
		setAutomatic(false)
		paused, err := store.UpstreamCatalogSource(ctx, id, native)
		requireMaintenanceError(t, err, nil)
		if paused.Declaration.UpdatesCatalogAutomatically() || !paused.Declaration.AdoptsCatalog() {
			t.Fatal("pausing the schedule removed the adopted catalog")
		}
		snapshot, err := store.ReadUpstreamCatalogModels(ctx, id, native)
		requireMaintenanceError(t, err, nil)
		effective, err := paused.Declaration.Effective(snapshot.Models)
		requireMaintenanceError(t, err, nil)
		if !slices.Equal(effective.Models, []string{"manual", "prior"}) {
			t.Fatalf("unexpected effective models after pause: %v", effective.Models)
		}
		setAutomatic(true)
		if err := store.SaveUpstreamCatalog(ctx, source, []string{"late"}); !errors.Is(err, ErrCatalogChanged) {
			t.Fatalf("refresh started before pause was accepted: %v", err)
		}
		snapshot, err = store.ReadUpstreamCatalogModels(ctx, id, native)
		requireMaintenanceError(t, err, nil)
		if !slices.Equal(snapshot.Models, []string{"manual", "prior"}) {
			t.Fatalf("earlier result overwrote the snapshot: %v", snapshot.Models)
		}
	})
}

func TestCatalogCandidatesExactRanges(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		up, err := store.CreateUpstream(ctx, UpstreamConfig{})
		requireMaintenanceError(t, err, nil)
		cred, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: up, Material: "fixture", ModelAccess: map[NativeInterface]ModelAccess{
			NativeAnthropic: {Models: []string{"Vendor/M"}},
			NativeOpenAI:    {Models: []string{"m"}},
		}})
		requireMaintenanceError(t, err, nil)
		rows, err := store.CatalogCandidates(ctx, []string{"Vendor/M", "vendor/m", "m"})
		requireMaintenanceError(t, err, nil)
		if len(rows) != 3 || len(rows[0].Matches) != 1 || rows[0].Matches[0].CredentialID != cred || rows[0].Matches[0].Native != NativeAnthropic || len(rows[1].Matches) != 0 || len(rows[2].Matches) != 1 || rows[2].Matches[0].Native != NativeOpenAI {
			t.Fatalf("unexpected exact matches: %+v", rows)
		}
	})
}

func TestCatalogCandidatesLongFilteredSnapshot(t *testing.T) {
	testMaintenanceDatabases(t, func(t *testing.T, config Config) {
		ctx, store := maintenanceStore(t, config)
		native := NativeOpenAI
		base := "https://fixture.test"
		up, err := store.CreateUpstream(ctx, UpstreamConfig{DefaultBaseURL: &base, Connections: map[NativeInterface]UpstreamConnection{native: {}}})
		requireMaintenanceError(t, err, nil)
		const total = 10_000
		models := make([]string, total)
		for i := range models {
			models[i] = fmt.Sprintf("Vendor/M%05d", i)
		}
		access := ModelAccess{Models: []string{"handwritten", "approved"},
			CatalogFilter: &CatalogFilter{Mode: "regex", Include: `(?i)vendor/m`, Exclude: `9$`}}
		credential, err := store.CreateUpstreamCredential(ctx, NewUpstreamCredential{UpstreamID: up, Material: "fixture",
			Authentication: map[NativeInterface]UpstreamAuth{native: {Mode: UpstreamAuthBearer}}, ModelAccess: map[NativeInterface]ModelAccess{native: access}})
		requireMaintenanceError(t, err, nil)
		source, err := store.UpstreamCatalogSource(ctx, credential, native)
		requireMaintenanceError(t, err, nil)
		requireMaintenanceError(t, store.SaveUpstreamCatalog(ctx, source, models), nil)
		snapshot, err := store.ReadUpstreamCatalogModels(ctx, credential, native)
		requireMaintenanceError(t, err, nil)
		if snapshot.Total == nil || *snapshot.Total != total || !slices.Equal(snapshot.Models, models) {
			t.Fatal("complete source did not preserve its original IDs")
		}
		preview, err := PreviewCatalogFilter(native, access, snapshot.Models, true)
		requireMaintenanceError(t, err, nil)
		if preview.MatchedTotal == nil || *preview.MatchedTotal != 9000 || preview.EffectiveTotal == nil || *preview.EffectiveTotal != 9002 ||
			preview.EffectiveModels == nil || !slices.Contains(*preview.EffectiveModels, "handwritten") {
			t.Fatal("large regex preview lost its source or manual contributions")
		}
		listed, err := store.CatalogCandidates(ctx, append(slices.Clone(models), "approved", "handwritten", "not-in-catalog"))
		requireMaintenanceError(t, err, nil)
		if len(listed) != total+3 {
			t.Fatalf("discovery returned %d IDs", len(listed))
		}
		for i, candidate := range listed {
			wantMatch := (i >= total || i%10 != 9) && i != total+2
			if (len(candidate.Matches) == 1) != wantMatch || wantMatch && candidate.Matches[0].CredentialID != credential {
				t.Fatalf("unexpected discovery for %s: %+v", candidate.WireID, candidate.Matches)
			}
		}
	})
}
