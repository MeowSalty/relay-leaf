package management

import (
	"context"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

// ProxiesListBody is the response body for GET /proxies.
type ProxiesListBody struct {
	Items []database.OutboundProxySummary `json:"items"`
}

// ProxiesListResponse wraps ProxiesListBody for Huma registration.
type ProxiesListResponse struct {
	Body ProxiesListBody
}

// CreateProxyInput wraps database.OutboundProxyInput for POST /proxies.
type CreateProxyInput struct {
	Body database.OutboundProxyInput
}

// ProxyDetailBody is the response body for GET /proxies/{id}.
type ProxyDetailBody struct {
	Item       database.OutboundProxy            `json:"item"`
	Marks      database.OutboundProxyEditMarks   `json:"marks"`
	References []database.OutboundProxyReference `json:"references"`
}

// ProxyDetailResponse wraps ProxyDetailBody for Huma registration.
type ProxyDetailResponse struct {
	Body ProxyDetailBody
}

// UpdateProxyInput combines path `{id}` with database.OutboundProxyEdit for PATCH /proxies/{id}.
type UpdateProxyInput struct {
	ID   string `path:"id"`
	Body database.OutboundProxyEdit
}

func (s *Server) registerProxyRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "listProxies",
		Method:      http.MethodGet,
		Path:        "/proxies",
		Summary:     "List configured outbound proxies",
		Tags:        []string{"Proxies"},
	}, routeOption{access: accessTokenRead, protected: true}, s.listProxies)

	registerOp(s, huma.Operation{
		OperationID:   "createProxy",
		Method:        http.MethodPost,
		Path:          "/proxies",
		Summary:       "Create an outbound proxy",
		Tags:          []string{"Proxies"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite}, s.createProxy)

	registerOp(s, huma.Operation{
		OperationID: "getProxy",
		Method:      http.MethodGet,
		Path:        "/proxies/{id}",
		Summary:     "Get an outbound proxy with edit marks and upstream references",
		Tags:        []string{"Proxies"},
	}, routeOption{access: accessTokenRead, protected: true}, s.getProxy)

	registerOp(s, huma.Operation{
		OperationID: "updateProxy",
		Method:      http.MethodPatch,
		Path:        "/proxies/{id}",
		Summary:     "Update an outbound proxy",
		Tags:        []string{"Proxies"},
	}, routeOption{access: accessTokenConfigWrite}, s.updateProxy)

	registerOp(s, huma.Operation{
		OperationID: "deleteProxy",
		Method:      http.MethodDelete,
		Path:        "/proxies/{id}",
		Summary:     "Delete an outbound proxy",
		Tags:        []string{"Proxies"},
	}, routeOption{access: accessTokenConfigWrite}, s.deleteProxy)

	registerOp(s, huma.Operation{
		OperationID: "getProxySecret",
		Method:      http.MethodGet,
		Path:        "/proxies/{id}/secret",
		Summary:     "Reveal password secret for an outbound proxy",
		Tags:        []string{"Proxies"},
	}, routeOption{access: accessSessionOnly, protected: true}, s.getProxySecret)
}

func (s *Server) listProxies(ctx context.Context, _ *struct{}) (*ProxiesListResponse, error) {
	items, err := s.store.ListOutboundProxies(ctx)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []database.OutboundProxySummary{}
	}
	return &ProxiesListResponse{Body: ProxiesListBody{Items: items}}, nil
}

func (s *Server) createProxy(ctx context.Context, input *CreateProxyInput) (*CreatedIDResponse, error) {
	var id int64
	result, err := s.applyChange(ctx, func() error {
		var err error
		id, err = s.store.CreateOutboundProxy(ctx, input.Body)
		return err
	}, gateway.PublicationTarget{Kind: "proxy"})
	if err != nil {
		return nil, err
	}
	return &CreatedIDResponse{Body: CreatedIDBody{
		ID:     strconv.FormatInt(id, 10),
		Result: result,
	}}, nil
}

func (s *Server) getProxy(ctx context.Context, input *IDPathInput) (*ProxyDetailResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	item, marks, refs, err := s.store.GetOutboundProxyForEdit(ctx, id)
	if err != nil {
		return nil, err
	}
	if refs == nil {
		refs = []database.OutboundProxyReference{}
	}
	return &ProxyDetailResponse{Body: ProxyDetailBody{
		Item:       item,
		Marks:      marks,
		References: refs,
	}}, nil
}

func (s *Server) updateProxy(ctx context.Context, input *UpdateProxyInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.UpdateOutboundProxy(ctx, id, input.Body)
	}, gateway.PublicationTarget{Kind: "proxy", ID: id})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func (s *Server) deleteProxy(ctx context.Context, input *IDPathInput) (*ResultResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	result, err := s.applyChange(ctx, func() error {
		return s.store.DeleteOutboundProxy(ctx, id)
	}, gateway.PublicationTarget{Kind: "proxy", ID: id})
	if err != nil {
		return nil, err
	}
	return &ResultResponse{Body: ResultBody{Result: result}}, nil
}

func (s *Server) getProxySecret(ctx context.Context, input *IDPathInput) (*SecretPasswordResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	password, err := s.store.GetOutboundProxySecret(ctx, id)
	if err != nil {
		return nil, err
	}
	return &SecretPasswordResponse{Body: SecretPasswordBody{Password: password}}, nil
}
