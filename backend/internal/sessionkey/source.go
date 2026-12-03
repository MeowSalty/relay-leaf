// Package sessionkey resolves explicitly configured customer session evidence.
package sessionkey

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"relay-leaf/backend/internal/observation"
)

const (
	Available = "available"
	Missing   = "missing"
	Invalid   = "invalid"
	Header    = "header"
	Query     = "query"
	JSON      = "json"
)

const maxBody = 2 << 20

type Source struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Group string `json:"group,omitempty"`
}

type Input struct {
	Headers http.Header
	Query   url.Values
	Body    func() ([]byte, error)
}

type Fact struct {
	State, SourceID, Namespace, Value string
}

func Validate(sources []Source) error {
	if len(sources) > 16 {
		return errors.New("too many customer session sources")
	}
	ids, positions := make(map[string]bool), make(map[string]bool)
	for _, source := range sources {
		if !validIdentifier(source.ID) || source.Group != "" && !validIdentifier(source.Group) || ids[source.ID] {
			return errors.New("invalid or duplicate session source identity")
		}
		ids[source.ID] = true
		name := source.Name
		switch source.Kind {
		case Header:
			name = strings.ToLower(name)
			if !headerName(name) || protectedName(name) {
				return errors.New("invalid customer session header")
			}
		case Query:
			if !opaqueName(name) || protectedName(strings.ToLower(name)) {
				return errors.New("invalid customer session query parameter")
			}
		case JSON:
			parts := strings.Split(name, ".")
			if len(parts) > 6 || len(name) > 256 {
				return errors.New("customer session JSON path is too long")
			}
			for _, part := range parts {
				if !opaqueName(part) || protectedName(strings.ToLower(part)) || strings.ContainsAny(part, "[]") {
					return errors.New("invalid customer session JSON object path")
				}
			}
		default:
			return fmt.Errorf("unknown customer session source kind")
		}
		position := source.Kind + ":" + name
		if positions[position] {
			return errors.New("duplicate customer session source location")
		}
		positions[position] = true
	}
	return nil
}

func Resolve(sources []Source, input Input) Fact {
	if Validate(sources) != nil {
		return Fact{State: Invalid}
	}
	var body []byte
	bodyLoaded := false
	for _, source := range sources {
		var value, state string
		switch source.Kind {
		case Header:
			var values []string
			for name, candidates := range input.Headers {
				if strings.EqualFold(name, source.Name) {
					values = append(values, candidates...)
				}
			}
			value, state = oneValue(values)
		case Query:
			value, state = oneValue(input.Query[source.Name])
		case JSON:
			if !bodyLoaded {
				bodyLoaded = true
				if input.Body == nil {
					return Fact{State: Invalid, SourceID: source.ID}
				}
				var err error
				body, err = input.Body()
				if err != nil || len(body) > maxBody || !utf8.Valid(body) {
					return Fact{State: Invalid, SourceID: source.ID}
				}
			}
			if len(body) == 0 {
				continue
			}
			value, state = jsonValue(body, strings.Split(source.Name, "."))
		}
		switch state {
		case Invalid:
			return Fact{State: Invalid, SourceID: source.ID}
		case Available:
			namespace := "source:" + source.ID
			if source.Group != "" {
				namespace = "group:" + source.Group
			}
			return Fact{State: Available, SourceID: source.ID, Namespace: namespace, Value: value}
		}
	}
	return Fact{State: Missing}
}

func oneValue(values []string) (string, string) {
	switch len(values) {
	case 0:
		return "", Missing
	case 1:
		text := values[0]
		if text == "" {
			return "", Missing
		}
		if len(text) <= 512 && utf8.ValidString(text) && !strings.ContainsRune(text, 0) {
			return text, Available
		}
	}
	return "", Invalid
}

func jsonValue(raw []byte, path []string) (string, string) {
	for _, segment := range path {
		member, state := selectMember(raw, segment)
		if state != Available {
			return "", state
		}
		if bytes.Equal(member, []byte("null")) {
			return "", Missing
		}
		raw = member
	}
	if !observation.ValidJSONString(raw) {
		return "", Invalid
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", Invalid
	}
	return oneValue([]string{value})
}

func selectMember(raw []byte, name string) ([]byte, string) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, Invalid
	}
	var result json.RawMessage
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, Invalid
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, Invalid
		}
		if key == name {
			if result != nil {
				return nil, Invalid
			}
			result = value
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, Invalid
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, Invalid
	}
	if result == nil {
		return nil, Missing
	}
	return result, Available
}

func validIdentifier(value string) bool {
	if value == "" || len(value) > 100 {
		return false
	}
	for _, char := range value {
		if char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' ||
			char >= '0' && char <= '9' || char == '_' || char == '-' || char == '.' {
			continue
		}
		return false
	}
	return true
}

func opaqueName(value string) bool {
	return value != "" && len(value) <= 128 && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n")
}

func headerName(name string) bool {
	if len(name) == 0 || len(name) > 128 {
		return false
	}
	for i := range len(name) {
		char := name[i]
		if !(char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || strings.ContainsRune("!#$%&'*+-.^_|~", rune(char))) {
			return false
		}
	}
	return true
}

func protectedName(name string) bool {
	switch name {
	case "authorization", "proxy-authorization", "cookie", "cookie2", "set-cookie", "x-api-key", "x-goog-api-key", "api-key",
		"api_key", "apikey", "key", "access_token", "token", "previous_response_id":
		return true
	}
	return false
}
