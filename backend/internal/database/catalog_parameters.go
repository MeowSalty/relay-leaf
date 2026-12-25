package database

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxCatalogParameters = 32
	maxCatalogNameBytes  = 128
	maxCatalogValueBytes = 4096
)

var catalogQueryName = regexp.MustCompile(`^[a-zA-Z0-9._~-]+(\[[a-zA-Z0-9._~-]*\])*$`)

// These fields are returned by the ordinary credential APIs. They must never
// take the place of authentication or the catalog client's pagination state.
func reservedCatalogName(name string) bool {
	switch name {
	case "authorization", "proxy-authorization", "cookie", "cookie2", "set-cookie",
		"key", "api-key", "api_key", "apikey", "x-api-key", "x-goog-api-key",
		"token", "access_token", "access-token", "refresh_token", "password", "client_secret":
		return true
	}
	return false
}

func validCatalogHeader(name string) bool {
	if !validUpstreamHeaderName(name) {
		return false
	}
	name = strings.ToLower(name)
	if reservedCatalogName(name) {
		return false
	}
	switch name {
	case "accept", "anthropic-version", "range", "if-range", "if-none-match", "if-modified-since",
		"forwarded", "x-real-ip", "x-http-method-override":
		return false
	}
	return !strings.HasPrefix(name, "x-forwarded-")
}

func validCatalogQuery(name string) bool {
	if !catalogQueryName.MatchString(name) {
		return false
	}
	base, _, _ := strings.Cut(strings.ToLower(name), "[")
	switch base {
	case "", "after_id", "before_id", "after", "before", "cursor", "offset", "limit",
		"page", "pagetoken", "page_token", "pagesize", "page_size", "alt":
		return false
	}
	return !reservedCatalogName(base)
}

func catalogParameterError(field, reason, message string) error {
	// Preserve the credential index added by combined creation operations.
	return &FieldInputError{Field: field, Err: &CatalogInputError{Reason: reason, Message: message}}
}

func validateCatalogParameters(prefix string, headers, query []CatalogParameter) error {
	for _, group := range []struct {
		field, reason string
		params        []CatalogParameter
		header        bool
	}{
		{prefix + "catalog_headers", "invalid_catalog_header", headers, true},
		{prefix + "catalog_query", "invalid_catalog_query", query, false},
	} {
		if len(group.params) > maxCatalogParameters {
			return catalogParameterError(group.field, group.reason, "too many model list parameters")
		}
		seen := make(map[string]bool, len(group.params))
		for i, param := range group.params {
			field := fmt.Sprintf("%s.%d.", group.field, i)
			name := param.Name
			if group.header {
				name = strings.ToLower(name)
			}
			if len(param.Name) > maxCatalogNameBytes || seen[name] ||
				(group.header && !validCatalogHeader(param.Name)) || (!group.header && !validCatalogQuery(name)) {
				return catalogParameterError(field+"name", group.reason, "invalid, reserved or duplicate model list parameter name")
			}
			seen[name] = true
			value := param.Value
			if len(value) > maxCatalogValueBytes || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) ||
				strings.TrimSpace(value) == "" || (group.header && strings.TrimSpace(value) != value) {
				return catalogParameterError(field+"value", group.reason, "invalid model list parameter value")
			}
		}
	}
	return nil
}

func checkCatalogAuthHeader(prefix string, headers []CatalogParameter, auth UpstreamAuth) error {
	if auth.Mode != UpstreamAuthHeader {
		return nil
	}
	for i, header := range headers {
		if strings.EqualFold(header.Name, auth.HeaderName) {
			return catalogParameterError(fmt.Sprintf("%scatalog_headers.%d.name", prefix, i),
				"invalid_catalog_header", "model list header conflicts with the authentication header")
		}
	}
	return nil
}

// A default can change independently of a credential. Check it when saving
// catalog settings and again when resolving each saved catalog request.
func checkCredentialCatalogAuth(ctx context.Context, tx transaction, input NewUpstreamCredential) error {
	var owner *Upstream
	for native, access := range input.ModelAccess {
		if len(access.CatalogHeaders) == 0 {
			continue
		}
		auth := input.Authentication[native]
		if auth.Mode == UpstreamAuthInherit {
			if owner == nil {
				upstream, err := readUpstream(ctx, tx, input.UpstreamID)
				if err != nil {
					return err
				}
				owner = &upstream
			}
			if def := owner.Connections[native].DefaultAuthentication; def != nil {
				auth = *def
			}
		}
		if err := checkCatalogAuthHeader("model_access."+string(native)+".", access.CatalogHeaders, auth); err != nil {
			return err
		}
	}
	return nil
}
