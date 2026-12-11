package management

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/policy"
)

const Prefix = "/api/admin/v1"

const (
	sessionCookie   = "relay_leaf_admin"
	sessionLifetime = 12 * time.Hour
	maxAdminBody    = 2 << 20
	maxSessions     = 1024
)

var errJSON = errors.New("invalid JSON request")

type Server struct {
	store         *database.Store
	runtime       *gateway.Runtime
	gate          sync.RWMutex
	sessions      map[string]database.AdminAuthorization
	passwordSlots chan struct{}
}

func New(store *database.Store, runtime *gateway.Runtime) *Server {
	return &Server{store: store, runtime: runtime, sessions: make(map[string]database.AdminAuthorization), passwordSlots: make(chan struct{}, 2)}
}

type operationResult struct {
	Persistence string             `json:"persistence"`
	Application gateway.ApplyState `json:"application"`
}

func saved(state gateway.ApplyState) operationResult {
	return operationResult{Persistence: "saved", Application: state}
}

type response struct {
	status    int
	value     any
	err       error
	protected bool
	fallback  any
}

func readResult(value any, err error) response {
	return response{status: http.StatusOK, value: value, err: err, protected: true}
}

func writeResult(status int, value any, err error) response {
	return response{status: status, value: value, err: err}
}

type sessionView struct {
	Account database.AdminAccount `json:"account"`
	Expires time.Time             `json:"expires_at"`
}

func (s *Server) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	ctx, cancel := context.WithTimeout(req.Context(), 30*time.Second)
	defer cancel()
	req = req.WithContext(ctx)
	path := strings.TrimPrefix(req.URL.Path, Prefix)
	if !validOrigin(req) {
		writeJSON(w, http.StatusForbidden, problemBody{Error: problem{Code: "forbidden", Message: "request origin is not permitted"}})
		return
	}
	if path == "/session" && req.Method == http.MethodPost {
		s.login(w, req)
		return
	}
	if path == "/session" && req.Method == http.MethodDelete {
		s.logout(w, req)
		return
	}
	s.gate.RLock()
	defer s.gate.RUnlock()
	var auth database.AdminAuthorization
	if cookie, err := req.Cookie(sessionCookie); err == nil {
		auth = s.sessions[cookie.Value]
	}
	if auth.AccountID == "" || !time.Now().Before(auth.Expires) {
		if path == "/status" && req.Method == http.MethodGet {
			state, err := s.store.InitializationStatus(ctx)
			respond(w, readResult(map[string]any{"initialization": state}, err))
			return
		}
		respond(w, response{err: database.ErrAdminAuthentication})
		return
	}
	authorized := database.WithAdminAuthorization(ctx, auth)
	result := s.dispatch(w, req.WithContext(authorized), path, auth)
	if result.err != nil || !result.protected {
		respond(w, result)
		return
	}
	// A read may have completed while a different administrator revoked this
	// session. Recheck under the DB transaction lock at the response boundary.
	encoded, err := json.Marshal(result.value)
	if err != nil {
		respond(w, response{err: err})
		return
	}
	if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(result.status)
		return nil
	}); err != nil {
		if result.fallback != nil {
			writeJSON(w, result.status, result.fallback)
		} else {
			respond(w, response{err: err})
		}
		return
	}
	_, _ = w.Write(encoded)
}

func validOrigin(req *http.Request) bool {
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		return true
	}
	if req.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	origin := req.Header.Get("Origin")
	if origin == "" {
		return true
	}
	value, err := url.Parse(origin)
	if err != nil || value.User != nil || value.Path != "" || value.RawQuery != "" || value.Fragment != "" {
		return false
	}
	if !strings.EqualFold(value.Host, req.Host) {
		return false
	}
	return value.Scheme == "https" || (value.Scheme == "http" && req.TLS == nil)
}

func (s *Server) login(w http.ResponseWriter, req *http.Request) {
	var input struct{ Username, Password string }
	if err := decode(w, req, &input); err != nil {
		respond(w, response{err: err})
		return
	}
	if !s.takePasswordSlot(req.Context()) {
		respond(w, response{err: req.Context().Err()})
		return
	}
	password := []byte(input.Password)
	defer clear(password)
	_, auth, err := s.store.AuthenticateAdmin(req.Context(), input.Username, password, time.Now().Add(sessionLifetime))
	s.releasePasswordSlot()
	if err != nil {
		if errors.Is(err, database.ErrDatabaseUninitialized) {
			err = database.ErrAdminAuthentication
		}
		respond(w, response{err: err})
		return
	}
	s.gate.Lock()
	defer s.gate.Unlock()
	for token, current := range s.sessions {
		if !time.Now().Before(current.Expires) {
			delete(s.sessions, token)
		}
	}
	if len(s.sessions) >= maxSessions {
		respond(w, response{err: errors.New("session capacity exceeded")})
		return
	}
	if err := s.store.DeliverAdmin(req.Context(), auth, func(account database.AdminAccount) error {
		token := rand.Text()
		s.sessions[token] = auth
		setSessionCookie(w, req, token, auth.Expires)
		writeJSON(w, http.StatusOK, sessionView{Account: account, Expires: auth.Expires})
		return nil
	}); err != nil {
		respond(w, response{err: err})
	}
}

func (s *Server) logout(w http.ResponseWriter, req *http.Request) {
	s.gate.Lock()
	defer s.gate.Unlock()
	if cookie, err := req.Cookie(sessionCookie); err == nil {
		delete(s.sessions, cookie.Value)
	}
	setSessionCookie(w, req, "", time.Time{})
	w.WriteHeader(http.StatusNoContent)
}

func setSessionCookie(w http.ResponseWriter, req *http.Request, token string, expires time.Time) {
	secure := true
	if req.TLS == nil {
		host := req.Host
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}
		address := net.ParseIP(strings.Trim(host, "[]"))
		secure = !strings.EqualFold(host, "localhost") && (address == nil || !address.IsLoopback())
	}
	cookie := &http.Cookie{Name: sessionCookie, Path: Prefix, Value: token, Expires: expires, HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode}
	if token == "" {
		cookie.MaxAge = -1
	}
	http.SetCookie(w, cookie)
}

func (s *Server) takePasswordSlot(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case s.passwordSlots <- struct{}{}:
		return true
	}
}

func (s *Server) releasePasswordSlot() { <-s.passwordSlots }

func decode(w http.ResponseWriter, req *http.Request, value any) error {
	format, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || format != "application/json" {
		return errJSON
	}
	reader := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxAdminBody))
	reader.DisallowUnknownFields()
	if err := reader.Decode(value); err != nil {
		return errJSON
	}
	if err := reader.Decode(new(any)); err != io.EOF {
		return errJSON
	}
	return nil
}

type problemBody struct {
	Error problem `json:"error"`
}

type problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Field   string `json:"field,omitempty"`
}

var errUnknownRoute = errors.New("management operation does not exist")

func respond(w http.ResponseWriter, result response) {
	if result.err == nil {
		writeJSON(w, result.status, result.value)
		return
	}
	status, code, message := http.StatusServiceUnavailable, "unavailable", "current result cannot be verified"
	var details any
	var inUse *database.RequestProfileInUseError
	var policyInUse *database.PolicyInUse
	var policyFailure *policy.Error
	var catalogInput *database.CatalogInputError
	var catalogFailure *catalog.UpstreamFailure
	var field string
	switch err := result.err; {
	case errors.Is(err, database.ErrAdminAuthentication):
		status, code, message = 401, "authentication_required", err.Error()
	case errors.Is(err, database.ErrEditBaseline):
		status, code, message = 409, "edit_baseline", err.Error()
	case errors.Is(err, database.ErrCommitOutcomeUnknown):
		status, code, message = 409, "commit_unknown", "database commit outcome is unknown"
	case errors.Is(err, database.ErrCatalogChanged):
		status, code, message = 409, "conflict", err.Error()
	case errors.As(err, &catalogInput):
		status, code, message = http.StatusBadRequest, "invalid_input", catalogInput.Message
		field = catalogInput.Field
		details = map[string]string{"reason": catalogInput.Reason}
	case errors.As(err, &catalogFailure):
		status, code, message = http.StatusBadGateway, "catalog_fetch_failed", catalogFailure.Error()
		switch catalogFailure.Kind {
		case catalog.UpstreamTimeout:
			status = http.StatusGatewayTimeout
		case catalog.UpstreamCanceled:
			status = http.StatusRequestTimeout
		}
		details = struct {
			Kind           catalog.UpstreamFailureKind `json:"kind"`
			UpstreamStatus int                         `json:"upstream_status,omitempty"`
		}{catalogFailure.Kind, catalogFailure.UpstreamStatus}
	case errors.Is(err, database.ErrIncompatibleSchema):
		status, code, message = http.StatusServiceUnavailable, "incompatible_database", err.Error()
	case errors.As(err, &inUse):
		status, code, message = 409, "conflict", "request profile is referenced by gateway keys"
		details = map[string]any{"gateway_key_ids": stringsOfIDs(inUse.GatewayKeyIDs)}
	case errors.As(err, &policyInUse):
		status, code, message = 409, "conflict", policyInUse.Error()
		details = map[string]any{"upstream_ids": stringsOfIDs(policyInUse.Upstreams), "credential_ids": stringsOfIDs(policyInUse.Credentials),
			"request_profile_ids": stringsOfIDs(policyInUse.RequestProfiles)}
	case errors.As(err, &policyFailure):
		writeJSON(w, http.StatusBadRequest, problemBody{Error: problem{Code: "invalid_input", Message: policyFailure.Message,
			Line: policyFailure.Line, Column: policyFailure.Column}})
		return
	case errors.Is(err, database.ErrAdminUsernameTaken), errors.Is(err, database.ErrLastAdminAccount), errors.Is(err, database.ErrCommitRejected), errors.Is(err, database.ErrModelNameTaken), errors.Is(err, database.ErrLabelRenameTargetInUse):
		status, code, message = 409, "conflict", err.Error()
	case errors.Is(err, errJSON), errors.Is(err, errInvalidInput), errors.Is(err, database.ErrInvalidUpstream), errors.Is(err, database.ErrInvalidUpstreamCredential),
		errors.Is(err, database.ErrInvalidRequestProfile), errors.Is(err, database.ErrInvalidGatewayKey), errors.Is(err, database.ErrAdminInvalidInput),
		errors.Is(err, database.ErrInvalidLabelRename), errors.Is(err, database.ErrInvalidRestriction), errors.Is(err, database.ErrMinimalAccessMissingEndpoint), errors.Is(err, database.ErrModelInvalid), errors.Is(err, database.ErrInvalidPolicy), errors.Is(err, database.ErrInvalidObservationRange):
		status, code, message = 400, "invalid_input", err.Error()
	case errors.Is(err, errUnknownRoute), errors.Is(err, database.ErrUpstreamNotFound), errors.Is(err, database.ErrUpstreamCredentialNotFound),
		errors.Is(err, database.ErrGatewayKeyNotFound), errors.Is(err, database.ErrRequestProfileNotFound), errors.Is(err, database.ErrAdminAccountMissing), errors.Is(err, database.ErrTargetConditionNotFound), errors.Is(err, database.ErrModelMissing), errors.Is(err, database.ErrPolicyNotFound):
		status, code, message = 404, "not_found", err.Error()
	}
	var accessInput *database.UpstreamAccessInputError
	if status == http.StatusBadRequest && errors.As(result.err, &accessInput) {
		field = accessInput.Field
	}
	writeJSON(w, status, problemBody{Error: problem{Code: code, Message: message, Details: details, Field: field}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
