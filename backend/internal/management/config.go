package management

import (
	"context"
	"net/http"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"strconv"
)

type credentialInput struct {
	database.NewUpstreamCredential
	Material string `json:"material"`
}

func (input credentialInput) declaration() database.NewUpstreamCredential {
	input.NewUpstreamCredential.Material = input.Material
	return input.NewUpstreamCredential
}

func configPublicationTarget(kind string, id int64) gateway.PublicationTarget {
	if kind == "request-profiles" {
		return gateway.PublicationTarget{Kind: "profile", ID: id}
	}
	return gateway.PublicationTarget{Kind: string(kinds[kind]), ID: id}
}

func (s *Server) serveConfig(w http.ResponseWriter, req *http.Request, path []string) response {
	ctx := req.Context()
	kind := path[0]
	if len(path) == 1 {
		switch req.Method {
		case http.MethodGet:
			ids, err := s.store.InitializedResourceIDs(ctx, kind)
			if err != nil {
				return response{err: err}
			}
			items := make([]any, 0, len(ids))
			for _, id := range ids {
				item, _, err := s.readConfig(ctx, kind, id, false)
				if err != nil {
					return response{err: err}
				}
				items = append(items, item)
			}
			return readResult(map[string]any{"items": items}, nil)
		case http.MethodPost:
			return s.createConfig(w, req, kind)
		default:
			return response{err: errUnknownRoute}
		}
	}
	id, err := parseID(path[1])
	if err != nil {
		return response{err: err}
	}
	if len(path) == 2 {
		switch req.Method {
		case http.MethodGet:
			item, marks, err := s.readConfig(ctx, kind, id, true)
			return readResult(map[string]any{"item": item, "marks": marks}, err)
		case http.MethodPatch:
			return s.editConfig(w, req, kind, id)
		case http.MethodDelete:
			return s.deleteConfig(ctx, kind, id)
		}
	}
	if len(path) != 3 {
		return response{err: errUnknownRoute}
	}
	switch path[2] {
	case "credentials":
		if kind == "upstreams" && req.Method == http.MethodGet {
			items, err := s.store.UpstreamCredentials(ctx, id)
			views := make([]credentialItem, 0, len(items))
			for _, item := range items {
				views = append(views, credentialItem{item, true})
			}
			return readResult(map[string]any{"items": views}, err)
		}
	case "qualification":
		if kind == "credentials" && req.Method == http.MethodGet {
			qualification, err := s.store.UpstreamAccessQualification(ctx, id)
			return readResult(qualification, err)
		}
	case "catalog-models":
		if kind == "credentials" && req.Method == http.MethodGet {
			return s.credentialCatalogModels(req, id)
		}
	case "catalog-status":
		if kind == "credentials" && req.Method == http.MethodGet {
			native := database.NativeInterface(req.URL.Query().Get("native_interface"))
			switch native {
			case database.NativeMessages, database.NativeResponses, database.NativeChatCompletions, database.NativeGemini:
			default:
				return response{err: errInvalidInput}
			}
			if _, err := s.store.GetUpstreamCredential(ctx, id); err != nil {
				return response{err: err}
			}
			return readResult(s.runtime.CredentialCatalogStatus(id, native), nil)
		}
	case "refresh-models":
		if kind == "credentials" && req.Method == http.MethodPost {
			return s.refreshCredentialModels(w, req, id)
		}
	case "state":
		if restriction, ok := kinds[kind]; ok && req.Method == http.MethodPost {
			return s.setRestriction(w, req, restriction, id)
		}
	case "secret":
		if req.Method == http.MethodGet {
			switch kind {
			case "credentials":
				material, err := s.store.UpstreamCredentialMaterial(ctx, id)
				return readResult(map[string]string{"material": material}, err)
			case "gateway-keys":
				material, err := s.store.GatewayKeyMaterial(ctx, id)
				return readResult(map[string]string{"material": material}, err)
			}
		}
	case "replace":
		if kind == "credentials" && req.Method == http.MethodPost {
			return s.replaceCredential(w, req, id)
		}
	}
	return response{err: errUnknownRoute}
}

func (s *Server) readConfig(ctx context.Context, kind string, id int64, marks bool) (any, any, error) {
	switch kind {
	case "upstreams":
		var current database.Upstream
		var baseline any
		var err error
		if marks {
			current, baseline, err = s.store.GetUpstreamForEdit(ctx, id)
		} else {
			current, err = s.store.GetUpstream(ctx, id)
		}
		if err != nil {
			return nil, nil, err
		}
		item, err := viewUpstream(current)
		return item, baseline, err
	case "credentials":
		if marks {
			value, baseline, err := s.store.GetUpstreamCredentialForEdit(ctx, id)
			return credentialItem{value, true}, baseline, err
		}
		value, err := s.store.GetUpstreamCredential(ctx, id)
		return credentialItem{value, true}, nil, err
	case "request-profiles":
		if marks {
			item, baseline, err := s.store.GetRequestProfileForEdit(ctx, id)
			return profileItem(item), baseline, err
		}
		item, err := s.store.GetRequestProfile(ctx, id)
		return profileItem(item), nil, err
	case "gateway-keys":
		if marks {
			return s.store.GetGatewayKeyForEdit(ctx, id)
		}
		item, err := s.store.GetGatewayKey(ctx, id)
		return item, nil, err
	}
	return nil, nil, errUnknownRoute
}

func (s *Server) createConfig(w http.ResponseWriter, req *http.Request, kind string) response {
	ctx := req.Context()
	values := make(map[string]any)
	return s.edited(ctx, http.StatusCreated, values, func() error {
		var id int64
		var err error
		switch kind {
		case "upstreams":
			var input database.UpstreamConfig
			if err := decode(w, req, &input); err != nil {
				return err
			}
			id, err = s.store.CreateUpstream(ctx, input)
		case "credentials":
			var input credentialInput
			if err := decode(w, req, &input); err != nil {
				return err
			}
			id, err = s.store.CreateUpstreamCredential(ctx, input.declaration())
		case "request-profiles":
			input, inputErr := readNewProfile(w, req)
			if inputErr != nil {
				return inputErr
			}
			id, err = s.store.CreateRequestProfile(ctx, input)
		case "gateway-keys":
			var input database.NewGatewayKey
			if err := decode(w, req, &input); err != nil {
				return err
			}
			var material string
			id, material, err = s.store.CreateGatewayKey(ctx, input)
			values["material"] = material
		default:
			return errUnknownRoute
		}
		values["id"] = strconv.FormatInt(id, 10)
		return err
	}, configPublicationTarget(kind, 0))
}

func (s *Server) editConfig(w http.ResponseWriter, req *http.Request, kind string, id int64) response {
	ctx := req.Context()
	values := make(map[string]any)
	return s.edited(ctx, http.StatusOK, values, func() error {
		switch kind {
		case "upstreams":
			var edit database.UpstreamEdit
			if err := decode(w, req, &edit); err != nil {
				return err
			}
			return s.store.UpdateUpstream(ctx, id, edit)
		case "credentials":
			var edit struct {
				database.UpstreamCredentialEdit
				Material *database.FieldEdit[string] `json:"material"`
			}
			if err := decode(w, req, &edit); err != nil {
				return err
			}
			edit.UpstreamCredentialEdit.Material = edit.Material
			return s.store.UpdateUpstreamCredential(ctx, id, edit.UpstreamCredentialEdit)
		case "request-profiles":
			edit, err := readProfileEdit(w, req)
			if err != nil {
				return err
			}
			added, err := s.store.UpdateRequestProfile(ctx, id, edit)
			values["added_condition_ids"] = stringsOfIDs(added)
			return err
		case "gateway-keys":
			var edit struct {
				DisplayName      *database.FieldEdit[*string] `json:"display_name"`
				RequestProfileID *database.FieldEdit[string]  `json:"request_profile_id"`
			}
			if err := decode(w, req, &edit); err != nil {
				return err
			}
			change := database.GatewayKeyEdit{DisplayName: edit.DisplayName}
			if field := edit.RequestProfileID; field != nil {
				value, err := parseID(field.Value)
				if err != nil {
					return err
				}
				change.RequestProfileID = &database.FieldEdit[int64]{Baseline: field.Baseline, Value: value}
			}
			return s.store.UpdateGatewayKey(ctx, id, change)
		}
		return errUnknownRoute
	}, configPublicationTarget(kind, id))
}

func (s *Server) deleteConfig(ctx context.Context, kind string, id int64) response {
	if kind == "upstreams" || kind == "credentials" || kind == "gateway-keys" {
		state, err := s.runtime.DeleteTarget(ctx, database.Restriction{Kind: kinds[kind], ID: id})
		s.logConfigChange(ctx, state, err)
		return writeResult(http.StatusOK, map[string]any{"result": saved(state)}, err)
	}
	return s.edited(ctx, http.StatusOK, nil, func() error {
		switch kind {
		case "request-profiles":
			return s.store.DeleteRequestProfile(ctx, id)
		}
		return errUnknownRoute
	}, configPublicationTarget(kind, id))
}

func (s *Server) createMinimalAccess(w http.ResponseWriter, req *http.Request) response {
	var input struct {
		Upstream                  database.UpstreamConfig `json:"upstream"`
		Credential                credentialInput         `json:"credential"`
		RequestProfileDisplayName *string                 `json:"request_profile_display_name"`
		GatewayKeyDisplayName     *string                 `json:"gateway_key_display_name"`
		AllowNativePassthrough    bool                    `json:"allow_native_passthrough"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	values := make(map[string]any)
	return s.edited(req.Context(), http.StatusCreated, values, func() error {
		ids, material, err := s.store.CreateMinimalAccess(req.Context(), database.NewMinimalAccess{
			Upstream: input.Upstream,
			Credential: database.NewMinimalAccessCredential{
				DisplayName: input.Credential.DisplayName, Labels: input.Credential.Labels, Authentication: input.Credential.Authentication,
				Material: input.Credential.Material, ModelAccess: input.Credential.ModelAccess,
				PolicyID: input.Credential.PolicyID, ConcurrencyLimit: input.Credential.ConcurrencyLimit,
				Weight: input.Credential.Weight, Priority: input.Credential.Priority,
				RecoveryMemory: input.Credential.RecoveryMemory,
			},
			RequestProfileDisplayName: input.RequestProfileDisplayName,
			GatewayKeyDisplayName:     input.GatewayKeyDisplayName,
			AllowNativePassthrough:    input.AllowNativePassthrough,
		})
		values["upstream_id"] = strconv.FormatInt(ids.UpstreamID, 10)
		values["credential_id"] = strconv.FormatInt(ids.UpstreamCredentialID, 10)
		values["request_profile_id"] = strconv.FormatInt(ids.RequestProfileID, 10)
		values["gateway_key_id"] = strconv.FormatInt(ids.GatewayKeyID, 10)
		values["material"] = material
		return err
	}, gateway.PublicationTarget{Kind: "minimal_access"})
}

func (s *Server) replaceCredential(w http.ResponseWriter, req *http.Request, id int64) response {
	var input struct {
		Credential credentialInput `json:"credential"`
		References []struct {
			RequestProfileID int64             `json:"request_profile_id,string"`
			ConditionID      int64             `json:"condition_id,string"`
			Baseline         database.EditMark `json:"objects_baseline"`
		} `json:"references"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	refs := make([]database.CredentialReference, len(input.References))
	for i, ref := range input.References {
		refs[i] = database.CredentialReference{ProfileID: ref.RequestProfileID, ConditionID: ref.ConditionID, Objects: ref.Baseline}
	}
	values := make(map[string]any)
	targets := []gateway.PublicationTarget{{Kind: "credential"}}
	for _, ref := range refs {
		targets = append(targets, gateway.PublicationTarget{Kind: "profile", ID: ref.ProfileID})
	}
	return s.edited(req.Context(), http.StatusCreated, values, func() error {
		newID, err := s.store.CreateUpstreamCredentialAndReplace(req.Context(), id, input.Credential.declaration(), refs)
		values["id"] = strconv.FormatInt(newID, 10)
		return err
	}, targets...)
}

func (s *Server) renameLabels(w http.ResponseWriter, req *http.Request, preview bool) response {
	var input struct {
		Dimension string            `json:"dimension"`
		From      string            `json:"from"`
		To        string            `json:"to"`
		Baseline  database.EditMark `json:"scope_baseline"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	rename := database.LabelRename{Source: input.From, Target: input.To}
	switch input.Dimension {
	case "upstream":
		rename.Scope = database.RenameUpstreamLabels
	case "credential":
		rename.Scope = database.RenameCredentialLabels
	case "both":
		rename.Scope = database.RenameUpstreamLabels | database.RenameCredentialLabels
	default:
		return response{err: errInvalidInput}
	}
	ctx := req.Context()
	if preview {
		result, err := s.store.PreviewLabelRename(ctx, rename)
		locations := make([]map[string]any, 0, len(result.Uses))
		for _, usage := range result.Uses {
			location := map[string]any{"dimension": usage.Dimension, "id": strconv.FormatInt(usage.ID, 10), "condition": usage.Condition}
			if usage.Condition {
				location["request_profile_id"] = strconv.FormatInt(usage.ProfileID, 10)
			}
			locations = append(locations, location)
		}
		return readResult(map[string]any{"scope_baseline": result.Baseline, "locations": locations}, err)
	}
	var targets []gateway.PublicationTarget
	return s.editedTargets(ctx, http.StatusOK, nil, func() error {
		locations, err := s.store.RenameTargetLabelWithUses(ctx, rename, input.Baseline)
		for _, location := range locations {
			target := gateway.PublicationTarget{Kind: string(location.Dimension), ID: location.ID}
			if location.Condition {
				target = gateway.PublicationTarget{Kind: "profile", ID: location.ProfileID}
			}
			targets = append(targets, target)
		}
		return err
	}, func() []gateway.PublicationTarget { return targets })
}
