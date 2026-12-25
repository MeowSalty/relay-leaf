package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database/ent"
	"relay-leaf/backend/internal/database/ent/directorysnapshot"
	"relay-leaf/backend/internal/database/ent/outboundproxy"
	"relay-leaf/backend/internal/database/ent/publicmodel"
	"relay-leaf/backend/internal/database/ent/upstream"
	"relay-leaf/backend/internal/database/ent/upstreamconnection"
	"relay-leaf/backend/internal/database/ent/upstreamcredential"
	"relay-leaf/backend/internal/database/ent/upstreamcredentialauth"
)

const modelsDev = "models.dev"

var ErrCatalogChanged = errors.New("model catalog source changed during refresh")
var ErrCatalogUnavailable = errors.New("local Models.dev catalog unavailable")

type modelDirectory struct {
	dir     string
	publish sync.Mutex
	mu      sync.Mutex
	index   catalog.Snapshot
}

func (s *Store) CatalogDir() string { return s.directory.dir }

func (s *Store) currentCatalogMembers(ctx context.Context, tx transaction, id *string) ([]string, error) {
	if id == nil {
		return nil, nil
	}
	snapshot, err := s.catalogSnapshot(ctx, tx)
	if errors.Is(err, ErrCatalogUnavailable) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	members, found := snapshot.Members(*id)
	if !found {
		return nil, nil
	}
	return members, nil
}

// Read the version inside the caller's transaction, including when adopting
// members during an edit or resolving an earlier unknown commit.
func (s *Store) catalogSnapshot(ctx context.Context, tx transaction) (catalog.Snapshot, error) {
	d := &s.directory
	d.mu.Lock()
	defer d.mu.Unlock()
	row, err := tx.DirectorySnapshot.Get(ctx, modelsDev)
	if ent.IsNotFound(err) {
		return catalog.Snapshot{}, nil
	}
	if err != nil {
		return catalog.Snapshot{}, dbError("read model directory", err)
	}
	if d.index.ContentHash() != row.ContentHash || row.ContentHash == "" {
		index, err := catalog.LoadModelsDev(d.dir, row.ContentHash)
		if err != nil {
			return catalog.Snapshot{}, fmt.Errorf("%w: %w", ErrCatalogUnavailable, err)
		}
		d.index = index
	}
	d.index.FetchedAt = row.FetchedAt
	return d.index, nil
}

func (s *Store) Catalog(ctx context.Context) (catalog.Snapshot, error) {
	var result catalog.Snapshot
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		result, err = s.catalogSnapshot(ctx, tx)
		return err
	})
	return result, err
}

func (s *Store) SaveCatalog(ctx context.Context, download *catalog.Download) error {
	d := &s.directory
	// Serialize file replacement and retirement through the commit result.
	d.publish.Lock()
	defer d.publish.Unlock()
	snapshot := download.Snapshot()
	hash := snapshot.ContentHash()
	var oldHash string
	var installed bool
	err := s.maintainConfig(ctx, "commit model directory and adopted members", []string{directorysnapshot.Table, publicmodel.Table}, func(tx transaction) error {
		previous, err := tx.DirectorySnapshot.Get(ctx, modelsDev)
		if err != nil && !ent.IsNotFound(err) {
			return dbError("read previous model directory", err)
		}
		if previous != nil {
			oldHash = previous.ContentHash
			if !snapshot.FetchedAt.After(previous.FetchedAt) {
				return ErrCatalogChanged
			}
		}
		if err := download.Install(d.dir); err != nil {
			return err
		}
		installed = true
		if previous == nil {
			err = tx.DirectorySnapshot.Create().SetID(modelsDev).SetFetchedAt(snapshot.FetchedAt).SetContentHash(hash).Exec(ctx)
		} else {
			err = tx.DirectorySnapshot.UpdateOneID(modelsDev).SetFetchedAt(snapshot.FetchedAt).SetContentHash(hash).Exec(ctx)
		}
		if err != nil {
			return dbError("save model directory", err)
		}
		models, err := tx.PublicModel.Query().Where(publicmodel.FollowCatalogEQ(true)).All(ctx)
		if err != nil {
			return dbError("find directory-following models", err)
		}
		for _, model := range models {
			if model.CatalogID == nil {
				continue
			}
			members, found := snapshot.Members(*model.CatalogID)
			if !found || (model.CatalogMembers != nil && slices.Equal(model.CatalogMembers, members)) {
				continue
			}
			if err := tx.PublicModel.UpdateOneID(model.ID).SetCatalogMembers(members).Exec(ctx); err != nil {
				return dbError("save adopted directory members", err)
			}
		}
		return nil
	})
	if err != nil {
		// Either version may be authoritative after an unconfirmed commit.
		if installed && oldHash != hash && !errors.Is(err, ErrCommitOutcomeUnknown) {
			catalog.RemoveModelsDev(d.dir, hash)
		}
		return err
	}
	d.mu.Lock()
	d.index = snapshot
	if oldHash != "" && oldHash != hash {
		catalog.RemoveModelsDev(d.dir, oldHash)
	}
	d.mu.Unlock()
	return nil
}

type UpstreamCatalogSource struct {
	ID             int64
	Native         NativeInterface
	BaseURL        string
	Material       string
	Authentication UpstreamAuth
	Declaration    ModelAccess
	Proxy          *ExecutionOutboundProxy
}

type UpstreamCatalogPreview struct {
	CredentialID   string             `json:"credential_id,omitempty"`
	Native         NativeInterface    `json:"native_interface"`
	BaseURL        string             `json:"base_url"`
	CatalogPath    string             `json:"catalog_path"`
	CatalogHeaders []CatalogParameter `json:"catalog_headers,omitempty"`
	CatalogQuery   []CatalogParameter `json:"catalog_query,omitempty"`
	ProxyID        *string            `json:"proxy_id"`
	Authentication UpstreamAuth       `json:"authentication"`
	Material       string             `json:"material"`
}

// ListingRequest checks the current authentication before sending. Keeping
// the resolved source lets the runtime attribute a conflict to this refresh.
func (source UpstreamCatalogSource) ListingRequest() (UpstreamCatalogPreview, error) {
	access := source.Declaration
	prefix := "model_access." + string(source.Native) + "."
	if err := checkCatalogAuthHeader(prefix, access.CatalogHeaders, source.Authentication); err != nil {
		return UpstreamCatalogPreview{}, err
	}
	return UpstreamCatalogPreview{
		Native: source.Native, BaseURL: source.BaseURL, CatalogPath: access.CatalogPath,
		CatalogHeaders: access.CatalogHeaders, CatalogQuery: access.CatalogQuery,
		Authentication: source.Authentication, Material: source.Material,
	}, nil
}

type CatalogInputError struct {
	Field   string
	Reason  string
	Message string
}

func (err *CatalogInputError) Error() string { return err.Message }

func (err *CatalogInputError) Unwrap() error { return ErrInvalidUpstreamCredential }

func validateCatalogNative(native NativeInterface) error {
	if !supportsNativeInterface(native) {
		return &CatalogInputError{"native_interface", "invalid_native_interface", "unsupported native interface"}
	}
	return nil
}

func validateCatalogAddress(baseURL, path, baseField, pathField string) error {
	if !validUpstreamBaseURL(baseURL) || !catalog.ValidUpstreamBaseURL(baseURL) {
		return &CatalogInputError{baseField, "invalid_base_url", "invalid model list base URL"}
	}
	if path != "" && (!validUpstreamEndpointPath(path, false) || !catalog.ValidUpstreamPath(path)) {
		return &CatalogInputError{pathField, "invalid_catalog_path", "invalid model list path"}
	}
	return nil
}

func (input UpstreamCatalogPreview) Validate() error {
	if err := validateCatalogNative(input.Native); err != nil {
		return err
	}
	if err := validateCatalogAddress(input.BaseURL, input.CatalogPath, "base_url", "catalog_path"); err != nil {
		return err
	}
	if err := validateCatalogParameters("", input.CatalogHeaders, input.CatalogQuery); err != nil {
		return err
	}
	if input.ProxyID != nil {
		if _, _, err := ParseOptionalProxyID(input.ProxyID); err != nil {
			return &CatalogInputError{"proxy_id", "invalid_proxy_id", "invalid outbound proxy ID"}
		}
	}
	if !validConcreteUpstreamAuth(input.Authentication) {
		return &CatalogInputError{"authentication", "invalid_authentication", "invalid model list authentication"}
	}
	if err := checkCatalogAuthHeader("", input.CatalogHeaders, input.Authentication); err != nil {
		return err
	}
	if !validUpstreamMaterial(input.Material) || (input.Authentication.Mode == UpstreamAuthBearer && strings.ContainsAny(input.Material, " \t")) {
		return &CatalogInputError{"material", "invalid_material", "invalid material for model list authentication"}
	}
	return nil
}

func catalogConnection(upstream Upstream, credential UpstreamCredential, native NativeInterface) (UpstreamConnection, error) {
	if !upstream.Enabled {
		return UpstreamConnection{}, &CatalogInputError{"upstream.enabled", "upstream_disabled", "upstream is disabled"}
	}
	if !credential.Enabled {
		return UpstreamConnection{}, &CatalogInputError{"enabled", "credential_disabled", "credential is disabled"}
	}
	connection, connected := upstream.EffectiveConnection(native)
	if !connected {
		return UpstreamConnection{}, &CatalogInputError{"connections." + string(native), "missing_connection", "saved connection is missing for this native interface"}
	}
	return connection, nil
}

func readUpstreamCatalogSource(ctx context.Context, tx transaction, id int64, native NativeInterface) (UpstreamCatalogSource, error) {
	var material string
	credential, err := readUpstreamCredential(ctx, tx, id, &material)
	if err != nil {
		return UpstreamCatalogSource{}, err
	}
	upstream, err := readUpstream(ctx, tx, credential.UpstreamID)
	if err != nil {
		return UpstreamCatalogSource{}, err
	}
	connection, err := catalogConnection(upstream, credential, native)
	if err != nil {
		return UpstreamCatalogSource{}, err
	}
	connectionField := "connections." + string(native)
	declaredAuth, authenticated := credential.Authentication[native]
	if !authenticated {
		return UpstreamCatalogSource{}, &CatalogInputError{"authentication." + string(native), "missing_authentication", "saved authentication is missing for this native interface"}
	}
	effectiveAuth := resolveInterfaceAuthentication(upstream.UpstreamConfig, material, native, declaredAuth)
	if !effectiveAuth.Resolved {
		switch effectiveAuth.Issue {
		case "missing_upstream_default", "missing_upstream_connection":
			return UpstreamCatalogSource{}, &CatalogInputError{
				Field:   connectionField + ".default_authentication",
				Reason:  "missing_authentication",
				Message: "saved upstream default authentication is missing for this native interface",
			}
		case "invalid_bearer_material":
			return UpstreamCatalogSource{}, &CatalogInputError{
				Field:   "material",
				Reason:  "invalid_material",
				Message: "saved material is invalid for bearer authentication",
			}
		default:
			return UpstreamCatalogSource{}, &CatalogInputError{
				Field:   "authentication." + string(native),
				Reason:  "invalid_authentication",
				Message: "saved authentication is invalid for this native interface",
			}
		}
	}
	auth := UpstreamAuth{
		Mode:       effectiveAuth.Mode,
		HeaderName: effectiveAuth.HeaderName,
		Prefix:     effectiveAuth.Prefix,
	}
	declaration := credential.ModelAccess[native]
	baseField := connectionField + ".base_url"
	if upstream.Connections[native].BaseURL == "" {
		baseField = "default_base_url"
	}
	if err := validateCatalogAddress(connection.BaseURL, declaration.CatalogPath, baseField, "model_access."+string(native)+".catalog_path"); err != nil {
		return UpstreamCatalogSource{}, err
	}
	var proxy *ExecutionOutboundProxy
	if proxyID, ok, err := upstream.OutboundProxyID(); err != nil {
		return UpstreamCatalogSource{}, ErrUnverifiedDatabase
	} else if ok {
		loaded, err := readExecutionOutboundProxy(ctx, tx, proxyID)
		if errors.Is(err, ErrOutboundProxyNotFound) {
			return UpstreamCatalogSource{}, ErrUnverifiedDatabase
		}
		if err != nil {
			return UpstreamCatalogSource{}, err
		}
		proxy = &loaded
	}
	return UpstreamCatalogSource{ID: id, Native: native, BaseURL: connection.BaseURL, Material: material,
		Authentication: auth, Declaration: declaration, Proxy: proxy}, nil
}

func (s *Store) ResolvePreviewProxy(ctx context.Context, proxyID *string) (*ExecutionOutboundProxy, error) {
	if proxyID == nil {
		return nil, nil
	}
	var proxy *ExecutionOutboundProxy
	err := s.readConfig(ctx, func(tx transaction) error {
		var err error
		proxy, err = readPreviewProxy(ctx, tx, proxyID)
		return err
	})
	return proxy, err
}

func readPreviewProxy(ctx context.Context, tx transaction, proxyID *string) (*ExecutionOutboundProxy, error) {
	if proxyID == nil {
		return nil, nil
	}
	id, _, err := ParseOptionalProxyID(proxyID)
	if err != nil {
		return nil, &CatalogInputError{Field: "proxy_id", Reason: "invalid_proxy_id", Message: "invalid outbound proxy ID"}
	}
	resolved, err := readExecutionOutboundProxy(ctx, tx, id)
	if errors.Is(err, ErrOutboundProxyNotFound) {
		return nil, &CatalogInputError{Field: "proxy_id", Reason: "proxy_not_found", Message: "outbound proxy does not exist"}
	}
	if err != nil {
		return nil, err
	}
	return &resolved, nil
}

func (s *Store) UpstreamCatalogSource(ctx context.Context, id int64, native NativeInterface) (UpstreamCatalogSource, error) {
	if err := validateCatalogNative(native); err != nil {
		return UpstreamCatalogSource{}, err
	}
	var source UpstreamCatalogSource
	err := s.transact(ctx, sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, "", func(tx transaction) error {
		if err := requireInitialized(ctx, tx); err != nil {
			return err
		}
		var err error
		source, err = readUpstreamCatalogSource(ctx, tx, id, native)
		return err
	})
	return source, err
}

type UpstreamCatalogModels struct {
	State      string   `json:"state"`
	Models     []string `json:"models"`
	Total      *int     `json:"total,omitempty"`
	SnapshotID string   `json:"snapshot_id,omitempty"`
}

func readCatalogSnapshots(ctx context.Context, tx transaction, id int64) (map[string][]string, error) {
	row, err := tx.UpstreamCredential.Query().Where(upstreamcredential.IDEQ(id)).Select(upstreamcredential.FieldModelSnapshot).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrUpstreamCredentialNotFound
	}
	if err != nil {
		return nil, dbError("read upstream model catalog", err)
	}
	return row.ModelSnapshot, nil
}

func catalogSnapshotID(models []string) string {
	if models == nil {
		return ""
	}
	// Sorted IDs have no NUL bytes, so the separator preserves ID boundaries.
	hash := sha256.New()
	for _, model := range models {
		hash.Write([]byte(model))
		hash.Write([]byte{0})
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func (s *Store) ReadUpstreamCatalogModels(ctx context.Context, id int64, native NativeInterface) (UpstreamCatalogModels, error) {
	result := UpstreamCatalogModels{State: "absent", Models: []string{}}
	if err := validateCatalogNative(native); err != nil {
		return result, err
	}
	err := s.readConfig(ctx, func(tx transaction) error {
		snapshots, err := readCatalogSnapshots(ctx, tx, id)
		if err != nil {
			return err
		}
		models, exists := snapshots[string(native)]
		if !exists {
			return nil
		}
		if models == nil {
			return ErrUnverifiedDatabase
		}
		models, err = normalizeModels(models)
		if err != nil {
			return ErrUnverifiedDatabase
		}
		result.State, result.Models = "available", models
		total := len(models)
		result.Total = &total
		result.SnapshotID = catalogSnapshotID(models)
		return nil
	})
	return result, err
}

type CatalogFilterPreview struct {
	State           string    `json:"state"`
	MatchedTotal    *int      `json:"matched_total,omitempty"`
	EffectiveTotal  *int      `json:"effective_total,omitempty"`
	MatchedModels   *[]string `json:"matched_models,omitempty"`
	EffectiveModels *[]string `json:"effective_models,omitempty"`
}

// PreviewCatalogFilter computes both results from one complete snapshot. A nil
// snapshot means there is no complete source, while an empty slice is complete.
func PreviewCatalogFilter(native NativeInterface, access ModelAccess, snapshot []string, includeModels bool) (CatalogFilterPreview, error) {
	preview := CatalogFilterPreview{State: "absent"}
	access, err := normalizeModelDeclaration(native, access)
	if err != nil || snapshot == nil {
		return preview, err
	}
	snapshot, err = normalizeModels(snapshot)
	if err != nil {
		return preview, err
	}
	matched, err := access.catalogModels(snapshot)
	if err != nil {
		return preview, err
	}
	effective := access.effectiveModels(matched)
	matchedTotal, effectiveTotal := len(matched), len(effective)
	preview.State, preview.MatchedTotal, preview.EffectiveTotal = "available", &matchedTotal, &effectiveTotal
	if includeModels {
		preview.MatchedModels, preview.EffectiveModels = &matched, &effective
	}
	return preview, nil
}

func (s *Store) SaveUpstreamCatalog(ctx context.Context, source UpstreamCatalogSource, models []string) error {
	if _, err := source.ListingRequest(); err != nil {
		return err
	}
	models, err := normalizeModels(models)
	if err != nil {
		return err
	}
	return s.maintainConfig(ctx, "commit upstream directory snapshot", []string{upstream.Table, outboundproxy.Table, upstreamconnection.Table, upstreamcredential.Table, upstreamcredentialauth.Table}, func(tx transaction) error {
		current, err := readUpstreamCatalogSource(ctx, tx, source.ID, source.Native)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, source) || !current.Declaration.AdoptsCatalog() {
			return ErrCatalogChanged
		}
		row, err := tx.UpstreamCredential.Get(ctx, source.ID)
		if err != nil {
			return dbError("read upstream directory snapshots", err)
		}
		if row.ModelSnapshot == nil {
			row.ModelSnapshot = make(map[string][]string)
		}
		if models == nil {
			models = []string{}
		}
		row.ModelSnapshot[string(source.Native)] = models
		if err := tx.UpstreamCredential.UpdateOneID(row.ID).SetModelSnapshot(row.ModelSnapshot).Exec(ctx); err != nil {
			return dbError("save upstream directory snapshot", err)
		}
		return nil
	})
}

// CatalogCandidate is a directory wire ID with exact current range matches.
// Matching is discovery evidence, not a promise that an upstream call succeeds.
type CatalogCandidate struct {
	WireID  string         `json:"wire_id"`
	Matches []CatalogMatch `json:"matches"`
}
type CatalogMatch struct {
	CredentialID int64           `json:"credential_id,string"`
	UpstreamID   int64           `json:"upstream_id,string"`
	Native       NativeInterface `json:"native_interface"`
}

func (s *Store) CatalogCandidates(ctx context.Context, members []string) ([]CatalogCandidate, error) {
	result := make([]CatalogCandidate, 0, len(members))
	for _, member := range members {
		result = append(result, CatalogCandidate{WireID: member, Matches: []CatalogMatch{}})
	}
	if len(members) == 0 {
		return result, nil
	}
	err := s.readConfig(ctx, func(tx transaction) error {
		rows, err := tx.UpstreamCredential.Query().Order(upstreamcredential.ByID()).
			Select(upstreamcredential.FieldID, upstreamcredential.FieldUpstreamID, upstreamcredential.FieldModelAccess, upstreamcredential.FieldModelSnapshot).All(ctx)
		if err != nil {
			return dbError("read credential catalog ranges", err)
		}
		for _, row := range rows {
			encoded, err := json.Marshal(row.ModelAccess)
			if err != nil {
				return err
			}
			access, err := decodeModelAccess(encoded)
			if err != nil {
				return err
			}
			for _, native := range nativeInterfaces {
				declaration, found := access[native]
				if !found {
					continue
				}
				snapshot, err := normalizeModels(row.ModelSnapshot[string(native)])
				if err != nil {
					return ErrUnverifiedDatabase
				}
				effective, err := declaration.Effective(snapshot)
				if err != nil {
					return ErrUnverifiedDatabase
				}
				match := CatalogMatch{CredentialID: row.ID, UpstreamID: row.UpstreamID, Native: native}
				for i := range result {
					if _, found := slices.BinarySearch(effective.Models, result[i].WireID); found {
						result[i].Matches = append(result[i].Matches, match)
					}
				}
			}
		}
		return nil
	})
	return result, err
}
