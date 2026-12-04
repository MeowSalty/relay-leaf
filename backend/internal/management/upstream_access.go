package management

import (
	"net/http"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
)

type effectiveConnection struct {
	BaseURL   string                             `json:"base_url"`
	Inherited bool                               `json:"inherited"`
	URLs      map[database.NativeEndpoint]string `json:"urls"`
}

type upstreamItem struct {
	database.Upstream
	EffectiveConnections map[database.NativeInterface]effectiveConnection `json:"effective_connections"`
}

func viewUpstream(upstream database.Upstream) (upstreamItem, error) {
	item := upstreamItem{Upstream: upstream, EffectiveConnections: make(map[database.NativeInterface]effectiveConnection, len(upstream.Connections))}
	for native, declared := range upstream.Connections {
		connection, _ := upstream.EffectiveConnection(native)
		effective := effectiveConnection{BaseURL: connection.BaseURL, Inherited: declared.BaseURL == "", URLs: make(map[database.NativeEndpoint]string, len(declared.Endpoints))}
		for operation, path := range declared.Endpoints {
			address, err := database.UpstreamEndpointDisplayURL(connection.BaseURL, path)
			if err != nil {
				return upstreamItem{}, err
			}
			effective.URLs[operation] = address
		}
		item.EffectiveConnections[native] = effective
	}
	return item, nil
}

type credentialItem struct {
	database.UpstreamCredential
	MaterialSet bool `json:"material_set"`
}

func (s *Server) createUpstreamAccess(w http.ResponseWriter, req *http.Request) response {
	var input struct {
		Upstream   database.UpstreamConfig `json:"upstream"`
		Credential credentialInput         `json:"credential"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	if input.Credential.UpstreamID != 0 {
		return response{err: errInvalidInput}
	}
	ctx := req.Context()
	var ids database.UpstreamAccessIDs
	state, err := s.runtime.Change(ctx, func() error {
		var err error
		ids, err = s.store.CreateUpstreamAccess(ctx, input.Upstream, input.Credential.declaration())
		return err
	}, func() []gateway.PublicationTarget {
		return []gateway.PublicationTarget{{Kind: "upstream_access", ID: ids.CredentialID}}
	})
	if err != nil {
		return response{err: err}
	}
	type accessResult struct {
		database.UpstreamAccessIDs
		Result        operationResult                      `json:"result"`
		Qualification database.UpstreamAccessQualification `json:"qualification"`
	}
	fallback := accessResult{ids, saved(state), unknownQualification()}
	qualification, err := s.store.UpstreamAccessQualification(ctx, ids.CredentialID)
	if err != nil {
		return writeResult(http.StatusCreated, fallback, nil)
	}
	return response{status: http.StatusCreated, value: accessResult{ids, saved(state), qualification}, protected: true, fallback: fallback}
}

func unknownQualification() database.UpstreamAccessQualification {
	return database.UpstreamAccessQualification{State: "unknown", RequestProfiles: []database.RequestProfileReference{}, Gaps: []database.UpstreamAccessGap{}}
}
