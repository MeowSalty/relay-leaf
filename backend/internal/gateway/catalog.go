package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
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

func (r *Runtime) FetchUpstreamCatalog(ctx context.Context, id int64, native database.NativeInterface, adopt bool) ([]string, ApplyState, error) {
	return r.fetchUpstreamCatalog(ctx, id, native, adopt, false)
}

func (r *Runtime) fetchUpstreamCatalog(ctx context.Context, id int64, native database.NativeInterface, adopt, automatic bool) ([]string, ApplyState, error) {
	gate := &r.catalogGate[uint64(id)%uint64(len(r.catalogGate))]
	gate.Lock()
	defer gate.Unlock()
	source, err := r.store.UpstreamCatalogSource(ctx, id, native)
	if err != nil {
		return nil, "", err
	}
	if automatic && !source.Declaration.UpdatesCatalogAutomatically() {
		return nil, "", database.ErrCatalogChanged
	}
	if adopt && !source.Declaration.AdoptsCatalog() {
		return nil, "", &database.CatalogInputError{
			Field:   "model_access." + string(native) + ".catalog_filter",
			Reason:  "missing_catalog_filter",
			Message: "save a directory filter before adopting the upstream model list",
		}
	}
	models, err := fetchUpstreamModels(ctx, database.UpstreamCatalogPreview{
		Native: source.Native, BaseURL: source.BaseURL, CatalogPath: source.Declaration.CatalogPath,
		Authentication: source.Authentication, Material: source.Material,
	})
	if err != nil {
		if adopt {
			current, readErr := r.store.UpstreamCatalogSource(ctx, id, native)
			if readErr == nil && reflect.DeepEqual(current, source) {
				r.noteCatalogRefresh(source, false)
			}
		}
		return nil, "", err
	}
	if !adopt {
		current, err := r.store.UpstreamCatalogSource(ctx, id, native)
		if err != nil {
			return nil, "", err
		}
		identity := catalogIdentity(source.BaseURL, source.Material, source.Authentication, source.Declaration)
		if identity != catalogIdentity(current.BaseURL, current.Material, current.Authentication, current.Declaration) {
			return nil, "", database.ErrCatalogChanged
		}
		return models, NotApplicable, nil
	}
	state, err := r.Change(ctx, func() error { return r.store.SaveUpstreamCatalog(ctx, source, models) },
		func() []PublicationTarget { return []PublicationTarget{{Kind: "credential", ID: id}} })
	if !errors.Is(err, database.ErrCatalogChanged) && !errors.Is(err, database.ErrCommitOutcomeUnknown) {
		r.noteCatalogRefresh(source, err == nil)
	}
	return models, state, err
}

func PreviewUpstreamModels(ctx context.Context, input database.UpstreamCatalogPreview) ([]string, error) {
	if err := input.Validate(); err != nil {
		return nil, err
	}
	return fetchUpstreamModels(ctx, input)
}

func fetchUpstreamModels(ctx context.Context, input database.UpstreamCatalogPreview) ([]string, error) {
	request := catalog.Request{BaseURL: input.BaseURL, Path: input.CatalogPath, Header: make(http.Header)}
	switch input.Native {
	case database.NativeResponses, database.NativeChatCompletions:
		request.Format = catalog.OpenAI
	case database.NativeMessages:
		request.Format = catalog.Anthropic
		request.Header.Set("Anthropic-Version", "2023-06-01")
	case database.NativeGemini:
		request.Format = catalog.Gemini
		request.Version = "v1beta"
	}
	if input.Authentication.Mode == database.UpstreamAuthBearer {
		request.Header.Set("Authorization", "Bearer "+input.Material)
	} else {
		request.Header.Set(input.Authentication.HeaderName, input.Authentication.Prefix+input.Material)
	}
	return catalog.FetchUpstream(ctx, nil, request)
}

func (r *Runtime) syncCatalogs(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.catalogWake:
			r.refreshUpstreamCatalogs(ctx, r.takeCatalogSources(false))
		case <-tick.C:
			r.refreshUpstreamCatalogs(ctx, r.takeCatalogSources(true))
			// Local editing remains available if either observation source fails.
			limited, cancel := context.WithTimeout(ctx, 45*time.Second)
			_, _ = r.RefreshCatalog(limited)
			cancel()
		}
	}
}

func (r *Runtime) refreshUpstreamCatalogs(ctx context.Context, sources []catalogSource) {
	for _, source := range sources {
		if ctx.Err() != nil {
			return
		}
		limited, cancel := context.WithTimeout(ctx, 35*time.Second)
		_, _, _ = r.fetchUpstreamCatalog(limited, source.id, source.native, true, true)
		cancel()
	}
}

type catalogSource struct {
	id     int64
	native database.NativeInterface
}

type CatalogStatus struct {
	State         string     `json:"state"`
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
}

type catalogRefresh struct {
	identity [sha256.Size]byte
	status   CatalogStatus
}

func catalogIdentity(baseURL, material string, auth database.UpstreamAuth, declaration database.ModelAccess) [sha256.Size]byte {
	data, _ := json.Marshal([]any{baseURL, material, auth, declaration.CatalogPath})
	return sha256.Sum256(data)
}

func (r *Runtime) currentCatalogIdentity(key catalogSource) ([sha256.Size]byte, bool) {
	current, ok := r.currentTargets[key.id]
	if !ok || !current.upstream.Enabled || !current.credential.Enabled {
		return [sha256.Size]byte{}, false
	}
	connection, connected := current.upstream.Connections[key.native]
	auth, authenticated := current.credential.Authentication[key.native]
	declaration := current.credential.ModelAccess[key.native]
	if !connected || !authenticated || !declaration.AdoptsCatalog() {
		return [sha256.Size]byte{}, false
	}
	return catalogIdentity(connection.BaseURL, current.credential.Material, auth, declaration), true
}

func (r *Runtime) noteCatalogRefresh(source database.UpstreamCatalogSource, succeeded bool) {
	key := catalogSource{source.ID, source.Native}
	identity := catalogIdentity(source.BaseURL, source.Material, source.Authentication, source.Declaration)
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.currentCatalogIdentity(key); !ok || current != identity {
		return
	}
	prior := r.catalogStatuses[key]
	if prior.identity != identity {
		prior = catalogRefresh{identity: identity}
	}
	now := time.Now().UTC()
	prior.status.LastAttemptAt = &now
	prior.status.State = "refresh_failed"
	if succeeded {
		prior.status.State = "current"
		prior.status.LastSuccessAt = &now
	}
	r.catalogStatuses[key] = prior
}

func (r *Runtime) CredentialCatalogStatus(id int64, native database.NativeInterface) CatalogStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := catalogSource{id, native}
	entry, exists := r.catalogStatuses[key]
	if identity, ok := r.currentCatalogIdentity(key); exists && ok && identity == entry.identity {
		return entry.status
	}
	return CatalogStatus{State: "unknown"}
}

func catalogSourceAutomatic(target target, native database.NativeInterface) bool {
	_, connected := target.upstream.Connections[native]
	_, authenticated := target.credential.Authentication[native]
	return target.upstream.Enabled && target.credential.Enabled && connected && authenticated &&
		target.credential.ModelAccess[native].UpdatesCatalogAutomatically()
}

// Called with r.mu held before replacing the current targets.
func (r *Runtime) queueNewCatalogSources(next map[int64]target) {
	queued := false
	for id, current := range next {
		for native := range current.credential.ModelAccess {
			if catalogSourceAutomatic(current, native) && !catalogSourceAutomatic(r.currentTargets[id], native) {
				r.catalogPending[catalogSource{id, native}] = struct{}{}
				queued = true
			}
		}
	}
	if queued {
		select {
		case r.catalogWake <- struct{}{}:
		default:
		}
	}
}

func (r *Runtime) takeCatalogSources(periodic bool) []catalogSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	var result []catalogSource
	if periodic {
		for id, current := range r.currentTargets {
			for native := range current.credential.ModelAccess {
				if catalogSourceAutomatic(current, native) {
					result = append(result, catalogSource{id, native})
				}
			}
		}
	} else {
		for source := range r.catalogPending {
			if catalogSourceAutomatic(r.currentTargets[source.id], source.native) {
				result = append(result, source)
			}
		}
	}
	clear(r.catalogPending)
	return result
}
