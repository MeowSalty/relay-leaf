import { queryOptions, type QueryClient } from "@tanstack/react-query";

const prefix = "/api/admin/v1";

export interface Problem {
  code: string;
  message: string;
  field?: string;
  line?: number;
  column?: number;
  details?: unknown;
}

export class APIError extends Error {
  constructor(readonly status: number, readonly problem: Problem) {
    super(problem.message);
  }
}

export type Application = "applied" | "pending" | "failed" | "not_applicable";
export interface Outcome {
  persistence: "saved";
  application: Application;
}
export interface MutationResult {
  result?: Outcome;
  id?: string;
  material?: string;
  restriction?: {
    enabled: boolean;
    installed: boolean;
    abort_issued?: boolean;
    local_stop_confirmed?: boolean;
  };
  gateway_key_id?: string;
  upstream_id?: string;
  credential_id?: string;
  credential_ids?: string[];
  request_profile_id?: string;
}

export interface Account {
  id: string;
  username: string;
  enabled: boolean;
}
export type AdminTokenScope = "read" | "config:write";
export interface AdminToken {
  id: string;
  account_id: string;
  account_username: string;
  display_name: string;
  token_prefix: string;
  scopes: AdminTokenScope[];
  created_at: string;
  expires_at?: string | null;
  last_used_at?: string | null;
  revoked_at?: string | null;
}
export interface AdminTokenCreateResult extends MutationResult {
  id: string;
  item: AdminToken;
  token: string;
}
export interface AdminTokenRevokeResult extends MutationResult {
  item: AdminToken;
}
export interface Session {
  account: Account;
  expires_at: string;
}
export interface Status {
  initialization: "initialized" | "uninitialized";
  publication?: "ready" | "pending" | "unavailable" | "not_configured";
}
export type Protocol = "openai" | "anthropic" | "gemini";
export type PolicyOwnerKind = "request_profile" | "upstream" | "credential";
export type Marks = { [key: string]: string | Marks };
export interface PolicyReference {
  owner_kind: PolicyOwnerKind;
  owner_id: string;
  display_name?: string;
  position: number;
  enabled: boolean;
  recovery_memory: boolean;
  runtime_active: boolean;
}
export interface OutboundProxy {
  id: string;
  display_name: string | null;
  url: string;
  username: string | null;
  password_set: boolean;
}
export interface OutboundProxySummary extends OutboundProxy {
  upstream_count: number;
}
export interface OutboundProxyReference {
  upstream_id: string;
  display_name?: string | null;
  enabled: boolean;
}
export interface Detail<T, R = PolicyReference> {
  item: T;
  marks: Marks;
  references?: R[];
}

export async function api<T>(path: string, init: {
  method?: "POST" | "PATCH" | "DELETE";
  body?: unknown;
  signal?: AbortSignal;
  readOnly?: boolean;
} = {}): Promise<T> {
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
    throw new APIError(response.status, data?.error ?? (response.status === 401
      ? { code: "authentication_required", message: "登录状态已过期，请重新登录。" }
      : noResponse));
  }
  return data;
}

export const sessionQuery = queryOptions({
  queryKey: ["session"],
  queryFn: async ({ signal }) => {
    try {
      return await api<Session>("/session", { signal });
    } catch (error) {
      if (error instanceof APIError && error.status === 401) return null;
      throw error;
    }
  },
});

export const statusQuery = queryOptions({
  queryKey: ["status"],
  queryFn: ({ signal }) => api<Status>("/status", { signal }),
});

export async function clearSession(client: QueryClient) {
  await client.cancelQueries();
  client.setQueryData(["session"], null);
  clearPrivateQueries(client);
}

export function clearPrivateQueries(client: QueryClient) {
  client.removeQueries({ predicate: (query) => query.queryKey[0] !== "session" });
}

export function listQuery<T>(path: string) {
  return queryOptions({
    queryKey: ["resources", path],
    queryFn: ({ signal }) => api<{ items: T[] }>(path, { signal }),
    select: (data) => data.items ?? [],
  });
}

export function detailQuery<T, R = PolicyReference>(path: string) {
  return queryOptions({
    queryKey: ["resources", path],
    queryFn: ({ signal }) => api<Detail<T, R>>(path, { signal }),
  });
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

export interface OutcomeCounts {
  total: number;
  success_2xx: number;
  rate_limited_429: number;
  client_4xx: number;
  server_or_transport: number;
  canceled: number;
}

export interface LatencySummary {
  ttfb_p50_ms?: number;
  ttfb_p95_ms?: number;
  ttfb_samples?: number;
  ttft_p50_ms?: number;
  ttft_p95_ms?: number;
  ttft_samples?: number;
  duration_p50_ms?: number;
  duration_p95_ms?: number;
  duration_samples?: number;
}

export interface RuntimeWindow extends OutcomeCounts {
  ttfb_p50_ms?: number;
  ttfb_p95_ms?: number;
  ttft_p50_ms?: number;
  ttft_p95_ms?: number;
  duration_p50_ms?: number;
  duration_p95_ms?: number;
}

export interface RuntimeBucket extends OutcomeCounts {
  start: string;
  end: string;
  ttfb_min_ms?: number;
  ttfb_p50_ms?: number;
  ttfb_p95_ms?: number;
  ttfb_max_ms?: number;
  ttfb_samples?: number;
  ttft_min_ms?: number;
  ttft_p50_ms?: number;
  ttft_p95_ms?: number;
  ttft_max_ms?: number;
  ttft_samples?: number;
  duration_min_ms?: number;
  duration_p50_ms?: number;
  duration_p95_ms?: number;
  duration_max_ms?: number;
  duration_samples?: number;
}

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

export interface ShortWindowSummary {
  sample_count: number;
  error_rate: number;
  smoothed_ttfb_ms?: number;
  tokens_per_sec?: number;
}

export interface RuntimeFailureSummary {
  at: string;
  outcome: string;
  status?: number;
  transport_error?: string;
  transport_error_detail?: string;
  upstream_error_code?: string;
  native_interface?: string;
  wire_model?: string;
  credential_id?: string;
}

export interface ShortWindowTarget {
  credential_id: string;
  native_interface: string;
  wire_model: string;
  degraded: boolean;
  sample_count: number;
  error_rate: number;
  smoothed_ttfb_ms?: number;
  tokens_per_sec?: number;
  last_updated_at?: string;
}

export interface RuntimeUpstream {
  upstream_id: string;
  in_flight: number;
  concurrency_limit: number;
  waiting_capacity?: number;
  active_cooldowns: number;
  active_suspensions?: number;
  health_tier?: HealthTier;
  short_window?: ShortWindowSummary;
  short_window_targets?: ShortWindowTarget[];
  last_call_at?: string;
  last_success_at?: string;
  last_failure?: RuntimeFailureSummary;
  window: RuntimeWindow;
  buckets?: RuntimeBucket[];
}

export interface RuntimeCredential {
  credential_id: string;
  upstream_id: string;
  in_flight: number;
  concurrency_limit: number;
  waiting_capacity?: number;
  active_cooldowns: number;
  active_suspensions?: number;
  health_tier?: HealthTier;
  short_window?: ShortWindowSummary;
  short_window_targets?: ShortWindowTarget[];
  last_call_at?: string;
  last_success_at?: string;
  last_failure?: RuntimeFailureSummary;
  window: RuntimeWindow;
  buckets?: RuntimeBucket[];
}

export interface ActiveCooldown {
  kind?: CooldownKind;
  scope?: CooldownScope;
  upstream_id: string;
  credential_id?: string;
  native_interface?: Protocol;
  version?: string;
  operation?: string;
  wire_model?: string;
  trigger: CooldownTrigger;
  reason?: string;
  trigger_status?: number;
  level?: number;
  until?: string;
  remaining_ms: number;
}

export interface RuntimeHealth {
  scope: RuntimeScope;
  started_at: string;
  window_seconds: number;
  bucket_seconds: number;
  in_flight_total: number;
  waiting_capacity_total?: number;
  upstreams: RuntimeUpstream[];
  credentials: RuntimeCredential[];
  cooldowns: ActiveCooldown[];
}

export interface InFlightAttempt {
  ordinal: number;
  started_at: string;
  elapsed_ms: number;
  upstream_id: string;
  credential_id: string;
  native: Protocol;
  version: string;
  operation: string;
  wire_model?: string;
  reasoning_effort?: string;
  phase: InFlightPhase;
  status?: number;
  response_mode?: ResponseMode;
  ttfb_ms?: number;
  ttft_ms?: number;
}

export type InFlightCompletedAttempt = {
  ordinal: number;
  started_at: string;
  finished_at: string;
  elapsed_ms: number;
  upstream_id: string;
  credential_id: string;
  native: Protocol;
  version: string;
  operation: string;
  wire_model?: string;
  reasoning_effort?: string;
  status?: number;
  state: AttemptState;
  transport_error?: TransportError;
  transport_error_detail?: TransportErrorDetail;
  upstream_error_code?: string;
  response_mode?: ResponseMode;
  ttfb_ms?: number;
  ttft_ms?: number;
  has_diagnostic_text?: boolean;
};

export interface InFlightRequest {
  id: string;
  started_at: string;
  elapsed_ms: number;
  caller_id?: string;
  request_profile_id?: string;
  operation?: string;
  model?: string;
  reasoning_effort?: string;
  stage: InFlightStage;
  attempts_completed: number;
  current_attempt?: InFlightAttempt;
  completed_attempts?: InFlightCompletedAttempt[];
  diagnostic_count?: number;
  has_diagnostic_text?: boolean;
}

export interface DiagnosticItem {
  source?: DiagnosticSource;
  attempt?: number;
  policy_id?: string;
  revision?: string;
  window?: DiagnosticWindow;
  category: DiagnosticCategory;
  owner_kind?: PolicyOwnerKind;
  owner_id?: string;
  position?: number;
  scope?: DiagnosticScope;
  status?: number;
  error_code?: string;
  at?: string;
  text?: string;
  text_state?: DiagnosticTextState;
  truncated?: boolean;
}

export interface InFlightSnapshot {
  scope: RuntimeScope;
  captured_at: string;
  total: number;
  truncated: boolean;
  items: InFlightRequest[];
}

export interface InFlightQueryParams {
  caller_id?: string;
  upstream_id?: string;
  credential_id?: string;
  wire_model?: string;
  limit?: number;
}

export interface UsageCounter {
  value?: string;
  completeness?: UsageCompleteness;
  source?: string;
  event?: number;
  incomplete?: boolean;
}

export interface UsageGroup {
  semantics: UsageSemantics;
  counters?: Record<string, UsageCounter>;
}

export interface UsageViews {
  delivery_state: DeliveryState;
  delivery?: { counters?: Record<string, UsageCounter>; completeness: UsageCompleteness };
  groups?: UsageGroup[];
  unclassified?: number;
  competing?: boolean;
}

export interface DeliveryFact {
  attempt?: number;
  state: DeliveryState;
}

export interface AttemptReport {
  native?: Protocol;
  operation?: string;
  model?: string;
  model_source?: string;
  model_event?: number;
  usage?: unknown;
  terminal?: AttemptTerminal;
  observation?: ObservationState;
  issue?: string;
}

export interface Attempt {
  request_id?: string;
  ordinal?: number;
  started_at?: string;
  finished_at?: string;
  sending?: AttemptSendingState;
  transport_error?: TransportError;
  transport_error_detail?: TransportErrorDetail;
  upstream_error_code?: string;
  upstream_id?: string;
  credential_id?: string;
  native?: Protocol;
  version?: string;
  operation?: string;
  wire_model?: string;
  reported_model?: string;
  reasoning_effort?: string;
  status?: number;
  state?: AttemptState;
  response_mode?: ResponseMode;
  ttfb_ms?: number;
  ttft_ms?: number;
  canceled?: boolean;
  usage?: unknown;
  report?: AttemptReport;
}

export interface Observation {
  id: string;
  started_at: string;
  finished_at?: string;
  caller_id?: string;
  request_profile_id?: string;
  profile_revision?: string;
  operation?: string;
  model?: string;
  model_state?: RequestModelState;
  reasoning_effort?: string;
  authentication?: RequestAuthState;
  stage: RequestStage;
  error_code?: GatewayErrorCode;
  error_status?: number;
  delivery?: DeliveryFact;
  attempts?: Attempt[];
  diagnostics?: DiagnosticItem[];
  usage_views?: UsageViews;
}

export interface CoverageGap {
  since: string;
  until: string;
  reason: CoverageGapReason;
}

export interface AttemptBreakdownItem {
  key: string;
  count: number;
  outcomes: OutcomeCounts;
  latency: LatencySummary;
  groups: UsageGroup[];
  unclassified: number;
}

export interface AttemptBreakdown {
  group_by: GroupByDimension;
  items: AttemptBreakdownItem[];
}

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

export interface AnalyticsDurationSummary {
  p50_ms?: number;
  p95_ms?: number;
  avg_ms?: number;
  samples: number;
}

export interface AnalyticsLatencySummary {
  ttfb_p50_ms?: number;
  ttfb_p95_ms?: number;
  ttfb_avg_ms?: number;
  ttfb_samples: number;
  ttft_p50_ms?: number;
  ttft_p95_ms?: number;
  ttft_avg_ms?: number;
  ttft_samples: number;
  duration_p50_ms?: number;
  duration_p95_ms?: number;
  duration_avg_ms?: number;
  duration_samples: number;
}

export interface AnalyticsRequestStats {
  total: number;
  ok: number;
  failed: number;
  canceled: number;
  first_try_ok: number;
  retried_requests: number;
  retry_recovered: number;
  total_attempts: number;
  unclassified: number;
  groups: UsageGroup[];
  duration: AnalyticsDurationSummary;
}

export interface AnalyticsAttemptStats {
  total: number;
  outcomes: OutcomeCounts;
  unclassified: number;
  groups: UsageGroup[];
  latency: AnalyticsLatencySummary;
  tokens_per_sec?: number;
  stream_output_tokens: number;
  stream_gen_ms: number;
}

export interface AnalyticsSeriesPoint {
  start: string;
  end: string;
  requests: AnalyticsRequestStats;
  attempts: AnalyticsAttemptStats;
}

export interface AnalyticsBreakdownSeriesBucket {
  key: string;
  count: number;
  groups?: UsageGroup[];
}

export interface AnalyticsBreakdownSeriesPoint {
  start: string;
  end: string;
  items: AnalyticsBreakdownSeriesBucket[];
  other?: AnalyticsBreakdownSeriesBucket;
}

export interface AnalyticsBreakdownSeries {
  dimension: AnalyticsBreakdownDimension | string;
  scope: "request" | "attempt";
  top_keys: string[];
  has_other: boolean;
  points: AnalyticsBreakdownSeriesPoint[];
}

export interface AnalyticsBreakdownItem {
  key: string;
  count: number;
  ok?: number;
  failed?: number;
  canceled?: number;
  first_try_ok?: number;
  retried_requests?: number;
  retry_recovered?: number;
  total_attempts?: number;
  duration?: AnalyticsDurationSummary;
  attempt_count?: number;
  outcomes?: OutcomeCounts;
  latency?: AnalyticsLatencySummary;
  tokens_per_sec?: number;
  stream_output_tokens?: number;
  stream_gen_ms?: number;
  groups: UsageGroup[];
  unclassified: number;
}

export interface AnalyticsErrorItem {
  kind: AnalyticsErrorKind;
  code: string;
  upstream_id?: string;
  model?: string;
  count: number;
}

export interface AnalyticsRetentionInfo {
  detail_retained_after: string;
  rollup_5m_retained_after: string;
  rollup_1h_retained_after: string;
}

export type ObservationCoverage =
  | "unverified"
  | {
      state: string;
      known_gaps?: CoverageGap[];
      scope?: string;
    };

export interface ObservationAnalyticsResponse {
  resolution: AnalyticsResolution;
  series_step: "5m" | "1h" | "day";
  tz_offset_min: number;
  latency_mode: "histogram_estimated";
  latency_cap_ms?: number;
  retention: AnalyticsRetentionInfo;
  summary: {
    requests: AnalyticsRequestStats;
    attempts: AnalyticsAttemptStats;
  };
  series: AnalyticsSeriesPoint[];
  breakdown_series?: AnalyticsBreakdownSeries;
  breakdown: {
    dimension: AnalyticsBreakdownDimension | string;
    scope: "request" | "attempt";
    items: AnalyticsBreakdownItem[];
  };
  errors: {
    total: number;
    by_kind: Record<AnalyticsErrorKind, number>;
    items: AnalyticsErrorItem[];
  };
  coverage: ObservationCoverage;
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

export function getObservationAnalytics(
  params: ObservationAnalyticsParams,
  signal?: AbortSignal,
): Promise<ObservationAnalyticsResponse> {
  const query = new URLSearchParams();
  if (params.since) query.set("since", params.since);
  if (params.until) query.set("until", params.until);
  if (params.series_step) query.set("series_step", params.series_step);
  if (params.tz_offset_min != null && Number.isFinite(params.tz_offset_min)) {
    query.set("tz_offset_min", String(Math.trunc(params.tz_offset_min)));
  }
  if (params.caller_id?.trim()) query.set("caller_id", params.caller_id.trim());
  if (params.request_profile_id?.trim()) query.set("request_profile_id", params.request_profile_id.trim());
  if (params.model?.trim()) query.set("model", params.model.trim());
  if (params.operation?.trim()) query.set("operation", params.operation.trim());
  if (params.reasoning_effort?.trim()) query.set("reasoning_effort", params.reasoning_effort.trim());
  if (params.upstream_id?.trim()) query.set("upstream_id", params.upstream_id.trim());
  if (params.credential_id?.trim()) query.set("credential_id", params.credential_id.trim());
  if (params.wire_model?.trim()) query.set("wire_model", params.wire_model.trim());
  if (params.breakdown_by) query.set("breakdown_by", params.breakdown_by);
  if (params.top_n != null && Number.isFinite(params.top_n)) {
    query.set("top_n", String(Math.min(50, Math.max(1, Math.trunc(params.top_n)))));
  }
  const suffix = query.toString();
  return api<ObservationAnalyticsResponse>(suffix ? `/observations/analytics?${suffix}` : "/observations/analytics", { signal });
}

export function observationAnalyticsQuery(params: ObservationAnalyticsParams) {
  return queryOptions({
    queryKey: ["observation-analytics", params] as const,
    queryFn: ({ signal }) => getObservationAnalytics(params, signal),
  });
}

export type ClearObservationsScope = "text" | "main" | "rollup";

export interface ClearObservationsBody {
  scope: ClearObservationsScope;
  until: string;
  include_rollups?: boolean;
}

export interface ClearObservationsResult extends MutationResult {
  logical_complete: boolean;
  physical_complete: boolean;
}

export function clearObservations(body: ClearObservationsBody): Promise<ClearObservationsResult> {
  const payload: ClearObservationsBody = {
    scope: body.scope,
    until: body.until,
    ...(body.scope === "main" && body.include_rollups ? { include_rollups: true } : {}),
  };
  return api<ClearObservationsResult>("/observations/clear", {
    method: "POST",
    body: payload,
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

  const query = new URLSearchParams();
  if (upstreamId) query.set("upstream_id", upstreamId);
  if (credentialId) query.set("credential_id", credentialId);
  if (includeBuckets) query.set("include_buckets", "1");
  const suffix = query.toString();
  const path = suffix ? "/runtime/health?" + suffix : "/runtime/health";

  return queryOptions({
    queryKey: [
      "runtime-health",
      upstreamId || "all",
      credentialId || "all",
      includeBuckets ? "buckets" : "summary",
    ] as const,
    queryFn: ({ signal }) => api<RuntimeHealth>(path, { signal }),
  });
}

export function runtimeInFlightQuery(params: InFlightQueryParams = {}) {
  const query = new URLSearchParams();
  if (params.caller_id?.trim()) query.set("caller_id", params.caller_id.trim());
  if (params.upstream_id?.trim()) query.set("upstream_id", params.upstream_id.trim());
  if (params.credential_id?.trim()) query.set("credential_id", params.credential_id.trim());
  if (params.wire_model?.trim()) query.set("wire_model", params.wire_model.trim());
  if (params.limit != null) query.set("limit", String(params.limit));
  const suffix = query.toString();
  const path = suffix ? "/runtime/in-flight?" + suffix : "/runtime/in-flight";
  return queryOptions({
    queryKey: [
      "runtime-in-flight",
      params.caller_id?.trim() ?? "",
      params.upstream_id?.trim() ?? "",
      params.credential_id?.trim() ?? "",
      params.wire_model?.trim() ?? "",
      params.limit ?? 200,
    ] as const,
    queryFn: ({ signal }) => api<InFlightSnapshot>(path, { signal }),
  });
}

export function fetchRuntimeInFlightDiagnostics(
  id: string,
  includeText: boolean,
  signal?: AbortSignal,
): Promise<{ items: DiagnosticItem[] }> {
  const path = `/runtime/in-flight/${encodeURIComponent(id)}/diagnostics${includeText ? "?text=true" : ""}`;
  return api<{ items: DiagnosticItem[] }>(path, { signal });
}

export function runtimeInFlightDiagnosticsQuery(id: string, includeText: boolean) {
  return queryOptions({
    queryKey: ["runtime-in-flight-diagnostics", id, includeText] as const,
    queryFn: ({ signal }) => fetchRuntimeInFlightDiagnostics(id, includeText, signal),
  });
}

export type ClearCooldownBody =
  | { scope: "all" }
  | { scope?: "upstream"; upstream_id: string }
  | { scope?: "credential"; credential_id: string }
  | {
      scope?: "target";
      credential_id: string;
      native_interface: Protocol;
      version: string;
      operation: string;
      wire_model: string;
    };

export function clearBodyForCooldown(item: ActiveCooldown): ClearCooldownBody {
  const scope = item.scope ?? "target";
  if (scope === "upstream") {
    return { upstream_id: item.upstream_id };
  }
  if (scope === "credential" && item.credential_id) {
    return { credential_id: item.credential_id };
  }
  if (item.credential_id && item.native_interface && item.version && item.operation) {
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

export function clearCooldowns(body: ClearCooldownBody): Promise<{ cleared: number }> {
  return api<{ cleared: number }>("/runtime/cooldowns/clear", { method: "POST", body });
}

export type LogLevel = "debug" | "info" | "warn" | "error";

export interface RuntimeLogging {
  current_level: LogLevel;
  startup_level: LogLevel;
  format: string;
  add_source: boolean;
  revert_at?: string;
}

export interface SetRuntimeLogLevelInput {
  level: LogLevel;
  duration_sec?: number;
}

export interface SetRuntimeLogLevelResponse {
  logging: RuntimeLogging;
}

export function setRuntimeLogLevel(input: SetRuntimeLogLevelInput): Promise<SetRuntimeLogLevelResponse> {
  return api<SetRuntimeLogLevelResponse>("/runtime/log-level", { method: "POST", body: input });
}

export interface ObservationSettings {
  main_ttl_sec: number;
  diagnostic_ttl_sec: number;
  max_groups: number;
  rollup_5m_ttl_sec: number;
  rollup_1h_ttl_sec: number;
}

export interface CleanupSettings {
  observation_reclaim_interval_sec: number;
  responses_auto_cleanup: boolean;
  responses_cleanup_interval_sec: number;
  expired_admin_token_retention_days: number;
  catalog_orphan_cleanup: boolean;
}

export interface CatalogSettings {
  models_dev_auto_update: boolean;
  models_dev_refresh_interval_sec: number;
  upstream_refresh_interval_sec: number;
}

export interface HealthSettings {
  short_window_sec: number;
  degraded_min_samples: number;
  degraded_error_rate: number;
  degraded_ttfb_ms: number;
  auto_suspend_auth_failure: boolean;
  auto_suspend_insufficient_balance: boolean;
  auto_suspend_model_not_found: boolean;
  cooldown_max_escalation_sec: number;
}

export interface LifetimesSettings {
  admin_session_ttl_sec: number;
  soft_affinity_ttl_sec: number;
  response_binding_ttl_sec: number;
  response_binding_max_entries: number;
  recovery_memory_ttl_sec: number;
}

export interface SystemSettings {
  observation: ObservationSettings;
  cleanup: CleanupSettings;
  catalog: CatalogSettings;
  health: HealthSettings;
  lifetimes: LifetimesSettings;
}

export type SystemSettingsGroupKey = keyof SystemSettings;

export interface SystemSettingsMarks {
  observation: string;
  cleanup: string;
  catalog: string;
  health: string;
  lifetimes: string;
}

export interface RetentionState {
  main_until?: string;
  text_until?: string;
  text_formed_until?: string;
  rollup_5m_until?: string;
  rollup_1h_until?: string;
}

export type ObservationRetentionState = RetentionState;

export interface SystemSettingsResponse {
  item: SystemSettings;
  defaults: SystemSettings;
  marks: SystemSettingsMarks;
  env_locks?: Record<string, string>;
  retention_state?: RetentionState;
}

export interface SystemSettingsPatch {
  observation?: Change<ObservationSettings>;
  cleanup?: Change<CleanupSettings>;
  catalog?: Change<CatalogSettings>;
  health?: Change<HealthSettings>;
  lifetimes?: Change<LifetimesSettings>;
}

export interface SystemSettingsPatchResponse extends SystemSettingsResponse {
  result: Outcome;
}

export function getSystemSettings(signal?: AbortSignal): Promise<SystemSettingsResponse> {
  return api<SystemSettingsResponse>("/system/settings", { signal });
}

export const systemSettingsQuery = queryOptions({
  queryKey: ["system-settings"] as const,
  queryFn: ({ signal }) => getSystemSettings(signal),
});

export function patchSystemSettings(patch: SystemSettingsPatch): Promise<SystemSettingsPatchResponse> {
  return api<SystemSettingsPatchResponse>("/system/settings", { method: "PATCH", body: patch });
}

export interface SystemRuntimeOverview {
  version: string;
  commit: string;
  build_date: string;
  started_at: string;
  uptime_sec: number;
  go_version: string;
  db_engine: string;
  logging: RuntimeLogging;
  observation_queue: {
    queued: number;
    capacity: number;
    recent_gap_count: number;
  };
  memory: {
    active_sessions: number;
    max_sessions: number;
    soft_affinity_entries: number;
    soft_affinity_capacity: number;
    recovery_memory_entries: number;
    recovery_memory_bytes: number;
    recovery_memory_max_entries: number;
    recovery_memory_max_bytes: number;
    active_cooldowns: number;
    active_suspensions: number;
    response_cache_entries: number;
    in_flight_requests: number;
  };
}

export interface TableStorageStats {
  observations_total: number;
  observations_with_text: number;
  observations_oldest_at?: string;
  attempt_observations_total?: number;
  rollup_request_rows?: number;
  rollup_attempt_rows?: number;
  rollup_error_rows?: number;
  response_bindings_total: number;
  response_bindings_expired: number;
  admin_tokens_total: number;
  admin_tokens_inactive: number;
}

export interface SystemStorageOverview {
  db_engine: string;
  sqlite?: {
    file_bytes: number;
    page_size: number;
    page_count: number;
    freelist_pages: number;
    reclaimable_bytes: number;
    journal_mode: string;
    auto_vacuum: string;
  };
  postgres?: {
    database_bytes: number;
  };
  tables: TableStorageStats;
  catalog_cache: {
    file_count: number;
    total_bytes: number;
    orphan_file_count: number;
    orphan_bytes: number;
    models_dev_fetched_at?: string;
  };
}

export interface SystemMaintenanceOverview {
  last_observation_trim_at?: string;
  last_observation_trim_error?: string;
  last_responses_cleanup_at?: string;
  last_responses_cleanup_deleted: number;
  last_admin_token_cleanup_at?: string;
  last_admin_token_cleanup_deleted: number;
  last_catalog_orphan_cleanup_at?: string;
  last_catalog_orphan_cleanup_deleted: number;
  last_vacuum_at?: string;
}

export interface SystemOverview {
  runtime: SystemRuntimeOverview;
  storage: SystemStorageOverview;
  maintenance: SystemMaintenanceOverview;
}

export function getSystemOverview(signal?: AbortSignal): Promise<SystemOverview> {
  return api<SystemOverview>("/system/overview", { signal });
}

export const systemOverviewQuery = queryOptions({
  queryKey: ["system-overview"] as const,
  queryFn: ({ signal }) => getSystemOverview(signal),
});

export type MaintenanceCleanupAction =
  | "observations_trim"
  | "response_bindings"
  | "admin_tokens"
  | "catalog_orphans"
  | "sqlite_compact";

export type MaintenanceCleanupResult =
  | { action: "observations_trim"; completed: boolean }
  | { action: "response_bindings"; deleted: number }
  | { action: "admin_tokens"; deleted: number }
  | { action: "catalog_orphans"; deleted_files: number; freed_bytes: number }
  | { action: "sqlite_compact"; before_bytes: number; after_bytes: number; freed_bytes: number };

export function runMaintenanceCleanup(action: MaintenanceCleanupAction): Promise<MaintenanceCleanupResult> {
  return api<MaintenanceCleanupResult>("/system/maintenance/cleanup", {
    method: "POST",
    body: { action },
  });
}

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
  const formatted = value >= 100 ? Math.round(value).toString()
    : value >= 10 ? value.toFixed(1).replace(/\.0$/, "")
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

export function healthTierLabel(tier?: HealthTier): string {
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

export function blockScopeLabel(scope?: CooldownScope): string {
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

export function cooldownTriggerLabel(trigger: CooldownTrigger, status?: number): string {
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
