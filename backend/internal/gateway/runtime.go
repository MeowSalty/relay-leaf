package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"relay-leaf/backend/internal/recovery"
)

var (
	ErrAuthentication = errors.New("gateway authentication failed")
	ErrConfiguration  = errors.New("active request configuration unavailable")
	ErrRestricted     = errors.New("upstream call is no longer eligible")
)

type Runtime struct {
	memory                        *recovery.Store
	catalogGate                   [64]sync.Mutex
	catalogStatuses               map[catalogSource]catalogRefresh
	catalogPending                map[catalogSource]struct{}
	catalogWake                   chan struct{}
	store                         *database.Store
	transport                     *http.Transport
	update                        sync.Mutex
	mu                            sync.Mutex
	keys                          map[[sha256.Size]byte]database.ExecutionKey
	permissions                   map[database.Restriction]permission
	profiles                      map[int64]*plan
	failed                        map[int64]bool
	failedDependencies            map[string]bool
	dependencyVersions            map[string]string
	hasUnverifiedProfileSelection bool
	failedKeyBindings             map[int64]bool
	temporary                     map[database.Restriction]bool
	invocations                   map[*invocation]struct{}
	affinity                      map[[sha256.Size]byte]affinityRecord
	affinityLocks                 [256]sync.Mutex
	observations                  chan observation.Request
	observationGaps               observationGaps
	revisionKey                   [32]byte
	limits                        map[database.Restriction]int
	occupied                      map[database.Restriction]int
	currentTargets                map[int64]target
	cooldowns                     map[cooldownKey]cooldownState
	referenceLocks                [256]sync.Mutex
	invalidReferences             map[invalidReferenceKey]time.Time
	verifiedReferences            map[referenceKey][]database.ResponseBinding
}

type permission struct {
	enabled    bool
	generation int64
}

type plan struct {
	dependencies map[string]string
	entryMemory  policyAttachment
	id           int64
	routing      database.Routing
	entryPolicy  *policy.Program
	revision     string
	passthrough  bool
	targets      []target
	models       map[string][]func(string) bool
}

type target struct {
	policyMemory []policyAttachment
	upstream     database.Upstream
	credential   database.ExecutionCredential
	policies     []*policy.Program
}

type invocation struct {
	targets [3]database.Restriction
	cancel  context.CancelFunc
}

type Publication struct {
	RequestProfileID int64  `json:"request_profile_id,string"`
	Application      string `json:"application"`
	Active           bool   `json:"active"`
	Message          string `json:"message,omitempty"`
}

type ApplyState string

const (
	Applied       ApplyState = "applied"
	Pending       ApplyState = "pending"
	Failed        ApplyState = "failed"
	NotApplicable ApplyState = "not_applicable"
)

func NewRuntime(store *database.Store) *Runtime {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	runtime := &Runtime{store: store, transport: transport, temporary: make(map[database.Restriction]bool), invocations: make(map[*invocation]struct{}),
		catalogStatuses: make(map[catalogSource]catalogRefresh), catalogPending: make(map[catalogSource]struct{}),
		catalogWake: make(chan struct{}, 1),
		affinity:    make(map[[sha256.Size]byte]affinityRecord), observations: make(chan observation.Request, 256),
		occupied: make(map[database.Restriction]int), cooldowns: make(map[cooldownKey]cooldownState), memory: recovery.New(),
		invalidReferences: make(map[invalidReferenceKey]time.Time), verifiedReferences: make(map[referenceKey][]database.ResponseBinding)}
	rand.Read(runtime.revisionKey[:])
	return runtime
}

func (r *Runtime) Refresh(ctx context.Context) error {
	r.update.Lock()
	defer r.update.Unlock()
	return r.refresh(ctx)
}

func (r *Runtime) Watch(ctx context.Context) {
	go r.Observe(ctx)
	go r.syncCatalogs(ctx)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_ = r.Refresh(ctx)
			cancel()
		}
	}
}

// PublicationTarget identifies the execution input written by an edit.
type PublicationTarget struct {
	Kind string
	ID   int64
}

func (r *Runtime) Change(ctx context.Context, save func() error, affected func() []PublicationTarget) (ApplyState, error) {
	r.update.Lock()
	defer r.update.Unlock()
	if err := save(); err != nil {
		return "", err
	}
	return r.apply(ctx, affected()), nil
}

func (r *Runtime) apply(ctx context.Context, affected []PublicationTarget) ApplyState {
	applyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	oldVersions := r.dependencyVersions
	if err := r.refresh(applyCtx); err != nil {
		return Pending
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	state := Applied
	onlyAccess := true
	accessUsed := false
	failedDependency := func(dependency string) bool {
		blocked, failed := r.failedDependencies[dependency]
		return blocked || (failed && (oldVersions == nil || oldVersions[dependency] != r.dependencyVersions[dependency]))
	}
	for _, change := range affected {
		onlyAccess = onlyAccess && change.Kind == "upstream_access"
		switch change.Kind {
		case "profile":
			if r.failed[change.ID] {
				return Failed
			}
		case "key":
			if r.failedKeyBindings[change.ID] {
				return Failed
			}
		default:
			kind := change.Kind
			if kind == "upstream_access" {
				kind = "credential"
			}
			dependency := dependencyName(kind, change.ID)
			if failedDependency(dependency) || (kind == "upstream" && failedDependency(dependencyName("upstream_default", change.ID))) {
				return Failed
			}
			if change.Kind == "upstream_access" {
				if r.hasUnverifiedProfileSelection {
					state = Pending
					continue
				}
				for _, profile := range r.profiles {
					if _, ok := profile.dependencies[dependency]; ok {
						accessUsed = true
						break
					}
				}
			}
		}
	}
	if onlyAccess && !accessUsed && state == Applied {
		return NotApplicable
	}
	return state
}

func (r *Runtime) refresh(ctx context.Context) error {
	config, err := r.store.ReadExecutionConfig(database.WithoutAdminAuthorization(ctx))
	if err != nil {
		return err
	}
	profiles := make(map[int64]*plan, len(config.Profiles))
	dependencyVersions := make(map[string]string)
	keys := make(map[[sha256.Size]byte]database.ExecutionKey, len(config.Keys))
	permissions := make(map[database.Restriction]permission)
	for target, current := range config.Restrictions {
		permissions[target] = permission{current.Enabled, current.Generation}
	}
	upstreams := make(map[int64]database.Upstream, len(config.Upstreams))
	effectiveUpstreams := make(map[int64]database.Upstream, len(config.Upstreams))
	limits := make(map[database.Restriction]int)
	currentTargets := make(map[int64]target, len(config.Credentials))
	for _, upstream := range config.Upstreams {
		upstreams[upstream.ID] = upstream
		effectiveUpstreams[upstream.ID] = upstream.ExecutionView()
		dependencyVersions[dependencyName("upstream_default", upstream.ID)] = r.version(upstream.DefaultBaseURL)
		upstream.DefaultBaseURL = nil
		dependencyVersions[dependencyName("upstream", upstream.ID)] = r.version(upstream)
		limits[database.Restriction{Kind: database.RestrictUpstream, ID: upstream.ID}] = upstream.RuntimeSettings.ConcurrencyLimit
	}
	for _, credential := range config.Credentials {
		dependencyVersions[dependencyName("credential", credential.ID)] = r.version(credential.UpstreamCredential, credential.Material)
		limits[database.Restriction{Kind: database.RestrictCredential, ID: credential.ID}] = credential.ConcurrencyLimit
		if upstream, ok := effectiveUpstreams[credential.UpstreamID]; ok {
			currentTargets[credential.ID] = target{upstream: upstream, credential: credential}
		}
	}
	for _, key := range config.Keys {
		keys[key.Digest] = key
		permissions[database.Restriction{Kind: database.RestrictKey, ID: key.ID}] = permission{key.Enabled, key.Generation}
	}
	failed := make(map[int64]bool, len(config.ProfileErrors))
	programs := make(map[string]*policy.Program, len(config.Policies))
	policyDigests := make(map[string]string, len(config.Policies))
	for _, source := range config.Policies {
		dependencyVersions[dependencyName("policy", source.ID)] = r.version(source.Source)
		program, err := policy.Compile(fmt.Sprintf("policy-%d.star", source.ID), source.Source)
		if err != nil {
			continue
		}
		programs[strconv.FormatInt(source.ID, 10)] = program
		digest := sha256.Sum256([]byte(source.Source))
		policyDigests[strconv.FormatInt(source.ID, 10)] = hex.EncodeToString(digest[:])
	}
	models := make(map[string][]func(string) bool, len(config.Models))
	publicModels := dependencyName("models", 0)
	dependencyVersions[publicModels] = r.version(config.Models)
	for _, model := range config.Models {
		matches := make([]func(string) bool, 0, len(model.Rules)+len(model.CatalogMembers))
		for _, rule := range model.Rules {
			if !rule.Enabled {
				continue
			}
			match, err := rule.ModelMatch.Compile()
			if err != nil {
				return err
			}
			matches = append(matches, match)
		}
		for _, wireModel := range model.CatalogMembers {
			matches = append(matches, func(candidate string) bool { return candidate == wireModel })
		}
		models[model.RequestName] = matches
	}
	for id := range config.ProfileErrors {
		failed[id] = true
	}
	unverifiedProfileSelections := len(config.ProfileErrors)
	for _, profile := range config.Profiles {
		matcher, err := profile.TargetSelection.Matcher()
		if err != nil {
			failed[profile.ID] = true
			if config.ProfileErrors[profile.ID] == nil {
				unverifiedProfileSelections++
			}
			continue
		}
		if config.ProfileErrors[profile.ID] != nil {
			unverifiedProfileSelections--
		}
		candidate := &plan{id: profile.ID, routing: profile.Routing, passthrough: profile.AllowNativePassthrough, models: models,
			dependencies: make(map[string]string)}
		profiles[profile.ID] = candidate
		for _, target := range config.ProfileTargets[profile.ID] {
			dep := dependencyName(string(target.Kind), target.ID)
			candidate.dependencies[dep] = dependencyVersions[dep]
		}
		if profile.PolicyID != nil {
			candidate.entryPolicy = programs[*profile.PolicyID]
			dep := "policy:" + *profile.PolicyID
			candidate.dependencies[dep] = dependencyVersions[dep]
			candidate.entryMemory = attachment("profile", profile.ID, *profile.PolicyID, policyDigests[*profile.PolicyID], profile.Routing.RecoveryMemory)
			if candidate.entryPolicy == nil {
				failed[profile.ID] = true
			}
		}
		for _, credential := range config.Credentials {
			upstream, exists := upstreams[credential.UpstreamID]
			if exists && matcher.Matches(upstream, credential.UpstreamCredential) {
				for _, name := range []string{dependencyName("upstream", upstream.ID), dependencyName("credential", credential.ID)} {
					candidate.dependencies[name] = dependencyVersions[name]
				}
				// The default is a shared dependency of the interfaces that can use it.
				for native := range credential.Authentication {
					if conn, configured := upstream.Connections[native]; configured && conn.BaseURL == "" {
						name := dependencyName("upstream_default", upstream.ID)
						candidate.dependencies[name] = dependencyVersions[name]
						break
					}
				}
				selected := currentTargets[credential.ID]
				for _, item := range []struct {
					id    *string
					kind  string
					owner int64
				}{{upstream.PolicyID, "upstream", upstream.ID}, {credential.PolicyID, "credential", credential.ID}} {
					id := item.id
					if id == nil {
						continue
					}
					program := programs[*id]
					dep := "policy:" + *id
					candidate.dependencies[dep] = dependencyVersions[dep]
					if program == nil {
						failed[profile.ID] = true
						break
					}
					selected.policies = append(selected.policies, program)
					enabled := upstream.RuntimeSettings.RecoveryMemory
					if item.kind == "credential" {
						enabled = credential.RecoveryMemory
					}
					selected.policyMemory = append(selected.policyMemory, attachment(item.kind, item.owner, *id, policyDigests[*id], enabled))
				}
				candidate.targets = append(candidate.targets, selected)
			}
		}
		if len(candidate.targets) > 0 || len(config.ProfileTargets[profile.ID]) > 0 {
			candidate.dependencies[publicModels] = dependencyVersions[publicModels]
		}
		if !failed[profile.ID] {
			candidate.revision = r.version(profile, candidate.dependencies)
			profiles[profile.ID] = candidate
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failedDependencies = holdFailedBatches(r.profiles, profiles, failed, dependencyVersions)
	r.dependencyVersions = dependencyVersions
	for id := range failed {
		if candidate := profiles[id]; candidate != nil {
			for dependency := range candidate.dependencies {
				if _, blocked := r.failedDependencies[dependency]; !blocked {
					r.failedDependencies[dependency] = false
				}
			}
		}
		if old := r.profiles[id]; old != nil {
			profiles[id] = old
		} else {
			delete(profiles, id)
		}
	}
	newStages := r.memory.Activate(collectMemoryAttachments(profiles))
	for id, profile := range profiles {
		if failed[id] {
			continue
		}
		profile.entryMemory.stage = newStages[profile.entryMemory.owner]
		for _, target := range profile.targets {
			for i := range target.policyMemory {
				target.policyMemory[i].stage = newStages[target.policyMemory[i].owner]
			}
		}
	}
	failedKeyBindings := make(map[int64]bool)
	for digest, key := range keys {
		if profiles[key.RequestProfileID] != nil {
			continue
		}
		failedKeyBindings[key.ID] = true
		// Keep the previous active relationship when its replacement cannot be
		// prepared, while retaining the newly verified permission generation.
		if old, exists := r.keys[digest]; exists && old.ID == key.ID && profiles[old.RequestProfileID] != nil {
			key.RequestProfileID = old.RequestProfileID
			keys[digest] = key
		}
	}
	r.keys, r.failedKeyBindings = keys, failedKeyBindings
	now := time.Now()
	for key, expires := range r.invalidReferences {
		if !expires.After(now) {
			delete(r.invalidReferences, key)
		}
	}
	for key, references := range r.verifiedReferences {
		if references = slices.DeleteFunc(references, func(ref database.ResponseBinding) bool { return !ref.ExpiresAt.After(now) }); len(references) > 0 {
			r.verifiedReferences[key] = references
		} else {
			delete(r.verifiedReferences, key)
		}
	}
	r.limits = limits
	r.queueNewCatalogSources(currentTargets)
	r.currentTargets = currentTargets
	for key, entry := range r.catalogStatuses {
		if identity, ok := r.currentCatalogIdentity(key); !ok || identity != entry.identity {
			delete(r.catalogStatuses, key)
		}
	}
	for key, cooldown := range r.cooldowns {
		current, ok := currentTargets[key.credential]
		if !ok || current.upstream.RuntimeSettings.CooldownMilliseconds == 0 || transportIdentity(current, key.native, key.endpoint) != cooldown.transport {
			delete(r.cooldowns, key)
		}
	}
	r.permissions = permissions
	r.profiles = profiles
	r.failed = failed
	r.hasUnverifiedProfileSelection = unverifiedProfileSelections > 0
	clear(r.temporary)
	return nil
}

func (r *Runtime) version(values ...any) string {
	fingerprint, err := json.Marshal(values)
	if err != nil {
		panic(err)
	}
	digest := hmac.New(sha256.New, r.revisionKey[:])
	digest.Write(fingerprint)
	return hex.EncodeToString(digest.Sum(nil))
}

func dependencyName(kind string, id int64) string { return kind + ":" + strconv.FormatInt(id, 10) }

func holdFailedBatches(current, candidates map[int64]*plan, failed map[int64]bool, versions map[string]string) map[string]bool {
	blocked := make(map[string]bool)
	differing := make(map[string]bool)
	for _, old := range current {
		for dep, version := range old.dependencies {
			if version != versions[dep] {
				differing[dep] = true
			}
		}
	}
	for {
		for id := range failed {
			if old := current[id]; old != nil {
				for dep, version := range old.dependencies {
					if version != versions[dep] {
						blocked[dep] = true
					}
				}
			}
			if next := candidates[id]; next != nil {
				for dep := range next.dependencies {
					if differing[dep] {
						blocked[dep] = true
					}
				}
			}
		}
		changed := false
		for id, candidate := range candidates {
			if failed[id] {
				continue
			}
			if usesBlockedDependency(candidate, blocked) || usesBlockedDependency(current[id], blocked) {
				failed[id], changed = true, true
			}
		}
		if !changed {
			return blocked
		}
	}
}

func usesBlockedDependency(candidate *plan, blocked map[string]bool) bool {
	if candidate == nil {
		return false
	}
	for dep := range candidate.dependencies {
		if blocked[dep] {
			return true
		}
	}
	return false
}

func (r *Runtime) Publication() []Publication {
	r.mu.Lock()
	defer r.mu.Unlock()
	items := make([]Publication, 0, len(r.profiles)+len(r.failed))
	for id := range r.profiles {
		if !r.failed[id] {
			items = append(items, Publication{id, "applied", true, ""})
		}
	}
	for id := range r.failed {
		items = append(items, Publication{id, "failed", r.profiles[id] != nil, "editing configuration cannot be verified"})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].RequestProfileID < items[j].RequestProfileID })
	return items
}

func (r *Runtime) pin(material string) (database.ExecutionKey, *plan, error) {
	digest := sha256.Sum256([]byte(material))
	r.mu.Lock()
	defer r.mu.Unlock()
	key, ok := r.keys[digest]
	if !ok || !r.eligible(database.Restriction{Kind: database.RestrictKey, ID: key.ID}, key.Generation) {
		return database.ExecutionKey{}, nil, ErrAuthentication
	}
	profile := r.profiles[key.RequestProfileID]
	if profile == nil {
		return key, nil, ErrConfiguration
	}
	return key, profile, nil
}

func (r *Runtime) eligible(target database.Restriction, generation int64) bool {
	current := r.permissions[target]
	return current.enabled && current.generation == generation && !r.temporary[target]
}

func (r *Runtime) available(selected target, op operation, model string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	upstream := database.Restriction{Kind: database.RestrictUpstream, ID: selected.upstream.ID}
	credential := database.Restriction{Kind: database.RestrictCredential, ID: selected.credential.ID}
	return r.eligible(upstream, selected.upstream.Generation) && r.eligible(credential, selected.credential.Generation) &&
		r.hasCapacity(upstream) && r.hasCapacity(credential) && !r.cooling(securityKey(selected, op, model))
}

func (r *Runtime) permitted(key database.ExecutionKey, selected target) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.eligible(database.Restriction{Kind: database.RestrictKey, ID: key.ID}, key.Generation) &&
		r.eligible(database.Restriction{Kind: database.RestrictUpstream, ID: selected.upstream.ID}, selected.upstream.Generation) &&
		r.eligible(database.Restriction{Kind: database.RestrictCredential, ID: selected.credential.ID}, selected.credential.Generation)
}

func (r *Runtime) begin(ctx context.Context, key database.ExecutionKey, selected target, op operation, model string) (context.Context, func(), error) {
	ids := [3]database.Restriction{
		{Kind: database.RestrictKey, ID: key.ID},
		{Kind: database.RestrictUpstream, ID: selected.upstream.ID},
		{Kind: database.RestrictCredential, ID: selected.credential.ID},
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if !r.eligible(ids[0], key.Generation) || !r.eligible(ids[1], selected.upstream.Generation) || !r.eligible(ids[2], selected.credential.Generation) ||
		!r.hasCapacity(ids[1]) || !r.hasCapacity(ids[2]) || r.cooling(securityKey(selected, op, model)) {
		return nil, nil, ErrRestricted
	}
	ctx, cancel := context.WithCancel(ctx)
	entry := &invocation{targets: ids, cancel: cancel}
	r.invocations[entry] = struct{}{}
	r.occupied[ids[1]]++
	r.occupied[ids[2]]++
	return ctx, func() {
		cancel()
		r.mu.Lock()
		delete(r.invocations, entry)
		for _, id := range ids[1:] {
			r.occupied[id]--
			if r.occupied[id] == 0 {
				delete(r.occupied, id)
			}
		}
		r.mu.Unlock()
	}, nil
}

type RestrictionResult struct {
	Enabled            bool  `json:"enabled"`
	Installed          bool  `json:"installed"`
	AbortIssued        *bool `json:"abort_issued,omitempty"`
	LocalStopConfirmed *bool `json:"local_stop_confirmed,omitempty"`
}

func (r *Runtime) SetRestriction(ctx context.Context, target database.Restriction, enabled, abort bool) (ApplyState, RestrictionResult, error) {
	if enabled && abort {
		return "", RestrictionResult{}, database.ErrInvalidRestriction
	}
	r.update.Lock()
	defer r.update.Unlock()
	persistedTarget := target
	target.Baseline = ""
	guard, rollback := r.protectRestriction(target)
	err := r.store.SetRestriction(ctx, persistedTarget, enabled, func() {
		if !enabled {
			guard()
		}
	})
	if err != nil {
		rollback(err)
		return "", RestrictionResult{}, err
	}
	if !enabled {
		r.mu.Lock()
		r.permissions[target] = permission{}
		r.mu.Unlock()
	}
	result := RestrictionResult{Enabled: enabled, Installed: !enabled}
	if abort {
		issued, stopped := false, true
		r.mu.Lock()
		for active := range r.invocations {
			for _, id := range active.targets {
				if id == target {
					active.cancel()
					issued, stopped = true, false
				}
			}
		}
		r.mu.Unlock()
		result.AbortIssued, result.LocalStopConfirmed = &issued, &stopped
	}
	// The restriction is installed independently of execution preparation.
	state := r.apply(ctx, nil)
	result.Installed = result.Installed || state == Applied
	return state, result, nil
}

func (r *Runtime) DeleteTarget(ctx context.Context, target database.Restriction) (ApplyState, error) {
	r.update.Lock()
	defer r.update.Unlock()
	guard, rollback := r.protectRestriction(target)
	var err error
	switch target.Kind {
	case database.RestrictCredential:
		err = r.store.DeleteCredentialRestricted(ctx, target.ID, guard)
	case database.RestrictUpstream:
		err = r.store.DeleteUpstreamRestricted(ctx, target.ID, guard)
	case database.RestrictKey:
		err = r.store.DeleteKeyRestricted(ctx, target.ID, guard)
	default:
		return "", database.ErrInvalidRestriction
	}
	if err != nil {
		rollback(err)
		return "", err
	}
	r.mu.Lock()
	delete(r.permissions, target)
	r.mu.Unlock()
	if target.Kind == database.RestrictKey {
		return r.apply(ctx, nil), nil
	}
	return r.apply(ctx, []PublicationTarget{{Kind: string(target.Kind), ID: target.ID}}), nil
}

// protectRestriction is used while update is held. Only the operation that
// introduced a guard may remove it after a definitive failure.
func (r *Runtime) protectRestriction(target database.Restriction) (func(), func(error)) {
	installed := false
	return func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if !r.temporary[target] {
				r.temporary[target] = true
				installed = true
			}
		}, func(err error) {
			if !installed || errors.Is(err, database.ErrCommitOutcomeUnknown) {
				return
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			delete(r.temporary, target)
		}
}
