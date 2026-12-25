package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database/ent/outboundproxy"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamconnection"
)

// Keep successful listings out of persistent configuration until the editor
// adopts them. A full catalog can exceed the management request body limit.
const (
	catalogPreviewTTL      = 30 * time.Minute
	maxCatalogPreviews     = 128
	maxCatalogPreviewBytes = 64 << 20
)

type previewBinding struct {
	credentialID string
	native       NativeInterface
	owner        EditMark
}

type catalogPreview struct {
	previewBinding
	token        string
	source, base EditMark
	models       []string
	expires      time.Time
	size         int
}

type catalogPreviewCache struct {
	mu      sync.Mutex
	pending map[previewBinding]string
	entries []catalogPreview // oldest first
	bytes   int
}

func previewOwner(ctx context.Context) EditMark {
	auth, _ := ctx.Value(adminAuthorizationKey{}).(AdminAuthorization)
	return editSigningKey.mark("catalog-preview", auth.TokenID, "owner", []any{auth.AccountID, auth.Generation})
}

// A valid new request supersedes both the last preview and any outstanding
// listing for this binding, even when the new listing fails or is canceled.
// Unsaved credentials have no shared identity and can be edited side by side.
func (c *catalogPreviewCache) begin(binding previewBinding, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == nil {
		c.pending = make(map[previewBinding]string)
	}
	c.pending[binding] = token
	c.entries = slices.DeleteFunc(c.entries, func(entry catalogPreview) bool {
		if entry.previewBinding != binding {
			return false
		}
		c.bytes -= entry.size
		return true
	})
}

func (c *catalogPreviewCache) end(binding previewBinding, token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending[binding] == token {
		delete(c.pending, binding)
	}
}

func (c *catalogPreviewCache) put(entry catalogPreview) error {
	if entry.size > maxCatalogPreviewBytes {
		return &catalog.UpstreamFailure{Kind: catalog.UpstreamResponseTooLarge}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry.credentialID != "" && c.pending[entry.previewBinding] != entry.token {
		return previewChanged("credential_id")
	}
	now := time.Now()
	c.entries = slices.DeleteFunc(c.entries, func(previous catalogPreview) bool {
		if !now.Before(previous.expires) {
			c.bytes -= previous.size
			return true
		}
		return false
	})
	for len(c.entries) >= maxCatalogPreviews || c.bytes+entry.size > maxCatalogPreviewBytes {
		c.bytes -= c.entries[0].size
		c.entries[0] = catalogPreview{}
		c.entries = c.entries[1:]
	}
	entry.expires = now.Add(catalogPreviewTTL)
	c.entries = append(c.entries, entry)
	c.bytes += entry.size
	return nil
}

func (c *catalogPreviewCache) get(ctx context.Context, native NativeInterface, token string) (catalogPreview, bool) {
	owner := previewOwner(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.entries {
		if entry.token == token && entry.native == native && entry.owner == owner && time.Now().Before(entry.expires) {
			return entry, true
		}
	}
	return catalogPreview{}, false
}

func previewChanged(field string) error {
	return &FieldInputError{Field: field, Err: ErrCatalogChanged}
}

// The cache keeps neither a material copy nor a proxy password. Proxy display
// names and the model range do not affect the outbound request.
func previewSource(input UpstreamCatalogPreview, proxy *ExecutionOutboundProxy) EditMark {
	var outbound []any
	if proxy != nil {
		outbound = []any{proxy.ID, proxy.URL, proxy.Username, proxy.Password}
	}
	return editSigningKey.mark("catalog-preview", 0, "source", []any{input, outbound})
}

// Check the original binding as well as the proposed source. In particular, a
// newer saved catalog must not be replaced by a preview from an older edit.
func previewBaseline(owner Upstream, credential UpstreamCredential, material string, native NativeInterface, models []string) EditMark {
	access := credential.ModelAccess[native]
	auth := credential.Authentication[native]
	var inherited *UpstreamAuth
	if auth.Mode == UpstreamAuthInherit {
		inherited = owner.Connections[native].DefaultAuthentication
	}
	return editSigningKey.mark("catalog-preview", credential.ID, string(native), []any{
		owner.ID, owner.Generation, credential.Generation, auth, inherited,
		material, access.catalogRevision, catalogSnapshotID(models),
	})
}

func (s *Store) resolveCatalogPreview(ctx context.Context, input UpstreamCatalogPreview) (UpstreamCatalogPreview, *ExecutionOutboundProxy, EditMark, error) {
	if input.CredentialID == "" {
		if err := input.Validate(); err != nil {
			return input, nil, "", err
		}
		proxy, err := s.ResolvePreviewProxy(ctx, input.ProxyID)
		return input, proxy, "", err
	}
	id, err := strconv.ParseInt(input.CredentialID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != input.CredentialID {
		return input, nil, "", &CatalogInputError{"credential_id", "invalid_credential_id", "invalid upstream credential ID"}
	}
	if err := validateCatalogNative(input.Native); err != nil {
		return input, nil, "", err
	}
	var proxy *ExecutionOutboundProxy
	var baseline EditMark
	err = s.transact(ctx, sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, "", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		var material string
		credential, err := readUpstreamCredential(ctx, tx, id, &material)
		if err != nil {
			return err
		}
		owner, err := readUpstream(ctx, tx, credential.UpstreamID)
		if err != nil {
			return err
		}
		connection, err := catalogConnection(owner, credential, input.Native)
		if err != nil {
			return err
		}
		// Never send saved material to an address or proxy supplied by the editor.
		if input.BaseURL != connection.BaseURL || !reflect.DeepEqual(input.ProxyID, owner.ProxyID) {
			return previewChanged("credential_id")
		}
		if input.Material == "" {
			input.Material = material
		}
		if err := input.Validate(); err != nil {
			return err
		}
		proxy, err = readPreviewProxy(ctx, tx, owner.ProxyID)
		if err != nil {
			return err
		}
		snapshots, err := readCatalogSnapshots(ctx, tx, id)
		if err != nil {
			return err
		}
		baseline = previewBaseline(owner, credential, material, input.Native, snapshots[string(input.Native)])
		return nil
	})
	return input, proxy, baseline, err
}

// PreviewUpstreamCatalog runs the listing outside any database transaction.
// Only a complete result from a still-current source receives a handle.
func (s *Store) PreviewUpstreamCatalog(ctx context.Context, input UpstreamCatalogPreview,
	fetch func(context.Context, UpstreamCatalogPreview, *ExecutionOutboundProxy) ([]string, error),
) ([]string, string, error) {
	request, proxy, base, err := s.resolveCatalogPreview(ctx, input)
	if err != nil {
		return nil, "", err
	}
	source := previewSource(request, proxy)
	binding := previewBinding{credentialID: input.CredentialID, native: input.Native, owner: previewOwner(ctx)}
	token := rand.Text()
	if binding.credentialID != "" {
		s.previews.begin(binding, token)
		defer s.previews.end(binding, token)
	}
	models, err := fetch(ctx, request, proxy)
	if err != nil {
		return nil, "", err
	}
	if input.CredentialID != "" || input.ProxyID != nil {
		current, currentProxy, currentBase, err := s.resolveCatalogPreview(ctx, input)
		if err != nil {
			return nil, "", err
		}
		if base != currentBase || source != previewSource(current, currentProxy) {
			return nil, "", previewChanged("credential_id")
		}
	}
	models, err = normalizeModels(models)
	if err != nil {
		return nil, "", err
	}
	if models == nil {
		models = []string{}
	}
	size := len(models) * 16
	for _, model := range models {
		size += len(model)
	}
	entry := catalogPreview{
		previewBinding: binding, token: token, source: source, base: base, models: slices.Clone(models), size: size,
	}
	if err := s.previews.put(entry); err != nil {
		return nil, "", err
	}
	return models, entry.token, nil
}

func (s *Store) CatalogPreviewModels(ctx context.Context, native NativeInterface, token string) ([]string, error) {
	entry, ok := s.previews.get(ctx, native, token)
	if !ok {
		return nil, previewChanged("preview_token")
	}
	return slices.Clone(entry.models), nil
}

// Called inside the credential write transaction, after applying field edits.
// Preserve other interfaces' snapshots and invalidate earlier in-flight work
// even when adopting a preview without changing any declaration fields.
func (s *Store) adoptCatalogPreviews(ctx context.Context, tx transaction, before UpstreamCredential, oldMaterial string, after *NewUpstreamCredential) (map[string][]string, error) {
	// Keep the effective address, default authentication and proxy stable
	// through commit, including when another client uses direct SQL.
	if err := lockConfigTables(ctx, tx, []string{upstream.Table, upstreamconnection.Table, outboundproxy.Table}); err != nil {
		return nil, err
	}
	owner, err := readUpstream(ctx, tx, after.UpstreamID)
	if err != nil {
		return nil, err
	}
	proxy, err := readPreviewProxy(ctx, tx, owner.ProxyID)
	if err != nil {
		return nil, err
	}
	auth := ResolveConcreteAuthentication(owner.UpstreamConfig, after.Material, after.Authentication)
	var snapshots map[string][]string
	var credentialID string
	if before.ID != 0 {
		credentialID = strconv.FormatInt(before.ID, 10)
		snapshots, err = readCatalogSnapshots(ctx, tx, before.ID)
		if err != nil {
			return nil, err
		}
	}
	if snapshots == nil {
		snapshots = make(map[string][]string)
	}
	after.ModelAccess = maps.Clone(after.ModelAccess)
	for native, token := range after.CatalogPreviews {
		field := "catalog_previews." + string(native)
		entry, ok := s.previews.get(ctx, native, token)
		if !ok || entry.credentialID != credentialID || !owner.Enabled {
			return nil, previewChanged(field)
		}
		if before.ID != 0 && (!before.Enabled || entry.base != previewBaseline(owner, before, oldMaterial, native, snapshots[string(native)])) {
			return nil, previewChanged(field)
		}
		access := after.ModelAccess[native]
		if !access.AdoptsCatalog() {
			return nil, catalogParameterError("model_access."+string(native)+".catalog_filter", "missing_catalog_filter", "select a directory filter before adopting the preview")
		}
		connection, _ := owner.EffectiveConnection(native)
		source := UpstreamCatalogSource{Native: native, BaseURL: connection.BaseURL, Material: after.Material, Authentication: auth[native], Declaration: access}
		request, err := source.ListingRequest()
		if err != nil {
			return nil, err
		}
		request.CredentialID, request.ProxyID = credentialID, owner.ProxyID
		if entry.source != previewSource(request, proxy) {
			return nil, previewChanged(field)
		}
		snapshots[string(native)] = entry.models
		access.catalogRevision = rand.Text()
		after.ModelAccess[native] = access
	}
	return snapshots, nil
}
