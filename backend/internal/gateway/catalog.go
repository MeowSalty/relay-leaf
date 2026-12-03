package gateway

import (
	"context"
	"net/http"
	"os"
	"time"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database"
)

func (r *Runtime) RefreshCatalog(ctx context.Context) (ApplyState, error) {
	snapshot, err := catalog.FetchModelsDev(ctx, nil)
	if err != nil {
		return "", err
	}
	directory := os.Getenv("RELAY_LEAF_CATALOG_CACHE_DIR")
	file, err := os.CreateTemp(directory, "relay-leaf-models-dev-*.json")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(snapshot.Raw); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(file.Name())
	if err != nil {
		return "", err
	}
	persisted, err := catalog.ParseModelsDev(raw)
	if err != nil {
		return "", err
	}
	persisted.FetchedAt = snapshot.FetchedAt
	return r.Change(ctx, func() error { return r.store.SaveCatalog(ctx, persisted) },
		func() []PublicationTarget { return []PublicationTarget{{Kind: "models"}} })
}

func (r *Runtime) FetchUpstreamCatalog(ctx context.Context, id int64, native database.NativeInterface) ([]string, ApplyState, error) {
	gate := &r.catalogGate[uint64(id)%uint64(len(r.catalogGate))]
	gate.Lock()
	defer gate.Unlock()
	source, err := r.store.UpstreamCatalogSource(ctx, id, native)
	if err != nil {
		return nil, "", err
	}
	request := catalog.Request{BaseURL: source.BaseURL, Path: source.Declaration.CatalogPath, Header: make(http.Header)}
	switch native {
	case database.NativeResponses, database.NativeChatCompletions:
		request.Format = catalog.OpenAI
	case database.NativeMessages:
		request.Format = catalog.Anthropic
		request.Header.Set("Anthropic-Version", "2023-06-01")
	case database.NativeGemini:
		request.Format = catalog.Gemini
		request.Version = "v1beta"
	}
	if source.Authentication.Mode == database.UpstreamAuthBearer {
		request.Header.Set("Authorization", "Bearer "+source.Material)
	} else {
		request.Header.Set(source.Authentication.HeaderName, source.Authentication.Prefix+source.Material)
	}
	models, err := catalog.FetchUpstream(ctx, nil, request)
	if err != nil {
		return nil, "", err
	}
	if source.Declaration.Source != "follow" && source.Declaration.Source != "augment" {
		return models, "not_applicable", nil
	}
	state, err := r.Change(ctx, func() error { return r.store.SaveUpstreamCatalog(ctx, source, models) },
		func() []PublicationTarget { return []PublicationTarget{{Kind: "credential", ID: id}} })
	return models, state, err
}

func (r *Runtime) syncCatalogs(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			// Local editing remains available if either observation source fails.
			limited, cancel := context.WithTimeout(ctx, 45*time.Second)
			_, _ = r.RefreshCatalog(limited)
			cancel()
			for _, source := range r.catalogSources() {
				limited, cancel := context.WithTimeout(ctx, 35*time.Second)
				_, _, _ = r.FetchUpstreamCatalog(limited, source.id, source.native)
				cancel()
			}
		}
	}
}

type catalogSource struct {
	id     int64
	native database.NativeInterface
}

func (r *Runtime) catalogSources() []catalogSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	var result []catalogSource
	for id, target := range r.currentTargets {
		if !target.upstream.Enabled || !target.credential.Enabled {
			continue
		}
		for native, declaration := range target.credential.ModelAccess {
			if declaration.Source == "follow" || declaration.Source == "augment" {
				result = append(result, catalogSource{id, native})
			}
		}
	}
	return result
}
