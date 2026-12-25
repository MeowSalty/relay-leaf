package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"relay-leaf/backend/internal/logging"
)

type Format string

const (
	OpenAI    Format = "openai"
	Anthropic Format = "anthropic"
	Gemini    Format = "gemini"
)

const (
	maxPages     = 100
	maxPageBytes = 1 << 20
	maxModels    = 20_000
)

type Request struct {
	BaseURL string
	Path    string
	Version string
	Format  Format
	Header  http.Header
	Query   url.Values
}

type UpstreamFailureKind string

const (
	UpstreamHTTPStatus       UpstreamFailureKind = "upstream_http_status"
	UpstreamUnreachable      UpstreamFailureKind = "upstream_unreachable"
	UpstreamTimeout          UpstreamFailureKind = "timeout"
	UpstreamInvalidResponse  UpstreamFailureKind = "invalid_response"
	UpstreamResponseTooLarge UpstreamFailureKind = "response_too_large"
	UpstreamCanceled         UpstreamFailureKind = "canceled"
)

type UpstreamFailure struct {
	Kind           UpstreamFailureKind
	UpstreamStatus int
	Detail         string `json:"-"`
}

func (err *UpstreamFailure) Error() string {
	switch err.Kind {
	case UpstreamHTTPStatus:
		return fmt.Sprintf("upstream model list returned HTTP %d", err.UpstreamStatus)
	case UpstreamUnreachable:
		return "upstream model list request failed"
	case UpstreamTimeout:
		return "upstream model list request timed out"
	case UpstreamResponseTooLarge:
		return "upstream model list exceeded a response limit"
	case UpstreamCanceled:
		return "upstream model list request was canceled"
	default:
		return "upstream model list response was invalid or incomplete"
	}
}

var defaultDirectUpstreamClient = &http.Client{Transport: newDirectCatalogTransport()}

func newDirectCatalogTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return transport
}

func FetchUpstream(ctx context.Context, client *http.Client, request Request) ([]string, error) {
	if client == nil {
		client = defaultDirectUpstreamClient
	}
	address, err := listURL(request)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	headers := request.Header.Clone()
	query := make(url.Values, len(request.Query)+1)
	maps.Copy(query, request.Query)
	var cursor string
	seen := make(map[string]bool)
	var ids []string
	for range maxPages {
		if cursor != "" {
			switch request.Format {
			case Anthropic:
				query.Set("after_id", cursor)
			case Gemini:
				query.Set("pageToken", cursor)
			}
		}
		address.RawQuery = query.Encode()
		raw, err := readPage(ctx, client, address.String(), headers, maxPageBytes)
		if err != nil {
			return nil, err
		}
		page, next, err := parsePage(request.Format, raw)
		if err != nil {
			return nil, &UpstreamFailure{Kind: UpstreamInvalidResponse, Detail: err.Error()}
		}
		if err := ctx.Err(); err != nil {
			return nil, upstreamIOFailure(ctx, err, UpstreamUnreachable)
		}
		if len(ids)+len(page) > maxModels {
			return nil, &UpstreamFailure{Kind: UpstreamResponseTooLarge}
		}
		ids = append(ids, page...)
		if next == "" {
			return sortIDs(ids), nil
		}
		if len(next) > 4096 {
			return nil, &UpstreamFailure{Kind: UpstreamResponseTooLarge}
		}
		if seen[next] {
			return nil, &UpstreamFailure{Kind: UpstreamInvalidResponse}
		}
		seen[next], cursor = true, next
	}
	return nil, &UpstreamFailure{Kind: UpstreamResponseTooLarge}
}

func listBaseURL(raw string) (*url.URL, string, error) {
	address, err := url.Parse(raw)
	if err != nil || address.Host == "" || address.User != nil || address.RawQuery != "" || address.ForceQuery ||
		address.Fragment != "" || address.Opaque != "" || (address.Scheme != "https" && address.Scheme != "http") {
		return nil, "", errors.New("invalid upstream catalog base URL")
	}
	prefix, valid := decodeCatalogPath(strings.TrimSuffix(address.EscapedPath(), "/"))
	if !valid {
		return nil, "", errors.New("invalid upstream catalog base URL path")
	}
	return address, prefix, nil
}

func ValidUpstreamBaseURL(raw string) bool {
	_, _, err := listBaseURL(raw)
	return err == nil
}

func ValidUpstreamPath(raw string) bool {
	_, valid := decodeCatalogPath("/" + strings.TrimPrefix(raw, "/"))
	return valid
}

func listURL(request Request) (*url.URL, error) {
	address, decodedPrefix, err := listBaseURL(request.BaseURL)
	if err != nil {
		return nil, err
	}
	version := request.Version
	switch request.Format {
	case OpenAI, Anthropic:
		if version == "" {
			version = "v1"
		}
		if version != "v1" {
			return nil, errors.New("unsupported catalog version")
		}
	case Gemini:
		if version == "" {
			version = "v1beta"
		}
		if version != "v1" && version != "v1beta" {
			return nil, errors.New("unsupported catalog version")
		}
	default:
		return nil, errors.New("unsupported catalog format")
	}
	endpoint := request.Path
	if endpoint == "" {
		endpoint = "/" + version + "/models"
	} else if !strings.HasPrefix(endpoint, "/") {
		endpoint = "/" + endpoint
	}
	decodedEndpoint, validEndpoint := decodeCatalogPath(endpoint)
	if !validEndpoint {
		return nil, errors.New("invalid upstream catalog path")
	}
	address.RawPath = strings.TrimSuffix(address.EscapedPath(), "/") + endpoint
	address.Path = decodedPrefix + decodedEndpoint
	return address, nil
}

func decodeCatalogPath(value string) (string, bool) {
	if value == "" {
		return "", true
	}
	if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "?#\\") ||
		strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", false
	}
	decoded, err := url.PathUnescape(value)
	if err != nil || strings.ContainsAny(decoded, "\\\x00\r\n") {
		return "", false
	}
	for segment := range strings.SplitSeq(decoded, "/") {
		if segment == "." || segment == ".." {
			return "", false
		}
	}
	return decoded, true
}

func parsePage(format Format, raw []byte) ([]string, string, error) {
	if !utf8.Valid(raw) {
		return nil, "", errors.New("upstream catalog is not UTF-8")
	}
	root, err := object(raw)
	if err != nil {
		return nil, "", errors.New("invalid upstream catalog document")
	}
	list, idKey := "data", "id"
	if format == Gemini {
		list, idKey = "models", "name"
	}
	var records []json.RawMessage
	if len(root[list]) == 0 || root[list][0] != '[' || json.Unmarshal(root[list], &records) != nil {
		return nil, "", errors.New("upstream catalog did not return a model array")
	}
	ids := make([]string, 0, len(records))
	for _, record := range records {
		model, err := object(record)
		if err != nil {
			return nil, "", errors.New("invalid upstream model record")
		}
		id := valueOf(model[idKey])
		if format == Gemini {
			// "models/" is the protocol resource path prefix. The part
			// following it is the exact value used in the data-plane path.
			var ok bool
			id, ok = strings.CutPrefix(id, "models/")
			if !ok {
				return nil, "", errors.New("invalid Gemini model resource name")
			}
		}
		if !validIndexID(id) {
			return nil, "", errors.New("invalid upstream model identity")
		}
		ids = append(ids, id)
	}
	next, err := nextPage(format, root, ids)
	if err != nil {
		return nil, "", err
	}
	return ids, next, nil
}

func nextPage(format Format, root map[string]json.RawMessage, ids []string) (string, error) {
	switch format {
	case Anthropic:
		switch string(root["has_more"]) {
		case "false":
			return "", nil
		case "true":
			last := valueOf(root["last_id"])
			if len(ids) == 0 || last == "" || last != ids[len(ids)-1] {
				return "", errors.New("invalid Anthropic catalog boundary")
			}
			return last, nil
		default:
			return "", errors.New("missing Anthropic pagination state")
		}
	case Gemini:
		token := root["nextPageToken"]
		if len(token) == 0 {
			return "", nil
		}
		if decoded := valueOf(token); decoded != "" && len(ids) > 0 {
			return decoded, nil
		}
		return "", errors.New("invalid Gemini catalog page token")
	case OpenAI:
		if more := root["has_more"]; len(more) > 0 && string(more) != "false" {
			return "", errors.New("OpenAI catalog indicates unsupported pagination")
		}
		if link := root["links"]; len(link) > 0 && !bytes.Equal(link, []byte("null")) {
			links, err := object(link)
			if err != nil || (len(links["next"]) > 0 && !bytes.Equal(links["next"], []byte("null"))) {
				return "", errors.New("OpenAI catalog indicates unsupported pagination")
			}
		}
		if total := root["total_count"]; len(total) > 0 {
			var expected int
			if json.Unmarshal(total, &expected) != nil || bytes.Equal(total, []byte("null")) || expected != len(ids) {
				return "", errors.New("OpenAI catalog model count does not match")
			}
		}
	}
	return "", nil
}

func openPage(ctx context.Context, client *http.Client, address string, headers http.Header) (io.ReadCloser, error) {
	if client == nil {
		client = http.DefaultClient
	}
	protected := *client
	protected.Jar = nil
	protected.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errors.New("invalid catalog request")
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	req.Header.Set("Accept", "application/json")
	resp, err := protected.Do(req)
	if err != nil {
		return nil, upstreamIOFailure(ctx, err, UpstreamUnreachable)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, &UpstreamFailure{Kind: UpstreamHTTPStatus, UpstreamStatus: resp.StatusCode}
	}
	return resp.Body, nil
}

func readPage(ctx context.Context, client *http.Client, address string, headers http.Header, maximum int64) ([]byte, error) {
	body, err := openPage(ctx, client, address, headers)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, maximum+1))
	if err != nil {
		return nil, upstreamIOFailure(ctx, err, UpstreamInvalidResponse)
	}
	if len(data) > int(maximum) {
		return nil, &UpstreamFailure{Kind: UpstreamResponseTooLarge}
	}
	return data, nil
}

func upstreamIOFailure(ctx context.Context, err error, fallback UpstreamFailureKind) *UpstreamFailure {
	detail := logging.SanitizeError(err)
	var networkError net.Error
	switch {
	case errors.Is(ctx.Err(), context.Canceled), errors.Is(err, context.Canceled):
		return &UpstreamFailure{Kind: UpstreamCanceled, Detail: detail}
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &networkError) && networkError.Timeout():
		return &UpstreamFailure{Kind: UpstreamTimeout, Detail: detail}
	default:
		return &UpstreamFailure{Kind: fallback, Detail: detail}
	}
}

func sortIDs(ids []string) []string {
	sort.Strings(ids)
	distinct := make([]string, 0, len(ids))
	for _, id := range ids {
		if len(distinct) == 0 || distinct[len(distinct)-1] != id {
			distinct = append(distinct, id)
		}
	}
	return distinct
}
