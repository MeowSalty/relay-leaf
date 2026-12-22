package management

import (
	"context"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

// ModelListBody is the response body for GET /models.
type ModelListBody struct {
	Items []database.PublicModel `json:"items"`
}

// ModelListResponse is the Huma response for GET /models.
type ModelListResponse struct {
	Body ModelListBody
}

// CreateModelInput is the Huma input for POST /models.
type CreateModelInput struct {
	Body database.NewPublicModel
}

// ModelDetailBody is the response body for GET /models/{id}.
type ModelDetailBody struct {
	Item  database.PublicModel      `json:"item"`
	Marks database.PublicModelMarks `json:"marks"`
}

// ModelDetailResponse is the Huma response for GET /models/{id}.
type ModelDetailResponse struct {
	Body ModelDetailBody
}

// PatchModelInput is the Huma input for PATCH /models/{id}.
type PatchModelInput struct {
	ID   string `path:"id"`
	Body database.ModelEdit
}

// CreateModelRuleInput is the Huma input for POST /models/{id}/rules.
type CreateModelRuleInput struct {
	ID   string `path:"id"`
	Body database.NewModelRule
}

// ModelRulePathInput holds path parameters for /models/{id}/rules/{rule_id}.
type ModelRulePathInput struct {
	ID     string `path:"id"`
	RuleID string `path:"rule_id"`
}

// PatchModelRuleInput is the Huma input for PATCH /models/{id}/rules/{rule_id}.
type PatchModelRuleInput struct {
	ID     string `path:"id"`
	RuleID string `path:"rule_id"`
	Body   database.ModelRuleEdit
}

func (s *Server) registerModelRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "listModels",
		Method:      http.MethodGet,
		Path:        "/models",
		Summary:     "List public models",
		Tags:        []string{"Models"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listModels)

	registerOp(s, huma.Operation{
		OperationID:   "createModel",
		Method:        http.MethodPost,
		Path:          "/models",
		Summary:       "Create a public model",
		Tags:          []string{"Models"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite}, s.createModel)

	registerOp(s, huma.Operation{
		OperationID: "getModel",
		Method:      http.MethodGet,
		Path:        "/models/{id}",
		Summary:     "Get a public model and its edit marks",
		Tags:        []string{"Models"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getModel)

	registerOp(s, huma.Operation{
		OperationID: "updateModel",
		Method:      http.MethodPatch,
		Path:        "/models/{id}",
		Summary:     "Update a public model",
		Tags:        []string{"Models"},
	}, routeOption{access: accessTokenConfigWrite}, s.updateModel)

	registerOp(s, huma.Operation{
		OperationID: "deleteModel",
		Method:      http.MethodDelete,
		Path:        "/models/{id}",
		Summary:     "Delete a public model",
		Tags:        []string{"Models"},
	}, routeOption{access: accessTokenConfigWrite}, s.deleteModel)

	registerOp(s, huma.Operation{
		OperationID:   "createModelRule",
		Method:        http.MethodPost,
		Path:          "/models/{id}/rules",
		Summary:       "Add a matching rule to a public model",
		Tags:          []string{"Models"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite}, s.createModelRule)

	registerOp(s, huma.Operation{
		OperationID: "updateModelRule",
		Method:      http.MethodPatch,
		Path:        "/models/{id}/rules/{rule_id}",
		Summary:     "Update a public model matching rule",
		Tags:        []string{"Models"},
	}, routeOption{access: accessTokenConfigWrite}, s.updateModelRule)

	registerOp(s, huma.Operation{
		OperationID: "deleteModelRule",
		Method:      http.MethodDelete,
		Path:        "/models/{id}/rules/{rule_id}",
		Summary:     "Delete a public model matching rule",
		Tags:        []string{"Models"},
	}, routeOption{access: accessTokenConfigWrite}, s.deleteModelRule)
}

func (s *Server) listModels(ctx context.Context, _ *struct{}) (*ModelListResponse, error) {
	items, err := s.store.PublicModels(ctx)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []database.PublicModel{}
	}
	return &ModelListResponse{Body: ModelListBody{Items: items}}, nil
}

func (s *Server) createModel(ctx context.Context, input *CreateModelInput) (*CreatedIDResponse, error) {
	var createdID int64
	result, err := s.applyChange(ctx, func() error {
		id, err := s.store.CreatePublicModel(ctx, input.Body)
		createdID = id
		return err
	}, gateway.PublicationTarget{Kind: "models"})
	if err != nil {
		return nil, err
	}
	return &CreatedIDResponse{Body: CreatedIDBody{
		ID:     strconv.FormatInt(createdID, 10),
		Result: result,
	}}, nil
}

func (s *Server) getModel(ctx context.Context, input *IDPathInput) (*ModelDetailResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	item, marks, err := s.store.PublicModel(ctx, id)
	if err != nil {
		return nil, err
	}
	return &ModelDetailResponse{Body: ModelDetailBody{
		Item:  item,
		Marks: marks,
	}}, nil
}

func (s *Server) updateModel(ctx context.Context, input *PatchModelInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.UpdatePublicModel(ctx, id, input.Body)
	}, gateway.PublicationTarget{Kind: "models"})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func (s *Server) deleteModel(ctx context.Context, input *IDPathInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.DeletePublicModel(ctx, id)
	}, gateway.PublicationTarget{Kind: "models"})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func (s *Server) createModelRule(ctx context.Context, input *CreateModelRuleInput) (*CreatedIDResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	var createdRuleID int64
	result, err := s.applyChange(ctx, func() error {
		ruleID, err := s.store.AddModelRule(ctx, id, input.Body)
		createdRuleID = ruleID
		return err
	}, gateway.PublicationTarget{Kind: "models"})
	if err != nil {
		return nil, err
	}
	return &CreatedIDResponse{Body: CreatedIDBody{
		ID:     strconv.FormatInt(createdRuleID, 10),
		Result: result,
	}}, nil
}

func (s *Server) updateModelRule(ctx context.Context, input *PatchModelRuleInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	ruleID, err := parseID(input.RuleID)
	if err != nil {
		return nil, err
	}
	edit := input.Body
	result, err := s.applyChange(ctx, func() error {
		return s.store.EditModelRule(ctx, id, ruleID, &edit)
	}, gateway.PublicationTarget{Kind: "models"})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func (s *Server) deleteModelRule(ctx context.Context, input *ModelRulePathInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	ruleID, err := parseID(input.RuleID)
	if err != nil {
		return nil, err
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.EditModelRule(ctx, id, ruleID, nil)
	}, gateway.PublicationTarget{Kind: "models"})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}
