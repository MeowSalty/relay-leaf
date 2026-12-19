package management

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/policy"
)

const Prefix = "/api/admin/v1"

const (
	sessionCookie   = "relay_leaf_admin"
	sessionLifetime = 12 * time.Hour
	maxAdminBody    = 2 << 20
	maxSessions     = 1024
)

var (
	errJSON            = errors.New("invalid JSON request")
	errSessionCapacity = errors.New("session capacity exceeded")
)

type Server struct {
	store         *database.Store
	runtime       *gateway.Runtime
	logMu         sync.RWMutex
	logger        *slog.Logger
	logController *logging.Controller
	metaMu        sync.RWMutex
	buildVersion  string
	buildCommit   string
	buildDate     string
	envLocks      map[string]string
	gate          sync.RWMutex
	sessions      map[string]database.AdminAuthorization
	tokenTouchMu  sync.Mutex
	tokenLastUsed map[int64]time.Time
	passwordSlots chan struct{}
}

func New(store *database.Store, runtime *gateway.Runtime) *Server {
	return &Server{
		store:         store,
		runtime:       runtime,
		logger:        logging.Discard(),
		buildVersion:  "dev",
		buildCommit:   "none",
		buildDate:     "unknown",
		envLocks:      make(map[string]string),
		sessions:      make(map[string]database.AdminAuthorization),
		tokenLastUsed: make(map[int64]time.Time),
		passwordSlots: make(chan struct{}, 2),
	}
}

func (s *Server) SetLogger(logger *slog.Logger) {
	scoped := logging.Ensure(logger).With("component", "management")
	s.logMu.Lock()
	s.logger = scoped
	s.logMu.Unlock()
}

func (s *Server) SetLogController(ctrl *logging.Controller) {
	s.logMu.Lock()
	s.logController = ctrl
	s.logMu.Unlock()
}

func (s *Server) getLogController() *logging.Controller {
	s.logMu.RLock()
	ctrl := s.logController
	s.logMu.RUnlock()
	return ctrl
}

func (s *Server) SetBuildInfo(version, commit, date string) {
	s.metaMu.Lock()
	if version != "" {
		s.buildVersion = version
	}
	if commit != "" {
		s.buildCommit = commit
	}
	if date != "" {
		s.buildDate = date
	}
	s.metaMu.Unlock()
}

func (s *Server) buildInfo() (version, commit, date string) {
	s.metaMu.RLock()
	version, commit, date = s.buildVersion, s.buildCommit, s.buildDate
	s.metaMu.RUnlock()
	return version, commit, date
}

func (s *Server) SetEnvLocks(locks map[string]string) {
	copied := make(map[string]string, len(locks))
	for k, v := range locks {
		copied[k] = v
	}
	s.metaMu.Lock()
	s.envLocks = copied
	s.metaMu.Unlock()
}

func (s *Server) envLocksSnapshot() map[string]string {
	s.metaMu.RLock()
	copied := make(map[string]string, len(s.envLocks))
	for k, v := range s.envLocks {
		copied[k] = v
	}
	s.metaMu.RUnlock()
	return copied
}

// ActiveSessionCount sweeps expired password sessions and returns the count of
// currently active sessions. Must not be called while s.gate is held.
func (s *Server) ActiveSessionCount(now time.Time) int {
	if now.IsZero() {
		now = time.Now()
	}
	s.gate.Lock()
	defer s.gate.Unlock()
	for token, current := range s.sessions {
		if !now.Before(current.Expires) {
			delete(s.sessions, token)
		}
	}
	return len(s.sessions)
}

// activeSessionCountReadLocked counts non-expired sessions when the caller
// already holds s.gate.RLock() (cookie-authenticated requests).
func (s *Server) activeSessionCountReadLocked(now time.Time) int {
	if now.IsZero() {
		now = time.Now()
	}
	count := 0
	for _, current := range s.sessions {
		if now.Before(current.Expires) {
			count++
		}
	}
	return count
}

func (s *Server) baseLogger() *slog.Logger {
	s.logMu.RLock()
	l := s.logger
	s.logMu.RUnlock()
	return logging.Ensure(l)
}

type auditMetaKey struct{}

type auditMeta struct {
	accountID string
	authKind  string
	tokenID   string
	method    string
	path      string
}

func withAuditMeta(ctx context.Context, meta auditMeta) context.Context {
	return context.WithValue(ctx, auditMetaKey{}, meta)
}

func auditMetaFromContext(ctx context.Context) auditMeta {
	if ctx == nil {
		return auditMeta{}
	}
	meta, _ := ctx.Value(auditMetaKey{}).(auditMeta)
	return meta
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
	start := time.Now()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	baseCtx := req.Context()
	requestID := logging.RequestIDFromContext(baseCtx)
	if requestID == "" {
		requestID = rand.Text()
		baseCtx = logging.WithRequestID(baseCtx, requestID)
	}
	reqLogger := s.baseLogger().With("request_id", requestID)
	baseCtx = logging.WithLogger(baseCtx, reqLogger)

	ctx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
	defer cancel()
	req = req.WithContext(ctx)

	var (
		status    int
		accountID string
		authKind  string
		tokenID   string
		errorCode string
	)
	defer func() {
		if recovered := recover(); recovered != nil {
			panic(recovered)
		}
		attrs := make([]slog.Attr, 0, 8)
		attrs = append(attrs,
			slog.String("method", req.Method),
			slog.String("path", req.URL.Path),
			slog.Int("status", status),
		)
		if accountID != "" {
			attrs = append(attrs, slog.String("account_id", accountID))
		}
		if authKind != "" {
			attrs = append(attrs, slog.String("auth_kind", authKind))
		}
		if tokenID != "" {
			attrs = append(attrs, slog.String("token_id", tokenID))
		}
		if errorCode != "" {
			attrs = append(attrs, slog.String("error_code", errorCode))
		}
		attrs = append(attrs, slog.Int64("duration_ms", time.Since(start).Milliseconds()))

		level := slog.LevelInfo
		switch {
		case status >= 500:
			level = slog.LevelError
		case status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusConflict:
			level = slog.LevelWarn
		}
		reqLogger.LogAttrs(ctx, level, "management.request.completed", attrs...)
	}()

	path := strings.TrimPrefix(req.URL.Path, Prefix)
	var auth database.AdminAuthorization
	if rawBearer, hasAuthHeader, bearerOK := extractBearerToken(req); hasAuthHeader {
		authKind = "token"
		if !bearerOK {
			reqLogger.Warn("management.auth.token_failed",
				"reason", "invalid_header",
				"remote_addr", req.RemoteAddr,
			)
			status, errorCode = respond(w, req, response{err: database.ErrAdminAuthentication})
			return
		}
		_, _, tokenAuth, err := s.store.AuthenticateAdminToken(ctx, rawBearer)
		if err != nil {
			reason := "internal_error"
			if errors.Is(err, database.ErrDatabaseUninitialized) {
				reason = "database_uninitialized"
				err = database.ErrAdminAuthentication
			} else if errors.Is(err, database.ErrAdminAuthentication) {
				reason = "invalid_token"
			}
			if errors.Is(err, database.ErrAdminAuthentication) {
				reqLogger.Warn("management.auth.token_failed",
					"reason", reason,
					"remote_addr", req.RemoteAddr,
				)
			}
			status, errorCode = respond(w, req, response{err: err})
			return
		}
		auth = tokenAuth
		tokenID = strconv.FormatInt(auth.TokenID, 10)
		s.maybeTouchAdminToken(ctx, auth.TokenID, time.Now().UTC())
	} else {
		if !validOrigin(req) {
			reqLogger.Warn("management.auth.origin_rejected",
				"method", req.Method,
				"path", req.URL.Path,
				"remote_addr", req.RemoteAddr,
			)
			status, errorCode = http.StatusForbidden, "forbidden"
			writeJSON(w, status, problemBody{Error: problem{Code: errorCode, Message: "request origin is not permitted"}})
			return
		}
		if path == "/session" && req.Method == http.MethodPost {
			authKind = "session"
			status, accountID, errorCode = s.login(w, req)
			return
		}
		if path == "/session" && req.Method == http.MethodDelete {
			authKind = "session"
			status, accountID = http.StatusNoContent, s.logout(w, req)
			return
		}
		s.gate.RLock()
		defer s.gate.RUnlock()
		if cookie, err := req.Cookie(sessionCookie); err == nil {
			auth = s.sessions[cookie.Value]
		}
		if auth.AccountID == "" || !time.Now().Before(auth.Expires) {
			if path == "/status" && req.Method == http.MethodGet {
				state, err := s.store.InitializationStatus(ctx)
				status, errorCode = respond(w, req, readResult(map[string]any{"initialization": state}, err))
				return
			}
			status, errorCode = respond(w, req, response{err: database.ErrAdminAuthentication})
			return
		}
		authKind = "session"
	}
	accountID = auth.AccountID
	if !allowAdminRequest(auth, req.Method, path) {
		if !auth.IsToken() {
			if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error { return nil }); err != nil {
				status, errorCode = respond(w, req, response{err: err})
				return
			}
		}
		status, errorCode = respond(w, req, response{err: errForbidden})
		return
	}
	authorized := database.WithAdminAuthorization(ctx, auth)
	authorized = withAuditMeta(authorized, auditMeta{
		accountID: auth.AccountID,
		authKind:  authKind,
		tokenID:   tokenID,
		method:    req.Method,
		path:      req.URL.Path,
	})
	result := s.dispatch(w, req.WithContext(authorized), path, auth)
	if result.err != nil || !result.protected {
		status, errorCode = respond(w, req, result)
		return
	}
	// A read may have completed while a different administrator revoked this
	// session or token. Recheck under the DB transaction lock at the response boundary.
	encoded, err := json.Marshal(result.value)
	if err != nil {
		status, errorCode = respond(w, req, response{err: err})
		return
	}
	if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(result.status)
		return nil
	}); err != nil {
		if errors.Is(err, database.ErrAdminAuthentication) {
			attrs := []any{
				"account_id", auth.AccountID,
				"auth_kind", authKind,
				"path", req.URL.Path,
			}
			if tokenID != "" {
				attrs = append(attrs, "token_id", tokenID)
			}
			reqLogger.Warn("management.auth.revoked_at_delivery", attrs...)
		}
		if result.fallback != nil {
			if !errors.Is(err, database.ErrAdminAuthentication) {
				reqLogger.Error("management.internal_error",
					"method", req.Method,
					"path", req.URL.Path,
					"err", logging.SanitizeError(err),
				)
			}
			writeJSON(w, result.status, result.fallback)
			status = result.status
		} else {
			status, errorCode = respond(w, req, response{err: err})
		}
		return
	}
	status = result.status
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

func (s *Server) login(w http.ResponseWriter, req *http.Request) (int, string, string) {
	logger := logging.FromContext(req.Context())
	var input struct{ Username, Password string }
	if err := decode(w, req, &input); err != nil {
		logger.Warn("management.auth.login_failed",
			"reason", "invalid_request",
			"remote_addr", req.RemoteAddr,
		)
		status, code := respond(w, req, response{err: err})
		return status, "", code
	}
	if !s.takePasswordSlot(req.Context()) {
		logger.Warn("management.auth.login_failed",
			"reason", "context_canceled",
			"remote_addr", req.RemoteAddr,
		)
		status, code := respond(w, req, response{err: req.Context().Err()})
		return status, "", code
	}
	password := []byte(input.Password)
	defer clear(password)
	ttl := sessionLifetime
	if s.runtime != nil {
		if sec := s.runtime.SystemSettings().Lifetimes.AdminSessionTTLSec; sec > 0 {
			ttl = time.Duration(sec) * time.Second
		}
	}
	_, auth, err := s.store.AuthenticateAdmin(req.Context(), input.Username, password, time.Now().Add(ttl))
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
			"remote_addr", req.RemoteAddr,
		)
		status, code := respond(w, req, response{err: err})
		return status, "", code
	}
	s.gate.Lock()
	defer s.gate.Unlock()
	for token, current := range s.sessions {
		if !time.Now().Before(current.Expires) {
			delete(s.sessions, token)
		}
	}
	if len(s.sessions) >= maxSessions {
		logger.Warn("management.auth.session_capacity_exceeded",
			"account_id", auth.AccountID,
			"remote_addr", req.RemoteAddr,
			"max_sessions", maxSessions,
		)
		status, code := respond(w, req, response{err: errSessionCapacity})
		return status, "", code
	}
	if err := s.store.DeliverAdmin(req.Context(), auth, func(account database.AdminAccount) error {
		token := rand.Text()
		s.sessions[token] = auth
		setSessionCookie(w, req, token, auth.Expires)
		writeJSON(w, http.StatusOK, sessionView{Account: account, Expires: auth.Expires})
		return nil
	}); err != nil {
		reason := "delivery_failed"
		if errors.Is(err, database.ErrAdminAuthentication) {
			reason = "revoked_before_delivery"
		}
		logger.Warn("management.auth.login_failed",
			"reason", reason,
			"remote_addr", req.RemoteAddr,
		)
		status, code := respond(w, req, response{err: err})
		return status, "", code
	}
	logger.Info("management.auth.login_succeeded",
		"account_id", auth.AccountID,
	)
	return http.StatusOK, auth.AccountID, ""
}

func (s *Server) logout(w http.ResponseWriter, req *http.Request) string {
	var accountID string
	s.gate.Lock()
	if cookie, err := req.Cookie(sessionCookie); err == nil {
		if auth, ok := s.sessions[cookie.Value]; ok {
			if auth.AccountID != "" && time.Now().Before(auth.Expires) {
				accountID = auth.AccountID
			}
			delete(s.sessions, cookie.Value)
		}
	}
	s.gate.Unlock()
	setSessionCookie(w, req, "", time.Time{})
	w.WriteHeader(http.StatusNoContent)
	logger := logging.FromContext(req.Context())
	if accountID != "" {
		logger.Info("management.auth.logout", "account_id", accountID)
	} else {
		logger.Info("management.auth.logout")
	}
	return accountID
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

var (
	errUnknownRoute = errors.New("management operation does not exist")
	errNotFound     = errors.New("requested resource was not found")
)

func respond(w http.ResponseWriter, req *http.Request, result response) (int, string) {
	if result.err == nil {
		writeJSON(w, result.status, result.value)
		return result.status, ""
	}
	status, code, message := http.StatusServiceUnavailable, "unavailable", "current result cannot be verified"
	var details any
	var inUse *database.RequestProfileInUseError
	var policyInUse *database.PolicyInUse
	var proxyInUse *database.OutboundProxyInUseError
	var policyFailure *policy.Error
	var catalogInput *database.CatalogInputError
	var catalogFailure *catalog.UpstreamFailure
	var envLocked *database.EnvLockedError
	var field string
	switch err := result.err; {
	case errors.Is(err, database.ErrAdminAuthentication):
		status, code, message = 401, "authentication_required", err.Error()
	case errors.Is(err, errForbidden):
		status, code, message = http.StatusForbidden, "forbidden", err.Error()
	case errors.Is(err, database.ErrEditBaseline):
		status, code, message = 409, "edit_baseline", err.Error()
	case errors.Is(err, database.ErrCommitOutcomeUnknown):
		status, code, message = 409, "commit_unknown", "database commit outcome is unknown"
	case errors.Is(err, database.ErrCatalogChanged), errors.Is(err, database.ErrCompactInProgress):
		status, code, message = 409, "conflict", err.Error()
	case errors.As(err, &envLocked):
		status, code, message = http.StatusBadRequest, "invalid_input", envLocked.Error()
		field = envLocked.Field
		details = map[string]string{"reason": "env_locked", "env": envLocked.Env}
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
	case errors.Is(err, errSessionCapacity):
		status, code, message = http.StatusServiceUnavailable, "unavailable", "current result cannot be verified"
	case errors.As(err, &inUse):
		status, code, message = 409, "conflict", "request profile is referenced by gateway keys"
		details = map[string]any{"gateway_key_ids": stringsOfIDs(inUse.GatewayKeyIDs)}
	case errors.As(err, &policyInUse):
		status, code, message = 409, "conflict", policyInUse.Error()
		details = map[string]any{"upstream_ids": stringsOfIDs(policyInUse.Upstreams), "credential_ids": stringsOfIDs(policyInUse.Credentials),
			"request_profile_ids": stringsOfIDs(policyInUse.RequestProfiles)}
	case errors.As(err, &proxyInUse):
		status, code, message = 409, "conflict", proxyInUse.Error()
		details = map[string]any{"upstream_ids": stringsOfIDs(proxyInUse.UpstreamIDs)}
	case errors.As(err, &policyFailure):
		field = inputErrorField(result.err)
		writeJSON(w, http.StatusBadRequest, problemBody{Error: problem{Code: "invalid_input", Message: policyFailure.Message,
			Field: field, Line: policyFailure.Line, Column: policyFailure.Column}})
		return http.StatusBadRequest, "invalid_input"
	case errors.Is(err, database.ErrAdminUsernameTaken), errors.Is(err, database.ErrLastAdminAccount), errors.Is(err, database.ErrCommitRejected), errors.Is(err, database.ErrModelNameTaken), errors.Is(err, database.ErrLabelRenameTargetInUse):
		status, code, message = 409, "conflict", err.Error()
	case errors.Is(err, errJSON), errors.Is(err, errInvalidInput), errors.Is(err, database.ErrInvalidUpstream), errors.Is(err, database.ErrInvalidOutboundProxy), errors.Is(err, database.ErrInvalidUpstreamCredential),
		errors.Is(err, database.ErrInvalidRequestProfile), errors.Is(err, database.ErrInvalidGatewayKey), errors.Is(err, database.ErrAdminInvalidInput),
		errors.Is(err, database.ErrInvalidLabelRename), errors.Is(err, database.ErrInvalidRestriction), errors.Is(err, database.ErrMinimalAccessMissingEndpoint), errors.Is(err, database.ErrModelInvalid), errors.Is(err, database.ErrInvalidPolicy), errors.Is(err, database.ErrInvalidObservationRange),
		errors.Is(err, database.ErrInvalidSystemSettings), errors.Is(err, database.ErrCompactUnsupported):
		status, code, message = 400, "invalid_input", err.Error()
	case errors.Is(err, errUnknownRoute), errors.Is(err, errNotFound), errors.Is(err, database.ErrUpstreamNotFound), errors.Is(err, database.ErrOutboundProxyNotFound), errors.Is(err, database.ErrUpstreamCredentialNotFound),
		errors.Is(err, database.ErrGatewayKeyNotFound), errors.Is(err, database.ErrRequestProfileNotFound), errors.Is(err, database.ErrAdminAccountMissing), errors.Is(err, database.ErrAdminTokenMissing), errors.Is(err, database.ErrTargetConditionNotFound), errors.Is(err, database.ErrModelMissing), errors.Is(err, database.ErrPolicyNotFound):
		status, code, message = 404, "not_found", err.Error()
	default:
		logging.FromContext(req.Context()).Error("management.internal_error",
			"method", req.Method,
			"path", req.URL.Path,
			"err", logging.SanitizeError(err),
		)
	}
	if status == http.StatusBadRequest && field == "" {
		field = inputErrorField(result.err)
	}
	writeJSON(w, status, problemBody{Error: problem{Code: code, Message: message, Details: details, Field: field}})
	return status, code
}

func inputErrorField(err error) string {
	var accessInput *database.UpstreamAccessInputError
	if errors.As(err, &accessInput) {
		return accessInput.Field
	}
	var fieldInput *database.FieldInputError
	if errors.As(err, &fieldInput) {
		return fieldInput.Field
	}
	return ""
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
