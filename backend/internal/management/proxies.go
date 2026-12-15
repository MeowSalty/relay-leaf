package management

import (
	"net/http"
	"strconv"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

func (s *Server) serveProxies(w http.ResponseWriter, req *http.Request, path []string) response {
	ctx := req.Context()
	if len(path) == 1 {
		switch req.Method {
		case http.MethodGet:
			items, err := s.store.ListOutboundProxies(ctx)
			return readResult(map[string]any{"items": items}, err)
		case http.MethodPost:
			var input database.OutboundProxyInput
			if err := decode(w, req, &input); err != nil {
				return response{err: err}
			}
			values := make(map[string]any)
			return s.edited(ctx, http.StatusCreated, values, func() error {
				id, err := s.store.CreateOutboundProxy(ctx, input)
				values["id"] = strconv.FormatInt(id, 10)
				return err
			}, gateway.PublicationTarget{Kind: "proxy"})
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
			item, marks, refs, err := s.store.GetOutboundProxyForEdit(ctx, id)
			return readResult(map[string]any{"item": item, "marks": marks, "references": refs}, err)
		case http.MethodPatch:
			var edit database.OutboundProxyEdit
			if err := decode(w, req, &edit); err != nil {
				return response{err: err}
			}
			return s.edited(ctx, http.StatusOK, nil, func() error {
				return s.store.UpdateOutboundProxy(ctx, id, edit)
			}, gateway.PublicationTarget{Kind: "proxy", ID: id})
		case http.MethodDelete:
			return s.edited(ctx, http.StatusOK, nil, func() error {
				return s.store.DeleteOutboundProxy(ctx, id)
			}, gateway.PublicationTarget{Kind: "proxy", ID: id})
		}
	}
	if len(path) == 3 && path[2] == "secret" && req.Method == http.MethodGet {
		password, err := s.store.GetOutboundProxySecret(ctx, id)
		return readResult(map[string]string{"password": password}, err)
	}
	return response{err: errUnknownRoute}
}
