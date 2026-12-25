package management

import (
	"bytes"
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"relay-leaf/backend/internal/catalog"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/observation"
	"relay-leaf/backend/internal/policy"
	"relay-leaf/backend/internal/sessionkey"
)

const schemaRefPrefix = "#/components/schemas/"

// AccessPolicy declares who can invoke a management operation.
type AccessPolicy uint8

const (
	accessSessionOnly AccessPolicy = iota
	accessPublic
	accessStatusDual // public unauthenticated OR any authenticated session/token
	accessTokenOnly
	accessTokenRead
	accessTokenConfigWrite
)

// ProblemCode enumerates machine-readable management error codes.
type ProblemCode string

const (
	CodeInvalidInput           ProblemCode = "invalid_input"
	CodeAuthenticationRequired ProblemCode = "authentication_required"
	CodeForbidden              ProblemCode = "forbidden"
	CodeNotFound               ProblemCode = "not_found"
	CodeMethodNotAllowed       ProblemCode = "method_not_allowed"
	CodeConflict               ProblemCode = "conflict"
	CodeEditBaseline           ProblemCode = "edit_baseline"
	CodeCommitUnknown          ProblemCode = "commit_unknown"
	CodeCatalogFetchFailed     ProblemCode = "catalog_fetch_failed"
	CodeIncompatibleDatabase   ProblemCode = "incompatible_database"
	CodeUnavailable            ProblemCode = "unavailable"
	CodeInternalError          ProblemCode = "internal_error"
)

// ProblemDetails contains structured machine-readable error metadata attached
// to RFC 9457 Problem responses.
type ProblemDetails struct {
	Reason            string                      `json:"reason,omitempty"`
	Env               string                      `json:"env,omitempty"`
	Kind              catalog.UpstreamFailureKind `json:"kind,omitempty"`
	UpstreamStatus    int                         `json:"upstream_status,omitempty"`
	GatewayKeyIDs     []string                    `json:"gateway_key_ids,omitempty"`
	UpstreamIDs       []string                    `json:"upstream_ids,omitempty"`
	CredentialIDs     []string                    `json:"credential_ids,omitempty"`
	RequestProfileIDs []string                    `json:"request_profile_ids,omitempty"`
}

// Problem implements RFC 9457 Problem Details (application/problem+json) with
// RelayLeaf extension fields (`code`, `field`, `line`, `column`, `details`).
type Problem struct {
	Type    string          `json:"type" example:"about:blank"`
	Title   string          `json:"title" example:"Bad Request"`
	Status  int             `json:"status" example:"400"`
	Detail  string          `json:"detail"`
	Code    ProblemCode     `json:"code" enum:"invalid_input,authentication_required,forbidden,not_found,method_not_allowed,conflict,edit_baseline,commit_unknown,catalog_fetch_failed,incompatible_database,unavailable,internal_error"`
	Field   string          `json:"field,omitempty"`
	Line    int             `json:"line,omitempty"`
	Column  int             `json:"column,omitempty"`
	Details *ProblemDetails `json:"details,omitempty"`
}

func (p *Problem) Error() string {
	return p.Detail
}

func (p *Problem) GetStatus() int {
	return p.Status
}

func (p *Problem) ContentType(ct string) string {
	if ct == "application/json" {
		return "application/problem+json"
	}
	return ct
}

func newProblem(status int, code ProblemCode, detail string) *Problem {
	return &Problem{
		Type:   "about:blank",
		Title:  http.StatusText(status),
		Status: status,
		Detail: detail,
		Code:   code,
	}
}

func init() {
	huma.DefaultArrayNullable = false
	huma.NewError = func(status int, msg string, errs ...error) huma.StatusError {
		// Normalize Huma validation errors (422) and media-type/body errors to
		// RelayLeaf's management HTTP contract (400 invalid_input).
		if status == http.StatusUnprocessableEntity || status == http.StatusUnsupportedMediaType || status == http.StatusRequestEntityTooLarge {
			status = http.StatusBadRequest
		}
		code := problemCodeForStatus(status)
		detail := msg
		field := ""
		for _, err := range errs {
			if err == nil {
				continue
			}
			if ed, ok := err.(huma.ErrorDetailer); ok {
				d := ed.ErrorDetail()
				if d != nil {
					if field == "" && d.Location != "" {
						field = normalizeHumaLocation(d.Location)
					}
					if d.Message != "" && (detail == "" || detail == "validation failed") {
						detail = d.Message
					}
				}
			} else if detail == "" || detail == "validation failed" {
				detail = err.Error()
			}
		}
		if detail == "" {
			detail = http.StatusText(status)
		}
		p := newProblem(status, code, detail)
		p.Field = field
		return p
	}
}

func problemCodeForStatus(status int) ProblemCode {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusUnsupportedMediaType, http.StatusRequestEntityTooLarge:
		return CodeInvalidInput
	case http.StatusUnauthorized:
		return CodeAuthenticationRequired
	case http.StatusForbidden:
		return CodeForbidden
	case http.StatusNotFound:
		return CodeNotFound
	case http.StatusMethodNotAllowed:
		return CodeMethodNotAllowed
	case http.StatusConflict:
		return CodeConflict
	case http.StatusBadGateway, http.StatusGatewayTimeout, http.StatusRequestTimeout:
		return CodeCatalogFetchFailed
	case http.StatusServiceUnavailable:
		return CodeUnavailable
	default:
		if status >= 500 {
			return CodeInternalError
		}
		return CodeInvalidInput
	}
}

var bracketIndexRe = regexp.MustCompile(`\[(\d+)\]`)

func normalizeHumaLocation(loc string) string {
	loc = strings.TrimPrefix(loc, "body.")
	loc = strings.TrimPrefix(loc, "query.")
	loc = strings.TrimPrefix(loc, "path.")
	loc = strings.TrimPrefix(loc, "header.")
	if loc == "body" {
		return ""
	}
	loc = bracketIndexRe.ReplaceAllString(loc, ".$1")
	// Collapse FieldEdit[T]'s `.value` wrapper so schema validation errors on
	// PATCH fields report the same logical field path as domain validators.
	loc = strings.ReplaceAll(loc, ".value.", ".")
	loc = strings.TrimSuffix(loc, ".value")
	// Primitive scope array items belong to the top-level `scopes` field.
	if strings.HasPrefix(loc, "scopes.") {
		return "scopes"
	}
	return loc
}

// ---------------------------------------------------------------------------
// Shared DTO and response types for management domain handlers
// ---------------------------------------------------------------------------

// OperationResult reports persistence and runtime publication outcome.
type OperationResult struct {
	Persistence string             `json:"persistence" enum:"saved"`
	Application gateway.ApplyState `json:"application"`
}

func saved(state gateway.ApplyState) OperationResult {
	return OperationResult{Persistence: "saved", Application: state}
}

// ResultBody is the standard body for operations returning only an OperationResult.
type ResultBody struct {
	Result OperationResult `json:"result"`
}

// ResultResponse is a Huma response wrapping ResultBody.
type ResultResponse struct {
	Body ResultBody
}

// CreatedIDBody is the standard 201 Created body for single-resource creation.
type CreatedIDBody struct {
	ID     string          `json:"id"`
	Result OperationResult `json:"result"`
}

// CreatedIDResponse is a Huma response wrapping CreatedIDBody.
type CreatedIDResponse struct {
	Body CreatedIDBody
}

// IDPathInput is a reusable input struct for routes taking only `{id}` in path.
type IDPathInput struct {
	ID string `path:"id"`
}

// RestrictionStateRequest is the request body for POST /{upstreams,credentials,gateway-keys}/{id}/state.
type RestrictionStateRequest struct {
	Baseline database.EditMark `json:"baseline"`
	Enabled  *bool             `json:"enabled" nullable:"false"`
	Abort    bool              `json:"abort,omitempty"`
}

// RestrictionStateInput combines `{id}` path parameter with RestrictionStateRequest body.
type RestrictionStateInput struct {
	ID   string `path:"id"`
	Body RestrictionStateRequest
}

// RestrictionStateBody is the response body for restriction state updates.
type RestrictionStateBody struct {
	Result      OperationResult           `json:"result"`
	Restriction gateway.RestrictionResult `json:"restriction"`
}

// RestrictionStateResponse is a Huma response wrapping RestrictionStateBody.
type RestrictionStateResponse struct {
	Body RestrictionStateBody
}

// SecretMaterialBody returns sensitive credential or gateway key material.
type SecretMaterialBody struct {
	Material string `json:"material"`
}

// SecretMaterialResponse is a Huma response wrapping SecretMaterialBody.
type SecretMaterialResponse struct {
	Body SecretMaterialBody
}

// SecretPasswordBody returns sensitive outbound proxy password material.
type SecretPasswordBody struct {
	Password string `json:"password"`
}

// SecretPasswordResponse is a Huma response wrapping SecretPasswordBody.
type SecretPasswordResponse struct {
	Body SecretPasswordBody
}

// EmptyBodyResponse represents an empty HTTP response (typically 204 No Content).
type EmptyBodyResponse struct{}

// ---------------------------------------------------------------------------
// Request lifecycle & context helpers
// ---------------------------------------------------------------------------

// requestOutcome tracks final status/account/auth metadata for structured
// request completion logging in ServeHTTP and ServeMux 405/404 interception.
type requestOutcome struct {
	handled   bool
	status    int
	accountID string
	authKind  string
	tokenID   string
	errorCode string
}

type requestOutcomeKey struct{}
type httpRequestKey struct{}
type httpResponseKey struct{}
type fallbackPayloadKey struct{}
type authContextKey struct{}

func outcomeFromContext(ctx context.Context) *requestOutcome {
	o, _ := ctx.Value(requestOutcomeKey{}).(*requestOutcome)
	return o
}

func rawRequestFromContext(ctx context.Context) *http.Request {
	r, _ := ctx.Value(httpRequestKey{}).(*http.Request)
	return r
}

func rawResponseFromContext(ctx context.Context) http.ResponseWriter {
	w, _ := ctx.Value(httpResponseKey{}).(http.ResponseWriter)
	return w
}

type fallbackHolder struct {
	status  int
	payload any
}

func setProtectedFallback(ctx context.Context, status int, payload any) {
	if h, ok := ctx.Value(fallbackPayloadKey{}).(*fallbackHolder); ok && h != nil {
		h.status = status
		h.payload = payload
	}
}

func withAdminAuth(ctx context.Context, auth database.AdminAuthorization) context.Context {
	return context.WithValue(ctx, authContextKey{}, auth)
}

func adminAuthFromContext(ctx context.Context) (database.AdminAuthorization, bool) {
	auth, ok := ctx.Value(authContextKey{}).(database.AdminAuthorization)
	return auth, ok
}

// ---------------------------------------------------------------------------
// Operation registration helpers
// ---------------------------------------------------------------------------

// Metadata keys stored in huma.Operation.Metadata.
const (
	metaAccessPolicy      = "relay_access"
	metaProtected         = "relay_protected"
	metaOptionalEmptyBody = "relay_optional_empty_body"
)

type routeOption struct {
	access    AccessPolicy
	protected bool
}

func (s *Server) registerRoute(op huma.Operation, opt routeOption) huma.Operation {
	if op.Metadata == nil {
		op.Metadata = map[string]any{}
	}
	op.Metadata[metaAccessPolicy] = opt.access
	op.Metadata[metaProtected] = opt.protected
	if op.MaxBodyBytes == 0 {
		op.MaxBodyBytes = maxAdminBody
	}
	if op.BodyReadTimeout == 0 {
		op.BodyReadTimeout = 30 * time.Second
	}
	switch opt.access {
	case accessPublic:
		op.Security = []map[string][]string{{}}
	case accessStatusDual:
		op.Security = []map[string][]string{
			{},
			{"sessionCookie": {}},
			{"adminToken": {}},
		}
	case accessSessionOnly:
		op.Security = []map[string][]string{{"sessionCookie": {}}}
	case accessTokenOnly:
		op.Security = []map[string][]string{{"adminToken": {}}}
	case accessTokenRead:
		op.Security = []map[string][]string{
			{"sessionCookie": {}},
			{"adminToken": {database.AdminTokenScopeRead}},
		}
	case accessTokenConfigWrite:
		op.Security = []map[string][]string{
			{"sessionCookie": {}},
			{"adminToken": {database.AdminTokenScopeConfigWrite}},
		}
	}
	return op
}

func registerOp[I, O any](
	s *Server,
	op huma.Operation,
	opt routeOption,
	handler func(context.Context, *I) (*O, error),
) {
	op = s.registerRoute(op, opt)
	// Pre-build request body schema so shared response/request structs clone
	// into `<Name>Input` refs while request-only structs keep their canonical
	// component schema names and `required` lists BEFORE huma.Register captures `inSchema`.
	if f, ok := reflect.TypeFor[I]().FieldByName("Body"); ok {
		reg := s.api.OpenAPI().Components.Schemas
		if op.RequestBody == nil {
			op.RequestBody = &huma.RequestBody{}
		}
		if op.RequestBody.Content == nil {
			op.RequestBody.Content = map[string]*huma.MediaType{}
		}
		if f.Tag.Get("required") == "true" || (f.Type.Kind() != reflect.Pointer && f.Type.Kind() != reflect.Interface) {
			op.RequestBody.Required = true
		}
		if op.RequestBody.Content["application/json"] == nil || op.RequestBody.Content["application/json"].Schema == nil {
			hint := op.OperationID + "Request"
			if nameHint := f.Tag.Get("nameHint"); nameHint != "" {
				hint = nameHint
			}
			rawSchema := huma.SchemaFromField(reg, f, hint)
			schema := rawSchema
			if !isSchemaProviderType(f.Type) {
				schema = adaptRequestSchema(reg, rawSchema)
			}
			op.RequestBody.Content["application/json"] = &huma.MediaType{Schema: schema}
		}
	}
	huma.Register(s.api, op, func(ctx context.Context, input *I) (*O, error) {
		out, err := handler(ctx, input)
		if err != nil {
			return nil, s.toProblem(ctx, err)
		}
		return out, nil
	})
}

// registerNoBodyOp registers a POST/action operation accepting either a truly
// empty body (no Content-Type required) or `{}` with `application/json`, while
// rejecting unknown fields, trailing JSON tokens, non-object JSON, oversized
// payloads (>2 MiB), and non-JSON Content-Type headers.
func registerNoBodyOp[I, O any](
	s *Server,
	op huma.Operation,
	opt routeOption,
	handler func(context.Context, *I) (*O, error),
) {
	op = s.registerRoute(op, opt)
	op.Metadata[metaOptionalEmptyBody] = true
	op.SkipValidateBody = true
	if op.RequestBody == nil {
		emptyObj := &huma.Schema{
			Type:                 huma.TypeObject,
			AdditionalProperties: false,
		}
		emptyObj.PrecomputeMessages()
		op.RequestBody = &huma.RequestBody{
			Required: false,
			Content: map[string]*huma.MediaType{
				"application/json": {Schema: emptyObj},
			},
		}
	}
	huma.Register(s.api, op, func(ctx context.Context, input *I) (*O, error) {
		out, err := handler(ctx, input)
		if err != nil {
			return nil, s.toProblem(ctx, err)
		}
		return out, nil
	})
}

func isSchemaProviderType(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.Implements(schemaProviderType) || reflect.PointerTo(t).Implements(schemaProviderType)
}

// ---------------------------------------------------------------------------
// Response writers & ServeMux 405/404 interception
// ---------------------------------------------------------------------------

// muxGuardWriter intercepts Go 1.22+ ServeMux direct responses (405 Method Not
// Allowed, 404 Not Found, or clean-path redirects) that bypass Huma middleware
// and handleUnmatched, preventing plain-text writes or unauthenticated `Allow`
// header leakage.
type muxGuardWriter struct {
	http.ResponseWriter
	outcome     *requestOutcome
	scratch     http.Header
	intercepted bool
	status      int
	allow       string
}

func newMuxGuardWriter(w http.ResponseWriter, outcome *requestOutcome) *muxGuardWriter {
	return &muxGuardWriter{
		ResponseWriter: w,
		outcome:        outcome,
		scratch:        make(http.Header),
	}
}

func (g *muxGuardWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *muxGuardWriter) Header() http.Header {
	if g.outcome.handled {
		return g.ResponseWriter.Header()
	}
	return g.scratch
}

func (g *muxGuardWriter) WriteHeader(code int) {
	if g.outcome.handled {
		g.ResponseWriter.WriteHeader(code)
		return
	}
	if !g.intercepted {
		g.intercepted = true
		g.status = code
		g.allow = g.scratch.Get("Allow")
	}
}

func (g *muxGuardWriter) Write(p []byte) (int, error) {
	if g.outcome.handled {
		return g.ResponseWriter.Write(p)
	}
	if !g.intercepted {
		g.WriteHeader(http.StatusOK)
	}
	return len(p), nil
}

// bufferedResponseWriter captures headers, status, and body written by a Huma
// handler so DeliverAdmin can verify authorization under the DB lock before
// any bytes leave the server.
type bufferedResponseWriter struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func newBufferedResponseWriter() *bufferedResponseWriter {
	return &bufferedResponseWriter{header: make(http.Header)}
}

func (b *bufferedResponseWriter) Header() http.Header {
	return b.header
}

func (b *bufferedResponseWriter) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *bufferedResponseWriter) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.buf.Write(p)
}

func (b *bufferedResponseWriter) flushTo(w http.ResponseWriter) {
	dst := w.Header()
	for k, vals := range b.header {
		dst[k] = append([]string(nil), vals...)
	}
	status := b.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if b.buf.Len() > 0 {
		_, _ = w.Write(b.buf.Bytes())
	}
}

// embeddedHumaContext avoids Go's field/method name collision between an
// embedded `huma.Context` field named `Context` and its `Context() context.Context` method.
type embeddedHumaContext huma.Context

// bufferedHumaContext wraps a huma.Context so response writes go to a
// bufferedResponseWriter while reads still come from the underlying request.
type bufferedHumaContext struct {
	embeddedHumaContext
	buf *bufferedResponseWriter
}

func (c *bufferedHumaContext) Unwrap() huma.Context {
	return c.embeddedHumaContext
}

func (c *bufferedHumaContext) SetStatus(code int) {
	c.buf.WriteHeader(code)
}

func (c *bufferedHumaContext) Status() int {
	return c.buf.status
}

func (c *bufferedHumaContext) SetHeader(name, value string) {
	c.buf.Header().Set(name, value)
}

func (c *bufferedHumaContext) AppendHeader(name, value string) {
	c.buf.Header().Add(name, value)
}

func (c *bufferedHumaContext) BodyWriter() io.Writer {
	return c.buf
}

func (c *bufferedHumaContext) WithContext(ctx context.Context) huma.Context {
	return &bufferedHumaContext{embeddedHumaContext: huma.WithContext(c.embeddedHumaContext, ctx), buf: c.buf}
}

type outcomeRecorder struct {
	http.ResponseWriter
	outcome *requestOutcome
	status  int
	buf     bytes.Buffer
	capture bool
}

func (r *outcomeRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

func (r *outcomeRecorder) WriteHeader(code int) {
	if r.status != 0 {
		return
	}
	r.status = code
	if r.outcome != nil {
		r.outcome.status = code
	}
	r.capture = code >= 400
	r.ResponseWriter.WriteHeader(code)
}

func (r *outcomeRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.WriteHeader(http.StatusOK)
	}
	if r.capture && r.buf.Len() < 4096 {
		r.buf.Write(p)
		recordProblemOutcome(r.outcome, r.status, r.buf.Bytes())
	}
	return r.ResponseWriter.Write(p)
}

type statusCapturingHumaContext struct {
	embeddedHumaContext
	rec *outcomeRecorder
}

func (c *statusCapturingHumaContext) Unwrap() huma.Context {
	return c.embeddedHumaContext
}

func (c *statusCapturingHumaContext) SetStatus(code int) {
	c.rec.WriteHeader(code)
}

func (c *statusCapturingHumaContext) Status() int {
	return c.rec.status
}

func (c *statusCapturingHumaContext) BodyWriter() io.Writer {
	return c.rec
}

func (c *statusCapturingHumaContext) WithContext(ctx context.Context) huma.Context {
	return &statusCapturingHumaContext{embeddedHumaContext: huma.WithContext(c.embeddedHumaContext, ctx), rec: c.rec}
}

func recordProblemOutcome(outcome *requestOutcome, status int, body []byte) {
	if outcome == nil {
		return
	}
	outcome.status = status
	if status < 400 || len(body) == 0 {
		return
	}
	var p struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &p) == nil && p.Code != "" {
		outcome.errorCode = p.Code
	}
}

// ---------------------------------------------------------------------------
// Custom Huma Registry (recursive schema patching & OpenAPI 3.1 fidelity)
// ---------------------------------------------------------------------------

// managementRegistry implements huma.Registry directly (rather than wrapping
// huma.NewMapRegistry) so that every recursive SchemaFromType call routes back
// through managementRegistry.Schema instead of bypassing it on nested structs,
// maps, slices, and FieldEdit[T] fields.
type managementRegistry struct {
	prefix     string
	schemas    map[string]*huma.Schema
	types      map[string]reflect.Type
	seen       map[reflect.Type]bool
	aliases    map[reflect.Type]reflect.Type
	namer      func(reflect.Type, string) string
	customRefs map[string]bool
	inputRefs  map[string]string
}

var _ huma.Registry = (*managementRegistry)(nil)

func newManagementRegistry(prefix string, namer func(reflect.Type, string) string) *managementRegistry {
	return &managementRegistry{
		prefix:     prefix,
		schemas:    map[string]*huma.Schema{},
		types:      map[string]reflect.Type{},
		seen:       map[reflect.Type]bool{},
		aliases:    map[reflect.Type]reflect.Type{},
		namer:      namer,
		customRefs: map[string]bool{},
		inputRefs:  map[string]string{},
	}
}

var (
	nativeEndpointType  = reflect.TypeFor[database.NativeEndpoint]()
	timeType            = reflect.TypeFor[time.Time]()
	schemaProviderType  = reflect.TypeFor[huma.SchemaProvider]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	fieldEditPrefix     = "FieldEdit["
)

var knownStringEnums = map[reflect.Type][]any{
	reflect.TypeFor[database.UpstreamAuthMode](): {
		string(database.UpstreamAuthInherit),
		string(database.UpstreamAuthBearer),
		string(database.UpstreamAuthHeader),
	},
	reflect.TypeFor[database.NativeInterface](): {
		string(database.NativeOpenAI),
		string(database.NativeAnthropic),
		string(database.NativeGemini),
	},
	reflect.TypeFor[database.NativePassthroughMode](): {
		string(database.NativePassthroughDisabled),
		string(database.NativePassthroughCredentialModels),
		string(database.NativePassthroughAny),
	},
	reflect.TypeFor[database.TargetAllowMode](): {
		string(database.TargetAllowAll),
		string(database.TargetAllowMatching),
	},
	reflect.TypeFor[database.TargetObjectMode](): {
		string(database.TargetObjectNone),
		string(database.TargetObjectIDs),
		string(database.TargetObjectByUpstream),
	},
	reflect.TypeFor[database.TargetLabelMode](): {
		string(database.TargetLabelAll),
		string(database.TargetLabelAny),
	},
	reflect.TypeFor[database.TargetDimension](): {
		string(database.TargetUpstream),
		string(database.TargetCredential),
	},
	reflect.TypeFor[database.TargetEffect](): {
		string(database.TargetAllow),
		string(database.TargetExclude),
	},
	reflect.TypeFor[database.InitializationState](): {
		string(database.Uninitialized),
		string(database.Initialized),
	},
	reflect.TypeFor[gateway.ApplyState](): {
		string(gateway.Applied),
		string(gateway.Pending),
		string(gateway.Failed),
		string(gateway.NotApplicable),
	},
	reflect.TypeFor[catalog.UpstreamFailureKind](): {
		string(catalog.UpstreamHTTPStatus),
		string(catalog.UpstreamUnreachable),
		string(catalog.UpstreamTimeout),
		string(catalog.UpstreamInvalidResponse),
		string(catalog.UpstreamResponseTooLarge),
		string(catalog.UpstreamCanceled),
	},
}

func (r *managementRegistry) Schema(origType reflect.Type, allowRef bool, hint string) *huma.Schema {
	isPtr := origType.Kind() == reflect.Pointer
	t := origType
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	if alias, ok := r.aliases[t]; ok {
		if isPtr {
			return r.Schema(reflect.PointerTo(alias), allowRef, hint)
		}
		return r.Schema(alias, allowRef, hint)
	}

	if enumVals, ok := knownStringEnums[t]; ok {
		s := &huma.Schema{
			Type:     huma.TypeString,
			Nullable: isPtr,
			Enum:     enumVals,
		}
		s.PrecomputeMessages()
		return s
	}

	// database.NativeEndpoint is a TextMarshaler string key.
	if t == nativeEndpointType {
		return &huma.Schema{Type: huma.TypeString, Nullable: isPtr}
	}

	// Special-case database.FieldEdit[T] so Value preserves explicit nullability
	// when T is a pointer (e.g. FieldEdit[*string], FieldEdit[*UpstreamAuth]) or
	// lets slice FieldEdit reach domain validation on null (e.g. FieldEdit[[]PolicyBinding]).
	if t.Kind() == reflect.Struct && t.PkgPath() == "relay-leaf/backend/internal/database" && strings.HasPrefix(t.Name(), fieldEditPrefix) {
		if valField, ok := t.FieldByName("Value"); ok {
			valSchema := r.fieldEditValueSchema(valField.Type, t.Name()+"Value")
			req := []string{"baseline"}
			if valField.Type.Kind() != reflect.Pointer && valField.Type.Kind() != reflect.Slice {
				req = append(req, "value")
			}
			s := &huma.Schema{
				Type: huma.TypeObject,
				Properties: map[string]*huma.Schema{
					"baseline": {Type: huma.TypeString},
					"value":    valSchema,
				},
				Required:             req,
				AdditionalProperties: false,
			}
			s.PrecomputeMessages()
			return s
		}
	}

	// Maps (including map[database.NativeEndpoint]V and map[int64]V) serialize as
	// string-keyed JSON objects with additionalProperties schema generated
	// recursively through this registry.
	if t.Kind() == reflect.Map {
		elemHint := hint
		if elemHint == "" {
			elemHint = t.Name()
		}
		if elemHint != "" {
			elemHint += "Value"
		}
		elemSchema := r.Schema(t.Elem(), true, elemHint)
		s := &huma.Schema{
			Type:                 huma.TypeObject,
			AdditionalProperties: elemSchema,
		}
		s.PrecomputeMessages()
		return s
	}

	ptrT := reflect.PointerTo(t)
	isProvider := t.Implements(schemaProviderType) || ptrT.Implements(schemaProviderType)

	getsRef := t.Kind() == reflect.Struct
	if t == timeType || isProvider {
		getsRef = false
	} else if getsRef && (t.Implements(textUnmarshalerType) || ptrT.Implements(textUnmarshalerType)) {
		getsRef = false
	}

	name := r.namer(origType, hint)
	if getsRef {
		if existing, ok := r.schemas[name]; ok {
			if r.seen[t] {
				if allowRef {
					return &huma.Schema{Ref: r.prefix + name}
				}
				return existing
			}
			if t.Name() != "" {
				panic(fmt.Errorf("duplicate schema name: %s, new type: %s, existing type: %s", name, t, r.types[name]))
			}
			base := name
			for i := 1; ; i++ {
				name = base + strconv.Itoa(i)
				if _, exists := r.schemas[name]; !exists {
					break
				}
			}
		}
		r.schemas[name] = &huma.Schema{}
		r.types[name] = t
		r.seen[t] = true
	}

	s := huma.SchemaFromType(r, origType)
	if s != nil && t.Kind() == reflect.Struct && !isProvider && t != timeType {
		patchStructSchema(r, t, s)
	}
	if getsRef {
		r.schemas[name] = s
		if allowRef {
			return &huma.Schema{Ref: r.prefix + name}
		}
	}
	return s
}

func (r *managementRegistry) registerCustomSchema(name string, s *huma.Schema) *huma.Schema {
	if _, exists := r.schemas[name]; !exists {
		s.PrecomputeMessages()
		r.schemas[name] = s
	}
	ref := r.prefix + name
	r.customRefs[ref] = true
	return &huma.Schema{Ref: ref}
}

func (r *managementRegistry) SchemaFromRef(ref string) *huma.Schema {
	if !strings.HasPrefix(ref, r.prefix) {
		return nil
	}
	return r.schemas[ref[len(r.prefix):]]
}

func (r *managementRegistry) TypeFromRef(ref string) reflect.Type {
	if !strings.HasPrefix(ref, r.prefix) {
		return nil
	}
	return r.types[ref[len(r.prefix):]]
}

func (r *managementRegistry) Map() map[string]*huma.Schema {
	return r.schemas
}

func (r *managementRegistry) RegisterTypeAlias(t reflect.Type, alias reflect.Type) {
	r.aliases[t] = alias
}

func (r *managementRegistry) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.schemas)
}

func (r *managementRegistry) MarshalYAML() (any, error) {
	return r.schemas, nil
}

func (r *managementRegistry) fieldEditValueSchema(valType reflect.Type, hint string) *huma.Schema {
	if valType.Kind() != reflect.Pointer {
		return r.Schema(valType, true, hint)
	}
	elem := valType.Elem()
	inner := r.Schema(elem, true, hint)
	if inner == nil {
		return &huma.Schema{Nullable: true}
	}
	if inner.Ref != "" || inner.Type == huma.TypeObject || inner.Type == huma.TypeArray || len(inner.OneOf) > 0 {
		s := &huma.Schema{
			OneOf: []*huma.Schema{
				inner,
				{Type: huma.TypeNull},
			},
		}
		s.PrecomputeMessages()
		return s
	}
	copied := *inner
	copied.Nullable = true
	copied.PrecomputeMessages()
	return &copied
}

func patchStructSchema(r *managementRegistry, t reflect.Type, s *huma.Schema) {
	if s == nil || s.Properties == nil {
		return
	}
	visited := make(map[reflect.Type]bool)
	var walk func(typ reflect.Type)
	walk = func(typ reflect.Type) {
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || visited[typ] {
			return
		}
		visited[typ] = true
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			tag := f.Tag.Get("json")
			name, rest, _ := strings.Cut(tag, ",")
			if f.Anonymous && name == "" {
				walk(f.Type)
				continue
			}
			if name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			// Fix `json:"...,string"` on numeric types (e.g. int64 IDs).
			if hasJSONTagOption(rest, "string") {
				ft := f.Type
				isPtr := ft.Kind() == reflect.Pointer
				if isPtr {
					ft = ft.Elem()
				}
				switch ft.Kind() {
				case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
					reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
					if prop, ok := s.Properties[name]; ok && prop != nil {
						prop.Type = huma.TypeString
						prop.Format = ""
						prop.Minimum = nil
						prop.Maximum = nil
						prop.Nullable = isPtr && !hasJSONTagOption(rest, "omitempty") && !hasJSONTagOption(rest, "omitzero")
						prop.PrecomputeMessages()
					}
				}
			}
			// Allow explicit null on pointer-to-struct fields without omitempty/omitzero
			// unless explicitly marked nullable:"false" (e.g. ProfileCreateRequest.TargetSelection).
			if f.Type.Kind() == reflect.Pointer && !hasJSONTagOption(rest, "omitempty") && !hasJSONTagOption(rest, "omitzero") && f.Tag.Get("nullable") != "false" {
				elem := f.Type.Elem()
				if elem.Kind() == reflect.Struct && elem != timeType {
					if prop, ok := s.Properties[name]; ok && prop != nil && prop.Ref != "" && len(prop.OneOf) == 0 {
						wrapped := &huma.Schema{
							OneOf: []*huma.Schema{
								prop,
								{Type: huma.TypeNull},
							},
						}
						wrapped.PrecomputeMessages()
						s.Properties[name] = wrapped
					}
				}
			}
			// Apply explicit field-level enum constraints for fixed-set strings and
			// string arrays (including external database/gateway/observation types).
			if enumVals, ok := structFieldEnums[structFieldKey{typ: typ, field: name}]; ok {
				if prop, exists := s.Properties[name]; exists && prop != nil {
					if prop.Type == huma.TypeArray && prop.Items != nil {
						prop.Items.Enum = enumVals
						prop.Items.PrecomputeMessages()
					} else if prop.Type == huma.TypeString {
						prop.Enum = enumVals
						prop.PrecomputeMessages()
					}
				}
			}
		}
	}
	walk(t)
	if req, ok := requestOnlyRequiredFields[t]; ok {
		s.Required = append([]string(nil), req...)
	}
	s.PrecomputeMessages()
}

type structFieldKey struct {
	typ   reflect.Type
	field string
}

var structFieldEnums = map[structFieldKey][]any{
	{reflect.TypeFor[database.EffectiveUpstreamAuth](), "mode"}: {
		string(database.UpstreamAuthBearer),
		string(database.UpstreamAuthHeader),
	},
	{reflect.TypeFor[database.EffectiveUpstreamAuth](), "issue"}: {
		"missing_upstream_connection",
		"missing_upstream_default",
		"invalid_bearer_material",
	},
	{reflect.TypeFor[database.UpstreamAccessQualification](), "state"}: {
		"known",
		"unknown",
	},
	{reflect.TypeFor[database.UpstreamAccessGap](), "kind"}: {
		"endpoint",
		"authentication",
	},
	{reflect.TypeFor[database.UpstreamAccessGap](), "reason"}: {
		"unbound",
		"missing_upstream_default",
		"invalid_bearer_material",
	},
	{reflect.TypeFor[database.AdminToken](), "scopes"}: {
		database.AdminTokenScopeRead,
		database.AdminTokenScopeConfigWrite,
	},
	{reflect.TypeFor[CreateAdminTokenBody](), "scopes"}: {
		database.AdminTokenScopeRead,
		database.AdminTokenScopeConfigWrite,
	},
	{reflect.TypeFor[logging.LogStatus](), "current_level"}: {
		"debug",
		"info",
		"warn",
		"error",
	},
	{reflect.TypeFor[logging.LogStatus](), "startup_level"}: {
		"debug",
		"info",
		"warn",
		"error",
	},
	{reflect.TypeFor[logging.LogStatus](), "format"}: {
		logging.FormatText,
		logging.FormatJSON,
	},
	{reflect.TypeFor[database.Routing](), "selection"}: {
		"weighted",
		"priority",
	},
	{reflect.TypeFor[database.Routing](), "retry_mode"}: {
		database.RetryModeFailoverOnly,
		database.RetryModeSameTargetOnly,
		database.RetryModeFailoverFirst,
		database.RetryModeSameTargetFirst,
	},
	{reflect.TypeFor[database.Routing](), "capacity_wait_mode"}: {
		database.CapacityWaitModeReject,
		database.CapacityWaitModeWaitWhenExhausted,
		database.CapacityWaitModeWaitHighestPriority,
	},
	{reflect.TypeFor[database.Routing](), "model_list_mode"}: {
		database.ModelListModeDisabled,
		database.ModelListModePublicOnly,
		database.ModelListModePublicAndPassthrough,
	},
	{reflect.TypeFor[database.Routing](), "failover_transport_errors"}: {
		"connect",
		"write",
		"timeout",
		"response",
		"other",
	},
	{reflect.TypeFor[database.Routing](), "failover_stream_errors"}: {
		database.StreamErrorRateLimitExceeded,
		database.StreamErrorServerError,
	},
	{reflect.TypeFor[database.Routing](), "failover_duplicate_transport_errors"}: {
		"connect",
		"write",
		"timeout",
		"response",
		"other",
	},
	{reflect.TypeFor[database.RetryRule](), "mode"}: {
		database.RetryModeFailoverOnly,
		database.RetryModeSameTargetOnly,
		database.RetryModeFailoverFirst,
		database.RetryModeSameTargetFirst,
	},
	{reflect.TypeFor[database.RetryRule](), "transport_errors"}: {
		"connect",
		"write",
		"timeout",
		"response",
		"other",
	},
	{reflect.TypeFor[database.RetryRule](), "stream_errors"}: {
		database.StreamErrorRateLimitExceeded,
		database.StreamErrorServerError,
	},
	{reflect.TypeFor[sessionkey.Source](), "kind"}: {
		sessionkey.Header,
		sessionkey.Query,
		sessionkey.JSON,
	},
	{reflect.TypeFor[database.CatalogFilter](), "mode"}: {
		"all",
		"selected",
		"regex",
	},
	{reflect.TypeFor[database.ModelMatch](), "mode"}: {
		"exact",
		"contains",
		"regex",
	},
	{reflect.TypeFor[gateway.Publication](), "application"}: {
		"applied",
		"failed",
	},
	{reflect.TypeFor[observation.Diagnostic](), "source"}: {
		"policy",
		"upstream",
	},
	{reflect.TypeFor[observation.Diagnostic](), "text_state"}: {
		"disabled",
		"omitted",
		"policy_excluded",
		"recorded",
		"unavailable",
	},
	{reflect.TypeFor[database.PolicyReference](), "owner_kind"}: {
		"upstream",
		"credential",
		"request_profile",
	},
	{reflect.TypeFor[gateway.CatalogStatus](), "state"}: {
		"unknown",
		"current",
		"refresh_failed",
	},
	{reflect.TypeFor[gateway.CatalogStatus](), "activity"}: {
		"queued",
		"refreshing",
	},
	{reflect.TypeFor[database.UpstreamCatalogModels](), "state"}: {
		"absent",
		"available",
	},
	{reflect.TypeFor[database.CatalogFilterPreview](), "state"}: {
		"absent",
		"available",
	},
	{reflect.TypeFor[gateway.ActiveCooldown](), "kind"}: {
		gateway.CooldownKindCooldown,
		gateway.CooldownKindSuspend,
	},
	{reflect.TypeFor[gateway.ActiveCooldown](), "scope"}: {
		gateway.CooldownScopeUpstream,
		gateway.CooldownScopeCredential,
		gateway.CooldownScopeTarget,
	},
	{reflect.TypeFor[gateway.RuntimeHealth](), "scope"}: {
		"current_process",
	},
}

// requestOnlyRequiredFields sets exact schema `required` lists on request-only
// structs defined in internal/database (or embedding them) whose Go struct tags
// do not carry `required:"false"` / `omitempty`.
var requestOnlyRequiredFields = map[reflect.Type][]string{
	reflect.TypeFor[database.UpstreamConfig]():         nil,
	reflect.TypeFor[database.UpstreamEdit]():           nil,
	reflect.TypeFor[database.UpstreamConnectionEdit](): nil,
	reflect.TypeFor[database.UpstreamCatalogPreview](): nil,
	reflect.TypeFor[database.NewGatewayKey]():          {"request_profile_id"},
	reflect.TypeFor[database.NewPublicModel]():         {"request_name"},
	reflect.TypeFor[database.NewModelRule]():           {"mode", "pattern"},
	reflect.TypeFor[database.ModelEdit]():              nil,
	reflect.TypeFor[database.ModelRuleEdit]():          nil,
	reflect.TypeFor[database.ModelMatch]():             {"mode", "pattern"},
	reflect.TypeFor[database.OutboundProxyInput]():     {"url"},
	reflect.TypeFor[database.OutboundProxyEdit]():      nil,
	reflect.TypeFor[database.PolicyInput]():            {"source"},
	reflect.TypeFor[database.PolicyEdit]():             nil,
	reflect.TypeFor[database.SystemSettingsPatch]():    nil,
	reflect.TypeFor[database.TargetLabelInput]():       nil,
	reflect.TypeFor[CredentialInput]():                 {"material"},
	reflect.TypeFor[CredentialEditInput]():             nil,
}

// sharedInputSchemas lists structs reused across both responses and requests
// whose request-side `required` set is more permissive than the response-side
// representation. Only these types are cloned into `<OrigName>Input`.
var sharedInputSchemas = map[reflect.Type][]string{
	reflect.TypeFor[database.UpstreamConnection]():  nil,
	reflect.TypeFor[database.ModelAccess]():         nil,
	reflect.TypeFor[database.PolicyBinding]():       {"policy_id"},
	reflect.TypeFor[database.ObservationSettings](): nil,
	reflect.TypeFor[database.CleanupSettings]():     nil,
	reflect.TypeFor[database.CatalogSettings]():     nil,
	reflect.TypeFor[database.HealthSettings]():      nil,
	reflect.TypeFor[database.LifetimesSettings]():   nil,
}

// sharedIdenticalSchemas lists structs reused verbatim across responses and
// requests (identical required fields and no nested sharedInputSchemas).
var sharedIdenticalSchemas = map[reflect.Type]bool{
	reflect.TypeFor[database.Routing]():          true,
	reflect.TypeFor[database.RetryRule]():        true,
	reflect.TypeFor[sessionkey.Source]():         true,
	reflect.TypeFor[database.CatalogFilter]():    true,
	reflect.TypeFor[database.CatalogParameter](): true,
	reflect.TypeFor[database.UpstreamAuth]():     true,
	reflect.TypeFor[database.UpstreamRuntime]():  true,
}

// adaptRequestSchema rewrites references to shared response/request structs into
// `<OrigName>Input` clones while keeping request-only structs under their
// canonical schema names and exact `required` lists.
func adaptRequestSchema(reg huma.Registry, s *huma.Schema) *huma.Schema {
	if s == nil {
		return nil
	}
	mr, _ := reg.(*managementRegistry)
	return rewriteRequestRefs(mr, s, map[*huma.Schema]bool{})
}

func rewriteRequestRefs(mr *managementRegistry, s *huma.Schema, visited map[*huma.Schema]bool) *huma.Schema {
	if s == nil || mr == nil {
		return s
	}
	if s.Ref != "" {
		if mr.customRefs[s.Ref] {
			return s
		}
		if cachedRef, ok := mr.inputRefs[s.Ref]; ok {
			return &huma.Schema{Ref: cachedRef}
		}
		origType := mr.TypeFromRef(s.Ref)
		if origType != nil && sharedIdenticalSchemas[origType] {
			return s
		}
		target := mr.SchemaFromRef(s.Ref)
		if target == nil {
			return s
		}
		if inputReq, needsClone := sharedInputSchemas[origType]; needsClone {
			origName := strings.TrimPrefix(s.Ref, schemaRefPrefix)
			candidate := origName + "Input"
			newRef := schemaRefPrefix + candidate
			// Reserve mapping before recursing to guard against recursive types.
			mr.schemas[candidate] = &huma.Schema{}
			mr.inputRefs[s.Ref] = newRef
			cp := cloneSchemaForInput(mr, target, inputReq, visited)
			mr.schemas[candidate] = cp
			return &huma.Schema{Ref: newRef}
		}
		// Request-only schema: rewrite child $refs in place without renaming.
		rewriteRequestRefs(mr, target, visited)
		return s
	}
	if visited[s] {
		return s
	}
	visited[s] = true
	for k, prop := range s.Properties {
		s.Properties[k] = rewriteRequestRefs(mr, prop, visited)
	}
	if ap, ok := s.AdditionalProperties.(*huma.Schema); ok {
		s.AdditionalProperties = rewriteRequestRefs(mr, ap, visited)
	}
	if s.Items != nil {
		s.Items = rewriteRequestRefs(mr, s.Items, visited)
	}
	for i, sub := range s.OneOf {
		s.OneOf[i] = rewriteRequestRefs(mr, sub, visited)
	}
	for i, sub := range s.AnyOf {
		s.AnyOf[i] = rewriteRequestRefs(mr, sub, visited)
	}
	for i, sub := range s.AllOf {
		s.AllOf[i] = rewriteRequestRefs(mr, sub, visited)
	}
	s.PrecomputeMessages()
	return s
}

func cloneSchemaForInput(mr *managementRegistry, orig *huma.Schema, required []string, visited map[*huma.Schema]bool) *huma.Schema {
	cp := *orig
	cp.Required = append([]string(nil), required...)
	if len(orig.Properties) > 0 {
		cp.Properties = make(map[string]*huma.Schema, len(orig.Properties))
		for k, v := range orig.Properties {
			cp.Properties[k] = cloneInlineOrRewriteRef(mr, v, visited)
		}
	}
	if ap, ok := orig.AdditionalProperties.(*huma.Schema); ok {
		cp.AdditionalProperties = cloneInlineOrRewriteRef(mr, ap, visited)
	}
	if orig.Items != nil {
		cp.Items = cloneInlineOrRewriteRef(mr, orig.Items, visited)
	}
	if len(orig.OneOf) > 0 {
		cp.OneOf = make([]*huma.Schema, len(orig.OneOf))
		for i, sub := range orig.OneOf {
			cp.OneOf[i] = cloneInlineOrRewriteRef(mr, sub, visited)
		}
	}
	if len(orig.AnyOf) > 0 {
		cp.AnyOf = make([]*huma.Schema, len(orig.AnyOf))
		for i, sub := range orig.AnyOf {
			cp.AnyOf[i] = cloneInlineOrRewriteRef(mr, sub, visited)
		}
	}
	if len(orig.AllOf) > 0 {
		cp.AllOf = make([]*huma.Schema, len(orig.AllOf))
		for i, sub := range orig.AllOf {
			cp.AllOf[i] = cloneInlineOrRewriteRef(mr, sub, visited)
		}
	}
	cp.PrecomputeMessages()
	return &cp
}

func cloneInlineOrRewriteRef(mr *managementRegistry, s *huma.Schema, visited map[*huma.Schema]bool) *huma.Schema {
	if s == nil {
		return nil
	}
	if s.Ref != "" {
		return rewriteRequestRefs(mr, s, visited)
	}
	return cloneSchemaForInput(mr, s, s.Required, visited)
}

// pruneUnreferencedSchemas removes schemas in components/schemas that are no
// longer referenced by any operation.
func pruneUnreferencedSchemas(oapi *huma.OpenAPI, reg *managementRegistry) {
	if oapi == nil || reg == nil {
		return
	}
	used := map[string]bool{}
	var visit func(s *huma.Schema)
	visit = func(s *huma.Schema) {
		if s == nil {
			return
		}
		if s.Ref != "" {
			if strings.HasPrefix(s.Ref, schemaRefPrefix) {
				name := strings.TrimPrefix(s.Ref, schemaRefPrefix)
				if !used[name] {
					used[name] = true
					visit(reg.schemas[name])
				}
			}
			return
		}
		for _, prop := range s.Properties {
			visit(prop)
		}
		if ap, ok := s.AdditionalProperties.(*huma.Schema); ok {
			visit(ap)
		}
		visit(s.Items)
		for _, sub := range s.OneOf {
			visit(sub)
		}
		for _, sub := range s.AnyOf {
			visit(sub)
		}
		for _, sub := range s.AllOf {
			visit(sub)
		}
		visit(s.Not)
		if s.Discriminator != nil {
			for _, ref := range s.Discriminator.Mapping {
				if strings.HasPrefix(ref, schemaRefPrefix) {
					name := strings.TrimPrefix(ref, schemaRefPrefix)
					if !used[name] {
						used[name] = true
						visit(reg.schemas[name])
					}
				}
			}
		}
	}
	visitOp := func(op *huma.Operation) {
		if op == nil {
			return
		}
		for _, p := range op.Parameters {
			if p != nil {
				visit(p.Schema)
			}
		}
		if op.RequestBody != nil {
			for _, mt := range op.RequestBody.Content {
				if mt != nil {
					visit(mt.Schema)
				}
			}
		}
		for _, resp := range op.Responses {
			if resp == nil {
				continue
			}
			for _, hdr := range resp.Headers {
				if hdr != nil {
					visit(hdr.Schema)
				}
			}
			for _, mt := range resp.Content {
				if mt != nil {
					visit(mt.Schema)
				}
			}
		}
	}
	for _, pi := range oapi.Paths {
		if pi == nil {
			continue
		}
		visitOp(pi.Get)
		visitOp(pi.Put)
		visitOp(pi.Post)
		visitOp(pi.Delete)
		visitOp(pi.Options)
		visitOp(pi.Head)
		visitOp(pi.Patch)
		visitOp(pi.Trace)
	}
	for name := range reg.schemas {
		if !used[name] {
			delete(reg.schemas, name)
		}
	}
}

func hasJSONTagOption(rest, option string) bool {
	for part := range strings.SplitSeq(rest, ",") {
		if part == option {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Strict JSON codec & Huma initialization
// ---------------------------------------------------------------------------

// managementJSONFormat enforces DisallowUnknownFields() and single-value
// trailing-token rejection on every JSON request body while disabling HTML
// escaping on responses.
func managementJSONFormat() huma.Format {
	return huma.Format{
		Marshal: func(w io.Writer, v any) error {
			enc := json.NewEncoder(w)
			enc.SetEscapeHTML(false)
			return enc.Encode(v)
		},
		Unmarshal: func(data []byte, v any) error {
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			if err := dec.Decode(v); err != nil {
				return err
			}
			var trailing any
			if err := dec.Decode(&trailing); err != io.EOF {
				return errJSON
			}
			return nil
		},
	}
}

// initHuma builds the internal ServeMux + Huma v2 API attached to s.
func (s *Server) initHuma() {
	mux := http.NewServeMux()
	reg := newManagementRegistry(schemaRefPrefix, managementSchemaNamer)

	cfg := huma.Config{
		OpenAPI: &huma.OpenAPI{
			OpenAPI: "3.1.0",
			Info: &huma.Info{
				Title:       "RelayLeaf Management API",
				Version:     "1.0.0",
				Description: "Control plane HTTP API for managing RelayLeaf upstreams, credentials, request profiles, gateway keys, outbound proxies, public models, Starlark policies, observations, runtime health, and system settings.",
			},
			Servers: []*huma.Server{
				{URL: Prefix},
			},
			Components: &huma.Components{
				Schemas: reg,
				SecuritySchemes: map[string]*huma.SecurityScheme{
					"sessionCookie": {
						Type:        "apiKey",
						In:          "cookie",
						Name:        sessionCookie,
						Description: "HttpOnly SameSite=Strict administrator password session cookie issued by POST /session.",
					},
					"adminToken": {
						Type:         "http",
						Scheme:       "bearer",
						BearerFormat: "rlm_<token>",
						Description:  "Scoped management API token (rlm_...) with `read` and/or `config:write` scopes.",
					},
				},
			},
		},
		Formats: map[string]huma.Format{
			"application/json": managementJSONFormat(),
			"json":             managementJSONFormat(),
		},
		DefaultFormat: "application/json",
		// Keep OpenAPI/Docs/Schemas HTTP endpoints disabled in production binary;
		// the spec is exported offline via `cmd/openapi-gen`.
		OpenAPIPath: "",
		DocsPath:    "",
		SchemasPath: "",
	}

	api := humago.NewWithPrefix(mux, Prefix, cfg)
	api.UseMiddleware(s.authAndDeliveryMiddleware)

	s.mux = mux
	s.api = api
	s.registerAllRoutes()
	pruneUnreferencedSchemas(api.OpenAPI(), reg)
}

func (s *Server) registerAllRoutes() {
	s.registerSessionAccountRoutes()
	s.registerAdminTokenRoutes()
	s.registerCatalogRoutes()
	s.registerConfigRoutes()
	s.registerProfileRoutes()
	s.registerUpstreamAccessRoutes()
	s.registerProxyRoutes()
	s.registerModelRoutes()
	s.registerPolicyRoutes()
	s.registerObservationRoutes()
	s.registerRuntimeRoutes()
	s.registerSystemRoutes()
}

func managementSchemaNamer(t reflect.Type, hint string) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	name := huma.DefaultSchemaNamer(t, hint)
	if t.PkgPath() == "relay-leaf/backend/internal/observation" && t.Name() == "Attempt" {
		return "ObservationAttempt"
	}
	if t.PkgPath() == "relay-leaf/backend/internal/catalog" && t.Name() == "Entry" {
		return "CatalogEntry"
	}
	return name
}

// OpenAPI returns the generated OpenAPI 3.1 document for all management routes.
func (s *Server) OpenAPI() *huma.OpenAPI {
	return s.api.OpenAPI()
}

// OpenAPISpec returns a fresh Server's OpenAPI 3.1 document without needing a
// database or runtime instance (used by `cmd/openapi-gen`).
func OpenAPISpec() *huma.OpenAPI {
	return New(nil, nil).OpenAPI()
}

// ---------------------------------------------------------------------------
// Auth, Content-Type, DeliverAdmin buffering & 404/405 middleware
// ---------------------------------------------------------------------------

// authAndDeliveryMiddleware runs inside Huma before parameter parsing and
// handler execution, enforcing authentication, authorization, strict JSON
// Content-Type checks, optional-empty-body validation, and response-boundary
// DeliverAdmin buffering.
func (s *Server) authAndDeliveryMiddleware(hctx huma.Context, next func(huma.Context)) {
	req, w := humago.Unwrap(hctx)
	ctx := req.Context()
	op := hctx.Operation()
	outcome := outcomeFromContext(ctx)
	if outcome != nil {
		outcome.handled = true
	}
	reqLogger := logging.FromContext(ctx)

	access, _ := op.Metadata[metaAccessPolicy].(AccessPolicy)
	protected, _ := op.Metadata[metaProtected].(bool)
	optionalEmptyBody, _ := op.Metadata[metaOptionalEmptyBody].(bool)

	auth, isAuthed, releaseLock, prob := s.authenticateForOperation(ctx, req, access, outcome)
	if releaseLock != nil {
		defer releaseLock()
	}
	if prob != nil {
		s.writeProblem(w, outcome, prob)
		return
	}

	if optionalEmptyBody {
		if err := decodeOptionalEmptyBody(req); err != nil {
			s.writeProblem(w, outcome, s.toProblem(ctx, err))
			return
		}
		// Body has been validated and consumed; replace with empty reader so Huma
		// sees zero bytes for the optional request body.
		req.Body = io.NopCloser(bytes.NewReader(nil))
	} else if op.RequestBody != nil {
		// Enforce Content-Type: application/json when a JSON body is supplied (or
		// required), preserving the strict Content-Type contract of management API.
		if err := checkJSONContentType(req, op.RequestBody.Required); err != nil {
			if op.OperationID == "createSession" {
				reqLogger.Warn("management.auth.login_failed",
					"reason", "invalid_request",
					"remote_addr", req.RemoteAddr,
				)
			}
			s.writeProblem(w, outcome, s.toProblem(ctx, err))
			return
		}
	}

	if isAuthed {
		ctx = database.WithAdminAuthorization(ctx, auth)
		ctx = withAdminAuth(ctx, auth)
		ctx = withAuditMeta(ctx, auditMeta{
			accountID: auth.AccountID,
			authKind:  outcome.authKind,
			tokenID:   outcome.tokenID,
			method:    req.Method,
			path:      req.URL.Path,
		})
	}
	fb := &fallbackHolder{}
	ctx = context.WithValue(ctx, httpRequestKey{}, req)
	ctx = context.WithValue(ctx, fallbackPayloadKey{}, fb)

	if !protected || !isAuthed {
		rec := &outcomeRecorder{ResponseWriter: w, outcome: outcome}
		ctx = context.WithValue(ctx, httpResponseKey{}, rec)
		hctx = huma.WithContext(hctx, ctx)
		next(&statusCapturingHumaContext{embeddedHumaContext: hctx, rec: rec})
		if op.OperationID == "createSession" && rec.status == http.StatusBadRequest {
			reqLogger.Warn("management.auth.login_failed",
				"reason", "invalid_request",
				"remote_addr", req.RemoteAddr,
			)
		}
		return
	}

	// Buffer the handler's response so we can re-check DeliverAdmin under the DB
	// lock before flushing status/headers/body to the client.
	buf := newBufferedResponseWriter()
	ctx = context.WithValue(ctx, httpResponseKey{}, buf)
	hctx = huma.WithContext(hctx, ctx)
	next(&bufferedHumaContext{embeddedHumaContext: hctx, buf: buf})

	status := buf.status
	if status == 0 {
		status = http.StatusOK
	}
	// If handler returned an error (>=400), flush directly without DeliverAdmin.
	if status >= 400 {
		recordProblemOutcome(outcome, status, buf.buf.Bytes())
		buf.flushTo(w)
		return
	}

	bodyBytes := buf.buf.Bytes()
	if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error {
		dst := w.Header()
		for k, vals := range buf.header {
			dst[k] = append([]string(nil), vals...)
		}
		w.WriteHeader(status)
		return nil
	}); err != nil {
		if errors.Is(err, database.ErrAdminAuthentication) {
			logRevokedAtDelivery(ctx, auth, outcome, req)
		}
		if fb.payload != nil {
			if !errors.Is(err, database.ErrAdminAuthentication) {
				reqLogger.Error("management.internal_error",
					"method", req.Method,
					"path", req.URL.Path,
					"err", logging.SanitizeError(err),
				)
			}
			fbStatus := fb.status
			if fbStatus == 0 {
				fbStatus = status
			}
			writeJSON(w, fbStatus, fb.payload)
			if outcome != nil {
				outcome.status = fbStatus
			}
			return
		}
		s.writeProblem(w, outcome, s.toProblem(ctx, err))
		return
	}
	if outcome != nil {
		outcome.status = status
	}
	if len(bodyBytes) > 0 {
		_, _ = w.Write(bodyBytes)
	}
}

func logRevokedAtDelivery(ctx context.Context, auth database.AdminAuthorization, outcome *requestOutcome, req *http.Request) {
	attrs := []any{
		"account_id", auth.AccountID,
	}
	if outcome != nil {
		if outcome.authKind != "" {
			attrs = append(attrs, "auth_kind", outcome.authKind)
		}
		if outcome.tokenID != "" {
			attrs = append(attrs, "token_id", outcome.tokenID)
		}
	}
	if req != nil {
		attrs = append(attrs, "path", req.URL.Path)
	}
	logging.FromContext(ctx).Warn("management.auth.revoked_at_delivery", attrs...)
}

func checkJSONContentType(req *http.Request, required bool) error {
	ct := req.Header.Get("Content-Type")
	if ct == "" {
		if required {
			return errJSON
		}
		if req.ContentLength > 0 {
			return errJSON
		}
		return nil
	}
	format, _, err := mime.ParseMediaType(ct)
	if err != nil || format != "application/json" {
		return errJSON
	}
	return nil
}

// authenticateForOperation validates Bearer token or Cookie session and checks
// the operation's AccessPolicy.
func (s *Server) authenticateForOperation(
	ctx context.Context,
	req *http.Request,
	access AccessPolicy,
	outcome *requestOutcome,
) (auth database.AdminAuthorization, isAuthed bool, release func(), prob *Problem) {
	reqLogger := logging.FromContext(ctx)

	if rawBearer, hasAuthHeader, bearerOK := extractBearerToken(req); hasAuthHeader {
		outcome.authKind = "token"
		if !bearerOK {
			reqLogger.Warn("management.auth.token_failed",
				"reason", "invalid_header",
				"remote_addr", req.RemoteAddr,
			)
			return database.AdminAuthorization{}, false, nil, s.toProblem(ctx, database.ErrAdminAuthentication)
		}
		_, _, tokenAuth, err := s.store.AuthenticateAdminToken(ctx, rawBearer)
		if err != nil {
			reason := "internal_error"
			if errors.Is(err, database.ErrDatabaseUninitialized) {
				reason = "database_uninitialized"
				err = database.ErrAdminAuthentication
			} else if errors.Is(err, database.ErrAdminAuthentication) {
				reason = "invalid_token"
			}
			if errors.Is(err, database.ErrAdminAuthentication) {
				reqLogger.Warn("management.auth.token_failed",
					"reason", reason,
					"remote_addr", req.RemoteAddr,
				)
			}
			return database.AdminAuthorization{}, false, nil, s.toProblem(ctx, err)
		}
		auth = tokenAuth
		outcome.accountID = auth.AccountID
		outcome.tokenID = strconv.FormatInt(auth.TokenID, 10)
		s.maybeTouchAdminToken(ctx, auth.TokenID, time.Now().UTC())

		if !tokenAllowsPolicy(auth, access) {
			return database.AdminAuthorization{}, false, nil, s.toProblem(ctx, errForbidden)
		}
		return auth, true, nil, nil
	}

	// Cookie/browser path: enforce same-origin CSRF check for mutating methods.
	if !validOrigin(req) {
		reqLogger.Warn("management.auth.origin_rejected",
			"method", req.Method,
			"path", req.URL.Path,
			"remote_addr", req.RemoteAddr,
		)
		return database.AdminAuthorization{}, false, nil, newProblem(http.StatusForbidden, CodeForbidden, "request origin is not permitted")
	}

	if access == accessPublic {
		outcome.authKind = "session"
		return database.AdminAuthorization{}, false, nil, nil
	}

	s.gate.RLock()
	release = s.gate.RUnlock
	if cookie, err := req.Cookie(sessionCookie); err == nil {
		auth = s.sessions[cookie.Value]
	}
	if auth.AccountID == "" || !time.Now().Before(auth.Expires) {
		if access == accessStatusDual {
			return database.AdminAuthorization{}, false, release, nil
		}
		release()
		return database.AdminAuthorization{}, false, nil, s.toProblem(ctx, database.ErrAdminAuthentication)
	}
	outcome.authKind = "session"
	outcome.accountID = auth.AccountID

	if access == accessTokenOnly {
		// Verify password session has not been revoked so revoked sessions see 401
		// instead of 403.
		if err := s.store.DeliverAdmin(ctx, auth, func(database.AdminAccount) error { return nil }); err != nil {
			release()
			return database.AdminAuthorization{}, false, nil, s.toProblem(ctx, err)
		}
		release()
		return database.AdminAuthorization{}, false, nil, s.toProblem(ctx, errForbidden)
	}
	return auth, true, release, nil
}

func tokenAllowsPolicy(auth database.AdminAuthorization, access AccessPolicy) bool {
	switch access {
	case accessStatusDual, accessTokenOnly:
		return true
	case accessTokenRead:
		return auth.HasScope(database.AdminTokenScopeRead)
	case accessTokenConfigWrite:
		return auth.HasScope(database.AdminTokenScopeConfigWrite)
	default:
		// accessSessionOnly and accessPublic (POST/DELETE /session) are denied to tokens.
		return false
	}
}

// handleUnmatchedOrMethodNotAllowed enforces auth-gated 404/405 responses:
//   - Bearer tokens authenticate and always receive 403 forbidden (deny-by-default;
//     never leaking route existence or an Allow header).
//   - Cookie/browser callers pass validOrigin (403 on cross-site) and session check
//     (401 if unauthenticated/expired; never leaking Allow).
//   - Authenticated password sessions receive 405 method_not_allowed with Allow when
//     allowHeader is non-empty, or 404 not_found otherwise.
func (s *Server) handleUnmatchedOrMethodNotAllowed(w http.ResponseWriter, req *http.Request, allowHeader string) {
	ctx := req.Context()
	outcome := outcomeFromContext(ctx)
	reqLogger := logging.FromContext(ctx)

	if rawBearer, hasAuthHeader, bearerOK := extractBearerToken(req); hasAuthHeader {
		outcome.authKind = "token"
		if !bearerOK {
			reqLogger.Warn("management.auth.token_failed",
				"reason", "invalid_header",
				"remote_addr", req.RemoteAddr,
			)
			s.writeProblem(w, outcome, s.toProblem(ctx, database.ErrAdminAuthentication))
			return
		}
		_, _, tokenAuth, err := s.store.AuthenticateAdminToken(ctx, rawBearer)
		if err != nil {
			reason := "internal_error"
			if errors.Is(err, database.ErrDatabaseUninitialized) {
				reason = "database_uninitialized"
				err = database.ErrAdminAuthentication
			} else if errors.Is(err, database.ErrAdminAuthentication) {
				reason = "invalid_token"
			}
			if errors.Is(err, database.ErrAdminAuthentication) {
				reqLogger.Warn("management.auth.token_failed",
					"reason", reason,
					"remote_addr", req.RemoteAddr,
				)
			}
			s.writeProblem(w, outcome, s.toProblem(ctx, err))
			return
		}
		outcome.accountID = tokenAuth.AccountID
		outcome.tokenID = strconv.FormatInt(tokenAuth.TokenID, 10)
		s.maybeTouchAdminToken(ctx, tokenAuth.TokenID, time.Now().UTC())
		s.writeProblem(w, outcome, s.toProblem(ctx, errForbidden))
		return
	}

	if !validOrigin(req) {
		reqLogger.Warn("management.auth.origin_rejected",
			"method", req.Method,
			"path", req.URL.Path,
			"remote_addr", req.RemoteAddr,
		)
		s.writeProblem(w, outcome, newProblem(http.StatusForbidden, CodeForbidden, "request origin is not permitted"))
		return
	}

	s.gate.RLock()
	var auth database.AdminAuthorization
	if cookie, err := req.Cookie(sessionCookie); err == nil {
		auth = s.sessions[cookie.Value]
	}
	s.gate.RUnlock()
	if auth.AccountID == "" || !time.Now().Before(auth.Expires) {
		s.writeProblem(w, outcome, s.toProblem(ctx, database.ErrAdminAuthentication))
		return
	}
	outcome.authKind = "session"
	outcome.accountID = auth.AccountID

	if allowHeader != "" {
		w.Header().Set("Allow", allowHeader)
		s.writeProblem(w, outcome, newProblem(http.StatusMethodNotAllowed, CodeMethodNotAllowed, "method is not allowed for this management operation"))
		return
	}
	s.writeProblem(w, outcome, s.toProblem(ctx, errUnknownRoute))
}

func (s *Server) writeProblem(w http.ResponseWriter, outcome *requestOutcome, prob *Problem) {
	if outcome != nil {
		outcome.status = prob.Status
		outcome.errorCode = string(prob.Code)
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(prob.Status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(prob)
}

func (s *Server) toProblem(ctx context.Context, err error) *Problem {
	if err == nil {
		return nil
	}
	var already *Problem
	if errors.As(err, &already) {
		return already
	}
	status, code, message := http.StatusServiceUnavailable, CodeUnavailable, "current result cannot be verified"
	var details *ProblemDetails
	var inUse *database.RequestProfileInUseError
	var policyInUse *database.PolicyInUse
	var proxyInUse *database.OutboundProxyInUseError
	var policyFailure *policy.Error
	var catalogInput *database.CatalogInputError
	var catalogFailure *catalog.UpstreamFailure
	var envLocked *database.EnvLockedError
	var field string
	var line, col int

	switch {
	case errors.Is(err, database.ErrAdminAuthentication):
		status, code, message = http.StatusUnauthorized, CodeAuthenticationRequired, err.Error()
	case errors.Is(err, errForbidden):
		status, code, message = http.StatusForbidden, CodeForbidden, err.Error()
	case errors.Is(err, database.ErrEditBaseline):
		status, code, message = http.StatusConflict, CodeEditBaseline, err.Error()
	case errors.Is(err, database.ErrCommitOutcomeUnknown):
		status, code, message = http.StatusConflict, CodeCommitUnknown, "database commit outcome is unknown"
	case errors.Is(err, database.ErrCatalogChanged):
		status, code, message = http.StatusConflict, CodeConflict, err.Error()
		if field = inputErrorField(err); field != "" {
			details = &ProblemDetails{Reason: "catalog_changed"}
			message = "catalog preview expired or the source changed; refresh the preview"
		}
	case errors.Is(err, database.ErrCompactInProgress):
		status, code, message = http.StatusConflict, CodeConflict, err.Error()
	case errors.As(err, &envLocked):
		status, code, message = http.StatusBadRequest, CodeInvalidInput, envLocked.Error()
		field = envLocked.Field
		details = &ProblemDetails{Reason: "env_locked", Env: envLocked.Env}
	case errors.As(err, &catalogInput):
		status, code, message = http.StatusBadRequest, CodeInvalidInput, catalogInput.Message
		field = catalogInput.Field
		details = &ProblemDetails{Reason: catalogInput.Reason}
	case errors.As(err, &catalogFailure):
		status, code, message = http.StatusBadGateway, CodeCatalogFetchFailed, catalogFailure.Error()
		switch catalogFailure.Kind {
		case catalog.UpstreamTimeout:
			status = http.StatusGatewayTimeout
		case catalog.UpstreamCanceled:
			status = http.StatusRequestTimeout
		}
		details = &ProblemDetails{Kind: catalogFailure.Kind, UpstreamStatus: catalogFailure.UpstreamStatus}
	case errors.Is(err, database.ErrIncompatibleSchema):
		status, code, message = http.StatusServiceUnavailable, CodeIncompatibleDatabase, err.Error()
	case errors.Is(err, errSessionCapacity):
		status, code, message = http.StatusServiceUnavailable, CodeUnavailable, "current result cannot be verified"
	case errors.As(err, &inUse):
		status, code, message = http.StatusConflict, CodeConflict, "request profile is referenced by gateway keys"
		details = &ProblemDetails{GatewayKeyIDs: stringsOfIDs(inUse.GatewayKeyIDs)}
	case errors.As(err, &policyInUse):
		status, code, message = http.StatusConflict, CodeConflict, policyInUse.Error()
		details = &ProblemDetails{
			UpstreamIDs:       stringsOfIDs(policyInUse.Upstreams),
			CredentialIDs:     stringsOfIDs(policyInUse.Credentials),
			RequestProfileIDs: stringsOfIDs(policyInUse.RequestProfiles),
		}
	case errors.As(err, &proxyInUse):
		status, code, message = http.StatusConflict, CodeConflict, proxyInUse.Error()
		details = &ProblemDetails{UpstreamIDs: stringsOfIDs(proxyInUse.UpstreamIDs)}
	case errors.As(err, &policyFailure):
		status, code, message = http.StatusBadRequest, CodeInvalidInput, policyFailure.Message
		field = inputErrorField(err)
		line = policyFailure.Line
		col = policyFailure.Column
	case errors.Is(err, database.ErrAdminUsernameTaken), errors.Is(err, database.ErrLastAdminAccount),
		errors.Is(err, database.ErrCommitRejected), errors.Is(err, database.ErrModelNameTaken),
		errors.Is(err, database.ErrLabelRenameTargetInUse):
		status, code, message = http.StatusConflict, CodeConflict, err.Error()
	case errors.Is(err, errJSON), errors.Is(err, errInvalidInput), errors.Is(err, database.ErrInvalidUpstream),
		errors.Is(err, database.ErrInvalidOutboundProxy), errors.Is(err, database.ErrInvalidUpstreamCredential),
		errors.Is(err, database.ErrInvalidRequestProfile), errors.Is(err, database.ErrInvalidGatewayKey),
		errors.Is(err, database.ErrAdminInvalidInput), errors.Is(err, database.ErrInvalidLabelRename),
		errors.Is(err, database.ErrInvalidRestriction), errors.Is(err, database.ErrMinimalAccessMissingEndpoint),
		errors.Is(err, database.ErrModelInvalid), errors.Is(err, database.ErrInvalidPolicy),
		errors.Is(err, database.ErrInvalidObservationRange), errors.Is(err, database.ErrInvalidSystemSettings),
		errors.Is(err, database.ErrCompactUnsupported):
		status, code, message = http.StatusBadRequest, CodeInvalidInput, err.Error()
	case errors.Is(err, errUnknownRoute), errors.Is(err, errNotFound), errors.Is(err, database.ErrObservationNotFound),
		errors.Is(err, database.ErrUpstreamNotFound), errors.Is(err, database.ErrOutboundProxyNotFound),
		errors.Is(err, database.ErrUpstreamCredentialNotFound), errors.Is(err, database.ErrGatewayKeyNotFound),
		errors.Is(err, database.ErrRequestProfileNotFound), errors.Is(err, database.ErrAdminAccountMissing),
		errors.Is(err, database.ErrAdminTokenMissing), errors.Is(err, database.ErrTargetConditionNotFound),
		errors.Is(err, database.ErrModelMissing), errors.Is(err, database.ErrPolicyNotFound):
		status, code, message = http.StatusNotFound, CodeNotFound, err.Error()
	default:
		req := rawRequestFromContext(ctx)
		method, path := "", ""
		if req != nil {
			method, path = req.Method, req.URL.Path
		}
		logging.FromContext(ctx).Error("management.internal_error",
			"method", method,
			"path", path,
			"err", logging.SanitizeError(err),
		)
	}

	if status == http.StatusBadRequest && field == "" {
		field = inputErrorField(err)
	}
	p := newProblem(status, code, message)
	p.Field = field
	p.Line = line
	p.Column = col
	p.Details = details
	return p
}

// ---------------------------------------------------------------------------
// Custom OpenAPI domain schemas (Observation, Maintenance, Cooldowns)
// ---------------------------------------------------------------------------

// ObservationCoverage is the uniform structured coverage object returned by all
// observation list, stats, analytics, and diagnostics endpoints.
type ObservationCoverage struct {
	State     string                   `json:"state" enum:"unverified"`
	Scope     string                   `json:"scope" enum:"global"`
	KnownGaps []gateway.ObservationGap `json:"known_gaps"`
}

func makeCoverage(gaps []gateway.ObservationGap) ObservationCoverage {
	if gaps == nil {
		gaps = []gateway.ObservationGap{}
	}
	return ObservationCoverage{
		State:     "unverified",
		Scope:     "global",
		KnownGaps: gaps,
	}
}

// ObservationRequestView mirrors the JSON blob stored in request_observations
// (observation.Request + usage_views) so OpenAPI documents the exact schema of
// items returned by GET /observations.
type ObservationRequestView struct {
	ID               string                   `json:"id"`
	StartedAt        time.Time                `json:"started_at"`
	FinishedAt       *time.Time               `json:"finished_at,omitempty"`
	CallerID         string                   `json:"caller_id,omitempty"`
	RequestProfileID string                   `json:"request_profile_id,omitempty"`
	ProfileRevision  string                   `json:"profile_revision,omitempty"`
	Operation        string                   `json:"operation,omitempty"`
	Model            string                   `json:"model,omitempty"`
	ModelState       string                   `json:"model_state,omitempty"`
	ReasoningEffort  string                   `json:"reasoning_effort,omitempty"`
	Authentication   string                   `json:"authentication,omitempty"`
	Stage            string                   `json:"stage"`
	ErrorCode        string                   `json:"error_code,omitempty"`
	ErrorStatus      int                      `json:"error_status,omitempty"`
	Delivery         *observation.Delivery    `json:"delivery,omitempty"`
	Attempts         []observation.Attempt    `json:"attempts,omitempty"`
	Diagnostics      []observation.Diagnostic `json:"diagnostics,omitempty"`
	UsageViews       observation.UsageViews   `json:"usage_views"`
}

// RawObservationItem serializes a pre-encoded observation JSON blob directly
// without re-marshaling while providing ObservationRequestView as its OpenAPI
// schema.
type RawObservationItem json.RawMessage

func (r RawObservationItem) MarshalJSON() ([]byte, error) {
	if len(r) == 0 {
		return []byte("null"), nil
	}
	return r, nil
}

func (r *RawObservationItem) UnmarshalJSON(data []byte) error {
	*r = append((*r)[:0], data...)
	return nil
}

func (RawObservationItem) Schema(reg huma.Registry) *huma.Schema {
	return reg.Schema(reflect.TypeFor[ObservationRequestView](), true, "ObservationRequestView")
}

// MaintenanceObservationsTrimResult is the result variant for `action: "observations_trim"`.
type MaintenanceObservationsTrimResult struct {
	Action    string `json:"action" enum:"observations_trim"`
	Completed bool   `json:"completed"`
}

// MaintenanceResponseBindingsResult is the result variant for `action: "response_bindings"`.
type MaintenanceResponseBindingsResult struct {
	Action  string `json:"action" enum:"response_bindings"`
	Deleted int    `json:"deleted"`
}

// MaintenanceAdminTokensResult is the result variant for `action: "admin_tokens"`.
type MaintenanceAdminTokensResult struct {
	Action  string `json:"action" enum:"admin_tokens"`
	Deleted int    `json:"deleted"`
}

// MaintenanceCatalogOrphansResult is the result variant for `action: "catalog_orphans"`.
type MaintenanceCatalogOrphansResult struct {
	Action       string `json:"action" enum:"catalog_orphans"`
	DeletedFiles int    `json:"deleted_files"`
	FreedBytes   int64  `json:"freed_bytes"`
}

// MaintenanceSQLiteCompactResult is the result variant for `action: "sqlite_compact"`.
type MaintenanceSQLiteCompactResult struct {
	Action      string `json:"action" enum:"sqlite_compact"`
	BeforeBytes int64  `json:"before_bytes"`
	AfterBytes  int64  `json:"after_bytes"`
	FreedBytes  int64  `json:"freed_bytes"`
}

// MaintenanceCleanupResult is a discriminated union across all 5 maintenance
// cleanup actions (`observations_trim`, `response_bindings`, `admin_tokens`,
// `catalog_orphans`, `sqlite_compact`).
type MaintenanceCleanupResult struct {
	payload any
}

func NewMaintenanceObservationsTrimResult() MaintenanceCleanupResult {
	return MaintenanceCleanupResult{payload: MaintenanceObservationsTrimResult{Action: "observations_trim", Completed: true}}
}

func NewMaintenanceResponseBindingsResult(deleted int) MaintenanceCleanupResult {
	return MaintenanceCleanupResult{payload: MaintenanceResponseBindingsResult{Action: "response_bindings", Deleted: deleted}}
}

func NewMaintenanceAdminTokensResult(deleted int) MaintenanceCleanupResult {
	return MaintenanceCleanupResult{payload: MaintenanceAdminTokensResult{Action: "admin_tokens", Deleted: deleted}}
}

func NewMaintenanceCatalogOrphansResult(deletedFiles int, freedBytes int64) MaintenanceCleanupResult {
	return MaintenanceCleanupResult{payload: MaintenanceCatalogOrphansResult{Action: "catalog_orphans", DeletedFiles: deletedFiles, FreedBytes: freedBytes}}
}

func NewMaintenanceSQLiteCompactResult(beforeBytes, afterBytes, freedBytes int64) MaintenanceCleanupResult {
	return MaintenanceCleanupResult{payload: MaintenanceSQLiteCompactResult{Action: "sqlite_compact", BeforeBytes: beforeBytes, AfterBytes: afterBytes, FreedBytes: freedBytes}}
}

func (r MaintenanceCleanupResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.payload)
}

func (MaintenanceCleanupResult) Schema(reg huma.Registry) *huma.Schema {
	sTrim := reg.Schema(reflect.TypeFor[MaintenanceObservationsTrimResult](), true, "")
	sBindings := reg.Schema(reflect.TypeFor[MaintenanceResponseBindingsResult](), true, "")
	sTokens := reg.Schema(reflect.TypeFor[MaintenanceAdminTokensResult](), true, "")
	sOrphans := reg.Schema(reflect.TypeFor[MaintenanceCatalogOrphansResult](), true, "")
	sCompact := reg.Schema(reflect.TypeFor[MaintenanceSQLiteCompactResult](), true, "")

	union := &huma.Schema{
		OneOf: []*huma.Schema{sTrim, sBindings, sTokens, sOrphans, sCompact},
		Discriminator: &huma.Discriminator{
			PropertyName: "action",
			Mapping: map[string]string{
				"observations_trim": sTrim.Ref,
				"response_bindings": sBindings.Ref,
				"admin_tokens":      sTokens.Ref,
				"catalog_orphans":   sOrphans.Ref,
				"sqlite_compact":    sCompact.Ref,
			},
		},
	}
	if mr, ok := reg.(*managementRegistry); ok {
		return mr.registerCustomSchema("MaintenanceCleanupResult", union)
	}
	union.PrecomputeMessages()
	reg.Map()["MaintenanceCleanupResult"] = union
	return &huma.Schema{Ref: schemaRefPrefix + "MaintenanceCleanupResult"}
}

// ClearCooldownBody represents all 4 discriminated request forms for
// POST /runtime/cooldowns/clear. Every variant requires an explicit `scope`.
type ClearCooldownBody struct {
	Scope           string `json:"scope"`
	UpstreamID      string `json:"upstream_id,omitempty"`
	CredentialID    string `json:"credential_id,omitempty"`
	NativeInterface string `json:"native_interface,omitempty"`
	Version         string `json:"version,omitempty"`
	Operation       string `json:"operation,omitempty"`
	WireModel       string `json:"wire_model,omitempty"`
}

func (ClearCooldownBody) Schema(reg huma.Registry) *huma.Schema {
	minOne := 1
	register := func(name string, s *huma.Schema) *huma.Schema {
		if mr, ok := reg.(*managementRegistry); ok {
			return mr.registerCustomSchema(name, s)
		}
		s.PrecomputeMessages()
		reg.Map()[name] = s
		return &huma.Schema{Ref: schemaRefPrefix + name}
	}
	refAll := register("ClearCooldownAll", &huma.Schema{
		Type: huma.TypeObject,
		Properties: map[string]*huma.Schema{
			"scope": {Type: huma.TypeString, Enum: []any{"all"}},
		},
		Required:             []string{"scope"},
		AdditionalProperties: false,
	})
	refUpstream := register("ClearCooldownUpstream", &huma.Schema{
		Type: huma.TypeObject,
		Properties: map[string]*huma.Schema{
			"scope":       {Type: huma.TypeString, Enum: []any{gateway.CooldownScopeUpstream}},
			"upstream_id": {Type: huma.TypeString, MinLength: &minOne},
		},
		Required:             []string{"scope", "upstream_id"},
		AdditionalProperties: false,
	})
	refCredential := register("ClearCooldownCredential", &huma.Schema{
		Type: huma.TypeObject,
		Properties: map[string]*huma.Schema{
			"scope":         {Type: huma.TypeString, Enum: []any{gateway.CooldownScopeCredential}},
			"credential_id": {Type: huma.TypeString, MinLength: &minOne},
		},
		Required:             []string{"scope", "credential_id"},
		AdditionalProperties: false,
	})
	refTarget := register("ClearCooldownTarget", &huma.Schema{
		Type: huma.TypeObject,
		Properties: map[string]*huma.Schema{
			"scope":            {Type: huma.TypeString, Enum: []any{gateway.CooldownScopeTarget}},
			"credential_id":    {Type: huma.TypeString, MinLength: &minOne},
			"native_interface": {Type: huma.TypeString, Enum: []any{string(database.NativeOpenAI), string(database.NativeAnthropic), string(database.NativeGemini)}},
			"version":          {Type: huma.TypeString, MinLength: &minOne},
			"operation":        {Type: huma.TypeString, MinLength: &minOne},
			"wire_model":       {Type: huma.TypeString, MinLength: &minOne},
		},
		Required:             []string{"scope", "credential_id", "native_interface", "version", "operation", "wire_model"},
		AdditionalProperties: false,
	})
	union := &huma.Schema{
		OneOf: []*huma.Schema{refAll, refUpstream, refCredential, refTarget},
		Discriminator: &huma.Discriminator{
			PropertyName: "scope",
			Mapping: map[string]string{
				"all":                           refAll.Ref,
				gateway.CooldownScopeUpstream:   refUpstream.Ref,
				gateway.CooldownScopeCredential: refCredential.Ref,
				gateway.CooldownScopeTarget:     refTarget.Ref,
			},
		},
	}
	return register("ClearCooldownBody", union)
}

// ---------------------------------------------------------------------------
// Query & optional-empty-body parsing helpers
// ---------------------------------------------------------------------------

func parseOptionalID(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	return parseID(raw)
}

func parseOptionalRFC3339(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, errInvalidInput
	}
	return t, nil
}

func parseOptionalStrictBool(raw string) (bool, error) {
	switch raw {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, errInvalidInput
	}
}

func parseOptionalIntRange(raw string, def, minVal, maxVal int) (int, error) {
	if raw == "" {
		return def, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < minVal || v > maxVal {
		return 0, errInvalidInput
	}
	return v, nil
}

func parseOptionalInt(raw string) (int, error) {
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errInvalidInput
	}
	return v, nil
}

// decodeOptionalEmptyBody accepts either a truly empty/whitespace body (no
// Content-Type required, or application/json) or `{}` with `application/json`,
// and rejects non-JSON Content-Type, non-object JSON, unknown fields, trailing
// data, or payloads exceeding maxAdminBody.
func decodeOptionalEmptyBody(req *http.Request) error {
	if req == nil {
		return nil
	}
	if req.Header.Get("Content-Type") != "" {
		if err := checkJSONContentType(req, true); err != nil {
			return err
		}
	}
	if req.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(req.Body, maxAdminBody+1))
	if err != nil || int64(len(raw)) > maxAdminBody {
		return errJSON
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if err := checkJSONContentType(req, true); err != nil {
		return err
	}
	if trimmed[0] != '{' {
		return errJSON
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&struct{}{}); err != nil {
		return errJSON
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errJSON
	}
	return nil
}
