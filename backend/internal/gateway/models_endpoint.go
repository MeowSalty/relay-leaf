package gateway

import (
	"cmp"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"relay-leaf/backend/internal/database"
)

const modelEpochRFC3339 = "1970-01-01T00:00:00Z"

type modelsEndpoint struct {
	version string
	isList  bool
	model   string
}

type geminiMethodMask uint8

const (
	geminiMethodGenerateContent geminiMethodMask = 1 << iota
	geminiMethodCountTokens
	geminiMethodEmbedContent
	geminiMethodBatchEmbedContents
)

func geminiMethodForOperation(op database.NativeOperation) geminiMethodMask {
	switch op {
	case database.OperationGenerate, database.OperationStreamGenerateContent:
		return geminiMethodGenerateContent
	case database.OperationCountTokens:
		return geminiMethodCountTokens
	case database.OperationEmbedContent:
		return geminiMethodEmbedContent
	case database.OperationBatchEmbedContents:
		return geminiMethodBatchEmbedContents
	default:
		return 0
	}
}

func (m geminiMethodMask) strings() []string {
	methods := make([]string, 0, 4)
	if m&geminiMethodGenerateContent != 0 {
		methods = append(methods, "generateContent")
	}
	if m&geminiMethodCountTokens != 0 {
		methods = append(methods, "countTokens")
	}
	if m&geminiMethodEmbedContent != 0 {
		methods = append(methods, "embedContent")
	}
	if m&geminiMethodBatchEmbedContents != 0 {
		methods = append(methods, "batchEmbedContents")
	}
	return methods
}

type eligibleTarget struct {
	models  []string
	methods geminiMethodMask
}

type discoveredModel struct {
	id          string
	displayName string
	methods     geminiMethodMask
}

type openAIModel struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

type openAIModelList struct {
	Object string        `json:"object"`
	Data   []openAIModel `json:"data"`
}

type anthropicModel struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	DisplayName string `json:"display_name"`
	CreatedAt   string `json:"created_at"`
}

type anthropicModelList struct {
	Data    []anthropicModel `json:"data"`
	FirstID *string          `json:"first_id"`
	LastID  *string          `json:"last_id"`
	HasMore bool             `json:"has_more"`
}

type geminiModel struct {
	Name                       string   `json:"name"`
	DisplayName                string   `json:"displayName"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
}

type geminiModelList struct {
	Models []geminiModel `json:"models"`
}

func identifyModelsEndpoint(req *http.Request) (modelsEndpoint, bool) {
	if req.Method != http.MethodGet {
		return modelsEndpoint{}, false
	}
	path := req.URL.EscapedPath()
	switch path {
	case "/v1/models":
		return modelsEndpoint{version: database.NativeVersionV1, isList: true}, true
	case "/v1beta/models":
		return modelsEndpoint{version: database.NativeVersionV1Beta, isList: true}, true
	}
	var version, rest string
	switch {
	case strings.HasPrefix(path, "/v1/models/"):
		version = database.NativeVersionV1
		rest = strings.TrimPrefix(path, "/v1/models/")
	case strings.HasPrefix(path, "/v1beta/models/"):
		version = database.NativeVersionV1Beta
		rest = strings.TrimPrefix(path, "/v1beta/models/")
	default:
		return modelsEndpoint{}, false
	}
	if rest == "" {
		return modelsEndpoint{}, false
	}
	model, err := url.PathUnescape(rest)
	if err != nil || !validGeminiModel(model) {
		return modelsEndpoint{}, false
	}
	return modelsEndpoint{version: version, isList: false, model: model}, true
}

func modelsOperationName(native database.NativeInterface, ep modelsEndpoint) string {
	action := "model_get"
	if ep.isList {
		action = "models_list"
	}
	if native == "" {
		return ep.version + "/" + action
	}
	return string(native) + "/" + ep.version + "/" + action
}

func (r *Runtime) serveModelsEndpoint(w *responseTracker, req *http.Request, ep modelsEndpoint, started time.Time, reqLogger *slog.Logger) {
	var (
		native          database.NativeInterface
		callerID        int64
		profileID       int64
		profileRevision string
		stage           = "operation"
		auth            string
		modelCount      int
		hasModelCount   bool
	)
	clientContext := req.Context()
	if ep.version == database.NativeVersionV1Beta {
		native = database.NativeGemini
	}
	defer func() {
		if clientContext.Err() != nil {
			stage = "canceled"
		}
		level := slog.LevelInfo
		if w.status == http.StatusUnauthorized || w.status >= http.StatusInternalServerError {
			level = slog.LevelWarn
		}
		attrs := make([]slog.Attr, 0, 12)
		attrs = append(attrs, slog.String("operation", modelsOperationName(native, ep)))
		if callerID > 0 {
			attrs = append(attrs, slog.Int64("caller_id", callerID))
		}
		if profileID > 0 {
			attrs = append(attrs, slog.Int64("profile_id", profileID))
		}
		attrs = append(attrs, slog.String("profile_revision", profileRevision))
		if !ep.isList {
			attrs = append(attrs, slog.String("model", ep.model))
		}
		attrs = append(attrs,
			slog.String("stage", stage),
			slog.String("auth", auth),
		)
		if w.status > 0 {
			attrs = append(attrs, slog.Int("status", w.status))
		}
		if w.errorCode != "" {
			attrs = append(attrs, slog.String("error_code", w.errorCode))
		}
		if hasModelCount {
			attrs = append(attrs, slog.Int("model_count", modelCount))
		}
		attrs = append(attrs, slog.Int64("duration_ms", time.Since(started).Milliseconds()))
		reqLogger.LogAttrs(clientContext, level, "gateway.request.completed", attrs...)
	}()

	query, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil {
		gatewayError(w, http.StatusBadRequest, "invalid_query", "query encoding is invalid")
		return
	}

	stage = "authentication"
	if ep.version == database.NativeVersionV1 {
		authValues := req.Header.Values("Authorization")
		apiKeyValues := req.Header.Values("X-Api-Key")
		googKeyValues := req.Header.Values("X-Goog-Api-Key")
		queryKeyValues := query["key"]
		if len(authValues)+len(apiKeyValues)+len(googKeyValues)+len(queryKeyValues) != 1 {
			auth = "rejected"
			gatewayError(w, http.StatusUnauthorized, "authentication_required", ErrAuthentication.Error())
			return
		}
		geminiHint := len(googKeyValues) > 0 || len(queryKeyValues) > 0
		anthropicHint := len(apiKeyValues) > 0 || len(req.Header.Values("Anthropic-Version")) > 0
		if geminiHint && anthropicHint {
			stage = "input"
			gatewayError(w, http.StatusBadRequest, "invalid_request", "conflicting protocol headers")
			return
		}
		switch {
		case geminiHint:
			native = database.NativeGemini
		case anthropicHint:
			native = database.NativeAnthropic
		default:
			native = database.NativeOpenAI
		}
	}

	material, err := inboundKey(req, operation{native: native}, query)
	if err != nil {
		auth = "rejected"
		gatewayError(w, http.StatusUnauthorized, "authentication_required", err.Error())
		return
	}
	key, profile, err := r.pin(material)
	if errors.Is(err, ErrAuthentication) {
		auth = "rejected"
		gatewayError(w, http.StatusUnauthorized, "authentication_required", err.Error())
		return
	}
	auth = "accepted"
	callerID = key.ID
	stage = "configuration"
	if err != nil {
		gatewayError(w, http.StatusServiceUnavailable, "configuration_unavailable", err.Error())
		return
	}
	profileID = profile.id
	profileRevision = profile.revision

	mode := profile.routing.EffectiveModelListMode()
	if mode == database.ModelListModeDisabled {
		gatewayError(w, http.StatusNotFound, "model_list_disabled", "model listing is disabled for this request profile")
		return
	}

	stage = "routing"
	models := r.discoverModels(key, profile, native, ep.version, mode)
	if !ep.isList {
		idx, found := slices.BinarySearchFunc(models, ep.model, func(item discoveredModel, target string) int {
			return cmp.Compare(item.id, target)
		})
		if !found {
			gatewayError(w, http.StatusNotFound, "model_not_found", "model is not available")
			return
		}
		stage = "delivery"
		writeModelsJSON(w, encodeSingleModel(native, models[idx]))
		return
	}

	stage = "delivery"
	modelCount = len(models)
	hasModelCount = true
	writeModelsJSON(w, encodeModelList(native, models))
}

func (r *Runtime) eligibleTargets(key database.ExecutionKey, profile *plan, native database.NativeInterface, version string) []eligibleTarget {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.eligible(database.Restriction{Kind: database.RestrictKey, ID: key.ID}, key.Generation) {
		return nil
	}
	var out []eligibleTarget
	for _, candidate := range profile.targets {
		conn, hasConn := candidate.upstream.Connections[native]
		if !hasConn {
			continue
		}
		var methods geminiMethodMask
		hasEndpoint := false
		for ep := range conn.Endpoints {
			if ep.Version != version {
				continue
			}
			hasEndpoint = true
			if native == database.NativeGemini {
				methods |= geminiMethodForOperation(ep.Operation)
			}
		}
		if !hasEndpoint {
			continue
		}
		if _, hasAuth := candidate.credential.Authentication[native]; !hasAuth {
			continue
		}
		if !r.eligible(database.Restriction{Kind: database.RestrictUpstream, ID: candidate.upstream.ID}, candidate.upstream.Generation) ||
			!r.eligible(database.Restriction{Kind: database.RestrictCredential, ID: candidate.credential.ID}, candidate.credential.Generation) {
			continue
		}
		out = append(out, eligibleTarget{
			models:  candidate.credential.ModelAccess[native].Models,
			methods: methods,
		})
	}
	return out
}

func (r *Runtime) discoverModels(key database.ExecutionKey, profile *plan, native database.NativeInterface, version, mode string) []discoveredModel {
	targets := r.eligibleTargets(key, profile, native, version)
	if len(targets) == 0 {
		return nil
	}
	models := make([]discoveredModel, 0, len(profile.publicModels))
	for _, pm := range profile.publicModels {
		if len(pm.matches) == 0 {
			continue
		}
		matched := false
		var methods geminiMethodMask
		for _, et := range targets {
			if targetMatchesPublicModel(et.models, pm.matches) {
				matched = true
				methods |= et.methods
			}
		}
		if matched {
			models = append(models, discoveredModel{
				id:          pm.requestName,
				displayName: pm.displayName,
				methods:     methods,
			})
		}
	}
	if mode == database.ModelListModePublicAndPassthrough && profile.passthroughMode.Effective().AllowsPassthrough() {
		passthroughIndex := make(map[string]int)
		for _, et := range targets {
			for _, wire := range et.models {
				if wire == "" {
					continue
				}
				if _, registered := profile.models[wire]; registered {
					continue
				}
				if idx, exists := passthroughIndex[wire]; exists {
					models[idx].methods |= et.methods
					continue
				}
				passthroughIndex[wire] = len(models)
				models = append(models, discoveredModel{
					id:      wire,
					methods: et.methods,
				})
			}
		}
	}
	slices.SortFunc(models, func(a, b discoveredModel) int {
		return cmp.Compare(a.id, b.id)
	})
	return models
}

func targetMatchesPublicModel(wires []string, matches []func(string) bool) bool {
	for _, wire := range wires {
		for _, match := range matches {
			if match(wire) {
				return true
			}
		}
	}
	return false
}

func displayNameOrID(m discoveredModel) string {
	if m.displayName != "" {
		return m.displayName
	}
	return m.id
}

func encodeSingleModel(native database.NativeInterface, m discoveredModel) any {
	switch native {
	case database.NativeAnthropic:
		return anthropicModel{
			ID:          m.id,
			Type:        "model",
			DisplayName: displayNameOrID(m),
			CreatedAt:   modelEpochRFC3339,
		}
	case database.NativeGemini:
		return geminiModel{
			Name:                       "models/" + m.id,
			DisplayName:                displayNameOrID(m),
			SupportedGenerationMethods: m.methods.strings(),
		}
	default:
		return openAIModel{
			ID:      m.id,
			Object:  "model",
			Created: 0,
			OwnedBy: "relay-leaf",
		}
	}
}

func encodeModelList(native database.NativeInterface, models []discoveredModel) any {
	switch native {
	case database.NativeAnthropic:
		items := make([]anthropicModel, 0, len(models))
		for _, m := range models {
			items = append(items, anthropicModel{
				ID:          m.id,
				Type:        "model",
				DisplayName: displayNameOrID(m),
				CreatedAt:   modelEpochRFC3339,
			})
		}
		var firstID, lastID *string
		if len(models) > 0 {
			first := models[0].id
			last := models[len(models)-1].id
			firstID = &first
			lastID = &last
		}
		return anthropicModelList{
			Data:    items,
			FirstID: firstID,
			LastID:  lastID,
			HasMore: false,
		}
	case database.NativeGemini:
		items := make([]geminiModel, 0, len(models))
		for _, m := range models {
			items = append(items, geminiModel{
				Name:                       "models/" + m.id,
				DisplayName:                displayNameOrID(m),
				SupportedGenerationMethods: m.methods.strings(),
			})
		}
		return geminiModelList{Models: items}
	default:
		items := make([]openAIModel, 0, len(models))
		for _, m := range models {
			items = append(items, openAIModel{
				ID:      m.id,
				Object:  "model",
				Created: 0,
				OwnedBy: "relay-leaf",
			})
		}
		return openAIModelList{
			Object: "list",
			Data:   items,
		}
	}
}

func writeModelsJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(payload)
}
