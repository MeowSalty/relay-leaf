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
		if !validCredentialUpstreamAuth(auth) {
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

func validConcreteUpstreamAuth(auth UpstreamAuth) bool {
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

func validCredentialUpstreamAuth(auth UpstreamAuth) bool {
	if auth.Mode == UpstreamAuthInherit {
		return auth.HeaderName == "" && auth.Prefix == ""
	}
	return validConcreteUpstreamAuth(auth)
}

// ResolveCredentialAuthentication resolves each bound credential interface
// against the owning upstream's connection default authentication and checks
// Bearer single-token compatibility with the credential material.
func ResolveCredentialAuthentication(upstream UpstreamConfig, material string, authentication map[NativeInterface]UpstreamAuth) map[NativeInterface]EffectiveUpstreamAuth {
	if len(authentication) == 0 {
		return nil
	}
	resolved := make(map[NativeInterface]EffectiveUpstreamAuth, len(authentication))
	for native, auth := range authentication {
		resolved[native] = resolveInterfaceAuthentication(upstream, material, native, auth)
	}
	return resolved
}

// ResolveConcreteAuthentication returns only the interfaces whose effective
// authentication resolved to a concrete executable mode (bearer or header).
func ResolveConcreteAuthentication(upstream UpstreamConfig, material string, authentication map[NativeInterface]UpstreamAuth) map[NativeInterface]UpstreamAuth {
	effective := ResolveCredentialAuthentication(upstream, material, authentication)
	if len(effective) == 0 {
		return nil
	}
	var concrete map[NativeInterface]UpstreamAuth
	for native, auth := range effective {
		if !auth.Resolved {
			continue
		}
		if concrete == nil {
			concrete = make(map[NativeInterface]UpstreamAuth, len(effective))
		}
		concrete[native] = UpstreamAuth{
			Mode:       auth.Mode,
			HeaderName: auth.HeaderName,
			Prefix:     auth.Prefix,
		}
	}
	return concrete
}

func resolveInterfaceAuthentication(upstream UpstreamConfig, material string, native NativeInterface, auth UpstreamAuth) EffectiveUpstreamAuth {
	if auth.Mode == UpstreamAuthInherit {
		conn, ok := upstream.Connections[native]
		if !ok {
			return EffectiveUpstreamAuth{
				Inherited: true,
				Resolved:  false,
				Issue:     "missing_upstream_connection",
			}
		}
		if conn.DefaultAuthentication == nil {
			return EffectiveUpstreamAuth{
				Inherited: true,
				Resolved:  false,
				Issue:     "missing_upstream_default",
			}
		}
		def := *conn.DefaultAuthentication
		if !validConcreteUpstreamAuth(def) {
			return EffectiveUpstreamAuth{
				Inherited: true,
				Resolved:  false,
				Issue:     "missing_upstream_default",
			}
		}
		if def.Mode == UpstreamAuthBearer && strings.ContainsAny(material, " \t") {
			return EffectiveUpstreamAuth{
				Inherited: true,
				Resolved:  false,
				Mode:      UpstreamAuthBearer,
				Issue:     "invalid_bearer_material",
			}
		}
		return EffectiveUpstreamAuth{
			Inherited:  true,
			Resolved:   true,
			Mode:       def.Mode,
			HeaderName: def.HeaderName,
			Prefix:     def.Prefix,
		}
	}
	if !validConcreteUpstreamAuth(auth) {
		return EffectiveUpstreamAuth{
			Inherited: false,
			Resolved:  false,
		}
	}
	if auth.Mode == UpstreamAuthBearer && strings.ContainsAny(material, " \t") {
		return EffectiveUpstreamAuth{
			Inherited: false,
			Resolved:  false,
			Mode:      UpstreamAuthBearer,
			Issue:     "invalid_bearer_material",
		}
	}
	return EffectiveUpstreamAuth{
		Inherited:  false,
		Resolved:   true,
		Mode:       auth.Mode,
		HeaderName: auth.HeaderName,
		Prefix:     auth.Prefix,
	}
}

func validAuthHeaderName(name string) bool {
	if !validUpstreamHeaderName(name) {
		return false
	}
	switch strings.ToLower(name) {
	case "openai-organization", "openai-project", "openai-version", "openai-beta", "anthropic-version", "anthropic-beta",
		"x-goog-user-project":
		return false
	default:
		return true
	}
}

// Connection and message framing are owned by the HTTP transport.
func validUpstreamHeaderName(name string) bool {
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
		"content-type", "content-encoding", "accept-encoding":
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
