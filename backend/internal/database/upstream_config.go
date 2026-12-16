package database

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type NativeInterface string

const (
	NativeOpenAI    NativeInterface = "openai"
	NativeAnthropic NativeInterface = "anthropic"
	NativeGemini    NativeInterface = "gemini"
)

type NativeOperation string

const (
	OperationResponses             NativeOperation = "responses"
	OperationResponsesCompact      NativeOperation = "responses_compact"
	OperationResponsesInputTokens  NativeOperation = "responses_input_tokens"
	OperationChatCompletions       NativeOperation = "chat_completions"
	OperationEmbeddings            NativeOperation = "embeddings"
	OperationImagesGenerations     NativeOperation = "images_generations"
	OperationAudioSpeech           NativeOperation = "audio_speech"
	OperationModerations           NativeOperation = "moderations"
	OperationMessages              NativeOperation = "messages"
	OperationGenerate              NativeOperation = "generate"
	OperationStreamGenerateContent NativeOperation = "stream_generate_content"
	OperationCountTokens           NativeOperation = "count_tokens"
	OperationEmbedContent          NativeOperation = "embed_content"
	OperationBatchEmbedContents    NativeOperation = "batch_embed_contents"
)

const (
	NativeVersionV1     = "v1"
	NativeVersionV1Beta = "v1beta"
)

// NativeEndpoint identifies one explicit operation within a connection's interface.
type NativeEndpoint struct {
	Version   string
	Operation NativeOperation
}

func (endpoint NativeEndpoint) MarshalText() ([]byte, error) {
	return []byte(endpoint.Version + "/" + string(endpoint.Operation)), nil
}

func (endpoint *NativeEndpoint) UnmarshalText(value []byte) error {
	version, operation, ok := strings.Cut(string(value), "/")
	if !ok || version == "" || operation == "" {
		return ErrInvalidUpstream
	}
	*endpoint = NativeEndpoint{Version: version, Operation: NativeOperation(operation)}
	return nil
}

func validateUpstream(input UpstreamConfig) error {
	if !validDisplayName(input.DisplayName) {
		return fmt.Errorf("%w: display name must be valid UTF-8 without NUL bytes", ErrInvalidUpstream)
	}
	if input.DefaultBaseURL != nil && !validUpstreamBaseURL(*input.DefaultBaseURL) {
		return fmt.Errorf("%w: default base URL must be an HTTP(S) URL with a host and optional path prefix", ErrInvalidUpstream)
	}
	if input.ProxyID != nil {
		if _, _, err := ParseOptionalProxyID(input.ProxyID); err != nil {
			return &FieldInputError{
				Field: "proxy_id",
				Err:   fmt.Errorf("%w: invalid outbound proxy id", ErrInvalidUpstream),
			}
		}
	}
	for native := range input.Connections {
		if !supportsNativeInterface(native) {
			return fmt.Errorf("%w: unsupported native interface", ErrInvalidUpstream)
		}
		conn, _ := input.EffectiveConnection(native)
		if !validUpstreamBaseURL(conn.BaseURL) {
			return fmt.Errorf("%w: %s requires an HTTP(S) base URL with a host and optional path prefix", ErrInvalidUpstream, native)
		}
		if conn.DefaultAuthentication != nil && !validConcreteUpstreamAuth(*conn.DefaultAuthentication) {
			return &FieldInputError{
				Field: "connections." + string(native) + ".default_authentication",
				Err:   fmt.Errorf("%w: invalid default authentication for %s", ErrInvalidUpstream, native),
			}
		}
		for endpoint, path := range conn.Endpoints {
			if !supportsNativeEndpoint(native, endpoint) {
				return fmt.Errorf("%w: unsupported version or operation for %s", ErrInvalidUpstream, native)
			}
			if path != "" && !validUpstreamEndpointPath(path, native == NativeGemini) {
				return fmt.Errorf("%w: invalid path for %s %s %s", ErrInvalidUpstream, native, endpoint.Version, endpoint.Operation)
			}
		}
	}
	return nil
}

func validDisplayName(name *string) bool {
	return name == nil || (utf8.ValidString(*name) && !strings.ContainsRune(*name, 0))
}

func supportsNativeInterface(native NativeInterface) bool {
	switch native {
	case NativeOpenAI, NativeAnthropic, NativeGemini:
		return true
	default:
		return false
	}
}

var supportedNativeEndpoints = map[NativeInterface][]NativeEndpoint{
	NativeOpenAI: {
		{Version: NativeVersionV1, Operation: OperationResponses},
		{Version: NativeVersionV1, Operation: OperationResponsesCompact},
		{Version: NativeVersionV1, Operation: OperationResponsesInputTokens},
		{Version: NativeVersionV1, Operation: OperationChatCompletions},
		{Version: NativeVersionV1, Operation: OperationEmbeddings},
		{Version: NativeVersionV1, Operation: OperationImagesGenerations},
		{Version: NativeVersionV1, Operation: OperationAudioSpeech},
		{Version: NativeVersionV1, Operation: OperationModerations},
	},
	NativeAnthropic: {
		{Version: NativeVersionV1, Operation: OperationMessages},
		{Version: NativeVersionV1, Operation: OperationCountTokens},
	},
	NativeGemini: {
		{Version: NativeVersionV1, Operation: OperationGenerate},
		{Version: NativeVersionV1, Operation: OperationStreamGenerateContent},
		{Version: NativeVersionV1, Operation: OperationCountTokens},
		{Version: NativeVersionV1, Operation: OperationEmbedContent},
		{Version: NativeVersionV1, Operation: OperationBatchEmbedContents},
		{Version: NativeVersionV1Beta, Operation: OperationGenerate},
		{Version: NativeVersionV1Beta, Operation: OperationStreamGenerateContent},
		{Version: NativeVersionV1Beta, Operation: OperationCountTokens},
		{Version: NativeVersionV1Beta, Operation: OperationEmbedContent},
		{Version: NativeVersionV1Beta, Operation: OperationBatchEmbedContents},
	},
}

func supportedEndpoints(native NativeInterface) []NativeEndpoint {
	return supportedNativeEndpoints[native]
}

func supportsNativeEndpoint(native NativeInterface, endpoint NativeEndpoint) bool {
	return slices.Contains(supportedEndpoints(native), endpoint)
}

func validUpstreamBaseURL(raw string) bool {
	if !validURLText(raw) {
		return false
	}
	base, err := url.Parse(raw)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" || base.User != nil {
		return false
	}
	if port := base.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return false
		}
	}
	return validPathSegments(base.Path)
}

// UpstreamEndpointURL appends an already validated endpoint path, preserving
// path escaping and joining exactly one boundary slash.
func UpstreamEndpointURL(baseURL, endpointPath string) (*url.URL, error) {
	address, err := url.Parse(baseURL)
	if err != nil {
		return nil, err
	}
	address.RawPath = strings.TrimSuffix(address.EscapedPath(), "/") + "/" + strings.TrimPrefix(endpointPath, "/")
	address.Path, err = url.PathUnescape(address.RawPath)
	if err != nil {
		return nil, err
	}
	return address, nil
}

// UpstreamEndpointDisplayURL leaves a configured Gemini model placeholder
// visible while applying the same URL composition as dispatch.
func UpstreamEndpointDisplayURL(baseURL, endpointPath string) (string, error) {
	if !strings.Contains(endpointPath, "{model}") {
		address, err := UpstreamEndpointURL(baseURL, endpointPath)
		if err != nil {
			return "", err
		}
		return address.String(), nil
	}
	decoded, err := url.PathUnescape(baseURL + endpointPath)
	if err != nil {
		return "", err
	}
	placeholder := "relay-leaf-model"
	for strings.Contains(decoded, placeholder) {
		placeholder += "-"
	}
	address, err := UpstreamEndpointURL(baseURL, strings.Replace(endpointPath, "{model}", placeholder, 1))
	if err != nil {
		return "", err
	}
	return strings.Replace(address.String(), placeholder, "{model}", 1), nil
}

func validUpstreamEndpointPath(raw string, gemini bool) bool {
	if raw == "" || !validURLText(raw) || strings.HasPrefix(raw, "//") {
		return false
	}
	first, _, _ := strings.Cut(raw, "/")
	if strings.ContainsRune(first, ':') {
		return false
	}
	if gemini {
		if strings.Count(raw, "{model}") != 1 {
			return false
		}
		raw = strings.Replace(raw, "{model}", "model", 1)
	}
	decoded, err := url.PathUnescape(raw)
	return !strings.ContainsAny(raw, "{}") && err == nil && validPathSegments(decoded)
}

func validURLText(raw string) bool {
	return utf8.ValidString(raw) && !strings.ContainsAny(raw, "?#\\") && !strings.ContainsFunc(raw, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

func validPathSegments(decoded string) bool {
	if strings.ContainsAny(decoded, "\\\x00") {
		return false
	}
	for part := range strings.SplitSeq(decoded, "/") {
		if part == "." || part == ".." {
			return false
		}
	}
	return true
}
