package management

import (
	"net/http"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"strconv"
)

func (s *Server) servePolicies(w http.ResponseWriter, req *http.Request, path []string) response {
	ctx := req.Context()
	if len(path) == 1 {
		switch req.Method {
		case http.MethodGet:
			items, err := s.store.ListPolicies(ctx)
			return readResult(map[string]any{"items": items}, err)
		case http.MethodPost:
			var input database.PolicyInput
			if err := decode(w, req, &input); err != nil {
				return response{err: err}
			}
			values := make(map[string]any)
			return s.edited(ctx, http.StatusCreated, values, func() error {
				id, err := s.store.CreatePolicy(ctx, input)
				values["id"] = strconv.FormatInt(id, 10)
				return err
			}, gateway.PublicationTarget{Kind: "policy"})
		}
	}
	if len(path) == 2 {
		id, err := parseID(path[1])
		if err != nil {
			return response{err: err}
		}
		switch req.Method {
		case http.MethodGet:
			item, marks, refs, err := s.store.GetPolicy(ctx, id)
			if err != nil {
				return response{err: err}
			}
			active := s.runtime.ActivePolicyReferences(id)
			type policyReferenceView struct {
				database.PolicyReference
				RuntimeActive bool `json:"runtime_active"`
			}
			views := make([]policyReferenceView, len(refs))
			for i, ref := range refs {
				ownerID, _ := strconv.ParseInt(ref.OwnerID, 10, 64)
				views[i] = policyReferenceView{
					PolicyReference: ref,
					RuntimeActive:   active[gateway.PolicyRuntimeRef{OwnerKind: ref.OwnerKind, OwnerID: ownerID}],
				}
			}
			return readResult(map[string]any{"item": item, "marks": marks, "references": views}, nil)
		case http.MethodPatch:
			var edit database.PolicyEdit
			if err := decode(w, req, &edit); err != nil {
				return response{err: err}
			}
			return s.edited(ctx, http.StatusOK, nil, func() error { return s.store.UpdatePolicy(ctx, id, edit) }, gateway.PublicationTarget{Kind: "policy", ID: id})
		case http.MethodDelete:
			return s.edited(ctx, http.StatusOK, nil, func() error { return s.store.DeletePolicy(ctx, id) }, gateway.PublicationTarget{Kind: "policy", ID: id})
		}
	}
	return response{err: errUnknownRoute}
}
