package management

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

const (
	adminTokenTouchInterval   = 60 * time.Second
	maxTrackedAdminTokenTouch = 4096
)

var errForbidden = errors.New("operation is not permitted for this credential")

// AdminTokenListBody is the response body for GET /admin-tokens.
type AdminTokenListBody struct {
	Items []database.AdminToken `json:"items"`
}

// AdminTokenListResponse is the Huma response for GET /admin-tokens.
type AdminTokenListResponse struct {
	Body AdminTokenListBody
}

// CreateAdminTokenBody is the request body for POST /admin-tokens.
type CreateAdminTokenBody struct {
	DisplayName string   `json:"display_name"`
	Scopes      []string `json:"scopes"`
	ExpiresAt   *string  `json:"expires_at" required:"false"`
}

// CreateAdminTokenInput is the Huma input for POST /admin-tokens.
type CreateAdminTokenInput struct {
	Body CreateAdminTokenBody
}

// AdminTokenCreatedBody is the 201 Created response body for POST /admin-tokens.
type AdminTokenCreatedBody struct {
	ID     string              `json:"id"`
	Item   database.AdminToken `json:"item"`
	Token  string              `json:"token"`
	Result OperationResult     `json:"result"`
}

// AdminTokenCreatedResponse is the Huma response for POST /admin-tokens.
type AdminTokenCreatedResponse struct {
	Body AdminTokenCreatedBody
}

// AdminTokenCurrentBody is the response body for GET /admin-tokens/current.
type AdminTokenCurrentBody struct {
	Account database.AdminAccount `json:"account"`
	Token   database.AdminToken   `json:"token"`
}

// AdminTokenCurrentResponse is the Huma response for GET /admin-tokens/current.
type AdminTokenCurrentResponse struct {
	Body AdminTokenCurrentBody
}

// AdminTokenRevokedBody is the response body for POST /admin-tokens/{id}/revoke.
type AdminTokenRevokedBody struct {
	Item   database.AdminToken `json:"item"`
	Result OperationResult     `json:"result"`
}

// AdminTokenRevokedResponse is the Huma response for POST /admin-tokens/{id}/revoke.
type AdminTokenRevokedResponse struct {
	Body AdminTokenRevokedBody
}

func (s *Server) registerAdminTokenRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "listAdminTokens",
		Method:      http.MethodGet,
		Path:        "/admin-tokens",
		Summary:     "List administrator API tokens",
		Tags:        []string{"Admin Tokens"},
	}, routeOption{access: accessSessionOnly, protected: true}, s.listAdminTokens)

	registerOp(s, huma.Operation{
		OperationID:   "createAdminToken",
		Method:        http.MethodPost,
		Path:          "/admin-tokens",
		Summary:       "Create a scoped administrator API token",
		Tags:          []string{"Admin Tokens"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessSessionOnly, protected: true}, s.createAdminToken)

	registerOp(s, huma.Operation{
		OperationID: "getCurrentAdminToken",
		Method:      http.MethodGet,
		Path:        "/admin-tokens/current",
		Summary:     "Inspect the current administrator API token and owning account",
		Tags:        []string{"Admin Tokens"},
	}, routeOption{access: accessTokenOnly}, s.getCurrentAdminToken)

	registerOp(s, huma.Operation{
		OperationID: "deleteAdminToken",
		Method:      http.MethodDelete,
		Path:        "/admin-tokens/{id}",
		Summary:     "Delete an administrator API token",
		Tags:        []string{"Admin Tokens"},
	}, routeOption{access: accessSessionOnly}, s.deleteAdminToken)

	registerNoBodyOp(s, huma.Operation{
		OperationID: "revokeAdminToken",
		Method:      http.MethodPost,
		Path:        "/admin-tokens/{id}/revoke",
		Summary:     "Revoke an administrator API token",
		Tags:        []string{"Admin Tokens"},
	}, routeOption{access: accessSessionOnly}, s.revokeAdminToken)
}

func (s *Server) listAdminTokens(ctx context.Context, _ *struct{}) (*AdminTokenListResponse, error) {
	items, err := s.store.AdminTokens(ctx)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []database.AdminToken{}
	}
	return &AdminTokenListResponse{Body: AdminTokenListBody{Items: items}}, nil
}

func (s *Server) createAdminToken(ctx context.Context, input *CreateAdminTokenInput) (*AdminTokenCreatedResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	var expiresAt *time.Time
	if input.Body.ExpiresAt != nil {
		parsed, err := time.Parse(time.RFC3339Nano, *input.Body.ExpiresAt)
		if err != nil {
			return nil, &database.FieldInputError{
				Field: "expires_at",
				Err:   fmt.Errorf("%w: expires_at must be a valid RFC3339 timestamp", database.ErrAdminInvalidInput),
			}
		}
		utc := parsed.UTC()
		expiresAt = &utc
	}
	item, rawToken, err := s.store.CreateAdminToken(ctx, auth.AccountID, input.Body.DisplayName, input.Body.Scopes, expiresAt)
	if err != nil {
		return nil, err
	}
	logging.FromContext(ctx).Info("management.admin_token.created",
		"account_id", auth.AccountID,
		"token_id", strconv.FormatInt(item.ID, 10),
		"scopes", strings.Join(item.Scopes, ","),
	)
	return &AdminTokenCreatedResponse{Body: AdminTokenCreatedBody{
		ID:     strconv.FormatInt(item.ID, 10),
		Item:   item,
		Token:  rawToken,
		Result: saved(gateway.NotApplicable),
	}}, nil
}

func (s *Server) getCurrentAdminToken(ctx context.Context, _ *struct{}) (*AdminTokenCurrentResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	token, err := s.store.GetAdminToken(ctx, auth.TokenID)
	if err != nil {
		if errors.Is(err, database.ErrAdminTokenMissing) {
			err = database.ErrAdminAuthentication
		}
		return nil, err
	}
	w := rawResponseFromContext(ctx)
	// Single DeliverAdmin under DB lock both reads the current AdminAccount and
	// orders response delivery against concurrent revocation/recovery.
	if err := s.store.DeliverAdmin(ctx, auth, func(account database.AdminAccount) error {
		writeJSON(w, http.StatusOK, AdminTokenCurrentBody{Account: account, Token: token})
		return nil
	}); err != nil {
		if errors.Is(err, database.ErrAdminAuthentication) {
			logRevokedAtDelivery(ctx, auth, outcomeFromContext(ctx), rawRequestFromContext(ctx))
		}
		return nil, err
	}
	return nil, nil
}

func (s *Server) deleteAdminToken(ctx context.Context, input *IDPathInput) (*ResultResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	if err := s.store.DeleteAdminToken(ctx, id); err != nil {
		return nil, err
	}
	s.forgetAdminTokenTouch(id)
	logging.FromContext(ctx).Info("management.admin_token.deleted",
		"account_id", auth.AccountID,
		"token_id", strconv.FormatInt(id, 10),
	)
	return &ResultResponse{Body: ResultBody{Result: saved(gateway.NotApplicable)}}, nil
}

func (s *Server) revokeAdminToken(ctx context.Context, input *IDPathInput) (*AdminTokenRevokedResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	item, err := s.store.RevokeAdminToken(ctx, id)
	if err != nil {
		return nil, err
	}
	s.forgetAdminTokenTouch(id)
	logging.FromContext(ctx).Info("management.admin_token.revoked",
		"account_id", auth.AccountID,
		"token_id", strconv.FormatInt(id, 10),
	)
	return &AdminTokenRevokedResponse{Body: AdminTokenRevokedBody{
		Item:   item,
		Result: saved(gateway.NotApplicable),
	}}, nil
}

// extractBearerToken inspects the Authorization header.
// If any non-whitespace Authorization header is present, hasHeader is true and
// requests must never fall back to session cookies.
func extractBearerToken(req *http.Request) (raw string, hasHeader bool, ok bool) {
	values := req.Header.Values("Authorization")
	if len(values) == 0 {
		return "", false, false
	}
	nonEmpty := false
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			nonEmpty = true
			break
		}
	}
	if !nonEmpty {
		return "", false, false
	}
	if len(values) != 1 {
		return "", true, false
	}
	if strings.ContainsAny(values[0], "\r\n\x00") {
		return "", true, false
	}
	fields := strings.Fields(values[0])
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") || fields[1] == "" {
		return "", true, false
	}
	return fields[1], true, true
}

func (s *Server) maybeTouchAdminToken(ctx context.Context, tokenID int64, now time.Time) {
	if tokenID <= 0 {
		return
	}
	s.tokenTouchMu.Lock()
	if len(s.tokenLastUsed) >= maxTrackedAdminTokenTouch {
		for id, seenAt := range s.tokenLastUsed {
			if now.Sub(seenAt) >= adminTokenTouchInterval {
				delete(s.tokenLastUsed, id)
			}
		}
	}
	last, seen := s.tokenLastUsed[tokenID]
	if seen && now.Sub(last) < adminTokenTouchInterval {
		s.tokenTouchMu.Unlock()
		return
	}
	s.tokenLastUsed[tokenID] = now
	s.tokenTouchMu.Unlock()

	touchCtx, cancel := context.WithTimeout(database.WithoutAdminAuthorization(ctx), 2*time.Second)
	defer cancel()
	if err := s.store.TouchAdminTokenLastUsed(touchCtx, tokenID, now); err != nil {
		s.tokenTouchMu.Lock()
		if current, ok := s.tokenLastUsed[tokenID]; ok && current.Equal(now) {
			if seen {
				s.tokenLastUsed[tokenID] = last
			} else {
				delete(s.tokenLastUsed, tokenID)
			}
		}
		s.tokenTouchMu.Unlock()
		logging.FromContext(ctx).Debug("management.auth.token_touch_failed",
			"token_id", strconv.FormatInt(tokenID, 10),
			"err", logging.SanitizeError(err),
		)
	}
}

func (s *Server) forgetAdminTokenTouch(tokenID int64) {
	s.tokenTouchMu.Lock()
	delete(s.tokenLastUsed, tokenID)
	s.tokenTouchMu.Unlock()
}
