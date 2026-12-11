package management

import (
	"net/http"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"strconv"
)

func (s *Server) serveModels(w http.ResponseWriter, req *http.Request, path []string) response {
	ctx := req.Context()
	values := make(map[string]any)
	target := gateway.PublicationTarget{Kind: "models"}
	if len(path) == 1 {
		switch req.Method {
		case http.MethodGet:
			items, err := s.store.PublicModels(ctx)
			return readResult(map[string]any{"items": items}, err)
		case http.MethodPost:
			var input database.NewPublicModel
			if err := decode(w, req, &input); err != nil {
				return response{err: err}
			}
			return s.edited(ctx, http.StatusCreated, values, func() error {
				id, err := s.store.CreatePublicModel(ctx, input)
				values["id"] = strconv.FormatInt(id, 10)
				return err
			}, target)
		}
		return response{err: errUnknownRoute}
	}
	id, err := parseID(path[1])
	if err != nil {
		return response{err: err}
	}
	if len(path) == 2 {
		switch req.Method {
		case http.MethodGet:
			item, marks, err := s.store.PublicModel(ctx, id)
			return readResult(map[string]any{"item": item, "marks": marks}, err)
		case http.MethodPatch:
			var edit database.ModelEdit
			if err := decode(w, req, &edit); err != nil {
				return response{err: err}
			}
			return s.edited(ctx, http.StatusOK, nil, func() error { return s.store.UpdatePublicModel(ctx, id, edit) }, target)
		case http.MethodDelete:
			return s.edited(ctx, http.StatusOK, nil, func() error { return s.store.DeletePublicModel(ctx, id) }, target)
		}
		return response{err: errUnknownRoute}
	}
	if path[2] != "rules" {
		return response{err: errUnknownRoute}
	}
	if len(path) == 3 && req.Method == http.MethodPost {
		var rule database.NewModelRule
		if err := decode(w, req, &rule); err != nil {
			return response{err: err}
		}
		return s.edited(ctx, http.StatusCreated, values, func() error {
			ruleID, err := s.store.AddModelRule(ctx, id, rule)
			values["id"] = strconv.FormatInt(ruleID, 10)
			return err
		}, target)
	}
	if len(path) != 4 {
		return response{err: errUnknownRoute}
	}
	ruleID, err := parseID(path[3])
	if err != nil {
		return response{err: err}
	}
	switch req.Method {
	case http.MethodDelete:
		return s.edited(ctx, http.StatusOK, nil, func() error { return s.store.EditModelRule(ctx, id, ruleID, nil) }, target)
	case http.MethodPatch:
		var edit database.ModelRuleEdit
		if err := decode(w, req, &edit); err != nil {
			return response{err: err}
		}
		return s.edited(ctx, http.StatusOK, nil, func() error { return s.store.EditModelRule(ctx, id, ruleID, &edit) }, target)
	}
	return response{err: errUnknownRoute}
}
