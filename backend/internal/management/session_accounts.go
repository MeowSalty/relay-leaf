package management

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

// SessionView represents an active administrator password session.
type SessionView struct {
	Account database.AdminAccount `json:"account"`
	Expires time.Time             `json:"expires_at"`
}

type SessionResponse struct {
	Body SessionView
}

type SessionLoginBody struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type SessionLoginInput struct {
	Body SessionLoginBody
}

type ChangePasswordBody struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
	RevokeTokens    bool   `json:"revoke_tokens,omitempty"`
}

type ChangePasswordInput struct {
	Body ChangePasswordBody
}

type StatusBody struct {
	Initialization database.InitializationState `json:"initialization"`
	Publication    string                       `json:"publication,omitempty" enum:"unavailable,not_configured,pending,ready"`
}

type StatusResponse struct {
	Body StatusBody
}

type AccountListBody struct {
	Items []database.AdminAccount `json:"items"`
}

type AccountListResponse struct {
	Body AccountListBody
}

type CreateAccountBody struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type CreateAccountInput struct {
	Body CreateAccountBody
}

type AccountStateBody struct {
	Enabled *bool `json:"enabled" nullable:"false"`
}

type AccountStateInput struct {
	ID   string `path:"id"`
	Body AccountStateBody
}

func (s *Server) registerSessionAccountRoutes() {
	registerOp(s, huma.Operation{
		OperationID: "createSession",
		Method:      http.MethodPost,
		Path:        "/session",
		Summary:     "Sign in with administrator credentials",
		Tags:        []string{"Session"},
	}, routeOption{access: accessPublic}, s.createSession)

	registerOp(s, huma.Operation{
		OperationID:   "deleteSession",
		Method:        http.MethodDelete,
		Path:          "/session",
		Summary:       "Sign out of the current administrator session",
		Tags:          []string{"Session"},
		DefaultStatus: http.StatusNoContent,
	}, routeOption{access: accessPublic}, s.deleteSession)

	registerOp(s, huma.Operation{
		OperationID: "getSession",
		Method:      http.MethodGet,
		Path:        "/session",
		Summary:     "Inspect the current administrator password session",
		Tags:        []string{"Session"},
	}, routeOption{access: accessSessionOnly}, s.getSession)

	registerOp(s, huma.Operation{
		OperationID: "changeSessionPassword",
		Method:      http.MethodPost,
		Path:        "/session/password",
		Summary:     "Change the current administrator password",
		Tags:        []string{"Session"},
	}, routeOption{access: accessSessionOnly}, s.changeSessionPassword)

	registerOp(s, huma.Operation{
		OperationID: "getStatus",
		Method:      http.MethodGet,
		Path:        "/status",
		Summary:     "Inspect initialization and runtime publication status",
		Tags:        []string{"Session"},
	}, routeOption{access: accessStatusDual, protected: true}, s.getStatus)

	registerOp(s, huma.Operation{
		OperationID: "listAccounts",
		Method:      http.MethodGet,
		Path:        "/accounts",
		Summary:     "List administrator accounts",
		Tags:        []string{"Accounts"},
	}, routeOption{access: accessSessionOnly, protected: true}, s.listAccounts)

	registerOp(s, huma.Operation{
		OperationID:   "createAccount",
		Method:        http.MethodPost,
		Path:          "/accounts",
		Summary:       "Create a new administrator account",
		Tags:          []string{"Accounts"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessSessionOnly}, s.createAccount)

	registerOp(s, huma.Operation{
		OperationID: "setAccountState",
		Method:      http.MethodPost,
		Path:        "/accounts/{id}/state",
		Summary:     "Enable or disable an administrator account",
		Tags:        []string{"Accounts"},
	}, routeOption{access: accessSessionOnly}, s.setAccountState)
}

func (s *Server) createSession(ctx context.Context, input *SessionLoginInput) (*SessionResponse, error) {
	req := rawRequestFromContext(ctx)
	w := rawResponseFromContext(ctx)
	logger := logging.FromContext(ctx)
	remoteAddr := ""
	if req != nil {
		remoteAddr = req.RemoteAddr
	}

	if !s.takePasswordSlot(ctx) {
		logger.Warn("management.auth.login_failed",
			"reason", "context_canceled",
			"remote_addr", remoteAddr,
		)
		return nil, ctx.Err()
	}
	password := []byte(input.Body.Password)
	defer clear(password)
	ttl := sessionLifetime
	if s.runtime != nil {
		if sec := s.runtime.SystemSettings().Lifetimes.AdminSessionTTLSec; sec > 0 {
			ttl = time.Duration(sec) * time.Second
		}
	}
	_, auth, err := s.store.AuthenticateAdmin(ctx, input.Body.Username, password, time.Now().Add(ttl))
	s.releasePasswordSlot()
	if err != nil {
		reason := "internal_error"
		if errors.Is(err, database.ErrDatabaseUninitialized) {
			reason = "database_uninitialized"
			err = database.ErrAdminAuthentication
		} else if errors.Is(err, database.ErrAdminAuthentication) {
			reason = "invalid_credentials"
		}
		logger.Warn("management.auth.login_failed",
			"reason", reason,
			"remote_addr", remoteAddr,
		)
		return nil, err
	}

	s.gate.Lock()
	defer s.gate.Unlock()
	now := time.Now()
	for token, current := range s.sessions {
		if !now.Before(current.Expires) {
			delete(s.sessions, token)
		}
	}
	if len(s.sessions) >= maxSessions {
		logger.Warn("management.auth.session_capacity_exceeded",
			"account_id", auth.AccountID,
			"remote_addr", remoteAddr,
			"max_sessions", maxSessions,
		)
		return nil, errSessionCapacity
	}
	// Deliver atomically under DeliverAdmin's DB transaction lock so session
	// creation and response start are ordered against concurrent recovery/disable.
	if err := s.store.DeliverAdmin(ctx, auth, func(account database.AdminAccount) error {
		token := rand.Text()
		s.sessions[token] = auth
		setSessionCookie(w, req, token, auth.Expires)
		writeJSON(w, http.StatusOK, SessionView{Account: account, Expires: auth.Expires})
		return nil
	}); err != nil {
		reason := "delivery_failed"
		if errors.Is(err, database.ErrAdminAuthentication) {
			reason = "revoked_before_delivery"
		}
		logger.Warn("management.auth.login_failed",
			"reason", reason,
			"remote_addr", remoteAddr,
		)
		return nil, err
	}
	if outcome := outcomeFromContext(ctx); outcome != nil {
		outcome.accountID = auth.AccountID
	}
	logger.Info("management.auth.login_succeeded",
		"account_id", auth.AccountID,
	)
	return nil, nil
}

func (s *Server) deleteSession(ctx context.Context, _ *struct{}) (*EmptyBodyResponse, error) {
	req := rawRequestFromContext(ctx)
	w := rawResponseFromContext(ctx)
	var accountID string
	s.gate.Lock()
	if req != nil {
		if cookie, err := req.Cookie(sessionCookie); err == nil {
			if auth, ok := s.sessions[cookie.Value]; ok {
				if auth.AccountID != "" && time.Now().Before(auth.Expires) {
					accountID = auth.AccountID
				}
				delete(s.sessions, cookie.Value)
			}
		}
	}
	s.gate.Unlock()
	setSessionCookie(w, req, "", time.Time{})
	logger := logging.FromContext(ctx)
	if accountID != "" {
		if outcome := outcomeFromContext(ctx); outcome != nil {
			outcome.accountID = accountID
		}
		logger.Info("management.auth.logout", "account_id", accountID)
	} else {
		logger.Info("management.auth.logout")
	}
	return &EmptyBodyResponse{}, nil
}

func (s *Server) getSession(ctx context.Context, _ *struct{}) (*SessionResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	w := rawResponseFromContext(ctx)
	// Single DeliverAdmin under DB lock both reads the current AdminAccount and
	// orders response delivery against concurrent revocation/recovery.
	if err := s.store.DeliverAdmin(ctx, auth, func(account database.AdminAccount) error {
		writeJSON(w, http.StatusOK, SessionView{Account: account, Expires: auth.Expires})
		return nil
	}); err != nil {
		if errors.Is(err, database.ErrAdminAuthentication) {
			logRevokedAtDelivery(ctx, auth, outcomeFromContext(ctx), rawRequestFromContext(ctx))
		}
		return nil, err
	}
	return nil, nil
}

func (s *Server) changeSessionPassword(ctx context.Context, input *ChangePasswordInput) (*ResultResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	if !s.takePasswordSlot(ctx) {
		return nil, ctx.Err()
	}
	defer s.releasePasswordSlot()
	current, next := []byte(input.Body.CurrentPassword), []byte(input.Body.NewPassword)
	defer clear(current)
	defer clear(next)
	if err := s.store.ChangeAdminPasswordWithOptions(ctx, auth, current, next, input.Body.RevokeTokens); err != nil {
		return nil, err
	}
	logging.FromContext(ctx).Info("management.account.password_changed",
		"account_id", auth.AccountID,
		"revoke_tokens", input.Body.RevokeTokens,
	)
	return &ResultResponse{Body: ResultBody{Result: saved(gateway.NotApplicable)}}, nil
}

func (s *Server) getStatus(ctx context.Context, _ *struct{}) (*StatusResponse, error) {
	if _, isAuthed := adminAuthFromContext(ctx); !isAuthed {
		state, err := s.store.InitializationStatus(ctx)
		if err != nil {
			return nil, err
		}
		return &StatusResponse{Body: StatusBody{Initialization: state}}, nil
	}
	state, hasProfiles, err := s.store.ConfigurationStatus(ctx)
	if err != nil {
		return nil, err
	}
	publication := "unavailable"
	if state == database.Initialized && !hasProfiles {
		publication = "not_configured"
	} else {
		for _, profile := range s.runtime.Publication() {
			if profile.Active {
				publication = "ready"
				break
			}
			publication = "pending"
		}
	}
	return &StatusResponse{Body: StatusBody{
		Initialization: state,
		Publication:    publication,
	}}, nil
}

func (s *Server) listAccounts(ctx context.Context, _ *struct{}) (*AccountListResponse, error) {
	accounts, err := s.store.AdminAccounts(ctx)
	if err != nil {
		return nil, err
	}
	if accounts == nil {
		accounts = []database.AdminAccount{}
	}
	return &AccountListResponse{Body: AccountListBody{Items: accounts}}, nil
}

func (s *Server) createAccount(ctx context.Context, input *CreateAccountInput) (*CreatedIDResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	if !s.takePasswordSlot(ctx) {
		return nil, ctx.Err()
	}
	defer s.releasePasswordSlot()
	password := []byte(input.Body.Password)
	defer clear(password)
	id, err := s.store.CreateAdmin(ctx, input.Body.Username, password)
	if err != nil {
		return nil, err
	}
	logging.FromContext(ctx).Info("management.account.created",
		"account_id", auth.AccountID,
		"target_account_id", id,
	)
	return &CreatedIDResponse{Body: CreatedIDBody{
		ID:     id,
		Result: saved(gateway.NotApplicable),
	}}, nil
}

func (s *Server) setAccountState(ctx context.Context, input *AccountStateInput) (*ResultResponse, error) {
	auth, _ := adminAuthFromContext(ctx)
	if input.Body.Enabled == nil {
		return nil, errInvalidInput
	}
	if err := s.store.SetAdminEnabled(ctx, input.ID, *input.Body.Enabled); err != nil {
		return nil, err
	}
	logging.FromContext(ctx).Info("management.account.state_changed",
		"account_id", auth.AccountID,
		"target_account_id", input.ID,
		"enabled", *input.Body.Enabled,
	)
	return &ResultResponse{Body: ResultBody{Result: saved(gateway.NotApplicable)}}, nil
}
