package management

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

// CredentialInput is the request payload for creating an upstream credential
// including its secret material.
type CredentialInput struct {
	database.NewUpstreamCredential
	Material string `json:"material"`
}

func (input CredentialInput) declaration() database.NewUpstreamCredential {
	input.NewUpstreamCredential.Material = input.Material
	return input.NewUpstreamCredential
}

func credentialTarget(kind string, id int64, previews map[database.NativeInterface]string) gateway.PublicationTarget {
	return gateway.PublicationTarget{Kind: kind, ID: id, AdoptedCatalogs: slices.Collect(maps.Keys(previews))}
}

// CredentialEditInput is the request payload for patching an upstream credential
// including its secret material.
type CredentialEditInput struct {
	database.UpstreamCredentialEdit
	Material *database.FieldEdit[string] `json:"material"`
}

// UpstreamsListBody is the response body for GET /upstreams.
type UpstreamsListBody struct {
	Items []UpstreamItem `json:"items"`
}

// UpstreamsListResponse wraps UpstreamsListBody for Huma registration.
type UpstreamsListResponse struct {
	Body UpstreamsListBody
}

// CreateUpstreamInput wraps database.UpstreamConfig for POST /upstreams.
type CreateUpstreamInput struct {
	Body database.UpstreamConfig
}

// UpstreamDetailBody is the response body for GET /upstreams/{id}.
type UpstreamDetailBody struct {
	Item  UpstreamItem               `json:"item"`
	Marks database.UpstreamEditMarks `json:"marks"`
}

// UpstreamDetailResponse wraps UpstreamDetailBody for Huma registration.
type UpstreamDetailResponse struct {
	Body UpstreamDetailBody
}

// UpdateUpstreamInput combines path `{id}` with database.UpstreamEdit for PATCH /upstreams/{id}.
type UpdateUpstreamInput struct {
	ID   string `path:"id"`
	Body database.UpstreamEdit
}

// CredentialsListBody is the response body for GET /credentials and GET /upstreams/{id}/credentials.
type CredentialsListBody struct {
	Items []CredentialItem `json:"items"`
}

// CredentialsListResponse wraps CredentialsListBody for Huma registration.
type CredentialsListResponse struct {
	Body CredentialsListBody
}

// CreateCredentialInput wraps CredentialInput for POST /credentials.
type CreateCredentialInput struct {
	Body CredentialInput
}

// CredentialDetailBody is the response body for GET /credentials/{id}.
type CredentialDetailBody struct {
	Item  CredentialItem                       `json:"item"`
	Marks database.UpstreamCredentialEditMarks `json:"marks"`
}

// CredentialDetailResponse wraps CredentialDetailBody for Huma registration.
type CredentialDetailResponse struct {
	Body CredentialDetailBody
}

// UpdateCredentialInput combines path `{id}` with CredentialEditInput for PATCH /credentials/{id}.
type UpdateCredentialInput struct {
	ID   string `path:"id"`
	Body CredentialEditInput
}

// CredentialQualificationResponse wraps database.UpstreamAccessQualification for GET /credentials/{id}/qualification.
type CredentialQualificationResponse struct {
	Body database.UpstreamAccessQualification
}

// ReplaceCredentialReference selects a request profile condition reference to rewire during credential replacement.
type ReplaceCredentialReference struct {
	RequestProfileID int64             `json:"request_profile_id,string"`
	ConditionID      int64             `json:"condition_id,string"`
	Baseline         database.EditMark `json:"objects_baseline"`
}

// ReplaceCredentialRequest is the request body for POST /credentials/{id}/replace.
type ReplaceCredentialRequest struct {
	Credential CredentialInput              `json:"credential"`
	References []ReplaceCredentialReference `json:"references" required:"false"`
}

// ReplaceCredentialInput combines path `{id}` with ReplaceCredentialRequest.
type ReplaceCredentialInput struct {
	ID   string `path:"id"`
	Body ReplaceCredentialRequest
}

// GatewayKeysListBody is the response body for GET /gateway-keys.
type GatewayKeysListBody struct {
	Items []database.GatewayKey `json:"items"`
}

// GatewayKeysListResponse wraps GatewayKeysListBody for Huma registration.
type GatewayKeysListResponse struct {
	Body GatewayKeysListBody
}

// CreateGatewayKeyInput wraps database.NewGatewayKey for POST /gateway-keys.
type CreateGatewayKeyInput struct {
	Body database.NewGatewayKey
}

// GatewayKeyCreatedBody is the 201 Created response body for POST /gateway-keys.
type GatewayKeyCreatedBody struct {
	ID       string          `json:"id"`
	Material string          `json:"material"`
	Result   OperationResult `json:"result"`
}

// GatewayKeyCreatedResponse wraps GatewayKeyCreatedBody for Huma registration.
type GatewayKeyCreatedResponse struct {
	Body GatewayKeyCreatedBody
}

// GatewayKeyDetailBody is the response body for GET /gateway-keys/{id}.
type GatewayKeyDetailBody struct {
	Item  database.GatewayKey          `json:"item"`
	Marks database.GatewayKeyEditMarks `json:"marks"`
}

// GatewayKeyDetailResponse wraps GatewayKeyDetailBody for Huma registration.
type GatewayKeyDetailResponse struct {
	Body GatewayKeyDetailBody
}

// GatewayKeyPatchBody is the request body for PATCH /gateway-keys/{id}.
type GatewayKeyPatchBody struct {
	DisplayName      *database.FieldEdit[*string] `json:"display_name" required:"false"`
	RequestProfileID *database.FieldEdit[string]  `json:"request_profile_id" required:"false"`
}

// UpdateGatewayKeyInput combines path `{id}` with GatewayKeyPatchBody.
type UpdateGatewayKeyInput struct {
	ID   string `path:"id"`
	Body GatewayKeyPatchBody
}

// MinimalAccessRequest is the request body for POST /minimal-access.
type MinimalAccessRequest struct {
	Upstream                  database.UpstreamConfig        `json:"upstream"`
	Credential                CredentialInput                `json:"credential"`
	RequestProfileDisplayName *string                        `json:"request_profile_display_name" required:"false"`
	GatewayKeyDisplayName     *string                        `json:"gateway_key_display_name" required:"false"`
	NativePassthroughMode     database.NativePassthroughMode `json:"native_passthrough_mode" required:"false"`
}

// MinimalAccessInput wraps MinimalAccessRequest for Huma registration.
type MinimalAccessInput struct {
	Body MinimalAccessRequest
}

// MinimalAccessCreatedBody is the 201 Created response body for POST /minimal-access.
type MinimalAccessCreatedBody struct {
	UpstreamID       string          `json:"upstream_id"`
	CredentialID     string          `json:"credential_id"`
	RequestProfileID string          `json:"request_profile_id"`
	GatewayKeyID     string          `json:"gateway_key_id"`
	Material         string          `json:"material"`
	Result           OperationResult `json:"result"`
}

// MinimalAccessCreatedResponse wraps MinimalAccessCreatedBody for Huma registration.
type MinimalAccessCreatedResponse struct {
	Body MinimalAccessCreatedBody
}

// LabelRenamePreviewRequest is the request body for POST /labels/rename-preview.
type LabelRenamePreviewRequest struct {
	Dimension string `json:"dimension" enum:"upstream,credential,both"`
	From      string `json:"from"`
	To        string `json:"to"`
}

// LabelRenamePreviewInput wraps LabelRenamePreviewRequest for Huma registration.
type LabelRenamePreviewInput struct {
	Body LabelRenamePreviewRequest
}

// LabelRenameRequest is the request body for POST /labels/rename.
type LabelRenameRequest struct {
	Dimension string            `json:"dimension" enum:"upstream,credential,both"`
	From      string            `json:"from"`
	To        string            `json:"to"`
	Baseline  database.EditMark `json:"scope_baseline"`
}

// LabelRenameInput wraps LabelRenameRequest for Huma registration.
type LabelRenameInput struct {
	Body LabelRenameRequest
}

// LabelRenameLocation identifies a resource or request profile condition using a target label.
type LabelRenameLocation struct {
	Dimension        database.TargetDimension `json:"dimension"`
	ID               string                   `json:"id"`
	Condition        bool                     `json:"condition"`
	RequestProfileID string                   `json:"request_profile_id,omitempty"`
}

// LabelRenamePreviewBody is the response body for POST /labels/rename-preview.
type LabelRenamePreviewBody struct {
	ScopeBaseline database.EditMark     `json:"scope_baseline"`
	Locations     []LabelRenameLocation `json:"locations"`
}

// LabelRenamePreviewResponse wraps LabelRenamePreviewBody for Huma registration.
type LabelRenamePreviewResponse struct {
	Body LabelRenamePreviewBody
}

func (s *Server) registerConfigRoutes() {
	// Upstreams (6)
	registerOp(s, huma.Operation{
		OperationID: "listUpstreams",
		Method:      http.MethodGet,
		Path:        "/upstreams",
		Summary:     "List configured upstreams",
		Tags:        []string{"Upstreams"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listUpstreams)

	registerOp(s, huma.Operation{
		OperationID:   "createUpstream",
		Method:        http.MethodPost,
		Path:          "/upstreams",
		Summary:       "Create an upstream",
		Tags:          []string{"Upstreams"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite}, s.createUpstream)

	registerOp(s, huma.Operation{
		OperationID: "getUpstream",
		Method:      http.MethodGet,
		Path:        "/upstreams/{id}",
		Summary:     "Get an upstream with edit marks",
		Tags:        []string{"Upstreams"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getUpstream)

	registerOp(s, huma.Operation{
		OperationID: "updateUpstream",
		Method:      http.MethodPatch,
		Path:        "/upstreams/{id}",
		Summary:     "Update an upstream",
		Tags:        []string{"Upstreams"},
	}, routeOption{access: accessTokenConfigWrite}, s.updateUpstream)

	registerOp(s, huma.Operation{
		OperationID: "deleteUpstream",
		Method:      http.MethodDelete,
		Path:        "/upstreams/{id}",
		Summary:     "Delete an upstream",
		Tags:        []string{"Upstreams"},
	}, routeOption{access: accessTokenConfigWrite}, s.deleteUpstream)

	registerOp(s, huma.Operation{
		OperationID: "setUpstreamState",
		Method:      http.MethodPost,
		Path:        "/upstreams/{id}/state",
		Summary:     "Enable or disable an upstream",
		Tags:        []string{"Upstreams"},
	}, routeOption{access: accessTokenConfigWrite}, s.setUpstreamState)

	// Upstream credentials (1)
	registerOp(s, huma.Operation{
		OperationID: "listUpstreamCredentials",
		Method:      http.MethodGet,
		Path:        "/upstreams/{id}/credentials",
		Summary:     "List credentials belonging to an upstream",
		Tags:        []string{"Upstreams"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listUpstreamCredentials)

	// Credentials (9)
	registerOp(s, huma.Operation{
		OperationID: "listCredentials",
		Method:      http.MethodGet,
		Path:        "/credentials",
		Summary:     "List configured upstream credentials",
		Tags:        []string{"Credentials"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listCredentials)

	registerOp(s, huma.Operation{
		OperationID:   "createCredential",
		Method:        http.MethodPost,
		Path:          "/credentials",
		Summary:       "Create an upstream credential",
		Tags:          []string{"Credentials"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite}, s.createCredential)

	registerOp(s, huma.Operation{
		OperationID: "getCredential",
		Method:      http.MethodGet,
		Path:        "/credentials/{id}",
		Summary:     "Get an upstream credential with edit marks",
		Tags:        []string{"Credentials"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getCredential)

	registerOp(s, huma.Operation{
		OperationID: "updateCredential",
		Method:      http.MethodPatch,
		Path:        "/credentials/{id}",
		Summary:     "Update an upstream credential",
		Tags:        []string{"Credentials"},
	}, routeOption{access: accessTokenConfigWrite}, s.updateCredential)

	registerOp(s, huma.Operation{
		OperationID: "deleteCredential",
		Method:      http.MethodDelete,
		Path:        "/credentials/{id}",
		Summary:     "Delete an upstream credential",
		Tags:        []string{"Credentials"},
	}, routeOption{access: accessTokenConfigWrite}, s.deleteCredential)

	registerOp(s, huma.Operation{
		OperationID: "setCredentialState",
		Method:      http.MethodPost,
		Path:        "/credentials/{id}/state",
		Summary:     "Enable or disable an upstream credential",
		Tags:        []string{"Credentials"},
	}, routeOption{access: accessTokenConfigWrite}, s.setCredentialState)

	registerOp(s, huma.Operation{
		OperationID: "getCredentialSecret",
		Method:      http.MethodGet,
		Path:        "/credentials/{id}/secret",
		Summary:     "Reveal secret material for an upstream credential",
		Tags:        []string{"Credentials"},
	}, routeOption{access: accessSessionOnly, protected: true}, s.getCredentialSecret)

	registerOp(s, huma.Operation{
		OperationID: "getCredentialQualification",
		Method:      http.MethodGet,
		Path:        "/credentials/{id}/qualification",
		Summary:     "Inspect request profile qualification and configuration gaps for a credential",
		Tags:        []string{"Credentials"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getCredentialQualification)

	registerOp(s, huma.Operation{
		OperationID:   "replaceCredential",
		Method:        http.MethodPost,
		Path:          "/credentials/{id}/replace",
		Summary:       "Create a replacement credential and update explicit request profile references",
		Tags:          []string{"Credentials"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite}, s.replaceCredential)

	// Gateway keys (7)
	registerOp(s, huma.Operation{
		OperationID: "listGatewayKeys",
		Method:      http.MethodGet,
		Path:        "/gateway-keys",
		Summary:     "List configured gateway keys",
		Tags:        []string{"Gateway Keys"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listGatewayKeys)

	registerOp(s, huma.Operation{
		OperationID:   "createGatewayKey",
		Method:        http.MethodPost,
		Path:          "/gateway-keys",
		Summary:       "Create a gateway key",
		Tags:          []string{"Gateway Keys"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite, protected: true}, s.createGatewayKey)

	registerOp(s, huma.Operation{
		OperationID: "getGatewayKey",
		Method:      http.MethodGet,
		Path:        "/gateway-keys/{id}",
		Summary:     "Get a gateway key with edit marks",
		Tags:        []string{"Gateway Keys"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getGatewayKey)

	registerOp(s, huma.Operation{
		OperationID: "updateGatewayKey",
		Method:      http.MethodPatch,
		Path:        "/gateway-keys/{id}",
		Summary:     "Update a gateway key",
		Tags:        []string{"Gateway Keys"},
	}, routeOption{access: accessTokenConfigWrite}, s.updateGatewayKey)

	registerOp(s, huma.Operation{
		OperationID: "deleteGatewayKey",
		Method:      http.MethodDelete,
		Path:        "/gateway-keys/{id}",
		Summary:     "Delete a gateway key",
		Tags:        []string{"Gateway Keys"},
	}, routeOption{access: accessTokenConfigWrite}, s.deleteGatewayKey)

	registerOp(s, huma.Operation{
		OperationID: "setGatewayKeyState",
		Method:      http.MethodPost,
		Path:        "/gateway-keys/{id}/state",
		Summary:     "Enable or disable a gateway key",
		Tags:        []string{"Gateway Keys"},
	}, routeOption{access: accessTokenConfigWrite}, s.setGatewayKeyState)

	registerOp(s, huma.Operation{
		OperationID: "getGatewayKeySecret",
		Method:      http.MethodGet,
		Path:        "/gateway-keys/{id}/secret",
		Summary:     "Reveal secret material for a gateway key",
		Tags:        []string{"Gateway Keys"},
	}, routeOption{access: accessSessionOnly, protected: true}, s.getGatewayKeySecret)

	// Composite & Labels (3)
	registerOp(s, huma.Operation{
		OperationID:   "createMinimalAccess",
		Method:        http.MethodPost,
		Path:          "/minimal-access",
		Summary:       "Create an upstream, credential, request profile, and gateway key atomically",
		Tags:          []string{"Upstreams"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite, protected: true}, s.createMinimalAccess)

	registerOp(s, huma.Operation{
		OperationID: "previewLabelRename",
		Method:      http.MethodPost,
		Path:        "/labels/rename-preview",
		Summary:     "Preview target locations affected by renaming a label",
		Tags:        []string{"Labels"},
	}, routeOption{access: accessTokenRead, protected: true}, s.previewLabelRename)

	registerOp(s, huma.Operation{
		OperationID: "renameLabels",
		Method:      http.MethodPost,
		Path:        "/labels/rename",
		Summary:     "Rename a target label across upstreams, credentials, and request profile conditions",
		Tags:        []string{"Labels"},
	}, routeOption{access: accessTokenConfigWrite}, s.renameLabels)
}

func (s *Server) listUpstreams(ctx context.Context, _ *struct{}) (*UpstreamsListResponse, error) {
	ids, err := s.store.InitializedResourceIDs(ctx, "upstreams")
	if err != nil {
		return nil, err
	}
	items := make([]UpstreamItem, 0, len(ids))
	for _, id := range ids {
		current, err := s.store.GetUpstream(ctx, id)
		if err != nil {
			return nil, err
		}
		item, err := viewUpstream(current)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return &UpstreamsListResponse{Body: UpstreamsListBody{Items: items}}, nil
}

func (s *Server) createUpstream(ctx context.Context, input *CreateUpstreamInput) (*CreatedIDResponse, error) {
	var id int64
	result, err := s.applyChange(ctx, func() error {
		var err error
		id, err = s.store.CreateUpstream(ctx, input.Body)
		return err
	}, gateway.PublicationTarget{Kind: string(database.RestrictUpstream)})
	if err != nil {
		return nil, err
	}
	return &CreatedIDResponse{Body: CreatedIDBody{
		ID:     strconv.FormatInt(id, 10),
		Result: result,
	}}, nil
}

func (s *Server) getUpstream(ctx context.Context, input *IDPathInput) (*UpstreamDetailResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	current, marks, err := s.store.GetUpstreamForEdit(ctx, id)
	if err != nil {
		return nil, err
	}
	item, err := viewUpstream(current)
	if err != nil {
		return nil, err
	}
	return &UpstreamDetailResponse{Body: UpstreamDetailBody{
		Item:  item,
		Marks: marks,
	}}, nil
}

func (s *Server) updateUpstream(ctx context.Context, input *UpdateUpstreamInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.UpdateUpstream(ctx, id, input.Body)
	}, gateway.PublicationTarget{Kind: string(database.RestrictUpstream), ID: id})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func (s *Server) deleteUpstream(ctx context.Context, input *IDPathInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	state, err := s.runtime.DeleteTarget(ctx, database.Restriction{Kind: database.RestrictUpstream, ID: id})
	s.logConfigChange(ctx, state, err)
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: saved(state)}}, nil
}

func (s *Server) setUpstreamState(ctx context.Context, input *RestrictionStateInput) (*RestrictionStateResponse, error) {
	return s.setRestrictionOp(ctx, database.RestrictUpstream, input)
}

func (s *Server) listUpstreamCredentials(ctx context.Context, input *IDPathInput) (*CredentialsListResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	items, err := s.store.UpstreamCredentialViews(ctx, id)
	if err != nil {
		return nil, err
	}
	views := make([]CredentialItem, 0, len(items))
	for _, item := range items {
		views = append(views, viewCredential(item))
	}
	return &CredentialsListResponse{Body: CredentialsListBody{Items: views}}, nil
}

func (s *Server) listCredentials(ctx context.Context, _ *struct{}) (*CredentialsListResponse, error) {
	ids, err := s.store.InitializedResourceIDs(ctx, "credentials")
	if err != nil {
		return nil, err
	}
	items := make([]CredentialItem, 0, len(ids))
	for _, id := range ids {
		value, err := s.store.GetUpstreamCredentialView(ctx, id)
		if err != nil {
			return nil, err
		}
		items = append(items, viewCredential(value))
	}
	return &CredentialsListResponse{Body: CredentialsListBody{Items: items}}, nil
}

func (s *Server) createCredential(ctx context.Context, input *CreateCredentialInput) (*CreatedIDResponse, error) {
	var id int64
	result, err := s.applyChangeTargets(ctx, func() error {
		var err error
		id, err = s.store.CreateUpstreamCredential(ctx, input.Body.declaration())
		return err
	}, func() []gateway.PublicationTarget {
		return []gateway.PublicationTarget{credentialTarget(string(database.RestrictCredential), id, input.Body.CatalogPreviews)}
	})
	if err != nil {
		return nil, err
	}
	return &CreatedIDResponse{Body: CreatedIDBody{
		ID:     strconv.FormatInt(id, 10),
		Result: result,
	}}, nil
}

func (s *Server) getCredential(ctx context.Context, input *IDPathInput) (*CredentialDetailResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	value, marks, err := s.store.GetUpstreamCredentialViewForEdit(ctx, id)
	if err != nil {
		return nil, err
	}
	return &CredentialDetailResponse{Body: CredentialDetailBody{
		Item:  viewCredential(value),
		Marks: marks,
	}}, nil
}

func (s *Server) updateCredential(ctx context.Context, input *UpdateCredentialInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	edit := input.Body.UpstreamCredentialEdit
	edit.Material = input.Body.Material
	result, err := s.applyChange(ctx, func() error {
		return s.store.UpdateUpstreamCredential(ctx, id, edit)
	}, credentialTarget(string(database.RestrictCredential), id, edit.CatalogPreviews))
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func (s *Server) deleteCredential(ctx context.Context, input *IDPathInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	state, err := s.runtime.DeleteTarget(ctx, database.Restriction{Kind: database.RestrictCredential, ID: id})
	s.logConfigChange(ctx, state, err)
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: saved(state)}}, nil
}

func (s *Server) setCredentialState(ctx context.Context, input *RestrictionStateInput) (*RestrictionStateResponse, error) {
	return s.setRestrictionOp(ctx, database.RestrictCredential, input)
}

func (s *Server) getCredentialSecret(ctx context.Context, input *IDPathInput) (*SecretMaterialResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	material, err := s.store.UpstreamCredentialMaterial(ctx, id)
	if err != nil {
		return nil, err
	}
	return &SecretMaterialResponse{Body: SecretMaterialBody{Material: material}}, nil
}

func (s *Server) getCredentialQualification(ctx context.Context, input *IDPathInput) (*CredentialQualificationResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	qualification, err := s.store.UpstreamAccessQualification(ctx, id)
	if err != nil {
		return nil, err
	}
	if qualification.RequestProfiles == nil {
		qualification.RequestProfiles = []database.RequestProfileReference{}
	}
	if qualification.Gaps == nil {
		qualification.Gaps = []database.UpstreamAccessGap{}
	}
	return &CredentialQualificationResponse{Body: qualification}, nil
}

func (s *Server) replaceCredential(ctx context.Context, input *ReplaceCredentialInput) (*CreatedIDResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	refs := make([]database.CredentialReference, len(input.Body.References))
	for i, ref := range input.Body.References {
		refs[i] = database.CredentialReference{
			ProfileID:   ref.RequestProfileID,
			ConditionID: ref.ConditionID,
			Objects:     ref.Baseline,
		}
	}
	var newID int64
	result, err := s.applyChangeTargets(ctx, func() error {
		var err error
		newID, err = s.store.CreateUpstreamCredentialAndReplace(ctx, id, input.Body.Credential.declaration(), refs)
		return err
	}, func() []gateway.PublicationTarget {
		targets := make([]gateway.PublicationTarget, 0, len(refs)+1)
		targets = append(targets, credentialTarget("credential", newID, input.Body.Credential.CatalogPreviews))
		for _, ref := range refs {
			targets = append(targets, gateway.PublicationTarget{Kind: "profile", ID: ref.ProfileID})
		}
		return targets
	})
	if err != nil {
		return nil, err
	}
	return &CreatedIDResponse{Body: CreatedIDBody{
		ID:     strconv.FormatInt(newID, 10),
		Result: result,
	}}, nil
}

func (s *Server) listGatewayKeys(ctx context.Context, _ *struct{}) (*GatewayKeysListResponse, error) {
	ids, err := s.store.InitializedResourceIDs(ctx, "gateway-keys")
	if err != nil {
		return nil, err
	}
	items := make([]database.GatewayKey, 0, len(ids))
	for _, id := range ids {
		item, err := s.store.GetGatewayKey(ctx, id)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return &GatewayKeysListResponse{Body: GatewayKeysListBody{Items: items}}, nil
}

func (s *Server) createGatewayKey(ctx context.Context, input *CreateGatewayKeyInput) (*GatewayKeyCreatedResponse, error) {
	var id int64
	var material string
	result, err := s.applyChange(ctx, func() error {
		var err error
		id, material, err = s.store.CreateGatewayKey(ctx, input.Body)
		return err
	}, gateway.PublicationTarget{Kind: string(database.RestrictKey)})
	if err != nil {
		return nil, err
	}
	return &GatewayKeyCreatedResponse{Body: GatewayKeyCreatedBody{
		ID:       strconv.FormatInt(id, 10),
		Material: material,
		Result:   result,
	}}, nil
}

func (s *Server) getGatewayKey(ctx context.Context, input *IDPathInput) (*GatewayKeyDetailResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	item, marks, err := s.store.GetGatewayKeyForEdit(ctx, id)
	if err != nil {
		return nil, err
	}
	return &GatewayKeyDetailResponse{Body: GatewayKeyDetailBody{
		Item:  item,
		Marks: marks,
	}}, nil
}

func (s *Server) updateGatewayKey(ctx context.Context, input *UpdateGatewayKeyInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	change := database.GatewayKeyEdit{DisplayName: input.Body.DisplayName}
	if field := input.Body.RequestProfileID; field != nil {
		value, err := parseID(field.Value)
		if err != nil {
			return nil, err
		}
		change.RequestProfileID = &database.FieldEdit[int64]{Baseline: field.Baseline, Value: value}
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.UpdateGatewayKey(ctx, id, change)
	}, gateway.PublicationTarget{Kind: string(database.RestrictKey), ID: id})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func (s *Server) deleteGatewayKey(ctx context.Context, input *IDPathInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	state, err := s.runtime.DeleteTarget(ctx, database.Restriction{Kind: database.RestrictKey, ID: id})
	s.logConfigChange(ctx, state, err)
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: saved(state)}}, nil
}

func (s *Server) setGatewayKeyState(ctx context.Context, input *RestrictionStateInput) (*RestrictionStateResponse, error) {
	return s.setRestrictionOp(ctx, database.RestrictKey, input)
}

func (s *Server) getGatewayKeySecret(ctx context.Context, input *IDPathInput) (*SecretMaterialResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	material, err := s.store.GatewayKeyMaterial(ctx, id)
	if err != nil {
		return nil, err
	}
	return &SecretMaterialResponse{Body: SecretMaterialBody{Material: material}}, nil
}

func (s *Server) createMinimalAccess(ctx context.Context, input *MinimalAccessInput) (*MinimalAccessCreatedResponse, error) {
	var ids database.MinimalAccessIDs
	var material string
	result, err := s.applyChangeTargets(ctx, func() error {
		var err error
		ids, material, err = s.store.CreateMinimalAccess(ctx, database.NewMinimalAccess{
			Upstream: input.Body.Upstream,
			Credential: database.NewMinimalAccessCredential{
				DisplayName:      input.Body.Credential.DisplayName,
				Labels:           input.Body.Credential.Labels,
				Authentication:   input.Body.Credential.Authentication,
				Material:         input.Body.Credential.Material,
				ModelAccess:      input.Body.Credential.ModelAccess,
				CatalogPreviews:  input.Body.Credential.CatalogPreviews,
				PolicyBindings:   input.Body.Credential.PolicyBindings,
				ConcurrencyLimit: input.Body.Credential.ConcurrencyLimit,
				Weight:           input.Body.Credential.Weight,
				Priority:         input.Body.Credential.Priority,
			},
			RequestProfileDisplayName: input.Body.RequestProfileDisplayName,
			GatewayKeyDisplayName:     input.Body.GatewayKeyDisplayName,
			NativePassthroughMode:     input.Body.NativePassthroughMode,
		})
		return err
	}, func() []gateway.PublicationTarget {
		return []gateway.PublicationTarget{credentialTarget("minimal_access", ids.UpstreamCredentialID, input.Body.Credential.CatalogPreviews)}
	})
	if err != nil {
		return nil, err
	}
	return &MinimalAccessCreatedResponse{Body: MinimalAccessCreatedBody{
		UpstreamID:       strconv.FormatInt(ids.UpstreamID, 10),
		CredentialID:     strconv.FormatInt(ids.UpstreamCredentialID, 10),
		RequestProfileID: strconv.FormatInt(ids.RequestProfileID, 10),
		GatewayKeyID:     strconv.FormatInt(ids.GatewayKeyID, 10),
		Material:         material,
		Result:           result,
	}}, nil
}

func parseLabelRenameRequest(dimension, from, to string) (database.LabelRename, error) {
	rename := database.LabelRename{Source: from, Target: to}
	switch dimension {
	case "upstream":
		rename.Scope = database.RenameUpstreamLabels
	case "credential":
		rename.Scope = database.RenameCredentialLabels
	case "both":
		rename.Scope = database.RenameUpstreamLabels | database.RenameCredentialLabels
	default:
		return database.LabelRename{}, errInvalidInput
	}
	return rename, nil
}

func (s *Server) previewLabelRename(ctx context.Context, input *LabelRenamePreviewInput) (*LabelRenamePreviewResponse, error) {
	rename, err := parseLabelRenameRequest(input.Body.Dimension, input.Body.From, input.Body.To)
	if err != nil {
		return nil, err
	}
	preview, err := s.store.PreviewLabelRename(ctx, rename)
	if err != nil {
		return nil, err
	}
	locations := make([]LabelRenameLocation, 0, len(preview.Uses))
	for _, usage := range preview.Uses {
		loc := LabelRenameLocation{
			Dimension: usage.Dimension,
			ID:        strconv.FormatInt(usage.ID, 10),
			Condition: usage.Condition,
		}
		if usage.Condition {
			loc.RequestProfileID = strconv.FormatInt(usage.ProfileID, 10)
		}
		locations = append(locations, loc)
	}
	return &LabelRenamePreviewResponse{Body: LabelRenamePreviewBody{
		ScopeBaseline: preview.Baseline,
		Locations:     locations,
	}}, nil
}

func (s *Server) renameLabels(ctx context.Context, input *LabelRenameInput) (*ResultResponse, error) {
	rename, err := parseLabelRenameRequest(input.Body.Dimension, input.Body.From, input.Body.To)
	if err != nil {
		return nil, err
	}
	var targets []gateway.PublicationTarget
	result, err := s.applyChangeTargets(ctx, func() error {
		locations, err := s.store.RenameTargetLabelWithUses(ctx, rename, input.Body.Baseline)
		for _, location := range locations {
			target := gateway.PublicationTarget{Kind: string(location.Dimension), ID: location.ID}
			if location.Condition {
				target = gateway.PublicationTarget{Kind: "profile", ID: location.ProfileID}
			}
			targets = append(targets, target)
		}
		return err
	}, func() []gateway.PublicationTarget { return targets })
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}
