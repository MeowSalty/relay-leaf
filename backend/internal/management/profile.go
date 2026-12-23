package management

import (
	"context"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

// TargetLabelView represents a saved label matcher on a request profile condition.
type TargetLabelView struct {
	Mode   database.TargetLabelMode `json:"mode"`
	Values []string                 `json:"values"`
}

// TargetConditionView represents a target selection condition on a request profile.
type TargetConditionView struct {
	ID         int64                     `json:"id,string"`
	ObjectMode database.TargetObjectMode `json:"object_mode"`
	ObjectIDs  []string                  `json:"object_ids"`
	Labels     *TargetLabelView          `json:"labels"`
}

// TargetRangeView represents allow/exclude conditions for a single target dimension.
type TargetRangeView struct {
	AllowMode database.TargetAllowMode `json:"allow_mode"`
	Allow     []TargetConditionView    `json:"allow"`
	Exclude   []TargetConditionView    `json:"exclude"`
}

// TargetSelectionView represents upstream and credential target selection ranges.
type TargetSelectionView struct {
	Upstream   TargetRangeView `json:"upstream"`
	Credential TargetRangeView `json:"credential"`
}

// TargetConditionInput describes a target selection condition in create or patch requests.
type TargetConditionInput struct {
	ObjectMode database.TargetObjectMode  `json:"object_mode" required:"false"`
	ObjectIDs  []string                   `json:"object_ids" required:"false"`
	Labels     *database.TargetLabelInput `json:"labels" required:"false"`
}

// TargetRangeInput describes allow/exclude conditions for a single target dimension in requests.
type TargetRangeInput struct {
	AllowMode database.TargetAllowMode `json:"allow_mode" required:"false"`
	Allow     []TargetConditionInput   `json:"allow" required:"false"`
	Exclude   []TargetConditionInput   `json:"exclude" required:"false"`
}

// TargetSelectionInput describes upstream and credential target selection ranges in requests.
type TargetSelectionInput struct {
	Upstream   TargetRangeInput `json:"upstream" required:"false"`
	Credential TargetRangeInput `json:"credential" required:"false"`
}

// ProfileView is the serialized representation of a request profile.
type ProfileView struct {
	PolicyBindings        []database.PolicyBinding       `json:"policy_bindings"`
	Routing               database.Routing               `json:"routing"`
	ID                    int64                          `json:"id,string"`
	DisplayName           *string                        `json:"display_name"`
	TargetSelection       TargetSelectionView            `json:"target_selection"`
	NativePassthroughMode database.NativePassthroughMode `json:"native_passthrough_mode"`
}

// ProfilesListBody is the response body for GET /request-profiles.
type ProfilesListBody struct {
	Items []ProfileView `json:"items"`
}

// ProfilesListResponse wraps ProfilesListBody for Huma registration.
type ProfilesListResponse struct {
	Body ProfilesListBody
}

// ProfileDetailBody is the response body for GET /request-profiles/{id}.
type ProfileDetailBody struct {
	Item  ProfileView                      `json:"item"`
	Marks database.RequestProfileEditMarks `json:"marks"`
}

// ProfileDetailResponse wraps ProfileDetailBody for Huma registration.
type ProfileDetailResponse struct {
	Body ProfileDetailBody
}

// ProfileCreateRequest is the request body for POST /request-profiles.
type ProfileCreateRequest struct {
	PolicyBindings        []database.PolicyBinding       `json:"policy_bindings" required:"false"`
	Routing               database.Routing               `json:"routing" required:"false"`
	DisplayName           *string                        `json:"display_name" required:"false"`
	TargetSelection       *TargetSelectionInput          `json:"target_selection" nullable:"false"`
	NativePassthroughMode database.NativePassthroughMode `json:"native_passthrough_mode" required:"false"`
}

// ProfileCreateInput wraps ProfileCreateRequest for Huma registration.
type ProfileCreateInput struct {
	Body ProfileCreateRequest
}

// TargetConditionAdd describes a new condition added during PATCH /request-profiles/{id}.
type TargetConditionAdd struct {
	Dimension database.TargetDimension `json:"dimension"`
	Effect    database.TargetEffect    `json:"effect"`
	Input     TargetConditionInput     `json:"input"`
}

// TargetObjectEdit is the value payload for patching a condition's object membership.
type TargetObjectEdit struct {
	Mode database.TargetObjectMode `json:"mode"`
	IDs  []string                  `json:"ids" required:"false"`
}

// TargetConditionPatch describes field edits to an existing condition on a request profile.
type TargetConditionPatch struct {
	Labels  *database.FieldEdit[*database.TargetLabelInput] `json:"labels" required:"false"`
	Objects *database.FieldEdit[TargetObjectEdit]           `json:"objects" required:"false"`
}

// ProfilePatchRequest is the request body for PATCH /request-profiles/{id}.
type ProfilePatchRequest struct {
	PolicyBindings        *database.FieldEdit[[]database.PolicyBinding]       `json:"policy_bindings" required:"false"`
	Routing               *database.FieldEdit[database.Routing]               `json:"routing" required:"false"`
	DisplayName           *database.FieldEdit[*string]                        `json:"display_name" required:"false"`
	UpstreamAllowMode     *database.FieldEdit[database.TargetAllowMode]       `json:"upstream_allow_mode" required:"false"`
	CredentialAllowMode   *database.FieldEdit[database.TargetAllowMode]       `json:"credential_allow_mode" required:"false"`
	NativePassthroughMode *database.FieldEdit[database.NativePassthroughMode] `json:"native_passthrough_mode" required:"false"`
	AddConditions         []TargetConditionAdd                                `json:"add_conditions" required:"false"`
	EditConditions        map[int64]TargetConditionPatch                      `json:"edit_conditions" required:"false"`
	DeleteConditions      []string                                            `json:"delete_conditions" required:"false"`
}

// ProfilePatchInput combines path `{id}` with ProfilePatchRequest.
type ProfilePatchInput struct {
	ID   string `path:"id"`
	Body ProfilePatchRequest
}

// ProfilePatchBody is the response body for PATCH /request-profiles/{id}.
type ProfilePatchBody struct {
	AddedConditionIDs []string        `json:"added_condition_ids"`
	Result            OperationResult `json:"result"`
}

// ProfilePatchResponse wraps ProfilePatchBody for Huma registration.
type ProfilePatchResponse struct {
	Body ProfilePatchBody
}

func (s *Server) registerProfileRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "listRequestProfiles",
		Method:      http.MethodGet,
		Path:        "/request-profiles",
		Summary:     "List configured request profiles",
		Tags:        []string{"Request Profiles"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listRequestProfiles)

	registerOp(s, huma.Operation{
		OperationID:   "createRequestProfile",
		Method:        http.MethodPost,
		Path:          "/request-profiles",
		Summary:       "Create a request profile",
		Tags:          []string{"Request Profiles"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite}, s.createRequestProfile)

	registerOp(s, huma.Operation{
		OperationID: "getRequestProfile",
		Method:      http.MethodGet,
		Path:        "/request-profiles/{id}",
		Summary:     "Get a request profile with edit marks",
		Tags:        []string{"Request Profiles"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getRequestProfile)

	registerOp(s, huma.Operation{
		OperationID: "updateRequestProfile",
		Method:      http.MethodPatch,
		Path:        "/request-profiles/{id}",
		Summary:     "Update a request profile",
		Tags:        []string{"Request Profiles"},
	}, routeOption{access: accessTokenConfigWrite}, s.updateRequestProfile)

	registerOp(s, huma.Operation{
		OperationID: "deleteRequestProfile",
		Method:      http.MethodDelete,
		Path:        "/request-profiles/{id}",
		Summary:     "Delete a request profile",
		Tags:        []string{"Request Profiles"},
	}, routeOption{access: accessTokenConfigWrite}, s.deleteRequestProfile)
}

func (s *Server) listRequestProfiles(ctx context.Context, _ *struct{}) (*ProfilesListResponse, error) {
	ids, err := s.store.InitializedResourceIDs(ctx, "request-profiles")
	if err != nil {
		return nil, err
	}
	items := make([]ProfileView, 0, len(ids))
	for _, id := range ids {
		profile, err := s.store.GetRequestProfile(ctx, id)
		if err != nil {
			return nil, err
		}
		items = append(items, profileItem(profile))
	}
	return &ProfilesListResponse{Body: ProfilesListBody{Items: items}}, nil
}

func (s *Server) createRequestProfile(ctx context.Context, input *ProfileCreateInput) (*CreatedIDResponse, error) {
	decl, err := buildNewProfile(input.Body)
	if err != nil {
		return nil, err
	}
	var id int64
	result, err := s.applyChange(ctx, func() error {
		var err error
		id, err = s.store.CreateRequestProfile(ctx, decl)
		return err
	}, gateway.PublicationTarget{Kind: "profile"})
	if err != nil {
		return nil, err
	}
	return &CreatedIDResponse{Body: CreatedIDBody{
		ID:     strconv.FormatInt(id, 10),
		Result: result,
	}}, nil
}

func (s *Server) getRequestProfile(ctx context.Context, input *IDPathInput) (*ProfileDetailResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	profile, marks, err := s.store.GetRequestProfileForEdit(ctx, id)
	if err != nil {
		return nil, err
	}
	if marks.Conditions == nil {
		marks.Conditions = map[int64]database.TargetConditionMarks{}
	}
	return &ProfileDetailResponse{Body: ProfileDetailBody{
		Item:  profileItem(profile),
		Marks: marks,
	}}, nil
}

func (s *Server) updateRequestProfile(ctx context.Context, input *ProfilePatchInput) (*ProfilePatchResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	edit, err := buildProfileEdit(input.Body)
	if err != nil {
		return nil, err
	}
	var added []int64
	result, err := s.applyChange(ctx, func() error {
		var err error
		added, err = s.store.UpdateRequestProfile(ctx, id, edit)
		return err
	}, gateway.PublicationTarget{Kind: "profile", ID: id})
	if err != nil {
		return nil, err
	}
	return &ProfilePatchResponse{Body: ProfilePatchBody{
		AddedConditionIDs: stringsOfIDs(added),
		Result:            result,
	}}, nil
}

func (s *Server) deleteRequestProfile(ctx context.Context, input *IDPathInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.DeleteRequestProfile(ctx, id)
	}, gateway.PublicationTarget{Kind: "profile", ID: id})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func idsFromStrings(ids []string) ([]int64, error) {
	if ids == nil {
		return nil, nil
	}
	result := make([]int64, len(ids))
	for i, id := range ids {
		value, err := parseID(id)
		if err != nil {
			return nil, err
		}
		result[i] = value
	}
	return result, nil
}

func (input TargetConditionInput) declaration() (database.TargetConditionInput, error) {
	ids, err := idsFromStrings(input.ObjectIDs)
	return database.TargetConditionInput{ObjectMode: input.ObjectMode, ObjectIDs: ids, Labels: input.Labels}, err
}

func (input TargetRangeInput) declaration() (database.NewTargetRange, error) {
	result := database.NewTargetRange{AllowMode: input.AllowMode}
	for _, entry := range []struct {
		from []TargetConditionInput
		to   *[]database.TargetConditionInput
	}{{input.Allow, &result.Allow}, {input.Exclude, &result.Exclude}} {
		for _, field := range entry.from {
			condition, err := field.declaration()
			if err != nil {
				return database.NewTargetRange{}, err
			}
			*entry.to = append(*entry.to, condition)
		}
	}
	return result, nil
}

func buildNewProfile(input ProfileCreateRequest) (database.NewRequestProfile, error) {
	if input.TargetSelection == nil {
		return database.NewRequestProfile{}, errInvalidInput
	}
	upstream, err := input.TargetSelection.Upstream.declaration()
	if err != nil {
		return database.NewRequestProfile{}, err
	}
	credential, err := input.TargetSelection.Credential.declaration()
	if err != nil {
		return database.NewRequestProfile{}, err
	}
	return database.NewRequestProfile{
		Routing:               input.Routing,
		PolicyBindings:        input.PolicyBindings,
		DisplayName:           input.DisplayName,
		NativePassthroughMode: input.NativePassthroughMode,
		TargetSelection:       &database.NewTargetSelection{Upstream: upstream, Credential: credential},
	}, nil
}

func buildProfileEdit(input ProfilePatchRequest) (database.RequestProfileEdit, error) {
	deleted, err := idsFromStrings(input.DeleteConditions)
	if err != nil {
		return database.RequestProfileEdit{}, err
	}
	result := database.RequestProfileEdit{
		Routing:               input.Routing,
		PolicyBindings:        input.PolicyBindings,
		DisplayName:           input.DisplayName,
		UpstreamAllowMode:     input.UpstreamAllowMode,
		CredentialAllowMode:   input.CredentialAllowMode,
		NativePassthroughMode: input.NativePassthroughMode,
		DeleteConditions:      deleted,
	}
	for _, addition := range input.AddConditions {
		value, err := addition.Input.declaration()
		if err != nil {
			return database.RequestProfileEdit{}, err
		}
		result.AddConditions = append(result.AddConditions, database.NewTargetCondition{
			Dimension: addition.Dimension,
			Effect:    addition.Effect,
			Input:     value,
		})
	}
	result.EditConditions = make(map[int64]database.TargetConditionEdit, len(input.EditConditions))
	for id, edit := range input.EditConditions {
		change := database.TargetConditionEdit{Labels: edit.Labels}
		if edit.Objects != nil {
			ids, err := idsFromStrings(edit.Objects.Value.IDs)
			if err != nil {
				return database.RequestProfileEdit{}, err
			}
			change.Objects = &database.FieldEdit[database.TargetObjectInput]{
				Baseline: edit.Objects.Baseline,
				Value:    database.TargetObjectInput{Mode: edit.Objects.Value.Mode, IDs: ids},
			}
		}
		result.EditConditions[id] = change
	}
	return result, nil
}

func profileItem(profile database.RequestProfile) ProfileView {
	bindings := profile.PolicyBindings
	if bindings == nil {
		bindings = []database.PolicyBinding{}
	}
	return ProfileView{
		PolicyBindings: bindings,
		Routing:        profile.Routing,
		ID:             profile.ID,
		DisplayName:    profile.DisplayName,
		TargetSelection: TargetSelectionView{
			Upstream:   rangeView(profile.TargetSelection.Upstream),
			Credential: rangeView(profile.TargetSelection.Credential),
		},
		NativePassthroughMode: profile.NativePassthroughMode,
	}
}

func rangeView(value database.TargetRange) TargetRangeView {
	result := TargetRangeView{AllowMode: value.AllowMode}
	for _, entry := range []struct {
		from []database.TargetCondition
		to   *[]TargetConditionView
	}{{value.Allow, &result.Allow}, {value.Exclude, &result.Exclude}} {
		*entry.to = make([]TargetConditionView, 0, len(entry.from))
		for _, condition := range entry.from {
			var labels *TargetLabelView
			if condition.Labels != nil {
				values := condition.Labels.Values
				if values == nil {
					values = []string{}
				}
				labels = &TargetLabelView{
					Mode:   condition.Labels.Mode,
					Values: values,
				}
			}
			*entry.to = append(*entry.to, TargetConditionView{
				ID:         condition.ID,
				ObjectMode: condition.ObjectMode,
				ObjectIDs:  stringsOfIDs(condition.ObjectIDs),
				Labels:     labels,
			})
		}
	}
	return result
}
