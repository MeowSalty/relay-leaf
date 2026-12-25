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
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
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
	startedAt                     time.Time
	health                        *healthTracker
	dynamicHealth                 *dynamicHealthTracker
	inFlight                      *inFlightTracker
	loggers                       atomic.Pointer[runtimeLoggers]
	refreshGen                    atomic.Uint64
	throttler                     *logging.Throttler
	memory                        *recovery.Store
	catalogGate                   [64]sync.Mutex
	catalogStatuses               map[catalogSource]catalogRefresh
	catalogPending                map[catalogSource]struct{}
	catalogWake                   chan struct{}
	settings                      atomic.Pointer[database.SystemSettings]
	observeWake                   chan struct{}
	catalogSettingsWake           chan struct{}
	maintenanceWake               chan struct{}
	envObsMu                      sync.Mutex
	envObsRetention               *database.EnvObservationRetention
	envObsApplied                 bool
	maintMu                       sync.Mutex
	maintStats                    MaintenanceStats
	store                         *database.Store
	transport                     *http.Transport
	proxyTransports               map[[sha256.Size]byte]*managedTransport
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
	maxCapacityWaitQueue          int
	capacityWaiters               []*capacityWaiter
	capacityQueuedByProf          map[int64]int
	currentTargets                map[int64]target
	cooldowns                     map[cooldownKey]cooldownState
	failureStreaks                map[cooldownKey]failureStreak
	referenceLocks                [256]sync.Mutex
	invalidReferences             map[invalidReferenceKey]time.Time
	verifiedReferences            map[referenceKey][]database.ResponseBinding
}

type permission struct {
	enabled    bool
	generation int64
}

type compiledPublicModel struct {
	requestName string
	displayName string
	matches     []func(string) bool
}

type plan struct {
	dependencies  map[string]string
	entryMemory   []policyAttachment
	id            int64
	routing       database.Routing
	entryPolicies []*policy.Program
	revision        string
	passthroughMode database.NativePassthroughMode
	targets         []target
	models        map[string][]func(string) bool
	publicModels  []compiledPublicModel
}

type target struct {
	policyMemory []policyAttachment
	upstream     database.Upstream
	credential   database.ExecutionCredential
	policies     []*policy.Program
	proxy        *database.ExecutionOutboundProxy
	managed      *managedTransport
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
	transport := newDirectTransport()
	discard := logging.Discard()
	runtime := &Runtime{
		startedAt:          time.Now().UTC(),
		health:             newHealthTracker(),
		dynamicHealth:      newDynamicHealthTracker(),
		inFlight:           newInFlightTracker(),
		throttler:          logging.NewThrottler(30 * time.Second),
		store:              store,
		transport:          transport,
		proxyTransports:    make(map[[sha256.Size]byte]*managedTransport),
		temporary:          make(map[database.Restriction]bool),
		invocations:        make(map[*invocation]struct{}),
		catalogStatuses:     make(map[catalogSource]catalogRefresh),
		catalogPending:      make(map[catalogSource]struct{}),
		catalogWake:         make(chan struct{}, 1),
		observeWake:         make(chan struct{}, 1),
		catalogSettingsWake: make(chan struct{}, 1),
		maintenanceWake:     make(chan struct{}, 1),
		affinity:            make(map[[sha256.Size]byte]affinityRecord),
		observations:         make(chan observation.Request, 1024),
		occupied:             make(map[database.Restriction]int),
		maxCapacityWaitQueue: defaultGlobalCapacityWaitQueue,
		capacityQueuedByProf: make(map[int64]int),
		cooldowns:            make(map[cooldownKey]cooldownState),
		failureStreaks:      make(map[cooldownKey]failureStreak),
		memory:              recovery.New(),
		invalidReferences:   make(map[invalidReferenceKey]time.Time),
		verifiedReferences:  make(map[referenceKey][]database.ResponseBinding),
	}
	defaults := database.DefaultSystemSettings()
	runtime.settings.Store(&defaults)
	runtime.loggers.Store(newRuntimeLoggers(discard))
	rand.Read(runtime.revisionKey[:])
	return runtime
}

type runtimeLoggers struct {
	base        *slog.Logger
	gateway     *slog.Logger
	runtime     *slog.Logger
	observation *slog.Logger
	catalog     *slog.Logger
	responses   *slog.Logger
}

func newRuntimeLoggers(base *slog.Logger) *runtimeLoggers {
	ensured := logging.Ensure(base)
	return &runtimeLoggers{
		base:        ensured,
		gateway:     ensured.With("component", "gateway"),
		runtime:     ensured.With("component", "runtime"),
		observation: ensured.With("component", "observation"),
		catalog:     ensured.With("component", "catalog"),
		responses:   ensured.With("component", "responses"),
	}
}

func (r *Runtime) SetLogger(logger *slog.Logger) {
	built := newRuntimeLoggers(logger)
	r.mu.Lock()
	r.loggers.Store(built)
	r.mu.Unlock()
}

func (r *Runtime) scopedLoggers() *runtimeLoggers {
	if r != nil {
		if l := r.loggers.Load(); l != nil {
			return l
		}
	}
	return newRuntimeLoggers(nil)
}

func (r *Runtime) gatewayLogger() *slog.Logger     { return r.scopedLoggers().gateway }
func (r *Runtime) runtimeLogger() *slog.Logger     { return r.scopedLoggers().runtime }
func (r *Runtime) observationLogger() *slog.Logger { return r.scopedLoggers().observation }
func (r *Runtime) catalogLogger() *slog.Logger     { return r.scopedLoggers().catalog }

func (r *Runtime) responsesLogger(ctx context.Context) *slog.Logger {
	l := r.scopedLoggers().responses
	if id := logging.RequestIDFromContext(ctx); id != "" {
		return l.With("request_id", id)
	}
	return l
}

func (r *Runtime) requestLogger(ctx context.Context, record *observation.Request) *slog.Logger {
	if ctx != nil {
		if id := logging.RequestIDFromContext(ctx); id != "" {
			return r.gatewayLogger().With("request_id", id)
		}
	}
	if record != nil && record.ID != "" {
		return r.gatewayLogger().With("request_id", record.ID)
	}
	return r.gatewayLogger()
}

func (r *Runtime) Refresh(ctx context.Context) error {
	r.update.Lock()
	defer r.update.Unlock()
	return r.refresh(ctx, nil)
}

func (r *Runtime) Watch(ctx context.Context) {
	var children sync.WaitGroup
	children.Add(3)
	go func() {
		defer children.Done()
		r.Observe(ctx)
	}()
	go func() {
		defer children.Done()
		r.syncCatalogs(ctx)
	}()
	go func() {
		defer children.Done()
		r.maintainStorage(ctx)
	}()
	defer children.Wait()
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.watchRefreshOnce(ctx)
		}
	}
}

func (r *Runtime) watchRefreshOnce(ctx context.Context) {
	refreshCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := r.Refresh(refreshCtx)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		if emit, suppressed := r.throttler.Allow("watch_refresh", time.Now()); emit {
			r.runtimeLogger().Warn("runtime.refresh.failed",
				"refresh_gen", r.refreshGen.Load(),
				"suppressed_count", suppressed,
				"err", logging.SanitizeError(err),
			)
		}
		return
	}
	if hadFailure, suppressed := r.throttler.Reset("watch_refresh"); hadFailure {
		r.runtimeLogger().Info("runtime.refresh.recovered",
			"refresh_gen", r.refreshGen.Load(),
			"suppressed_count", suppressed,
		)
	}
}

// PublicationTarget identifies the execution input written by an edit.
type PublicationTarget struct {
	Kind            string
	ID              int64
	AdoptedCatalogs []database.NativeInterface // Complete previews committed with credential ID.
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
	if err := r.refresh(applyCtx, affected); err != nil {
		r.runtimeLogger().Warn("runtime.change.not_applied",
			"apply_state", string(Pending),
			"reason", "refresh_failed",
			"err", logging.SanitizeError(err),
		)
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
				r.runtimeLogger().Warn("runtime.change.not_applied",
					"apply_state", string(Failed),
					"reason", "profile_failed",
					"target_kind", change.Kind,
					"target_id", change.ID,
				)
				return Failed
			}
		case "key":
			if r.failedKeyBindings[change.ID] {
				r.runtimeLogger().Warn("runtime.change.not_applied",
					"apply_state", string(Failed),
					"reason", "key_binding_failed",
					"target_kind", change.Kind,
					"target_id", change.ID,
				)
				return Failed
			}
		default:
			kind := change.Kind
			if kind == "upstream_access" {
				kind = "credential"
			}
			dependency := dependencyName(kind, change.ID)
			upstreamFailed := false
			if kind == "upstream" {
				if failedDependency(dependencyName("upstream_default", change.ID)) {
					upstreamFailed = true
				} else {
					for _, native := range nativeInterfaces {
						if failedDependency(upstreamAuthDependency(change.ID, native)) {
							upstreamFailed = true
							break
						}
					}
				}
			}
			if failedDependency(dependency) || upstreamFailed {
				r.runtimeLogger().Warn("runtime.change.not_applied",
					"apply_state", string(Failed),
					"reason", "dependency_failed",
					"target_kind", change.Kind,
					"target_id", change.ID,
				)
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
	if state == Pending {
		r.runtimeLogger().Warn("runtime.change.not_applied",
			"apply_state", string(Pending),
			"reason", "unverified_profile_selection",
		)
	}
	return state
}

func (r *Runtime) refresh(ctx context.Context, affected []PublicationTarget) error {
	gen := r.refreshGen.Add(1)
	r.maybeApplyPendingEnvObservationRetention(ctx)
	config, err := r.store.ReadExecutionConfig(database.WithoutAdminAuthorization(ctx))
	if err != nil {
		return err
	}
	if sysSettings, err := r.store.ReadSystemSettings(database.WithoutAdminAuthorization(ctx)); err == nil {
		r.ApplySystemSettings(sysSettings)
	} else if !errors.Is(err, database.ErrDatabaseUninitialized) {
		return err
	}
	profiles := make(map[int64]*plan, len(config.Profiles))
	dependencyVersions := make(map[string]string)
	keys := make(map[[sha256.Size]byte]database.ExecutionKey, len(config.Keys))
	permissions := make(map[database.Restriction]permission)
	for target, current := range config.Restrictions {
		permissions[target] = permission{current.Enabled, current.Generation}
	}
	proxiesByID := make(map[int64]database.ExecutionOutboundProxy, len(config.Proxies))
	for _, proxy := range config.Proxies {
		proxiesByID[proxy.ID] = proxy
		dependencyVersions[dependencyName("proxy", proxy.ID)] = r.version(proxy.URL, proxy.Username, proxy.Password)
	}
	upstreams := make(map[int64]database.Upstream, len(config.Upstreams))
	effectiveUpstreams := make(map[int64]database.Upstream, len(config.Upstreams))
	limits := make(map[database.Restriction]int)
	currentTargets := make(map[int64]target, len(config.Credentials))
	enabledPolicyIDs := make(map[string]struct{})
	recordEnabledPolicies := func(bindings []database.PolicyBinding) {
		for _, binding := range bindings {
			if binding.Enabled {
				enabledPolicyIDs[binding.PolicyID] = struct{}{}
			}
		}
	}
	for _, upstream := range config.Upstreams {
		upstreams[upstream.ID] = upstream
		effectiveUpstreams[upstream.ID] = upstream.ExecutionView()
		recordEnabledPolicies(upstream.PolicyBindings)
		dependencyVersions[dependencyName("upstream_default", upstream.ID)] = r.version(upstream.DefaultBaseURL)
		for _, native := range nativeInterfaces {
			var defaultAuth *database.UpstreamAuth
			if conn, ok := upstream.Connections[native]; ok {
				defaultAuth = conn.DefaultAuthentication
			}
			dependencyVersions[upstreamAuthDependency(upstream.ID, native)] = r.version(defaultAuth)
		}
		upstreamForVersion := upstream
		upstreamForVersion.DefaultBaseURL = nil
		upstreamForVersion.PolicyBindings = enabledPolicyBindings(upstream.PolicyBindings)
		if upstream.Connections != nil {
			conns := make(map[database.NativeInterface]database.UpstreamConnection, len(upstream.Connections))
			for native, conn := range upstream.Connections {
				conn.DefaultAuthentication = nil
				conns[native] = conn
			}
			upstreamForVersion.Connections = conns
		}
		dependencyVersions[dependencyName("upstream", upstream.ID)] = r.version(upstreamForVersion)
		limits[database.Restriction{Kind: database.RestrictUpstream, ID: upstream.ID}] = upstream.RuntimeSettings.ConcurrencyLimit
	}
	for _, credential := range config.Credentials {
		recordEnabledPolicies(credential.PolicyBindings)
		credForVersion := credential.UpstreamCredential
		credForVersion.PolicyBindings = enabledPolicyBindings(credential.PolicyBindings)
		dependencyVersions[dependencyName("credential", credential.ID)] = r.version(credForVersion, credential.Material)
		limits[database.Restriction{Kind: database.RestrictCredential, ID: credential.ID}] = credential.ConcurrencyLimit
		if rawUpstream, ok := upstreams[credential.UpstreamID]; ok {
			upstream := effectiveUpstreams[credential.UpstreamID]
			effectiveCred := credential
			effectiveCred.Authentication = database.ResolveConcreteAuthentication(rawUpstream.UpstreamConfig, credential.Material, credential.Authentication)
			var boundProxy *database.ExecutionOutboundProxy
			if proxyID, hasProxy, err := upstream.OutboundProxyID(); err == nil && hasProxy {
				if p, exists := proxiesByID[proxyID]; exists {
					copied := p
					boundProxy = &copied
				}
			}
			currentTargets[credential.ID] = target{upstream: upstream, credential: effectiveCred, proxy: boundProxy}
		}
	}
	for _, profile := range config.Profiles {
		recordEnabledPolicies(profile.PolicyBindings)
	}
	for _, key := range config.Keys {
		keys[key.Digest] = key
		permissions[database.Restriction{Kind: database.RestrictKey, ID: key.ID}] = permission{key.Enabled, key.Generation}
	}
	failed := make(map[int64]bool, len(config.ProfileErrors))
	programs := make(map[string]*policy.Program, len(enabledPolicyIDs))
	policyDigests := make(map[string]string, len(enabledPolicyIDs))
	for _, source := range config.Policies {
		policyID := strconv.FormatInt(source.ID, 10)
		if _, used := enabledPolicyIDs[policyID]; !used {
			continue
		}
		dependencyVersions[dependencyName("policy", source.ID)] = r.version(source.Source)
		program, err := policy.Compile(fmt.Sprintf("policy-%d.star", source.ID), source.Source)
		if err != nil {
			var line, column int
			var phase string
			var policyErr *policy.Error
			if errors.As(err, &policyErr) {
				phase = policyErr.Phase
				line = policyErr.Line
				column = policyErr.Column
			}
			r.runtimeLogger().Warn("runtime.policy.compile_failed",
				"refresh_gen", gen,
				"policy_id", source.ID,
				"phase", phase,
				"line", line,
				"column", column,
			)
			continue
		}
		programs[policyID] = program
		digest := sha256.Sum256([]byte(source.Source))
		policyDigests[policyID] = hex.EncodeToString(digest[:])
	}
	models := make(map[string][]func(string) bool, len(config.Models))
	compiledModels := make([]compiledPublicModel, 0, len(config.Models))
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
		displayName := ""
		if model.DisplayName != nil {
			displayName = *model.DisplayName
		}
		compiledModels = append(compiledModels, compiledPublicModel{
			requestName: model.RequestName,
			displayName: displayName,
			matches:     matches,
		})
	}
	for id, profileErr := range config.ProfileErrors {
		failed[id] = true
		r.runtimeLogger().Warn("runtime.profile.prepare_failed",
			"refresh_gen", gen,
			"profile_id", id,
			"reason", "invalid_stored_profile",
			"err", logging.SanitizeError(profileErr),
		)
	}
	unverifiedProfileSelections := len(config.ProfileErrors)
	for _, profile := range config.Profiles {
		matcher, err := profile.TargetSelection.Matcher()
		if err != nil {
			failed[profile.ID] = true
			if config.ProfileErrors[profile.ID] == nil {
				unverifiedProfileSelections++
			}
			r.runtimeLogger().Warn("runtime.profile.prepare_failed",
				"refresh_gen", gen,
				"profile_id", profile.ID,
				"reason", "invalid_target_selection",
				"err", logging.SanitizeError(err),
			)
			continue
		}
		if config.ProfileErrors[profile.ID] != nil {
			unverifiedProfileSelections--
		}
		candidate := &plan{id: profile.ID, routing: profile.Routing, passthroughMode: profile.NativePassthroughMode.Effective(), models: models, publicModels: compiledModels,
			dependencies: make(map[string]string)}
		profiles[profile.ID] = candidate
		for _, target := range config.ProfileTargets[profile.ID] {
			dep := dependencyName(string(target.Kind), target.ID)
			candidate.dependencies[dep] = dependencyVersions[dep]
		}
		policyUnavailable := false
		entryPos := 0
		for _, binding := range profile.PolicyBindings {
			if !binding.Enabled {
				continue
			}
			entryPos++
			program := programs[binding.PolicyID]
			dep := "policy:" + binding.PolicyID
			candidate.dependencies[dep] = dependencyVersions[dep]
			if program == nil {
				failed[profile.ID] = true
				policyUnavailable = true
				continue
			}
			candidate.entryPolicies = append(candidate.entryPolicies, program)
			candidate.entryMemory = append(candidate.entryMemory, attachment("request_profile", profile.ID, binding.PolicyID, policyDigests[binding.PolicyID], binding.RecoveryMemory, entryPos))
		}
		for _, credential := range config.Credentials {
			upstream, exists := upstreams[credential.UpstreamID]
			if exists && matcher.Matches(upstream, credential.UpstreamCredential) {
				for _, name := range []string{dependencyName("upstream", upstream.ID), dependencyName("credential", credential.ID)} {
					candidate.dependencies[name] = dependencyVersions[name]
				}
				if proxyID, hasProxy, err := upstream.OutboundProxyID(); err == nil && hasProxy {
					dep := dependencyName("proxy", proxyID)
					candidate.dependencies[dep] = dependencyVersions[dep]
				}
				selected := currentTargets[credential.ID]
				// The default address is a shared dependency of the executable interfaces that can use it.
				for native := range selected.credential.Authentication {
					if conn, configured := upstream.Connections[native]; configured && conn.BaseURL == "" {
						name := dependencyName("upstream_default", upstream.ID)
						candidate.dependencies[name] = dependencyVersions[name]
						break
					}
				}
				// Each inherited interface tracks the owning upstream's default auth for that interface.
				for native, declared := range credential.Authentication {
					if declared.Mode == database.UpstreamAuthInherit {
						name := upstreamAuthDependency(upstream.ID, native)
						candidate.dependencies[name] = dependencyVersions[name]
					}
				}
				for _, owner := range []struct {
					bindings []database.PolicyBinding
					kind     string
					id       int64
				}{{upstream.PolicyBindings, "upstream", upstream.ID}, {credential.PolicyBindings, "credential", credential.ID}} {
					pos := 0
					for _, binding := range owner.bindings {
						if !binding.Enabled {
							continue
						}
						pos++
						program := programs[binding.PolicyID]
						dep := "policy:" + binding.PolicyID
						candidate.dependencies[dep] = dependencyVersions[dep]
						if program == nil {
							failed[profile.ID] = true
							policyUnavailable = true
							continue
						}
						selected.policies = append(selected.policies, program)
						selected.policyMemory = append(selected.policyMemory, attachment(owner.kind, owner.id, binding.PolicyID, policyDigests[binding.PolicyID], binding.RecoveryMemory, pos))
					}
				}
				candidate.targets = append(candidate.targets, selected)
			}
		}
		if policyUnavailable {
			r.runtimeLogger().Warn("runtime.profile.prepare_failed",
				"refresh_gen", gen,
				"profile_id", profile.ID,
				"reason", "policy_unavailable",
			)
		}
		if len(candidate.targets) > 0 || len(config.ProfileTargets[profile.ID]) > 0 {
			candidate.dependencies[publicModels] = dependencyVersions[publicModels]
		}
		if !failed[profile.ID] {
			profileForVersion := profile
			profileForVersion.PolicyBindings = enabledPolicyBindings(profile.PolicyBindings)
			candidate.revision = r.version(profileForVersion, candidate.dependencies)
			profiles[profile.ID] = candidate
		}
	}
	r.mu.Lock()
	blocked := holdFailedBatches(r.profiles, profiles, failed, dependencyVersions)
	var blockedDeps []string
	for dep, isBlocked := range blocked {
		if isBlocked {
			blockedDeps = append(blockedDeps, dep)
		}
	}
	sort.Strings(blockedDeps)
	r.failedDependencies = blocked
	oldDependencyVersions := r.dependencyVersions
	oldPermissions := r.permissions
	oldFailed := r.failed
	oldFailedKeyBindings := r.failedKeyBindings
	oldProfiles := r.profiles
	oldKeys := r.keys
	r.dependencyVersions = dependencyVersions
	for id := range failed {
		if candidate := profiles[id]; candidate != nil {
			for dependency := range candidate.dependencies {
				if _, isBlocked := r.failedDependencies[dependency]; !isBlocked {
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
	for id, candidate := range profiles {
		if failed[id] {
			continue
		}
		if old := oldProfiles[id]; old != nil && samePlan(old, candidate) {
			profiles[id] = old
		}
	}
	newStages := r.memory.Activate(collectMemoryAttachments(profiles))
	for id, profile := range profiles {
		if failed[id] || profile == oldProfiles[id] {
			continue
		}
		for i := range profile.entryMemory {
			profile.entryMemory[i].stage = newStages[profile.entryMemory[i].owner]
		}
		for _, target := range profile.targets {
			for i := range target.policyMemory {
				target.policyMemory[i].stage = newStages[target.policyMemory[i].owner]
			}
		}
	}
	type keyFallbackLog struct {
		keyID      int64
		requested  int64
		fallbackID int64
	}
	var keyFallbacks []keyFallbackLog
	failedKeyBindings := make(map[int64]bool)
	for digest, key := range keys {
		if profiles[key.RequestProfileID] != nil {
			continue
		}
		failedKeyBindings[key.ID] = true
		requested := key.RequestProfileID
		var fallbackID int64
		// Keep the previous active relationship when its replacement cannot be
		// prepared, while retaining the newly verified permission generation.
		if old, exists := r.keys[digest]; exists && old.ID == key.ID && profiles[old.RequestProfileID] != nil {
			fallbackID = old.RequestProfileID
			key.RequestProfileID = old.RequestProfileID
			keys[digest] = key
		}
		keyFallbacks = append(keyFallbacks, keyFallbackLog{keyID: key.ID, requested: requested, fallbackID: fallbackID})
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
	retiredTransports := r.syncProxyTransportsLocked(profiles, oldProfiles, currentTargets)
	r.limits = limits
	r.updateCatalogSources(currentTargets, affected)
	for key, entry := range r.catalogStatuses {
		if identity, ok := r.currentCatalogIdentity(key); !ok || identity != entry.identity {
			delete(r.catalogStatuses, key)
		}
	}
	activeUpstreams := make(map[int64]bool, len(currentTargets))
	for _, t := range currentTargets {
		activeUpstreams[t.upstream.ID] = true
	}
	for key, cooldown := range r.cooldowns {
		switch key.scope {
		case CooldownScopeUpstream:
			if !activeUpstreams[key.upstream] {
				delete(r.cooldowns, key)
			}
		case CooldownScopeCredential:
			current, ok := currentTargets[key.credential]
			if !ok || (cooldown.materialHash != [sha256.Size]byte{} && credentialMaterialHash(current.credential) != cooldown.materialHash) {
				delete(r.cooldowns, key)
			}
		default:
			current, ok := currentTargets[key.credential]
			if !ok || transportIdentity(current, key.native, key.endpoint) != cooldown.transport ||
				(cooldown.kind != CooldownKindSuspend && cooldown.trigger != "policy_isolate" && current.upstream.RuntimeSettings.CooldownMilliseconds == 0) {
				delete(r.cooldowns, key)
			}
		}
	}
	for key := range r.failureStreaks {
		if key.credential > 0 {
			if _, ok := currentTargets[key.credential]; !ok {
				delete(r.failureStreaks, key)
			}
		}
	}
	r.permissions = permissions
	r.profiles = profiles
	r.failed = failed
	r.hasUnverifiedProfileSelection = unverifiedProfileSelections > 0
	clear(r.temporary)
	changed := oldDependencyVersions == nil ||
		!maps.Equal(oldDependencyVersions, dependencyVersions) ||
		!maps.Equal(oldPermissions, permissions) ||
		!maps.Equal(oldFailed, failed) ||
		!maps.Equal(oldFailedKeyBindings, failedKeyBindings) ||
		!sameProfileRevisions(oldProfiles, profiles) ||
		!sameExecutionKeys(oldKeys, keys)
	profileCount := len(profiles)
	keyCount := len(keys)
	failedProfileCount := len(failed)
	r.notifyCapacityWaitersLocked()
	r.mu.Unlock()
	for _, transport := range retiredTransports {
		transport.CloseIdleConnections()
	}

	logger := r.runtimeLogger()
	if len(blockedDeps) > 0 {
		logger.Warn("runtime.refresh.batch_held",
			"refresh_gen", gen,
			"blocked_dependencies", blockedDeps,
			"failed_profiles", failedProfileCount,
		)
	}
	for _, item := range keyFallbacks {
		logger.Warn("runtime.key.binding_failed",
			"refresh_gen", gen,
			"key_id", item.keyID,
			"requested_profile_id", item.requested,
			"fallback_profile_id", item.fallbackID,
		)
	}
	if changed {
		logger.Info("runtime.refresh.applied",
			"refresh_gen", gen,
			"profiles", profileCount,
			"keys", keyCount,
			"upstreams", len(config.Upstreams),
			"credentials", len(config.Credentials),
			"failed_profiles", failedProfileCount,
		)
	} else if logger.Enabled(ctx, slog.LevelDebug) {
		logger.Debug("runtime.refresh.unchanged", "refresh_gen", gen)
	}
	return nil
}

func enabledPolicyBindings(bindings []database.PolicyBinding) []database.PolicyBinding {
	var result []database.PolicyBinding
	for _, b := range bindings {
		if b.Enabled {
			result = append(result, b)
		}
	}
	return result
}

func samePolicyAttachments(a, b []policyAttachment) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].owner != b[i].owner || a[i].enabled != b[i].enabled || a[i].content != b[i].content || a[i].position != b[i].position {
			return false
		}
	}
	return true
}

func samePlan(a, b *plan) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.id != b.id || a.revision != b.revision || a.passthroughMode != b.passthroughMode ||
		!maps.Equal(a.dependencies, b.dependencies) ||
		!samePolicyAttachments(a.entryMemory, b.entryMemory) ||
		len(a.targets) != len(b.targets) {
		return false
	}
	for i := range a.targets {
		if a.targets[i].upstream.ID != b.targets[i].upstream.ID ||
			a.targets[i].credential.ID != b.targets[i].credential.ID ||
			a.targets[i].credential.Material != b.targets[i].credential.Material ||
			!maps.Equal(a.targets[i].credential.Authentication, b.targets[i].credential.Authentication) ||
			proxySignature(a.targets[i].proxy) != proxySignature(b.targets[i].proxy) ||
			!samePolicyAttachments(a.targets[i].policyMemory, b.targets[i].policyMemory) {
			return false
		}
	}
	return true
}

func sameProfileRevisions(a, b map[int64]*plan) bool {
	if len(a) != len(b) {
		return false
	}
	for id, pa := range a {
		pb, ok := b[id]
		if !ok || pa == nil || pb == nil || pa.revision != pb.revision {
			return false
		}
	}
	return true
}

func sameExecutionKeys(a, b map[[sha256.Size]byte]database.ExecutionKey) bool {
	if len(a) != len(b) {
		return false
	}
	for digest, ka := range a {
		kb, ok := b[digest]
		if !ok || ka.ID != kb.ID || ka.RequestProfileID != kb.RequestProfileID || ka.Enabled != kb.Enabled || ka.Generation != kb.Generation {
			return false
		}
	}
	return true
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

var nativeInterfaces = [...]database.NativeInterface{database.NativeOpenAI, database.NativeAnthropic, database.NativeGemini}

func dependencyName(kind string, id int64) string { return kind + ":" + strconv.FormatInt(id, 10) }

func upstreamAuthDependency(id int64, native database.NativeInterface) string {
	return "upstream_auth:" + strconv.FormatInt(id, 10) + ":" + string(native)
}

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
	blocked, _ := r.targetBlockedLocked(selected, op, model, time.Now())
	return r.eligible(upstream, selected.upstream.Generation) && r.eligible(credential, selected.credential.Generation) &&
		r.hasCapacity(upstream) && r.hasCapacity(credential) && !blocked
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
	blocked, _ := r.targetBlockedLocked(selected, op, model, time.Now())
	if !r.eligible(ids[0], key.Generation) || !r.eligible(ids[1], selected.upstream.Generation) || !r.eligible(ids[2], selected.credential.Generation) ||
		!r.hasCapacity(ids[1]) || !r.hasCapacity(ids[2]) || blocked {
		return nil, nil, ErrRestricted
	}
	ctx, cancel := context.WithCancel(ctx)
	entry := &invocation{targets: ids, cancel: cancel}
	r.invocations[entry] = struct{}{}
	r.occupied[ids[1]]++
	r.occupied[ids[2]]++
	permit := &attemptPermit{
		runtime: r,
		ctx:     ctx,
		cancel:  cancel,
		entry:   entry,
		ids:     ids,
	}
	return permit.ctx, permit.release, nil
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
		r.notifyCapacityWaitersLocked()
		r.mu.Unlock()
	}
	result := RestrictionResult{Enabled: enabled, Installed: !enabled}
	if abort {
		issued, stopped := false, true
		abortedCount := 0
		r.mu.Lock()
		for active := range r.invocations {
			for _, id := range active.targets {
				if id == target {
					active.cancel()
					issued, stopped = true, false
					abortedCount++
					break
				}
			}
		}
		r.mu.Unlock()
		if abortedCount > 0 {
			r.runtimeLogger().Warn("runtime.restriction.aborted_inflight",
				"aborted_count", abortedCount,
				"kind", string(target.Kind),
				"target_id", target.ID,
			)
		}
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
	r.notifyCapacityWaitersLocked()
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
				r.notifyCapacityWaitersLocked()
			}
		}, func(err error) {
			if errors.Is(err, database.ErrCommitOutcomeUnknown) {
				r.mu.Lock()
				guarded := r.temporary[target]
				r.mu.Unlock()
				if guarded {
					r.runtimeLogger().Warn("runtime.restriction.commit_unknown",
						"kind", string(target.Kind),
						"target_id", target.ID,
					)
				}
				return
			}
			if !installed {
				return
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			delete(r.temporary, target)
			r.notifyCapacityWaitersLocked()
		}
}

type PolicyRuntimeRef struct {
	OwnerKind string
	OwnerID   int64
}

// ActivePolicyReferences returns the set of (owner_kind, owner_id) currently
// adopted in active runtime plans for policyID.
func (r *Runtime) ActivePolicyReferences(policyID int64) map[PolicyRuntimeRef]bool {
	active := make(map[PolicyRuntimeRef]bool)
	if r == nil || policyID <= 0 {
		return active
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.profiles {
		for _, att := range p.entryMemory {
			if att.owner.PolicyID == policyID {
				active[PolicyRuntimeRef{OwnerKind: "request_profile", OwnerID: p.id}] = true
			}
		}
		for _, t := range p.targets {
			for _, att := range t.policyMemory {
				if att.owner.PolicyID == policyID {
					active[PolicyRuntimeRef{OwnerKind: att.owner.OwnerKind, OwnerID: att.owner.OwnerID}] = true
				}
			}
		}
	}
	return active
}
