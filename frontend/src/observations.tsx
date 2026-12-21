import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useRouterState } from "@tanstack/react-router";
import {
  Activity, ArrowUpRight, CalendarClock, Check, ChevronDown, ChevronLeft, ChevronRight,
  ChevronsLeft, ChevronUp, CircleAlert, Copy, Filter, RotateCcw, X,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import {
  api, formatDurationMs, formatSuccessRate, formatTokensPerSec, listQuery, runtimeInFlightQuery,
  type Attempt, type AttemptBreakdown, type AttemptOutcomeFilter, type AttemptState,
  type CoverageGap, type CoverageGapReason, type GatewayErrorCode, type GroupByDimension,
  type InFlightAttempt, type InFlightCompletedAttempt, type InFlightPhase, type InFlightRequest,
  type InFlightStage, type LatencySummary, type Observation,
  type ObservationOutcomeFilter, type ObservationState, type OutcomeCounts,
  type RequestOutcomeFilter, type RequestStage, type ResponseMode, type TransportError,
  type TransportErrorDetail, type UsageCompleteness, type UsageCounter, type UsageGroup,
  type UsageSemantics,
} from "./api";
import {
  nameOf, type Credential, type GatewayKey, type Item, type Upstream,
} from "./configuration";
import { toast } from "./feedback";
import {
  ALL_OPERATION_OPTIONS, DEFAULT_NUMERIC_ID_SEARCH_KEYS, FilterCombobox, FilterSelect, MetricCard,
  REASONING_EFFORT_OPTIONS, ResourceIdFilter, buildRouterSearchParams, buildSearchParams,
  formatCacheRate, formatCompactNumber, formatCount, formatOperationShort, isCategoryPathname,
  parseOperationParts, parseSemanticGroup, readQueryParam, toLocalDateTimeInput,
  usageSemanticsLabels, type FilterSelectOption, type SemanticTokenMetrics,
} from "./observability-shared";
import { RequestDetailDrawer, type DrawerHelpers } from "./request-detail-drawer";
import {
  Badge, Button, DateTime, Empty, ErrorNotice, Field, HelpTip, IdPill, Loading,
  PageHeader, Panel, RefreshButton, ResourceReference,
} from "./ui";

type StatsPayload = {
  count: number;
  groups: UsageGroup[];
  unclassified: number;
  unknown_start?: number;
  outcomes?: OutcomeCounts;
  latency?: LatencySummary;
};

type ObservationStatsResponse = {
  stats: StatsPayload;
  breakdown?: AttemptBreakdown;
  coverage?: unknown;
};

type Filters = {
  since: string;
  until: string;
  caller_id: string;
  request_profile_id: string;
  operation: string;
  model: string;
  outcome: ObservationOutcomeFilter;
  limit: string;
  upstream_id: string;
  credential_id: string;
  wire_model: string;
  reasoning_effort: string;
};

type TimePresetKey = "15m" | "1h" | "24h" | "7d" | "all";
type ActiveTimeMode = TimePresetKey | "custom";

const DEFAULT_TIME_PRESET: TimePresetKey = "15m";
const pageSizeOptions = ["20", "50", "100", "200"] as const;
const pageSizeSelectOptions: readonly FilterSelectOption[] = pageSizeOptions.map((size) => ({
  value: size,
  label: `${size}`,
}));

const emptyFilters: Filters = {
  since: "",
  until: "",
  caller_id: "",
  request_profile_id: "",
  operation: "",
  model: "",
  outcome: "",
  limit: "50",
  upstream_id: "",
  credential_id: "",
  wire_model: "",
  reasoning_effort: "",
};

const requestOutcomeOptions: readonly { value: RequestOutcomeFilter; label: string }[] = [
  { value: "", label: "全部" },
  { value: "ok", label: "成功" },
  { value: "failed", label: "失败" },
  { value: "canceled", label: "取消" },
];

const attemptOutcomeOptions: readonly { value: AttemptOutcomeFilter; label: string }[] = [
  { value: "", label: "全部" },
  { value: "ok", label: "2xx 正常" },
  { value: "failed", label: "全部失败" },
  { value: "rate_limited", label: "429 限流" },
  { value: "client_error", label: "其他 4xx" },
  { value: "server_or_transport_error", label: "5xx/传输" },
  { value: "canceled", label: "客户端取消" },
];

const attemptFailureSubOptions: readonly { value: AttemptOutcomeFilter; label: string }[] = [
  { value: "failed", label: "全部失败" },
  { value: "rate_limited", label: "429 限流" },
  { value: "client_error", label: "其他 4xx" },
  { value: "server_or_transport_error", label: "5xx/传输" },
];

function isAttemptFailureOutcome(value: ObservationOutcomeFilter): boolean {
  return (
    value === "failed" ||
    value === "rate_limited" ||
    value === "client_error" ||
    value === "server_or_transport_error"
  );
}

const validRequestOutcomes = new Set<ObservationOutcomeFilter>(requestOutcomeOptions.map((o) => o.value));
const validAttemptOutcomes = new Set<ObservationOutcomeFilter>(attemptOutcomeOptions.map((o) => o.value));

const timePresets: { key: TimePresetKey; label: string; durationMs: number }[] = [
  { key: "15m", label: "15 分钟", durationMs: 15 * 60 * 1000 },
  { key: "1h", label: "1 小时", durationMs: 60 * 60 * 1000 },
  { key: "24h", label: "24 小时", durationMs: 24 * 60 * 60 * 1000 },
  { key: "7d", label: "7 天", durationMs: 7 * 24 * 60 * 60 * 1000 },
  { key: "all", label: "全部", durationMs: 0 },
];

const validTimePresetKeys = new Set<string>(timePresets.map((p) => p.key));

function presetDurationMs(key: ActiveTimeMode): number {
  return timePresets.find((preset) => preset.key === key)?.durationMs ?? 0;
}

function createPresetFilters(presetKey: TimePresetKey, base?: Partial<Filters>): Filters {
  const durationMs = presetDurationMs(presetKey);
  const since = durationMs > 0 ? toLocalDateTimeInput(new Date(Date.now() - durationMs)) : "";
  return {
    ...emptyFilters,
    ...base,
    since,
    until: "",
    limit: normalizeLimit(base?.limit ?? emptyFilters.limit),
  };
}

function toISOOrEmpty(localValue: string): string {
  if (!localValue) return "";
  const parsed = new Date(localValue);
  return Number.isNaN(parsed.getTime()) ? "" : parsed.toISOString();
}

function normalizeLimit(raw: string): string {
  const num = Number(raw);
  if (!Number.isFinite(num)) return "50";
  return String(Math.min(200, Math.max(1, Math.trunc(num))));
}

function queryFilter(filters: Filters, attempts = false, cursor?: string): string {
  const query = new URLSearchParams({ limit: normalizeLimit(filters.limit) });
  const sinceISO = toISOOrEmpty(filters.since);
  const untilISO = toISOOrEmpty(filters.until);
  if (sinceISO) query.set("since", sinceISO);
  if (untilISO) query.set("until", untilISO);
  if (filters.caller_id.trim()) query.set("caller_id", filters.caller_id.trim());
  if (filters.reasoning_effort.trim()) query.set("reasoning_effort", filters.reasoning_effort.trim());
  if (filters.outcome.trim()) query.set("outcome", filters.outcome.trim());
  if (attempts) {
    if (filters.upstream_id.trim()) query.set("upstream_id", filters.upstream_id.trim());
    if (filters.credential_id.trim()) query.set("credential_id", filters.credential_id.trim());
    if (filters.wire_model.trim()) query.set("wire_model", filters.wire_model.trim());
  } else {
    if (filters.model.trim()) query.set("model", filters.model.trim());
    if (filters.request_profile_id.trim()) query.set("request_profile_id", filters.request_profile_id.trim());
    if (filters.operation.trim()) query.set("operation", filters.operation.trim());
  }
  if (cursor) query.set("cursor", cursor);
  return query.toString();
}

function hasInvalidTimeOrder(since: string, until: string): boolean {
  if (!since || !until) return false;
  const start = new Date(since).getTime();
  const end = new Date(until).getTime();
  return !Number.isNaN(start) && !Number.isNaN(end) && start > end;
}

function hasActiveFilter(filters: Filters, timeMode: ActiveTimeMode, byAttempt: boolean): boolean {
  if (timeMode !== DEFAULT_TIME_PRESET || filters.caller_id.trim() || filters.reasoning_effort.trim() || filters.outcome.trim()) return true;
  if (!byAttempt && (filters.model.trim() || filters.request_profile_id.trim() || filters.operation.trim())) return true;
  if (byAttempt && (filters.upstream_id.trim() || filters.credential_id.trim() || filters.wire_model.trim())) return true;
  return false;
}

const requestStageLabels: Record<RequestStage, string> = {
  operation: "入口识别",
  authentication: "认证",
  configuration: "加载配置",
  input: "请求输入",
  routing: "路由选择",
  attempt: "上游尝试",
  delivery: "响应交付",
  canceled: "客户端取消",
};

const stageFailureLabels: Partial<Record<RequestStage, string>> = {
  operation: "操作不支持",
  authentication: "认证拦截",
  configuration: "配置不可用",
  input: "请求输入无效",
  routing: "路由未命中",
  attempt: "尝试未交付",
};

const inFlightPhaseLabels: Record<InFlightPhase, string> = {
  waiting_response: "等待响应",
  response_headers: "已收响应头",
  streaming: "流式输出",
  delivering: "响应交付",
};

const inFlightStageLabels: Record<InFlightStage, string> = {
  operation: "入口识别",
  authentication: "认证中",
  configuration: "加载配置",
  input: "读取请求",
  routing: "路由选择",
  attempt: "上游调用",
  waiting_capacity: "排队等待名额",
  waiting_retry: "重试等待",
  delivery: "响应交付",
};

function resolveInFlightPhaseLabel(phase?: InFlightPhase): string {
  return (phase && inFlightPhaseLabels[phase]) || "处理中";
}

function resolveInFlightRequestLabel(item: InFlightRequest): string {
  if (item.current_attempt) {
    return resolveInFlightPhaseLabel(item.current_attempt.phase);
  }
  return inFlightStageLabels[item.stage] || "处理中";
}

function isWithinTimeRange(iso: string | undefined, since: string, until: string): boolean {
  if (!since && !until) return true;
  if (!iso) return false;
  const ts = new Date(iso).getTime();
  if (Number.isNaN(ts)) return false;
  if (since) {
    const sinceTs = new Date(since).getTime();
    if (!Number.isNaN(sinceTs) && ts < sinceTs) return false;
  }
  if (until) {
    const untilTs = new Date(until).getTime();
    if (!Number.isNaN(untilTs) && ts > untilTs) return false;
  }
  return true;
}

function compareTimestampDesc(aTime: string | undefined, bTime: string | undefined, aKey: string, bKey: string): number {
  const ta = aTime ? new Date(aTime).getTime() : Number.NEGATIVE_INFINITY;
  const tb = bTime ? new Date(bTime).getTime() : Number.NEGATIVE_INFINITY;
  const safeA = Number.isNaN(ta) ? Number.NEGATIVE_INFINITY : ta;
  const safeB = Number.isNaN(tb) ? Number.NEGATIVE_INFINITY : tb;
  if (safeB !== safeA) return safeB - safeA;
  return bKey.localeCompare(aKey);
}

type RequestListRow =
  | { kind: "saved"; item: Observation }
  | { kind: "inflight"; item: InFlightRequest };

type AttemptListRow =
  | { kind: "saved"; item: Attempt }
  | { kind: "inflight_active"; request: InFlightRequest; attempt: InFlightAttempt }
  | { kind: "inflight_completed"; request: InFlightRequest; attempt: InFlightCompletedAttempt };

const gatewayErrorCodeLabels: Record<GatewayErrorCode, string> = {
  operation_not_supported: "操作不支持",
  invalid_query: "查询参数无效",
  authentication_required: "需要有效网关认证",
  configuration_unavailable: "配置暂不可用",
  request_too_large: "请求体过大",
  request_timeout: "请求读取超时",
  invalid_body: "请求体格式无效",
  policy_failure: "策略执行失败",
  continuation_unavailable: "续接绑定不可用",
  model_unavailable: "模型不可用",
  no_target: "无可用转发目标",
  selection_unavailable: "多候选调度不可用",
  model_mapping_failed: "模型映射失败",
  invalid_target: "目标配置无效",
  target_unavailable: "目标暂不可用",
  capacity_queue_full: "并发排队已满",
  capacity_wait_timeout: "并发等待超时",
  upstream_aborted: "上游请求已中止",
  upstream_timeout: "上游响应超时",
  upstream_failure: "上游传输失败",
  upstream_upgrade: "上游协议升级异常",
  upstream_encoding: "上游响应编码异常",
  upstream_error: "上游返回错误",
  unexpected_response_content_type: "上游响应类型不符",
};

function resolveGatewayErrorInfo(item: Observation): {
  code: GatewayErrorCode;
  label: string;
  status?: number;
  tone: "warn" | "danger";
} | undefined {
  const code = item.error_code;
  if (!code || !code.trim()) return undefined;
  const status = item.error_status;
  const tone: "warn" | "danger" = status != null && status >= 400 && status < 500 ? "warn" : "danger";
  return {
    code,
    label: gatewayErrorCodeLabels[code] ?? code,
    status,
    tone,
  };
}

function resolveRequestStage(item: Observation): { label: string; tone: "good" | "warn" | "danger" | "neutral" } {
  if (item.stage === "delivery") {
    const deliveryState = item.delivery?.state ?? item.usage_views?.delivery_state;
    const deliveredOrdinal = item.delivery?.attempt;
    const deliveredAttempt = deliveredOrdinal && item.attempts?.length
      ? (item.attempts.find((a) => a.ordinal === deliveredOrdinal)
          ?? (deliveredOrdinal > 0 && deliveredOrdinal <= item.attempts.length ? item.attempts[deliveredOrdinal - 1] : undefined))
      : undefined;
    const status = deliveredAttempt?.status;
    if (deliveryState === "partial") return { label: "部分交付", tone: "warn" };
    if (deliveryState === "unknown") return { label: "交付待核实", tone: "warn" };
    if (status && status >= 500) return { label: `上游错误（${status}）`, tone: "danger" };
    if (status && status >= 400) return { label: `上游错误（${status}）`, tone: "warn" };
    if (item.error_code?.trim()) {
      const errTone = item.error_status != null && item.error_status >= 400 && item.error_status < 500 ? "warn" : "danger";
      return { label: item.error_status ? `交付错误（${item.error_status}）` : "交付错误", tone: errTone };
    }
    return { label: "成功", tone: "good" };
  }
  if (item.stage === "canceled") {
    return { label: "客户端取消", tone: "warn" };
  }
  const failLabel = stageFailureLabels[item.stage];
  if (failLabel) {
    return { label: failLabel, tone: "danger" };
  }
  return { label: requestStageLabels[item.stage] ?? item.stage ?? "未知阶段", tone: "neutral" };
}

const attemptStateLabels: Record<AttemptState, { label: string; tone: "good" | "warn" | "danger" | "neutral" }> = {
  started: { label: "进行中", tone: "good" },
  ended: { label: "已完成", tone: "good" },
  incomplete: { label: "响应未完整", tone: "warn" },
  transport_failure: { label: "传输失败", tone: "danger" },
};

const transportErrorLabels: Record<TransportError, string> = {
  connect: "连接建立失败",
  write: "请求发送失败",
  timeout: "连接或响应超时",
  response: "读取响应失败",
  other: "其他传输错误",
};

const transportErrorDetailLabels: Record<TransportErrorDetail, string> = {
  dns: "DNS 解析失败",
  tls: "TLS 握手/证书失败",
  connect_refused: "连接被拒绝",
  proxy_auth: "代理认证失败",
  proxy_connect: "代理连接失败",
  first_byte_timeout: "流式首包超时",
  idle_timeout: "流式空闲超时",
  attempt_timeout: "单次尝试超时",
  transport_timeout: "传输超时",
  connection_reset: "连接被重置",
  eof: "上游提前断开（EOF）",
};

function formatTransportError(transportError?: TransportError, transportErrorDetail?: TransportErrorDetail): { text: string; title: string } | undefined {
  const coarse = transportError && transportError.trim() ? transportError : undefined;
  const detail = transportErrorDetail && transportErrorDetail.trim() ? transportErrorDetail : undefined;
  if (!coarse && !detail) return undefined;
  const coarseLabel = coarse ? (transportErrorLabels[coarse] ?? coarse) : undefined;
  const detailLabel = detail ? (transportErrorDetailLabels[detail] ?? detail) : undefined;
  const text = coarseLabel && detailLabel
    ? (coarseLabel === detailLabel || coarse === detail ? detailLabel : `${coarseLabel} · ${detailLabel}`)
    : (detailLabel ?? coarseLabel ?? "");
  return { text, title: `传输错误：${text}` };
}

function summarizeInFlightCompletedAttempts(completed?: InFlightCompletedAttempt[]): {
  label: string;
  title: string;
  tone: "warn" | "danger" | "neutral";
} | undefined {
  if (!completed?.length) return undefined;
  const latest = completed[completed.length - 1];
  const count = completed.length;
  let latestReason = "";
  let tone: "warn" | "danger" | "neutral" = "warn";
  if (latest.status != null && latest.status >= 400) {
    latestReason = `${latest.status}`;
    if (latest.upstream_error_code) latestReason += ` ${latest.upstream_error_code}`;
    tone = latest.status >= 500 ? "danger" : "warn";
  } else if (latest.transport_error || latest.transport_error_detail) {
    const tf = formatTransportError(latest.transport_error, latest.transport_error_detail);
    latestReason = tf?.text ?? "传输失败";
    tone = "danger";
  } else if (latest.state) {
    latestReason = attemptStateLabels[latest.state]?.label ?? latest.state;
    tone = latest.state === "transport_failure" ? "danger" : "warn";
  }
  const prefix = count === 1 ? "上次失败" : `重试 ${count} 次`;
  const label = latestReason ? `${prefix} · ${latestReason}` : prefix;
  const title = completed
    .map((a) => {
      const parts = [`#${a.ordinal}`];
      if (a.status != null) parts.push(`HTTP ${a.status}`);
      if (a.upstream_error_code) parts.push(a.upstream_error_code);
      const tf = formatTransportError(a.transport_error, a.transport_error_detail);
      if (tf) parts.push(tf.text);
      return parts.join(" ");
    })
    .join(" → ");
  return { label, title, tone };
}

function matchesAttemptFilters(
  attempt: Pick<InFlightAttempt | InFlightCompletedAttempt, "upstream_id" | "credential_id" | "wire_model" | "reasoning_effort">,
  filters: Filters,
  requestReasoningEffort?: string,
): boolean {
  if (filters.upstream_id.trim() && attempt.upstream_id !== filters.upstream_id.trim()) return false;
  if (filters.credential_id.trim() && attempt.credential_id !== filters.credential_id.trim()) return false;
  if (filters.wire_model.trim() && (attempt.wire_model ?? "") !== filters.wire_model.trim()) return false;
  if (filters.reasoning_effort.trim()) {
    const effort = (attempt.reasoning_effort ?? requestReasoningEffort ?? "").trim();
    if (effort !== filters.reasoning_effort.trim()) return false;
  }
  return true;
}

function httpStatusTone(status: number): "good" | "warn" | "danger" | "neutral" {
  if (status >= 200 && status < 300) return "good";
  if (status >= 400 && status < 500) return "warn";
  if (status >= 500) return "danger";
  return "neutral";
}

function responseModeLabel(mode?: ResponseMode): { label: string; tone: "good" | "neutral" } | undefined {
  if (mode === "sse") return { label: "SSE", tone: "good" };
  if (mode === "non_stream") return { label: "非流式", tone: "neutral" };
  if (mode === "none") return { label: "无响应", tone: "neutral" };
  return undefined;
}

function durationMsBetween(startedAt?: string, finishedAt?: string): number | undefined {
  if (!startedAt || !finishedAt) return undefined;
  const start = new Date(startedAt).getTime();
  const end = new Date(finishedAt).getTime();
  if (Number.isNaN(start) || Number.isNaN(end) || end < start) return undefined;
  return end - start;
}

function attemptTotalMs(attempt: Pick<Attempt, "started_at" | "finished_at">): number | undefined {
  return durationMsBetween(attempt.started_at, attempt.finished_at);
}

function extractAttemptOutputTokens(usage: unknown): number | undefined {
  if (!usage || typeof usage !== "object" || Array.isArray(usage)) return undefined;
  const obj = usage as Record<string, unknown>;
  const counters = obj.counters;
  if (counters && typeof counters === "object" && !Array.isArray(counters)) {
    const outputCounter = (counters as Record<string, UsageCounter | undefined>).output;
    if (outputCounter && !outputCounter.incomplete) {
      const parsed = parseCounterNumber(outputCounter);
      if (parsed > 0) return parsed;
    }
  }
  for (const key of ["output_tokens", "completion_tokens", "candidatesTokenCount", "candidates_token_count"]) {
    const val = obj[key];
    if (typeof val === "number" && Number.isFinite(val) && val > 0) return val;
    if (typeof val === "string") {
      const parsed = Number(val);
      if (Number.isFinite(parsed) && parsed > 0) return parsed;
    }
  }
  return undefined;
}

function computeDerivedTokensPerSec(attempt: Attempt): number | undefined {
  if (attempt.response_mode !== "sse" || attempt.canceled) return undefined;
  if (attempt.state && attempt.state !== "ended") return undefined;
  if (attempt.report?.issue) return undefined;
  const outputTokens = extractAttemptOutputTokens(attempt.usage);
  const totalMs = attemptTotalMs(attempt);
  if (!outputTokens || outputTokens < 2 || totalMs == null || attempt.ttft_ms == null) return undefined;
  const genMs = totalMs - attempt.ttft_ms;
  if (genMs < 100) return undefined;
  return outputTokens / (genMs / 1000);
}

function resolvePrimaryAttempt(item: Observation): Attempt | undefined {
  const attempts = item.attempts;
  if (!attempts?.length) return undefined;
  const deliveredOrdinal = item.delivery?.attempt;
  if (deliveredOrdinal && deliveredOrdinal > 0) {
    const byOrdinal = attempts.find((a) => a.ordinal === deliveredOrdinal);
    if (byOrdinal) return byOrdinal;
    if (deliveredOrdinal <= attempts.length) return attempts[deliveredOrdinal - 1];
  }
  return attempts.length === 1 ? attempts[0] : undefined;
}

function requestTotalMs(item: Observation): number | undefined {
  const reqMs = durationMsBetween(item.started_at, item.finished_at);
  if (reqMs != null) return reqMs;
  const primary = resolvePrimaryAttempt(item);
  return primary ? attemptTotalMs(primary) : undefined;
}

function AttemptStatusBadges({ status, state, transportError, transportErrorDetail, upstreamErrorCode }: {
  status?: number;
  state?: AttemptState;
  transportError?: TransportError;
  transportErrorDetail?: TransportErrorDetail;
  upstreamErrorCode?: string;
}) {
  const mappedState = state ? attemptStateLabels[state] : undefined;
  const showStateBadge = Boolean(state) && !(state === "ended" && status != null);
  const stateTone = mappedState
    ? (state === "ended" && status && status >= 400 ? "neutral" : mappedState.tone)
    : "neutral";
  const transportInfo = formatTransportError(transportError, transportErrorDetail);
  const errorCodeTone: "warn" | "danger" = status != null && status >= 500 ? "danger" : "warn";
  return <div className="flex flex-wrap items-center gap-1.5">
    {status != null && (
      <span title={state ? `HTTP ${status} · 传输状态：${mappedState?.label ?? state}` : `HTTP ${status}`}>
        <Badge tone={httpStatusTone(status)} dot={false} className="mono-num">
          HTTP {status}
        </Badge>
      </span>
    )}
    {showStateBadge && state && (
      <Badge tone={stateTone}>
        {mappedState?.label ?? state}
      </Badge>
    )}
    {upstreamErrorCode && (
      <span title={`上游错误码：${upstreamErrorCode}`}>
        <Badge tone={errorCodeTone} dot={false} className="mono-num max-w-52 overflow-hidden">
          <span className="truncate">{upstreamErrorCode}</span>
        </Badge>
      </span>
    )}
    {transportInfo && (
      <span className="text-xs text-muted-foreground" title={transportInfo.title}>
        {transportInfo.text}
      </span>
    )}
    {status == null && !showStateBadge && !upstreamErrorCode && !transportInfo && (
      <span className="text-muted-foreground">—</span>
    )}
  </div>;
}

function parseCounterNumber(counter?: UsageCounter): number {
  if (!counter?.value) return 0;
  const parsed = Number(counter.value);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

type ParsedUsageSummary = {
  input: number;
  output: number;
  total: number;
  cacheRead: number;
  cachePct: number;
  freshInput: number;
  reasoning: number;
};

function extractUsageSummary(counters?: Record<string, UsageCounter>): ParsedUsageSummary | undefined {
  if (!counters) return undefined;
  const input = parseCounterNumber(counters.input) || parseCounterNumber(counters.input_count);
  const output = parseCounterNumber(counters.output);
  const cachedIncluded = parseCounterNumber(counters.cached_input) || parseCounterNumber(counters.cached_input_count);
  const cacheReadSeparate = parseCounterNumber(counters.cache_read_input);
  const cacheCreateSeparate = parseCounterNumber(counters.cache_creation_input);
  const reasoning = parseCounterNumber(counters.reasoning)
    || parseCounterNumber(counters.thinking_output)
    || parseCounterNumber(counters.thoughts);
  const explicitTotal = parseCounterNumber(counters.total) || parseCounterNumber(counters.total_count);

  const hasSeparateCache = counters.cache_read_input !== undefined || counters.cache_creation_input !== undefined;
  const cacheRead = hasSeparateCache ? cacheReadSeparate : cachedIncluded;
  const totalInputForRatio = hasSeparateCache
    ? input + cacheReadSeparate + cacheCreateSeparate
    : input;
  const freshInput = hasSeparateCache
    ? input + cacheCreateSeparate
    : Math.max(0, input - cachedIncluded);
  const total = explicitTotal > 0 ? explicitTotal : totalInputForRatio + output;

  if (total <= 0 && totalInputForRatio <= 0 && output <= 0) return undefined;

  const cachePct = cacheRead > 0 && totalInputForRatio > 0
    ? Math.min(100, (cacheRead / totalInputForRatio) * 100)
    : 0;

  return {
    input: totalInputForRatio,
    output,
    total,
    cacheRead,
    cachePct,
    freshInput,
    reasoning,
  };
}

function resolveRequestUsageSummary(item: Observation): ParsedUsageSummary | undefined {
  const fromDelivery = extractUsageSummary(item.usage_views?.delivery?.counters);
  if (fromDelivery) return fromDelivery;
  for (const group of item.usage_views?.groups ?? []) {
    const metrics = parseSemanticGroup(group);
    if (metrics && (metrics.total > 0 || metrics.totalInput > 0 || metrics.output > 0)) {
      return {
        input: metrics.totalInput,
        output: metrics.output,
        total: metrics.total,
        cacheRead: metrics.cacheRead,
        cachePct: metrics.cachePct,
        freshInput: metrics.freshInput,
        reasoning: metrics.reasoning,
      };
    }
  }
  return undefined;
}

function resolveReportedModelMismatch(item: Observation): string | undefined {
  const deliveredOrdinal = item.delivery?.attempt;
  const deliveredAttempt = deliveredOrdinal && item.attempts && deliveredOrdinal > 0 && deliveredOrdinal <= item.attempts.length
    ? item.attempts[deliveredOrdinal - 1]
    : item.attempts?.find((a) => !!a.reported_model);
  const reported = deliveredAttempt?.reported_model?.trim();
  if (!reported) return undefined;
  const expected = (item.model || deliveredAttempt?.wire_model || "").trim();
  if (!expected || reported === expected) return undefined;
  return reported;
}

function UsageRingCell({ summary, observationState }: { summary?: ParsedUsageSummary; observationState?: ObservationState }) {
  if (!summary) {
    if (observationState === "not_applicable") {
      return (
        <span
          className="text-xs text-muted-foreground"
          title="二进制媒体流或无标准用量返回"
        >
          {observationStateLabels.not_applicable}
        </span>
      );
    }
    return <span className="text-muted-foreground">—</span>;
  }
  const circ = 2 * Math.PI * 11;
  const denom = Math.max(1, summary.cacheRead + summary.freshInput + summary.output);
  const cacheLen = (summary.cacheRead / denom) * circ;
  const freshInLen = (summary.freshInput / denom) * circ;
  const outLen = Math.max(0, circ - cacheLen - freshInLen);
  const cachePctText = formatCacheRate(summary.cachePct);

  const tooltip = [
    `总计 ${formatCount(summary.total)}`,
    `输入 ${formatCount(summary.input)}`,
    `输出 ${formatCount(summary.output)}`,
    summary.cacheRead > 0 ? `缓存 ${formatCount(summary.cacheRead)}（${cachePctText}）` : "",
    summary.reasoning > 0 ? `思考 ${formatCount(summary.reasoning)}` : "",
  ].filter(Boolean).join(" · ");

  return (
    <div className="flex items-center gap-2.5 mono-num" title={tooltip}>
      <svg width="28" height="28" viewBox="0 0 28 28" className="shrink-0 -rotate-90" aria-hidden="true">
        <circle cx="14" cy="14" r="11" fill="none" stroke="var(--muted)" strokeWidth="3.5" />
        {cacheLen > 0 && (
          <circle
            cx="14" cy="14" r="11" fill="none" stroke="var(--good-fg)" strokeWidth="3.5"
            strokeDasharray={`${cacheLen.toFixed(2)} ${circ.toFixed(2)}`} strokeDashoffset="0"
          />
        )}
        {freshInLen > 0 && (
          <circle
            cx="14" cy="14" r="11" fill="none" stroke="#3b82f6" strokeWidth="3.5"
            strokeDasharray={`${freshInLen.toFixed(2)} ${circ.toFixed(2)}`} strokeDashoffset={(-cacheLen).toFixed(2)}
          />
        )}
        {outLen > 0 && (
          <circle
            cx="14" cy="14" r="11" fill="none" stroke="#8b5cf6" strokeWidth="3.5"
            strokeDasharray={`${outLen.toFixed(2)} ${circ.toFixed(2)}`} strokeDashoffset={(-(cacheLen + freshInLen)).toFixed(2)}
          />
        )}
      </svg>
      <div className="min-w-0 leading-tight">
        <div className="flex flex-wrap items-baseline gap-1.5">
          <strong className="text-[13px] font-semibold text-foreground">{formatCompactNumber(summary.total)}</strong>
          {summary.cacheRead > 0 && (
            <span className="text-[11.5px] font-medium" style={{ color: "var(--good-fg)" }}>
              缓存 {cachePctText}
            </span>
          )}
          {summary.reasoning > 0 && (
            <span className="text-[11.5px] font-medium text-violet-600 dark:text-violet-400">
              思考 {formatCompactNumber(summary.reasoning)}
            </span>
          )}
        </div>
        <div
          className="mt-0.5 text-[11.5px] text-muted-foreground"
          title={`输入 ${formatCount(summary.input)} · 输出 ${formatCount(summary.output)}`}
        >
          入 {formatCompactNumber(summary.input)} · 出 {formatCompactNumber(summary.output)}
        </div>
      </div>
    </div>
  );
}

function ReasoningEffortBadge({
  value,
  active = false,
  onToggle,
}: {
  value?: string;
  active?: boolean;
  onToggle?: (effort: string) => void;
}) {
  const trimmed = value?.trim();
  if (!trimmed) return null;
  if (!onToggle) {
    return (
      <span
        className="mono-num inline-flex items-center rounded bg-violet-500/10 px-1.5 py-0.5 text-[11px] font-medium text-violet-700 dark:text-violet-300"
        title={`推理等级：${trimmed}`}
      >
        {trimmed}
      </span>
    );
  }
  return (
    <button
      type="button"
      aria-pressed={active}
      title={active ? `已按推理等级「${trimmed}」筛选，点击取消` : `点击按推理等级「${trimmed}」筛选`}
      onClick={(event) => {
        event.stopPropagation();
        onToggle(trimmed);
      }}
      className={
        "mono-num inline-flex cursor-pointer items-center rounded px-1.5 py-0.5 text-[11px] font-medium transition-colors " +
        (active
          ? "bg-primary/15 text-primary ring-1 ring-primary/45 hover:bg-primary/20"
          : "bg-violet-500/10 text-violet-700 hover:bg-violet-500/20 hover:ring-1 hover:ring-violet-500/35 dark:text-violet-300 dark:hover:bg-violet-500/25")
      }
    >
      {trimmed}
    </button>
  );
}

function QuickFilterCodeButton({
  value,
  label,
  active,
  emphasis = "semibold",
  onToggle,
}: {
  value: string;
  label: string;
  active: boolean;
  emphasis?: "semibold" | "medium";
  onToggle: (val: string) => void;
}) {
  return (
    <button
      type="button"
      aria-pressed={active}
      title={active ? `已按${label}「${value}」筛选，点击取消` : `点击按${label}「${value}」筛选`}
      onClick={(event) => {
        event.stopPropagation();
        onToggle(value);
      }}
      className={
        "group inline-flex max-w-full cursor-pointer items-center rounded px-1 py-0.5 -mx-1 text-left transition-colors " +
        (active
          ? "bg-primary/12 text-primary ring-1 ring-primary/35 hover:bg-primary/18"
          : "hover:bg-muted/80 hover:text-primary")
      }
    >
      <code
        className={`text-xs ${emphasis === "semibold" ? "font-semibold" : "font-medium"} ${active ? "text-primary" : "text-foreground group-hover:text-primary"}`}
      >
        {value}
      </code>
    </button>
  );
}

function AttemptResourceFilterCell({
  category,
  id,
  label,
  active,
  onToggle,
}: {
  category: "upstreams" | "credentials";
  id?: string;
  label: string;
  active: boolean;
  onToggle: (id: string) => void;
}) {
  if (!id) return <span className="text-muted-foreground">—</span>;
  return (
    <div className="group/cell inline-flex max-w-full items-center gap-1">
      <ResourceReference category={category} id={id} />
      <button
        type="button"
        aria-pressed={active}
        aria-label={active ? `取消按${label} #${id} 筛选` : `按${label} #${id} 筛选`}
        title={active ? `已按该${label}筛选，点击取消` : `点击仅筛选该${label}的尝试`}
        onClick={(event) => {
          event.stopPropagation();
          onToggle(id);
        }}
        className={
          "inline-flex size-5.5 shrink-0 cursor-pointer items-center justify-center rounded border transition-all " +
          (active
            ? "border-primary/40 bg-primary/12 text-primary opacity-100 hover:bg-primary/20"
            : "border-transparent text-muted-foreground opacity-0 group-hover/row:opacity-65 group-hover/cell:opacity-100 focus-visible:opacity-100 hover:!opacity-100 hover:border-border hover:bg-muted hover:text-primary [@media(hover:none)]:opacity-70")
        }
      >
        <Filter size={11} />
      </button>
    </div>
  );
}

function CallerIdentityCell({ callerId, keys }: { callerId?: string; keys?: GatewayKey[] }) {
  if (!callerId) return <span className="text-muted-foreground">—</span>;
  const matched = keys?.find((entry) => entry.id === callerId);
  if (matched) {
    const displayName = matched.display_name?.trim();
    return <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <span className={displayName ? "font-medium text-foreground" : "text-muted-foreground"}>
        {displayName || "网关 Key"}
      </span>
      <IdPill id={callerId} />
    </span>;
  }
  return <span className="mono-num whitespace-nowrap text-xs text-muted-foreground">网关 Key #{callerId}</span>;
}

const POSITIVE_INT_RE = /^[1-9]\d*$/;
const OBSERVATION_NUMERIC_SEARCH_KEYS: ReadonlySet<string> = new Set([
  ...DEFAULT_NUMERIC_ID_SEARCH_KEYS,
  "in_flight",
]);

type ActiveFilterChipKey =
  | "caller_id"
  | "model"
  | "request_profile_id"
  | "operation"
  | "reasoning_effort"
  | "upstream_id"
  | "credential_id"
  | "wire_model"
  | "onlyInFlight";

type PublicModelSummary = {
  id: string;
  request_name?: string;
};

function readNormalizedIdParam(params: URLSearchParams, key: string): string {
  let val = readQueryParam(params, key);
  while (val.length >= 2 && val.startsWith("\"") && val.endsWith("\"")) {
    val = val.slice(1, -1).trim();
  }
  return val;
}

function buildCanonicalObservationsSearch(state: {
  byAttempt: boolean;
  timeMode: ActiveTimeMode;
  customSince: string;
  customUntil: string;
  onlyInFlight: boolean;
  caller_id: string;
  reasoning_effort: string;
  outcome: ObservationOutcomeFilter;
  request_profile_id: string;
  operation: string;
  model: string;
  upstream_id: string;
  credential_id: string;
  wire_model: string;
}): Record<string, string> {
  const isCustom = state.timeMode === "custom";
  return buildSearchParams({
    view: state.byAttempt ? "attempt" : undefined,
    range: !isCustom && state.timeMode !== DEFAULT_TIME_PRESET ? state.timeMode : undefined,
    since: isCustom ? toISOOrEmpty(state.customSince) || undefined : undefined,
    until: isCustom ? toISOOrEmpty(state.customUntil) || undefined : undefined,
    in_flight: state.onlyInFlight ? "1" : undefined,
    caller_id: state.caller_id,
    reasoning_effort: state.reasoning_effort,
    outcome: state.outcome,
    request_profile_id: !state.byAttempt ? state.request_profile_id : undefined,
    operation: !state.byAttempt ? state.operation : undefined,
    model: !state.byAttempt ? state.model : undefined,
    upstream_id: state.byAttempt ? state.upstream_id : undefined,
    credential_id: state.byAttempt ? state.credential_id : undefined,
    wire_model: state.byAttempt ? state.wire_model : undefined,
  });
}

function canonicalSearchKey(record: Record<string, string>): string {
  return JSON.stringify(
    Object.keys(record)
      .sort()
      .map((k) => [k, record[k]]),
  );
}

function formatReadableEntity(item: Item | undefined, id: string, fallbackPrefix: string): string {
  if (item) {
    const label = nameOf(item);
    return label === `#${id}` ? `${fallbackPrefix} #${id}` : `${label}（#${id}）`;
  }
  return `${fallbackPrefix} #${id}`;
}

function parseLocalDateTimeFromQuery(raw: string): string {
  if (!raw) return "";
  const parsed = new Date(raw);
  if (Number.isNaN(parsed.getTime())) return "";
  return toLocalDateTimeInput(parsed, parsed.getSeconds() !== 0);
}

function parseInitialStateFromSearch(searchStr: string): {
  filters: Filters;
  timeMode: ActiveTimeMode;
  byAttempt: boolean;
  showTimeDetails: boolean;
  onlyInFlight: boolean;
} {
  const params = new URLSearchParams(searchStr.startsWith("?") ? searchStr.slice(1) : searchStr);
  const rawView = readQueryParam(params, "view").toLowerCase();
  const rawRange = readQueryParam(params, "range").toLowerCase();
  const rawSince = readQueryParam(params, "since");
  const rawUntil = readQueryParam(params, "until");
  const caller_id = readNormalizedIdParam(params, "caller_id");
  const request_profile_id = readNormalizedIdParam(params, "request_profile_id");
  const operation = readQueryParam(params, "operation");
  const model = readQueryParam(params, "model");
  const reasoning_effort = readQueryParam(params, "reasoning_effort");
  const rawOutcome = readQueryParam(params, "outcome") as ObservationOutcomeFilter;
  const upstream_id = readNormalizedIdParam(params, "upstream_id");
  const credential_id = readNormalizedIdParam(params, "credential_id");
  const wire_model = readQueryParam(params, "wire_model");
  const rawInFlight = (readQueryParam(params, "in_flight") || readQueryParam(params, "only_in_flight")).toLowerCase();
  const onlyInFlight = rawInFlight === "1" || rawInFlight === "true";

  const hasAnyParam = Boolean(
    rawView || rawRange || rawSince || rawUntil || caller_id || request_profile_id ||
    operation || model || reasoning_effort || rawOutcome || upstream_id ||
    credential_id || wire_model || onlyInFlight,
  );
  if (!hasAnyParam) {
    return {
      filters: createPresetFilters(DEFAULT_TIME_PRESET),
      timeMode: DEFAULT_TIME_PRESET,
      byAttempt: false,
      showTimeDetails: false,
      onlyInFlight: false,
    };
  }

  const byAttempt = rawView === "attempt"
    ? true
    : rawView === "request"
      ? false
      : (request_profile_id || operation)
        ? false
        : Boolean(upstream_id || credential_id || wire_model);

  const validOutcomes = byAttempt ? validAttemptOutcomes : validRequestOutcomes;
  const outcome: ObservationOutcomeFilter = validOutcomes.has(rawOutcome) ? rawOutcome : "";

  const since = parseLocalDateTimeFromQuery(rawSince);
  const until = parseLocalDateTimeFromQuery(rawUntil);
  const hasExplicitTime = Boolean(since || until);

  const base: Partial<Filters> = {
    caller_id,
    request_profile_id,
    operation,
    model,
    reasoning_effort,
    outcome,
    upstream_id,
    credential_id,
    wire_model,
  };

  if (hasExplicitTime) {
    return {
      filters: {
        ...emptyFilters,
        ...base,
        since,
        until,
      },
      timeMode: "custom",
      byAttempt,
      showTimeDetails: true,
      onlyInFlight,
    };
  }

  const presetKey: TimePresetKey = validTimePresetKeys.has(rawRange)
    ? (rawRange as TimePresetKey)
    : DEFAULT_TIME_PRESET;

  return {
    filters: createPresetFilters(presetKey, base),
    timeMode: presetKey,
    byAttempt,
    showTimeDetails: false,
    onlyInFlight,
  };
}

export function ObservationsPage() {
  const navigate = useNavigate();
  const pathname = useRouterState({ select: (state) => state.location.pathname });
  const searchStr = useRouterState({ select: (state) => state.location.searchStr });
  const isCurrentPage = isCategoryPathname(pathname, "observations");
  const initialStateRef = useRef<ReturnType<typeof parseInitialStateFromSearch> | null>(null);
  if (!initialStateRef.current) {
    initialStateRef.current = parseInitialStateFromSearch(searchStr);
  }
  const lastSearchRef = useRef(searchStr);
  const internalSyncKeyRef = useRef<string | null>(null);
  const skipStateToUrlOnceRef = useRef(false);

  const [draft, setDraft] = useState<Filters>(initialStateRef.current.filters);
  const [filters, setFilters] = useState<Filters>(initialStateRef.current.filters);
  const [timeMode, setTimeMode] = useState<ActiveTimeMode>(initialStateRef.current.timeMode);
  const [appliedTimeMode, setAppliedTimeMode] = useState<ActiveTimeMode>(initialStateRef.current.timeMode);
  const [showTimeDetails, setShowTimeDetails] = useState(initialStateRef.current.showTimeDetails);
  const [showFilters, setShowFilters] = useState(false);
  const [requestCursors, setRequestCursors] = useState<(string | undefined)[]>([undefined]);
  const [attemptCursors, setAttemptCursors] = useState<(string | undefined)[]>([undefined]);

  const [selection, setSelection] = useState<string>();
  const [byAttempt, setByAttempt] = useState(initialStateRef.current.byAttempt);
  const [onlyInFlight, setOnlyInFlight] = useState(initialStateRef.current.onlyInFlight);
  const [autoRefresh, setAutoRefresh] = useState(false);

  const [statsView, setStatsView] = useState<"delivery" | "all">("delivery");
  const [selectedSemantics, setSelectedSemantics] = useState<UsageSemantics | "">("");
  const [groupBy, setGroupBy] = useState<GroupByDimension>("upstream");
  const [showBreakdown, setShowBreakdown] = useState(false);
  const [showStatsDetail, setShowStatsDetail] = useState(false);
  const [copiedId, setCopiedId] = useState<string>();
  const [seenModels, setSeenModels] = useState<string[]>([]);
  const [seenWireModels, setSeenWireModels] = useState<string[]>([]);

  // URL -> State sync (external navigation / browser back-forward)
  useEffect(() => {
    if (!isCurrentPage) return;
    if (searchStr === lastSearchRef.current) return;
    lastSearchRef.current = searchStr;
    const parsed = parseInitialStateFromSearch(searchStr);
    const urlKey = canonicalSearchKey(buildCanonicalObservationsSearch({
      byAttempt: parsed.byAttempt,
      timeMode: parsed.timeMode,
      customSince: parsed.timeMode === "custom" ? parsed.filters.since : "",
      customUntil: parsed.timeMode === "custom" ? parsed.filters.until : "",
      onlyInFlight: parsed.onlyInFlight,
      caller_id: parsed.filters.caller_id,
      reasoning_effort: parsed.filters.reasoning_effort,
      outcome: parsed.filters.outcome,
      request_profile_id: parsed.filters.request_profile_id,
      operation: parsed.filters.operation,
      model: parsed.filters.model,
      upstream_id: parsed.filters.upstream_id,
      credential_id: parsed.filters.credential_id,
      wire_model: parsed.filters.wire_model,
    }));
    if (internalSyncKeyRef.current === urlKey) {
      internalSyncKeyRef.current = null;
      return;
    }
    internalSyncKeyRef.current = null;
    skipStateToUrlOnceRef.current = true;
    setDraft(parsed.filters);
    setFilters(parsed.filters);
    setTimeMode(parsed.timeMode);
    setAppliedTimeMode(parsed.timeMode);
    setByAttempt(parsed.byAttempt);
    setShowTimeDetails(parsed.showTimeDetails);
    setOnlyInFlight(parsed.onlyInFlight);
    setSelection(undefined);
    setRequestCursors([undefined]);
    setAttemptCursors([undefined]);
  }, [isCurrentPage, searchStr]);

  const drawerHeadingRef = useRef<HTMLHeadingElement>(null);
  const pendingFocusDrawer = useRef(false);

  const requestPage = requestCursors.length;
  const attemptPage = attemptCursors.length;
  const requestCursor = requestCursors[requestCursors.length - 1];
  const attemptCursor = attemptCursors[attemptCursors.length - 1];
  const isFirstPage = byAttempt ? attemptPage === 1 : requestPage === 1;
  const activePresetDurationMs = presetDurationMs(appliedTimeMode);

  const gatewayKeysQuery = useQuery(listQuery<GatewayKey>("/gateway-keys"));
  const upstreamsQuery = useQuery({
    ...listQuery<Upstream>("/upstreams"),
    enabled: byAttempt || Boolean(filters.upstream_id.trim() || draft.upstream_id.trim()),
  });
  const credentialsQuery = useQuery({
    ...listQuery<Credential>("/credentials"),
    enabled: byAttempt || Boolean(filters.credential_id.trim() || draft.credential_id.trim()),
  });
  const profilesQuery = useQuery({
    ...listQuery<Item>("/request-profiles"),
    enabled: !byAttempt || Boolean(filters.request_profile_id.trim() || draft.request_profile_id.trim()),
  });
  const publicModelsQuery = useQuery({
    ...listQuery<PublicModelSummary>("/models"),
    enabled: !byAttempt,
    retry: false,
  });

  const keyMap = useMemo(() => new Map((gatewayKeysQuery.data ?? []).map((k) => [k.id, k])), [gatewayKeysQuery.data]);
  const upstreamMap = useMemo(() => new Map((upstreamsQuery.data ?? []).map((u) => [u.id, u])), [upstreamsQuery.data]);
  const credentialMap = useMemo(() => new Map((credentialsQuery.data ?? []).map((c) => [c.id, c])), [credentialsQuery.data]);
  const profileMap = useMemo(() => new Map((profilesQuery.data ?? []).map((p) => [p.id, p])), [profilesQuery.data]);

  // Upstream -> Credential cascading dropdown options
  const filteredCredentials = useMemo(() => {
    const all = credentialsQuery.data ?? [];
    const uid = draft.upstream_id.trim();
    if (!uid) return all;
    return all.filter((c) => c.upstream_id === uid);
  }, [credentialsQuery.data, draft.upstream_id]);

  // State -> URL bidirectional sync (non-default params only; preset mode omits since/until so 15s sliding window never jitters URL)
  const effectiveCustomSince = appliedTimeMode === "custom" ? filters.since : "";
  const effectiveCustomUntil = appliedTimeMode === "custom" ? filters.until : "";
  const appliedTimeOrderError = hasInvalidTimeOrder(effectiveCustomSince, effectiveCustomUntil);
  const desiredSearch = useMemo(
    () =>
      buildCanonicalObservationsSearch({
        byAttempt,
        timeMode: appliedTimeMode,
        customSince: effectiveCustomSince,
        customUntil: effectiveCustomUntil,
        onlyInFlight,
        caller_id: filters.caller_id,
        reasoning_effort: filters.reasoning_effort,
        outcome: filters.outcome,
        request_profile_id: filters.request_profile_id,
        operation: filters.operation,
        model: filters.model,
        upstream_id: filters.upstream_id,
        credential_id: filters.credential_id,
        wire_model: filters.wire_model,
      }),
    [
      byAttempt,
      appliedTimeMode,
      effectiveCustomSince,
      effectiveCustomUntil,
      onlyInFlight,
      filters.caller_id,
      filters.reasoning_effort,
      filters.outcome,
      filters.request_profile_id,
      filters.operation,
      filters.model,
      filters.upstream_id,
      filters.credential_id,
      filters.wire_model,
    ],
  );

  useEffect(() => {
    if (!isCurrentPage) return;
    if (skipStateToUrlOnceRef.current) {
      skipStateToUrlOnceRef.current = false;
      return;
    }
    if (appliedTimeOrderError) return;
    if (appliedTimeMode === "custom" && !toISOOrEmpty(effectiveCustomSince) && !toISOOrEmpty(effectiveCustomUntil)) return;
    const nextKey = canonicalSearchKey(desiredSearch);
    const currentParsed = parseInitialStateFromSearch(searchStr);
    const currentKey = canonicalSearchKey(buildCanonicalObservationsSearch({
      byAttempt: currentParsed.byAttempt,
      timeMode: currentParsed.timeMode,
      customSince: currentParsed.timeMode === "custom" ? currentParsed.filters.since : "",
      customUntil: currentParsed.timeMode === "custom" ? currentParsed.filters.until : "",
      onlyInFlight: currentParsed.onlyInFlight,
      caller_id: currentParsed.filters.caller_id,
      reasoning_effort: currentParsed.filters.reasoning_effort,
      outcome: currentParsed.filters.outcome,
      request_profile_id: currentParsed.filters.request_profile_id,
      operation: currentParsed.filters.operation,
      model: currentParsed.filters.model,
      upstream_id: currentParsed.filters.upstream_id,
      credential_id: currentParsed.filters.credential_id,
      wire_model: currentParsed.filters.wire_model,
    }));
    const urlParams = new URLSearchParams(searchStr.startsWith("?") ? searchStr.slice(1) : searchStr);
    const hasQuotedNumericId = Array.from(OBSERVATION_NUMERIC_SEARCH_KEYS).some((k) => {
      const raw = urlParams.get(k);
      return Boolean(raw && raw.startsWith("\"") && raw.endsWith("\"") && POSITIVE_INT_RE.test(raw.slice(1, -1)));
    });
    if (nextKey === currentKey && !hasQuotedNumericId) return;
    internalSyncKeyRef.current = nextKey;
    void navigate({
      to: "/$category",
      params: { category: "observations" },
      search: buildRouterSearchParams(desiredSearch, OBSERVATION_NUMERIC_SEARCH_KEYS) as never,
      replace: true,
      resetScroll: false,
    });
  }, [
    isCurrentPage,
    desiredSearch,
    searchStr,
    appliedTimeOrderError,
    appliedTimeMode,
    effectiveCustomSince,
    effectiveCustomUntil,
    navigate,
  ]);

  const pollInterval = autoRefresh && isFirstPage ? 3000 : false;

  const query = useQuery({
    queryKey: ["observations", filters, requestCursor],
    enabled: !byAttempt,
    refetchInterval: pollInterval,
    queryFn: ({ signal }) =>
      api<{ items: Observation[]; next_cursor?: string; coverage?: unknown }>(
        "/observations?" + queryFilter(filters, false, requestCursor),
        { signal },
      ),
  });

  const attempts = useQuery({
    queryKey: ["observation-attempts", filters, attemptCursor],
    enabled: byAttempt,
    refetchInterval: pollInterval,
    queryFn: ({ signal }) =>
      api<{ items: Attempt[]; next_cursor?: string; coverage?: unknown }>(
        "/observations/attempts?" + queryFilter(filters, true, attemptCursor),
        { signal },
      ),
  });

  const inFlightQuery = useQuery({
    ...runtimeInFlightQuery({
      caller_id: filters.caller_id,
      upstream_id: byAttempt ? filters.upstream_id : undefined,
      credential_id: byAttempt ? filters.credential_id : undefined,
      wire_model: byAttempt ? filters.wire_model : undefined,
    }),
    refetchInterval: pollInterval,
  });

  const statsQuery = useQuery({
    queryKey: ["observation-stats", filters, byAttempt, byAttempt ? (showBreakdown ? groupBy : "") : statsView],
    refetchInterval: pollInterval,
    queryFn: ({ signal }) => {
      if (!byAttempt) {
        return api<ObservationStatsResponse>(
          `/observations/stats?view=${statsView}&${queryFilter(filters, false)}`,
          { signal },
        );
      }
      if (!showBreakdown) {
        return api<ObservationStatsResponse>(
          `/observations/attempts/stats?${queryFilter(filters, true)}`,
          { signal },
        );
      }
      return api<ObservationStatsResponse>(
        `/observations/attempts/stats?group_by=${encodeURIComponent(groupBy)}&${queryFilter(filters, true)}`,
        { signal },
      );
    },
  });

  useEffect(() => {
    if (!autoRefresh || !isFirstPage || activePresetDurationMs <= 0) return;
    const id = window.setInterval(() => {
      const nextSince = toLocalDateTimeInput(new Date(Date.now() - activePresetDurationMs));
      setFilters((prev) => (prev.since === nextSince && prev.until === "" ? prev : { ...prev, since: nextSince, until: "" }));
      setDraft((prev) => {
        if (timeMode !== appliedTimeMode) return prev;
        return prev.since === nextSince && prev.until === "" ? prev : { ...prev, since: nextSince, until: "" };
      });
    }, 15_000);
    return () => window.clearInterval(id);
  }, [autoRefresh, isFirstPage, activePresetDurationMs, timeMode, appliedTimeMode]);

  const items = query.data?.items ?? [];
  const attemptItems = attempts.data?.items ?? [];
  const rawInFlightItems = inFlightQuery.data?.items ?? [];

  // Harvest model & wire_model suggestions for filter datalists across the session
  useEffect(() => {
    const reqCandidates: string[] = [];
    const wireCandidates: string[] = [];

    for (const m of publicModelsQuery.data ?? []) {
      const name = m.request_name?.trim();
      if (name) reqCandidates.push(name);
    }
    for (const item of query.data?.items ?? []) {
      const reqModel = item.model?.trim();
      if (reqModel) reqCandidates.push(reqModel);
      for (const a of item.attempts ?? []) {
        const wm = a.wire_model?.trim();
        if (wm) wireCandidates.push(wm);
      }
    }
    for (const item of attempts.data?.items ?? []) {
      const wm = item.wire_model?.trim();
      if (wm) wireCandidates.push(wm);
    }
    for (const live of inFlightQuery.data?.items ?? []) {
      const reqModel = live.model?.trim();
      if (reqModel) reqCandidates.push(reqModel);
      const curWm = live.current_attempt?.wire_model?.trim();
      if (curWm) wireCandidates.push(curWm);
      for (const completed of live.completed_attempts ?? []) {
        const wm = completed.wire_model?.trim();
        if (wm) wireCandidates.push(wm);
      }
    }
    const breakdown = statsQuery.data?.breakdown;
    if (breakdown?.group_by === "wire_model") {
      for (const row of breakdown.items) {
        const key = row.key?.trim();
        if (key) wireCandidates.push(key);
      }
    }
    if (filters.model.trim()) reqCandidates.push(filters.model.trim());
    if (filters.wire_model.trim()) wireCandidates.push(filters.wire_model.trim());

    if (reqCandidates.length > 0) {
      setSeenModels((prev) => {
        const next = new Set(prev);
        let changed = false;
        for (const m of reqCandidates) {
          if (!next.has(m)) {
            next.add(m);
            changed = true;
          }
        }
        return changed ? Array.from(next).sort() : prev;
      });
    }
    if (wireCandidates.length > 0) {
      setSeenWireModels((prev) => {
        const next = new Set(prev);
        let changed = false;
        for (const m of wireCandidates) {
          if (!next.has(m)) {
            next.add(m);
            changed = true;
          }
        }
        return changed ? Array.from(next).sort() : prev;
      });
    }
  }, [
    publicModelsQuery.data,
    query.data,
    attempts.data,
    inFlightQuery.data,
    statsQuery.data?.breakdown,
    filters.model,
    filters.wire_model,
  ]);

  const savedRequestIds = new Set(items.map((item) => item.id));
  const reasoningEffortFilter = filters.reasoning_effort.trim();
  const modelFilter = filters.model.trim();
  const wireModelFilter = filters.wire_model.trim();
  const upstreamFilter = filters.upstream_id.trim();
  const credentialFilter = filters.credential_id.trim();
  const requestProfileFilter = filters.request_profile_id.trim();
  const operationFilter = filters.operation.trim();
  const outcomeFilter = filters.outcome.trim();
  const liveInFlightRequests = rawInFlightItems.filter((item) => {
    if (savedRequestIds.has(item.id)) return false;
    if (outcomeFilter) return false;
    if (modelFilter && (item.model ?? "").trim() !== modelFilter) return false;
    if (requestProfileFilter && String(item.request_profile_id ?? "") !== requestProfileFilter) return false;
    if (operationFilter && (item.operation ?? "").trim() !== operationFilter) return false;
    if (reasoningEffortFilter && (item.reasoning_effort ?? item.current_attempt?.reasoning_effort ?? "").trim() !== reasoningEffortFilter) {
      return false;
    }
    return true;
  });
  const inFlightRequestCount = inFlightQuery.data?.truncated
    ? Math.max(liveInFlightRequests.length, inFlightQuery.data.total)
    : liveInFlightRequests.length;

  const requestRows: RequestListRow[] = onlyInFlight
    ? liveInFlightRequests.map((item) => ({ kind: "inflight" as const, item }))
    : requestPage === 1
      ? [
          ...items.map((item) => ({ kind: "saved" as const, item })),
          ...liveInFlightRequests
            .filter((item) => isWithinTimeRange(item.started_at, filters.since, filters.until))
            .map((item) => ({ kind: "inflight" as const, item })),
        ].sort((a, b) => compareTimestampDesc(a.item.started_at, b.item.started_at, a.item.id, b.item.id))
      : items.map((item) => ({ kind: "saved" as const, item }));
  const visibleInFlightRequests = requestRows.reduce((acc, row) => acc + (row.kind === "inflight" ? 1 : 0), 0);

  const savedAttemptKeys = new Set(attemptItems.map((item) => `${item.request_id ?? ""}/${item.ordinal ?? ""}`));
  const seenLiveAttemptKeys = new Set<string>();
  const liveInFlightAttemptRows: Extract<AttemptListRow, { kind: "inflight_active" | "inflight_completed" }>[] = [];
  for (const req of rawInFlightItems) {
    if (req.current_attempt) {
      const key = `${req.id}/${req.current_attempt.ordinal}`;
      if (!savedAttemptKeys.has(key) && !seenLiveAttemptKeys.has(key) && matchesAttemptFilters(req.current_attempt, filters, req.reasoning_effort)) {
        seenLiveAttemptKeys.add(key);
        liveInFlightAttemptRows.push({ kind: "inflight_active", request: req, attempt: req.current_attempt });
      }
    }
    for (const completed of req.completed_attempts ?? []) {
      const key = `${req.id}/${completed.ordinal}`;
      if (!savedAttemptKeys.has(key) && !seenLiveAttemptKeys.has(key) && matchesAttemptFilters(completed, filters, req.reasoning_effort)) {
        seenLiveAttemptKeys.add(key);
        liveInFlightAttemptRows.push({ kind: "inflight_completed", request: req, attempt: completed });
      }
    }
  }
  const inFlightAttemptCount = liveInFlightAttemptRows.length;

  const attemptRows: AttemptListRow[] = onlyInFlight
    ? [...liveInFlightAttemptRows].sort((a, b) =>
        compareTimestampDesc(
          a.attempt.started_at,
          b.attempt.started_at,
          `${a.request.id}/${String(a.attempt.ordinal).padStart(4, "0")}`,
          `${b.request.id}/${String(b.attempt.ordinal).padStart(4, "0")}`,
        ),
      )
    : attemptPage === 1
      ? [
          ...attemptItems.map((item) => ({ kind: "saved" as const, item })),
          ...liveInFlightAttemptRows.filter((row) => isWithinTimeRange(row.attempt.started_at, filters.since, filters.until)),
        ].sort((a, b) => {
          const aTime = a.kind === "saved" ? a.item.started_at : a.attempt.started_at;
          const bTime = b.kind === "saved" ? b.item.started_at : b.attempt.started_at;
          const aKey = a.kind === "saved"
            ? `${a.item.request_id ?? ""}/${String(a.item.ordinal ?? 0).padStart(4, "0")}`
            : `${a.request.id}/${String(a.attempt.ordinal).padStart(4, "0")}`;
          const bKey = b.kind === "saved"
            ? `${b.item.request_id ?? ""}/${String(b.item.ordinal ?? 0).padStart(4, "0")}`
            : `${b.request.id}/${String(b.attempt.ordinal).padStart(4, "0")}`;
          return compareTimestampDesc(aTime, bTime, aKey, bKey);
        })
      : attemptItems.map((item) => ({ kind: "saved" as const, item }));
  const visibleInFlightAttempts = attemptRows.reduce((acc, row) => acc + (row.kind !== "saved" ? 1 : 0), 0);

  const selected = !byAttempt && selection ? items.find((item) => item.id === selection) : undefined;
  const selectedInFlight = !byAttempt && selection && !selected
    ? liveInFlightRequests.find((item) => item.id === selection)
    : undefined;
  const drawerOpen = Boolean(selected || selectedInFlight);
  const coverage = (statsQuery.data ?? (byAttempt ? attempts.data : query.data))?.coverage;
  const timeRangeError = hasInvalidTimeOrder(draft.since, draft.until) ? "开始时间不能晚于结束时间。" : undefined;

  useEffect(() => {
    if (!drawerOpen) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setSelection(undefined);
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [drawerOpen]);

  useEffect(() => {
    if (!drawerOpen || !pendingFocusDrawer.current) return;
    pendingFocusDrawer.current = false;
    drawerHeadingRef.current?.focus({ preventScroll: true });
  }, [drawerOpen]);

  function resetPagination() {
    setRequestCursors([undefined]);
    setAttemptCursors([undefined]);
  }

  function selectRequest(id: string) {
    pendingFocusDrawer.current = true;
    setSelection(id);
  }

  function switchMode(nextByAttempt: boolean) {
    if (nextByAttempt === byAttempt) return;
    const validSet = nextByAttempt ? validAttemptOutcomes : validRequestOutcomes;
    setSelection(undefined);
    resetPagination();
    setDraft((prev) => (prev.outcome && !validSet.has(prev.outcome) ? { ...prev, outcome: "" } : prev));
    setFilters((prev) => (prev.outcome && !validSet.has(prev.outcome) ? { ...prev, outcome: "" } : prev));
    setByAttempt(nextByAttempt);
  }

  function jumpToRequest(id: string, resetReqCursors = false) {
    setDraft((prev) => (prev.outcome && !validRequestOutcomes.has(prev.outcome) ? { ...prev, outcome: "" } : prev));
    setFilters((prev) => (prev.outcome && !validRequestOutcomes.has(prev.outcome) ? { ...prev, outcome: "" } : prev));
    setByAttempt(false);
    if (resetReqCursors) setRequestCursors([undefined]);
    selectRequest(id);
  }

  function copyRequestId(id: string) {
    if (typeof navigator !== "undefined" && navigator.clipboard) {
      void navigator.clipboard.writeText(id).then(
        () => {
          toast.success("已复制请求 ID #" + id, { dedupeKey: "clipboard-copy" });
          setCopiedId(id);
          window.setTimeout(() => {
            setCopiedId((prev) => (prev === id ? undefined : prev));
          }, 1500);
        },
        () => {
          toast.warn("浏览器禁止自动复制，请手动复制", { duration: 4000, dedupeKey: "clipboard-copy" });
        },
      );
    } else {
      toast.warn("浏览器禁止自动复制，请手动复制", { duration: 4000, dedupeKey: "clipboard-copy" });
    }
  }

  function applyDraftFilters() {
    if (timeRangeError) {
      setShowTimeDetails(true);
      return;
    }
    const normalized: Filters = { ...draft, limit: normalizeLimit(draft.limit) };
    setDraft(normalized);
    setAppliedTimeMode(timeMode);
    setSelection(undefined);
    resetPagination();
    setFilters(normalized);
  }

  function applyOutcome(nextOutcome: ObservationOutcomeFilter) {
    if (filters.outcome === nextOutcome && draft.outcome === nextOutcome) return;
    setDraft((prev) => ({ ...prev, outcome: nextOutcome }));
    setFilters((prev) => ({ ...prev, outcome: nextOutcome }));
    setSelection(undefined);
    resetPagination();
  }

  function applyTimePreset(preset: { key: TimePresetKey; durationMs: number }) {
    const nextFilters = createPresetFilters(preset.key, draft);
    setTimeMode(preset.key);
    setAppliedTimeMode(preset.key);
    setShowTimeDetails(false);
    setDraft(nextFilters);
    setSelection(undefined);
    resetPagination();
    setFilters(nextFilters);
  }

  function handlePageSizeChange(nextLimit: string) {
    const limit = normalizeLimit(nextLimit);
    setDraft((prev) => ({ ...prev, limit }));
    setFilters((prev) => ({ ...prev, limit }));
    setSelection(undefined);
    resetPagination();
  }

  function resetAllFilters() {
    const nextFilters = createPresetFilters(DEFAULT_TIME_PRESET, { limit: filters.limit });
    setTimeMode(DEFAULT_TIME_PRESET);
    setAppliedTimeMode(DEFAULT_TIME_PRESET);
    setShowTimeDetails(false);
    setDraft(nextFilters);
    setSelection(undefined);
    setOnlyInFlight(false);
    resetPagination();
    setFilters(nextFilters);
  }

  function removeActiveFilter(key: ActiveFilterChipKey) {
    if (key === "onlyInFlight") {
      setOnlyInFlight(false);
      setSelection(undefined);
      resetPagination();
      return;
    }
    setDraft((prev) => ({ ...prev, [key]: "" }));
    setFilters((prev) => ({ ...prev, [key]: "" }));
    setSelection(undefined);
    resetPagination();
  }

  function clearDimensionFilters(includeInFlight = false) {
    const cleared: Partial<Filters> = {
      caller_id: "",
      request_profile_id: "",
      operation: "",
      model: "",
      upstream_id: "",
      credential_id: "",
      wire_model: "",
      reasoning_effort: "",
    };
    setDraft((prev) => ({ ...prev, ...cleared }));
    setFilters((prev) => ({ ...prev, ...cleared }));
    if (includeInFlight) setOnlyInFlight(false);
    setSelection(undefined);
    resetPagination();
  }

  function toggleQuickFilter(
    key: "model" | "wire_model" | "reasoning_effort" | "upstream_id" | "credential_id",
    value: string,
  ) {
    const trimmed = value.trim();
    if (!trimmed) return;
    const nextValue = filters[key].trim() === trimmed ? "" : trimmed;
    const applyPatch = (prev: Filters): Filters => {
      if (key === "upstream_id") {
        let nextCred = prev.credential_id;
        if (nextValue && nextCred) {
          const cred = credentialMap.get(nextCred);
          if (cred && cred.upstream_id !== nextValue) {
            nextCred = "";
          }
        }
        return { ...prev, upstream_id: nextValue, credential_id: nextCred };
      }
      return { ...prev, [key]: nextValue };
    };
    setDraft(applyPatch);
    setFilters(applyPatch);
    setSelection(undefined);
    resetPagination();
  }

  function toggleAttemptOutcome(nextOutcome: AttemptOutcomeFilter) {
    const target: ObservationOutcomeFilter = filters.outcome === nextOutcome ? "" : nextOutcome;
    setDraft((prev) => ({ ...prev, outcome: target }));
    setFilters((prev) => ({ ...prev, outcome: target }));
    setSelection(undefined);
    resetPagination();
  }

  async function refresh() {
    if (isFirstPage && activePresetDurationMs > 0) {
      const nextSince = toLocalDateTimeInput(new Date(Date.now() - activePresetDurationMs));
      if (nextSince !== filters.since || filters.until !== "") {
        const nextFilters: Filters = { ...filters, since: nextSince, until: "" };
        setFilters(nextFilters);
        setDraft((prev) => (prev.since === filters.since && prev.until === filters.until ? { ...prev, since: nextSince, until: "" } : prev));
        await inFlightQuery.refetch();
        return;
      }
    }
    await Promise.all([
      byAttempt ? attempts.refetch() : query.refetch(),
      inFlightQuery.refetch(),
      statsQuery.refetch(),
    ]);
  }

  const activeStats = statsQuery.data?.stats;
  const availableGroups = activeStats?.groups ?? [];
  const activeSemantics: UsageSemantics | "" = availableGroups.length === 0
    ? ""
    : selectedSemantics && availableGroups.some((g) => g.semantics === selectedSemantics)
      ? selectedSemantics
      : availableGroups[0].semantics;
  const activeGroup = activeSemantics
    ? availableGroups.find((g) => g.semantics === activeSemantics)
    : undefined;
  const hasActiveCounters = Boolean(activeGroup?.counters && Object.keys(activeGroup.counters).length > 0);
  const activeMetrics: SemanticTokenMetrics | undefined = hasActiveCounters ? parseSemanticGroup(activeGroup) : undefined;
  const activeCachePctText = activeMetrics && activeMetrics.cacheRead > 0
    ? formatCacheRate(activeMetrics.cachePct)
    : undefined;

  const activeDimensionFilterCount = byAttempt
    ? [filters.upstream_id, filters.credential_id, filters.wire_model, filters.caller_id, filters.reasoning_effort]
        .filter((v) => v.trim() !== "").length
    : [filters.caller_id, filters.model, filters.request_profile_id, filters.operation, filters.reasoning_effort]
        .filter((v) => v.trim() !== "").length;

  const hasDraftDimensionChanges = byAttempt
    ? draft.upstream_id !== filters.upstream_id ||
      draft.credential_id !== filters.credential_id ||
      draft.wire_model !== filters.wire_model ||
      draft.caller_id !== filters.caller_id ||
      draft.reasoning_effort !== filters.reasoning_effort
    : draft.caller_id !== filters.caller_id ||
      draft.model !== filters.model ||
      draft.request_profile_id !== filters.request_profile_id ||
      draft.operation !== filters.operation ||
      draft.reasoning_effort !== filters.reasoning_effort;

  const hasAnyDraftDimension = byAttempt
    ? Boolean(
        draft.upstream_id.trim() ||
        draft.credential_id.trim() ||
        draft.wire_model.trim() ||
        draft.caller_id.trim() ||
        draft.reasoning_effort.trim(),
      )
    : Boolean(
        draft.caller_id.trim() ||
        draft.model.trim() ||
        draft.request_profile_id.trim() ||
        draft.operation.trim() ||
        draft.reasoning_effort.trim(),
      );

  const hasCustomTimeChanges =
    timeMode !== appliedTimeMode || draft.since !== filters.since || draft.until !== filters.until;

  const operationSelectOptions = useMemo<FilterSelectOption[]>(() => {
    const opts: FilterSelectOption[] = [{ value: "", label: "全部接口操作" }];
    if (draft.operation && !ALL_OPERATION_OPTIONS.some((op) => op.value === draft.operation)) {
      opts.push({ value: draft.operation, label: draft.operation });
    }
    for (const op of ALL_OPERATION_OPTIONS) {
      opts.push({ value: op.value, label: op.label, keywords: op.value });
    }
    return opts;
  }, [draft.operation]);

  const activeFilterChips = useMemo(() => {
    const entries: { key: ActiveFilterChipKey; label?: string; valueText: string }[] = [];

    if (!byAttempt) {
      if (filters.caller_id.trim()) {
        const id = filters.caller_id.trim();
        entries.push({ key: "caller_id", label: "网关 Key", valueText: formatReadableEntity(keyMap.get(id), id, "网关 Key") });
      }
      if (filters.model.trim()) {
        entries.push({ key: "model", label: "请求模型", valueText: filters.model.trim() });
      }
      if (filters.request_profile_id.trim()) {
        const id = filters.request_profile_id.trim();
        entries.push({
          key: "request_profile_id",
          label: "请求配置",
          valueText: formatReadableEntity(profileMap.get(id), id, "请求配置"),
        });
      }
      if (filters.operation.trim()) {
        entries.push({ key: "operation", label: "接口操作", valueText: formatOperationShort(filters.operation.trim()) });
      }
      if (filters.reasoning_effort.trim()) {
        entries.push({ key: "reasoning_effort", label: "推理等级", valueText: filters.reasoning_effort.trim() });
      }
    } else {
      if (filters.upstream_id.trim()) {
        const id = filters.upstream_id.trim();
        entries.push({
          key: "upstream_id",
          label: "上游接入",
          valueText: formatReadableEntity(upstreamMap.get(id), id, "上游"),
        });
      }
      if (filters.credential_id.trim()) {
        const id = filters.credential_id.trim();
        entries.push({
          key: "credential_id",
          label: "上游凭据",
          valueText: formatReadableEntity(credentialMap.get(id), id, "凭据"),
        });
      }
      if (filters.wire_model.trim()) {
        entries.push({ key: "wire_model", label: "出站模型", valueText: filters.wire_model.trim() });
      }
      if (filters.caller_id.trim()) {
        const id = filters.caller_id.trim();
        entries.push({ key: "caller_id", label: "网关 Key", valueText: formatReadableEntity(keyMap.get(id), id, "网关 Key") });
      }
      if (filters.reasoning_effort.trim()) {
        entries.push({ key: "reasoning_effort", label: "推理等级", valueText: filters.reasoning_effort.trim() });
      }
    }

    if (onlyInFlight) {
      entries.push({ key: "onlyInFlight", valueText: "仅看进行中" });
    }
    return entries;
  }, [byAttempt, filters, onlyInFlight, keyMap, upstreamMap, credentialMap, profileMap]);

  const isAnalyticsPreset = appliedTimeMode === "1h" || appliedTimeMode === "24h" || appliedTimeMode === "7d";
  const analyticsSearch = buildRouterSearchParams({
    range: isAnalyticsPreset ? appliedTimeMode : undefined,
    since: appliedTimeMode === "custom" || appliedTimeMode === "15m" ? toISOOrEmpty(filters.since) : undefined,
    until: appliedTimeMode === "custom" || appliedTimeMode === "15m" ? toISOOrEmpty(filters.until) : undefined,
    caller_id: filters.caller_id,
    request_profile_id: !byAttempt ? filters.request_profile_id : undefined,
    operation: !byAttempt ? filters.operation : undefined,
    model: !byAttempt ? filters.model : undefined,
    reasoning_effort: filters.reasoning_effort,
    upstream_id: byAttempt ? filters.upstream_id : undefined,
    credential_id: byAttempt ? filters.credential_id : undefined,
    wire_model: byAttempt ? filters.wire_model : undefined,
  });

  return <>
    <PageHeader
      title="明细观测"
      description="按请求或上游尝试查看调用明细、进行中状态与错误诊断。"
      actions={<>
        <Link
          className="button button-quiet !text-xs"
          to="/$category"
          params={{ category: "analytics" }}
          search={analyticsSearch as never}
        >
          查看统计 <ArrowUpRight size={13} />
        </Link>
        <Link
          className="button button-quiet !text-xs"
          to="/$category"
          params={{ category: "settings" }}
          search={{ tab: "retention" } as never}
        >
          留存与清理 <ArrowUpRight size={13} />
        </Link>
        <Button
          variant={autoRefresh ? "default" : "outline"}
          aria-pressed={autoRefresh}
          title={autoRefresh ? "每 3 秒自动刷新列表与进行中状态，点击暂停" : "开启后每 3 秒自动刷新列表与进行中状态"}
          onClick={() => setAutoRefresh((prev) => !prev)}
        >
          <Activity size={14} className={autoRefresh ? "animate-pulse" : undefined} />
          {autoRefresh ? "自动刷新 3 秒" : "自动刷新"}
        </Button>
        <RefreshButton
          busy={(byAttempt ? attempts.isFetching : query.isFetching) || inFlightQuery.isFetching || statsQuery.isFetching}
          onClick={() => void refresh()}
        />
      </>}
    />

    <div className="section-stack">
      <CoverageBanner value={coverage} />

      {/* 筛选栏（置顶） */}
      <Panel>
        <div className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-3 p-4">
          {/* 第 1 行：时间预设 + 视角切换 + 维度筛选开关 */}
          <div className="flex flex-wrap items-center justify-between gap-2.5">
            <div className="catalog-controls" role="group" aria-label="快捷时间段">
              {timePresets.map((preset) => {
                const active = timeMode === preset.key;
                return (
                  <Button
                    key={preset.key}
                    variant="outline"
                    aria-pressed={active}
                    className={"!min-h-7.5 !px-2.5 !py-1 !text-xs" + (active ? " catalog-range-active" : "")}
                    onClick={() => applyTimePreset(preset)}
                  >
                    {preset.label}
                  </Button>
                );
              })}
              <Button
                variant="outline"
                aria-expanded={showTimeDetails || timeMode === "custom"}
                className={"!min-h-7.5 !px-2.5 !py-1 !text-xs" + (timeMode === "custom" ? " catalog-range-active" : "")}
                onClick={() => setShowTimeDetails((prev) => !prev)}
              >
                <CalendarClock size={13} />
                精确起止
              </Button>
            </div>

            <div className="flex flex-wrap items-center gap-2">
              <div className="view-switcher" role="group" aria-label="明细视角">
                <button
                  type="button"
                  data-active={!byAttempt}
                  aria-pressed={!byAttempt}
                  onClick={() => switchMode(false)}
                >
                  按请求
                </button>
                <button
                  type="button"
                  data-active={byAttempt}
                  aria-pressed={byAttempt}
                  onClick={() => switchMode(true)}
                >
                  按上游尝试
                </button>
              </div>

              <Button
                variant={showFilters || activeDimensionFilterCount > 0 ? "default" : "outline"}
                className="!min-h-7.5 !px-2.5 !py-1 !text-xs"
                aria-expanded={showFilters}
                onClick={() => setShowFilters((prev) => !prev)}
              >
                <Filter size={13} />
                维度筛选
                {activeDimensionFilterCount > 0 && (
                  <span className="mono-num ml-0.5 rounded-full bg-white/20 px-1.5 text-[11px]">
                    {activeDimensionFilterCount}
                  </span>
                )}
                {showFilters ? <ChevronUp size={13} /> : <ChevronDown size={13} />}
              </Button>
            </div>
          </div>

          {/* 第 2 行：轻量结果分段筛选（点击即生效） */}
          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border pt-2.5">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs font-medium text-muted-foreground">结果</span>
              {!byAttempt ? (
                <div className="view-switcher" role="group" aria-label="请求结果筛选">
                  {requestOutcomeOptions.map((opt) => {
                    const active = filters.outcome === opt.value;
                    return (
                      <button
                        key={opt.value || "__all__"}
                        type="button"
                        data-active={active}
                        aria-pressed={active}
                        onClick={() => applyOutcome(opt.value)}
                      >
                        {opt.label}
                      </button>
                    );
                  })}
                </div>
              ) : (
                <>
                  <div className="view-switcher" role="group" aria-label="上游尝试结果筛选">
                    {(
                      [
                        { key: "", label: "全部", active: filters.outcome === "" },
                        { key: "ok", label: "2xx 正常", active: filters.outcome === "ok" },
                        { key: "failed", label: "失败", active: isAttemptFailureOutcome(filters.outcome) },
                        { key: "canceled", label: "取消", active: filters.outcome === "canceled" },
                      ] as const
                    ).map((opt) => (
                      <button
                        key={opt.key || "__all__"}
                        type="button"
                        data-active={opt.active}
                        aria-pressed={opt.active}
                        onClick={() => applyOutcome(opt.key)}
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>

                  {isAttemptFailureOutcome(filters.outcome) && (
                    <div className="outcome-subfilters" role="group" aria-label="失败细分筛选">
                      <span className="text-border" aria-hidden="true">|</span>
                      {attemptFailureSubOptions.map((sub) => {
                        const active = filters.outcome === sub.value;
                        return (
                          <button
                            key={sub.value}
                            type="button"
                            className="outcome-subpill"
                            data-active={active || undefined}
                            aria-pressed={active}
                            onClick={() => applyOutcome(sub.value)}
                          >
                            {sub.label}
                          </button>
                        );
                      })}
                    </div>
                  )}
                </>
              )}
            </div>

            {(hasActiveFilter(draft, timeMode, byAttempt) || hasActiveFilter(filters, appliedTimeMode, byAttempt) || onlyInFlight) && (
              <Button variant="quiet" className="!min-h-7 !px-2 !py-0.5 !text-xs" onClick={resetAllFilters}>
                <RotateCcw size={12} />重置全部
              </Button>
            )}
          </div>

          {/* 自定义精确起止时间 */}
          {(showTimeDetails || timeMode === "custom" || !!timeRangeError) && (
            <form
              className="grid grid-cols-1 items-end gap-3 rounded-[8px] border border-border bg-muted/35 p-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]"
              onSubmit={(event) => {
                event.preventDefault();
                applyDraftFilters();
              }}
            >
              <Field label="开始时间（本地）" error={timeRangeError}>
                <input
                  type="datetime-local"
                  step="1"
                  value={draft.since}
                  onChange={(event) => {
                    const since = event.target.value;
                    setTimeMode(since || draft.until ? "custom" : "all");
                    setDraft({ ...draft, since });
                  }}
                />
              </Field>
              <Field label="结束时间（本地）">
                <input
                  type="datetime-local"
                  step="1"
                  value={draft.until}
                  onChange={(event) => {
                    const until = event.target.value;
                    setTimeMode(draft.since || until ? "custom" : "all");
                    setDraft({ ...draft, until });
                  }}
                />
              </Field>
              <div className="form-actions">
                <Button type="submit" disabled={Boolean(timeRangeError) || !hasCustomTimeChanges}>
                  应用时间
                </Button>
              </div>
            </form>
          )}

          {/* 可展开维度筛选 */}
          {showFilters && (
            <form
              className="grid gap-3 rounded-[8px] border border-border bg-muted/25 p-3.5"
              onSubmit={(event) => {
                event.preventDefault();
                applyDraftFilters();
              }}
            >
              <div className="grid grid-cols-1 items-end gap-3 sm:grid-cols-2 lg:grid-cols-3">
                {!byAttempt && (
                  <>
                    <ResourceIdFilter
                      label="网关 Key"
                      allLabel="全部网关 Key"
                      manualOptionLabel="按编号输入…"
                      manualPlaceholder="输入网关 Key 编号…"
                      items={gatewayKeysQuery.data}
                      isPending={gatewayKeysQuery.isPending}
                      formatOption={(key) => `${nameOf(key)}（#${key.id}）`}
                      value={draft.caller_id}
                      onChange={(caller_id) => setDraft({ ...draft, caller_id })}
                    />

                    <div className="field">
                      <span>请求模型</span>
                      <FilterCombobox
                        ariaLabel="请求模型"
                        mono
                        placeholder="选择或输入请求模型…"
                        suggestions={seenModels}
                        value={draft.model}
                        onChange={(model) => setDraft({ ...draft, model })}
                      />
                    </div>

                    <ResourceIdFilter
                      label="请求配置"
                      allLabel="全部请求配置"
                      manualOptionLabel="按编号输入…"
                      manualPlaceholder="输入请求配置编号…"
                      items={profilesQuery.data}
                      isPending={profilesQuery.isPending}
                      formatOption={(profile) => `${nameOf(profile)}（#${profile.id}）`}
                      value={draft.request_profile_id}
                      onChange={(request_profile_id) => setDraft({ ...draft, request_profile_id })}
                    />

                    <div className="field">
                      <span>接口操作</span>
                      <FilterSelect
                        ariaLabel="接口操作"
                        value={draft.operation}
                        options={operationSelectOptions}
                        searchable
                        searchPlaceholder="搜索协议或接口操作…"
                        emptyText="无匹配的接口操作"
                        onChange={(operation) => setDraft({ ...draft, operation })}
                      />
                    </div>
                  </>
                )}

                {byAttempt && (
                  <>
                    <ResourceIdFilter
                      label="上游接入"
                      allLabel="全部上游接入"
                      manualOptionLabel="按编号输入…"
                      manualPlaceholder="输入上游编号…"
                      items={upstreamsQuery.data}
                      isPending={upstreamsQuery.isPending}
                      formatOption={(upstream) => `${nameOf(upstream)}（#${upstream.id}）`}
                      value={draft.upstream_id}
                      onChange={(upstream_id) => {
                        setDraft((prev) => {
                          let nextCred = prev.credential_id;
                          if (upstream_id && nextCred) {
                            const cred = credentialMap.get(nextCred);
                            if (cred && cred.upstream_id !== upstream_id) {
                              nextCred = "";
                            }
                          }
                          return { ...prev, upstream_id, credential_id: nextCred };
                        });
                      }}
                    />

                    <ResourceIdFilter
                      label="上游凭据"
                      allLabel={draft.upstream_id.trim() ? "该上游全部凭据" : "全部上游凭据"}
                      manualOptionLabel="按编号输入…"
                      manualPlaceholder="输入凭据编号…"
                      items={filteredCredentials}
                      isPending={credentialsQuery.isPending}
                      formatOption={(cred) => `${nameOf(cred)}（#${cred.id}）`}
                      value={draft.credential_id}
                      onChange={(credential_id) => setDraft({ ...draft, credential_id })}
                    />

                    <div className="field">
                      <span>出站模型</span>
                      <FilterCombobox
                        ariaLabel="出站模型"
                        mono
                        placeholder="选择或输入上游模型 ID…"
                        suggestions={seenWireModels}
                        value={draft.wire_model}
                        onChange={(wire_model) => setDraft({ ...draft, wire_model })}
                      />
                    </div>

                    <ResourceIdFilter
                      label="网关 Key"
                      allLabel="全部网关 Key"
                      manualOptionLabel="按编号输入…"
                      manualPlaceholder="输入网关 Key 编号…"
                      items={gatewayKeysQuery.data}
                      isPending={gatewayKeysQuery.isPending}
                      formatOption={(key) => `${nameOf(key)}（#${key.id}）`}
                      value={draft.caller_id}
                      onChange={(caller_id) => setDraft({ ...draft, caller_id })}
                    />
                  </>
                )}

                <div className="field">
                  <span>推理等级</span>
                  <FilterCombobox
                    ariaLabel="推理等级"
                    mono
                    placeholder="如 low / medium / high…"
                    suggestions={REASONING_EFFORT_OPTIONS}
                    value={draft.reasoning_effort}
                    onChange={(reasoning_effort) => setDraft({ ...draft, reasoning_effort })}
                  />
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-xs text-muted-foreground">
                  {byAttempt
                    ? "提示：也可直接点击下方列表中的上游、凭据、出站模型或推理等级快速筛选。"
                    : "提示：也可直接点击下方列表中的请求模型或推理等级快速筛选。"}
                </span>
                <div className="form-actions">
                  <Button type="submit" disabled={!hasDraftDimensionChanges && activeDimensionFilterCount === 0}>
                    应用筛选
                  </Button>
                  {(activeDimensionFilterCount > 0 || hasAnyDraftDimension) && (
                    <Button variant="quiet" onClick={() => clearDimensionFilters(false)}>
                      <RotateCcw size={13} />清空条件
                    </Button>
                  )}
                </div>
              </div>
            </form>
          )}

          {/* 常驻活跃筛选 Chip 栏 */}
          {activeFilterChips.length > 0 && (
            <div
              className="flex flex-wrap items-center gap-1.5 border-t border-border pt-2.5"
              aria-label="已生效筛选条件"
            >
              <span className="mr-0.5 text-[11.5px] font-medium text-muted-foreground">已筛选：</span>
              {activeFilterChips.map((chip) => (
                <span key={chip.key} className="analytics-filter-chip">
                  {chip.label ? (
                    <span className="text-muted-foreground">{chip.label}：</span>
                  ) : (
                    <span
                      className="size-1.5 shrink-0 rounded-full"
                      style={{ background: "var(--brand)" }}
                      aria-hidden="true"
                    />
                  )}
                  <span className="max-w-[15rem] truncate font-medium text-foreground" title={chip.valueText}>
                    {chip.valueText}
                  </span>
                  <button
                    type="button"
                    className="analytics-filter-chip-remove"
                    aria-label={chip.label ? `移除筛选 ${chip.label}：${chip.valueText}` : `移除筛选 ${chip.valueText}`}
                    title={chip.label ? `移除「${chip.label}」筛选` : `取消「${chip.valueText}」`}
                    onClick={() => removeActiveFilter(chip.key)}
                  >
                    <X size={11} />
                  </button>
                </span>
              ))}
              <button
                type="button"
                className="ml-auto inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-xs text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                onClick={() => clearDimensionFilters(true)}
              >
                <RotateCcw size={11} />清空条件
              </button>
            </div>
          )}
        </div>
      </Panel>

      {/* 汇总条 */}
      <Panel>
        <div className="grid gap-3 p-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <span className="inline-flex items-center gap-1 text-[13px] font-semibold text-foreground">
                <span>{byAttempt ? "尝试汇总" : "请求汇总"}</span>
                <HelpTip text="基于当前筛选范围内的已保存明细精确计算；不同接口计费口径不同，不合并相加。" />
              </span>
              {!!activeStats?.unknown_start && (
                <Badge tone="neutral" dot={false}>开始时间未知 {formatCount(activeStats.unknown_start)} 项</Badge>
              )}
            </div>

            <div className="flex flex-wrap items-center gap-2">
              {!byAttempt && (
                <div className="view-switcher" role="group" aria-label="请求统计口径">
                  <button
                    type="button"
                    data-active={statsView === "delivery"}
                    aria-pressed={statsView === "delivery"}
                    onClick={() => setStatsView("delivery")}
                  >
                    实际交付尝试
                  </button>
                  <button
                    type="button"
                    data-active={statsView === "all"}
                    aria-pressed={statsView === "all"}
                    onClick={() => setStatsView("all")}
                  >
                    全部尝试
                  </button>
                </div>
              )}

              {availableGroups.length > 1 && (
                <div title="不同接口计费口径不同，不合并相加；可切换查看对应口径汇总。">
                  <FilterSelect
                    ariaLabel="统计口径"
                    compact
                    searchable={false}
                    minPopoverWidth={160}
                    className="w-[10.5rem]"
                    value={activeSemantics}
                    options={availableGroups.map((group) => ({
                      value: group.semantics,
                      label: usageSemanticsLabels[group.semantics] ?? group.semantics,
                    }))}
                    onChange={(next) => setSelectedSemantics(next as UsageSemantics)}
                  />
                </div>
              )}
              {availableGroups.length === 1 && (
                <span className="inline-flex items-center rounded-full border border-border bg-muted/40 px-2 py-0.5 text-[11.5px] text-foreground">
                  统计口径：{usageSemanticsLabels[availableGroups[0].semantics] ?? availableGroups[0].semantics}
                </span>
              )}

              {availableGroups.length > 0 && (
                <Button
                  variant="quiet"
                  className="!min-h-7 !px-2 !py-0.5 !text-xs"
                  aria-expanded={showStatsDetail}
                  onClick={() => setShowStatsDetail((prev) => !prev)}
                >
                  {showStatsDetail ? <>收起明细 <ChevronUp size={13} /></> : <>查看明细 <ChevronDown size={13} /></>}
                </Button>
              )}
            </div>
          </div>

          {statsQuery.isLoading && <Loading />}
          {statsQuery.error && <ErrorNotice error={statsQuery.error} reload={() => void statsQuery.refetch()} />}

          {activeStats && (
            <>
              <div className="grid grid-cols-2 gap-2.5 md:grid-cols-4">
                <MetricCard
                  size="compact"
                  label={byAttempt ? "已保存尝试" : "已保存请求"}
                  value={formatCount(activeStats.count)}
                  sub={activeStats.unclassified > 0 ? `含 ${formatCount(activeStats.unclassified)} 项待核实` : undefined}
                />
                <MetricCard
                  size="compact"
                  label="输入 Token"
                  value={activeMetrics ? formatCompactNumber(activeMetrics.totalInput) : "—"}
                  title={activeMetrics ? `输入 ${formatCount(activeMetrics.totalInput)} · 总计 ${formatCount(activeMetrics.total)}` : undefined}
                  sub={activeMetrics ? `总计 ${formatCompactNumber(activeMetrics.total)}` : undefined}
                />
                <MetricCard
                  size="compact"
                  label="输出 Token"
                  value={activeMetrics ? formatCompactNumber(activeMetrics.output) : "—"}
                  title={activeMetrics ? `输出 ${formatCount(activeMetrics.output)}${activeMetrics.reasoning > 0 ? ` · 含思考 ${formatCount(activeMetrics.reasoning)}` : ""}` : undefined}
                  sub={activeMetrics && activeMetrics.reasoning > 0 ? `含思考 ${formatCompactNumber(activeMetrics.reasoning)}` : undefined}
                />
                <MetricCard
                  size="compact"
                  label="缓存命中 Token"
                  value={activeMetrics && activeMetrics.cacheRead > 0 ? formatCompactNumber(activeMetrics.cacheRead) : "—"}
                  title={activeMetrics && activeMetrics.cacheRead > 0 ? `缓存命中 ${formatCount(activeMetrics.cacheRead)}（${activeCachePctText}）` : undefined}
                  sub={activeCachePctText ? (
                    <span className="font-medium" style={{ color: "var(--good-fg)" }}>
                      命中率 {activeCachePctText}
                    </span>
                  ) : undefined}
                />
              </div>

              {(activeStats.outcomes || activeStats.latency) && (
                <div className="flex flex-wrap items-center justify-between gap-2.5 border-t border-border pt-2.5 text-xs">
                  {activeStats.outcomes && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      {(() => {
                        const o = activeStats.outcomes;
                        const rate = formatSuccessRate(o);
                        const outcomeItems: {
                          outcome: AttemptOutcomeFilter;
                          label: string;
                          filterLabel: string;
                          tone: "good" | "warn" | "danger" | "neutral";
                          show: boolean;
                        }[] = [
                          {
                            outcome: "ok",
                            label: `2xx ${formatCount(o.success_2xx)}`,
                            filterLabel: "2xx 正常",
                            tone: o.success_2xx > 0 ? "good" : "neutral",
                            show: true,
                          },
                          {
                            outcome: "rate_limited",
                            label: `429 ${formatCount(o.rate_limited_429)}`,
                            filterLabel: "429 限流",
                            tone: "warn",
                            show: o.rate_limited_429 > 0 || filters.outcome === "rate_limited",
                          },
                          {
                            outcome: "client_error",
                            label: `4xx ${formatCount(o.client_4xx)}`,
                            filterLabel: "其他 4xx",
                            tone: "warn",
                            show: o.client_4xx > 0 || filters.outcome === "client_error",
                          },
                          {
                            outcome: "server_or_transport_error",
                            label: `5xx/传输 ${formatCount(o.server_or_transport)}`,
                            filterLabel: "5xx/传输",
                            tone: "danger",
                            show: o.server_or_transport > 0 || filters.outcome === "server_or_transport_error",
                          },
                          {
                            outcome: "canceled",
                            label: `取消 ${formatCount(o.canceled)}`,
                            filterLabel: "客户端取消",
                            tone: "neutral",
                            show: o.canceled > 0 || filters.outcome === "canceled",
                          },
                        ];
                        return <>
                          {rate && <Badge tone="good" dot={false} className="mono-num">成功率 {rate}</Badge>}
                          {outcomeItems.filter((item) => item.show).map((item) => {
                            if (!byAttempt) {
                              return (
                                <Badge key={item.outcome} tone={item.tone} dot={false} className="mono-num">
                                  {item.label}
                                </Badge>
                              );
                            }
                            const isActive = filters.outcome === item.outcome;
                            return (
                              <button
                                key={item.outcome}
                                type="button"
                                aria-pressed={isActive}
                                title={
                                  isActive
                                    ? `已按「${item.filterLabel}」筛选，点击取消`
                                    : `点击按「${item.filterLabel}」筛选尝试`
                                }
                                onClick={() => toggleAttemptOutcome(item.outcome)}
                                className={
                                  `badge badge-${item.tone} mono-num cursor-pointer transition-all hover:brightness-95 dark:hover:brightness-110` +
                                  (isActive ? " !border-primary ring-2 ring-primary/35 shadow-2xs" : "")
                                }
                              >
                                {item.label}
                              </button>
                            );
                          })}
                        </>;
                      })()}
                    </div>
                  )}
                  {activeStats.latency && (
                    <div className="mono-num flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
                      <span>耗时 P50 / P95</span>
                      <span>
                        TTFB <strong className="text-foreground">{formatDurationMs(activeStats.latency.ttfb_p50_ms)}</strong>
                        {" / "}{formatDurationMs(activeStats.latency.ttfb_p95_ms)}
                      </span>
                      <span>
                        TTFT <strong className="text-foreground">{formatDurationMs(activeStats.latency.ttft_p50_ms)}</strong>
                        {" / "}{formatDurationMs(activeStats.latency.ttft_p95_ms)}
                      </span>
                      <span>
                        总耗时 <strong className="text-foreground">{formatDurationMs(activeStats.latency.duration_p50_ms)}</strong>
                        {" / "}{formatDurationMs(activeStats.latency.duration_p95_ms)}
                      </span>
                    </div>
                  )}
                </div>
              )}

              {showStatsDetail && availableGroups.length > 0 && (
                <div className="grid gap-3 border-t border-border pt-3">
                  {availableGroups.map((group) => (
                    <div className="grid gap-2" key={group.semantics}>
                      <h3 className="text-[12.5px] font-semibold text-muted-foreground">
                        {usageSemanticsLabels[group.semantics] ?? group.semantics}
                      </h3>
                      <CountTable counts={group.counters} />
                    </div>
                  ))}
                </div>
              )}
            </>
          )}
        </div>
      </Panel>

      {/* 可折叠上游尝试分组对比（仅按上游尝试视角） */}
      {byAttempt && (
        <Panel
          title="分组对比"
          description={showBreakdown
            ? "点击分组行可快速筛选下方列表，点击名称旁图标可前往配置页。"
            : "按上游、凭据、出站模型、网关 Key 或推理等级对比成功率、耗时与用量。"}
          className={showBreakdown ? undefined : "[&>.surface-heading]:border-b-0"}
          actions={
            <>
              {showBreakdown && (
                <div className="view-switcher" role="group" aria-label="分组维度">
                  {(
                    [
                      ["upstream", "按上游"],
                      ["credential", "按凭据"],
                      ["wire_model", "按出站模型"],
                      ["caller", "按网关 Key"],
                      ["reasoning_effort", "按推理等级"],
                    ] as const
                  ).map(([dim, label]) => (
                    <button
                      key={dim}
                      type="button"
                      data-active={groupBy === dim}
                      aria-pressed={groupBy === dim}
                      onClick={() => setGroupBy(dim)}
                    >
                      {label}
                    </button>
                  ))}
                </div>
              )}
              <Button
                variant="outline"
                className="!min-h-7.5 !px-2.5 !py-1 !text-xs"
                aria-expanded={showBreakdown}
                onClick={() => setShowBreakdown((prev) => !prev)}
              >
                {showBreakdown ? <>收起对比 <ChevronUp size={13} /></> : <>展开对比 <ChevronDown size={13} /></>}
              </Button>
            </>
          }
        >
          {showBreakdown ? (
            <>
              {statsQuery.isLoading && <Loading />}
              {statsQuery.error && (
                <div className="p-4">
                  <ErrorNotice error={statsQuery.error} reload={() => void statsQuery.refetch()} />
                </div>
              )}
              {statsQuery.data && !statsQuery.data.breakdown?.items.length && (
                <Empty>当前筛选条件下暂无可分组对比的尝试记录</Empty>
              )}
              {!!statsQuery.data?.breakdown?.items.length && (
                <div className="table-scroll">
                  <table className="data-table">
                    <thead>
                      <tr>
                        <th scope="col">分组对象</th>
                        <th scope="col" className="text-right">尝试次数</th>
                        <th scope="col">
                          <span className="inline-flex items-center gap-1">
                            <span>成功率与分布</span>
                            <HelpTip text="成功率 = 2xx 成功次数 ÷（总次数 - 客户端取消次数）。" />
                          </span>
                        </th>
                        <th scope="col">耗时 P50 / P95（TTFB · TTFT · 总耗时）</th>
                        <th scope="col">用量小计</th>
                      </tr>
                    </thead>
                    <tbody>
                      {statsQuery.data.breakdown.items.map((row) => {
                        const breakdownDim = statsQuery.data?.breakdown?.group_by ?? groupBy;
                        const rate = formatSuccessRate(row.outcomes);
                        const rowGroup = row.groups.find((g) => g.semantics === activeSemantics) ?? row.groups[0];
                        const hasRowCounters = Boolean(rowGroup?.counters && Object.keys(rowGroup.counters).length > 0);
                        const rowMetrics = hasRowCounters ? parseSemanticGroup(rowGroup) : undefined;
                        const extraGroupCount = Math.max(0, row.groups.length - 1);
                        const extraGroupTooltip = row.groups.length > 1
                          ? `含 ${row.groups.length} 种统计口径：${row.groups.map((g) => usageSemanticsLabels[g.semantics] ?? g.semantics).join("、")}（仅展示当前口径，不同接口不合并相加）`
                          : rowGroup
                            ? `统计口径：${usageSemanticsLabels[rowGroup.semantics] ?? rowGroup.semantics}`
                            : undefined;
                        const canDrillDown = Boolean(row.key);
                        const focusedValue =
                          breakdownDim === "upstream" ? upstreamFilter
                            : breakdownDim === "credential" ? credentialFilter
                              : breakdownDim === "wire_model" ? wireModelFilter
                                : breakdownDim === "caller" ? filters.caller_id.trim()
                                  : reasoningEffortFilter;
                        const isFocused = Boolean(row.key && focusedValue === row.key);
                        const applyDrillDown = () => {
                          if (!row.key) return;
                          const nextValue = isFocused ? "" : row.key;
                          const applyPatch = (prev: Filters): Filters => {
                            if (breakdownDim === "upstream") {
                              let nextCred = prev.credential_id;
                              if (nextValue && nextCred) {
                                const cred = credentialMap.get(nextCred);
                                if (cred && cred.upstream_id !== nextValue) {
                                  nextCred = "";
                                }
                              }
                              return { ...prev, upstream_id: nextValue, credential_id: nextCred };
                            }
                            if (breakdownDim === "credential") return { ...prev, credential_id: nextValue };
                            if (breakdownDim === "wire_model") return { ...prev, wire_model: nextValue };
                            if (breakdownDim === "caller") return { ...prev, caller_id: nextValue };
                            return { ...prev, reasoning_effort: nextValue };
                          };
                          setDraft(applyPatch);
                          setFilters(applyPatch);
                          setSelection(undefined);
                          resetPagination();
                        };
                        const renderBreakdownObject = () => {
                          if (!row.key) {
                            return (
                              <span className="text-xs text-muted-foreground">
                                {breakdownDim === "reasoning_effort" ? "未指定" : "未归类"}
                              </span>
                            );
                          }
                          if (breakdownDim === "upstream" || breakdownDim === "credential" || breakdownDim === "caller") {
                            const entity =
                              breakdownDim === "upstream"
                                ? upstreamMap.get(row.key)
                                : breakdownDim === "credential"
                                  ? credentialMap.get(row.key)
                                  : keyMap.get(row.key);
                            const fallbackLabel =
                              breakdownDim === "upstream" ? "上游" : breakdownDim === "credential" ? "凭据" : "网关 Key";
                            const displayName = entity?.display_name?.trim() || fallbackLabel;
                            const linkCategory =
                              breakdownDim === "upstream"
                                ? "upstreams"
                                : breakdownDim === "credential"
                                  ? "credentials"
                                  : "gateway-keys";
                            return (
                              <>
                                <span className="inline-flex items-center gap-1.5">
                                  <span className="font-medium text-foreground">{displayName}</span>
                                  <IdPill id={row.key} />
                                </span>
                                <Link
                                  to="/$category/$id"
                                  params={{ category: linkCategory, id: row.key }}
                                  className="inline-flex size-5 items-center justify-center rounded text-muted-foreground transition-colors hover:bg-muted hover:text-primary"
                                  title={`前往配置页查看 ${displayName}（#${row.key}）`}
                                  aria-label={`前往配置页查看 ${displayName}（#${row.key}）`}
                                  onClick={(event) => event.stopPropagation()}
                                >
                                  <ArrowUpRight size={12} />
                                </Link>
                              </>
                            );
                          }
                          return <code className="text-xs font-medium text-foreground">{row.key}</code>;
                        };
                        return (
                          <tr
                            key={row.key || "__unclassified__"}
                            className={
                              (canDrillDown ? "cursor-pointer transition-colors " : "") +
                              (isFocused
                                ? "bg-primary/[0.06] hover:bg-primary/[0.10]"
                                : canDrillDown
                                  ? "hover:bg-muted/50"
                                  : "")
                            }
                            title={canDrillDown ? (isFocused ? "点击取消按此项筛选" : "点击按此项筛选尝试") : undefined}
                            onClick={canDrillDown ? applyDrillDown : undefined}
                          >
                            <td>
                              <div className="flex flex-wrap items-center gap-1.5">
                                {renderBreakdownObject()}
                                {isFocused && (
                                  <Badge tone="good" dot={false} className="!px-1.5 !py-0 !text-[10.5px]">
                                    已聚焦
                                  </Badge>
                                )}
                              </div>
                            </td>
                            <td className="mono-num text-right font-semibold">{formatCount(row.count)}</td>
                            <td>
                              <div className="flex flex-wrap items-center gap-1.5 text-xs">
                                <span className="mono-num font-semibold text-foreground">{rate ?? "—"}</span>
                                <span className="mono-num text-muted-foreground">
                                  2xx：{formatCount(row.outcomes.success_2xx)}
                                  {row.outcomes.rate_limited_429 > 0 ? ` · 429：${formatCount(row.outcomes.rate_limited_429)}` : ""}
                                  {row.outcomes.client_4xx > 0 ? ` · 4xx：${formatCount(row.outcomes.client_4xx)}` : ""}
                                  {row.outcomes.server_or_transport > 0 ? ` · 5xx/传输：${formatCount(row.outcomes.server_or_transport)}` : ""}
                                  {row.outcomes.canceled > 0 ? ` · 取消：${formatCount(row.outcomes.canceled)}` : ""}
                                </span>
                              </div>
                            </td>
                            <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                              <div>
                                TTFB {formatDurationMs(row.latency.ttfb_p50_ms)}/{formatDurationMs(row.latency.ttfb_p95_ms)}
                                {" · "}
                                TTFT {formatDurationMs(row.latency.ttft_p50_ms)}/{formatDurationMs(row.latency.ttft_p95_ms)}
                              </div>
                              <div>
                                总 {formatDurationMs(row.latency.duration_p50_ms)}/{formatDurationMs(row.latency.duration_p95_ms)}
                              </div>
                            </td>
                            <td className="mono-num whitespace-nowrap text-xs" title={extraGroupTooltip}>
                              {rowMetrics ? (
                                <span className="inline-flex flex-wrap items-center gap-1">
                                  <strong className="text-foreground">{formatCompactNumber(rowMetrics.total)}</strong>
                                  <span
                                    className="text-muted-foreground"
                                    title={`输入 ${formatCount(rowMetrics.totalInput)} · 输出 ${formatCount(rowMetrics.output)}`}
                                  >
                                    （入 {formatCompactNumber(rowMetrics.totalInput)} · 出 {formatCompactNumber(rowMetrics.output)}）
                                  </span>
                                  {extraGroupCount > 0 && (
                                    <span
                                      className="rounded bg-muted px-1 py-0.5 text-[10.5px] font-medium text-muted-foreground"
                                      title={extraGroupTooltip}
                                    >
                                      +{extraGroupCount} 种口径
                                    </span>
                                  )}
                                </span>
                              ) : (
                                <span className="text-muted-foreground">—</span>
                              )}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </>
          ) : null}
        </Panel>
      )}

      {!byAttempt && (
        <Panel
          title={onlyInFlight ? "进行中请求" : "请求列表"}
          actions={
            (inFlightRequestCount > 0 || onlyInFlight) ? (
              <button
                type="button"
                aria-pressed={onlyInFlight}
                onClick={() => setOnlyInFlight((prev) => !prev)}
                className="badge mono-num cursor-pointer transition-colors"
                style={onlyInFlight
                  ? { background: "var(--brand)", color: "var(--brand-fg)", borderColor: "var(--brand)" }
                  : { background: "var(--good-bg)", color: "var(--good-fg)", borderColor: "var(--good-border)" }}
                title={onlyInFlight ? "正在仅显示进行中请求，点击返回全部列表" : "点击仅查看进行中请求（不受时间范围与条数限制）"}
              >
                <span className="badge-dot animate-pulse" aria-hidden="true" />
                {onlyInFlight ? `仅看进行中 ${formatCount(inFlightRequestCount)}` : `进行中 ${formatCount(inFlightRequestCount)}`}
              </button>
            ) : undefined
          }
        >
          {!onlyInFlight && query.isLoading && <Loading />}
          {onlyInFlight && inFlightQuery.isLoading && <Loading />}
          {!onlyInFlight && query.error && (
            <div className="p-4">
              <ErrorNotice error={query.error} reload={() => void refresh()} />
            </div>
          )}
          {onlyInFlight && inFlightQuery.error && (
            <div className="p-4">
              <ErrorNotice error={inFlightQuery.error} reload={() => void refresh()} />
            </div>
          )}
          {(visibleInFlightRequests > 0 || (!onlyInFlight && Boolean(inFlightQuery.error))) && (
            <div className="table-toolbar">
              <span className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
                {visibleInFlightRequests > 0 && (
                  <span>
                    含 <strong className="mono-num text-foreground">{formatCount(visibleInFlightRequests)}</strong> 条进行中请求，完成后计入统计
                    {inFlightQuery.data?.truncated
                      ? `；仅显示前 ${formatCount(inFlightQuery.data.items.length)} 条（共 ${formatCount(inFlightQuery.data.total)} 条）`
                      : ""}
                  </span>
                )}
                {!onlyInFlight && inFlightQuery.error && (
                  <span style={{ color: "var(--warn-fg)" }}>
                    {visibleInFlightRequests > 0 ? "· " : ""}实时状态获取失败，仅展示已保存记录
                  </span>
                )}
              </span>
            </div>
          )}
          {onlyInFlight && inFlightQuery.data && !requestRows.length && (
            <Empty>
              <div className="grid justify-items-center gap-2.5">
                <span>当前无符合条件的进行中请求</span>
                <Button variant="outline" onClick={() => setOnlyInFlight(false)}>
                  返回全部请求
                </Button>
              </div>
            </Empty>
          )}
          {!onlyInFlight && query.data && !requestRows.length && (
            <Empty>
              <div className="grid justify-items-center gap-2.5">
                <span>暂无符合条件的请求记录</span>
                {hasActiveFilter(filters, appliedTimeMode, false) && (
                  <Button variant="outline" onClick={resetAllFilters}>
                    <RotateCcw size={13} />重置筛选
                  </Button>
                )}
              </div>
            </Empty>
          )}
          {!!requestRows.length && (
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th scope="col">时间 / 请求</th>
                    <th scope="col">网关 Key</th>
                    <th scope="col">模型 / 操作</th>
                    <th scope="col">用量（Token）</th>
                    <th scope="col">耗时 / 速率</th>
                    <th scope="col" className="text-right">状态与尝试</th>
                  </tr>
                </thead>
                <tbody>
                  {requestRows.map((row) => {
                    if (row.kind === "inflight") {
                      const live = row.item;
                      const isSelected = selectedInFlight?.id === live.id;
                      const opParts = parseOperationParts(live.operation);
                      const ca = live.current_attempt;
                      const displayModel = live.model || ca?.wire_model;
                      const wireDiff = !!ca?.wire_model && !!live.model && ca.wire_model !== live.model;
                      const phaseLabel = resolveInFlightRequestLabel(live);
                      const firstLabel = ca?.response_mode === "sse" && ca.ttft_ms != null
                        ? `TTFT ${formatDurationMs(ca.ttft_ms)}`
                        : ca?.ttfb_ms != null
                          ? `TTFB ${formatDurationMs(ca.ttfb_ms)}`
                          : undefined;
                      const shortId = live.id.slice(0, 8);
                      return (
                        <tr
                          key={`inflight:${live.id}`}
                          className="cursor-pointer transition-colors"
                          style={{
                            background: isSelected
                              ? "var(--brand-soft)"
                              : "color-mix(in srgb, var(--good-bg) 42%, transparent)",
                          }}
                          onClick={() => selectRequest(live.id)}
                        >
                          <td className="whitespace-nowrap">
                            <div className="grid gap-0.5">
                              <DateTime value={live.started_at} />
                              <div className="inline-flex items-center gap-1">
                                <button
                                  type="button"
                                  className="mono-num text-xs text-muted-foreground hover:text-foreground"
                                  title={`点击复制完整请求 ID：#${live.id}`}
                                  onClick={(event) => {
                                    event.stopPropagation();
                                    copyRequestId(live.id);
                                  }}
                                >
                                  #{shortId}
                                </button>
                                <button
                                  type="button"
                                  aria-label={`复制请求 ID #${live.id}`}
                                  className="inline-flex items-center text-muted-foreground hover:text-foreground"
                                  onClick={(event) => {
                                    event.stopPropagation();
                                    copyRequestId(live.id);
                                  }}
                                >
                                  {copiedId === live.id ? <Check size={11} /> : <Copy size={11} />}
                                </button>
                              </div>
                            </div>
                          </td>
                          <td className="whitespace-nowrap">
                            <CallerIdentityCell callerId={live.caller_id} keys={gatewayKeysQuery.data} />
                          </td>
                          <td>
                            <div className="grid gap-1">
                              <div className="flex flex-wrap items-center gap-1.5">
                                {live.model?.trim() ? (
                                  <QuickFilterCodeButton
                                    value={live.model.trim()}
                                    label="请求模型"
                                    active={modelFilter === live.model.trim()}
                                    onToggle={(val) => toggleQuickFilter("model", val)}
                                  />
                                ) : displayModel ? (
                                  <code className="text-xs font-semibold text-foreground">{displayModel}</code>
                                ) : (
                                  <span className="text-xs text-muted-foreground">—</span>
                                )}
                                <ReasoningEffortBadge
                                  value={live.reasoning_effort ?? ca?.reasoning_effort}
                                  active={Boolean(
                                    (live.reasoning_effort ?? ca?.reasoning_effort)?.trim() &&
                                    reasoningEffortFilter === (live.reasoning_effort ?? ca?.reasoning_effort)?.trim(),
                                  )}
                                  onToggle={(effort) => toggleQuickFilter("reasoning_effort", effort)}
                                />
                                {wireDiff && ca?.wire_model && (
                                  <span
                                    className="mono-num inline-flex items-center rounded bg-muted px-1.5 py-0.5 text-[11px] font-medium text-muted-foreground"
                                    title={`当前出站模型：${ca.wire_model}`}
                                  >
                                    → {ca.wire_model}
                                  </span>
                                )}
                              </div>
                              <div className="flex flex-wrap items-center gap-1.5 text-xs" title={opParts.fullLabel}>
                                {opParts.protocolLabel && (
                                  <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] font-medium text-foreground">
                                    {opParts.protocolLabel}
                                  </span>
                                )}
                                <span className="text-muted-foreground">{opParts.shortOp}</span>
                                {ca?.response_mode === "sse" && (
                                  <span
                                    className="inline-flex items-center rounded px-1.5 py-0.5 text-[11px] font-medium"
                                    style={{ background: "var(--good-bg)", color: "var(--good-fg)" }}
                                    title="流式响应（SSE）"
                                  >
                                    SSE
                                  </span>
                                )}
                              </div>
                            </div>
                          </td>
                          <td className="whitespace-nowrap text-xs text-muted-foreground">
                            进行中 · 待结算
                          </td>
                          <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                            <div className="grid gap-0.5 leading-tight">
                              <span className="font-medium text-foreground">已耗时 {formatDurationMs(live.elapsed_ms)}</span>
                              {firstLabel && <div className="text-[11px]">{firstLabel}</div>}
                            </div>
                          </td>
                          <td className="whitespace-nowrap text-right">
                            {(() => {
                              const retrySummary = summarizeInFlightCompletedAttempts(live.completed_attempts);
                              return (
                                <div className="inline-flex flex-col items-end gap-1">
                                  <div className="inline-flex flex-wrap items-center justify-end gap-2">
                                    <span title={`当前阶段：${inFlightStageLabels[live.stage] || live.stage}`}>
                                      <Badge tone={live.stage === "waiting_capacity" ? "warn" : "good"}>
                                        进行中 · {phaseLabel}
                                      </Badge>
                                    </span>
                                    <span className="mono-num text-xs text-muted-foreground">
                                      {ca ? `第 ${ca.ordinal} 次尝试` : `${live.attempts_completed} 次尝试`}
                                    </span>
                                  </div>
                                  {retrySummary && (
                                    <div
                                      className="max-w-64 truncate text-[11.5px] font-medium"
                                      style={{
                                        color: retrySummary.tone === "danger"
                                          ? "var(--danger-fg)"
                                          : retrySummary.tone === "warn"
                                            ? "var(--warn-fg)"
                                            : "var(--muted-fg)",
                                      }}
                                      title={retrySummary.title}
                                    >
                                      {retrySummary.label}
                                    </div>
                                  )}
                                </div>
                              );
                            })()}
                          </td>
                        </tr>
                      );
                    }
                    const item = row.item;
                    const isSelected = selected?.id === item.id;
                    const stageInfo = resolveRequestStage(item);
                    const attemptCount = item.attempts?.length ?? 0;
                    const opParts = parseOperationParts(item.operation);
                    const reportedMismatch = resolveReportedModelMismatch(item);
                    const usageSummary = resolveRequestUsageSummary(item);
                    const totalMs = requestTotalMs(item);
                    const primaryAttempt = resolvePrimaryAttempt(item);
                    const tpsLabel = primaryAttempt ? formatTokensPerSec(computeDerivedTokensPerSec(primaryAttempt)) : undefined;
                    const primaryFirstLabel = primaryAttempt?.response_mode === "sse" && primaryAttempt.ttft_ms != null
                      ? `TTFT ${formatDurationMs(primaryAttempt.ttft_ms)}`
                      : primaryAttempt?.ttfb_ms != null
                        ? `TTFB ${formatDurationMs(primaryAttempt.ttfb_ms)}`
                        : undefined;
                    const timingTooltip = [
                      totalMs != null ? `总耗时：${formatDurationMs(totalMs)}` : "",
                      primaryAttempt?.ttfb_ms != null ? `TTFB：${formatDurationMs(primaryAttempt.ttfb_ms)}` : "",
                      primaryAttempt?.ttft_ms != null ? `TTFT：${formatDurationMs(primaryAttempt.ttft_ms)}` : "",
                      tpsLabel ? `估算输出速率：${tpsLabel}（按输出 Token ÷（总耗时 - TTFT））` : "",
                    ].filter(Boolean).join(" · ");
                    const shortId = item.id.slice(0, 8);
                    return (
                      <tr
                        key={item.id}
                        className="cursor-pointer transition-colors"
                        style={isSelected ? { background: "var(--brand-soft)" } : undefined}
                        onClick={() => selectRequest(item.id)}
                      >
                        <td className="whitespace-nowrap">
                          <div className="grid gap-0.5">
                            <DateTime value={item.started_at} />
                            <div className="inline-flex items-center gap-1">
                              <button
                                type="button"
                                className="mono-num text-xs text-muted-foreground hover:text-foreground"
                                title={`点击复制完整请求 ID：#${item.id}`}
                                onClick={(event) => {
                                  event.stopPropagation();
                                  copyRequestId(item.id);
                                }}
                              >
                                #{shortId}
                              </button>
                              <button
                                type="button"
                                aria-label={`复制请求 ID #${item.id}`}
                                className="inline-flex items-center text-muted-foreground hover:text-foreground"
                                onClick={(event) => {
                                  event.stopPropagation();
                                  copyRequestId(item.id);
                                }}
                              >
                                {copiedId === item.id ? <Check size={11} /> : <Copy size={11} />}
                              </button>
                            </div>
                          </div>
                        </td>
                        <td className="whitespace-nowrap">
                          <CallerIdentityCell callerId={item.caller_id} keys={gatewayKeysQuery.data} />
                        </td>
                        <td>
                          <div className="grid gap-1">
                            <div className="flex flex-wrap items-center gap-1.5">
                              {item.model?.trim() ? (
                                <QuickFilterCodeButton
                                  value={item.model.trim()}
                                  label="请求模型"
                                  active={modelFilter === item.model.trim()}
                                  onToggle={(val) => toggleQuickFilter("model", val)}
                                />
                              ) : (
                                <span className="text-xs text-muted-foreground">—</span>
                              )}
                              <ReasoningEffortBadge
                                value={item.reasoning_effort}
                                active={Boolean(
                                  item.reasoning_effort?.trim() &&
                                  reasoningEffortFilter === item.reasoning_effort.trim(),
                                )}
                                onToggle={(effort) => toggleQuickFilter("reasoning_effort", effort)}
                              />
                              {reportedMismatch && (
                                <span
                                  className="mono-num inline-flex items-center rounded px-1.5 py-0.5 text-[11px] font-medium"
                                  style={{ background: "var(--warn-bg)", color: "var(--warn-fg)" }}
                                  title={`上游实际回报模型与请求模型不一致：${reportedMismatch}`}
                                >
                                  ↪ {reportedMismatch}
                                </span>
                              )}
                            </div>
                            <div className="flex flex-wrap items-center gap-1.5 text-xs" title={opParts.fullLabel}>
                              {opParts.protocolLabel && (
                                <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] font-medium text-foreground">
                                  {opParts.protocolLabel}
                                </span>
                              )}
                              <span className="text-muted-foreground">{opParts.shortOp}</span>
                              {primaryAttempt?.response_mode === "sse" && (
                                <span
                                  className="inline-flex items-center rounded px-1.5 py-0.5 text-[11px] font-medium"
                                  style={{ background: "var(--good-bg)", color: "var(--good-fg)" }}
                                  title="流式响应（SSE）"
                                >
                                  SSE
                                </span>
                              )}
                            </div>
                          </div>
                        </td>
                        <td className="whitespace-nowrap">
                          <UsageRingCell
                            summary={usageSummary}
                            observationState={primaryAttempt?.report?.observation}
                          />
                        </td>
                        <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                          {totalMs != null || primaryFirstLabel || tpsLabel ? (
                            <div className="grid gap-0.5 leading-tight" title={timingTooltip || undefined}>
                              <div className="flex items-baseline gap-1.5">
                                <span className="font-medium text-foreground">{formatDurationMs(totalMs)}</span>
                                {tpsLabel && <span className="text-[11.5px] text-muted-foreground">{tpsLabel}</span>}
                              </div>
                              {primaryFirstLabel && (
                                <div className="text-[11px]">{primaryFirstLabel}</div>
                              )}
                            </div>
                          ) : (
                            <span>—</span>
                          )}
                        </td>
                        <td className="whitespace-nowrap text-right">
                          {(() => {
                            const gatewayError = resolveGatewayErrorInfo(item);
                            const hideRedundantGatewayError = Boolean(
                              gatewayError &&
                              gatewayError.code === "upstream_error" &&
                              item.stage === "delivery" &&
                              stageInfo.label.startsWith("上游错误（"),
                            );
                            const showGatewayError = Boolean(gatewayError) && !hideRedundantGatewayError;
                            const stageTooltip = [
                              `阶段：${requestStageLabels[item.stage] ?? item.stage}`,
                              gatewayError ? `错误：${gatewayError.label}（${gatewayError.code}）` : "",
                            ].filter(Boolean).join(" · ");
                            return (
                              <div className="inline-flex flex-col items-end gap-1">
                                <div className="inline-flex flex-wrap items-center justify-end gap-2">
                                  <span title={stageTooltip}>
                                    <Badge tone={stageInfo.tone}>{stageInfo.label}</Badge>
                                  </span>
                                  <span className="mono-num text-xs text-muted-foreground">{attemptCount} 次尝试</span>
                                </div>
                                {showGatewayError && gatewayError && (
                                  <div
                                    className="inline-flex max-w-64 items-center gap-1.5 text-[11.5px] text-muted-foreground"
                                    title={`网关错误：${gatewayError.label}（${gatewayError.code}）${gatewayError.status != null ? ` · HTTP ${gatewayError.status}` : ""}`}
                                  >
                                    <span
                                      className="truncate font-medium"
                                      style={{ color: gatewayError.tone === "warn" ? "var(--warn-fg)" : "var(--danger-fg)" }}
                                    >
                                      {gatewayError.label}
                                    </span>
                                    {gatewayError.status != null && (
                                      <span className="mono-num shrink-0 rounded bg-muted px-1 py-0.5 text-[10.5px] text-muted-foreground">
                                        {gatewayError.status}
                                      </span>
                                    )}
                                  </div>
                                )}
                                {!showGatewayError && primaryAttempt?.upstream_error_code && (
                                  <div
                                    className="mono-num max-w-60 truncate text-[11px] text-muted-foreground"
                                    title={`上游错误码：${primaryAttempt.upstream_error_code}`}
                                  >
                                    {primaryAttempt.upstream_error_code}
                                  </div>
                                )}
                              </div>
                            );
                          })()}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          {!onlyInFlight && (items.length > 0 || requestPage > 1) && (
            <PaginationBar
              page={requestPage}
              savedCount={items.length}
              pageSize={filters.limit}
              hasNext={Boolean(query.data?.next_cursor)}
              busy={query.isFetching}
              autoRefreshPaused={autoRefresh && requestPage > 1}
              onPageSizeChange={handlePageSizeChange}
              onFirst={() => {
                setSelection(undefined);
                setRequestCursors([undefined]);
              }}
              onPrev={() => {
                setSelection(undefined);
                setRequestCursors((prev) => (prev.length > 1 ? prev.slice(0, -1) : prev));
              }}
              onNext={() => {
                const next = query.data?.next_cursor;
                if (!next) return;
                setSelection(undefined);
                setRequestCursors((prev) => [...prev, next]);
              }}
            />
          )}
        </Panel>
      )}

      {(selected || selectedInFlight) && (
        <RequestDetailDrawer
          saved={selected}
          inFlight={selectedInFlight}
          headingRef={drawerHeadingRef}
          gatewayKeys={gatewayKeysQuery.data}
          profiles={profilesQuery.data}
          copiedId={copiedId}
          onCopyId={copyRequestId}
          onClose={() => setSelection(undefined)}
          helpers={drawerHelpers}
        />
      )}

      {byAttempt && (
        <Panel
          title={onlyInFlight ? "进行中上游尝试" : "上游尝试列表"}
          actions={
            (inFlightAttemptCount > 0 || onlyInFlight) ? (
              <button
                type="button"
                aria-pressed={onlyInFlight}
                onClick={() => setOnlyInFlight((prev) => !prev)}
                className="badge mono-num cursor-pointer transition-colors"
                style={onlyInFlight
                  ? { background: "var(--brand)", color: "var(--brand-fg)", borderColor: "var(--brand)" }
                  : { background: "var(--good-bg)", color: "var(--good-fg)", borderColor: "var(--good-border)" }}
                title={onlyInFlight ? "正在仅显示进行中上游尝试，点击返回全部列表" : "点击仅查看进行中上游尝试（不受时间范围与条数限制）"}
              >
                <span className="badge-dot animate-pulse" aria-hidden="true" />
                {onlyInFlight ? `仅看进行中 ${formatCount(inFlightAttemptCount)}` : `进行中 ${formatCount(inFlightAttemptCount)}`}
              </button>
            ) : undefined
          }
        >
          {!onlyInFlight && attempts.isLoading && <Loading />}
          {onlyInFlight && inFlightQuery.isLoading && <Loading />}
          {!onlyInFlight && attempts.error && (
            <div className="p-4">
              <ErrorNotice error={attempts.error} reload={() => void attempts.refetch()} />
            </div>
          )}
          {onlyInFlight && inFlightQuery.error && (
            <div className="p-4">
              <ErrorNotice error={inFlightQuery.error} reload={() => void inFlightQuery.refetch()} />
            </div>
          )}
          {(visibleInFlightAttempts > 0 || (!onlyInFlight && Boolean(inFlightQuery.error))) && (
            <div className="table-toolbar">
              <span className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
                {visibleInFlightAttempts > 0 && (
                  <span>
                    含 <strong className="mono-num text-foreground">{formatCount(visibleInFlightAttempts)}</strong> 条进行中尝试，完成后计入统计
                  </span>
                )}
                {!onlyInFlight && inFlightQuery.error && (
                  <span style={{ color: "var(--warn-fg)" }}>
                    {visibleInFlightAttempts > 0 ? "· " : ""}实时状态获取失败，仅展示已保存记录
                  </span>
                )}
              </span>
            </div>
          )}
          {onlyInFlight && inFlightQuery.data && !attemptRows.length && (
            <Empty>
              <div className="grid justify-items-center gap-2.5">
                <span>当前无符合条件的进行中上游尝试</span>
                <Button variant="outline" onClick={() => setOnlyInFlight(false)}>
                  返回全部上游尝试
                </Button>
              </div>
            </Empty>
          )}
          {!onlyInFlight && attempts.data && !attemptRows.length && (
            <Empty>
              <div className="grid justify-items-center gap-2.5">
                <span>暂无符合条件的上游尝试记录</span>
                {hasActiveFilter(filters, appliedTimeMode, true) && (
                  <Button variant="outline" onClick={resetAllFilters}>
                    <RotateCcw size={13} />重置筛选
                  </Button>
                )}
              </div>
            </Empty>
          )}
          {!!attemptRows.length && (
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th scope="col">请求 / 序号</th>
                    <th scope="col">尝试开始时间</th>
                    <th scope="col">上游接入</th>
                    <th scope="col">上游凭据</th>
                    <th scope="col">出站 / 回报模型</th>
                    <th scope="col">响应方式</th>
                    <th scope="col">耗时 / 速率</th>
                    <th scope="col">状态</th>
                    <th scope="col">用量 JSON</th>
                  </tr>
                </thead>
                <tbody>
                  {attemptRows.map((row, idx) => {
                    if (row.kind === "inflight_active") {
                      const req = row.request;
                      const live = row.attempt;
                      const modeInfo = responseModeLabel(live.response_mode);
                      return (
                        <tr
                          key={`inflight-active:${req.id}:${live.ordinal}`}
                          className="group/row"
                          style={{ background: "color-mix(in srgb, var(--good-bg) 42%, transparent)" }}
                        >
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <button
                                type="button"
                                className="mono-num text-xs font-medium text-primary hover:underline"
                                title={`点击切回请求视角并查看进行中请求 #${req.id}`}
                                onClick={() => jumpToRequest(req.id)}
                              >
                                #{req.id.slice(0, 8)}
                              </button>
                              <span className="id-pill">#{live.ordinal}</span>
                            </div>
                          </td>
                          <td className="whitespace-nowrap">
                            <DateTime value={live.started_at} />
                          </td>
                          <td>
                            <AttemptResourceFilterCell
                              category="upstreams"
                              id={live.upstream_id}
                              label="上游接入"
                              active={upstreamFilter === live.upstream_id}
                              onToggle={(id) => toggleQuickFilter("upstream_id", id)}
                            />
                          </td>
                          <td>
                            <AttemptResourceFilterCell
                              category="credentials"
                              id={live.credential_id}
                              label="上游凭据"
                              active={credentialFilter === live.credential_id}
                              onToggle={(id) => toggleQuickFilter("credential_id", id)}
                            />
                          </td>
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5">
                              {live.wire_model?.trim() ? (
                                <QuickFilterCodeButton
                                  value={live.wire_model.trim()}
                                  label="出站模型"
                                  emphasis="medium"
                                  active={wireModelFilter === live.wire_model.trim()}
                                  onToggle={(val) => toggleQuickFilter("wire_model", val)}
                                />
                              ) : (
                                <span className="text-muted-foreground">—</span>
                              )}
                              <ReasoningEffortBadge
                                value={live.reasoning_effort ?? req.reasoning_effort}
                                active={Boolean(
                                  (live.reasoning_effort ?? req.reasoning_effort)?.trim() &&
                                  reasoningEffortFilter === (live.reasoning_effort ?? req.reasoning_effort)?.trim(),
                                )}
                                onToggle={(effort) => toggleQuickFilter("reasoning_effort", effort)}
                              />
                            </div>
                          </td>
                          <td className="whitespace-nowrap">
                            {modeInfo ? <Badge tone={modeInfo.tone} dot={false}>{modeInfo.label}</Badge> : <span className="text-muted-foreground">—</span>}
                          </td>
                          <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                            <div>
                              <span className="font-medium text-foreground">已耗时 {formatDurationMs(live.elapsed_ms)}</span>
                              {(live.ttfb_ms != null || live.ttft_ms != null) && (
                                <div className="text-[11px]">
                                  {live.ttfb_ms != null ? `TTFB ${formatDurationMs(live.ttfb_ms)}` : ""}
                                  {live.ttfb_ms != null && live.ttft_ms != null ? " · " : ""}
                                  {live.ttft_ms != null ? `TTFT ${formatDurationMs(live.ttft_ms)}` : ""}
                                </div>
                              )}
                            </div>
                          </td>
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <Badge tone="good">进行中 · {resolveInFlightPhaseLabel(live.phase)}</Badge>
                              {live.status ? (
                                <Badge tone={httpStatusTone(live.status)} dot={false} className="mono-num">
                                  HTTP {live.status}
                                </Badge>
                              ) : null}
                            </div>
                          </td>
                          <td className="text-xs text-muted-foreground">进行中</td>
                        </tr>
                      );
                    }
                    if (row.kind === "inflight_completed") {
                      const req = row.request;
                      const completed = row.attempt;
                      const modeInfo = responseModeLabel(completed.response_mode);
                      return (
                        <tr
                          key={`inflight-completed:${req.id}:${completed.ordinal}`}
                          className="group/row"
                          style={{ background: "color-mix(in srgb, var(--warn-bg) 32%, transparent)" }}
                        >
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <button
                                type="button"
                                className="mono-num text-xs font-medium text-primary hover:underline"
                                title={`点击切回请求视角并查看进行中请求 #${req.id}`}
                                onClick={() => jumpToRequest(req.id)}
                              >
                                #{req.id.slice(0, 8)}
                              </button>
                              <span className="id-pill">#{completed.ordinal}</span>
                            </div>
                          </td>
                          <td className="whitespace-nowrap">
                            <DateTime value={completed.started_at} />
                          </td>
                          <td>
                            <AttemptResourceFilterCell
                              category="upstreams"
                              id={completed.upstream_id}
                              label="上游接入"
                              active={upstreamFilter === completed.upstream_id}
                              onToggle={(id) => toggleQuickFilter("upstream_id", id)}
                            />
                          </td>
                          <td>
                            <AttemptResourceFilterCell
                              category="credentials"
                              id={completed.credential_id}
                              label="上游凭据"
                              active={credentialFilter === completed.credential_id}
                              onToggle={(id) => toggleQuickFilter("credential_id", id)}
                            />
                          </td>
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5">
                              {completed.wire_model?.trim() ? (
                                <QuickFilterCodeButton
                                  value={completed.wire_model.trim()}
                                  label="出站模型"
                                  emphasis="medium"
                                  active={wireModelFilter === completed.wire_model.trim()}
                                  onToggle={(val) => toggleQuickFilter("wire_model", val)}
                                />
                              ) : (
                                <span className="text-muted-foreground">—</span>
                              )}
                              <ReasoningEffortBadge
                                value={completed.reasoning_effort ?? req.reasoning_effort}
                                active={Boolean(
                                  (completed.reasoning_effort ?? req.reasoning_effort)?.trim() &&
                                  reasoningEffortFilter === (completed.reasoning_effort ?? req.reasoning_effort)?.trim(),
                                )}
                                onToggle={(effort) => toggleQuickFilter("reasoning_effort", effort)}
                              />
                            </div>
                          </td>
                          <td className="whitespace-nowrap">
                            {modeInfo ? <Badge tone={modeInfo.tone} dot={false}>{modeInfo.label}</Badge> : <span className="text-muted-foreground">—</span>}
                          </td>
                          <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                            <div>
                              <span className="font-medium text-foreground">{formatDurationMs(completed.elapsed_ms)}</span>
                              {(completed.ttfb_ms != null || completed.ttft_ms != null) && (
                                <div className="text-[11px]">
                                  {completed.ttfb_ms != null ? `TTFB ${formatDurationMs(completed.ttfb_ms)}` : ""}
                                  {completed.ttfb_ms != null && completed.ttft_ms != null ? " · " : ""}
                                  {completed.ttft_ms != null ? `TTFT ${formatDurationMs(completed.ttft_ms)}` : ""}
                                </div>
                              )}
                            </div>
                          </td>
                          <td>
                            <div className="grid gap-1">
                              <Badge tone="neutral" dot={false}>进行中请求 · 已结束尝试</Badge>
                              <AttemptStatusBadges
                                status={completed.status}
                                state={completed.state}
                                transportError={completed.transport_error}
                                transportErrorDetail={completed.transport_error_detail}
                                upstreamErrorCode={completed.upstream_error_code}
                              />
                            </div>
                          </td>
                          <td className="text-xs text-muted-foreground">
                            {completed.has_diagnostic_text ? (
                              <Button
                                variant="quiet"
                                className="!min-h-7 !px-2 !py-0.5 !text-xs text-primary"
                                onClick={() => jumpToRequest(req.id)}
                              >
                                查看诊断
                              </Button>
                            ) : (
                              <span>进行中待保存</span>
                            )}
                          </td>
                        </tr>
                      );
                    }
                    const item = row.item;
                    const modeInfo = responseModeLabel(item.response_mode);
                    const totalMs = attemptTotalMs(item);
                    const tpsLabel = formatTokensPerSec(computeDerivedTokensPerSec(item));
                    return (
                    <tr key={`saved:${item.request_id ?? "req"}:${item.ordinal ?? idx}`} className="group/row">
                      <td>
                        <div className="flex flex-wrap items-center gap-1.5">
                          {item.request_id ? (
                            <button
                              type="button"
                              className="mono-num text-xs font-medium text-primary hover:underline"
                              title={`点击切回请求视角并查看 #${item.request_id}`}
                              onClick={() => jumpToRequest(item.request_id!, true)}
                            >
                              #{item.request_id.slice(0, 8)}
                            </button>
                          ) : (
                            <span className="text-muted-foreground">—</span>
                          )}
                          {item.ordinal != null && <span className="id-pill">#{item.ordinal}</span>}
                        </div>
                      </td>
                      <td className="whitespace-nowrap">
                        {item.started_at ? <DateTime value={item.started_at} /> : <span className="text-muted-foreground">未知</span>}
                      </td>
                      <td>
                        <AttemptResourceFilterCell
                          category="upstreams"
                          id={item.upstream_id}
                          label="上游接入"
                          active={Boolean(item.upstream_id && upstreamFilter === item.upstream_id)}
                          onToggle={(id) => toggleQuickFilter("upstream_id", id)}
                        />
                      </td>
                      <td>
                        <AttemptResourceFilterCell
                          category="credentials"
                          id={item.credential_id}
                          label="上游凭据"
                          active={Boolean(item.credential_id && credentialFilter === item.credential_id)}
                          onToggle={(id) => toggleQuickFilter("credential_id", id)}
                        />
                      </td>
                      <td>
                        <div className="grid gap-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            {item.wire_model?.trim() ? (
                              <QuickFilterCodeButton
                                value={item.wire_model.trim()}
                                label="出站模型"
                                emphasis="medium"
                                active={wireModelFilter === item.wire_model.trim()}
                                onToggle={(val) => toggleQuickFilter("wire_model", val)}
                              />
                            ) : (
                              <span className="text-muted-foreground">—</span>
                            )}
                            <ReasoningEffortBadge
                              value={item.reasoning_effort}
                              active={Boolean(
                                item.reasoning_effort?.trim() &&
                                reasoningEffortFilter === item.reasoning_effort.trim(),
                              )}
                              onToggle={(effort) => toggleQuickFilter("reasoning_effort", effort)}
                            />
                          </div>
                          {item.reported_model && item.reported_model !== item.wire_model && (
                            <span
                              className="mono-num inline-flex w-fit items-center rounded px-1.5 py-0.5 text-[11px] font-medium"
                              style={{ background: "var(--warn-bg)", color: "var(--warn-fg)" }}
                              title={`上游回报模型与出站模型不一致：${item.reported_model}`}
                            >
                              ↪ {item.reported_model}
                            </span>
                          )}
                        </div>
                      </td>
                      <td className="whitespace-nowrap">
                        {modeInfo ? <Badge tone={modeInfo.tone} dot={false}>{modeInfo.label}</Badge> : <span className="text-muted-foreground">—</span>}
                      </td>
                      <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                        {item.ttfb_ms != null || item.ttft_ms != null || totalMs != null || tpsLabel ? (
                          <div title={[
                            `TTFB：${formatDurationMs(item.ttfb_ms)}`,
                            `TTFT：${formatDurationMs(item.ttft_ms)}`,
                            `总耗时：${formatDurationMs(totalMs)}`,
                            tpsLabel ? `估算输出速率：${tpsLabel}（按输出 Token ÷（总耗时 - TTFT））` : "",
                          ].filter(Boolean).join(" · ")}>
                            <div className="flex items-baseline gap-1.5">
                              <span className="font-medium text-foreground">{formatDurationMs(totalMs)}</span>
                              {tpsLabel && <span className="text-[11px]">{tpsLabel}</span>}
                            </div>
                            {(item.ttfb_ms != null || item.ttft_ms != null) && (
                              <div className="text-[11px]">
                                {item.ttfb_ms != null ? `TTFB ${formatDurationMs(item.ttfb_ms)}` : ""}
                                {item.ttfb_ms != null && item.ttft_ms != null ? " · " : ""}
                                {item.ttft_ms != null ? `TTFT ${formatDurationMs(item.ttft_ms)}` : ""}
                              </div>
                            )}
                          </div>
                        ) : (
                          <span>—</span>
                        )}
                      </td>
                      <td>
                        <AttemptStatusBadges
                          status={item.status}
                          state={item.state}
                          transportError={item.transport_error}
                          transportErrorDetail={item.transport_error_detail}
                          upstreamErrorCode={item.upstream_error_code}
                        />
                      </td>
                      <td>
                        {item.usage != null ? (
                          <details>
                            <summary className="text-xs font-medium text-primary">查看 JSON</summary>
                            <pre className="json-view mt-1.5">{JSON.stringify(item.usage, null, 2)}</pre>
                          </details>
                        ) : item.report?.observation === "not_applicable" ? (
                          <span title="二进制媒体流或无标准用量返回">
                            <Badge tone="neutral" dot={false}>{observationStateLabels.not_applicable}</Badge>
                          </span>
                        ) : (
                          <span className="text-muted-foreground">—</span>
                        )}
                      </td>
                    </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          {!onlyInFlight && (attemptItems.length > 0 || attemptPage > 1) && (
            <PaginationBar
              page={attemptPage}
              savedCount={attemptItems.length}
              pageSize={filters.limit}
              hasNext={Boolean(attempts.data?.next_cursor)}
              busy={attempts.isFetching}
              autoRefreshPaused={autoRefresh && attemptPage > 1}
              onPageSizeChange={handlePageSizeChange}
              onFirst={() => {
                setAttemptCursors([undefined]);
              }}
              onPrev={() => {
                setAttemptCursors((prev) => (prev.length > 1 ? prev.slice(0, -1) : prev));
              }}
              onNext={() => {
                const next = attempts.data?.next_cursor;
                if (!next) return;
                setAttemptCursors((prev) => [...prev, next]);
              }}
            />
          )}
        </Panel>
      )}
    </div>
  </>;
}

function PaginationBar({
  page,
  savedCount,
  pageSize,
  hasNext,
  busy,
  autoRefreshPaused,
  onPageSizeChange,
  onFirst,
  onPrev,
  onNext,
}: {
  page: number;
  savedCount: number;
  pageSize: string;
  hasNext: boolean;
  busy: boolean;
  autoRefreshPaused: boolean;
  onPageSizeChange: (nextSize: string) => void;
  onFirst: () => void;
  onPrev: () => void;
  onNext: () => void;
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2.5 border-t border-border px-4.5 py-2.5 text-xs text-muted-foreground">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
        <span className="mono-num">
          第 <strong className="text-foreground">{page}</strong> 页 · 本页 <strong className="text-foreground">{savedCount}</strong> 条
        </span>
        {!hasNext && page > 1 && <span>· 已到末页</span>}
        {autoRefreshPaused && <span>· 翻页浏览中，自动刷新已暂停</span>}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <div className="inline-flex items-center gap-1.5">
          <span>每页</span>
          <FilterSelect
            ariaLabel="每页显示条数"
            compact
            searchable={false}
            minPopoverWidth={88}
            className="mono-num w-[4.4rem]"
            value={pageSize}
            options={pageSizeSelectOptions}
            onChange={onPageSizeChange}
          />
          <span>条</span>
        </div>

        <div className="inline-flex items-center gap-1.5">
          <Button
            variant="outline"
            className="!min-h-7.5 !px-2 !py-1 !text-xs"
            disabled={page <= 1 || busy}
            onClick={onFirst}
          >
            <ChevronsLeft size={13} />首页
          </Button>
          <Button
            variant="outline"
            className="!min-h-7.5 !px-2.5 !py-1 !text-xs"
            disabled={page <= 1 || busy}
            onClick={onPrev}
          >
            <ChevronLeft size={13} />上一页
          </Button>
          <Button
            variant="outline"
            className="!min-h-7.5 !px-2.5 !py-1 !text-xs"
            disabled={!hasNext || busy}
            onClick={onNext}
          >
            下一页<ChevronRight size={13} />
          </Button>
        </div>
      </div>
    </div>
  );
}

const countLabels: Record<string, string> = {
  input: "输入",
  output: "输出",
  total: "总计",
  cached_input: "缓存输入",
  cache_creation_input: "写入缓存",
  cache_read_input: "读取缓存",
  reasoning: "推理",
  thinking_output: "思考输出",
  thoughts: "思考",
  tool_use_prompt: "工具输入",
  input_count: "预计输入",
  total_count: "预计总计",
  cached_input_count: "预计缓存输入",
};

const completenessLabels: Record<UsageCompleteness, string> = {
  complete: "完整",
  unfinalized: "未收到结束标记",
  partial: "部分",
  unknown: "未知",
  null: "无记录",
};

const observationStateLabels: Record<ObservationState, string> = {
  observed: "已观测",
  partial: "部分观测",
  unknown: "未知",
  missing: "无观测",
  not_applicable: "无 Token 统计",
};

function computeDerivedCacheHitRate(counts?: Record<string, UsageCounter>): {
  pctText: string;
  formula: string;
} | undefined {
  if (!counts) return undefined;
  const cacheReadSeparate = counts.cache_read_input;
  const cachedIncluded = counts.cached_input ?? counts.cached_input_count;
  const inputCounter = counts.input ?? counts.input_count;
  const cacheCreateSeparate = counts.cache_creation_input;

  if (cacheReadSeparate && !cacheReadSeparate.incomplete) {
    const cacheRead = parseCounterNumber(cacheReadSeparate);
    if (cacheRead <= 0) return undefined;
    if (inputCounter?.incomplete || cacheCreateSeparate?.incomplete) return undefined;
    const denom = parseCounterNumber(inputCounter) + parseCounterNumber(cacheCreateSeparate) + cacheRead;
    if (denom <= 0) return undefined;
    const pct = Math.min(100, (cacheRead / denom) * 100);
    return {
      pctText: formatCacheRate(pct),
      formula: `${formatCount(cacheRead)} / ${formatCount(denom)}`,
    };
  }

  if (cachedIncluded && !cachedIncluded.incomplete && inputCounter && !inputCounter.incomplete) {
    const cacheRead = parseCounterNumber(cachedIncluded);
    const denom = parseCounterNumber(inputCounter);
    if (cacheRead <= 0 || denom <= 0) return undefined;
    const pct = Math.min(100, (cacheRead / denom) * 100);
    return {
      pctText: formatCacheRate(pct),
      formula: `${formatCount(cacheRead)} / ${formatCount(denom)}`,
    };
  }

  return undefined;
}

function formatCounterValue(raw?: string): string {
  if (raw == null || raw === "") return "—";
  const num = Number(raw);
  if (Number.isSafeInteger(num)) return formatCount(num);
  return raw;
}

function CountTable({ counts }: { counts?: Record<string, UsageCounter> }) {
  const entries = Object.entries(counts ?? {});
  const cacheHit = computeDerivedCacheHitRate(counts);
  if (entries.length === 0) {
    return (
      <p className="rounded-[7px] border border-border bg-muted/35 px-3 py-2 text-xs text-muted-foreground">
        该接口无 Token 统计。
      </p>
    );
  }
  return <div className="table-scroll rounded-[7px] border border-border">
    <table className="data-table">
      <thead>
        <tr>
          <th scope="col">统计项</th>
          <th scope="col" className="text-right">统计值</th>
          <th scope="col">来源或完整度</th>
        </tr>
      </thead>
      <tbody>
        {entries.map(([key, item]) => (
          <tr key={key}>
            <td>{countLabels[key] ?? key}</td>
            <td className="mono-num text-right font-semibold">{formatCounterValue(item.value)}</td>
            <td className="text-xs text-muted-foreground">
              {item.source ?? (item.completeness ? completenessLabels[item.completeness] ?? item.completeness : "—")}
            </td>
          </tr>
        ))}
        {cacheHit && (
          <tr className="bg-muted/25">
            <td className="text-muted-foreground">缓存命中率</td>
            <td className="mono-num text-right font-semibold" style={{ color: "var(--good-fg)" }} title={cacheHit.formula}>
              {cacheHit.pctText}
            </td>
            <td className="mono-num text-xs text-muted-foreground">推算（{cacheHit.formula}）</td>
          </tr>
        )}
      </tbody>
    </table>
  </div>;
}

const drawerHelpers: DrawerHelpers = {
  formatOperationLabel: formatOperationShort,
  resolveRequestStage,
  resolveGatewayErrorInfo,
  resolveInFlightRequestLabel,
  resolveInFlightPhaseLabel,
  inFlightStageLabels,
  httpStatusTone,
  responseModeLabel,
  attemptStateLabels,
  formatTransportError,
  durationMsBetween,
  attemptTotalMs,
  requestTotalMs,
  resolvePrimaryAttempt,
  computeDerivedTokensPerSec,
  formatTokensPerSec,
  computeDerivedCacheHitRate,
  countLabels,
  completenessLabels,
  observationStateLabels,
  groupLabels: usageSemanticsLabels,
};

const gapReasonLabels: Record<CoverageGapReason, string> = {
  queue_full: "保存队列已满",
  save_failed: "保存失败",
  encoding_failed: "记录编码失败",
};

function parseKnownGaps(value: unknown): CoverageGap[] {
  if (!value || typeof value !== "object" || !("known_gaps" in value)) return [];
  const raw = (value as { known_gaps?: unknown }).known_gaps;
  if (!Array.isArray(raw)) return [];
  return raw.filter((entry): entry is CoverageGap =>
    !!entry &&
    typeof entry === "object" &&
    typeof (entry as CoverageGap).since === "string" &&
    typeof (entry as CoverageGap).until === "string" &&
    typeof (entry as CoverageGap).reason === "string");
}

function CoverageBanner({ value }: { value: unknown }) {
  const gaps = parseKnownGaps(value);
  if (gaps.length === 0) return null;

  return <div role="alert" className="notice notice-warn px-3.5 py-3 text-xs">
    <CircleAlert size={16} />
    <div>
      <strong>记录可能不完整 · 发现 {formatCount(gaps.length)} 段写入缺失</strong>
      <p>
        仅统计已保存记录。所选时段内存在以下全局写入缺失（不归因于单一网关 Key 或上游）：
      </p>
      <ul className="mt-2 grid gap-1.5">
        {gaps.map((gap, index) => (
          <li key={index} className="flex flex-wrap items-center gap-2 rounded-[6px] border border-current/20 bg-black/[0.03] px-2.5 py-1.5 dark:bg-white/[0.04]">
            <DateTime value={gap.since} />
            <span>—</span>
            <DateTime value={gap.until} />
            <Badge tone="warn">{gapReasonLabels[gap.reason] ?? gap.reason}</Badge>
          </li>
        ))}
      </ul>
    </div>
  </div>;
}
