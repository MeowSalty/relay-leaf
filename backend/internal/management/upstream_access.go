package management

import (
	"context"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
)

// EffectiveConnection describes the resolved base URL and display endpoint URLs
// for a single native interface on an upstream.
type EffectiveConnection struct {
	BaseURL   string                             `json:"base_url"`
	Inherited bool                               `json:"inherited"`
	URLs      map[database.NativeEndpoint]string `json:"urls"`
}

// UpstreamItem pairs a saved upstream configuration with its computed effective
// connection URLs.
type UpstreamItem struct {
	database.Upstream
	EffectiveConnections map[database.NativeInterface]EffectiveConnection `json:"effective_connections"`
}

type upstreamItem = UpstreamItem

func viewUpstream(upstream database.Upstream) (UpstreamItem, error) {
	if upstream.Labels == nil {
		upstream.Labels = []string{}
	}
	if upstream.PolicyBindings == nil {
		upstream.PolicyBindings = []database.PolicyBinding{}
	}
	normalizedConnections := make(map[database.NativeInterface]database.UpstreamConnection, len(upstream.Connections))
	effectiveConnections := make(map[database.NativeInterface]EffectiveConnection, len(upstream.Connections))
	for native, declared := range upstream.Connections {
		if declared.Endpoints == nil {
			declared.Endpoints = map[database.NativeEndpoint]string{}
		}
		normalizedConnections[native] = declared

		connection, _ := upstream.EffectiveConnection(native)
		effective := EffectiveConnection{
			BaseURL:   connection.BaseURL,
			Inherited: declared.BaseURL == "",
			URLs:      make(map[database.NativeEndpoint]string, len(declared.Endpoints)),
		}
		for operation, path := range declared.Endpoints {
			address, err := database.UpstreamEndpointDisplayURL(connection.BaseURL, path)
			if err != nil {
				return UpstreamItem{}, err
			}
			effective.URLs[operation] = address
		}
		effectiveConnections[native] = effective
	}
	upstream.Connections = normalizedConnections
	return UpstreamItem{
		Upstream:             upstream,
		EffectiveConnections: effectiveConnections,
	}, nil
}

// CredentialItem pairs a saved upstream credential with its resolved effective
// authentication and non-reversible material identifiers.
type CredentialItem struct {
	database.UpstreamCredential
	EffectiveAuthentication map[database.NativeInterface]database.EffectiveUpstreamAuth `json:"effective_authentication"`
	MaterialSet             bool                                                        `json:"material_set"`
	MaterialHint            string                                                      `json:"material_hint,omitempty"`
	MaterialFingerprint     string                                                      `json:"material_fingerprint"`
}

type credentialItem = CredentialItem

func viewCredential(view database.UpstreamCredentialView) CredentialItem {
	cred := view.UpstreamCredential
	if cred.Labels == nil {
		cred.Labels = []string{}
	}
	if cred.PolicyBindings == nil {
		cred.PolicyBindings = []database.PolicyBinding{}
	}
	if cred.Authentication == nil {
		cred.Authentication = map[database.NativeInterface]database.UpstreamAuth{}
	}
	if cred.ModelAccess == nil {
		cred.ModelAccess = map[database.NativeInterface]database.ModelAccess{}
	}
	effectiveAuth := view.EffectiveAuthentication
	if effectiveAuth == nil {
		effectiveAuth = map[database.NativeInterface]database.EffectiveUpstreamAuth{}
	}
	return CredentialItem{
		UpstreamCredential:      cred,
		EffectiveAuthentication: effectiveAuth,
		MaterialSet:             true,
		MaterialHint:            view.MaterialHint,
		MaterialFingerprint:     view.MaterialFingerprint,
	}
}

// UpstreamAccessRequest is the request body for POST /upstream-access.
type UpstreamAccessRequest struct {
	Upstream    database.UpstreamConfig `json:"upstream"`
	Credentials []CredentialInput       `json:"credentials"`
}

// UpstreamAccessInput wraps UpstreamAccessRequest for Huma registration.
type UpstreamAccessInput struct {
	Body UpstreamAccessRequest
}

// UpstreamAccessCreatedBody is the 201 Created response body for POST /upstream-access.
type UpstreamAccessCreatedBody struct {
	UpstreamID     int64                                           `json:"upstream_id,string"`
	CredentialIDs  []string                                        `json:"credential_ids"`
	Result         OperationResult                                 `json:"result"`
	Qualifications map[string]database.UpstreamAccessQualification `json:"qualifications"`
}

// UpstreamAccessCreatedResponse wraps UpstreamAccessCreatedBody for Huma registration.
type UpstreamAccessCreatedResponse struct {
	Body UpstreamAccessCreatedBody
}

func (s *Server) registerUpstreamAccessRoutes() {
	registerOp(s, huma.Operation{
		OperationID:   "createUpstreamAccess",
		Method:        http.MethodPost,
		Path:          "/upstream-access",
		Summary:       "Create an upstream and its credentials atomically",
		Tags:          []string{"Upstreams"},
		DefaultStatus: http.StatusCreated,
	}, routeOption{access: accessTokenConfigWrite, protected: true}, s.createUpstreamAccess)
}

func (s *Server) createUpstreamAccess(ctx context.Context, input *UpstreamAccessInput) (*UpstreamAccessCreatedResponse, error) {
	if input.Body.Credentials == nil {
		return nil, errInvalidInput
	}
	credentials := make([]database.NewUpstreamCredential, len(input.Body.Credentials))
	for i, credential := range input.Body.Credentials {
		credentials[i] = credential.declaration()
	}
	var group database.UpstreamAccessGroup
	resultState, err := s.applyChangeTargets(ctx, func() error {
		var err error
		group, err = s.store.CreateUpstreamAccessGroup(ctx, input.Body.Upstream, credentials)
		return err
	}, func() []gateway.PublicationTarget {
		targets := make([]gateway.PublicationTarget, 0, len(group.CredentialIDs))
		for _, id := range group.CredentialIDs {
			targets = append(targets, gateway.PublicationTarget{Kind: "upstream_access", ID: id})
		}
		return targets
	})
	if err != nil {
		return nil, err
	}
	fallback := UpstreamAccessCreatedBody{
		UpstreamID:     group.UpstreamID,
		CredentialIDs:  stringsOfIDs(group.CredentialIDs),
		Result:         resultState,
		Qualifications: make(map[string]database.UpstreamAccessQualification, len(group.CredentialIDs)),
	}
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
		if qualification.RequestProfiles == nil {
			qualification.RequestProfiles = []database.RequestProfileReference{}
		}
		if qualification.Gaps == nil {
			qualification.Gaps = []database.UpstreamAccessGap{}
		}
		qualifications[key] = qualification
	}
	setProtectedFallback(ctx, http.StatusCreated, fallback)
	result := fallback
	result.Qualifications = qualifications
	return &UpstreamAccessCreatedResponse{Body: result}, nil
}

func unknownQualification() database.UpstreamAccessQualification {
	return database.UpstreamAccessQualification{
		State:           "unknown",
		RequestProfiles: []database.RequestProfileReference{},
		Gaps:            []database.UpstreamAccessGap{},
	}
}
