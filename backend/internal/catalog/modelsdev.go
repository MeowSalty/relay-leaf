// Package catalog reads model catalogs. Callers own authorization, durable
// adoption, and the binding between a credential and a snapshot.
package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"relay-leaf/backend/internal/observation"
)

const ModelsDevURL = "https://models.dev/catalog.json"
const maxCatalogBytes = 24 << 20

type Entry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Snapshot struct {
	Raw       []byte
	FetchedAt time.Time
	entries   []Entry
	members   map[string][]string
}

func FetchModelsDev(ctx context.Context, client *http.Client) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := readPage(ctx, client, ModelsDevURL, nil, maxCatalogBytes)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot, err := ParseModelsDev(raw)
	if err != nil {
		return Snapshot{}, err
	}
	snapshot.FetchedAt = time.Now().UTC()
	return snapshot, nil
}

func ParseModelsDev(raw []byte) (Snapshot, error) {
	if len(raw) > maxCatalogBytes || !utf8.Valid(raw) {
		return Snapshot{}, errors.New("Models.dev document exceeds budget or is not UTF-8")
	}
	root, err := object(raw)
	if err != nil {
		return Snapshot{}, errors.New("invalid Models.dev document")
	}
	models, err := object(root["models"])
	if err != nil {
		return Snapshot{}, errors.New("invalid Models.dev base models")
	}
	providers, err := object(root["providers"])
	if err != nil {
		return Snapshot{}, errors.New("invalid Models.dev providers")
	}

	snapshot := Snapshot{Raw: bytes.Clone(raw), members: make(map[string][]string, len(models))}
	for id, raw := range models {
		record, err := object(raw)
		if err != nil || !validIndexID(id) || valueOf(record["id"]) != id {
			return Snapshot{}, errors.New("invalid Models.dev model identity")
		}
		name := valueOf(record["name"])
		if name == "" {
			name = id
		}
		snapshot.entries = append(snapshot.entries, Entry{ID: id, Name: name})
		snapshot.members[id] = nil
	}
	for provider, raw := range providers {
		record, err := object(raw)
		if err != nil || !validIndexID(provider) || valueOf(record["id"]) != provider {
			return Snapshot{}, errors.New("invalid Models.dev provider identity")
		}
		offerings, err := object(record["models"])
		if err != nil {
			return Snapshot{}, errors.New("invalid Models.dev provider model list")
		}
		for id, raw := range offerings {
			offering, err := object(raw)
			if err != nil || !validIndexID(id) || valueOf(offering["id"]) != id {
				return Snapshot{}, errors.New("invalid Models.dev provider model identity")
			}
			canonical := valueOf(offering["canonical_model_id"])
			if canonical == "" {
				if len(offering["canonical_model_id"]) != 0 && !bytes.Equal(offering["canonical_model_id"], []byte("null")) {
					return Snapshot{}, errors.New("invalid Models.dev canonical reference")
				}
				canonical = provider + "/" + id
			}
			if _, exists := snapshot.members[canonical]; exists {
				snapshot.members[canonical] = append(snapshot.members[canonical], id)
			}
		}
	}
	sort.Slice(snapshot.entries, func(i, j int) bool { return snapshot.entries[i].ID < snapshot.entries[j].ID })
	for id, members := range snapshot.members {
		snapshot.members[id] = sortIDs(members)
	}
	return snapshot, nil
}

func (s *Snapshot) Find(query string, limit int) []Entry {
	if limit < 1 {
		return nil
	}
	limit = min(limit, 200)
	find := strings.ToLower(strings.TrimSpace(query))
	matches := make([]Entry, 0, min(limit, len(s.entries)))
	for _, entry := range s.entries {
		if strings.Contains(strings.ToLower(entry.ID), find) || strings.Contains(strings.ToLower(entry.Name), find) {
			matches = append(matches, entry)
			if len(matches) >= limit {
				break
			}
		}
	}
	return matches
}

func (s *Snapshot) Members(canonicalID string) ([]string, bool) {
	members, exists := s.members[canonicalID]
	return append([]string{}, members...), exists
}

func object(raw []byte) (map[string]json.RawMessage, error) {
	parse := json.NewDecoder(bytes.NewReader(raw))
	start, err := parse.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	result := make(map[string]json.RawMessage)
	for parse.More() {
		token, err := parse.Token()
		if err != nil {
			return nil, err
		}
		key := token.(string)
		if _, exists := result[key]; exists {
			return nil, errors.New("ambiguous JSON object")
		}
		var value json.RawMessage
		if err := parse.Decode(&value); err != nil {
			return nil, err
		}
		result[key] = value
	}
	if _, err := parse.Token(); err != nil {
		return nil, err
	}
	if _, err := parse.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected trailing catalog data")
	}
	return result, nil
}

func valueOf(raw json.RawMessage) string {
	if !observation.ValidJSONString(raw) {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func validIndexID(id string) bool {
	return id != "" && len(id) <= 1024 && !strings.ContainsAny(id, "\x00\r\n")
}
