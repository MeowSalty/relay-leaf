package management

import (
	"context"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

// PolicyListBody is the response body for GET /policies.
type PolicyListBody struct {
	Items []database.PolicySummary `json:"items"`
}

// PolicyListResponse is the Huma response for GET /policies.
type PolicyListResponse struct {
	Body PolicyListBody
}

// CreatePolicyInput is the Huma input for POST /policies.
type CreatePolicyInput struct {
	Body database.PolicyInput
}

// PolicyEditMarks holds optimistic concurrency edit marks for a policy.
type PolicyEditMarks struct {
	DisplayName database.EditMark `json:"display_name"`
	Source      database.EditMark `json:"source"`
}

// PolicyReferenceView describes a policy binding reference enriched with runtime activity.
type PolicyReferenceView struct {
	database.PolicyReference
	RuntimeActive bool `json:"runtime_active"`
}

// PolicyDetailBody is the response body for GET /policies/{id}.
type PolicyDetailBody struct {
	Item       database.PolicySource `json:"item"`
	Marks      PolicyEditMarks       `json:"marks"`
	References []PolicyReferenceView `json:"references"`
}

// PolicyDetailResponse is the Huma response for GET /policies/{id}.
type PolicyDetailResponse struct {
	Body PolicyDetailBody
}

// PatchPolicyInput is the Huma input for PATCH /policies/{id}.
type PatchPolicyInput struct {
	ID   string `path:"id"`
	Body database.PolicyEdit
}

func (s *Server) registerPolicyRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "listPolicies",
		Method:      http.MethodGet,
		Path:        "/policies",
		Summary:     "List Starlark policies",
		Tags:        []string{"Policies"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listPolicies)

	registerOp(s, huma.Operation{
		OperationID:   "createPolicy",
		Method:        http.MethodPost,
		Path:          "/policies",
		Summary:       "Create a Starlark policy",
		Tags:          []string{"Policies"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessSessionOnly}, s.createPolicy)

	registerOp(s, huma.Operation{
		OperationID: "getPolicy",
		Method:      http.MethodGet,
		Path:        "/policies/{id}",
		Summary:     "Get a Starlark policy, its edit marks, and references",
		Tags:        []string{"Policies"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getPolicy)

	registerOp(s, huma.Operation{
		OperationID: "updatePolicy",
		Method:      http.MethodPatch,
		Path:        "/policies/{id}",
		Summary:     "Update a Starlark policy",
		Tags:        []string{"Policies"},
	}, routeOption{access: accessSessionOnly}, s.updatePolicy)

	registerOp(s, huma.Operation{
		OperationID: "deletePolicy",
		Method:      http.MethodDelete,
		Path:        "/policies/{id}",
		Summary:     "Delete a Starlark policy",
		Tags:        []string{"Policies"},
	}, routeOption{access: accessSessionOnly}, s.deletePolicy)
}

func (s *Server) listPolicies(ctx context.Context, _ *struct{}) (*PolicyListResponse, error) {
	items, err := s.store.ListPolicies(ctx)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []database.PolicySummary{}
	}
	return &PolicyListResponse{Body: PolicyListBody{Items: items}}, nil
}

func (s *Server) createPolicy(ctx context.Context, input *CreatePolicyInput) (*CreatedIDResponse, error) {
	var createdID int64
	result, err := s.applyChange(ctx, func() error {
		id, err := s.store.CreatePolicy(ctx, input.Body)
		createdID = id
		return err
	}, gateway.PublicationTarget{Kind: "policy"})
	if err != nil {
		return nil, err
	}
	return &CreatedIDResponse{Body: CreatedIDBody{
		ID:     strconv.FormatInt(createdID, 10),
		Result: result,
	}}, nil
}

func (s *Server) getPolicy(ctx context.Context, input *IDPathInput) (*PolicyDetailResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	item, marks, refs, err := s.store.GetPolicy(ctx, id)
	if err != nil {
		return nil, err
	}
	active := s.runtime.ActivePolicyReferences(id)
	views := make([]PolicyReferenceView, len(refs))
	for i, ref := range refs {
		ownerID, _ := strconv.ParseInt(ref.OwnerID, 10, 64)
		views[i] = PolicyReferenceView{
			PolicyReference: ref,
			RuntimeActive:   active[gateway.PolicyRuntimeRef{OwnerKind: ref.OwnerKind, OwnerID: ownerID}],
		}
	}
	return &PolicyDetailResponse{Body: PolicyDetailBody{
		Item: item,
		Marks: PolicyEditMarks{
			DisplayName: marks["display_name"],
			Source:      marks["source"],
		},
		References: views,
	}}, nil
}

func (s *Server) updatePolicy(ctx context.Context, input *PatchPolicyInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.UpdatePolicy(ctx, id, input.Body)
	}, gateway.PublicationTarget{Kind: "policy", ID: id})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func (s *Server) deletePolicy(ctx context.Context, input *IDPathInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.DeletePolicy(ctx, id)
	}, gateway.PublicationTarget{Kind: "policy", ID: id})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}
