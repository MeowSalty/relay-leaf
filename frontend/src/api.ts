import { queryOptions, type QueryClient } from "@tanstack/react-query";
import type { components, paths } from "./api.generated";

const prefix = "/api/admin/v1";

type Schema<K extends keyof components["schemas"]> = components["schemas"][K];

// ---------------------------------------------------------------------------
// RFC 9457 Problem Details & Core Error Types
// ---------------------------------------------------------------------------

export type ProblemCode = Schema<"Problem">["code"] | "network";
export type ProblemDetails = Schema<"ProblemDetails">;

export type Problem = {
  code: ProblemCode;
  message: string;
  field?: string;
  line?: number;
  column?: number;
  details?: ProblemDetails;
  status?: number;
  title?: string;
  type?: string;
};

export class APIError extends Error {
  constructor(readonly status: number, readonly problem: Problem) {
    super(problem.message);
  }
}

// ---------------------------------------------------------------------------
// Core Operation, Mutation & Auth Types (Schema-Backed)
// ---------------------------------------------------------------------------

export type Application = Schema<"OperationResult">["application"];
export type Outcome = Schema<"OperationResult">;
export type RestrictionResult = Schema<"RestrictionResult">;
export type RestrictionStateBody = Schema<"RestrictionStateBody">;
export type RestrictionStateRequest = Schema<"RestrictionStateRequestInput">;
export type CreatedIDBody = Schema<"CreatedIDBody">;
export type ResultBody = Schema<"ResultBody">;

export interface MutationResult {
  result?: Outcome;
  id?: string;
  material?: string;
  restriction?: RestrictionResult;
  gateway_key_id?: string;
  upstream_id?: string;
  credential_id?: string;
  credential_ids?: string[];
  request_profile_id?: string;
  added_condition_ids?: string[];
}

export type Account = Schema<"AdminAccount">;
export type CreateAccountInput = Schema<"CreateAccountBodyInput">;
export type AccountStateInput = Schema<"AccountStateBodyInput">;
export type SessionLoginInput = Schema<"SessionLoginBodyInput">;
export type ChangePasswordInput = Schema<"ChangePasswordBodyInput">;
export type AdminTokenScope = "read" | "config:write";
export type AdminToken = Schema<"AdminToken">;
export type AdminTokenCreateInput = Schema<"CreateAdminTokenBodyInput">;
export type AdminTokenCreateResult = Schema<"AdminTokenCreatedBody">;
export type AdminTokenRevokeResult = Schema<"AdminTokenRevokedBody">;
export type AdminTokenCurrent = Schema<"AdminTokenCurrentBody">;
export type Session = Schema<"SessionView">;
export type Status = Schema<"StatusBody">;

// ---------------------------------------------------------------------------
// Shared Config Primitives, Marks & Generic Detail / Change Helpers
// ---------------------------------------------------------------------------

export type Protocol = Schema<"CatalogMatch">["native_interface"];
export type PolicyOwnerKind = "request_profile" | "upstream" | "credential";
export type Marks = { [key: string]: string | Marks };

export function asMarks(raw: unknown): Marks {
  return raw && typeof raw === "object" ? (raw as Marks) : {};
}

export interface Detail<T, R = PolicyReference, M extends Marks = Marks> {
  item: T;
  marks: M;
  references?: R[];
}

export interface Change<T = unknown> {
  baseline: string;
  value: T;
}

export function change<T>(original: T, value: T, mark: string | Marks | undefined): Change<T> | undefined {
  if (JSON.stringify(original) === JSON.stringify(value)) return undefined;
  if (typeof mark !== "string") {
    throw new APIError(0, { code: "edit_baseline", message: "此字段缺少当前编辑标记。请重新读取该对象。" });
  }
  return { baseline: mark, value };
}

// ---------------------------------------------------------------------------
// Config Resource DTO Aliases (Schema-Backed)
// ---------------------------------------------------------------------------

// Policies
export type PolicyBinding = Schema<"PolicyBinding">;
export type PolicyBindingInput = Schema<"PolicyBindingInput">;
export type PolicyReferenceView = Schema<"PolicyReferenceView">;
export type PolicyReference = PolicyReferenceView;
export type PolicySummary = Schema<"PolicySummary">;
export type PolicySource = Schema<"PolicySource">;
export type PolicyEditMarks = Schema<"PolicyEditMarks">;
export type PolicyDetail = Schema<"PolicyDetailBody">;
export type PolicyInput = Schema<"PolicyInputBody">;
export type PolicyEdit = Schema<"PolicyEditInput">;

// Upstreams
export type UpstreamItem = Schema<"UpstreamItem">;
export type Upstream = UpstreamItem;
export type UpstreamConnection = Schema<"UpstreamConnection">;
export type UpstreamConnectionInput = Schema<"UpstreamConnectionInput">;
export type UpstreamConnectionEdit = Schema<"UpstreamConnectionEditInput">;
export type UpstreamConnectionMarks = Schema<"UpstreamConnectionMarks">;
export type EffectiveConnection = Schema<"EffectiveConnection">;
export type UpstreamRuntime = Schema<"UpstreamRuntime">;
export type UpstreamConfig = Schema<"UpstreamConfigInput">;
export type UpstreamEdit = Schema<"UpstreamEditInput">;
export type UpstreamEditMarks = Schema<"UpstreamEditMarks">;
export type UpstreamDetail = Schema<"UpstreamDetailBody">;

// Credentials
export type UpstreamAuth = Schema<"UpstreamAuth">;
export type UpstreamAuthInput = Schema<"UpstreamAuthInput">;
export type UpstreamAuthMode = Schema<"UpstreamAuth">["mode"];
export type EffectiveUpstreamAuth = Schema<"EffectiveUpstreamAuth">;
export type CatalogFilter = Schema<"CatalogFilter">;
export type CatalogFilterInput = Schema<"CatalogFilterInput">;
export type ModelAccess = Schema<"ModelAccess">;
export type ModelAccessInput = Schema<"ModelAccessInput">;
export type CredentialItem = Schema<"CredentialItem">;
export type Credential = CredentialItem;
export type CredentialInput = Schema<"CredentialInputBody">;
export type CredentialEditInput = Schema<"CredentialEditInputBody">;
export type CredentialEditMarks = Schema<"UpstreamCredentialEditMarks">;
export type CredentialDetail = Schema<"CredentialDetailBody">;

// Request Profiles
export type TargetLabels = Schema<"TargetLabelInput">;
export type TargetLabelsInput = Schema<"TargetLabelInputBody">;
export type TargetConditionView = Schema<"TargetConditionView">;
export type TargetConditionViewInput = Schema<"TargetConditionViewInput">;
export type TargetConditionAddInput = Schema<"TargetConditionAddInput">;
export type TargetConditionPatchInput = Schema<"TargetConditionPatchInput">;
export type TargetConditionMarks = Schema<"TargetConditionMarks">;
export type TargetObjectEditInput = Schema<"TargetObjectEditInput">;
export type TargetRangeView = Schema<"TargetRangeView">;
export type TargetRangeViewInput = Schema<"TargetRangeViewInput">;
export type TargetSelectionView = Schema<"TargetSelectionView">;
export type TargetSelectionViewInput = Schema<"TargetSelectionViewInput">;
export type TargetDimension = NonNullable<Schema<"TargetConditionAddInput">["dimension"]>;
export type TargetEffect = NonNullable<Schema<"TargetConditionAddInput">["effect"]>;
export type ModelListMode = "public_and_passthrough_models" | "public_only" | "disabled";
export type NativePassthroughMode = Schema<"ProfileView">["native_passthrough_mode"];
export type CapacityWaitMode = "reject" | "wait_when_exhausted" | "wait_highest_priority";
export type RetryRuleMode = "failover_only" | "same_target_only" | "failover_first" | "same_target_first";
export type RetryRule = Schema<"RetryRule">;
export type RetryRuleInput = Schema<"RetryRuleInput">;
export type Routing = Schema<"Routing">;
export type RoutingInput = Schema<"RoutingInput">;
export type SessionSource = Schema<"Source">;
export type SessionSourceInput = Schema<"SourceInput">;
export type ProfileView = Schema<"ProfileView">;
export type Profile = ProfileView;
export type ProfileCreateRequest = Schema<"ProfileCreateRequestInput">;
export type ProfilePatchRequest = Schema<"ProfilePatchRequestInput">;
export type ProfilePatchResult = Schema<"ProfilePatchBody">;
export type ProfileEditMarks = Schema<"RequestProfileEditMarks">;
export type ProfileDetail = Schema<"ProfileDetailBody">;
export type RequestProfileReference = Schema<"RequestProfileReference">;

// Gateway Keys
export type GatewayKey = Schema<"GatewayKey">;
export type GatewayKeyCreateRequest = Schema<"NewGatewayKeyInput">;
export type GatewayKeyCreatedResult = Schema<"GatewayKeyCreatedBody">;
export type GatewayKeyPatchRequest = Schema<"GatewayKeyPatchBodyInput">;
export type GatewayKeyEditMarks = Schema<"GatewayKeyEditMarks">;
export type GatewayKeyDetail = Schema<"GatewayKeyDetailBody">;

// Outbound Proxies
export type OutboundProxy = Schema<"OutboundProxy">;
export type OutboundProxySummary = Schema<"OutboundProxySummary">;
export type OutboundProxyReference = Schema<"OutboundProxyReference">;
export type OutboundProxyInput = Schema<"OutboundProxyInputBody">;
export type OutboundProxyEdit = Schema<"OutboundProxyEditInput">;
export type OutboundProxyEditMarks = Schema<"OutboundProxyEditMarks">;
export type OutboundProxyDetail = Schema<"ProxyDetailBody">;

// Public Models & Rules
export type PublicModel = Schema<"PublicModel">;
export type ModelRule = Schema<"ModelRule">;
export type ModelRuleMatch = Schema<"ModelMatchInput">;
export type ModelRuleMarks = Schema<"ModelRuleMarks">;
export type NewPublicModel = Schema<"NewPublicModelInput">;
export type ModelEdit = Schema<"ModelEditInput">;
export type NewModelRule = Schema<"NewModelRuleInput">;
export type ModelRuleEdit = Schema<"ModelRuleEditInput">;
export type PublicModelMarks = Schema<"PublicModelMarks">;
export type ModelDetail = Schema<"ModelDetailBody">;

// Catalog & Upstream Model Discovery
export type CatalogEntry = Schema<"CatalogEntry">;
export type CatalogCandidate = Schema<"CatalogCandidate">;
export type CatalogMatch = Schema<"CatalogMatch">;
export type CatalogBody = Schema<"CatalogBody">;
export type CatalogSnapshot = Schema<"CredentialCatalogModelsBody">;
export type CatalogRefreshStatus = Schema<"CatalogStatus">;
export type FilterPreview = Schema<"CatalogFilterPreview">;
export type UpstreamCatalogPreview = Schema<"UpstreamCatalogPreviewInput">;
export type UpstreamModelsPreviewResult = Schema<"UpstreamModelsPreviewBody">;
export type UpstreamFilterPreviewRequest = Schema<"UpstreamFilterPreviewRequestInput">;
export type RefreshCredentialModelsRequest = Schema<"RefreshCredentialModelsRequestInput">;
export type RefreshCredentialModelsResult = Schema<"RefreshCredentialModelsBody">;

// Composite Config Operations & Labels
export type Qualification = Schema<"UpstreamAccessQualification">;
export type QualificationGap = Schema<"UpstreamAccessGap">;
export type QualificationGapReason = "unbound" | "missing_upstream_default" | "invalid_bearer_material";
export type UpstreamAccessRequest = Schema<"UpstreamAccessRequestInput">;
export type UpstreamAccessResult = Schema<"UpstreamAccessCreatedBody">;
export type MinimalAccessRequest = Schema<"MinimalAccessRequestInput">;
export type MinimalAccessResult = Schema<"MinimalAccessCreatedBody">;
export type ReplaceCredentialReference = Schema<"ReplaceCredentialReferenceInput">;
export type ReplaceCredentialRequest = Schema<"ReplaceCredentialRequestInput">;
export type LabelRenameRequest = Schema<"LabelRenameRequestInput">;
export type LabelRenameLocation = Schema<"LabelRenameLocation">;
export type LabelRenamePreview = Schema<"LabelRenamePreviewBody">;

// Publication & Secrets
export type Publication = Schema<"Publication">;
export type PublicationList = Schema<"PublicationListBody">;
export type SecretMaterial = Schema<"SecretMaterialBody">;
export type SecretPassword = Schema<"SecretPasswordBody">;

// ---------------------------------------------------------------------------
// Domain Enumerations (UI Lookup / Filter Unions)
// ---------------------------------------------------------------------------

export type HealthTier = "normal" | "degraded" | "suspended";
export type RuntimeScope = "current_process";
export type CooldownKind = "cooldown" | "suspend";
export type CooldownScope = "target" | "credential" | "upstream";
export type CooldownTrigger =
  | "status_429"
  | "status_5xx"
  | "status_4xx"
  | "transport_failure"
  | "auth_failure"
  | "insufficient_balance"
  | "model_not_found"
  | "policy_isolate";

export type RequestStage =
  | "operation"
  | "authentication"
  | "configuration"
  | "input"
  | "routing"
  | "attempt"
  | "delivery"
  | "canceled";

export type InFlightStage =
  | "operation"
  | "authentication"
  | "configuration"
  | "input"
  | "routing"
  | "attempt"
  | "waiting_capacity"
  | "waiting_retry"
  | "delivery";

export type InFlightPhase =
  | "waiting_response"
  | "response_headers"
  | "streaming"
  | "delivering";

export type AttemptState = "started" | "ended" | "incomplete" | "transport_failure";
export type AttemptSendingState = "unknown" | "not_sent" | "sent";
export type ResponseMode = "sse" | "non_stream" | "none";
export type DeliveryState = "none" | "committed" | "partial" | "unknown";
export type UsageCompleteness = "complete" | "unfinalized" | "partial" | "unknown" | "null";
export type ObservationState = "observed" | "partial" | "unknown" | "missing" | "not_applicable";
export type AttemptTerminal =
  | "completed"
  | "failed"
  | "incomplete"
  | "cancelled"
  | "queued"
  | "in_progress"
  | "done"
  | "stopped"
  | "error";
export type TransportError = "connect" | "write" | "timeout" | "response" | "other";
export type TransportErrorDetail =
  | "proxy_auth"
  | "proxy_connect"
  | "dns"
  | "tls"
  | "transport_timeout"
  | "connect_refused"
  | "connection_reset"
  | "eof"
  | "first_byte_timeout"
  | "attempt_timeout"
  | "idle_timeout";
export type RequestModelState = "available" | "missing" | "invalid" | "ambiguous" | "unavailable";
export type RequestAuthState = "accepted" | "rejected";
export type UsageSemantics =
  | "openai_generation"
  | "openai/responses_compact"
  | "openai/responses_input_tokens"
  | "openai/embeddings"
  | "openai/images_generations"
  | "openai/audio_speech"
  | "openai/moderations"
  | "anthropic_generation"
  | "anthropic/count_tokens"
  | "gemini_generation"
  | "gemini/count_tokens"
  | "gemini/embeddings";
export type CoverageGapReason = "queue_full" | "save_failed" | "encoding_failed";
export type DiagnosticSource = "policy" | "upstream";
export type DiagnosticCategory =
  | "budget"
  | "invalid_output"
  | "invalid_input"
  | "policy_error"
  | "upstream_error"
  | "upstream_sse_error";
export type DiagnosticScope = "request_profile" | "target" | "response";
export type DiagnosticWindow =
  | "prepare_request"
  | "response_headers"
  | "response_body"
  | "response_frame"
  | "attempt_result"
  | "response"
  | "failover";
export type DiagnosticTextState =
  | "disabled"
  | "unavailable"
  | "recorded"
  | "omitted"
  | "policy_excluded"
  | "saved";
export type GroupByDimension = "upstream" | "credential" | "wire_model" | "caller" | "reasoning_effort";
export type RequestOutcomeFilter = "" | "ok" | "failed" | "canceled";
export type AttemptOutcomeFilter =
  | ""
  | "ok"
  | "failed"
  | "rate_limited"
  | "client_error"
  | "server_or_transport_error"
  | "canceled";
export type ObservationOutcomeFilter = RequestOutcomeFilter | AttemptOutcomeFilter;
export type GatewayErrorCode =
  | "operation_not_supported"
  | "invalid_query"
  | "authentication_required"
  | "configuration_unavailable"
  | "request_too_large"
  | "request_timeout"
  | "invalid_body"
  | "policy_failure"
  | "continuation_unavailable"
  | "model_unavailable"
  | "no_target"
  | "selection_unavailable"
  | "model_mapping_failed"
  | "invalid_target"
  | "target_unavailable"
  | "capacity_queue_full"
  | "capacity_wait_timeout"
  | "upstream_aborted"
  | "upstream_timeout"
  | "upstream_failure"
  | "upstream_upgrade"
  | "upstream_encoding"
  | "upstream_error"
  | "unexpected_response_content_type";
export type AnalyticsSeriesStep = "auto" | "5m" | "1h" | "day";
export type AnalyticsResolution = "5m" | "1h";
export type AnalyticsBreakdownDimension =
  | "caller"
  | "model"
  | "upstream"
  | "credential"
  | "wire_model"
  | "request_profile"
  | "operation"
  | "reasoning_effort";
export type AnalyticsErrorKind = "gateway" | "upstream" | "transport" | "policy";
export type LogLevel = "debug" | "info" | "warn" | "error";

// ---------------------------------------------------------------------------
// Observations, Diagnostics & Analytics Types (Schema-Backed)
// ---------------------------------------------------------------------------

export type UsageSubtotal = Schema<"Subtotal">;
export type UsageCounterDetail = Schema<"Counter">;
export type UsageCounter = Partial<UsageSubtotal & UsageCounterDetail>;
export type Usage = Schema<"Usage">;
export type UsageGroup = Schema<"UsageGroup">;
export type UsageViews = Schema<"UsageViews">;
export type DeliveryFact = Schema<"Delivery">;
export type DiagnosticItem = Schema<"Diagnostic">;

export type AttemptReport = Schema<"Report">;
export type ObservationAttempt = Schema<"ObservationAttempt">;
export type SavedAttempt = Schema<"SavedAttempt">;
export type Attempt = SavedAttempt;
export type ObservationRequest = Schema<"ObservationRequestView">;
export type Observation = ObservationRequest;

export type CoverageGap = Schema<"ObservationGap">;
export type ObservationCoverage = Schema<"ObservationCoverage">;
export type ObservationStats = Schema<"ObservationStats">;
export type ObservationStatsResponse = Schema<"ObservationStatsBody">;
export type AttemptBreakdownItem = Schema<"AttemptBreakdownItem">;
export type AttemptBreakdown = Schema<"AttemptBreakdown">;
export type AttemptStatsResponse = Schema<"AttemptStatsBody">;
export type ObservationsListResponse = Schema<"ObservationsListBody">;
export type AttemptsListResponse = Schema<"AttemptsListBody">;
export type ObservationDiagnosticsResponse = Schema<"ObservationDiagnosticsBody">;
export type InFlightDiagnosticsResponse = Schema<"InFlightDiagnosticsBody">;

export type AnalyticsDurationSummary = Schema<"AnalyticsDurationStats">;
export type AnalyticsLatencySummary = Schema<"AnalyticsLatencyStats">;
export type AnalyticsOutcomeCounts = Schema<"AnalyticsOutcomeCounts">;
export type AnalyticsRequestStats = Schema<"AnalyticsRequestSummary">;
export type AnalyticsAttemptStats = Schema<"AnalyticsAttemptSummary">;
export type AnalyticsSummary = Schema<"AnalyticsSummary">;
export type AnalyticsSeriesPoint = Schema<"AnalyticsSeriesPoint">;
export type AnalyticsBreakdownSeriesBucket = Schema<"AnalyticsBreakdownSeriesBucket">;
export type AnalyticsBreakdownSeriesPoint = Schema<"AnalyticsBreakdownSeriesPoint">;
export type AnalyticsBreakdownSeries = Schema<"AnalyticsBreakdownSeries">;
export type AnalyticsBreakdown = Schema<"AnalyticsBreakdown">;
export type AnalyticsBreakdownItem = Schema<"AnalyticsBreakdownItem">;
export type AnalyticsErrorsByKind = Schema<"AnalyticsErrorsByKind">;
export type AnalyticsErrors = Schema<"AnalyticsErrors">;
export type AnalyticsErrorItem = Schema<"AnalyticsErrorItem">;
export type AnalyticsRetentionInfo = Schema<"AnalyticsRetention">;
export type ObservationAnalyticsResponse = Schema<"ObservationAnalyticsBody">;

export type ClearObservationsScope = NonNullable<Schema<"ClearObservationsRequestInput">["scope"]>;
export interface ClearObservationsBody {
  scope: ClearObservationsScope;
  until: string;
  include_rollups?: boolean;
}
export type ClearObservationsResult = Schema<"ClearObservationsBody">;

// ---------------------------------------------------------------------------
// Runtime Health, In-Flight & Logging Types (Schema-Backed)
// ---------------------------------------------------------------------------

export type OutcomeCounts = Schema<"OutcomeCounts">;
export type LatencySummary = Schema<"LatencySummary">;
export type RuntimeWindow = Schema<"HealthWindow">;
export type RuntimeBucket = Schema<"HealthBucket">;
export type ShortWindowSummary = Schema<"ShortWindowSummary">;
export type ShortWindowTarget = Schema<"ShortWindowTarget">;
export type RuntimeFailureSummary = Schema<"RuntimeFailureSummary">;
export type RuntimeUpstream = Schema<"UpstreamHealth">;
export type RuntimeCredential = Schema<"CredentialHealth">;
export type ActiveCooldown = Schema<"ActiveCooldown">;
export type RuntimeHealth = Schema<"RuntimeHealth">;

export type InFlightAttempt = Schema<"InFlightAttempt">;
export type InFlightCompletedAttempt = Schema<"InFlightCompletedAttempt">;
export type InFlightRequest = Schema<"InFlightRequest">;
export type InFlightSnapshot = Schema<"InFlightSnapshot">;

export type ClearCooldownBody = Schema<"ClearCooldownBody">;
export type ClearCooldownsResult = Schema<"ClearCooldownsResponseBody">;

export type RuntimeLogging = Schema<"LogStatus">;
export interface SetRuntimeLogLevelInput {
  level: LogLevel;
  duration_sec?: number;
}
export type SetRuntimeLogLevelResponse = Schema<"RuntimeLogLevelBody">;

// ---------------------------------------------------------------------------
// System Settings, Overview & Maintenance Types (Schema-Backed)
// ---------------------------------------------------------------------------

export type ObservationSettings = Schema<"ObservationSettings">;
export type CleanupSettings = Schema<"CleanupSettings">;
export type CatalogSettings = Schema<"CatalogSettings">;
export type HealthSettings = Schema<"HealthSettings">;
export type LifetimesSettings = Schema<"LifetimesSettings">;
export type SystemSettings = Schema<"SystemSettings">;
export type SystemSettingsGroupKey = keyof SystemSettings;
export type SystemSettingsMarks = Schema<"SystemSettingsMarks">;
export type ObservationRetentionState = Schema<"ObservationRetentionState">;
export type RetentionState = ObservationRetentionState;
export type SystemSettingsResponse = Schema<"SystemSettingsBody">;
export type SystemSettingsPatch = Schema<"SystemSettingsPatchInput">;
export type SystemSettingsPatchResponse = Schema<"SystemSettingsPatchBody">;

export type ObservationQueueStats = Schema<"ObservationQueueStats">;
export type MemoryOverview = Schema<"MemoryOverview">;
export type SystemRuntimeOverview = Schema<"SystemRuntimeOverview">;
export type TableStorageStats = Schema<"TableStorageStats">;
export type SQLiteStorageStats = Schema<"SQLiteStorageStats">;
export type PostgresStorageStats = Schema<"PostgresStorageStats">;
export type CatalogCacheStats = Schema<"CatalogCacheStats">;
export type SystemStorageOverview = Schema<"StorageOverview">;
export type SystemMaintenanceOverview = Schema<"MaintenanceStats">;
export type SystemOverview = Schema<"SystemOverviewBody">;

export type MaintenanceCleanupAction = NonNullable<Schema<"MaintenanceCleanupRequestInput">["action"]>;
export type MaintenanceCleanupResult = Schema<"MaintenanceCleanupResult">;

// ---------------------------------------------------------------------------
// Typed OpenAPI Transport Layer
// ---------------------------------------------------------------------------

type HttpMethod = "get" | "post" | "patch" | "delete";

type PathMethod<P extends keyof paths> = {
  [M in HttpMethod]: paths[P][M] extends { responses: unknown } ? M : never;
}[HttpMethod];

type OperationOf<P extends keyof paths, M extends PathMethod<P>> = NonNullable<paths[P][M]>;

type RawPathParams<Op> = Op extends { parameters: { path?: unknown } }
  ? Op["parameters"]["path"]
  : never;
type PathParamsOf<Op> = [NonNullable<RawPathParams<Op>>] extends [never] ? never : NonNullable<RawPathParams<Op>>;

type RawQueryParams<Op> = Op extends { parameters: { query?: unknown } }
  ? Op["parameters"]["query"]
  : never;
type QueryParamsOf<Op> = [NonNullable<RawQueryParams<Op>>] extends [never] ? never : NonNullable<RawQueryParams<Op>>;
type QueryRequired<Op> = [QueryParamsOf<Op>] extends [never]
  ? false
  : undefined extends RawQueryParams<Op>
    ? false
    : true;

type RawRequestBody<Op> = Op extends { requestBody?: unknown }
  ? Op["requestBody"]
  : never;
type JsonRequestBody<Op> = [NonNullable<RawRequestBody<Op>>] extends [never]
  ? never
  : NonNullable<RawRequestBody<Op>> extends { content: { "application/json": infer B } }
    ? B
    : never;
type BodyRequired<Op> = [JsonRequestBody<Op>] extends [never]
  ? false
  : undefined extends RawRequestBody<Op>
    ? false
    : true;

type SuccessResponseOf<Op> = Op extends { responses: infer R }
  ? R extends { 200: { content: { "application/json": infer B } } }
    ? B
    : R extends { 201: { content: { "application/json": infer B } } }
      ? B
      : R extends { 204: { content?: never } }
        ? void
        : never
  : never;

type RequestOptionsOf<Op> =
  & ([PathParamsOf<Op>] extends [never] ? { params?: never } : { params: PathParamsOf<Op> })
  & ([QueryParamsOf<Op>] extends [never]
      ? { query?: never }
      : QueryRequired<Op> extends true
        ? { query: QueryParamsOf<Op> }
        : { query?: QueryParamsOf<Op> })
  & ([JsonRequestBody<Op>] extends [never]
      ? { body?: never }
      : BodyRequired<Op> extends true
        ? { body: JsonRequestBody<Op> }
        : { body?: JsonRequestBody<Op> })
  & {
      signal?: AbortSignal;
      readOnly?: boolean;
    };

type HasRequiredOption<Op> = [PathParamsOf<Op>] extends [never]
  ? QueryRequired<Op> extends true
    ? true
    : BodyRequired<Op>
  : true;

function parseProblem(data: unknown, response: Response): Problem | undefined {
  if (!data || typeof data !== "object") return undefined;
  const record = data as Record<string, unknown>;
  if (typeof record.code !== "string" || !record.code) return undefined;
  const detail = typeof record.detail === "string" && record.detail ? record.detail : undefined;
  const title = typeof record.title === "string" && record.title ? record.title : undefined;
  const problem: Problem = {
    code: record.code as ProblemCode,
    message: detail ?? title ?? (response.statusText || "请求失败。"),
  };
  if (typeof record.field === "string") problem.field = record.field;
  if (typeof record.line === "number") problem.line = record.line;
  if (typeof record.column === "number") problem.column = record.column;
  if (record.details && typeof record.details === "object") {
    problem.details = record.details as ProblemDetails;
  }
  if (typeof record.status === "number") problem.status = record.status;
  if (title) problem.title = title;
  if (typeof record.type === "string") problem.type = record.type;
  return problem;
}

async function transport<T>(
  path: string,
  init: {
    method?: "POST" | "PATCH" | "DELETE";
    body?: unknown;
    signal?: AbortSignal;
    readOnly?: boolean;
  } = {},
): Promise<T> {
  const changesState = !!init.method && !init.readOnly;
  const noResponse: Problem = changesState
    ? { code: "commit_unknown", message: "未收到可核实的操作结果。" }
    : { code: "network", message: "无法连接管理服务。" };

  let response: Response;
  try {
    response = await fetch(prefix + path, {
      method: init.method,
      body: init.body === undefined ? undefined : JSON.stringify(init.body),
      headers: init.body === undefined ? undefined : { "Content-Type": "application/json" },
      signal: init.signal,
      credentials: "same-origin",
      cache: "no-store",
    });
  } catch (error) {
    if (init.signal?.aborted) throw error;
    throw new APIError(0, noResponse);
  }

  if (response.status === 204) return undefined as T;
  const data = await response.json().catch(() => undefined);
  if (!response.ok || data === undefined) {
    const parsed = parseProblem(data, response);
    throw new APIError(
      response.status,
      parsed ??
        (response.status === 401
          ? { code: "authentication_required", message: "登录状态已过期，请重新登录。" }
          : noResponse),
    );
  }
  return data as T;
}

async function requestPath<P extends keyof paths, M extends PathMethod<P>>(
  method: M,
  pathTemplate: P,
  ...args: HasRequiredOption<OperationOf<P, M>> extends true
    ? [options: RequestOptionsOf<OperationOf<P, M>>]
    : [options?: RequestOptionsOf<OperationOf<P, M>>]
): Promise<SuccessResponseOf<OperationOf<P, M>>> {
  const options = (args[0] ?? {}) as {
    params?: Record<string, string>;
    query?: Record<string, string | undefined>;
    body?: unknown;
    signal?: AbortSignal;
    readOnly?: boolean;
  };

  let url: string = pathTemplate;
  if (options.params) {
    url = url.replace(/\{([^}]+)\}/g, (_, key: string) =>
      encodeURIComponent(String(options.params?.[key] ?? "")),
    );
  }

  if (options.query) {
    const search = new URLSearchParams();
    for (const [key, value] of Object.entries(options.query)) {
      if (value !== undefined) search.set(key, value);
    }
    const suffix = search.toString();
    if (suffix) url += "?" + suffix;
  }

  return transport<SuccessResponseOf<OperationOf<P, M>>>(url, {
    method: method === "get" ? undefined : (method.toUpperCase() as "POST" | "PATCH" | "DELETE"),
    body: options.body,
    signal: options.signal,
    readOnly: options.readOnly,
  });
}

// ---------------------------------------------------------------------------
// 1. Session, Status & Accounts
// ---------------------------------------------------------------------------

export function getSession(signal?: AbortSignal): Promise<Session> {
  return requestPath("get", "/session", { signal });
}

export const sessionQuery = queryOptions({
  queryKey: ["session"] as const,
  queryFn: async ({ signal }) => {
    try {
      return await getSession(signal);
    } catch (error) {
      if (error instanceof APIError && error.status === 401) return null;
      throw error;
    }
  },
});

export function loginSession(body: { username: string; password: string }): Promise<Session> {
  return requestPath("post", "/session", { body });
}

export function logoutSession(): Promise<void> {
  return requestPath("delete", "/session");
}

export function changeSessionPassword(body: {
  current_password: string;
  new_password: string;
  revoke_tokens?: boolean;
}): Promise<ResultBody> {
  return requestPath("post", "/session/password", { body });
}

export function getStatus(signal?: AbortSignal): Promise<Status> {
  return requestPath("get", "/status", { signal });
}

export const statusQuery = queryOptions({
  queryKey: ["status"] as const,
  queryFn: ({ signal }) => getStatus(signal),
});

export async function clearSession(client: QueryClient) {
  await client.cancelQueries();
  client.setQueryData(["session"], null);
  clearPrivateQueries(client);
}

export function clearPrivateQueries(client: QueryClient) {
  client.removeQueries({ predicate: (query) => query.queryKey[0] !== "session" });
}

export function accountsQuery() {
  return queryOptions({
    queryKey: ["resources", "/accounts"] as const,
    queryFn: ({ signal }) => requestPath("get", "/accounts", { signal }),
    select: (data) => data.items ?? [],
  });
}

export function createAccount(body: { username: string; password: string }): Promise<CreatedIDBody> {
  return requestPath("post", "/accounts", { body });
}

export function setAccountState(id: string, body: { enabled: boolean }): Promise<ResultBody> {
  return requestPath("post", "/accounts/{id}/state", { params: { id }, body });
}

// ---------------------------------------------------------------------------
// 2. Admin Tokens
// ---------------------------------------------------------------------------

export function adminTokensQuery() {
  return queryOptions({
    queryKey: ["resources", "/admin-tokens"] as const,
    queryFn: ({ signal }) => requestPath("get", "/admin-tokens", { signal }),
    select: (data) => data.items ?? [],
  });
}

export function getCurrentAdminToken(signal?: AbortSignal): Promise<AdminTokenCurrent> {
  return requestPath("get", "/admin-tokens/current", { signal });
}

export function createAdminToken(body: {
  display_name: string;
  scopes: AdminTokenScope[];
  expires_at?: string | null;
}): Promise<AdminTokenCreateResult> {
  return requestPath("post", "/admin-tokens", { body });
}

export function revokeAdminToken(id: string): Promise<AdminTokenRevokeResult> {
  return requestPath("post", "/admin-tokens/{id}/revoke", { params: { id } });
}

export function deleteAdminToken(id: string): Promise<ResultBody> {
  return requestPath("delete", "/admin-tokens/{id}", { params: { id } });
}

// ---------------------------------------------------------------------------
// 3. Generic Resource Category APIs & Specific Query Builders
// ---------------------------------------------------------------------------

export type ResourceCategory =
  | "upstreams"
  | "proxies"
  | "credentials"
  | "request-profiles"
  | "gateway-keys"
  | "models"
  | "policies";

export type RestrictableCategory = "upstreams" | "credentials" | "gateway-keys";

export function isRestrictableCategory(category: ResourceCategory): category is RestrictableCategory {
  return category === "upstreams" || category === "credentials" || category === "gateway-keys";
}

type ConstrainedMap<K extends string, V, T extends Record<K, V>> = T;

export interface ResourceListItemMap {
  upstreams: UpstreamItem;
  proxies: OutboundProxySummary;
  credentials: CredentialItem;
  "request-profiles": ProfileView;
  "gateway-keys": GatewayKey;
  models: PublicModel;
  policies: PolicySummary;
}

export interface ResourceDetailItemMap {
  upstreams: UpstreamItem;
  proxies: OutboundProxy;
  credentials: CredentialItem;
  "request-profiles": ProfileView;
  "gateway-keys": GatewayKey;
  models: PublicModel;
  policies: PolicySource;
}

export type ResourceEditMarksMap = ConstrainedMap<ResourceCategory, Marks, {
  upstreams: UpstreamEditMarks;
  proxies: OutboundProxyEditMarks;
  credentials: CredentialEditMarks;
  "request-profiles": ProfileEditMarks;
  "gateway-keys": GatewayKeyEditMarks;
  models: PublicModelMarks;
  policies: PolicyEditMarks;
}>;

export interface ResourceReferenceMap {
  upstreams: never;
  proxies: OutboundProxyReference;
  credentials: never;
  "request-profiles": never;
  "gateway-keys": never;
  models: never;
  policies: PolicyReferenceView;
}

export type ResourceDetailBodyMap = ConstrainedMap<ResourceCategory, { item: unknown; marks: Marks }, {
  upstreams: UpstreamDetail;
  proxies: OutboundProxyDetail;
  credentials: CredentialDetail;
  "request-profiles": ProfileDetail;
  "gateway-keys": GatewayKeyDetail;
  models: ModelDetail;
  policies: PolicyDetail;
}>;

export interface ResourceCreateBodyMap {
  upstreams: UpstreamConfig;
  proxies: OutboundProxyInput;
  credentials: CredentialInput;
  "request-profiles": ProfileCreateRequest;
  "gateway-keys": GatewayKeyCreateRequest;
  models: NewPublicModel;
  policies: PolicyInput;
}

export type ResourceCreateResultMap = ConstrainedMap<ResourceCategory, MutationResult, {
  upstreams: CreatedIDBody;
  proxies: CreatedIDBody;
  credentials: CreatedIDBody;
  "request-profiles": CreatedIDBody;
  "gateway-keys": GatewayKeyCreatedResult;
  models: CreatedIDBody;
  policies: CreatedIDBody;
}>;

export interface ResourcePatchBodyMap {
  upstreams: UpstreamEdit;
  proxies: OutboundProxyEdit;
  credentials: CredentialEditInput;
  "request-profiles": ProfilePatchRequest;
  "gateway-keys": GatewayKeyPatchRequest;
  models: ModelEdit;
  policies: PolicyEdit;
}

export type ResourcePatchResultMap = ConstrainedMap<ResourceCategory, MutationResult, {
  upstreams: ResultBody;
  proxies: ResultBody;
  credentials: ResultBody;
  "request-profiles": ProfilePatchResult;
  "gateway-keys": ResultBody;
  models: ResultBody;
  policies: ResultBody;
}>;

export function resourceDetailPath(category: ResourceCategory, id: string): string {
  return `/${category}/${encodeURIComponent(id)}`;
}

function listResources<C extends ResourceCategory>(
  category: C,
  signal?: AbortSignal,
): Promise<{ items: ResourceListItemMap[C][] }> {
  switch (category) {
    case "upstreams":
      return requestPath("get", "/upstreams", { signal }) as Promise<{ items: ResourceListItemMap[C][] }>;
    case "proxies":
      return requestPath("get", "/proxies", { signal }) as Promise<{ items: ResourceListItemMap[C][] }>;
    case "credentials":
      return requestPath("get", "/credentials", { signal }) as Promise<{ items: ResourceListItemMap[C][] }>;
    case "request-profiles":
      return requestPath("get", "/request-profiles", { signal }) as Promise<{ items: ResourceListItemMap[C][] }>;
    case "gateway-keys":
      return requestPath("get", "/gateway-keys", { signal }) as Promise<{ items: ResourceListItemMap[C][] }>;
    case "models":
      return requestPath("get", "/models", { signal }) as Promise<{ items: ResourceListItemMap[C][] }>;
    case "policies":
      return requestPath("get", "/policies", { signal }) as Promise<{ items: ResourceListItemMap[C][] }>;
  }
}

function getResourceDetail<C extends ResourceCategory>(
  category: C,
  id: string,
  signal?: AbortSignal,
): Promise<ResourceDetailBodyMap[C]> {
  switch (category) {
    case "upstreams":
      return requestPath("get", "/upstreams/{id}", { params: { id }, signal }) as Promise<ResourceDetailBodyMap[C]>;
    case "proxies":
      return requestPath("get", "/proxies/{id}", { params: { id }, signal }) as Promise<ResourceDetailBodyMap[C]>;
    case "credentials":
      return requestPath("get", "/credentials/{id}", { params: { id }, signal }) as Promise<ResourceDetailBodyMap[C]>;
    case "request-profiles":
      return requestPath("get", "/request-profiles/{id}", { params: { id }, signal }) as Promise<ResourceDetailBodyMap[C]>;
    case "gateway-keys":
      return requestPath("get", "/gateway-keys/{id}", { params: { id }, signal }) as Promise<ResourceDetailBodyMap[C]>;
    case "models":
      return requestPath("get", "/models/{id}", { params: { id }, signal }) as Promise<ResourceDetailBodyMap[C]>;
    case "policies":
      return requestPath("get", "/policies/{id}", { params: { id }, signal }) as Promise<ResourceDetailBodyMap[C]>;
  }
}

export function resourceListQuery<C extends ResourceCategory>(category: C) {
  return queryOptions({
    queryKey: ["resources", `/${category}`] as const,
    queryFn: ({ signal }): Promise<{ items: ResourceListItemMap[C][] }> => listResources(category, signal),
    select: (data) => data.items ?? [],
  });
}

export function resourceDetailQuery<C extends ResourceCategory>(category: C, id: string) {
  return queryOptions({
    queryKey: ["resources", resourceDetailPath(category, id)] as const,
    queryFn: ({ signal }): Promise<ResourceDetailBodyMap[C]> => getResourceDetail(category, id, signal),
  });
}

export function createResource<C extends ResourceCategory>(
  category: C,
  body: ResourceCreateBodyMap[C],
): Promise<ResourceCreateResultMap[C]> {
  switch (category) {
    case "upstreams":
      return requestPath("post", "/upstreams", { body: body as UpstreamConfig }) as Promise<ResourceCreateResultMap[C]>;
    case "proxies":
      return requestPath("post", "/proxies", { body: body as OutboundProxyInput }) as Promise<ResourceCreateResultMap[C]>;
    case "credentials":
      return requestPath("post", "/credentials", { body: body as CredentialInput }) as Promise<ResourceCreateResultMap[C]>;
    case "request-profiles":
      return requestPath("post", "/request-profiles", { body: body as ProfileCreateRequest }) as Promise<ResourceCreateResultMap[C]>;
    case "gateway-keys":
      return requestPath("post", "/gateway-keys", { body: body as GatewayKeyCreateRequest }) as Promise<ResourceCreateResultMap[C]>;
    case "models":
      return requestPath("post", "/models", { body: body as NewPublicModel }) as Promise<ResourceCreateResultMap[C]>;
    case "policies":
      return requestPath("post", "/policies", { body: body as PolicyInput }) as Promise<ResourceCreateResultMap[C]>;
  }
}

export function patchResource<C extends ResourceCategory>(
  category: C,
  id: string,
  body: ResourcePatchBodyMap[C],
): Promise<ResourcePatchResultMap[C]> {
  switch (category) {
    case "upstreams":
      return requestPath("patch", "/upstreams/{id}", { params: { id }, body: body as UpstreamEdit }) as Promise<ResourcePatchResultMap[C]>;
    case "proxies":
      return requestPath("patch", "/proxies/{id}", { params: { id }, body: body as OutboundProxyEdit }) as Promise<ResourcePatchResultMap[C]>;
    case "credentials":
      return requestPath("patch", "/credentials/{id}", { params: { id }, body: body as CredentialEditInput }) as Promise<ResourcePatchResultMap[C]>;
    case "request-profiles":
      return requestPath("patch", "/request-profiles/{id}", { params: { id }, body: body as ProfilePatchRequest }) as Promise<ResourcePatchResultMap[C]>;
    case "gateway-keys":
      return requestPath("patch", "/gateway-keys/{id}", { params: { id }, body: body as GatewayKeyPatchRequest }) as Promise<ResourcePatchResultMap[C]>;
    case "models":
      return requestPath("patch", "/models/{id}", { params: { id }, body: body as ModelEdit }) as Promise<ResourcePatchResultMap[C]>;
    case "policies":
      return requestPath("patch", "/policies/{id}", { params: { id }, body: body as PolicyEdit }) as Promise<ResourcePatchResultMap[C]>;
  }
}

export function deleteResource(category: ResourceCategory, id: string): Promise<ResultBody> {
  switch (category) {
    case "upstreams":
      return requestPath("delete", "/upstreams/{id}", { params: { id } });
    case "proxies":
      return requestPath("delete", "/proxies/{id}", { params: { id } });
    case "credentials":
      return requestPath("delete", "/credentials/{id}", { params: { id } });
    case "request-profiles":
      return requestPath("delete", "/request-profiles/{id}", { params: { id } });
    case "gateway-keys":
      return requestPath("delete", "/gateway-keys/{id}", { params: { id } });
    case "models":
      return requestPath("delete", "/models/{id}", { params: { id } });
    case "policies":
      return requestPath("delete", "/policies/{id}", { params: { id } });
  }
}

export function setResourceState(
  category: RestrictableCategory,
  id: string,
  body: { baseline: string; enabled: boolean; abort?: boolean },
): Promise<RestrictionStateBody> {
  switch (category) {
    case "upstreams":
      return requestPath("post", "/upstreams/{id}/state", { params: { id }, body });
    case "credentials":
      return requestPath("post", "/credentials/{id}/state", { params: { id }, body });
    case "gateway-keys":
      return requestPath("post", "/gateway-keys/{id}/state", { params: { id }, body });
  }
}

export const upstreamsQuery = () => resourceListQuery("upstreams");
export const proxiesQuery = () => resourceListQuery("proxies");
export const credentialsQuery = () => resourceListQuery("credentials");
export const requestProfilesQuery = () => resourceListQuery("request-profiles");
export const gatewayKeysQuery = () => resourceListQuery("gateway-keys");
export const modelsQuery = () => resourceListQuery("models");
export const policiesQuery = () => resourceListQuery("policies");

export const upstreamDetailQuery = (id: string) => resourceDetailQuery("upstreams", id);
export const proxyDetailQuery = (id: string) => resourceDetailQuery("proxies", id);
export const credentialDetailQuery = (id: string) => resourceDetailQuery("credentials", id);
export const requestProfileDetailQuery = (id: string) => resourceDetailQuery("request-profiles", id);
export const gatewayKeyDetailQuery = (id: string) => resourceDetailQuery("gateway-keys", id);
export const modelDetailQuery = (id: string) => resourceDetailQuery("models", id);
export const policyDetailQuery = (id: string) => resourceDetailQuery("policies", id);

export function upstreamCredentialsQuery(upstreamId: string) {
  return queryOptions({
    queryKey: ["resources", `/upstreams/${encodeURIComponent(upstreamId)}/credentials`] as const,
    queryFn: ({ signal }) =>
      requestPath("get", "/upstreams/{id}/credentials", { params: { id: upstreamId }, signal }),
    select: (data) => data.items ?? [],
  });
}

// ---------------------------------------------------------------------------
// 4. Secrets
// ---------------------------------------------------------------------------

export function getCredentialSecret(id: string, signal?: AbortSignal): Promise<SecretMaterial> {
  return requestPath("get", "/credentials/{id}/secret", { params: { id }, signal });
}

export function getGatewayKeySecret(id: string, signal?: AbortSignal): Promise<SecretMaterial> {
  return requestPath("get", "/gateway-keys/{id}/secret", { params: { id }, signal });
}

export function getProxySecret(id: string, signal?: AbortSignal): Promise<SecretPassword> {
  return requestPath("get", "/proxies/{id}/secret", { params: { id }, signal });
}

// ---------------------------------------------------------------------------
// 5. Catalog, Models & Rules
// ---------------------------------------------------------------------------

export interface CatalogQueryParams {
  q?: string;
  limit?: string | number;
  base_id?: string;
}

export function getCatalog(params?: CatalogQueryParams, signal?: AbortSignal): Promise<CatalogBody> {
  const query: { q?: string; limit?: string; base_id?: string } = {};
  if (params?.q !== undefined && params.q !== "") query.q = params.q;
  if (params?.limit !== undefined && params.limit !== "") query.limit = String(params.limit);
  if (params?.base_id !== undefined && params.base_id !== "") query.base_id = params.base_id;
  return requestPath("get", "/catalog", { query, signal });
}

export function catalogStatusQuery() {
  return queryOptions({
    queryKey: ["catalog-status"] as const,
    queryFn: ({ signal }) => getCatalog({ limit: 1 }, signal),
  });
}

export function catalogCandidatesQuery(baseId: string) {
  return queryOptions({
    queryKey: ["catalog-candidates", baseId] as const,
    queryFn: ({ signal }) => getCatalog({ base_id: baseId }, signal),
  });
}

export function refreshCatalog(): Promise<ResultBody> {
  return requestPath("post", "/catalog/refresh");
}

export function previewUpstreamModels(
  body: UpstreamCatalogPreview,
  signal?: AbortSignal,
): Promise<UpstreamModelsPreviewResult> {
  return requestPath("post", "/upstream-models/preview", { body, readOnly: true, signal });
}

export function previewUpstreamFilter(
  body: UpstreamFilterPreviewRequest,
  signal?: AbortSignal,
): Promise<FilterPreview> {
  return requestPath("post", "/upstream-models/filter-preview", { body, readOnly: true, signal });
}

export function getCredentialCatalogModels(
  id: string,
  nativeInterface: Protocol,
  signal?: AbortSignal,
): Promise<CatalogSnapshot> {
  return requestPath("get", "/credentials/{id}/catalog-models", {
    params: { id },
    query: { native_interface: nativeInterface },
    signal,
  });
}

export function credentialCatalogModelsQuery(id: string, nativeInterface: Protocol) {
  return queryOptions({
    queryKey: ["resources", `/credentials/${encodeURIComponent(id)}/catalog-models`, nativeInterface] as const,
    queryFn: ({ signal }) => getCredentialCatalogModels(id, nativeInterface, signal),
  });
}

export function getCredentialCatalogStatus(
  id: string,
  nativeInterface: Protocol,
  signal?: AbortSignal,
): Promise<CatalogRefreshStatus> {
  return requestPath("get", "/credentials/{id}/catalog-status", {
    params: { id },
    query: { native_interface: nativeInterface },
    signal,
  });
}

export function previewCredentialRefreshModels(
  id: string,
  nativeInterface: Protocol,
  signal?: AbortSignal,
): Promise<RefreshCredentialModelsResult> {
  return requestPath("post", "/credentials/{id}/refresh-models", {
    params: { id },
    body: { native_interface: nativeInterface, adopt_catalog: false },
    readOnly: true,
    signal,
  });
}

export function adoptCredentialRefreshModels(
  id: string,
  nativeInterface: Protocol,
): Promise<RefreshCredentialModelsResult> {
  return requestPath("post", "/credentials/{id}/refresh-models", {
    params: { id },
    body: { native_interface: nativeInterface, adopt_catalog: true },
  });
}

export function createModel(body: NewPublicModel): Promise<CreatedIDBody> {
  return requestPath("post", "/models", { body });
}

export function patchModel(id: string, body: ModelEdit): Promise<ResultBody> {
  return requestPath("patch", "/models/{id}", { params: { id }, body });
}

export function createModelRule(modelId: string, body: NewModelRule): Promise<CreatedIDBody> {
  return requestPath("post", "/models/{id}/rules", { params: { id: modelId }, body });
}

export function patchModelRule(
  modelId: string,
  ruleId: string,
  body: ModelRuleEdit,
): Promise<ResultBody> {
  return requestPath("patch", "/models/{id}/rules/{rule_id}", {
    params: { id: modelId, rule_id: ruleId },
    body,
  });
}

export function deleteModelRule(modelId: string, ruleId: string): Promise<ResultBody> {
  return requestPath("delete", "/models/{id}/rules/{rule_id}", {
    params: { id: modelId, rule_id: ruleId },
  });
}

// ---------------------------------------------------------------------------
// 6. Composite Config Operations & Labels
// ---------------------------------------------------------------------------

export function getCredentialQualification(
  id: string,
  signal?: AbortSignal,
): Promise<Qualification> {
  return requestPath("get", "/credentials/{id}/qualification", { params: { id }, signal });
}

export function credentialQualificationQuery(id: string) {
  return queryOptions({
    queryKey: ["resources", `/credentials/${encodeURIComponent(id)}/qualification`] as const,
    queryFn: ({ signal }) => getCredentialQualification(id, signal),
  });
}

export function createUpstreamAccess(body: UpstreamAccessRequest): Promise<UpstreamAccessResult> {
  return requestPath("post", "/upstream-access", { body });
}

export function createMinimalAccess(body: MinimalAccessRequest): Promise<MinimalAccessResult> {
  return requestPath("post", "/minimal-access", { body });
}

export function replaceCredential(
  id: string,
  body: ReplaceCredentialRequest,
): Promise<CreatedIDBody> {
  return requestPath("post", "/credentials/{id}/replace", { params: { id }, body });
}

export function previewLabelRename(
  body: LabelRenameRequest,
  signal?: AbortSignal,
): Promise<LabelRenamePreview> {
  return requestPath("post", "/labels/rename-preview", { body, readOnly: true, signal });
}

export function renameLabels(body: LabelRenameRequest): Promise<ResultBody> {
  return requestPath("post", "/labels/rename", { body });
}

// ---------------------------------------------------------------------------
// 7. Observations, Analytics & Diagnostics
// ---------------------------------------------------------------------------

export interface ObservationsListParams {
  since?: string;
  until?: string;
  caller_id?: string;
  request_profile_id?: string;
  operation?: string;
  model?: string;
  reasoning_effort?: string;
  outcome?: RequestOutcomeFilter | string;
  limit?: string | number;
  cursor?: string;
}

export interface ObservationStatsParams {
  view: "delivery" | "all";
  since?: string;
  until?: string;
  caller_id?: string;
  request_profile_id?: string;
  operation?: string;
  model?: string;
  reasoning_effort?: string;
  outcome?: RequestOutcomeFilter | string;
  limit?: string | number;
}

export interface ObservationAttemptsListParams {
  since?: string;
  until?: string;
  caller_id?: string;
  upstream_id?: string;
  credential_id?: string;
  wire_model?: string;
  reasoning_effort?: string;
  outcome?: AttemptOutcomeFilter | string;
  limit?: string | number;
  cursor?: string;
}

export interface ObservationAttemptStatsParams {
  since?: string;
  until?: string;
  caller_id?: string;
  upstream_id?: string;
  credential_id?: string;
  wire_model?: string;
  reasoning_effort?: string;
  outcome?: AttemptOutcomeFilter | string;
  group_by?: GroupByDimension | string;
}

export interface ObservationAnalyticsParams {
  since?: string;
  until?: string;
  series_step?: AnalyticsSeriesStep;
  tz_offset_min?: number;
  caller_id?: string;
  request_profile_id?: string;
  model?: string;
  operation?: string;
  reasoning_effort?: string;
  upstream_id?: string;
  credential_id?: string;
  wire_model?: string;
  breakdown_by?: AnalyticsBreakdownDimension;
  top_n?: number;
}

export function listObservations(
  params: ObservationsListParams = {},
  signal?: AbortSignal,
): Promise<ObservationsListResponse> {
  const query: NonNullable<paths["/observations"]["get"]["parameters"]["query"]> = {};
  if (params.since) query.since = params.since;
  if (params.until) query.until = params.until;
  if (params.caller_id?.trim()) query.caller_id = params.caller_id.trim();
  if (params.request_profile_id?.trim()) query.request_profile_id = params.request_profile_id.trim();
  if (params.operation?.trim()) query.operation = params.operation.trim();
  if (params.model?.trim()) query.model = params.model.trim();
  if (params.reasoning_effort?.trim()) query.reasoning_effort = params.reasoning_effort.trim();
  if (params.outcome?.trim()) query.outcome = params.outcome.trim();
  if (params.limit !== undefined && params.limit !== "") query.limit = String(params.limit);
  if (params.cursor) query.cursor = params.cursor;
  return requestPath("get", "/observations", { query, signal });
}

export function getObservationStats(
  params: ObservationStatsParams,
  signal?: AbortSignal,
): Promise<ObservationStatsResponse> {
  const query: paths["/observations/stats"]["get"]["parameters"]["query"] = {
    view: params.view,
  };
  if (params.since) query.since = params.since;
  if (params.until) query.until = params.until;
  if (params.caller_id?.trim()) query.caller_id = params.caller_id.trim();
  if (params.request_profile_id?.trim()) query.request_profile_id = params.request_profile_id.trim();
  if (params.operation?.trim()) query.operation = params.operation.trim();
  if (params.model?.trim()) query.model = params.model.trim();
  if (params.reasoning_effort?.trim()) query.reasoning_effort = params.reasoning_effort.trim();
  if (params.outcome?.trim()) query.outcome = params.outcome.trim();
  if (params.limit !== undefined && params.limit !== "") query.limit = String(params.limit);
  return requestPath("get", "/observations/stats", { query, signal });
}

export function listObservationAttempts(
  params: ObservationAttemptsListParams = {},
  signal?: AbortSignal,
): Promise<AttemptsListResponse> {
  const query: NonNullable<paths["/observations/attempts"]["get"]["parameters"]["query"]> = {};
  if (params.since) query.since = params.since;
  if (params.until) query.until = params.until;
  if (params.caller_id?.trim()) query.caller_id = params.caller_id.trim();
  if (params.upstream_id?.trim()) query.upstream_id = params.upstream_id.trim();
  if (params.credential_id?.trim()) query.credential_id = params.credential_id.trim();
  if (params.wire_model?.trim()) query.wire_model = params.wire_model.trim();
  if (params.reasoning_effort?.trim()) query.reasoning_effort = params.reasoning_effort.trim();
  if (params.outcome?.trim()) query.outcome = params.outcome.trim();
  if (params.limit !== undefined && params.limit !== "") query.limit = String(params.limit);
  if (params.cursor) query.cursor = params.cursor;
  return requestPath("get", "/observations/attempts", { query, signal });
}

export function getObservationAttemptStats(
  params: ObservationAttemptStatsParams = {},
  signal?: AbortSignal,
): Promise<AttemptStatsResponse> {
  const query: NonNullable<paths["/observations/attempts/stats"]["get"]["parameters"]["query"]> = {};
  if (params.since) query.since = params.since;
  if (params.until) query.until = params.until;
  if (params.caller_id?.trim()) query.caller_id = params.caller_id.trim();
  if (params.upstream_id?.trim()) query.upstream_id = params.upstream_id.trim();
  if (params.credential_id?.trim()) query.credential_id = params.credential_id.trim();
  if (params.wire_model?.trim()) query.wire_model = params.wire_model.trim();
  if (params.reasoning_effort?.trim()) query.reasoning_effort = params.reasoning_effort.trim();
  if (params.outcome?.trim()) query.outcome = params.outcome.trim();
  if (params.group_by?.trim()) query.group_by = params.group_by.trim();
  return requestPath("get", "/observations/attempts/stats", { query, signal });
}

export function getObservationAnalytics(
  params: ObservationAnalyticsParams,
  signal?: AbortSignal,
): Promise<ObservationAnalyticsResponse> {
  const query: NonNullable<paths["/observations/analytics"]["get"]["parameters"]["query"]> = {};
  if (params.since) query.since = params.since;
  if (params.until) query.until = params.until;
  if (params.series_step) query.series_step = params.series_step;
  if (params.tz_offset_min != null && Number.isFinite(params.tz_offset_min)) {
    query.tz_offset_min = String(Math.trunc(params.tz_offset_min));
  }
  if (params.caller_id?.trim()) query.caller_id = params.caller_id.trim();
  if (params.request_profile_id?.trim()) query.request_profile_id = params.request_profile_id.trim();
  if (params.model?.trim()) query.model = params.model.trim();
  if (params.operation?.trim()) query.operation = params.operation.trim();
  if (params.reasoning_effort?.trim()) query.reasoning_effort = params.reasoning_effort.trim();
  if (params.upstream_id?.trim()) query.upstream_id = params.upstream_id.trim();
  if (params.credential_id?.trim()) query.credential_id = params.credential_id.trim();
  if (params.wire_model?.trim()) query.wire_model = params.wire_model.trim();
  if (params.breakdown_by) query.breakdown_by = params.breakdown_by;
  if (params.top_n != null && Number.isFinite(params.top_n)) {
    query.top_n = String(Math.min(50, Math.max(1, Math.trunc(params.top_n))));
  }
  return requestPath("get", "/observations/analytics", { query, signal });
}

export function observationAnalyticsQuery(params: ObservationAnalyticsParams) {
  return queryOptions({
    queryKey: ["observation-analytics", params] as const,
    queryFn: ({ signal }) => getObservationAnalytics(params, signal),
  });
}

export function getObservationDiagnostics(
  id: string,
  options?: { text?: boolean },
  signal?: AbortSignal,
): Promise<ObservationDiagnosticsResponse> {
  return requestPath("get", "/observations/{id}/diagnostics", {
    params: { id },
    query: options?.text ? { text: "true" } : undefined,
    signal,
  });
}

export function clearObservations(body: ClearObservationsBody): Promise<ClearObservationsResult> {
  const payload: Schema<"ClearObservationsRequestInput"> = {
    scope: body.scope,
    until: body.until,
    ...(body.scope === "main" && body.include_rollups ? { include_rollups: true } : {}),
  };
  return requestPath("post", "/observations/clear", { body: payload });
}

// ---------------------------------------------------------------------------
// 8. Publication, Runtime & System
// ---------------------------------------------------------------------------

export function publicationQuery() {
  return queryOptions({
    queryKey: ["publication"] as const,
    queryFn: ({ signal }) => requestPath("get", "/publication", { signal }),
    select: (data) => data.items ?? [],
  });
}

export interface RuntimeHealthQueryOptions {
  upstreamId?: string;
  credentialId?: string;
  includeBuckets?: boolean;
}

export function runtimeHealthQuery(opts?: string | RuntimeHealthQueryOptions) {
  const options: RuntimeHealthQueryOptions = typeof opts === "string"
    ? { upstreamId: opts }
    : (opts ?? {});
  const upstreamId = options.upstreamId?.trim() || "";
  const credentialId = options.credentialId?.trim() || "";
  const includeBuckets = Boolean(options.includeBuckets);

  const query: NonNullable<paths["/runtime/health"]["get"]["parameters"]["query"]> = {};
  if (upstreamId) query.upstream_id = upstreamId;
  if (credentialId) query.credential_id = credentialId;
  if (includeBuckets) query.include_buckets = "1";

  return queryOptions({
    queryKey: [
      "runtime-health",
      upstreamId || "all",
      credentialId || "all",
      includeBuckets ? "buckets" : "summary",
    ] as const,
    queryFn: ({ signal }) => requestPath("get", "/runtime/health", { query, signal }),
  });
}

export interface InFlightQueryParams {
  caller_id?: string;
  upstream_id?: string;
  credential_id?: string;
  wire_model?: string;
  limit?: number;
}

export function runtimeInFlightQuery(params: InFlightQueryParams = {}) {
  const query: NonNullable<paths["/runtime/in-flight"]["get"]["parameters"]["query"]> = {};
  if (params.caller_id?.trim()) query.caller_id = params.caller_id.trim();
  if (params.upstream_id?.trim()) query.upstream_id = params.upstream_id.trim();
  if (params.credential_id?.trim()) query.credential_id = params.credential_id.trim();
  if (params.wire_model?.trim()) query.wire_model = params.wire_model.trim();
  if (params.limit != null) query.limit = String(params.limit);

  return queryOptions({
    queryKey: [
      "runtime-in-flight",
      params.caller_id?.trim() ?? "",
      params.upstream_id?.trim() ?? "",
      params.credential_id?.trim() ?? "",
      params.wire_model?.trim() ?? "",
      params.limit ?? 200,
    ] as const,
    queryFn: ({ signal }) => requestPath("get", "/runtime/in-flight", { query, signal }),
  });
}

export function fetchRuntimeInFlightDiagnostics(
  id: string,
  options?: boolean | { text?: boolean },
  signal?: AbortSignal,
): Promise<InFlightDiagnosticsResponse> {
  const includeText = typeof options === "boolean" ? options : Boolean(options?.text);
  return requestPath("get", "/runtime/in-flight/{id}/diagnostics", {
    params: { id },
    query: includeText ? { text: "true" } : undefined,
    signal,
  });
}

export function runtimeInFlightDiagnosticsQuery(id: string, includeText = false) {
  return queryOptions({
    queryKey: ["runtime-in-flight-diagnostics", id, includeText] as const,
    queryFn: ({ signal }) => fetchRuntimeInFlightDiagnostics(id, { text: includeText }, signal),
  });
}

function isProtocol(value: string | undefined): value is Protocol {
  return value === "openai" || value === "anthropic" || value === "gemini";
}

export function clearBodyForCooldown(item: ActiveCooldown): ClearCooldownBody {
  const scope = item.scope || "target";
  if (scope === "upstream") {
    return { upstream_id: item.upstream_id };
  }
  if (scope === "credential" && item.credential_id) {
    return { credential_id: item.credential_id };
  }
  if (item.credential_id && isProtocol(item.native_interface) && item.version && item.operation) {
    return {
      credential_id: item.credential_id,
      native_interface: item.native_interface,
      version: item.version,
      operation: item.operation,
      wire_model: item.wire_model ?? "",
    };
  }
  if (item.credential_id) {
    return { credential_id: item.credential_id };
  }
  return { upstream_id: item.upstream_id };
}

export function clearCooldowns(body: ClearCooldownBody): Promise<ClearCooldownsResult> {
  return requestPath("post", "/runtime/cooldowns/clear", { body });
}

export function setRuntimeLogLevel(
  input: SetRuntimeLogLevelInput,
): Promise<SetRuntimeLogLevelResponse> {
  return requestPath("post", "/runtime/log-level", { body: input });
}

export function getSystemSettings(signal?: AbortSignal): Promise<SystemSettingsResponse> {
  return requestPath("get", "/system/settings", { signal });
}

export const systemSettingsQuery = queryOptions({
  queryKey: ["system-settings"] as const,
  queryFn: ({ signal }) => getSystemSettings(signal),
});

export function patchSystemSettings(
  patch: SystemSettingsPatch,
): Promise<SystemSettingsPatchResponse> {
  return requestPath("patch", "/system/settings", { body: patch });
}

export function getSystemOverview(signal?: AbortSignal): Promise<SystemOverview> {
  return requestPath("get", "/system/overview", { signal });
}

export const systemOverviewQuery = queryOptions({
  queryKey: ["system-overview"] as const,
  queryFn: ({ signal }) => getSystemOverview(signal),
});

export function runMaintenanceCleanup(
  action: MaintenanceCleanupAction,
): Promise<MaintenanceCleanupResult> {
  return requestPath("post", "/system/maintenance/cleanup", { body: { action } });
}

// ---------------------------------------------------------------------------
// Formatting Helpers (Non-DTO)
// ---------------------------------------------------------------------------

export function formatSecondsLabel(seconds?: number): string {
  if (seconds == null || !Number.isFinite(seconds) || seconds < 0) return "—";
  const total = Math.round(seconds);
  if (total === 0) return "0 秒";
  const days = Math.floor(total / 86_400);
  const hours = Math.floor((total % 86_400) / 3_600);
  const mins = Math.floor((total % 3_600) / 60);
  const secs = total % 60;
  const parts: string[] = [];
  if (days > 0) parts.push(`${days} 天`);
  if (hours > 0) parts.push(`${hours} 小时`);
  if (mins > 0) parts.push(`${mins} 分钟`);
  if (secs > 0) parts.push(`${secs} 秒`);
  return parts.join(" ");
}

export function formatBytes(bytes?: number): string {
  if (bytes == null || !Number.isFinite(bytes) || bytes < 0) return "—";
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let value = bytes / 1024;
  let unitIdx = 0;
  while (value >= 1024 && unitIdx < units.length - 1) {
    value /= 1024;
    unitIdx++;
  }
  const formatted = value >= 100
    ? Math.round(value).toString()
    : value >= 10
      ? value.toFixed(1).replace(/\.0$/, "")
      : value.toFixed(2).replace(/\.?0+$/, "");
  return `${formatted} ${units[unitIdx]}`;
}

export function formatDurationMs(ms?: number): string {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return "—";
  const roundedMs = Math.round(ms);
  if (roundedMs < 1000) return `${roundedMs}ms`;
  if (ms < 60_000) {
    const decimals = ms < 10_000 ? 2 : 1;
    const factor = decimals === 2 ? 100 : 10;
    const roundedSec = Math.round((ms / 1000) * factor) / factor;
    if (roundedSec < 60) {
      return `${roundedSec.toFixed(decimals).replace(/\.?0+$/, "")}s`;
    }
  }
  const totalSecs = Math.round(ms / 1000);
  if (totalSecs < 3600) {
    const mins = Math.floor(totalSecs / 60);
    const secs = totalSecs % 60;
    return secs > 0 ? `${mins}m${secs}s` : `${mins}m`;
  }
  const totalMins = Math.round(ms / 60_000);
  const hours = Math.floor(totalMins / 60);
  const mins = totalMins % 60;
  return mins > 0 ? `${hours}h${mins}m` : `${hours}h`;
}

export function formatTokensPerSec(tps?: number): string | null {
  if (tps == null || !Number.isFinite(tps) || tps <= 0) return null;
  return `${tps >= 100 ? Math.round(tps) : tps.toFixed(1)} tok/s`;
}

export function formatSuccessRate(w?: OutcomeCounts): string | null {
  if (!w) return null;
  const denom = w.total - w.canceled;
  if (denom <= 0) return null;
  const pct = (w.success_2xx / denom) * 100;
  return `${pct >= 99.95 ? "100" : pct.toFixed(1).replace(/\.0$/, "")}%`;
}

export function healthTierLabel(tier?: HealthTier | string): string {
  switch (tier) {
    case "degraded":
      return "降级";
    case "suspended":
      return "已隔离";
    case "normal":
    default:
      return "正常";
  }
}

export function blockScopeLabel(scope?: CooldownScope | string): string {
  switch (scope) {
    case "upstream":
      return "上游";
    case "credential":
      return "凭据";
    case "target":
    default:
      return "目标";
  }
}

export function cooldownTriggerLabel(trigger: CooldownTrigger | string, status?: number): string {
  switch (trigger) {
    case "status_429":
      return "429 限流";
    case "status_5xx":
      return status ? `5xx 错误（HTTP ${status}）` : "5xx 错误";
    case "status_4xx":
      return status ? `4xx 错误（HTTP ${status}）` : "4xx 错误";
    case "transport_failure":
      return "传输失败";
    case "auth_failure":
      return status ? `认证失效（HTTP ${status}）` : "认证失效";
    case "insufficient_balance":
      return status ? `余额不足（HTTP ${status}）` : "余额不足";
    case "model_not_found":
      return status ? `模型不存在（HTTP ${status}）` : "模型不存在";
    case "policy_isolate":
      return "策略隔离";
    default:
      return "运行态触发";
  }
}
