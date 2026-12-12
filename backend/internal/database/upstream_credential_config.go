package database

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

func validateUpstreamCredential(input NewUpstreamCredential) error {
	if !validConcurrencyLimit(input.ConcurrencyLimit) {
		return fmt.Errorf("%w: invalid concurrency limit", ErrInvalidUpstreamCredential)
	}
	if !validDefaultWeight(input.Weight) {
		return fmt.Errorf("%w: invalid weight", ErrInvalidUpstreamCredential)
	}
	if !validSelectionPriority(input.Priority) {
		return fmt.Errorf("%w: invalid priority", ErrInvalidUpstreamCredential)
	}
	if input.UpstreamID <= 0 {
		return fmt.Errorf("%w: upstream ID must be positive", ErrInvalidUpstreamCredential)
	}
	if !validDisplayName(input.DisplayName) {
		return fmt.Errorf("%w: display name must be valid UTF-8 without NUL bytes", ErrInvalidUpstreamCredential)
	}
	return validateUpstreamAuthentication(input.Material, input.Authentication)
}

func validateUpstreamAuthentication(material string, authentication map[NativeInterface]UpstreamAuth) error {
	if !validUpstreamMaterial(material) {
		return fmt.Errorf("%w: material must be nonempty and safe to send in an HTTP header", ErrInvalidUpstreamCredential)
	}
	for native, auth := range authentication {
		if !supportsNativeInterface(native) {
			return fmt.Errorf("%w: unsupported native interface", ErrInvalidUpstreamCredential)
		}
		if !validUpstreamAuth(auth) {
			return fmt.Errorf("%w: invalid authentication mode for %s", ErrInvalidUpstreamCredential, native)
		}
		if auth.Mode == UpstreamAuthBearer && strings.ContainsAny(material, " \t") {
			return fmt.Errorf("%w: Bearer material must be a single token", ErrInvalidUpstreamCredential)
		}
	}
	return nil
}

func validUpstreamMaterial(material string) bool {
	return material != "" && strings.Trim(material, " \t") == material && validAuthHeaderValue(material)
}

func validUpstreamAuth(auth UpstreamAuth) bool {
	switch auth.Mode {
	case UpstreamAuthBearer:
		return auth.HeaderName == "" && auth.Prefix == ""
	case UpstreamAuthHeader:
		return validAuthHeaderName(auth.HeaderName) && validAuthHeaderValue(auth.Prefix) &&
			strings.TrimLeft(auth.Prefix, " \t") == auth.Prefix
	default:
		return false
	}
}

func validAuthHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, char := range name {
		switch {
		case char >= 'A' && char <= 'Z', char >= 'a' && char <= 'z', char >= '0' && char <= '9',
			strings.ContainsRune("!#$%&'*+-.^_`|~", char):
		default:
			return false
		}
	}
	switch strings.ToLower(name) {
	case "host", "connection", "keep-alive", "proxy-connection", "proxy-authenticate", "proxy-authorization",
		"transfer-encoding", "content-length", "trailer", "te", "upgrade", "expect", "http2-settings",
		"content-type", "content-encoding", "accept-encoding",
		"openai-organization", "openai-project", "openai-version", "openai-beta", "anthropic-version", "anthropic-beta",
		"x-goog-user-project":
		return false
	default:
		return true
	}
}

func validAuthHeaderValue(value string) bool {
	return utf8.ValidString(value) && !strings.ContainsFunc(value, func(char rune) bool {
		return (char < ' ' && char != '\t') || char == 0x7f
	})
}
