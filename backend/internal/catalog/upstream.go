package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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
}

func FetchUpstream(ctx context.Context, client *http.Client, request Request) ([]string, error) {
	address, err := listURL(request)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	headers := request.Header.Clone()
	var cursor string
	seen := make(map[string]bool)
	var ids []string
	for range maxPages {
		query := make(url.Values)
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
			return nil, err
		}
		if len(ids)+len(page) > maxModels {
			return nil, errors.New("upstream model list exceeds model budget")
		}
		ids = append(ids, page...)
		if next == "" {
			return sortIDs(ids), nil
		}
		if len(next) > 4096 || seen[next] {
			return nil, errors.New("invalid upstream pagination cursor")
		}
		seen[next], cursor = true, next
	}
	return nil, errors.New("upstream model list exceeds page budget")
}

func listURL(request Request) (*url.URL, error) {
	address, err := url.Parse(request.BaseURL)
	if err != nil || address.Host == "" || address.User != nil || address.RawQuery != "" || address.ForceQuery ||
		address.Fragment != "" || address.Opaque != "" || (address.Scheme != "https" && address.Scheme != "http") {
		return nil, errors.New("invalid upstream catalog base URL")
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
	prefix := strings.TrimSuffix(address.EscapedPath(), "/")
	decodedPrefix, validPrefix := decodeCatalogPath(prefix)
	decodedEndpoint, validEndpoint := decodeCatalogPath(endpoint)
	if !validPrefix || !validEndpoint {
		return nil, errors.New("invalid upstream catalog path")
	}
	address.RawPath = prefix + endpoint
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

func readPage(ctx context.Context, client *http.Client, address string, headers http.Header, maximum int64) ([]byte, error) {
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
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("catalog request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("catalog HTTP status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maximum+1))
	if err != nil || len(data) > int(maximum) {
		return nil, errors.New("catalog response is incomplete or exceeds the byte budget")
	}
	return data, nil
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
