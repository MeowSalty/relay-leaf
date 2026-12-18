package management

import (
	"net/http"
	"strconv"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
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
	EffectiveAuthentication map[database.NativeInterface]database.EffectiveUpstreamAuth `json:"effective_authentication,omitempty"`
	MaterialSet             bool                                                        `json:"material_set"`
	MaterialHint            string                                                      `json:"material_hint,omitempty"`
	MaterialFingerprint     string                                                      `json:"material_fingerprint"`
}

func viewCredential(view database.UpstreamCredentialView) credentialItem {
	return credentialItem{
		UpstreamCredential:      view.UpstreamCredential,
		EffectiveAuthentication: view.EffectiveAuthentication,
		MaterialSet:             true,
		MaterialHint:            view.MaterialHint,
		MaterialFingerprint:     view.MaterialFingerprint,
	}
}

func (s *Server) createUpstreamAccess(w http.ResponseWriter, req *http.Request) response {
	var input struct {
		Upstream    database.UpstreamConfig `json:"upstream"`
		Credentials []credentialInput       `json:"credentials"`
	}
	if err := decode(w, req, &input); err != nil {
		return response{err: err}
	}
	if input.Credentials == nil {
		return response{err: errInvalidInput}
	}
	ctx := req.Context()
	credentials := make([]database.NewUpstreamCredential, len(input.Credentials))
	for i, credential := range input.Credentials {
		credentials[i] = credential.declaration()
	}
	var group database.UpstreamAccessGroup
	state, err := s.runtime.Change(ctx, func() error {
		var err error
		group, err = s.store.CreateUpstreamAccessGroup(ctx, input.Upstream, credentials)
		return err
	}, func() []gateway.PublicationTarget {
		targets := make([]gateway.PublicationTarget, 0, len(group.CredentialIDs))
		for _, id := range group.CredentialIDs {
			targets = append(targets, gateway.PublicationTarget{Kind: "upstream_access", ID: id})
		}
		return targets
	})
	s.logConfigChange(ctx, state, err)
	if err != nil {
		return response{err: err}
	}
	type accessResult struct {
		UpstreamID     int64                                           `json:"upstream_id,string"`
		CredentialIDs  []string                                        `json:"credential_ids"`
		Result         operationResult                                 `json:"result"`
		Qualifications map[string]database.UpstreamAccessQualification `json:"qualifications"`
	}
	fallback := accessResult{group.UpstreamID, stringsOfIDs(group.CredentialIDs), saved(state), make(map[string]database.UpstreamAccessQualification)}
	qualifications := make(map[string]database.UpstreamAccessQualification, len(group.CredentialIDs))
	meta := auditMetaFromContext(ctx)
	for _, id := range group.CredentialIDs {
		key := strconv.FormatInt(id, 10)
		fallback.Qualifications[key] = unknownQualification()
		qualification, err := s.store.UpstreamAccessQualification(ctx, id)
		if err != nil {
			logging.FromContext(ctx).Warn("management.upstream_access.qualification_degraded",
				"account_id", meta.accountID,
				"upstream_id", group.UpstreamID,
				"credential_id", id,
				"err", logging.SanitizeError(err),
			)
			qualification = unknownQualification()
		}
		qualifications[key] = qualification
	}
	result := fallback
	result.Qualifications = qualifications
	return response{status: http.StatusCreated, value: result, protected: true, fallback: fallback}
}

func unknownQualification() database.UpstreamAccessQualification {
	return database.UpstreamAccessQualification{State: "unknown", RequestProfiles: []database.RequestProfileReference{}, Gaps: []database.UpstreamAccessGap{}}
}
