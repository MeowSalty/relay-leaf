package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
)

func (r *Runtime) RefreshCatalog(ctx context.Context) (ApplyState, error) {
	_, state, err := r.refreshCatalogWithCount(ctx)
	return state, err
}

func (r *Runtime) refreshCatalogWithCount(ctx context.Context) (int, ApplyState, error) {
	download, err := catalog.FetchModelsDev(ctx, nil, r.store.CatalogDir())
	if err != nil {
		return 0, "", err
	}
	defer download.Discard()
	state, err := r.Change(ctx, func() error { return r.store.SaveCatalog(ctx, download) },
		func() []PublicationTarget { return []PublicationTarget{{Kind: "models"}} })
	return download.Snapshot().Count(), state, err
}

func (r *Runtime) FetchUpstreamCatalog(ctx context.Context, id int64, native database.NativeInterface, adopt bool) ([]string, ApplyState, error) {
	return r.fetchUpstreamCatalog(ctx, id, native, adopt, false)
}

func (r *Runtime) fetchUpstreamCatalog(ctx context.Context, id int64, native database.NativeInterface, adopt, automatic bool) ([]string, ApplyState, error) {
	gate := &r.catalogGate[uint64(id)%uint64(len(r.catalogGate))]
	gate.Lock()
	defer gate.Unlock()
	key := catalogSource{id, native}
	source, err := r.prepareCatalogFetch(ctx, key, adopt, automatic)
	if err != nil {
		return nil, "", err
	}
	if adopt {
		defer r.endCatalogRefresh(key)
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
	var models []string
	input, err := source.ListingRequest()
	if err == nil {
		models, err = r.fetchUpstreamModelsWithProxy(ctx, input, source.Proxy)
	}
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
		identity := catalogIdentity(source.BaseURL, source.Material, source.Authentication, source.Declaration, source.Proxy)
		if identity != catalogIdentity(current.BaseURL, current.Material, current.Authentication, current.Declaration, current.Proxy) {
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

func (r *Runtime) PreviewUpstreamCatalog(ctx context.Context, input database.UpstreamCatalogPreview) ([]string, string, error) {
	return r.store.PreviewUpstreamCatalog(ctx, input, r.fetchUpstreamModelsWithProxy)
}

func (r *Runtime) fetchUpstreamModelsWithProxy(ctx context.Context, input database.UpstreamCatalogPreview, proxy *database.ExecutionOutboundProxy) ([]string, error) {
	secrets := append([]string{input.Material}, proxyPasswordSecrets(proxy)...)
	client, cleanup, err := r.acquireCatalogClient(proxy)
	if err != nil {
		return nil, &catalog.UpstreamFailure{
			Kind:   catalog.UpstreamUnreachable,
			Detail: sanitizeTargetError(err, secrets...),
		}
	}
	defer cleanup()
	models, err := fetchUpstreamModelsWithClient(ctx, client, input)
	if err != nil {
		scrubCatalogFailure(err, secrets...)
		return nil, err
	}
	return models, nil
}

func scrubCatalogFailure(err error, secrets ...string) {
	var failure *catalog.UpstreamFailure
	if !errors.As(err, &failure) || failure == nil || failure.Detail == "" {
		return
	}
	for _, secret := range secrets {
		if secret != "" {
			failure.Detail = strings.ReplaceAll(failure.Detail, secret, "[redacted]")
		}
	}
}

func fetchUpstreamModelsWithClient(ctx context.Context, client *http.Client, input database.UpstreamCatalogPreview) ([]string, error) {
	request := catalog.Request{BaseURL: input.BaseURL, Path: input.CatalogPath, Header: make(http.Header), Query: make(url.Values)}
	for _, header := range input.CatalogHeaders {
		request.Header.Set(header.Name, header.Value)
	}
	for _, param := range input.CatalogQuery {
		request.Query.Set(param.Name, param.Value)
	}
	switch input.Native {
	case database.NativeOpenAI:
		request.Format = catalog.OpenAI
	case database.NativeAnthropic:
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
	return catalog.FetchUpstream(ctx, client, request)
}

func (r *Runtime) catalogIntervals() (modelsDevAuto bool, modelsDevInterval, upstreamInterval time.Duration) {
	cfg := r.SystemSettings().Catalog
	modelsDevAuto = cfg.ModelsDevAutoUpdate
	modelsDevSec := cfg.ModelsDevRefreshIntervalSec
	if modelsDevSec < 300 {
		modelsDevSec = 3600
	}
	upstreamSec := cfg.UpstreamRefreshIntervalSec
	if upstreamSec < 300 {
		upstreamSec = 3600
	}
	return modelsDevAuto, time.Duration(modelsDevSec) * time.Second, time.Duration(upstreamSec) * time.Second
}

func (r *Runtime) syncCatalogs(ctx context.Context) {
	modelsDevAuto, modelsDevInterval, upstreamInterval := r.catalogIntervals()
	upstreamTick := time.NewTicker(upstreamInterval)
	defer upstreamTick.Stop()

	var modelsDevTick *time.Ticker
	var modelsDevCh <-chan time.Time
	if modelsDevAuto {
		modelsDevTick = time.NewTicker(modelsDevInterval)
		modelsDevCh = modelsDevTick.C
	}
	defer func() {
		if modelsDevTick != nil {
			modelsDevTick.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case <-r.catalogWake:
			r.refreshUpstreamCatalogs(ctx, r.takeCatalogSources(false))
		case <-upstreamTick.C:
			r.refreshUpstreamCatalogs(ctx, r.takeCatalogSources(true))
		case <-modelsDevCh:
			if r.SystemSettings().Catalog.ModelsDevAutoUpdate {
				// Local editing remains available if either observation source fails.
				r.syncModelsDevCatalog(ctx)
			}
		case <-r.catalogSettingsWake:
			nextAuto, nextModelsDevInterval, nextUpstreamInterval := r.catalogIntervals()
			if nextUpstreamInterval != upstreamInterval {
				upstreamTick.Reset(nextUpstreamInterval)
				upstreamInterval = nextUpstreamInterval
			}
			if nextAuto != modelsDevAuto || (nextAuto && nextModelsDevInterval != modelsDevInterval) {
				if modelsDevTick != nil {
					modelsDevTick.Stop()
					modelsDevTick = nil
					modelsDevCh = nil
				}
				modelsDevAuto = nextAuto
				modelsDevInterval = nextModelsDevInterval
				if modelsDevAuto {
					modelsDevTick = time.NewTicker(modelsDevInterval)
					modelsDevCh = modelsDevTick.C
				}
			}
		}
	}
}

func (r *Runtime) syncModelsDevCatalog(ctx context.Context) {
	started := time.Now()
	limited, cancel := context.WithTimeout(ctx, 45*time.Second)
	count, state, err := r.refreshCatalogWithCount(limited)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		r.logCatalogSyncFailed("models_dev", 0, "", err, time.Since(started))
		return
	}
	r.catalogLogger().Info("catalog.sync_succeeded",
		"source", "models_dev",
		"model_count", count,
		"apply_state", string(state),
		"duration_ms", time.Since(started).Milliseconds(),
	)
}

func (r *Runtime) refreshUpstreamCatalogs(ctx context.Context, sources []catalogSource) {
	for _, source := range sources {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		limited, cancel := context.WithTimeout(ctx, 35*time.Second)
		models, state, err := r.fetchUpstreamCatalog(limited, source.id, source.native, true, true)
		cancel()
		if errors.Is(err, errCatalogRefreshSuperseded) {
			continue
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			r.logCatalogSyncFailed("upstream", source.id, string(source.native), err, time.Since(started))
			continue
		}
		r.catalogLogger().Info("catalog.sync_succeeded",
			"source", "upstream",
			"credential_id", source.id,
			"native", string(source.native),
			"model_count", len(models),
			"apply_state", string(state),
			"duration_ms", time.Since(started).Milliseconds(),
		)
	}
}

func (r *Runtime) logCatalogSyncFailed(source string, credentialID int64, native string, err error, duration time.Duration) {
	failureKind := "internal"
	upstreamStatus := 0
	errText := logging.SanitizeError(err)
	var upstreamFailure *catalog.UpstreamFailure
	if errors.As(err, &upstreamFailure) {
		failureKind = string(upstreamFailure.Kind)
		upstreamStatus = upstreamFailure.UpstreamStatus
		if upstreamFailure.Detail != "" {
			errText = upstreamFailure.Detail
		} else {
			errText = upstreamFailure.Error()
		}
	} else if errors.Is(err, database.ErrCatalogChanged) {
		failureKind = "catalog_changed"
	}
	r.catalogLogger().Warn("catalog.sync_failed",
		"source", source,
		"credential_id", credentialID,
		"native", native,
		"failure_kind", failureKind,
		"upstream_status", upstreamStatus,
		"duration_ms", duration.Milliseconds(),
		"err", errText,
	)
}

type catalogSource struct {
	id     int64
	native database.NativeInterface
}

type CatalogStatus struct {
	State         string     `json:"state"`
	Activity      string     `json:"activity,omitempty"`
	LastAttemptAt *time.Time `json:"last_attempt_at,omitempty"`
	LastSuccessAt *time.Time `json:"last_success_at,omitempty"`
}

type catalogRefresh struct {
	identity [sha256.Size]byte
	status   CatalogStatus
}

func catalogIdentity(baseURL, material string, auth database.UpstreamAuth, declaration database.ModelAccess, proxy *database.ExecutionOutboundProxy) [sha256.Size]byte {
	proxySig := proxySignature(proxy)
	data, _ := json.Marshal([]any{baseURL, material, auth, declaration.CatalogPath,
		declaration.CatalogHeaders, declaration.CatalogQuery, proxySig[:]})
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
	return catalogIdentity(connection.BaseURL, current.credential.Material, auth, declaration, current.proxy), true
}

var errCatalogRefreshSuperseded = errors.New("queued catalog refresh superseded")

func (r *Runtime) prepareCatalogFetch(ctx context.Context, key catalogSource, adopt, automatic bool) (database.UpstreamCatalogSource, error) {
	if automatic {
		// Read and claim together so a source read before a pause cannot
		// consume the job queued when automatic updates resume.
		r.update.Lock()
		defer r.update.Unlock()
	}
	source, err := r.store.UpstreamCatalogSource(ctx, key.id, key.native)
	if !adopt {
		return source, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if automatic {
		_, queued := r.catalogPending[key]
		delete(r.catalogPending, key)
		if !queued || !catalogSourceAutomatic(r.currentTargets[key.id], key.native) {
			return database.UpstreamCatalogSource{}, errCatalogRefreshSuperseded
		}
	}
	identity, ok := r.currentCatalogIdentity(key)
	if err != nil || !ok {
		return source, err
	}
	entry, exists := r.catalogStatuses[key]
	if !exists || entry.identity != identity {
		entry = catalogRefresh{identity: identity, status: CatalogStatus{State: "unknown"}}
	}
	entry.status.Activity = "refreshing"
	r.catalogStatuses[key] = entry
	return source, nil
}

func (r *Runtime) endCatalogRefresh(key catalogSource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry, exists := r.catalogStatuses[key]; exists {
		entry.status.Activity = ""
		r.catalogStatuses[key] = entry
	}
}

func (r *Runtime) noteCatalogRefresh(source database.UpstreamCatalogSource, succeeded bool) {
	key := catalogSource{source.ID, source.Native}
	identity := catalogIdentity(source.BaseURL, source.Material, source.Authentication, source.Declaration, source.Proxy)
	r.mu.Lock()
	defer r.mu.Unlock()
	if current, ok := r.currentCatalogIdentity(key); !ok || current != identity ||
		!source.Declaration.SameCatalogIntent(r.currentTargets[key.id].credential.ModelAccess[key.native]) {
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
	status := CatalogStatus{State: "unknown"}
	entry, exists := r.catalogStatuses[key]
	if identity, ok := r.currentCatalogIdentity(key); exists && ok && identity == entry.identity {
		status = entry.status
	}
	if _, queued := r.catalogPending[key]; queued && status.Activity == "" && catalogSourceAutomatic(r.currentTargets[id], native) {
		status.Activity = "queued"
	}
	return status
}

func catalogSourceAutomatic(target target, native database.NativeInterface) bool {
	_, connected := target.upstream.Connections[native]
	_, authenticated := target.credential.Authentication[native]
	return target.upstream.Enabled && target.credential.Enabled && connected && authenticated &&
		target.credential.ModelAccess[native].UpdatesCatalogAutomatically()
}

// A complete preview adopted with a credential satisfies the first automatic
// refresh. Install the status and retire any queued work before releasing mu.
func (r *Runtime) updateCatalogSources(next map[int64]target, affected []PublicationTarget) {
	previous := r.currentTargets
	r.currentTargets = next
	for id, current := range next {
		for native := range current.credential.ModelAccess {
			if catalogSourceAutomatic(current, native) && !catalogSourceAutomatic(previous[id], native) {
				r.catalogPending[catalogSource{id, native}] = struct{}{}
			}
		}
	}
	for _, change := range affected {
		for _, native := range change.AdoptedCatalogs {
			key := catalogSource{change.ID, native}
			delete(r.catalogPending, key)
			if identity, ok := r.currentCatalogIdentity(key); ok {
				now := time.Now().UTC()
				r.catalogStatuses[key] = catalogRefresh{
					identity: identity,
					status:   CatalogStatus{State: "current", LastAttemptAt: &now, LastSuccessAt: &now},
				}
			}
		}
	}
	if len(r.catalogPending) != 0 {
		select {
		case r.catalogWake <- struct{}{}:
		default:
		}
	}
}

func (r *Runtime) takeCatalogSources(periodic bool) []catalogSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	if periodic {
		for id, current := range r.currentTargets {
			for native := range current.credential.ModelAccess {
				if catalogSourceAutomatic(current, native) {
					r.catalogPending[catalogSource{id, native}] = struct{}{}
				}
			}
		}
	}
	// The single worker processes a batch sequentially. Leave later entries
	// queued until they acquire the gate, even if an earlier request is slow.
	result := make([]catalogSource, 0, len(r.catalogPending))
	for source := range r.catalogPending {
		if catalogSourceAutomatic(r.currentTargets[source.id], source.native) {
			result = append(result, source)
		} else {
			delete(r.catalogPending, source)
		}
	}
	return result
}
