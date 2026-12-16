import { useQuery } from "@tanstack/react-query";
import {
  Activity, CalendarClock, ChevronDown, ChevronLeft, ChevronRight, ChevronsLeft, ChevronUp,
  CircleAlert, Copy, Check, Eraser, Filter, RotateCcw, Search, X,
} from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import {
  APIError, api, fetchRuntimeInFlightDiagnostics, formatDurationMs, formatSuccessRate, listQuery, runtimeInFlightQuery,
  type AttemptBreakdown, type DiagnosticItem, type InFlightAttempt, type InFlightCompletedAttempt, type InFlightRequest, type LatencySummary, type MutationResult, type OutcomeCounts,
} from "./api";
import {
  nameOf, protocols, type Credential, type GatewayKey, type Item, type Protocol, type Upstream,
} from "./configuration";
import { classifyBlockingProblem, notifyError, ProblemModal, toast, useProblemModal } from "./feedback";
import { useOperation } from "./resources";
import {
  Badge, Button, Confirm, DateTime, Empty, ErrorNotice, Field, IdPill, Loading,
  PageHeader, Panel, RefreshButton, ResourceReference,
} from "./ui";

type Counter = {
  value?: string;
  completeness?: string;
  source?: string;
  event?: number;
  incomplete?: boolean;
};

type UsageGroup = {
  semantics: string;
  counters?: Record<string, Counter>;
};

type UsageViews = {
  delivery_state: string;
  delivery?: { counters?: Record<string, Counter>; completeness: string };
  groups?: UsageGroup[];
  unclassified?: number;
  competing?: boolean;
};

type DeliveryFact = {
  attempt?: number;
  state: string;
};

type AttemptReport = {
  native?: string;
  operation?: string;
  model?: string;
  model_source?: string;
  model_event?: number;
  usage?: unknown;
  terminal?: string;
  observation?: string;
  issue?: string;
};

type Attempt = {
  request_id?: string;
  ordinal?: number;
  started_at?: string;
  finished_at?: string;
  sending?: string;
  transport_error?: string;
  transport_error_detail?: string;
  upstream_error_code?: string;
  upstream_id?: string;
  credential_id?: string;
  native?: string;
  version?: string;
  operation?: string;
  wire_model?: string;
  reported_model?: string;
  reasoning_effort?: string;
  status?: number;
  state?: string;
  response_mode?: "sse" | "non_stream" | "none" | string;
  ttfb_ms?: number;
  ttft_ms?: number;
  canceled?: boolean;
  usage?: unknown;
  report?: AttemptReport;
};

type Observation = {
  id: string;
  started_at: string;
  finished_at?: string;
  caller_id?: string;
  request_profile_id?: string;
  profile_revision?: string;
  operation?: string;
  model?: string;
  model_state?: string;
  reasoning_effort?: string;
  authentication?: string;
  stage: string;
  error_code?: string;
  error_status?: number;
  delivery?: DeliveryFact;
  attempts?: Attempt[];
  usage_views?: UsageViews;
};

type Diagnostic = DiagnosticItem;

type CoverageGap = {
  since: string;
  until: string;
  reason: string;
};

type StatsPayload = {
  count: number;
  groups: UsageGroup[];
  unclassified: number;
  unknown_start?: number;
  outcomes?: OutcomeCounts;
  latency?: LatencySummary;
};

type GroupByDimension = "upstream" | "credential" | "wire_model" | "caller" | "reasoning_effort";

type Filters = {
  since: string;
  until: string;
  caller_id: string;
  model: string;
  outcome: string;
  limit: string;
  upstream_id: string;
  credential_id: string;
  wire_model: string;
  reasoning_effort: string;
};

type ClearResult = MutationResult & {
  logical_complete: boolean;
  physical_complete: boolean;
};

type TimePresetKey = "15m" | "1h" | "24h" | "7d" | "all";
type ActiveTimeMode = TimePresetKey | "custom";
type DrawerTab = "usage" | "attempts" | "diagnostics";

const DEFAULT_TIME_PRESET: TimePresetKey = "15m";
const pageSizeOptions = ["20", "50", "100", "200"] as const;

const emptyFilters: Filters = {
  since: "",
  until: "",
  caller_id: "",
  model: "",
  outcome: "",
  limit: "50",
  upstream_id: "",
  credential_id: "",
  wire_model: "",
  reasoning_effort: "",
};

const requestOutcomeOptions = [
  { value: "", label: "全部" },
  { value: "ok", label: "成功" },
  { value: "failed", label: "失败" },
  { value: "canceled", label: "已取消" },
] as const;

const attemptOutcomeOptions = [
  { value: "", label: "全部" },
  { value: "ok", label: "2xx 正常" },
  { value: "failed", label: "全部失败" },
  { value: "rate_limited", label: "429 限流" },
  { value: "client_error", label: "其他 4xx" },
  { value: "server_or_transport_error", label: "5xx / 传输失败" },
  { value: "canceled", label: "客户端取消" },
] as const;

const validRequestOutcomes = new Set<string>(requestOutcomeOptions.map((o) => o.value));
const validAttemptOutcomes = new Set<string>(attemptOutcomeOptions.map((o) => o.value));

const timePresets: { key: TimePresetKey; label: string; durationMs: number }[] = [
  { key: "15m", label: "近 15 分钟", durationMs: 15 * 60 * 1000 },
  { key: "1h", label: "近 1 小时", durationMs: 60 * 60 * 1000 },
  { key: "24h", label: "近 24 小时", durationMs: 24 * 60 * 60 * 1000 },
  { key: "7d", label: "近 7 天", durationMs: 7 * 24 * 60 * 60 * 1000 },
  { key: "all", label: "不限时间", durationMs: 0 },
];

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

function pad2(value: number): string {
  return String(value).padStart(2, "0");
}

function toLocalDateTimeInput(date: Date, withSeconds = false): string {
  const base = `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}T${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
  return withSeconds ? `${base}:${pad2(date.getSeconds())}` : base;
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
  if (!byAttempt && filters.model.trim()) return true;
  if (byAttempt && (filters.upstream_id.trim() || filters.credential_id.trim() || filters.wire_model.trim())) return true;
  return false;
}

const stageFailureLabels: Record<string, string> = {
  operation: "操作不支持",
  authentication: "认证拦截",
  configuration: "配置不可用",
  input: "请求输入无效",
  routing: "路由未命中",
  attempt: "尝试未交付",
};

const inFlightPhaseLabels: Record<string, string> = {
  waiting_response: "等待响应",
  response_headers: "已收响应头",
  streaming: "流式输出",
  delivering: "响应交付",
};

const inFlightStageLabels: Record<string, string> = {
  operation: "入口识别",
  authentication: "认证中",
  configuration: "加载配置",
  input: "读取请求",
  routing: "路由选择",
  attempt: "上游调用",
  waiting_retry: "重试等待",
  delivery: "响应交付",
};

function resolveInFlightPhaseLabel(phase?: string): string {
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

const gatewayErrorCodeLabels: Record<string, string> = {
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
  upstream_aborted: "上游请求已中止",
  upstream_timeout: "上游响应超时",
  upstream_failure: "上游传输失败",
  upstream_upgrade: "上游协议升级异常",
  upstream_encoding: "上游响应编码异常",
  upstream_error: "上游返回错误",
  unexpected_response_content_type: "上游响应类型不符",
};

function resolveGatewayErrorInfo(item: Observation): {
  code: string;
  label: string;
  status?: number;
  tone: "warn" | "danger";
} | undefined {
  const code = item.error_code?.trim();
  if (!code) return undefined;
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
    if (status && status >= 500) return { label: `上游错误 (${status})`, tone: "danger" };
    if (status && status >= 400) return { label: `上游错误 (${status})`, tone: "warn" };
    if (item.error_code?.trim()) {
      const errTone = item.error_status != null && item.error_status >= 400 && item.error_status < 500 ? "warn" : "danger";
      return { label: item.error_status ? `交付错误 (${item.error_status})` : "交付错误", tone: errTone };
    }
    return { label: "成功", tone: "good" };
  }
  if (item.stage === "canceled") {
    return { label: "客户端已取消", tone: "warn" };
  }
  const failLabel = stageFailureLabels[item.stage];
  if (failLabel) {
    return { label: failLabel, tone: "danger" };
  }
  return { label: item.stage || "未知阶段", tone: "neutral" };
}

const attemptStateLabels: Record<string, { label: string; tone: "good" | "warn" | "danger" | "neutral" }> = {
  ended: { label: "已完成", tone: "good" },
  incomplete: { label: "响应未完整", tone: "warn" },
  transport_failure: { label: "传输失败", tone: "danger" },
};

const transportErrorLabels: Record<string, string> = {
  connect: "连接建立失败",
  write: "请求发送失败",
  timeout: "响应等待超时",
  response: "读取响应失败",
  other: "其他传输错误",
};

const transportErrorDetailLabels: Record<string, string> = {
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
  eof: "上游提前断开 (EOF)",
};

function formatTransportError(transportError?: string, transportErrorDetail?: string): { text: string; title: string } | undefined {
  const coarse = transportError?.trim();
  const detail = transportErrorDetail?.trim();
  if (!coarse && !detail) return undefined;
  const coarseLabel = coarse ? (transportErrorLabels[coarse] ?? coarse) : undefined;
  const detailLabel = detail ? (transportErrorDetailLabels[detail] ?? detail) : undefined;
  const text = coarseLabel && detailLabel
    ? (coarseLabel === detailLabel || coarse === detail ? detailLabel : `${coarseLabel} · ${detailLabel}`)
    : (detailLabel ?? coarseLabel ?? "");
  const raw = [coarse, detail].filter(Boolean).join(" / ");
  return { text, title: `传输错误: ${raw}` };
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
    latestReason = `HTTP ${latest.status}`;
    if (latest.upstream_error_code) latestReason += ` · ${latest.upstream_error_code}`;
    tone = latest.status >= 500 ? "danger" : "warn";
  } else if (latest.transport_error || latest.transport_error_detail) {
    const tf = formatTransportError(latest.transport_error, latest.transport_error_detail);
    latestReason = tf?.text ?? "传输失败";
    tone = "danger";
  } else if (latest.state) {
    latestReason = attemptStateLabels[latest.state]?.label ?? latest.state;
    tone = latest.state === "transport_failure" ? "danger" : "warn";
  }
  const prefix = count === 1 ? "前次失败" : `已重试 ${count} 次`;
  const label = latestReason ? `${prefix}（最近：${latestReason}）` : prefix;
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

function responseModeLabel(mode?: string): { label: string; tone: "good" | "neutral" } | undefined {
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
    const outputCounter = (counters as Record<string, Counter | undefined>).output;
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

function formatTokensPerSec(tps?: number): string | undefined {
  if (tps == null || !Number.isFinite(tps) || tps <= 0) return undefined;
  return `~${tps >= 100 ? Math.round(tps) : tps.toFixed(1)} tok/s`;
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
  state?: string;
  transportError?: string;
  transportErrorDetail?: string;
  upstreamErrorCode?: string;
}) {
  const mappedState = state ? attemptStateLabels[state] : undefined;
  const stateTone = mappedState
    ? (state === "ended" && status && status >= 400 ? "neutral" : mappedState.tone)
    : "neutral";
  const transportInfo = formatTransportError(transportError, transportErrorDetail);
  const errorCodeTone: "warn" | "danger" = status != null && status >= 500 ? "danger" : "warn";
  return <div className="flex flex-wrap items-center gap-1.5">
    {status != null && (
      <Badge tone={httpStatusTone(status)} dot={false} className="mono-num">
        HTTP {status}
      </Badge>
    )}
    {state && (
      <Badge tone={stateTone}>
        {mappedState?.label ?? state}
      </Badge>
    )}
    {upstreamErrorCode && (
      <span title={`上游结构化错误码: ${upstreamErrorCode}`}>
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
    {status == null && !state && !upstreamErrorCode && !transportInfo && (
      <span className="text-muted-foreground">—</span>
    )}
  </div>;
}

const shortOperationLabels: Record<string, string> = {
  responses: "Responses 生成",
  responses_compact: "Responses 压缩",
  responses_input_tokens: "Responses 输入计数",
  chat_completions: "Chat Completions 生成",
  embeddings: "向量嵌入",
  images_generations: "文本生图",
  audio_speech: "语音合成",
  moderations: "内容审核",
  messages: "Messages 生成",
  generate: "内容生成",
  stream_generate_content: "流式生成",
  count_tokens: "Token 计数",
  embed_content: "单条嵌入",
  batch_embed_contents: "批量嵌入",
};

function parseOperationParts(operation?: string): { protocolLabel?: string; shortOp: string; fullLabel: string } {
  if (!operation) return { shortOp: "—", fullLabel: "—" };
  const parts = operation.split("/");
  if (parts.length >= 3) {
    const family = parts[0];
    const version = parts[1];
    const op = parts.slice(2).join("/");
    const protocolLabel = Object.hasOwn(protocols, family) ? protocols[family as Protocol] : family;
    const shortOp = shortOperationLabels[op] ?? op;
    return { protocolLabel, shortOp, fullLabel: `${protocolLabel} · ${shortOp} (${version})` };
  }
  const shortOp = shortOperationLabels[operation] ?? operation;
  return { shortOp, fullLabel: shortOp };
}

function formatOperationLabel(operation?: string): string {
  return parseOperationParts(operation).fullLabel;
}

function parseCounterNumber(counter?: Counter): number {
  if (!counter?.value) return 0;
  const parsed = Number(counter.value);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

function formatCompactTokens(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return "0";
  if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(1).replace(/\.0$/, "")}M`;
  if (value >= 1_000) return `${(value / 1_000).toFixed(1).replace(/\.0$/, "")}k`;
  return String(Math.round(value));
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

function extractUsageSummary(counters?: Record<string, Counter>): ParsedUsageSummary | undefined {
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

  const cacheRead = cacheReadSeparate > 0 ? cacheReadSeparate : cachedIncluded;
  const totalInputForRatio = cacheReadSeparate > 0
    ? input + cacheReadSeparate + cacheCreateSeparate
    : input;
  const freshInput = cacheReadSeparate > 0
    ? input + cacheCreateSeparate
    : Math.max(0, input - cachedIncluded);
  const total = explicitTotal > 0 ? explicitTotal : totalInputForRatio + output;

  if (total <= 0 && input <= 0 && output <= 0) return undefined;

  const cachePct = cacheRead > 0 && totalInputForRatio > 0
    ? Math.min(100, Math.round((cacheRead / totalInputForRatio) * 100))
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

const generationSemantics = new Set([
  "openai_generation",
  "anthropic_generation",
  "gemini_generation",
]);

function aggregateGenerationStats(groups?: UsageGroup[]): {
  summary?: ParsedUsageSummary;
  semanticsList: string[];
} {
  if (!groups?.length) return { semanticsList: [] };
  const genGroups = groups.filter((g) => generationSemantics.has(g.semantics));
  if (!genGroups.length) return { semanticsList: [] };

  let input = 0;
  let output = 0;
  let total = 0;
  let cacheRead = 0;
  let freshInput = 0;
  let reasoning = 0;
  const semanticsList: string[] = [];

  for (const group of genGroups) {
    const s = extractUsageSummary(group.counters);
    if (!s) continue;
    semanticsList.push(group.semantics);
    input += s.input;
    output += s.output;
    total += s.total;
    cacheRead += s.cacheRead;
    freshInput += s.freshInput;
    reasoning += s.reasoning;
  }

  if (!semanticsList.length) return { semanticsList: [] };

  const cachePct = cacheRead > 0 && input > 0
    ? Math.min(100, Math.round((cacheRead / input) * 100))
    : 0;

  return {
    summary: { input, output, total, cacheRead, cachePct, freshInput, reasoning },
    semanticsList,
  };
}

function resolveRequestUsageSummary(item: Observation): ParsedUsageSummary | undefined {
  const fromDelivery = extractUsageSummary(item.usage_views?.delivery?.counters);
  if (fromDelivery) return fromDelivery;
  for (const group of item.usage_views?.groups ?? []) {
    const summary = extractUsageSummary(group.counters);
    if (summary) return summary;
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

function UsageRingCell({ summary, observationState }: { summary?: ParsedUsageSummary; observationState?: string }) {
  if (!summary) {
    if (observationState === "not_applicable") {
      return (
        <span
          className="text-xs text-muted-foreground"
          title="二进制媒体流或无标准 Token 报告的操作，正文观测不适用"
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

  const tooltip = [
    `总计 ${summary.total.toLocaleString("en-US")}`,
    `输入 ${summary.input.toLocaleString("en-US")}`,
    `输出 ${summary.output.toLocaleString("en-US")}`,
    summary.cacheRead > 0 ? `缓存 ${summary.cacheRead.toLocaleString("en-US")} (${summary.cachePct}%)` : "",
    summary.reasoning > 0 ? `思考 ${summary.reasoning.toLocaleString("en-US")}` : "",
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
          <strong className="text-[13px] font-semibold text-foreground">{formatCompactTokens(summary.total)}</strong>
          {summary.cacheRead > 0 && (
            <span className="text-[11.5px] font-medium" style={{ color: "var(--good-fg)" }}>
              缓 {summary.cachePct}%
            </span>
          )}
          {summary.reasoning > 0 && (
            <span className="text-[11.5px] font-medium text-violet-600 dark:text-violet-400">
              思 {formatCompactTokens(summary.reasoning)}
            </span>
          )}
        </div>
        <div className="mt-0.5 text-[11.5px] text-muted-foreground">
          ↑ {formatCompactTokens(summary.input)} · ↓ {formatCompactTokens(summary.output)}
        </div>
      </div>
    </div>
  );
}

function ReasoningEffortBadge({ value }: { value?: string }) {
  const trimmed = value?.trim();
  if (!trimmed) return null;
  return (
    <span
      className="mono-num inline-flex items-center rounded bg-violet-500/10 px-1.5 py-0.5 text-[11px] font-medium text-violet-700 dark:text-violet-300"
      title={`推理等级：${trimmed}`}
    >
      {trimmed}
    </span>
  );
}

function CallerIdentityCell({ callerId, keys }: { callerId?: string; keys?: GatewayKey[] }) {
  if (!callerId) return <span className="text-muted-foreground">—</span>;
  const matched = keys?.find((entry) => entry.id === callerId);
  if (matched) {
    const displayName = matched.display_name?.trim();
    return <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <span className={displayName ? "font-medium text-foreground" : "text-muted-foreground"}>
        {displayName || "Key"}
      </span>
      <IdPill id={callerId} />
    </span>;
  }
  return <span className="mono-num whitespace-nowrap text-xs text-muted-foreground">Key #{callerId}</span>;
}

function ResourceIdFilter<T extends Item>({
  label,
  allLabel,
  manualOptionLabel,
  manualPlaceholder,
  items,
  isPending,
  formatOption,
  value,
  onChange,
}: {
  label: string;
  allLabel: string;
  manualOptionLabel: string;
  manualPlaceholder: string;
  items?: T[];
  isPending: boolean;
  formatOption: (item: T) => string;
  value: string;
  onChange: (next: string) => void;
}) {
  const [manualChosen, setManualChosen] = useState(false);
  const [searchOpen, setSearchOpen] = useState(false);
  const [keyword, setKeyword] = useState("");
  const manualInputRef = useRef<HTMLInputElement>(null);

  const list = items ?? [];
  const existsInList = !!value && list.some((entry) => entry.id === value);
  const isManual = manualChosen || (!!value && !isPending && !existsInList);

  const normalizedQuery = keyword.trim().toLowerCase();
  const filteredItems = normalizedQuery
    ? list.filter((entry) =>
      entry.id === value ||
      entry.id.toLowerCase().includes(normalizedQuery) ||
      nameOf(entry).toLowerCase().includes(normalizedQuery) ||
      formatOption(entry).toLowerCase().includes(normalizedQuery))
    : list;

  const showSearchInput = !isManual && (searchOpen || list.length > 6);

  return <div className="field">
    <div className="flex items-center justify-between gap-2">
      <span>{label}</span>
      {!isManual && list.length > 0 && list.length <= 6 && (
        <button
          type="button"
          className="inline-flex items-center gap-1 text-xs font-normal text-muted-foreground hover:text-foreground"
          onClick={() => {
            setSearchOpen((prev) => {
              if (prev) setKeyword("");
              return !prev;
            });
          }}
        >
          <Search size={12} />{searchOpen ? "收起搜索" : "搜索"}
        </button>
      )}
    </div>

    {showSearchInput && (
      <input
        type="search"
        aria-label={`搜索${label}`}
        placeholder={`搜索${label}名称或 #编号…`}
        value={keyword}
        onChange={(event) => setKeyword(event.target.value)}
      />
    )}

    <select
      aria-label={label}
      value={isManual ? "__manual__" : value}
      onChange={(event) => {
        const next = event.target.value;
        if (next === "__manual__") {
          setManualChosen(true);
          if (existsInList) onChange("");
          requestAnimationFrame(() => manualInputRef.current?.focus());
        } else {
          setManualChosen(false);
          onChange(next);
        }
      }}
    >
      <option value="">{isPending && !list.length ? `正在读取${label}…` : allLabel}</option>
      {filteredItems.map((entry) => (
        <option key={entry.id} value={entry.id}>
          {formatOption(entry)}
        </option>
      ))}
      <option value="__manual__">{manualOptionLabel}</option>
    </select>

    {isManual && (
      <div className="flex items-center gap-1.5">
        <input
          ref={manualInputRef}
          type="text"
          inputMode="numeric"
          pattern="[0-9]*"
          aria-label={manualPlaceholder}
          placeholder={manualPlaceholder}
          value={value}
          onChange={(event) => onChange(event.target.value.trim())}
        />
        <Button
          variant="quiet"
          title="返回下拉列表选择"
          aria-label="返回下拉列表选择"
          onClick={() => {
            setManualChosen(false);
            onChange("");
          }}
        >
          <X size={14} />
        </Button>
      </div>
    )}
  </div>;
}

export function ObservationsPage() {
  const [initialFilters] = useState<Filters>(() => createPresetFilters(DEFAULT_TIME_PRESET));
  const [draft, setDraft] = useState<Filters>(initialFilters);
  const [filters, setFilters] = useState<Filters>(initialFilters);
  const [timeMode, setTimeMode] = useState<ActiveTimeMode>(DEFAULT_TIME_PRESET);
  const [showTimeDetails, setShowTimeDetails] = useState(false);
  const [requestCursors, setRequestCursors] = useState<(string | undefined)[]>([undefined]);
  const [attemptCursors, setAttemptCursors] = useState<(string | undefined)[]>([undefined]);

  const [selection, setSelection] = useState<string>();
  const [drawerTab, setDrawerTab] = useState<DrawerTab>("usage");
  const [byAttempt, setByAttempt] = useState(false);
  const [onlyInFlight, setOnlyInFlight] = useState(false);
  const [autoRefresh, setAutoRefresh] = useState(false);

  const [statsView, setStatsView] = useState<"delivery" | "all">("delivery");
  const [groupBy, setGroupBy] = useState<GroupByDimension>("upstream");
  const [showStatsDetail, setShowStatsDetail] = useState(false);
  const [showClearPanel, setShowClearPanel] = useState(false);
  const [copiedId, setCopiedId] = useState<string>();

  const [clearUntil, setClearUntil] = useState("");
  const [clearScope, setClearScope] = useState<"main" | "text">("text");
  const clear = useOperation<ClearResult>();
  const clearProblemModal = useProblemModal(clear.error);

  const drawerHeadingRef = useRef<HTMLHeadingElement>(null);
  const inFlightDiagRef = useRef<HTMLDivElement>(null);
  const pendingFocusDrawer = useRef(false);
  const [inFlightDiagRequest, setInFlightDiagRequest] = useState<{ id: string; seq: number }>();
  const tabsBaseId = useId();

  const requestPage = requestCursors.length;
  const attemptPage = attemptCursors.length;
  const requestCursor = requestCursors[requestCursors.length - 1];
  const attemptCursor = attemptCursors[attemptCursors.length - 1];
  const isFirstPage = byAttempt ? attemptPage === 1 : requestPage === 1;
  const activePresetDurationMs = presetDurationMs(timeMode);

  const gatewayKeysQuery = useQuery(listQuery<GatewayKey>("/gateway-keys"));
  const upstreamsQuery = useQuery({
    ...listQuery<Upstream>("/upstreams"),
    enabled: byAttempt,
  });
  const credentialsQuery = useQuery({
    ...listQuery<Credential>("/credentials"),
    enabled: byAttempt,
  });
  const profilesQuery = useQuery({
    ...listQuery<Item>("/request-profiles"),
    enabled: !byAttempt && !!selection,
  });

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

  const stats = useQuery({
    queryKey: ["observation-stats", filters, byAttempt, statsView],
    refetchInterval: pollInterval,
    queryFn: ({ signal }) => {
      const path = byAttempt ? "/observations/attempts/stats?" : "/observations/stats?view=" + statsView + "&";
      return api<{ stats: StatsPayload; coverage?: unknown }>(path + queryFilter(filters, byAttempt), { signal });
    },
  });

  const breakdownQuery = useQuery({
    queryKey: ["observation-attempts-breakdown", filters, groupBy],
    enabled: byAttempt,
    refetchInterval: pollInterval,
    queryFn: ({ signal }) =>
      api<{ stats: StatsPayload; breakdown?: AttemptBreakdown; coverage?: unknown }>(
        "/observations/attempts/stats?group_by=" + encodeURIComponent(groupBy) + "&" + queryFilter(filters, true),
        { signal },
      ),
  });

  useEffect(() => {
    if (!autoRefresh || !isFirstPage || activePresetDurationMs <= 0) return;
    const id = window.setInterval(() => {
      const nextSince = toLocalDateTimeInput(new Date(Date.now() - activePresetDurationMs));
      setFilters((prev) => (prev.since === nextSince && prev.until === "" ? prev : { ...prev, since: nextSince, until: "" }));
      setDraft((prev) => (prev.since === nextSince && prev.until === "" ? prev : { ...prev, since: nextSince, until: "" }));
    }, 15_000);
    return () => window.clearInterval(id);
  }, [autoRefresh, isFirstPage, activePresetDurationMs]);

  const items = query.data?.items ?? [];
  const attemptItems = attempts.data?.items ?? [];
  const rawInFlightItems = inFlightQuery.data?.items ?? [];

  const savedRequestIds = new Set(items.map((item) => item.id));
  const reasoningEffortFilter = filters.reasoning_effort.trim();
  const modelFilter = filters.model.trim();
  const outcomeFilter = filters.outcome.trim();
  const liveInFlightRequests = rawInFlightItems.filter((item) => {
    if (savedRequestIds.has(item.id)) return false;
    if (outcomeFilter) return false;
    if (modelFilter && (item.model ?? "").trim() !== modelFilter) return false;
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
  const coverage = (stats.data ?? (byAttempt ? attempts.data : query.data))?.coverage;
  const knownGaps = parseKnownGaps(coverage);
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

  function applyTimePreset(preset: { key: TimePresetKey; durationMs: number }) {
    const nextFilters = createPresetFilters(preset.key, draft);
    setTimeMode(preset.key);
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
    setDraft(nextFilters);
    setSelection(undefined);
    setOnlyInFlight(false);
    resetPagination();
    setFilters(nextFilters);
  }

  async function refresh() {
    if (isFirstPage && activePresetDurationMs > 0) {
      const nextSince = toLocalDateTimeInput(new Date(Date.now() - activePresetDurationMs));
      if (nextSince !== filters.since || filters.until !== "") {
        const nextFilters: Filters = { ...filters, since: nextSince, until: "" };
        setFilters(nextFilters);
        setDraft((prev) => (prev.since === filters.since && prev.until === filters.until ? { ...prev, since: nextSince, until: "" } : prev));
        clear.clearError();
        await inFlightQuery.refetch();
        return;
      }
    }
    const [result] = await Promise.all([
      byAttempt ? attempts.refetch() : query.refetch(),
      inFlightQuery.refetch(),
      stats.refetch(),
      byAttempt ? breakdownQuery.refetch() : Promise.resolve(),
    ]);
    if (result.isSuccess) clear.clearError();
  }

  const aggregatedStats = aggregateGenerationStats(stats.data?.stats.groups);
  const aggregatedSummary = aggregatedStats.summary;
  const aggregatedSemantics = aggregatedStats.semanticsList;

  return <>
    <PageHeader
      title="用量与观测"
      description="直出当前筛选范围的用量汇总与单请求 Token 消耗；支持按上游 / 凭据切入 Attempt 排查与诊断文本（策略与上游错误）查看。"
      actions={<>
        <Button
          variant={showClearPanel ? "default" : "outline"}
          aria-pressed={showClearPanel}
          aria-expanded={showClearPanel}
          onClick={() => setShowClearPanel((prev) => !prev)}
        >
          <Eraser size={14} />清理历史记录…
        </Button>
        <Button
          variant={autoRefresh ? "default" : "outline"}
          aria-pressed={autoRefresh}
          title={autoRefresh ? "每 3 秒自动刷新在途与观测列表，点击暂停" : "开启后每 3 秒自动刷新在途与观测列表"}
          onClick={() => setAutoRefresh((prev) => !prev)}
        >
          <Activity size={14} className={autoRefresh ? "animate-pulse" : undefined} />
          {autoRefresh ? "自动刷新 3s" : "自动刷新"}
        </Button>
        <RefreshButton
          busy={(byAttempt ? attempts.isFetching : query.isFetching) || inFlightQuery.isFetching || stats.isFetching}
          onClick={() => void refresh()}
        />
      </>}
    />

    <div className="section-stack">
      <CoverageBanner value={coverage} />

      {/* 顶部常驻用量概览条 */}
      <Panel>
        <div className="grid gap-3 p-4">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <span className="text-[13px] font-semibold text-foreground">
                {byAttempt ? "Attempt 尝试用量汇总" : "当前筛选范围用量汇总"}
              </span>
              {knownGaps.length === 0 && (
                <span
                  role="status"
                  title="统计与列表仅涵盖已落库样本；当前所选时段未发现已知队列丢弃或写入缺口（样本不作计费级全覆盖承诺）。"
                  className="inline-flex items-center gap-1.5 rounded-full border border-border bg-muted/50 px-2 py-0.5 text-[11.5px] text-muted-foreground"
                >
                  <span className="h-1.5 w-1.5 rounded-full" style={{ background: "var(--good-fg)" }} />
                  未发现写入缺口 · 样本参考
                </span>
              )}
              {aggregatedSemantics.length === 1 && (
                <span className="inline-flex items-center rounded-full border border-border bg-muted/40 px-2 py-0.5 text-[11.5px] text-foreground">
                  计量分组：{groupLabels[aggregatedSemantics[0]] ?? aggregatedSemantics[0]}
                </span>
              )}
              {aggregatedSemantics.length > 1 && (
                <span
                  title="不同协议的输入/缓存口径略有差异，此处为实际生成类分组的参考合计；精确分组见右侧计量明细。"
                  className="inline-flex items-center rounded-full border border-border bg-muted/40 px-2 py-0.5 text-[11.5px] text-foreground"
                >
                  参考合计 · 含 {aggregatedSemantics.length} 种计量语义
                </span>
              )}
              {aggregatedSemantics.length === 0 && !!stats.data?.stats.groups.length && (
                <span
                  title="当前筛选范围仅包含非文本生成操作分组，不并入文本生成 Tokens 合计；可点击右侧「计量明细」查看各语义组。"
                  className="inline-flex items-center rounded-full border border-border bg-muted/40 px-2 py-0.5 text-[11.5px] text-muted-foreground"
                >
                  含 {stats.data.stats.groups.length} 组非文本生成计量 · 见右侧明细
                </span>
              )}
              {!!stats.data?.stats.unknown_start && (
                <Badge tone="neutral">尝试开始时间未知 {stats.data.stats.unknown_start} 项</Badge>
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
              {!!stats.data?.stats.groups.length && (
                <Button
                  variant="quiet"
                  className="!min-h-7 !px-2 !py-0.5 !text-xs"
                  aria-expanded={showStatsDetail}
                  onClick={() => setShowStatsDetail((prev) => !prev)}
                >
                  {showStatsDetail ? <>收起明细 <ChevronUp size={13} /></> : <>计量明细 <ChevronDown size={13} /></>}
                </Button>
              )}
            </div>
          </div>

          {stats.isLoading && <Loading />}
          {stats.error && <ErrorNotice error={stats.error} reload={() => void stats.refetch()} />}

          {stats.data && (
            <>
              <div className="grid grid-cols-2 gap-2.5 md:grid-cols-4">
                <div className="rounded-[8px] border border-border bg-muted/25 px-3.5 py-2.5">
                  <div className="text-xs text-muted-foreground">{byAttempt ? "已保存尝试" : "已保存请求"}</div>
                  <div className="mt-1 flex items-baseline gap-2">
                    <span className="mono-num text-lg font-semibold text-foreground">{stats.data.stats.count}</span>
                    {!!stats.data.stats.unclassified && (
                      <span className="text-[11.5px] text-muted-foreground">
                        含 {stats.data.stats.unclassified} 项待核实
                      </span>
                    )}
                  </div>
                </div>
                <div className="rounded-[8px] border border-border bg-muted/25 px-3.5 py-2.5">
                  <div className="text-xs text-muted-foreground">输入 Tokens</div>
                  <div className="mt-1 flex items-baseline gap-2">
                    <span
                      className="mono-num text-lg font-semibold text-foreground"
                      title={aggregatedSummary ? aggregatedSummary.input.toLocaleString("en-US") : undefined}
                    >
                      {aggregatedSummary ? formatCompactTokens(aggregatedSummary.input) : "—"}
                    </span>
                    {aggregatedSummary && (
                      <span className="mono-num text-[11.5px] text-muted-foreground">
                        总计 {formatCompactTokens(aggregatedSummary.total)}
                      </span>
                    )}
                  </div>
                </div>
                <div className="rounded-[8px] border border-border bg-muted/25 px-3.5 py-2.5">
                  <div className="text-xs text-muted-foreground">输出 Tokens</div>
                  <div className="mt-1 flex items-baseline gap-2">
                    <span
                      className="mono-num text-lg font-semibold text-foreground"
                      title={aggregatedSummary ? aggregatedSummary.output.toLocaleString("en-US") : undefined}
                    >
                      {aggregatedSummary ? formatCompactTokens(aggregatedSummary.output) : "—"}
                    </span>
                    {aggregatedSummary && aggregatedSummary.reasoning > 0 && (
                      <span className="mono-num text-[11.5px] text-muted-foreground">
                        含思考 {formatCompactTokens(aggregatedSummary.reasoning)}
                      </span>
                    )}
                  </div>
                </div>
                <div className="rounded-[8px] border border-border bg-muted/25 px-3.5 py-2.5">
                  <div className="text-xs text-muted-foreground">缓存命中 Tokens</div>
                  <div className="mt-1 flex items-baseline gap-2">
                    <span
                      className="mono-num text-lg font-semibold text-foreground"
                      title={aggregatedSummary && aggregatedSummary.cacheRead > 0 ? aggregatedSummary.cacheRead.toLocaleString("en-US") : undefined}
                    >
                      {aggregatedSummary && aggregatedSummary.cacheRead > 0 ? formatCompactTokens(aggregatedSummary.cacheRead) : "—"}
                    </span>
                    {aggregatedSummary && aggregatedSummary.cacheRead > 0 && (
                      <span className="mono-num text-[11.5px] font-medium" style={{ color: "var(--good-fg)" }}>
                        命中率 {aggregatedSummary.cachePct}%
                      </span>
                    )}
                  </div>
                </div>
              </div>

              {(stats.data.stats.outcomes || stats.data.stats.latency) && (
                <div className="flex flex-wrap items-center justify-between gap-2.5 border-t border-border pt-2.5 text-xs">
                  {stats.data.stats.outcomes && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      {(() => {
                        const o = stats.data.stats.outcomes;
                        const rate = formatSuccessRate(o);
                        return <>
                          {rate && <Badge tone="good" dot={false} className="mono-num">成功率 {rate}</Badge>}
                          <Badge tone={o.success_2xx > 0 ? "good" : "neutral"} dot={false} className="mono-num">2xx {o.success_2xx}</Badge>
                          {o.rate_limited_429 > 0 && <Badge tone="warn" dot={false} className="mono-num">429 {o.rate_limited_429}</Badge>}
                          {o.client_4xx > 0 && <Badge tone="warn" dot={false} className="mono-num">4xx {o.client_4xx}</Badge>}
                          {o.server_or_transport > 0 && <Badge tone="danger" dot={false} className="mono-num">5xx/传输 {o.server_or_transport}</Badge>}
                          {o.canceled > 0 && <Badge tone="neutral" dot={false} className="mono-num">取消 {o.canceled}</Badge>}
                        </>;
                      })()}
                    </div>
                  )}
                  {stats.data.stats.latency && (
                    <div className="mono-num flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
                      <span>
                        TTFB <strong className="text-foreground">{formatDurationMs(stats.data.stats.latency.ttfb_p50_ms)}</strong>
                        {" / "}{formatDurationMs(stats.data.stats.latency.ttfb_p95_ms)}
                      </span>
                      <span>
                        TTFT <strong className="text-foreground">{formatDurationMs(stats.data.stats.latency.ttft_p50_ms)}</strong>
                        {" / "}{formatDurationMs(stats.data.stats.latency.ttft_p95_ms)}
                      </span>
                      <span>
                        总耗时 <strong className="text-foreground">{formatDurationMs(stats.data.stats.latency.duration_p50_ms)}</strong>
                        {" / "}{formatDurationMs(stats.data.stats.latency.duration_p95_ms)}
                      </span>
                    </div>
                  )}
                </div>
              )}

              {showStatsDetail && !!stats.data.stats.groups.length && (
                <div className="grid gap-3 border-t border-border pt-3">
                  {stats.data.stats.groups.map((group) => (
                    <div className="grid gap-2" key={group.semantics}>
                      <h3 className="text-[12.5px] font-semibold text-muted-foreground">
                        {groupLabels[group.semantics] ?? group.semantics}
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

      {/* 紧凑筛选栏 */}
      <Panel>
        <form
          className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-3 p-4"
          onSubmit={(event) => {
            event.preventDefault();
            if (timeRangeError) {
              setShowTimeDetails(true);
              return;
            }
            const normalized: Filters = { ...draft, limit: normalizeLimit(draft.limit) };
            setDraft(normalized);
            setSelection(undefined);
            resetPagination();
            setFilters(normalized);
          }}
        >
          <div className="flex flex-wrap items-center justify-between gap-2.5 border-b border-border pb-3">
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
                aria-expanded={showTimeDetails}
                className={"!min-h-7.5 !px-2.5 !py-1 !text-xs" + (timeMode === "custom" ? " catalog-range-active" : "")}
                onClick={() => setShowTimeDetails((prev) => !prev)}
              >
                <CalendarClock size={13} />
                精确起止
              </Button>
            </div>

            <Button
              variant={byAttempt ? "default" : "outline"}
              aria-pressed={byAttempt}
              className="!min-h-7.5 !px-3 !py-1 !text-xs"
              onClick={() => {
                const nextByAttempt = !byAttempt;
                const validSet = nextByAttempt ? validAttemptOutcomes : validRequestOutcomes;
                setSelection(undefined);
                resetPagination();
                setDraft((prev) => (prev.outcome && !validSet.has(prev.outcome) ? { ...prev, outcome: "" } : prev));
                setFilters((prev) => (prev.outcome && !validSet.has(prev.outcome) ? { ...prev, outcome: "" } : prev));
                setByAttempt(nextByAttempt);
              }}
            >
              <Filter size={13} />
              {byAttempt ? "当前：Attempt 排查模式（点击返回请求）" : "按上游 / 凭据排查 (Attempts)"}
            </Button>
          </div>

          <div className={byAttempt
            ? "grid grid-cols-1 items-end gap-3 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-7"
            : "grid grid-cols-1 items-end gap-3 sm:grid-cols-2 lg:grid-cols-5"}>
            <ResourceIdFilter
              label="调用方（网关 Key）"
              allLabel="全部调用方（网关 Key）"
              manualOptionLabel="手动输入历史调用方编号…"
              manualPlaceholder="输入历史调用方数字编号…"
              items={gatewayKeysQuery.data}
              isPending={gatewayKeysQuery.isPending}
              formatOption={(key) => `${nameOf(key)} (Key #${key.id})`}
              value={draft.caller_id}
              onChange={(caller_id) => setDraft({ ...draft, caller_id })}
            />

            {!byAttempt && (
              <Field label="请求模型">
                <input
                  placeholder="精确匹配请求 model…"
                  value={draft.model}
                  onChange={(event) => setDraft({ ...draft, model: event.target.value })}
                />
              </Field>
            )}

            {byAttempt && <>
              <ResourceIdFilter
                label="上游接入"
                allLabel="全部上游接入"
                manualOptionLabel="手动输入历史上游编号…"
                manualPlaceholder="输入历史上游数字编号…"
                items={upstreamsQuery.data}
                isPending={upstreamsQuery.isPending}
                formatOption={(upstream) => `${nameOf(upstream)} (#${upstream.id})`}
                value={draft.upstream_id}
                onChange={(upstream_id) => setDraft({ ...draft, upstream_id })}
              />

              <ResourceIdFilter
                label="上游凭据"
                allLabel="全部上游凭据"
                manualOptionLabel="手动输入历史凭据编号…"
                manualPlaceholder="输入历史凭据数字编号…"
                items={credentialsQuery.data}
                isPending={credentialsQuery.isPending}
                formatOption={(cred) => `${nameOf(cred)} (#${cred.id})`}
                value={draft.credential_id}
                onChange={(credential_id) => setDraft({ ...draft, credential_id })}
              />

              <Field label="出站 wire_model">
                <input
                  placeholder="精确匹配 wire_model…"
                  value={draft.wire_model}
                  onChange={(event) => setDraft({ ...draft, wire_model: event.target.value })}
                />
              </Field>
            </>}

            <Field label="推理等级">
              <input
                list={tabsBaseId + "-reasoning-effort-options"}
                placeholder="如 low / medium / high…"
                value={draft.reasoning_effort}
                onChange={(event) => setDraft({ ...draft, reasoning_effort: event.target.value })}
              />
              <datalist id={tabsBaseId + "-reasoning-effort-options"}>
                <option value="none" />
                <option value="minimal" />
                <option value="low" />
                <option value="medium" />
                <option value="high" />
                <option value="xhigh" />
                <option value="max" />
              </datalist>
            </Field>

            <Field label="结果">
              <select
                aria-label="结果"
                value={draft.outcome}
                onChange={(event) => setDraft({ ...draft, outcome: event.target.value })}
              >
                {(byAttempt ? attemptOutcomeOptions : requestOutcomeOptions).map((opt) => (
                  <option key={opt.value || "__all__"} value={opt.value}>{opt.label}</option>
                ))}
              </select>
            </Field>

            <div className="form-actions">
              <Button type="submit">查询观测</Button>
              {(hasActiveFilter(draft, timeMode, byAttempt) || hasActiveFilter(filters, timeMode, byAttempt) || onlyInFlight) && (
                <Button variant="quiet" onClick={resetAllFilters}>
                  <RotateCcw size={13} />重置
                </Button>
              )}
            </div>
          </div>

          {(showTimeDetails || timeMode === "custom" || !!timeRangeError) && (
            <div className="grid grid-cols-1 items-start gap-3 rounded-[8px] border border-border bg-muted/35 p-3 sm:grid-cols-2">
              <Field label="开始时间（本地）" error={timeRangeError}>
                <input
                  type="datetime-local"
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
                  value={draft.until}
                  onChange={(event) => {
                    const until = event.target.value;
                    setTimeMode(draft.since || until ? "custom" : "all");
                    setDraft({ ...draft, until });
                  }}
                />
              </Field>
            </div>
          )}
        </form>
      </Panel>

      <ProblemModal
        error={clear.error}
        open={clearProblemModal.open}
        onDismiss={clearProblemModal.dismiss}
        onReload={() => void refresh()}
      />

      {showClearPanel && (
        <Panel
          title="清理历史记录"
          description="按保留范围与截止时刻清理已落库记录；逻辑水位提交后立即对查询生效。"
          actions={<Button variant="quiet" onClick={() => setShowClearPanel(false)}>收起 <X size={14} /></Button>}
        >
          <div className="form">
            {!!clear.error &&
              ((!!clearProblemModal.kind && !clearProblemModal.open) ||
                (clear.blocked && !clearProblemModal.kind) ||
                (clear.error instanceof APIError && clear.error.problem.code === "invalid_input")) && (
                <ErrorNotice error={clear.error} reload={clear.blocked ? () => void refresh() : undefined} />
              )}
            <div className="form-grid">
              <Field label="清理范围">
                <select value={clearScope} onChange={(event) => setClearScope(event.target.value as "main" | "text")}>
                  <option value="text">仅诊断文本（策略与上游错误；保留请求与用量主记录）</option>
                  <option value="main">主记录及其全部关联诊断数据</option>
                </select>
              </Field>
              <Field
                label={<span className="flex flex-wrap items-center justify-between gap-2">
                  <span>截止时间（本地）</span>
                  <button
                    type="button"
                    className="text-xs font-normal text-primary hover:underline"
                    onClick={() => setClearUntil(toLocalDateTimeInput(new Date(), true))}
                  >
                    填入当前时刻
                  </button>
                </span>}
                hint="按请求开始时间清理早于或等于该时刻的记录（不可晚于当前系统时间，精确到秒）。"
              >
                <input
                  type="datetime-local"
                  step="1"
                  value={clearUntil}
                  onChange={(event) => setClearUntil(event.target.value)}
                />
              </Field>
            </div>
            <div className="form-actions">
              <Confirm
                label="执行清理"
                title="确认清理历史记录"
                description="所选范围内早于或等于截止时间的历史观测记录将被永久清理且不可恢复，请确认范围与截止时间。"
                disabled={!clearUntil || clear.busy || clear.blocked}
                onConfirm={() =>
                  void clear.run(
                    () =>
                      api<ClearResult>("/observations/clear", {
                        method: "POST",
                        body: { scope: clearScope, until: new Date(clearUntil).toISOString() },
                      }),
                    async (result) => {
                      const description = `逻辑清理 ${result.logical_complete ? "完成" : "待核实"} · 物理空间回收 ${result.physical_complete ? "完成" : "待核实"}`;
                      if (result.logical_complete && result.physical_complete) {
                        toast.success("历史观测清理已提交", { description });
                      } else {
                        toast.warn("历史观测清理已提交（部分回收待核实）", { description });
                      }
                      await refresh();
                    },
                    (err) => {
                      const blocking = classifyBlockingProblem(err);
                      const isValidation = err instanceof APIError && err.problem.code === "invalid_input";
                      if (!blocking && !isValidation) {
                        notifyError(err, { title: "清理历史记录失败" });
                      }
                    },
                  )}
              />
            </div>
          </div>
        </Panel>
      )}

      {!byAttempt && (
        <Panel
          title={onlyInFlight ? "当前在途请求" : "请求列表"}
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
                title={onlyInFlight ? "点击恢复显示全部（已保存 + 在途）" : "点击仅查看当前在途请求（不受时间范围与条数上限限制）"}
              >
                <span className="badge-dot animate-pulse" aria-hidden="true" />
                {onlyInFlight ? `仅看在途 ${inFlightRequestCount} · 返回全部` : `在途 ${inFlightRequestCount}`}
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
                    含 <strong className="mono-num text-foreground">{visibleInFlightRequests}</strong> 条在途 · 来自进程内存，不计入上方统计与保存覆盖
                    {inFlightQuery.data?.truncated
                      ? `；在途快照已截断至 ${inFlightQuery.data.items.length} / ${inFlightQuery.data.total} 条`
                      : ""}
                  </span>
                )}
                {!onlyInFlight && inFlightQuery.error && (
                  <span style={{ color: "var(--warn-fg)" }}>
                    {visibleInFlightRequests > 0 ? "· " : ""}在途快照读取失败，仅展示已保存记录
                  </span>
                )}
              </span>
            </div>
          )}
          {onlyInFlight && inFlightQuery.data && !requestRows.length && (
            <Empty>
              <div className="grid justify-items-center gap-2.5">
                <span>当前无符合筛选条件的在途请求</span>
                <Button variant="outline" onClick={() => setOnlyInFlight(false)}>
                  返回全部请求列表
                </Button>
              </div>
            </Empty>
          )}
          {!onlyInFlight && query.data && !requestRows.length && <Empty>暂无符合筛选条件的已保存或进行中请求</Empty>}
          {!!requestRows.length && (
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th scope="col">时间 / 请求</th>
                    <th scope="col">调用方</th>
                    <th scope="col">模型 / 操作</th>
                    <th scope="col">用量 (Tokens)</th>
                    <th scope="col">耗时 / 速度</th>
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
                                  title={`点击复制完整请求 ID: #${live.id}`}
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
                                {displayModel ? (
                                  <code className="text-xs font-semibold text-foreground">{displayModel}</code>
                                ) : (
                                  <span className="text-xs text-muted-foreground">—</span>
                                )}
                                <ReasoningEffortBadge value={live.reasoning_effort ?? ca?.reasoning_effort} />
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
                                    title="流式响应 (SSE)"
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
                                    <span title={`进程内运行态 · 阶段: ${live.stage}`}>
                                      <Badge tone="good">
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
                      totalMs != null ? `总耗时: ${formatDurationMs(totalMs)}` : "",
                      primaryAttempt?.ttfb_ms != null ? `TTFB: ${formatDurationMs(primaryAttempt.ttfb_ms)}` : "",
                      primaryAttempt?.ttft_ms != null ? `TTFT: ${formatDurationMs(primaryAttempt.ttft_ms)}` : "",
                      tpsLabel ? `估算输出速率: ${tpsLabel}（基于输出 Token 与 总耗时 - TTFT）` : "",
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
                                title={`点击复制完整请求 ID: #${item.id}`}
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
                              {item.model ? (
                                <code className="text-xs font-semibold text-foreground">{item.model}</code>
                              ) : (
                                <span className="text-xs text-muted-foreground">—</span>
                              )}
                              <ReasoningEffortBadge value={item.reasoning_effort} />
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
                                  title="流式响应 (SSE)"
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
                            return (
                              <div className="inline-flex flex-col items-end gap-1">
                                <div className="inline-flex flex-wrap items-center justify-end gap-2">
                                  <span title={"阶段: " + item.stage + (gatewayError ? ` · 错误码: ${gatewayError.code}` : "")}>
                                    <Badge tone={stageInfo.tone}>{stageInfo.label}</Badge>
                                  </span>
                                  <span className="mono-num text-xs text-muted-foreground">{attemptCount} 次尝试</span>
                                </div>
                                {gatewayError && (
                                  <div
                                    className="inline-flex max-w-64 items-center gap-1.5 text-[11.5px] text-muted-foreground"
                                    title={`网关错误码: ${gatewayError.code}${gatewayError.status != null ? ` (HTTP ${gatewayError.status})` : ""}`}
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
                                {!gatewayError && primaryAttempt?.upstream_error_code && (
                                  <div
                                    className="mono-num max-w-60 truncate text-[11px] text-muted-foreground"
                                    title={`上游结构化错误码: ${primaryAttempt.upstream_error_code}`}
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

      {selectedInFlight && (
        <>
          <div
            aria-hidden="true"
            className="fixed inset-0 z-40 bg-black/30 backdrop-blur-[1px]"
            onClick={() => setSelection(undefined)}
          />
          <aside
            aria-label={`在途请求 #${selectedInFlight.id} 快照`}
            className="fixed inset-y-0 right-0 z-50 flex w-full max-w-xl flex-col border-l border-border bg-card"
            style={{ boxShadow: "var(--shadow)" }}
          >
            <div className="border-b border-border px-5 py-4">
              <div className="flex items-start justify-between gap-2">
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <h2
                      ref={drawerHeadingRef}
                      tabIndex={-1}
                      title={`#${selectedInFlight.id}`}
                      className="mono-num truncate text-[14.5px] font-semibold outline-none"
                    >
                      请求 #{selectedInFlight.id}
                    </h2>
                    <Badge tone="good">
                      进行中 · {resolveInFlightRequestLabel(selectedInFlight)}
                    </Badge>
                  </div>
                  <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                    <DateTime value={selectedInFlight.started_at} />
                    {selectedInFlight.operation && <span>{formatOperationLabel(selectedInFlight.operation)}</span>}
                    {selectedInFlight.model && <code>{selectedInFlight.model}</code>}
                    <ReasoningEffortBadge value={selectedInFlight.reasoning_effort ?? selectedInFlight.current_attempt?.reasoning_effort} />
                    <span className="mono-num">已耗时 {formatDurationMs(selectedInFlight.elapsed_ms)}</span>
                  </div>
                </div>
                <Button
                  variant="outline"
                  className="!min-h-7.5 shrink-0 !px-2.5 !py-1 !text-xs"
                  aria-label="关闭详情"
                  onClick={() => setSelection(undefined)}
                >
                  关闭 <X size={13} />
                </Button>
              </div>

              <div className="mt-2.5 flex flex-wrap items-center gap-2 text-xs">
                {selectedInFlight.caller_id && (
                  gatewayKeysQuery.data?.some((k) => k.id === selectedInFlight.caller_id)
                    ? <ResourceReference category="gateway-keys" id={selectedInFlight.caller_id} prefix="调用方:" chip />
                    : <span className="id-pill">调用方: Key #{selectedInFlight.caller_id}</span>
                )}
                {selectedInFlight.request_profile_id && (
                  !profilesQuery.data || profilesQuery.data.some((p) => p.id === selectedInFlight.request_profile_id)
                    ? <ResourceReference category="request-profiles" id={selectedInFlight.request_profile_id} prefix="请求配置:" chip />
                    : <span className="id-pill">请求配置 #{selectedInFlight.request_profile_id}</span>
                )}
              </div>
            </div>

            <div className="min-w-0 flex-1 overflow-y-auto p-5">
              {(() => {
                const completedAttempts = [...(selectedInFlight.completed_attempts ?? [])]
                  .sort((a, b) => a.ordinal - b.ordinal);
                const diagCount = selectedInFlight.diagnostic_count ?? 0;
                const showDiagCard = diagCount > 0 || !!selectedInFlight.has_diagnostic_text;
                const activeOrdinal = selectedInFlight.current_attempt?.ordinal;
                const activePhaseText = selectedInFlight.current_attempt
                  ? `正执行 #${activeOrdinal} · ${resolveInFlightPhaseLabel(selectedInFlight.current_attempt.phase)}`
                  : selectedInFlight.stage === "waiting_retry"
                    ? "等待下次重试"
                    : "等待发起尝试";
                return (
                  <div className="grid gap-4">
                    <div
                      role="status"
                      className="rounded-[8px] border border-border bg-muted/40 px-3.5 py-2.5 text-xs leading-relaxed text-muted-foreground"
                    >
                      当前展示的是进程内存中的只读运行态快照，实时包含当前活跃尝试、历史重试记录与结构化错误信息，不计入上方统计与保存覆盖；若已开启错误诊断文本采集，可在下方按需加载在途诊断片段。请求结束落库后仍可无缝继续查看。
                    </div>

                    <div className={showDiagCard ? "grid grid-cols-1 gap-2.5 text-xs sm:grid-cols-3" : "grid grid-cols-2 gap-2.5 text-xs"}>
                      <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                        <div className="text-muted-foreground">当前阶段</div>
                        <div className="mt-1 font-medium text-foreground">
                          {inFlightStageLabels[selectedInFlight.stage] || selectedInFlight.stage}
                        </div>
                      </div>
                      <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                        <div className="text-muted-foreground">尝试进度</div>
                        <div className="mt-1 flex flex-wrap items-baseline gap-x-1.5 gap-y-0.5">
                          <span className="mono-num font-medium text-foreground">
                            已完成 {selectedInFlight.attempts_completed} 次
                          </span>
                          <span className="text-[11px] text-muted-foreground">{activePhaseText}</span>
                        </div>
                      </div>
                      {showDiagCard && (
                        <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                          <div className="text-muted-foreground">在途诊断</div>
                          <div className="mt-1 flex flex-wrap items-center gap-1.5">
                            <span className="mono-num font-medium text-foreground">{diagCount} 条</span>
                            {selectedInFlight.has_diagnostic_text && (
                              <Badge tone="warn" dot={false}>含诊断文本</Badge>
                            )}
                          </div>
                        </div>
                      )}
                    </div>

                    {selectedInFlight.current_attempt ? (
                      <section className="grid gap-2" aria-label="当前活跃尝试">
                        <div className="flex items-center justify-between gap-2">
                          <h3 className="text-xs font-semibold text-foreground">当前活跃尝试</h3>
                          <span className="mono-num text-[11px] text-muted-foreground">
                            开始于 <DateTime value={selectedInFlight.current_attempt.started_at} />
                          </span>
                        </div>
                        <article
                          className="grid gap-2.5 rounded-[8px] border border-border p-3.5"
                          style={{ background: "color-mix(in srgb, var(--good-bg) 35%, transparent)" }}
                        >
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <div className="flex flex-wrap items-center gap-2">
                              <span className="id-pill">#{selectedInFlight.current_attempt.ordinal}</span>
                              <Badge tone="good">
                                进行中 · {resolveInFlightPhaseLabel(selectedInFlight.current_attempt.phase)}
                              </Badge>
                              {(() => {
                                const modeInfo = responseModeLabel(selectedInFlight.current_attempt.response_mode);
                                return modeInfo ? <Badge tone={modeInfo.tone} dot={false}>{modeInfo.label}</Badge> : null;
                              })()}
                            </div>
                            {selectedInFlight.current_attempt.status ? (
                              <Badge tone={httpStatusTone(selectedInFlight.current_attempt.status)} dot={false} className="mono-num">
                                HTTP {selectedInFlight.current_attempt.status}
                              </Badge>
                            ) : null}
                          </div>

                          <div className="mono-num flex flex-wrap items-center gap-x-3 gap-y-1 rounded-[6px] border border-border/70 bg-card/70 px-2.5 py-1.5 text-xs text-muted-foreground">
                            <span>已耗时 <strong className="text-foreground">{formatDurationMs(selectedInFlight.current_attempt.elapsed_ms)}</strong></span>
                            {selectedInFlight.current_attempt.ttfb_ms != null && (
                              <span>TTFB <strong className="text-foreground">{formatDurationMs(selectedInFlight.current_attempt.ttfb_ms)}</strong></span>
                            )}
                            {selectedInFlight.current_attempt.response_mode === "sse" && selectedInFlight.current_attempt.ttft_ms != null && (
                              <span>TTFT <strong className="text-foreground">{formatDurationMs(selectedInFlight.current_attempt.ttft_ms)}</strong></span>
                            )}
                          </div>

                          <div className="grid gap-1.5 text-xs sm:grid-cols-2">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-muted-foreground">上游：</span>
                              <ResourceReference category="upstreams" id={selectedInFlight.current_attempt.upstream_id} />
                            </div>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-muted-foreground">凭据：</span>
                              <ResourceReference category="credentials" id={selectedInFlight.current_attempt.credential_id} />
                            </div>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-muted-foreground">出站 model：</span>
                              {selectedInFlight.current_attempt.wire_model ? <code>{selectedInFlight.current_attempt.wire_model}</code> : <span>—</span>}
                              <ReasoningEffortBadge value={selectedInFlight.current_attempt.reasoning_effort} />
                            </div>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-muted-foreground">原生接口：</span>
                              <span>
                                {formatOperationLabel(
                                  `${selectedInFlight.current_attempt.native}/${selectedInFlight.current_attempt.version}/${selectedInFlight.current_attempt.operation}`,
                                )}
                              </span>
                            </div>
                          </div>
                        </article>
                      </section>
                    ) : completedAttempts.length > 0 ? (
                      <div className="rounded-[8px] border border-dashed border-border bg-muted/20 px-3.5 py-2.5 text-xs text-muted-foreground">
                        当前处于重试间隔或收尾阶段，暂无正在执行的上游尝试。
                      </div>
                    ) : (
                      <Empty>该请求尚未发起或正处于两次上游尝试的间隔阶段</Empty>
                    )}

                    {completedAttempts.length > 0 && (
                      <section className="grid gap-2.5" aria-label="历史重试尝试">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <h3 className="text-xs font-semibold text-foreground">
                            历史重试尝试 ({completedAttempts.length})
                          </h3>
                          <span className="text-[11px] text-muted-foreground">按执行顺序 #1 → #{completedAttempts[completedAttempts.length - 1].ordinal}</span>
                        </div>
                        <div className="grid gap-2.5">
                          {completedAttempts.map((attempt) => {
                            const modeInfo = responseModeLabel(attempt.response_mode);
                            return (
                              <article
                                key={attempt.ordinal}
                                className="grid gap-2.5 rounded-[8px] border border-border bg-muted/25 p-3.5"
                              >
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                  <div className="flex flex-wrap items-center gap-2">
                                    <span className="id-pill">#{attempt.ordinal}</span>
                                    {modeInfo && <Badge tone={modeInfo.tone} dot={false}>{modeInfo.label}</Badge>}
                                    <span className="text-xs text-muted-foreground">
                                      <DateTime value={attempt.started_at} />
                                    </span>
                                  </div>
                                  <AttemptStatusBadges
                                    status={attempt.status}
                                    state={attempt.state}
                                    transportError={attempt.transport_error}
                                    transportErrorDetail={attempt.transport_error_detail}
                                    upstreamErrorCode={attempt.upstream_error_code}
                                  />
                                </div>

                                <div className="mono-num flex flex-wrap items-center gap-x-3 gap-y-1 rounded-[6px] border border-border/70 bg-card/70 px-2.5 py-1.5 text-xs text-muted-foreground">
                                  <span>耗时 <strong className="text-foreground">{formatDurationMs(attempt.elapsed_ms)}</strong></span>
                                  {attempt.ttfb_ms != null && (
                                    <span>TTFB <strong className="text-foreground">{formatDurationMs(attempt.ttfb_ms)}</strong></span>
                                  )}
                                  {attempt.response_mode === "sse" && attempt.ttft_ms != null && (
                                    <span>TTFT <strong className="text-foreground">{formatDurationMs(attempt.ttft_ms)}</strong></span>
                                  )}
                                </div>

                                <div className="grid gap-1.5 text-xs sm:grid-cols-2">
                                  <div className="flex flex-wrap items-center gap-1.5">
                                    <span className="text-muted-foreground">上游：</span>
                                    <ResourceReference category="upstreams" id={attempt.upstream_id} />
                                  </div>
                                  <div className="flex flex-wrap items-center gap-1.5">
                                    <span className="text-muted-foreground">凭据：</span>
                                    <ResourceReference category="credentials" id={attempt.credential_id} />
                                  </div>
                                  <div className="flex flex-wrap items-center gap-1.5">
                                    <span className="text-muted-foreground">出站 model：</span>
                                    {attempt.wire_model ? <code>{attempt.wire_model}</code> : <span>—</span>}
                                    <ReasoningEffortBadge value={attempt.reasoning_effort} />
                                  </div>
                                  <div className="flex flex-wrap items-center gap-1.5">
                                    <span className="text-muted-foreground">原生接口：</span>
                                    <span>
                                      {formatOperationLabel(`${attempt.native}/${attempt.version}/${attempt.operation}`)}
                                    </span>
                                  </div>
                                </div>

                                {attempt.has_diagnostic_text && (
                                  <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border/70 pt-2">
                                    <Badge tone="warn" dot={false}>已采集错误文本</Badge>
                                    <Button
                                      variant="outline"
                                      className="!min-h-7 !px-2.5 !py-0.5 !text-xs"
                                      onClick={() => {
                                        setInFlightDiagRequest((prev) => ({ id: selectedInFlight.id, seq: (prev?.seq ?? 0) + 1 }));
                                        inFlightDiagRef.current?.scrollIntoView({ behavior: "smooth", block: "nearest" });
                                      }}
                                    >
                                      查看在途诊断
                                    </Button>
                                  </div>
                                )}
                              </article>
                            );
                          })}
                        </div>
                      </section>
                    )}

                    <section
                      ref={inFlightDiagRef}
                      aria-label="在途诊断与错误"
                      className="grid gap-2.5 rounded-[8px] border border-border bg-muted/20 p-3.5"
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-2">
                          <h3 className="text-xs font-semibold text-foreground">在途诊断与错误文本</h3>
                          {diagCount > 0 && (
                            <Badge tone="neutral" dot={false} className="mono-num">
                              {diagCount} 条
                            </Badge>
                          )}
                          {selectedInFlight.has_diagnostic_text && (
                            <Badge tone="warn" dot={false}>含诊断文本</Badge>
                          )}
                        </div>
                      </div>
                      <Diagnostics
                        key={selectedInFlight.id}
                        id={selectedInFlight.id}
                        inFlight
                        autoLoadSeq={inFlightDiagRequest?.id === selectedInFlight.id ? inFlightDiagRequest.seq : 0}
                      />
                    </section>
                  </div>
                );
              })()}
            </div>
          </aside>
        </>
      )}

      {selected && (
        <>
          <div
            aria-hidden="true"
            className="fixed inset-0 z-40 bg-black/30 backdrop-blur-[1px]"
            onClick={() => setSelection(undefined)}
          />
          <aside
            aria-label={`请求 #${selected.id} 详情`}
            className="fixed inset-y-0 right-0 z-50 flex w-full max-w-xl flex-col border-l border-border bg-card"
            style={{ boxShadow: "var(--shadow)" }}
          >
            <div className="border-b border-border px-5 py-4">
              <div className="flex items-start justify-between gap-2">
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-2">
                    <h2
                      ref={drawerHeadingRef}
                      tabIndex={-1}
                      title={`#${selected.id}`}
                      className="mono-num truncate text-[14.5px] font-semibold outline-none"
                    >
                      请求 #{selected.id}
                    </h2>
                    <Badge tone={resolveRequestStage(selected).tone}>
                      {resolveRequestStage(selected).label}
                    </Badge>
                  </div>
                  <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                    <DateTime value={selected.started_at} />
                    {selected.operation && <span>{formatOperationLabel(selected.operation)}</span>}
                    {selected.model && <code>{selected.model}</code>}
                    <ReasoningEffortBadge value={selected.reasoning_effort} />
                    {(() => {
                      const totalMs = requestTotalMs(selected);
                      const primary = resolvePrimaryAttempt(selected);
                      const tpsLabel = primary ? formatTokensPerSec(computeDerivedTokensPerSec(primary)) : undefined;
                      if (totalMs == null && !tpsLabel) return null;
                      return (
                        <span className="mono-num">
                          {totalMs != null ? `总耗时 ${formatDurationMs(totalMs)}` : ""}
                          {totalMs != null && tpsLabel ? " · " : ""}
                          {tpsLabel ?? ""}
                        </span>
                      );
                    })()}
                  </div>
                </div>
                <Button
                  variant="outline"
                  className="!min-h-7.5 shrink-0 !px-2.5 !py-1 !text-xs"
                  aria-label="关闭详情"
                  onClick={() => setSelection(undefined)}
                >
                  关闭 <X size={13} />
                </Button>
              </div>

              <div className="mt-2.5 flex flex-wrap items-center gap-2 text-xs">
                {selected.caller_id && (
                  gatewayKeysQuery.data?.some((k) => k.id === selected.caller_id)
                    ? <ResourceReference category="gateway-keys" id={selected.caller_id} prefix="调用方:" chip />
                    : <span className="id-pill">调用方: Key #{selected.caller_id}</span>
                )}
                {selected.request_profile_id && (
                  !profilesQuery.data || profilesQuery.data.some((p) => p.id === selected.request_profile_id)
                    ? <ResourceReference category="request-profiles" id={selected.request_profile_id} prefix="请求配置:" chip />
                    : <span className="id-pill">请求配置 #{selected.request_profile_id}</span>
                )}
              </div>

              {(() => {
                const gwErr = resolveGatewayErrorInfo(selected);
                if (!gwErr) return null;
                return (
                  <div
                    role="status"
                    className="mt-2.5 flex flex-wrap items-center gap-1.5 rounded-[7px] border px-2.5 py-1.5 text-xs"
                    style={gwErr.tone === "warn"
                      ? { background: "var(--warn-bg)", borderColor: "var(--warn-border)", color: "var(--warn-fg)" }
                      : { background: "var(--danger-bg)", borderColor: "var(--danger-border)", color: "var(--danger-fg)" }}
                  >
                    <CircleAlert size={13} className="shrink-0" />
                    <span className="font-medium">{gwErr.label}</span>
                    <code className="rounded bg-black/[0.06] px-1.5 py-0.5 text-[11px] dark:bg-white/[0.08]">
                      {gwErr.code}
                    </code>
                    {gwErr.status != null && (
                      <span className="mono-num text-[11.5px] opacity-90">HTTP {gwErr.status}</span>
                    )}
                  </div>
                );
              })()}
            </div>

            <div className="setup-tabs px-5 pt-1.5" role="tablist" aria-label="请求详情视图">
              <button
                type="button"
                role="tab"
                id={tabsBaseId + "-tab-usage"}
                aria-controls={tabsBaseId + "-panel-usage"}
                aria-selected={drawerTab === "usage"}
                onClick={() => setDrawerTab("usage")}
              >
                双视图用量
              </button>
              <button
                type="button"
                role="tab"
                id={tabsBaseId + "-tab-attempts"}
                aria-controls={tabsBaseId + "-panel-attempts"}
                aria-selected={drawerTab === "attempts"}
                onClick={() => setDrawerTab("attempts")}
              >
                Attempts ({selected.attempts?.length ?? 0})
              </button>
              <button
                type="button"
                role="tab"
                id={tabsBaseId + "-tab-diagnostics"}
                aria-controls={tabsBaseId + "-panel-diagnostics"}
                aria-selected={drawerTab === "diagnostics"}
                onClick={() => setDrawerTab("diagnostics")}
              >
                诊断与错误
              </button>
            </div>

            <div className="min-w-0 flex-1 overflow-y-auto">
              {drawerTab === "usage" && (
                <div
                  role="tabpanel"
                  id={tabsBaseId + "-panel-usage"}
                  aria-labelledby={tabsBaseId + "-tab-usage"}
                >
                  {selected.usage_views ? (
                    <RequestUsage
                      value={selected.usage_views}
                      delivery={selected.delivery}
                      deliveredObservation={resolvePrimaryAttempt(selected)?.report?.observation}
                    />
                  ) : (
                    <Empty>该请求暂无双视图用量数据</Empty>
                  )}
                </div>
              )}

              {drawerTab === "attempts" && (
                <div
                  role="tabpanel"
                  id={tabsBaseId + "-panel-attempts"}
                  aria-labelledby={tabsBaseId + "-tab-attempts"}
                  className="grid gap-3 p-5"
                >
                  {!selected.attempts?.length && <Empty>暂无本请求的已保存发送尝试</Empty>}
                  {selected.attempts?.map((attempt, index) => {
                    const ordinal = attempt.ordinal ?? index + 1;
                    const isDelivered = selected.delivery?.attempt === ordinal && selected.delivery.state !== "unknown";
                    const modelDrift = !!attempt.reported_model && !!attempt.wire_model && attempt.reported_model !== attempt.wire_model;
                    return (
                      <article
                        key={ordinal}
                        className="grid gap-2.5 rounded-[8px] border border-border p-3.5"
                        style={{ background: isDelivered ? "var(--brand-soft)" : "var(--subtle)" }}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="id-pill">#{ordinal}</span>
                            {isDelivered && (
                              <Badge tone={selected.delivery?.state === "partial" ? "warn" : "good"}>
                                {selected.delivery?.state === "partial" ? "部分交付尝试" : "实际交付尝试"}
                              </Badge>
                            )}
                            {(() => {
                              const modeInfo = responseModeLabel(attempt.response_mode);
                              return modeInfo ? <Badge tone={modeInfo.tone} dot={false}>{modeInfo.label}</Badge> : null;
                            })()}
                            {attempt.report?.observation === "not_applicable" && (
                              <span title="二进制媒体流或无标准用量报告的操作已跳过正文缓冲">
                                <Badge tone="neutral" dot={false}>
                                  观测：{observationStateLabels.not_applicable}
                                </Badge>
                              </span>
                            )}
                            {attempt.canceled && <Badge tone="warn" dot={false}>客户端取消</Badge>}
                            {attempt.started_at && (
                              <span className="text-xs text-muted-foreground">
                                <DateTime value={attempt.started_at} />
                              </span>
                            )}
                          </div>
                          <AttemptStatusBadges
                            status={attempt.status}
                            state={attempt.state}
                            transportError={attempt.transport_error}
                            transportErrorDetail={attempt.transport_error_detail}
                            upstreamErrorCode={attempt.upstream_error_code}
                          />
                        </div>

                        {(() => {
                          const totalMs = attemptTotalMs(attempt);
                          const tpsLabel = formatTokensPerSec(computeDerivedTokensPerSec(attempt));
                          const hasTiming = attempt.ttfb_ms != null || attempt.ttft_ms != null || totalMs != null || !!tpsLabel;
                          if (!hasTiming) return null;
                          return (
                            <div className="mono-num flex flex-wrap items-center gap-x-3 gap-y-1 rounded-[6px] border border-border/70 bg-card/70 px-2.5 py-1.5 text-xs text-muted-foreground">
                              <span>TTFB <strong className="text-foreground">{formatDurationMs(attempt.ttfb_ms)}</strong></span>
                              {attempt.response_mode === "sse" && (
                                <span>TTFT <strong className="text-foreground">{formatDurationMs(attempt.ttft_ms)}</strong></span>
                              )}
                              <span>总耗时 <strong className="text-foreground">{formatDurationMs(totalMs)}</strong></span>
                              {tpsLabel && (
                                <span title="客户端基于可靠输出 Token 数与 (总耗时 - TTFT) 派生估算，不写入原始报告">
                                  派生输出速率 <strong className="text-foreground">{tpsLabel}</strong>
                                </span>
                              )}
                            </div>
                          );
                        })()}

                        <div className="grid gap-1.5 text-xs sm:grid-cols-2">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="text-muted-foreground">上游：</span>
                            {attempt.upstream_id ? (
                              <ResourceReference category="upstreams" id={attempt.upstream_id} />
                            ) : (
                              <span className="text-muted-foreground">—</span>
                            )}
                          </div>
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="text-muted-foreground">凭据：</span>
                            {attempt.credential_id ? (
                              <ResourceReference category="credentials" id={attempt.credential_id} />
                            ) : (
                              <span className="text-muted-foreground">—</span>
                            )}
                          </div>
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="text-muted-foreground">出站 model：</span>
                            {attempt.wire_model ? <code>{attempt.wire_model}</code> : <span>—</span>}
                            <ReasoningEffortBadge value={attempt.reasoning_effort} />
                          </div>
                          <div className="flex flex-wrap items-center gap-1.5">
                            <span className="text-muted-foreground">报告 model：</span>
                            {attempt.reported_model ? (
                              <code
                                style={modelDrift ? { background: "var(--warn-bg)", color: "var(--warn-fg)" } : undefined}
                              >
                                {attempt.reported_model}
                              </code>
                            ) : (
                              <span>—</span>
                            )}
                          </div>
                          {attempt.native && attempt.version && attempt.operation && (
                            <div className="flex flex-wrap items-center gap-1.5 sm:col-span-2">
                              <span className="text-muted-foreground">原生接口：</span>
                              <span>{formatOperationLabel(`${attempt.native}/${attempt.version}/${attempt.operation}`)}</span>
                            </div>
                          )}
                        </div>

                        {attempt.usage != null && (
                          <details className="border-t border-border/70 pt-2">
                            <summary className="text-xs font-medium text-primary">查看原始用量报告 (JSON)</summary>
                            <pre className="json-view mt-2">{JSON.stringify(attempt.usage, null, 2)}</pre>
                          </details>
                        )}

                        {((attempt.status ?? 0) >= 400 || attempt.report?.terminal === "error" || attempt.report?.terminal === "failed" || !!attempt.upstream_error_code) && (
                          <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border/70 pt-2">
                            <span className="text-xs text-muted-foreground">
                              {attempt.upstream_error_code
                                ? `上游错误码：${attempt.upstream_error_code}`
                                : "该尝试包含错误响应，可查看结构化诊断与错误文本"}
                            </span>
                            <Button
                              variant="outline"
                              className="!min-h-7 !px-2.5 !py-0.5 !text-xs"
                              onClick={() => setDrawerTab("diagnostics")}
                            >
                              查看诊断 / 错误文本
                            </Button>
                          </div>
                        )}
                      </article>
                    );
                  })}
                </div>
              )}

              {drawerTab === "diagnostics" && (
                <div
                  role="tabpanel"
                  id={tabsBaseId + "-panel-diagnostics"}
                  aria-labelledby={tabsBaseId + "-tab-diagnostics"}
                >
                  <Diagnostics key={selected.id} id={selected.id} />
                </div>
              )}
            </div>
          </aside>
        </>
      )}

      {byAttempt && (
        <Panel
          title="分组对比"
          description="按所选维度汇总当前筛选范围内的 Attempt 结果分布、客观耗时分位与用量小计。"
          actions={
            <div className="view-switcher" role="group" aria-label="分组维度">
              {(
                [
                  ["upstream", "按上游"],
                  ["credential", "按凭据"],
                  ["wire_model", "按模型"],
                  ["caller", "按调用方"],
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
          }
        >
          {breakdownQuery.isLoading && <Loading />}
          {breakdownQuery.error && (
            <div className="p-4">
              <ErrorNotice error={breakdownQuery.error} reload={() => void breakdownQuery.refetch()} />
            </div>
          )}
          {breakdownQuery.data && !breakdownQuery.data.breakdown?.items.length && (
            <Empty>当前筛选条件下暂无可分组对比的尝试记录</Empty>
          )}
          {!!breakdownQuery.data?.breakdown?.items.length && (
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th scope="col">分组对象</th>
                    <th scope="col" className="text-right">尝试次数</th>
                    <th scope="col">成功率（排除取消）& 分布</th>
                    <th scope="col">耗时 P50 / P95 (TTFB · TTFT · 总)</th>
                    <th scope="col">用量小计</th>
                  </tr>
                </thead>
                <tbody>
                  {breakdownQuery.data.breakdown.items.map((row) => {
                    const rate = formatSuccessRate(row.outcomes);
                    const usageSum = aggregateGenerationStats(row.groups).summary;
                    const canDrillDown = Boolean(row.key);
                    const applyDrillDown = () => {
                      if (!row.key) return;
                      const patch: Partial<Filters> =
                        groupBy === "upstream" ? { upstream_id: row.key }
                          : groupBy === "credential" ? { credential_id: row.key }
                            : groupBy === "wire_model" ? { wire_model: row.key }
                              : groupBy === "caller" ? { caller_id: row.key }
                                : { reasoning_effort: row.key };
                      setDraft((prev) => ({ ...prev, ...patch }));
                      setFilters((prev) => ({ ...prev, ...patch }));
                      setAttemptCursors([undefined]);
                    };
                    return (
                      <tr
                        key={row.key || "__unclassified__"}
                        className={canDrillDown ? "cursor-pointer transition-colors hover:bg-muted/50" : undefined}
                        title={canDrillDown ? "点击按此项筛选尝试" : undefined}
                        onClick={canDrillDown ? applyDrillDown : undefined}
                      >
                        <td>
                          {!row.key ? (
                            <span className="text-xs text-muted-foreground">
                              {groupBy === "reasoning_effort" ? "未指定" : "未归类"}
                            </span>
                          ) : groupBy === "upstream" ? (
                            <ResourceReference category="upstreams" id={row.key} />
                          ) : groupBy === "credential" ? (
                            <ResourceReference category="credentials" id={row.key} />
                          ) : groupBy === "caller" ? (
                            <ResourceReference category="gateway-keys" id={row.key} />
                          ) : (
                            <code className="text-xs font-medium text-foreground">{row.key}</code>
                          )}
                        </td>
                        <td className="mono-num text-right font-semibold">{row.count}</td>
                        <td>
                          <div className="flex flex-wrap items-center gap-1.5 text-xs">
                            <span className="mono-num font-semibold text-foreground">{rate ?? "—"}</span>
                            <span className="mono-num text-muted-foreground">
                              2xx:{row.outcomes.success_2xx}
                              {row.outcomes.rate_limited_429 > 0 ? ` · 429:${row.outcomes.rate_limited_429}` : ""}
                              {row.outcomes.client_4xx > 0 ? ` · 4xx:${row.outcomes.client_4xx}` : ""}
                              {row.outcomes.server_or_transport > 0 ? ` · 5xx:${row.outcomes.server_or_transport}` : ""}
                              {row.outcomes.canceled > 0 ? ` · 取消:${row.outcomes.canceled}` : ""}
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
                        <td className="mono-num whitespace-nowrap text-xs">
                          {usageSum ? (
                            <span>
                              <strong className="text-foreground">{formatCompactTokens(usageSum.total)}</strong>
                              <span className="text-muted-foreground"> (↑{formatCompactTokens(usageSum.input)} ↓{formatCompactTokens(usageSum.output)})</span>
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
        </Panel>
      )}

      {byAttempt && (
        <Panel
          title={onlyInFlight ? "当前在途 Attempt 尝试" : "Attempt 尝试列表"}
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
                title={onlyInFlight ? "点击恢复显示全部（已保存 + 在途）" : "点击仅查看当前在途上游尝试（不受时间范围与条数上限限制）"}
              >
                <span className="badge-dot animate-pulse" aria-hidden="true" />
                {onlyInFlight ? `仅看在途 ${inFlightAttemptCount} · 返回全部` : `在途 ${inFlightAttemptCount}`}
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
                    含 <strong className="mono-num text-foreground">{visibleInFlightAttempts}</strong> 条在途 · 来自进程内存，不计入上方统计与保存覆盖
                  </span>
                )}
                {!onlyInFlight && inFlightQuery.error && (
                  <span style={{ color: "var(--warn-fg)" }}>
                    {visibleInFlightAttempts > 0 ? "· " : ""}在途快照读取失败，仅展示已保存记录
                  </span>
                )}
              </span>
            </div>
          )}
          {onlyInFlight && inFlightQuery.data && !attemptRows.length && (
            <Empty>
              <div className="grid justify-items-center gap-2.5">
                <span>当前无符合筛选条件的在途上游尝试</span>
                <Button variant="outline" onClick={() => setOnlyInFlight(false)}>
                  返回全部 Attempt 列表
                </Button>
              </div>
            </Empty>
          )}
          {!onlyInFlight && attempts.data && !attemptRows.length && <Empty>暂无符合筛选条件的已保存或进行中发送尝试</Empty>}
          {!!attemptRows.length && (
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th scope="col">请求 / 序号</th>
                    <th scope="col">尝试开始时间</th>
                    <th scope="col">上游接入</th>
                    <th scope="col">上游凭据</th>
                    <th scope="col">出站 / 报告 model</th>
                    <th scope="col">形态</th>
                    <th scope="col">耗时 / 速度</th>
                    <th scope="col">状态</th>
                    <th scope="col">原始报告</th>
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
                          style={{ background: "color-mix(in srgb, var(--good-bg) 42%, transparent)" }}
                        >
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <button
                                type="button"
                                className="mono-num text-xs font-medium text-primary hover:underline"
                                title={`点击切回请求视角并查看在途请求 #${req.id}`}
                                onClick={() => {
                                  setByAttempt(false);
                                  selectRequest(req.id);
                                }}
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
                            <ResourceReference category="upstreams" id={live.upstream_id} />
                          </td>
                          <td>
                            <ResourceReference category="credentials" id={live.credential_id} />
                          </td>
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5">
                              {live.wire_model ? <code className="text-xs font-medium">{live.wire_model}</code> : <span className="text-muted-foreground">—</span>}
                              <ReasoningEffortBadge value={live.reasoning_effort ?? req.reasoning_effort} />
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
                                  {live.ttfb_ms != null ? `B:${formatDurationMs(live.ttfb_ms)}` : ""}
                                  {live.ttfb_ms != null && live.ttft_ms != null ? " " : ""}
                                  {live.ttft_ms != null ? `T:${formatDurationMs(live.ttft_ms)}` : ""}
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
                          style={{ background: "color-mix(in srgb, var(--warn-bg) 32%, transparent)" }}
                        >
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <button
                                type="button"
                                className="mono-num text-xs font-medium text-primary hover:underline"
                                title={`点击切回请求视角并查看在途请求 #${req.id}`}
                                onClick={() => {
                                  setByAttempt(false);
                                  selectRequest(req.id);
                                }}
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
                            <ResourceReference category="upstreams" id={completed.upstream_id} />
                          </td>
                          <td>
                            <ResourceReference category="credentials" id={completed.credential_id} />
                          </td>
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5">
                              {completed.wire_model ? <code className="text-xs font-medium">{completed.wire_model}</code> : <span className="text-muted-foreground">—</span>}
                              <ReasoningEffortBadge value={completed.reasoning_effort ?? req.reasoning_effort} />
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
                                  {completed.ttfb_ms != null ? `B:${formatDurationMs(completed.ttfb_ms)}` : ""}
                                  {completed.ttfb_ms != null && completed.ttft_ms != null ? " " : ""}
                                  {completed.ttft_ms != null ? `T:${formatDurationMs(completed.ttft_ms)}` : ""}
                                </div>
                              )}
                            </div>
                          </td>
                          <td>
                            <div className="grid gap-1">
                              <Badge tone="neutral" dot={false}>在途请求 · 已结束尝试</Badge>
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
                                onClick={() => {
                                  setByAttempt(false);
                                  selectRequest(req.id);
                                  setInFlightDiagRequest((prev) => ({ id: req.id, seq: (prev?.seq ?? 0) + 1 }));
                                }}
                              >
                                查看诊断
                              </Button>
                            ) : (
                              <span>在途待落库</span>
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
                    <tr key={`saved:${item.request_id ?? "req"}:${item.ordinal ?? idx}`}>
                      <td>
                        <div className="flex flex-wrap items-center gap-1.5">
                          {item.request_id ? (
                            <button
                              type="button"
                              className="mono-num text-xs font-medium text-primary hover:underline"
                              title={`点击切回请求视角并查看 #${item.request_id}`}
                              onClick={() => {
                                setByAttempt(false);
                                setRequestCursors([undefined]);
                                selectRequest(item.request_id!);
                              }}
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
                        {item.upstream_id ? (
                          <ResourceReference category="upstreams" id={item.upstream_id} />
                        ) : (
                          <span className="text-muted-foreground">—</span>
                        )}
                      </td>
                      <td>
                        {item.credential_id ? (
                          <ResourceReference category="credentials" id={item.credential_id} />
                        ) : (
                          <span className="text-muted-foreground">—</span>
                        )}
                      </td>
                      <td>
                        <div className="grid gap-1">
                          <div className="flex flex-wrap items-center gap-1.5">
                            {item.wire_model ? <code className="text-xs font-medium">{item.wire_model}</code> : <span className="text-muted-foreground">—</span>}
                            <ReasoningEffortBadge value={item.reasoning_effort} />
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
                            `TTFB: ${formatDurationMs(item.ttfb_ms)}`,
                            `TTFT: ${formatDurationMs(item.ttft_ms)}`,
                            `总耗时: ${formatDurationMs(totalMs)}`,
                            tpsLabel ? `估算输出速率: ${tpsLabel}（基于输出 Token 与 总耗时 - TTFT）` : "",
                          ].filter(Boolean).join(" · ")}>
                            <div className="flex items-baseline gap-1.5">
                              <span className="font-medium text-foreground">{formatDurationMs(totalMs)}</span>
                              {tpsLabel && <span className="text-[11px]">{tpsLabel}</span>}
                            </div>
                            {(item.ttfb_ms != null || item.ttft_ms != null) && (
                              <div className="text-[11px]">
                                {item.ttfb_ms != null ? `B:${formatDurationMs(item.ttfb_ms)}` : ""}
                                {item.ttfb_ms != null && item.ttft_ms != null ? " " : ""}
                                {item.ttft_ms != null ? `T:${formatDurationMs(item.ttft_ms)}` : ""}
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
                            <summary className="text-xs font-medium text-primary">查看报告</summary>
                            <pre className="json-view mt-1.5">{JSON.stringify(item.usage, null, 2)}</pre>
                          </details>
                        ) : item.report?.observation === "not_applicable" ? (
                          <span title="二进制媒体流或无标准用量报告的操作，正文观测不适用">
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
        <label className="inline-flex items-center gap-1.5">
          <span>每页</span>
          <select
            aria-label="每页显示条数"
            className="mono-num h-7.5 rounded-[7px] border border-border bg-card px-2 text-xs text-foreground"
            value={pageSize}
            onChange={(event) => onPageSizeChange(event.target.value)}
          >
            {pageSizeOptions.map((size) => (
              <option key={size} value={size}>{size}</option>
            ))}
          </select>
          <span>条</span>
        </label>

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

const diagnosticOwnerLabels: Record<string, { label: string; category: "request-profiles" | "upstreams" | "credentials" }> = {
  request_profile: { label: "请求配置", category: "request-profiles" },
  upstream: { label: "上游", category: "upstreams" },
  credential: { label: "凭据", category: "credentials" },
};

const diagnosticScopeLabels: Record<string, string> = {
  request_profile: "请求配置",
  target: "目标准备",
  response: "响应阶段",
  request: "请求",
};

const diagnosticCategoryLabels: Record<string, string> = {
  upstream_error: "上游错误",
  upstream_sse_error: "上游流式错误",
};

const diagnosticWindowLabels: Record<string, string> = {
  response: "响应阶段",
  failover_peek: "故障转移窥探",
  failover: "故障转移窥探",
};

type DiagnosticsQueryResult = {
  items: Diagnostic[];
  fellBackFromInFlight?: boolean;
};

function Diagnostics({
  id,
  inFlight = false,
  autoLoadSeq = 0,
}: {
  id: string;
  inFlight?: boolean;
  autoLoadSeq?: number;
}) {
  const [text, setText] = useState(false);
  const [requested, setRequested] = useState(false);

  const query = useQuery({
    queryKey: ["diagnostics", inFlight ? "in-flight" : "saved", id, text] as const,
    enabled: requested,
    queryFn: async ({ signal }): Promise<DiagnosticsQueryResult> => {
      if (inFlight) {
        try {
          const liveRes = await fetchRuntimeInFlightDiagnostics(id, text, signal);
          return { items: liveRes.items ?? [] };
        } catch (err) {
          if (err instanceof APIError && err.status === 404) {
            const savedRes = await api<{ items: Diagnostic[] }>(
              "/observations/" + encodeURIComponent(id) + "/diagnostics" + (text ? "?text=true" : ""),
              { signal },
            );
            return { items: savedRes.items ?? [], fellBackFromInFlight: true };
          }
          throw err;
        }
      }
      const res = await api<{ items: Diagnostic[] }>(
        "/observations/" + encodeURIComponent(id) + "/diagnostics" + (text ? "?text=true" : ""),
        { signal },
      );
      return { items: res.items ?? [] };
    },
    gcTime: 0,
  });

  const refetchRef = useRef(query.refetch);
  refetchRef.current = query.refetch;
  const requestedRef = useRef(requested);
  requestedRef.current = requested;

  useEffect(() => {
    if (!autoLoadSeq) return;
    if (!requestedRef.current) {
      setRequested(true);
    } else {
      void refetchRef.current();
    }
  }, [autoLoadSeq]);

  return <section
    className={inFlight ? "grid min-w-0 grid-cols-[minmax(0,1fr)] gap-3" : "form"}
    aria-label={inFlight ? "在途诊断与错误" : "诊断与错误"}
  >
    <div className="form-actions">
      <Button
        variant="outline"
        onClick={() => {
          setText(false);
          if (!requested) setRequested(true);
          else if (!text) void query.refetch();
        }}
      >
        读取结构化诊断
      </Button>
      {text ? (
        <Button
          variant="outline"
          onClick={() => setText(false)}
        >
          隐藏诊断文本
        </Button>
      ) : (
        <Confirm
          label="读取诊断文本"
          title="读取诊断文本"
          description="诊断文本（含策略诊断与上游错误片段）可能包含业务敏感内容，确认继续读取？"
          dangerous={false}
          onConfirm={() => {
            setRequested(true);
            setText(true);
          }}
        />
      )}
    </div>

    {!requested && (
      <p className="text-xs text-muted-foreground">
        {inFlight
          ? "按需读取当前在途请求的策略与上游错误诊断；结构化元数据与脱敏错误文本分离读取。若请求刚好结束，将自动回退读取已落库诊断。"
          : "按需加载本请求的策略执行与上游错误诊断记录；结构化元数据与敏感诊断文本分离读取。"}
      </p>
    )}
    {query.data?.fellBackFromInFlight && (
      <p className="rounded-[6px] border border-border bg-muted/40 px-2.5 py-1.5 text-xs text-muted-foreground">
        该请求已离开在途内存，已自动从持久化观测记录读取诊断数据。
      </p>
    )}
    {query.isLoading && <Loading />}
    {query.error && <ErrorNotice error={query.error} reload={() => void query.refetch()} />}
    {query.data?.items.length === 0 && (
      <Empty>{inFlight ? "当前在途请求暂无诊断记录" : "本请求暂无已保存诊断记录"}</Empty>
    )}

    {!!query.data?.items.length && (
      <div className="grid gap-2.5">
        {query.data.items.map((item, index) => {
          const isUpstream = item.source === "upstream"
            || item.category === "upstream_error"
            || item.category === "upstream_sse_error";
          const isScoped = !isUpstream && (!!item.scope || !item.policy_id);
          const owner = item.owner_kind ? diagnosticOwnerLabels[item.owner_kind] : undefined;
          const categoryLabel = diagnosticCategoryLabels[item.category] ?? item.category;
          const windowLabel = item.window ? (diagnosticWindowLabels[item.window] ?? item.window) : undefined;
          const sourceTone: "warn" | "danger" = item.status != null && item.status >= 400 && item.status < 500 ? "warn" : "danger";
          return (
            <article key={index} className="grid gap-1.5 rounded-[8px] border border-border bg-muted/35 p-3.5 text-xs">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-1.5">
                  <Badge tone={isUpstream ? sourceTone : "neutral"} dot={false}>
                    {isUpstream ? "上游" : "策略"}
                  </Badge>
                  <strong className="break-words text-[13px] text-foreground" title={item.category}>
                    {categoryLabel}
                  </strong>
                  {windowLabel && (
                    <span title={item.window}>
                      <Badge dot={false}>{windowLabel}</Badge>
                    </span>
                  )}
                  {item.attempt != null && item.attempt > 0 && <span className="id-pill">尝试 #{item.attempt}</span>}
                  {item.status != null && (
                    <Badge tone={httpStatusTone(item.status)} dot={false} className="mono-num">
                      HTTP {item.status}
                    </Badge>
                  )}
                  {item.error_code && (
                    <span title={`错误码: ${item.error_code}`}>
                      <Badge
                        tone={item.status != null && item.status >= 500 ? "danger" : "warn"}
                        dot={false}
                        className="mono-num max-w-52 overflow-hidden"
                      >
                        <span className="truncate">{item.error_code}</span>
                      </Badge>
                    </span>
                  )}
                </div>
                {item.at && <DateTime value={item.at} />}
              </div>

              {!isUpstream && (isScoped ? (
                item.scope && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="text-muted-foreground">范围：</span>
                    <Badge tone="warn" dot={false}>
                      {diagnosticScopeLabels[item.scope] ?? item.scope}
                    </Badge>
                  </div>
                )
              ) : (
                <>
                  {(item.owner_kind || item.owner_id || (item.position != null && item.position > 0)) && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-muted-foreground">挂接位置：</span>
                      {item.owner_kind && <span>{owner?.label ?? item.owner_kind}</span>}
                      {item.owner_id && (owner ? (
                        <ResourceReference category={owner.category} id={item.owner_id} />
                      ) : (
                        <IdPill id={item.owner_id} />
                      ))}
                      {item.position != null && item.position > 0 && (
                        <span className="mono-num text-muted-foreground">
                          {(item.owner_kind || item.owner_id) ? "· " : ""}第 {item.position} 项
                        </span>
                      )}
                    </div>
                  )}
                  {item.policy_id && (
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-muted-foreground">策略：</span>
                      <ResourceReference category="policies" id={item.policy_id} />
                      {item.revision && (
                        <>
                          <span className="text-muted-foreground">· 版本</span>
                          <code className="break-all">{item.revision}</code>
                        </>
                      )}
                    </div>
                  )}
                </>
              ))}

              {item.text && <pre className="json-view mt-1">{item.text}</pre>}
              {!text && (item.text_state === "recorded" || item.text_state === "available") && (
                <p className="text-muted-foreground">已记录诊断文本，可点击上方「读取诊断文本」按需查看。</p>
              )}
              {text && item.text_state === "policy_excluded" && (
                <p className="text-muted-foreground">诊断文本已按保留规则退出或过期清理。</p>
              )}
              {text && item.text_state === "unavailable" && (
                <p className="text-muted-foreground">未能提取可读错误文本（可能为空、二进制或窥探超时）。</p>
              )}
              {text && item.text_state === "omitted" && (
                <p className="text-muted-foreground">超出单请求诊断文本总预算，已省略保存。</p>
              )}
              {text && item.truncated && (
                <p className="text-muted-foreground">诊断文本超出单条预算，已截断保存。</p>
              )}
            </article>
          );
        })}
      </div>
    )}
  </section>;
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

const completenessLabels: Record<string, string> = {
  complete: "完整",
  unfinalized: "未终结确认",
  partial: "部分",
  unknown: "未知",
  null: "无报告",
  not_applicable: "不适用",
};

const observationStateLabels: Record<string, string> = {
  observed: "已观测",
  partial: "部分观测",
  unknown: "未知",
  missing: "无观测",
  not_applicable: "不适用",
};

const groupLabels: Record<string, string> = {
  openai_generation: "OpenAI 生成",
  anthropic_generation: "Anthropic 生成",
  gemini_generation: "Gemini 生成",
  "openai/responses_compact": "Responses 压缩",
  "openai/responses_input_tokens": "Responses 输入计数",
  "openai/embeddings": "OpenAI 向量嵌入",
  "openai/images_generations": "OpenAI 文本生图",
  "openai/audio_speech": "OpenAI 语音合成",
  "openai/moderations": "OpenAI 内容审核",
  "anthropic/count_tokens": "Anthropic 计数",
  "gemini/count_tokens": "Gemini 计数",
  "gemini/embeddings": "Gemini 向量嵌入",
};

function computeDerivedCacheHitRate(counts?: Record<string, Counter>): {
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
      pctText: `${pct >= 99.95 ? "100" : pct.toFixed(1).replace(/\.0$/, "")}%`,
      formula: `${cacheRead.toLocaleString("en-US")} / ${denom.toLocaleString("en-US")}`,
    };
  }

  if (cachedIncluded && !cachedIncluded.incomplete && inputCounter && !inputCounter.incomplete) {
    const cacheRead = parseCounterNumber(cachedIncluded);
    const denom = parseCounterNumber(inputCounter);
    if (cacheRead <= 0 || denom <= 0) return undefined;
    const pct = Math.min(100, (cacheRead / denom) * 100);
    return {
      pctText: `${pct >= 99.95 ? "100" : pct.toFixed(1).replace(/\.0$/, "")}%`,
      formula: `${cacheRead.toLocaleString("en-US")} / ${denom.toLocaleString("en-US")}`,
    };
  }

  return undefined;
}

function CountTable({ counts }: { counts?: Record<string, Counter> }) {
  const entries = Object.entries(counts ?? {});
  const cacheHit = computeDerivedCacheHitRate(counts);
  if (entries.length === 0) {
    return (
      <p className="rounded-[7px] border border-border bg-muted/35 px-3 py-2 text-xs text-muted-foreground">
        无 Token 计量字段（此类操作不产生或未报告标准 Token 计数）。
      </p>
    );
  }
  return <div className="table-scroll rounded-[7px] border border-border">
    <table className="data-table">
      <thead>
        <tr>
          <th scope="col">计量角色</th>
          <th scope="col" className="text-right">报告值</th>
          <th scope="col">来源或覆盖</th>
        </tr>
      </thead>
      <tbody>
        {entries.map(([key, item]) => (
          <tr key={key}>
            <td>{countLabels[key] ?? key}</td>
            <td className="mono-num text-right font-semibold">{item.value ?? "—"}</td>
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
            <td className="mono-num text-xs text-muted-foreground">派生 ({cacheHit.formula})</td>
          </tr>
        )}
      </tbody>
    </table>
  </div>;
}

function RequestUsage({ value, delivery, deliveredObservation }: {
  value: UsageViews;
  delivery?: DeliveryFact;
  deliveredObservation?: string;
}) {
  const reports = value.delivery?.counters;
  const hasDeliveryCounters = !!reports && Object.keys(reports).length > 0;
  const deliveryCompleteness = value.delivery?.completeness;

  return <div className="grid gap-4 p-4.5">
    <div className="grid gap-2.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-[13.5px] font-semibold">实际交付尝试用量</h3>
        <div className="flex flex-wrap items-center gap-1.5">
          {delivery?.attempt != null && delivery.attempt > 0 && value.delivery_state !== "unknown" && (
            <span className="id-pill">尝试 #{delivery.attempt}</span>
          )}
          {hasDeliveryCounters && deliveryCompleteness && (
            <Badge
              tone={deliveryCompleteness === "complete" ? "good" : deliveryCompleteness === "unfinalized" ? "neutral" : "warn"}
              title={deliveryCompleteness === "unfinalized" ? "传输与观测完整，但协议未提供显式终结帧，按最近有效用量快照记录" : undefined}
            >
              {completenessLabels[deliveryCompleteness] ?? deliveryCompleteness}
            </Badge>
          )}
          {!hasDeliveryCounters && deliveredObservation === "not_applicable" && (
            <Badge tone="neutral" dot={false}>
              观测：{observationStateLabels.not_applicable}
            </Badge>
          )}
        </div>
      </div>
      {hasDeliveryCounters ? (
        <CountTable counts={reports} />
      ) : (
        <p className="rounded-[7px] border border-border bg-muted/35 px-3 py-2.5 text-xs text-muted-foreground">
          {value.delivery_state === "unknown"
            ? "交付来源待核实，无法归属具体尝试用量。"
            : deliveredObservation === "not_applicable"
              ? "正文观测不适用（二进制媒体流或无标准 Token 用量报告，已直接透传响应）。"
              : "暂无该次实际交付的用量报告。"}
        </p>
      )}
    </div>

    <div className="grid gap-2.5 border-t border-border pt-3.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-[13.5px] font-semibold">全部尝试已知小计</h3>
        {!!value.unclassified && (
          <Badge tone="warn">{value.unclassified} 次尝试计量语义待核实</Badge>
        )}
      </div>
      {!value.groups?.length && (
        <p className="rounded-[7px] border border-border bg-muted/35 px-3 py-2.5 text-xs text-muted-foreground">
          暂无可归组的全部尝试小计。
        </p>
      )}
      {value.groups?.map((group) => (
        <div className="grid gap-2" key={group.semantics}>
          <h4 className="text-xs font-medium text-muted-foreground">{groupLabels[group.semantics] ?? group.semantics}</h4>
          <CountTable counts={group.counters} />
        </div>
      ))}
    </div>
  </div>;
}

const gapReasonLabels: Record<string, string> = {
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
      <strong>保存覆盖待核实 · 发现 {gaps.length} 段全局保存缺口</strong>
      <p>
        统计与列表仅涵盖已落库样本。所选时段内存在以下全局保存缺口（全局缺口不归因于单一调用方或目标）：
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
