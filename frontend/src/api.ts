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
export interface Session {
  account: Account;
  expires_at: string;
}
export interface Status {
  initialization: "initialized" | "uninitialized";
  publication?: "ready" | "pending" | "unavailable" | "not_configured";
}
export type Marks = { [key: string]: string | Marks };
export interface PolicyReference {
  owner_kind: "request_profile" | "upstream" | "credential";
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
      ? { code: "authentication_required", message: "请登录管理账号。" }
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
  ttfb_p50_ms?: number;
  ttft_p50_ms?: number;
  duration_p50_ms?: number;
}

export type HealthTier = "normal" | "degraded" | "suspended";

export interface ShortWindowSummary {
  sample_count: number;
  error_rate: number;
  smoothed_ttfb_ms?: number;
  tokens_per_sec?: number;
}

export interface RuntimeUpstream {
  upstream_id: string;
  in_flight: number;
  concurrency_limit: number;
  active_cooldowns: number;
  active_suspensions?: number;
  health_tier?: HealthTier;
  short_window?: ShortWindowSummary;
  window: RuntimeWindow;
  buckets?: RuntimeBucket[];
}

export interface RuntimeCredential {
  credential_id: string;
  upstream_id: string;
  in_flight: number;
  concurrency_limit: number;
  active_cooldowns: number;
  active_suspensions?: number;
  health_tier?: HealthTier;
  short_window?: ShortWindowSummary;
  window: RuntimeWindow;
}

export interface ActiveCooldown {
  kind?: "cooldown" | "suspend";
  scope?: "target" | "credential" | "upstream";
  upstream_id: string;
  credential_id?: string;
  native_interface?: string;
  version?: string;
  operation?: string;
  wire_model?: string;
  trigger:
    | "status_429"
    | "status_5xx"
    | "status_4xx"
    | "transport_failure"
    | "auth_failure"
    | "insufficient_balance"
    | "model_not_found"
    | "policy_isolate"
    | string;
  reason?: string;
  trigger_status?: number;
  level?: number;
  until?: string;
  remaining_ms: number;
}

export interface RuntimeHealth {
  scope: "current_process" | string;
  started_at: string;
  window_seconds: number;
  bucket_seconds: number;
  in_flight_total: number;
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
  native: string;
  version: string;
  operation: string;
  wire_model?: string;
  reasoning_effort?: string;
  phase: "waiting_response" | "response_headers" | "streaming" | "delivering" | string;
  status?: number;
  response_mode?: "sse" | "non_stream" | "none" | string;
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
  native: string;
  version: string;
  operation: string;
  wire_model?: string;
  reasoning_effort?: string;
  status?: number;
  state: string;
  transport_error?: string;
  transport_error_detail?: string;
  upstream_error_code?: string;
  response_mode?: "sse" | "non_stream" | "none" | string;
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
  stage: string;
  attempts_completed: number;
  current_attempt?: InFlightAttempt;
  completed_attempts?: InFlightCompletedAttempt[];
  diagnostic_count?: number;
  has_diagnostic_text?: boolean;
}

export interface DiagnosticItem {
  source?: "policy" | "upstream" | string;
  attempt?: number;
  policy_id?: string;
  revision?: string;
  window?: string;
  category: string;
  owner_kind?: "request_profile" | "upstream" | "credential";
  owner_id?: string;
  position?: number;
  scope?: string;
  status?: number;
  error_code?: string;
  at?: string;
  text?: string;
  text_state?: string;
  truncated?: boolean;
}

export interface InFlightSnapshot {
  scope: "current_process" | string;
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

export interface AttemptBreakdownItem {
  key: string;
  count: number;
  outcomes: OutcomeCounts;
  latency: LatencySummary;
  groups: {
    semantics: string;
    counters?: Record<string, { value?: string; completeness?: string; source?: string; event?: number; incomplete?: boolean }>;
  }[];
  unclassified: number;
}

export interface AttemptBreakdown {
  group_by: "upstream" | "credential" | "wire_model" | "caller" | "reasoning_effort" | string;
  items: AttemptBreakdownItem[];
}

export function runtimeHealthQuery(upstreamId?: string) {
  const path = upstreamId
    ? "/runtime/health?upstream_id=" + encodeURIComponent(upstreamId)
    : "/runtime/health";
  return queryOptions({
    queryKey: ["runtime-health", upstreamId ?? "all"] as const,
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
  | { scope?: "upstream"; upstream_id: string }
  | { scope?: "credential"; credential_id: string }
  | {
      scope?: "target";
      credential_id: string;
      native_interface: string;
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

export function formatDurationMs(ms?: number): string {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return "—";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(ms < 10_000 ? 2 : 1).replace(/\.?0+$/, "")}s`;
  const mins = Math.floor(ms / 60_000);
  const secs = Math.round((ms % 60_000) / 1000);
  return secs > 0 ? `${mins}m${secs}s` : `${mins}m`;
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

export function blockScopeLabel(scope?: string): string {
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

export function cooldownTriggerLabel(trigger: string, status?: number): string {
  switch (trigger) {
    case "status_429":
      return status ? `429 限流 (HTTP ${status})` : "429 限流";
    case "status_5xx":
      return status ? `5xx 错误 (HTTP ${status})` : "5xx 错误";
    case "status_4xx":
      return status ? `4xx 错误 (HTTP ${status})` : "4xx 错误";
    case "transport_failure":
      return "传输失败";
    case "auth_failure":
      return status ? `认证失效 (HTTP ${status})` : "认证失效";
    case "insufficient_balance":
      return status ? `余额不足 (HTTP ${status})` : "余额不足";
    case "model_not_found":
      return status ? `模型不存在 (HTTP ${status})` : "模型不存在";
    case "policy_isolate":
      return "策略隔离";
    default:
      return trigger;
  }
}
