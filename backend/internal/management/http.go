package management

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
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
	errInvalidInput    = errors.New("invalid management input")
	errUnknownRoute    = errors.New("management operation does not exist")
	errNotFound        = errors.New("requested resource was not found")
)

var kinds = map[string]database.RestrictionKind{
	"gateway-keys": database.RestrictKey,
	"credentials":  database.RestrictCredential,
	"upstreams":    database.RestrictUpstream,
}

type Server struct {
	store         *database.Store
	runtime       *gateway.Runtime
	mux           *http.ServeMux
	api           huma.API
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
	s := &Server{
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
	s.initHuma()
	return s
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

	outcome := &requestOutcome{}
	ctx = context.WithValue(ctx, requestOutcomeKey{}, outcome)
	req = req.WithContext(ctx)

	defer func() {
		if recovered := recover(); recovered != nil {
			panic(recovered)
		}
		attrs := make([]slog.Attr, 0, 8)
		attrs = append(attrs,
			slog.String("method", req.Method),
			slog.String("path", req.URL.Path),
			slog.Int("status", outcome.status),
		)
		if outcome.accountID != "" {
			attrs = append(attrs, slog.String("account_id", outcome.accountID))
		}
		if outcome.authKind != "" {
			attrs = append(attrs, slog.String("auth_kind", outcome.authKind))
		}
		if outcome.tokenID != "" {
			attrs = append(attrs, slog.String("token_id", outcome.tokenID))
		}
		if outcome.errorCode != "" {
			attrs = append(attrs, slog.String("error_code", outcome.errorCode))
		}
		attrs = append(attrs, slog.Int64("duration_ms", time.Since(start).Milliseconds()))

		level := slog.LevelInfo
		switch {
		case outcome.status >= 500:
			level = slog.LevelError
		case outcome.status == http.StatusUnauthorized || outcome.status == http.StatusForbidden || outcome.status == http.StatusConflict:
			level = slog.LevelWarn
		}
		reqLogger.LogAttrs(ctx, level, "management.request.completed", attrs...)
	}()

	guard := newMuxGuardWriter(w, outcome)
	s.mux.ServeHTTP(guard, req)
	if !outcome.handled {
		allow := ""
		if guard.status == http.StatusMethodNotAllowed {
			allow = guard.allow
		}
		s.handleUnmatchedOrMethodNotAllowed(w, req, allow)
	}
}

func (s *Server) logConfigChange(ctx context.Context, state gateway.ApplyState, err error) {
	logger := logging.FromContext(ctx)
	meta := auditMetaFromContext(ctx)
	attrs := []any{
		"account_id", meta.accountID,
		"method", meta.method,
		"path", meta.path,
	}
	if meta.authKind != "" {
		attrs = append(attrs, "auth_kind", meta.authKind)
	}
	if meta.tokenID != "" {
		attrs = append(attrs, "token_id", meta.tokenID)
	}
	if err != nil {
		if errors.Is(err, database.ErrCommitOutcomeUnknown) {
			logger.Warn("management.config.commit_unknown", attrs...)
		}
		return
	}
	attrs = append(attrs, "apply_state", string(state))
	logger.Info("management.config.changed", attrs...)
}

func (s *Server) applyChange(ctx context.Context, edit func() error, targets ...gateway.PublicationTarget) (OperationResult, error) {
	return s.applyChangeTargets(ctx, edit, func() []gateway.PublicationTarget {
		return targets
	})
}

func (s *Server) applyChangeTargets(ctx context.Context, edit func() error, targets func() []gateway.PublicationTarget) (OperationResult, error) {
	state, err := s.runtime.Change(ctx, edit, targets)
	s.logConfigChange(ctx, state, err)
	if err != nil {
		return OperationResult{}, err
	}
	return saved(state), nil
}

func (s *Server) setRestriction(ctx context.Context, kind database.RestrictionKind, id int64, input RestrictionStateRequest) (RestrictionStateBody, error) {
	if input.Enabled == nil || input.Baseline == "" {
		return RestrictionStateBody{}, errInvalidInput
	}
	state, restriction, err := s.runtime.SetRestriction(ctx, database.Restriction{Kind: kind, ID: id, Baseline: input.Baseline}, *input.Enabled, input.Abort)
	s.logConfigChange(ctx, state, err)
	if err != nil {
		return RestrictionStateBody{}, err
	}
	return RestrictionStateBody{Result: saved(state), Restriction: restriction}, nil
}

func (s *Server) setRestrictionOp(ctx context.Context, kind database.RestrictionKind, input *RestrictionStateInput) (*RestrictionStateResponse, error) {
	id, err := parseID(input.ID)
	if err != nil {
		return nil, err
	}
	body, err := s.setRestriction(ctx, kind, id, input.Body)
	if err != nil {
		return nil, err
	}
	return &RestrictionStateResponse{Body: body}, nil
}

func parseID(text string) (int64, error) {
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value <= 0 || strconv.FormatInt(value, 10) != text {
		return 0, errInvalidInput
	}
	return value, nil
}

func stringsOfIDs(ids []int64) []string {
	result := make([]string, len(ids))
	for i, id := range ids {
		result[i] = strconv.FormatInt(id, 10)
	}
	return result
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
	cookie := &http.Cookie{
		Name:     sessionCookie,
		Path:     Prefix,
		Value:    token,
		Expires:  expires,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
	}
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
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(value)
}
