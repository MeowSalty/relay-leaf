package management

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/logging"
)

const (
	adminTokenTouchInterval    = 60 * time.Second
	maxTrackedAdminTokenTouch  = 4096
)

var errForbidden = errors.New("operation is not permitted for this credential")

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

// allowAdminRequest enforces the management authorization matrix using a
// deny-by-default whitelist for API tokens so newly added routes are never
// accidentally exposed to scoped tokens.
func allowAdminRequest(auth database.AdminAuthorization, method, path string) bool {
	if !auth.IsToken() {
		// Password sessions retain full management access except the token-only self-check.
		return !(method == http.MethodGet && path == "/admin-tokens/current")
	}
	// Any valid API token may check status and inspect its own identity/scopes.
	if method == http.MethodGet && (path == "/status" || path == "/admin-tokens/current") {
		return true
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		return false
	}
	switch method {
	case http.MethodGet:
		if !auth.HasScope(database.AdminTokenScopeRead) {
			return false
		}
		return isTokenReadableRoute(parts)
	case http.MethodPost, http.MethodPatch, http.MethodDelete:
		if method == http.MethodPost && (path == "/upstream-models/filter-preview" || path == "/labels/rename-preview") {
			return auth.HasScope(database.AdminTokenScopeRead)
		}
		if !auth.HasScope(database.AdminTokenScopeConfigWrite) {
			return false
		}
		return isTokenConfigWritableRoute(method, path, parts)
	default:
		return false
	}
}

func isTokenReadableRoute(parts []string) bool {
	switch len(parts) {
	case 1:
		switch parts[0] {
		case "upstreams", "credentials", "request-profiles", "gateway-keys", "proxies",
			"models", "policies", "catalog", "publication", "observations":
			return true
		}
	case 2:
		if parts[1] == "" {
			return false
		}
		switch parts[0] {
		case "upstreams", "credentials", "request-profiles", "gateway-keys", "proxies",
			"models", "policies":
			return true
		case "runtime":
			return parts[1] == "health" || parts[1] == "in-flight"
		case "system":
			return parts[1] == "settings" || parts[1] == "overview"
		case "observations":
			return parts[1] == "stats" || parts[1] == "attempts" || parts[1] == "analytics"
		}
	case 3:
		if parts[1] == "" {
			return false
		}
		switch parts[0] {
		case "upstreams":
			return parts[2] == "credentials"
		case "credentials":
			return parts[2] == "qualification" || parts[2] == "catalog-models" || parts[2] == "catalog-status"
		case "observations":
			return (parts[1] == "attempts" && parts[2] == "stats") || parts[2] == "diagnostics"
		}
	case 4:
		return parts[0] == "runtime" && parts[1] == "in-flight" && parts[2] != "" && parts[3] == "diagnostics"
	}
	return false
}

func isTokenConfigWritableRoute(method, path string, parts []string) bool {
	if method == http.MethodPost {
		switch path {
		case "/upstream-access", "/minimal-access", "/labels/rename",
			"/catalog/refresh", "/upstream-models/preview", "/runtime/cooldowns/clear":
			return true
		}
	}
	switch len(parts) {
	case 1:
		if method != http.MethodPost {
			return false
		}
		switch parts[0] {
		case "upstreams", "credentials", "request-profiles", "gateway-keys", "proxies", "models":
			return true
		}
	case 2:
		if parts[1] == "" || (method != http.MethodPatch && method != http.MethodDelete) {
			return false
		}
		switch parts[0] {
		case "upstreams", "credentials", "request-profiles", "gateway-keys", "proxies", "models":
			return true
		}
	case 3:
		if parts[1] == "" || method != http.MethodPost {
			return false
		}
		switch parts[0] {
		case "upstreams", "gateway-keys":
			return parts[2] == "state"
		case "credentials":
			return parts[2] == "state" || parts[2] == "replace" || parts[2] == "refresh-models"
		case "models":
			return parts[2] == "rules"
		}
	case 4:
		if parts[1] == "" || parts[3] == "" || (method != http.MethodPatch && method != http.MethodDelete) {
			return false
		}
		return parts[0] == "models" && parts[2] == "rules"
	}
	return false
}

func (s *Server) serveAdminTokens(w http.ResponseWriter, req *http.Request, path []string, auth database.AdminAuthorization) response {
	ctx := req.Context()
	if len(path) == 1 {
		switch req.Method {
		case http.MethodGet:
			items, err := s.store.AdminTokens(ctx)
			return readResult(map[string]any{"items": items}, err)
		case http.MethodPost:
			var input struct {
				DisplayName string   `json:"display_name"`
				Scopes      []string `json:"scopes"`
				ExpiresAt   *string  `json:"expires_at"`
			}
			if err := decode(w, req, &input); err != nil {
				return response{err: err}
			}
			var expiresAt *time.Time
			if input.ExpiresAt != nil {
				parsed, err := time.Parse(time.RFC3339Nano, *input.ExpiresAt)
				if err != nil {
					return response{err: &database.FieldInputError{
						Field: "expires_at",
						Err:   fmt.Errorf("%w: expires_at must be a valid RFC3339 timestamp", database.ErrAdminInvalidInput),
					}}
				}
				utc := parsed.UTC()
				expiresAt = &utc
			}
			item, rawToken, err := s.store.CreateAdminToken(ctx, auth.AccountID, input.DisplayName, input.Scopes, expiresAt)
			if err != nil {
				return response{err: err}
			}
			logging.FromContext(ctx).Info("management.admin_token.created",
				"account_id", auth.AccountID,
				"token_id", strconv.FormatInt(item.ID, 10),
				"scopes", strings.Join(item.Scopes, ","),
			)
			return response{
				status: http.StatusCreated,
				value: map[string]any{
					"id":     strconv.FormatInt(item.ID, 10),
					"item":   item,
					"token":  rawToken,
					"result": saved("not_applicable"),
				},
				protected: true,
			}
		default:
			return response{err: errUnknownRoute}
		}
	}
	if len(path) == 2 && path[1] == "current" {
		if req.Method != http.MethodGet {
			return response{err: errUnknownRoute}
		}
		if !auth.IsToken() {
			return response{err: errForbidden}
		}
		token, err := s.store.GetAdminToken(ctx, auth.TokenID)
		if err != nil {
			if errors.Is(err, database.ErrAdminTokenMissing) {
				err = database.ErrAdminAuthentication
			}
			return response{err: err}
		}
		var account database.AdminAccount
		err = s.store.DeliverAdmin(ctx, auth, func(current database.AdminAccount) error {
			account = current
			return nil
		})
		return readResult(map[string]any{"account": account, "token": token}, err)
	}
	id, err := parseID(path[1])
	if err != nil {
		return response{err: err}
	}
	if len(path) == 2 && req.Method == http.MethodDelete {
		if err := s.store.DeleteAdminToken(ctx, id); err != nil {
			return response{err: err}
		}
		s.forgetAdminTokenTouch(id)
		logging.FromContext(ctx).Info("management.admin_token.deleted",
			"account_id", auth.AccountID,
			"token_id", strconv.FormatInt(id, 10),
		)
		return writeResult(http.StatusOK, map[string]any{"result": saved("not_applicable")}, nil)
	}
	if len(path) == 3 && path[2] == "revoke" && req.Method == http.MethodPost {
		if err := decodeOptionalEmptyObject(w, req); err != nil {
			return response{err: err}
		}
		item, err := s.store.RevokeAdminToken(ctx, id)
		if err != nil {
			return response{err: err}
		}
		s.forgetAdminTokenTouch(id)
		logging.FromContext(ctx).Info("management.admin_token.revoked",
			"account_id", auth.AccountID,
			"token_id", strconv.FormatInt(id, 10),
		)
		return writeResult(http.StatusOK, map[string]any{"item": item, "result": saved("not_applicable")}, nil)
	}
	return response{err: errUnknownRoute}
}

func decodeOptionalEmptyObject(w http.ResponseWriter, req *http.Request) error {
	if req.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxAdminBody))
	if err != nil {
		return errJSON
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	format, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil || format != "application/json" {
		return errJSON
	}
	reader := json.NewDecoder(bytes.NewReader(raw))
	reader.DisallowUnknownFields()
	if err := reader.Decode(&struct{}{}); err != nil {
		return errJSON
	}
	if err := reader.Decode(new(any)); err != io.EOF {
		return errJSON
	}
	return nil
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
