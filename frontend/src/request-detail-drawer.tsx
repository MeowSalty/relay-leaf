import { useQuery } from "@tanstack/react-query";
import {
  Check, ChevronDown, ChevronUp, CircleAlert, Copy, Eye, EyeOff, Loader2, Lock, X,
} from "lucide-react";
import { useEffect, useMemo, useState, type RefObject } from "react";
import {
  APIError, api, fetchRuntimeInFlightDiagnostics, formatDurationMs,
  type DiagnosticItem, type InFlightAttempt, type InFlightCompletedAttempt, type InFlightRequest,
} from "./api";
import type { GatewayKey, Item } from "./configuration";
import { toast } from "./toast";
import { Badge, Button, DateTime, Empty, ErrorNotice, IdPill, ResourceReference } from "./ui";

export type DrawerCounter = {
  value?: string;
  completeness?: string;
  source?: string;
  event?: number;
  incomplete?: boolean;
};

export type DrawerUsageGroup = {
  semantics: string;
  counters?: Record<string, DrawerCounter>;
};

export type DrawerUsageViews = {
  delivery_state: string;
  delivery?: { counters?: Record<string, DrawerCounter>; completeness: string };
  groups?: DrawerUsageGroup[];
  unclassified?: number;
  competing?: boolean;
};

export type DrawerDeliveryFact = {
  attempt?: number;
  state: string;
};

export type DrawerAttemptReport = {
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

export type DrawerAttempt = {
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
  report?: DrawerAttemptReport;
};

export type DrawerObservation = {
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
  delivery?: DrawerDeliveryFact;
  attempts?: DrawerAttempt[];
  diagnostics?: DiagnosticItem[];
  usage_views?: DrawerUsageViews;
};

export type DrawerHelpers = {
  formatOperationLabel: (operation?: string) => string;
  resolveRequestStage: (item: DrawerObservation) => { label: string; tone: "good" | "warn" | "danger" | "neutral" };
  resolveGatewayErrorInfo: (item: DrawerObservation) => {
    code: string;
    label: string;
    status?: number;
    tone: "warn" | "danger";
  } | undefined;
  resolveInFlightRequestLabel: (item: InFlightRequest) => string;
  resolveInFlightPhaseLabel: (phase?: string) => string;
  inFlightStageLabels: Record<string, string>;
  httpStatusTone: (status: number) => "good" | "warn" | "danger" | "neutral";
  responseModeLabel: (mode?: string) => { label: string; tone: "good" | "neutral" } | undefined;
  attemptStateLabels: Record<string, { label: string; tone: "good" | "warn" | "danger" | "neutral" }>;
  formatTransportError: (transportError?: string, transportErrorDetail?: string) => { text: string; title: string } | undefined;
  durationMsBetween: (startedAt?: string, finishedAt?: string) => number | undefined;
  attemptTotalMs: (attempt: Pick<DrawerAttempt, "started_at" | "finished_at">) => number | undefined;
  requestTotalMs: (item: DrawerObservation) => number | undefined;
  resolvePrimaryAttempt: (item: DrawerObservation) => DrawerAttempt | undefined;
  computeDerivedTokensPerSec: (attempt: DrawerAttempt) => number | undefined;
  formatTokensPerSec: (tps?: number) => string | undefined;
  computeDerivedCacheHitRate: (counts?: Record<string, DrawerCounter>) => { pctText: string; formula: string } | undefined;
  countLabels: Record<string, string>;
  completenessLabels: Record<string, string>;
  observationStateLabels: Record<string, string>;
  groupLabels: Record<string, string>;
};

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

const COUNTER_ORDER = [
  "input",
  "cached_input",
  "cache_read_input",
  "cache_creation_input",
  "output",
  "reasoning",
  "thinking_output",
  "thoughts",
  "tool_use_prompt",
  "total",
  "input_count",
  "cached_input_count",
  "total_count",
];

function sortCounterKeys(keys: string[]): string[] {
  const rank = (key: string) => {
    const idx = COUNTER_ORDER.indexOf(key);
    return idx === -1 ? COUNTER_ORDER.length : idx;
  };
  return [...keys].sort((a, b) => rank(a) - rank(b) || a.localeCompare(b));
}

function formatNumberDisplay(raw?: string): string {
  if (raw == null || raw === "") return "—";
  const num = Number(raw);
  if (Number.isSafeInteger(num)) return num.toLocaleString("en-US");
  return raw;
}

function parseNumericValue(counter?: DrawerCounter): number {
  if (!counter?.value) return 0;
  const parsed = Number(counter.value);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

function areCountersNumericallyEqual(
  a?: Record<string, DrawerCounter>,
  b?: Record<string, DrawerCounter>,
): boolean {
  const keysA = Object.keys(a ?? {}).filter((k) => (a?.[k]?.value ?? "") !== "");
  const keysB = Object.keys(b ?? {}).filter((k) => (b?.[k]?.value ?? "") !== "");
  if (keysA.length !== keysB.length) return false;
  for (const key of keysA) {
    if (a?.[key]?.value !== b?.[key]?.value) return false;
  }
  return true;
}

function normalizeOperationKey(operation?: string): string {
  return (operation ?? "").trim().toLowerCase();
}

function makeFakeBlurredPreview(seedText: string): string {
  let h = 2166136261;
  for (let i = 0; i < seedText.length; i++) {
    h ^= seedText.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789_-:/. ";
  const next = () => {
    h ^= h << 13;
    h ^= h >>> 17;
    h ^= h << 5;
    return (h >>> 0);
  };
  const makeWord = (minLen: number, maxLen: number) => {
    const len = minLen + (next() % (maxLen - minLen + 1));
    let out = "";
    for (let i = 0; i < len; i++) {
      out += alphabet[next() % (alphabet.length - 1)];
    }
    return out;
  };
  const line1 = `{"error":{"code":"${makeWord(8, 14)}","message":"${makeWord(6, 12)} ${makeWord(5, 10)} ${makeWord(7, 13)} ${makeWord(4, 9)}"}}`;
  const line2 = `trace=${makeWord(10, 18)} detail=${makeWord(7, 14)} ${makeWord(6, 11)} status=${100 + (next() % 499)}`;
  return `${line1}\n${line2}`;
}

function diagnosticKey(item: DiagnosticItem, index: number): string {
  return `${item.source ?? "policy"}:${item.attempt ?? 0}:${item.window ?? ""}:${item.category}:${item.at ?? ""}:${index}`;
}

function canHaveDiagnosticText(item: DiagnosticItem): boolean {
  return item.text_state === "recorded" || item.text_state === "available" || item.text_state === "saved" || Boolean(item.text);
}

type DiagnosticsQueryResult = {
  items: DiagnosticItem[];
  fellBackFromInFlight?: boolean;
};

type TimelineEntry =
  | { kind: "saved"; ordinal: number; attempt: DrawerAttempt }
  | { kind: "inflight_completed"; ordinal: number; attempt: InFlightCompletedAttempt }
  | { kind: "inflight_active"; ordinal: number; attempt: InFlightAttempt };

function DrawerReasoningBadge({ value }: { value?: string }) {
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

function CompactAttemptStatus({
  status,
  state,
  transportError,
  transportErrorDetail,
  upstreamErrorCode,
  canceled,
  helpers,
}: {
  status?: number;
  state?: string;
  transportError?: string;
  transportErrorDetail?: string;
  upstreamErrorCode?: string;
  canceled?: boolean;
  helpers: DrawerHelpers;
}) {
  const mappedState = state ? helpers.attemptStateLabels[state] : undefined;
  // Hide redundant "已完成" (ended) when an explicit HTTP status is already shown.
  const showStateBadge = Boolean(state) && !(state === "ended" && status != null);
  const stateTone = mappedState
    ? (state === "ended" && status && status >= 400 ? "neutral" : mappedState.tone)
    : "neutral";
  const transportInfo = helpers.formatTransportError(transportError, transportErrorDetail);
  const errorCodeTone: "warn" | "danger" = status != null && status >= 500 ? "danger" : "warn";

  return (
    <div className="flex flex-wrap items-center justify-end gap-1.5">
      {status != null && (
        <span title={state ? `HTTP ${status} · 传输状态：${mappedState?.label ?? state}` : `HTTP ${status}`}>
          <Badge tone={helpers.httpStatusTone(status)} dot={false} className="mono-num">
            HTTP {status}
          </Badge>
        </span>
      )}
      {showStateBadge && state && (
        <Badge tone={stateTone}>
          {mappedState?.label ?? state}
        </Badge>
      )}
      {canceled && <Badge tone="warn" dot={false}>客户端取消</Badge>}
      {upstreamErrorCode && (
        <span title={`上游结构化错误码: ${upstreamErrorCode}`}>
          <Badge tone={errorCodeTone} dot={false} className="mono-num max-w-48 overflow-hidden">
            <span className="truncate">{upstreamErrorCode}</span>
          </Badge>
        </span>
      )}
      {transportInfo && (
        <span className="text-xs font-medium" style={{ color: "var(--danger-fg)" }} title={transportInfo.title}>
          {transportInfo.text}
        </span>
      )}
      {status == null && !showStateBadge && !canceled && !upstreamErrorCode && !transportInfo && (
        <span className="text-xs text-muted-foreground">—</span>
      )}
    </div>
  );
}

function BlurredTextGate({
  seed,
  revealed,
  loading,
  error,
  text,
  textState,
  truncated,
  onReveal,
  onHide,
  onRetry,
}: {
  seed: string;
  revealed: boolean;
  loading: boolean;
  error?: Error | null;
  text?: string;
  textState?: string;
  truncated?: boolean;
  onReveal: () => void;
  onHide: () => void;
  onRetry: () => void;
}) {
  const [copied, setCopied] = useState(false);
  const fakePreview = useMemo(() => makeFakeBlurredPreview(seed), [seed]);

  if (revealed) {
    if (loading) {
      return (
        <div className="flex items-center gap-2 rounded-[7px] border border-border bg-muted/40 px-3 py-2 text-xs text-muted-foreground">
          <Loader2 size={13} className="animate-spin" />
          <span>正在按需读取诊断文本…</span>
        </div>
      );
    }
    if (error) {
      return (
        <div className="rounded-[7px] border border-border p-2">
          <ErrorNotice error={error} reload={onRetry} />
        </div>
      );
    }
    if (text) {
      return (
        <div className="grid gap-1.5">
          <div className="flex flex-wrap items-center justify-between gap-2 text-[11.5px] text-muted-foreground">
            <span className="inline-flex items-center gap-1.5">
              <span>诊断文本（已脱敏有界片段）</span>
              {truncated && <Badge tone="neutral" dot={false}>已截断</Badge>}
            </span>
            <div className="flex items-center gap-1">
              <button
                type="button"
                className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                onClick={() => {
                  if (typeof navigator !== "undefined" && navigator.clipboard) {
                    void navigator.clipboard.writeText(text).then(
                      () => {
                        setCopied(true);
                        toast.success("已复制诊断文本", { dedupeKey: "diag-text-copy" });
                        window.setTimeout(() => setCopied(false), 1500);
                      },
                      () => {
                        toast.warn("浏览器禁止自动复制，请手动复制", { dedupeKey: "diag-text-copy" });
                      },
                    );
                  }
                }}
              >
                {copied ? <Check size={12} style={{ color: "var(--good-fg)" }} /> : <Copy size={12} />}
                <span>{copied ? "已复制" : "复制"}</span>
              </button>
              <button
                type="button"
                className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                onClick={onHide}
              >
                <EyeOff size={12} />
                <span>重新遮盖</span>
              </button>
            </div>
          </div>
          <pre className="json-view !max-h-56 whitespace-pre-wrap break-words">{text}</pre>
        </div>
      );
    }
    if (textState === "policy_excluded") {
      return (
        <p className="rounded-[7px] border border-border/80 bg-muted/35 px-2.5 py-1.5 text-xs text-muted-foreground">
          该诊断文本已超过保留期或已被清理策略移除。
        </p>
      );
    }
    if (textState === "unavailable") {
      return (
        <p className="rounded-[7px] border border-border/80 bg-muted/35 px-2.5 py-1.5 text-xs text-muted-foreground">
          未能提取可读错误文本（可能为空、二进制或窥探超时）。
        </p>
      );
    }
    if (textState === "omitted") {
      return (
        <p className="rounded-[7px] border border-border/80 bg-muted/35 px-2.5 py-1.5 text-xs text-muted-foreground">
          超出单请求诊断文本总预算（4 KiB），已省略保存。
        </p>
      );
    }
    return (
      <p className="rounded-[7px] border border-border/80 bg-muted/35 px-2.5 py-1.5 text-xs text-muted-foreground">
        当前无可展示的诊断文本内容。
      </p>
    );
  }

  return (
    <button
      type="button"
      onClick={onReveal}
      className="group relative block w-full overflow-hidden rounded-[7px] border border-border bg-muted/45 px-3 py-2.5 text-left transition-colors hover:border-foreground/35 focus-visible:outline-2 focus-visible:outline-offset-2"
      aria-label="点击加载并显示诊断文本，内容可能包含业务敏感信息"
    >
      <div
        aria-hidden="true"
        className="pointer-events-none select-none font-mono text-[11.5px] leading-5 text-muted-foreground/75 blur-[4.5px]"
      >
        {fakePreview}
      </div>
      <div className="absolute inset-0 flex items-center justify-center bg-card/55 px-3 backdrop-blur-[1px] transition-colors group-hover:bg-card/40">
        <span className="inline-flex items-center gap-1.5 rounded-full border border-border bg-card/95 px-3 py-1 text-xs font-medium text-foreground shadow-2xs">
          <Lock size={12} className="shrink-0 text-muted-foreground" />
          <span>点击加载诊断文本</span>
          <span className="hidden text-[11px] font-normal text-muted-foreground sm:inline">· 可能含业务敏感内容</span>
          <Eye size={12} className="shrink-0 text-primary" />
        </span>
      </div>
    </button>
  );
}

function InlineDiagnosticItem({
  item,
  itemKey,
  revealed,
  textLoading,
  textError,
  onReveal,
  onHide,
  onRetry,
}: {
  item: DiagnosticItem;
  itemKey: string;
  revealed: boolean;
  textLoading: boolean;
  textError?: Error | null;
  onReveal: () => void;
  onHide: () => void;
  onRetry: () => void;
}) {
  const isUpstream = item.source === "upstream"
    || item.category === "upstream_error"
    || item.category === "upstream_sse_error";
  const isScoped = !isUpstream && (!!item.scope || !item.policy_id);
  const owner = item.owner_kind ? diagnosticOwnerLabels[item.owner_kind] : undefined;
  const categoryLabel = diagnosticCategoryLabels[item.category] ?? item.category;
  const windowLabel = item.window ? (diagnosticWindowLabels[item.window] ?? item.window) : undefined;
  const sourceTone: "warn" | "danger" = item.status != null && item.status >= 400 && item.status < 500 ? "warn" : "danger";
  const hasText = canHaveDiagnosticText(item);

  return (
    <div className="grid gap-2 rounded-[7px] border border-border/80 bg-card/85 p-2.5 text-xs">
      <div className="flex flex-wrap items-center justify-between gap-1.5">
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge tone={isUpstream ? sourceTone : "neutral"} dot={false}>
            {isUpstream ? "上游诊断" : "策略诊断"}
          </Badge>
          <strong className="break-words text-foreground" title={item.category}>
            {categoryLabel}
          </strong>
          {windowLabel && (
            <span title={item.window}>
              <Badge dot={false}>{windowLabel}</Badge>
            </span>
          )}
          {item.error_code && (
            <Badge
              tone={item.status != null && item.status >= 500 ? "danger" : "warn"}
              dot={false}
              className="mono-num max-w-48 overflow-hidden"
            >
              <span className="truncate">{item.error_code}</span>
            </Badge>
          )}
        </div>
        {item.at && <span className="text-[11px] text-muted-foreground"><DateTime value={item.at} /></span>}
      </div>

      {!isUpstream && (isScoped ? (
        item.scope && (
          <div className="flex flex-wrap items-center gap-1.5 text-muted-foreground">
            <span>作用域：</span>
            <Badge tone="warn" dot={false}>
              {diagnosticScopeLabels[item.scope] ?? item.scope}
            </Badge>
          </div>
        )
      ) : (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
          {(item.owner_kind || item.owner_id || (item.position != null && item.position > 0)) && (
            <span className="inline-flex flex-wrap items-center gap-1">
              <span>挂接：</span>
              {item.owner_kind && <span className="text-foreground">{owner?.label ?? item.owner_kind}</span>}
              {item.owner_id && (owner ? (
                <ResourceReference category={owner.category} id={item.owner_id} />
              ) : (
                <IdPill id={item.owner_id} />
              ))}
              {item.position != null && item.position > 0 && (
                <span className="mono-num">· 第 {item.position} 项</span>
              )}
            </span>
          )}
          {item.policy_id && (
            <span className="inline-flex flex-wrap items-center gap-1">
              <span>策略：</span>
              <ResourceReference category="policies" id={item.policy_id} />
              {item.revision && <code className="break-all text-[11px]">{item.revision}</code>}
            </span>
          )}
        </div>
      ))}

      {hasText || revealed ? (
        <BlurredTextGate
          seed={itemKey}
          revealed={revealed}
          loading={textLoading}
          error={textError}
          text={item.text}
          textState={item.text_state}
          truncated={item.truncated}
          onReveal={onReveal}
          onHide={onHide}
          onRetry={onRetry}
        />
      ) : item.text_state === "disabled" ? (
        <p className="text-[11.5px] text-muted-foreground">
          未开启错误文本采集（请求配置中默认关闭），仅保留结构化诊断。
        </p>
      ) : item.text_state === "policy_excluded" ? (
        <p className="text-[11.5px] text-muted-foreground">
          诊断文本已超过保留期或已被清理策略移除。
        </p>
      ) : item.text_state === "unavailable" ? (
        <p className="text-[11.5px] text-muted-foreground">
          未能提取可读错误文本（可能为空、二进制或窥探超时）。
        </p>
      ) : item.text_state === "omitted" ? (
        <p className="text-[11.5px] text-muted-foreground">
          超出单请求诊断文本总预算（4 KiB），已省略保存。
        </p>
      ) : null}
    </div>
  );
}

function UnifiedUsageSection({
  usageViews,
  delivery,
  attemptCount,
  deliveredObservation,
  helpers,
}: {
  usageViews?: DrawerUsageViews;
  delivery?: DrawerDeliveryFact;
  attemptCount: number;
  deliveredObservation?: string;
  helpers: DrawerHelpers;
}) {
  const deliveryCounters = usageViews?.delivery?.counters;
  const hasDelivery = Boolean(deliveryCounters && Object.keys(deliveryCounters).length > 0);
  const groups = usageViews?.groups ?? [];
  const primaryGroup = groups.length === 1 ? groups[0] : undefined;
  const singleGroupCounters = primaryGroup?.counters;
  const hasGroupCounters = groups.some((g) => g.counters && Object.keys(g.counters).length > 0);

  const sameAsDelivery = Boolean(
    hasDelivery &&
    primaryGroup &&
    !usageViews?.unclassified &&
    areCountersNumericallyEqual(deliveryCounters, singleGroupCounters),
  );
  const hasDifference = !sameAsDelivery && (groups.length > 1 || (hasDelivery && Boolean(singleGroupCounters)));

  const [expanded, setExpanded] = useState(hasDifference);
  const [showSources, setShowSources] = useState(false);

  // Auto-expand when switching to a request whose delivery vs all-attempts usage differs.
  useEffect(() => {
    setExpanded(hasDifference);
    setShowSources(false);
  }, [hasDifference, delivery?.attempt, attemptCount]);

  // Choose primary counter map for the top compact summary bar
  const summaryCounters = hasDelivery ? deliveryCounters : singleGroupCounters;
  const cacheHit = helpers.computeDerivedCacheHitRate(summaryCounters);
  const inputVal = summaryCounters?.input ?? summaryCounters?.input_count;
  const outputVal = summaryCounters?.output;
  const totalVal = summaryCounters?.total ?? summaryCounters?.total_count;
  const reasoningVal = summaryCounters?.reasoning ?? summaryCounters?.thinking_output ?? summaryCounters?.thoughts;
  const cachedVal = summaryCounters?.cache_read_input ?? summaryCounters?.cached_input ?? summaryCounters?.cached_input_count;
  const cacheCreateVal = summaryCounters?.cache_creation_input;

  const deliveryCompleteness = usageViews?.delivery?.completeness;

  if (!usageViews) {
    return null;
  }

  if (!hasDelivery && !hasGroupCounters) {
    const emptyText = usageViews.delivery_state === "unknown"
      ? "交付来源待核实，暂无可归属的用量报告。"
      : deliveredObservation === "not_applicable"
        ? "正文观测不适用（二进制媒体流或无标准 Token 报告，已直接透传）。"
        : "本次请求暂无上游 Token 用量报告。";
    return (
      <section aria-label="用量概览" className="rounded-[8px] border border-border bg-muted/25 px-3.5 py-2.5 text-xs text-muted-foreground">
        {emptyText}
      </section>
    );
  }

  const allCounterKeys = sortCounterKeys(
    Array.from(new Set([
      ...Object.keys(deliveryCounters ?? {}),
      ...Object.keys(singleGroupCounters ?? {}),
    ])),
  );

  const groupAllIncompleteNote = primaryGroup && singleGroupCounters
    ? Object.values(singleGroupCounters).some((c) => c.completeness === "partial" || c.completeness === "unknown")
    : false;

  return (
    <section aria-label="用量概览" className="grid gap-2.5 rounded-[8px] border border-border bg-muted/20 p-3.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5">
          <h3 className="text-xs font-semibold text-foreground">Token 用量</h3>
          {delivery?.attempt != null && delivery.attempt > 0 && usageViews.delivery_state !== "unknown" && (
            <span className="id-pill">交付 #{delivery.attempt}</span>
          )}
          {hasDelivery && deliveryCompleteness && (
            <Badge
              tone={deliveryCompleteness === "complete" ? "good" : deliveryCompleteness === "unfinalized" ? "neutral" : "warn"}
              title={deliveryCompleteness === "unfinalized"
                ? "传输与观测完整，但协议未提供显式终结帧，按最近有效用量快照记录"
                : undefined}
            >
              {helpers.completenessLabels[deliveryCompleteness] ?? deliveryCompleteness}
            </Badge>
          )}
          {hasDifference && (
            <Badge tone="warn" dot={false} title="前序尝试也产生了用量报告，实际交付与全部尝试小计数值不同">
              含前序尝试用量
            </Badge>
          )}
          {!!usageViews.unclassified && (
            <Badge tone="warn" dot={false}>
              {usageViews.unclassified} 次语义待核实
            </Badge>
          )}
        </div>

        <button
          type="button"
          className="inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-xs font-medium text-primary transition-colors hover:bg-muted"
          aria-expanded={expanded}
          onClick={() => setExpanded((prev) => !prev)}
        >
          <span>{expanded ? "收起明细" : (hasDifference ? "展开双视图对比" : "展开明细")}</span>
          {expanded ? <ChevronUp size={13} /> : <ChevronDown size={13} />}
        </button>
      </div>

      {summaryCounters && (
        <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
          <div className="rounded-[7px] border border-border/80 bg-card px-2.5 py-2">
            <div className="text-[11px] text-muted-foreground">输入</div>
            <div className="mono-num mt-0.5 text-[13.5px] font-semibold text-foreground">
              {formatNumberDisplay(inputVal?.value)}
            </div>
            {(cacheHit || parseNumericValue(cachedVal) > 0 || parseNumericValue(cacheCreateVal) > 0) && (
              <div className="mono-num mt-0.5 text-[11px] text-muted-foreground">
                {cacheHit ? (
                  <span style={{ color: "var(--good-fg)" }} title={`缓存命中 ${cacheHit.formula}`}>
                    缓存 {cacheHit.pctText}
                  </span>
                ) : parseNumericValue(cachedVal) > 0 ? (
                  <span>缓存 {formatNumberDisplay(cachedVal?.value)}</span>
                ) : (
                  <span>写缓存 {formatNumberDisplay(cacheCreateVal?.value)}</span>
                )}
              </div>
            )}
          </div>

          <div className="rounded-[7px] border border-border/80 bg-card px-2.5 py-2">
            <div className="text-[11px] text-muted-foreground">输出</div>
            <div className="mono-num mt-0.5 text-[13.5px] font-semibold text-foreground">
              {formatNumberDisplay(outputVal?.value)}
            </div>
            {parseNumericValue(reasoningVal) > 0 && (
              <div className="mono-num mt-0.5 text-[11px] text-violet-600 dark:text-violet-400">
                思考 {formatNumberDisplay(reasoningVal?.value)}
              </div>
            )}
          </div>

          <div className="rounded-[7px] border border-border/80 bg-card px-2.5 py-2">
            <div className="text-[11px] text-muted-foreground">总计</div>
            <div className="mono-num mt-0.5 text-[13.5px] font-semibold text-foreground">
              {formatNumberDisplay(totalVal?.value)}
            </div>
            {primaryGroup && (
              <div className="mt-0.5 truncate text-[11px] text-muted-foreground">
                {helpers.groupLabels[primaryGroup.semantics] ?? primaryGroup.semantics}
              </div>
            )}
          </div>

          <div className="rounded-[7px] border border-border/80 bg-card px-2.5 py-2">
            <div className="text-[11px] text-muted-foreground">
              {sameAsDelivery ? "全部尝试小计" : (hasDifference ? "全部尝试总计" : "缓存命中")}
            </div>
            {sameAsDelivery ? (
              <>
                <div className="mt-0.5 text-[12.5px] font-medium text-foreground">与交付一致</div>
                <div className="mt-0.5 text-[11px] text-muted-foreground">
                  {attemptCount > 1
                    ? (groupAllIncompleteNote ? `共 ${attemptCount} 次 · 其余无报告` : `共 ${attemptCount} 次尝试`)
                    : "仅此 1 次尝试"}
                </div>
              </>
            ) : hasDifference && singleGroupCounters ? (
              <>
                <div className="mono-num mt-0.5 text-[13.5px] font-semibold text-foreground">
                  {formatNumberDisplay((singleGroupCounters.total ?? singleGroupCounters.total_count)?.value)}
                </div>
                <div className="mt-0.5 text-[11px] text-muted-foreground">
                  共 {attemptCount} 次尝试汇总
                </div>
              </>
            ) : cacheHit ? (
              <>
                <div className="mono-num mt-0.5 text-[13.5px] font-semibold" style={{ color: "var(--good-fg)" }}>
                  {cacheHit.pctText}
                </div>
                <div className="mono-num mt-0.5 truncate text-[11px] text-muted-foreground" title={cacheHit.formula}>
                  {cacheHit.formula}
                </div>
              </>
            ) : (
              <div className="mt-0.5 text-[12.5px] text-muted-foreground">—</div>
            )}
          </div>
        </div>
      )}

      {expanded && (
        <div className="grid gap-2.5 border-t border-border/80 pt-2.5">
          {primaryGroup || hasDelivery ? (
            <div className="grid gap-2">
              <div className="flex flex-wrap items-center justify-between gap-2 text-[11.5px] text-muted-foreground">
                <span>
                  {sameAsDelivery
                    ? (attemptCount > 1
                      ? `实际交付 (#${delivery?.attempt ?? "?"}) 与全部 ${attemptCount} 次尝试小计数值一致${groupAllIncompleteNote ? "（其余尝试无用量报告，总小计为部分覆盖）" : ""}。`
                      : "单次尝试完成，实际交付与全部尝试小计为同一份报告。")
                    : hasDifference
                      ? "实际交付视图与全部尝试小计（按相容语义汇总，两者不相加）并列对比。"
                      : "当前仅存在全部尝试已知小计（无已确认交付尝试）。"}
                </span>
                {hasDelivery && (
                  <button
                    type="button"
                    className="shrink-0 text-primary hover:underline"
                    onClick={() => setShowSources((prev) => !prev)}
                  >
                    {showSources ? "隐藏协议字段路径" : "显示协议字段路径"}
                  </button>
                )}
              </div>

              <div className="table-scroll rounded-[7px] border border-border bg-card">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th scope="col">计量角色</th>
                      {hasDelivery && (
                        <th scope="col" className="text-right">
                          {sameAsDelivery ? "报告值" : `实际交付 (#${delivery?.attempt ?? "?"})`}
                        </th>
                      )}
                      {!sameAsDelivery && singleGroupCounters && (
                        <th scope="col" className="text-right">全部尝试小计</th>
                      )}
                      {showSources && hasDelivery && <th scope="col">协议字段来源</th>}
                      {!sameAsDelivery && singleGroupCounters && <th scope="col">小计覆盖</th>}
                    </tr>
                  </thead>
                  <tbody>
                    {allCounterKeys.map((key) => {
                      const dItem = deliveryCounters?.[key];
                      const gItem = singleGroupCounters?.[key];
                      const tooltip = dItem?.source ? `协议来源：${dItem.source}` : undefined;
                      return (
                        <tr key={key} title={tooltip}>
                          <td>{helpers.countLabels[key] ?? key}</td>
                          {hasDelivery && (
                            <td className="mono-num text-right font-semibold">
                              {formatNumberDisplay(dItem?.value)}
                            </td>
                          )}
                          {!sameAsDelivery && singleGroupCounters && (
                            <td className="mono-num text-right font-semibold">
                              {formatNumberDisplay(gItem?.value)}
                            </td>
                          )}
                          {showSources && hasDelivery && (
                            <td className="font-mono text-[11.5px] text-muted-foreground">
                              {dItem?.source ?? "—"}
                            </td>
                          )}
                          {!sameAsDelivery && singleGroupCounters && (
                            <td className="text-xs text-muted-foreground">
                              {gItem?.completeness ? (helpers.completenessLabels[gItem.completeness] ?? gItem.completeness) : "—"}
                            </td>
                          )}
                        </tr>
                      );
                    })}
                    {cacheHit && (
                      <tr className="bg-muted/25">
                        <td className="text-muted-foreground">缓存命中率（派生）</td>
                        {hasDelivery && (
                          <td className="mono-num text-right font-semibold" style={{ color: "var(--good-fg)" }} title={cacheHit.formula}>
                            {cacheHit.pctText}
                          </td>
                        )}
                        {!sameAsDelivery && singleGroupCounters && (
                          <td className="mono-num text-right font-semibold" style={{ color: "var(--good-fg)" }}>
                            {helpers.computeDerivedCacheHitRate(singleGroupCounters)?.pctText ?? "—"}
                          </td>
                        )}
                        {showSources && hasDelivery && (
                          <td className="mono-num text-[11.5px] text-muted-foreground">
                            派生 ({cacheHit.formula})
                          </td>
                        )}
                        {!sameAsDelivery && singleGroupCounters && (
                          <td className="text-xs text-muted-foreground">派生</td>
                        )}
                      </tr>
                    )}
                  </tbody>
                </table>
              </div>
            </div>
          ) : null}

          {groups.length > 1 && (
            <div className="grid gap-2">
              <p className="text-[11.5px] text-muted-foreground">
                本次请求跨越 {groups.length} 组不相容计量语义，以下按组分别列示（不跨组相加）：
              </p>
              {groups.map((group) => {
                const keys = sortCounterKeys(Object.keys(group.counters ?? {}));
                return (
                  <div key={group.semantics} className="grid gap-1.5">
                    <div className="text-xs font-medium text-muted-foreground">
                      {helpers.groupLabels[group.semantics] ?? group.semantics}
                    </div>
                    <div className="table-scroll rounded-[7px] border border-border bg-card">
                      <table className="data-table">
                        <thead>
                          <tr>
                            <th scope="col">计量角色</th>
                            <th scope="col" className="text-right">小计</th>
                            <th scope="col">覆盖</th>
                          </tr>
                        </thead>
                        <tbody>
                          {keys.map((key) => {
                            const item = group.counters?.[key];
                            return (
                              <tr key={key}>
                                <td>{helpers.countLabels[key] ?? key}</td>
                                <td className="mono-num text-right font-semibold">{formatNumberDisplay(item?.value)}</td>
                                <td className="text-xs text-muted-foreground">
                                  {item?.completeness ? (helpers.completenessLabels[item.completeness] ?? item.completeness) : "—"}
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>
      )}
    </section>
  );
}

export function RequestDetailDrawer({
  saved,
  inFlight,
  headingRef,
  gatewayKeys,
  profiles,
  copiedId,
  onCopyId,
  onClose,
  helpers,
}: {
  saved?: DrawerObservation;
  inFlight?: InFlightRequest;
  headingRef: RefObject<HTMLHeadingElement | null>;
  gatewayKeys?: GatewayKey[];
  profiles?: Item[];
  copiedId?: string;
  onCopyId: (id: string) => void;
  onClose: () => void;
  helpers: DrawerHelpers;
}) {
  const requestId = saved?.id ?? inFlight?.id ?? "";
  const isInFlight = !saved && Boolean(inFlight);

  // Per-diagnostic revealed keys; reset when switching to a different request ID.
  const [revealedKeys, setRevealedKeys] = useState<Set<string>>(() => new Set());
  const [textRequested, setTextRequested] = useState(false);
  const [pendingRevealAttempt, setPendingRevealAttempt] = useState<number | null>(null);

  useEffect(() => {
    setRevealedKeys(new Set());
    setTextRequested(false);
    setPendingRevealAttempt(null);
  }, [requestId]);

  // For in-flight requests that report diagnostics, automatically fetch structured metadata (text=false).
  const inFlightHasDiagMeta = isInFlight && ((inFlight?.diagnostic_count ?? 0) > 0 || Boolean(inFlight?.has_diagnostic_text));
  const inFlightMetaQuery = useQuery({
    queryKey: ["request-drawer-diag-meta", requestId, inFlight?.diagnostic_count ?? 0] as const,
    enabled: Boolean(requestId) && inFlightHasDiagMeta && !textRequested,
    queryFn: async ({ signal }): Promise<DiagnosticsQueryResult> => {
      try {
        const res = await fetchRuntimeInFlightDiagnostics(requestId, false, signal);
        return { items: res.items ?? [] };
      } catch (err) {
        if (err instanceof APIError && err.status === 404) {
          const savedRes = await api<{ items: DiagnosticItem[] }>(
            "/observations/" + encodeURIComponent(requestId) + "/diagnostics",
            { signal },
          );
          return { items: savedRes.items ?? [], fellBackFromInFlight: true };
        }
        throw err;
      }
    },
    gcTime: 0,
  });

  // Explicit opt-in query for diagnostic text (?text=true), triggered only when the user clicks a blurred block.
  const textDiagQuery = useQuery({
    queryKey: ["request-drawer-diag-text", requestId, isInFlight ? "in-flight" : "saved", inFlight?.diagnostic_count ?? 0] as const,
    enabled: Boolean(requestId) && textRequested,
    queryFn: async ({ signal }): Promise<DiagnosticsQueryResult> => {
      if (isInFlight) {
        try {
          const res = await fetchRuntimeInFlightDiagnostics(requestId, true, signal);
          return { items: res.items ?? [] };
        } catch (err) {
          if (err instanceof APIError && err.status === 404) {
            const savedRes = await api<{ items: DiagnosticItem[] }>(
              "/observations/" + encodeURIComponent(requestId) + "/diagnostics?text=true",
              { signal },
            );
            return { items: savedRes.items ?? [], fellBackFromInFlight: true };
          }
          throw err;
        }
      }
      const res = await api<{ items: DiagnosticItem[] }>(
        "/observations/" + encodeURIComponent(requestId) + "/diagnostics?text=true",
        { signal },
      );
      return { items: res.items ?? [] };
    },
    gcTime: 0,
  });

  const effectiveDiagnostics: DiagnosticItem[] = useMemo(() => {
    if (textRequested && textDiagQuery.data?.items) {
      return textDiagQuery.data.items;
    }
    if (saved) {
      return saved.diagnostics ?? [];
    }
    return inFlightMetaQuery.data?.items ?? [];
  }, [textRequested, textDiagQuery.data, saved, inFlightMetaQuery.data]);

  useEffect(() => {
    if (pendingRevealAttempt == null || effectiveDiagnostics.length === 0) return;
    const matchedKeys: string[] = [];
    effectiveDiagnostics.forEach((item, index) => {
      if (item.attempt === pendingRevealAttempt && canHaveDiagnosticText(item)) {
        matchedKeys.push(diagnosticKey(item, index));
      }
    });
    if (matchedKeys.length > 0) {
      setRevealedKeys((prev) => {
        const next = new Set(prev);
        for (const k of matchedKeys) next.add(k);
        return next;
      });
      setPendingRevealAttempt(null);
    }
  }, [pendingRevealAttempt, effectiveDiagnostics]);

  const diagnosticsByAttempt = useMemo(() => {
    const requestLevel: { item: DiagnosticItem; key: string }[] = [];
    const byAttempt = new Map<number, { item: DiagnosticItem; key: string }[]>();
    effectiveDiagnostics.forEach((item, index) => {
      const entry = { item, key: diagnosticKey(item, index) };
      if (item.attempt && item.attempt > 0) {
        const list = byAttempt.get(item.attempt) ?? [];
        list.push(entry);
        byAttempt.set(item.attempt, list);
      } else {
        requestLevel.push(entry);
      }
    });
    return { requestLevel, byAttempt };
  }, [effectiveDiagnostics]);

  const timelineEntries: TimelineEntry[] = useMemo(() => {
    if (saved) {
      return (saved.attempts ?? []).map((attempt, idx) => ({
        kind: "saved" as const,
        ordinal: attempt.ordinal ?? idx + 1,
        attempt,
      }));
    }
    if (inFlight) {
      const entries: TimelineEntry[] = [...(inFlight.completed_attempts ?? [])]
        .sort((a, b) => a.ordinal - b.ordinal)
        .map((attempt) => ({
          kind: "inflight_completed" as const,
          ordinal: attempt.ordinal,
          attempt,
        }));
      if (inFlight.current_attempt) {
        entries.push({
          kind: "inflight_active" as const,
          ordinal: inFlight.current_attempt.ordinal,
          attempt: inFlight.current_attempt,
        });
      }
      return entries;
    }
    return [];
  }, [saved, inFlight]);

  if (!saved && !inFlight) return null;

  const headerStartedAt = saved?.started_at ?? inFlight!.started_at;
  const headerOperation = saved?.operation ?? inFlight?.operation;
  const headerModel = saved?.model ?? inFlight?.model;
  const headerEffort = saved?.reasoning_effort ?? inFlight?.reasoning_effort ?? inFlight?.current_attempt?.reasoning_effort;
  const headerCallerId = saved?.caller_id ?? inFlight?.caller_id;
  const headerProfileId = saved?.request_profile_id ?? inFlight?.request_profile_id;
  const headerStage = saved
    ? helpers.resolveRequestStage(saved)
    : { label: `进行中 · ${helpers.resolveInFlightRequestLabel(inFlight!)}`, tone: "good" as const };
  const gwErr = saved ? helpers.resolveGatewayErrorInfo(saved) : undefined;

  const totalMs = saved ? helpers.requestTotalMs(saved) : inFlight?.elapsed_ms;
  const primaryAttempt = saved ? helpers.resolvePrimaryAttempt(saved) : undefined;
  const tpsLabel = primaryAttempt ? helpers.formatTokensPerSec(helpers.computeDerivedTokensPerSec(primaryAttempt)) : undefined;

  const handleRevealKey = (key: string) => {
    setRevealedKeys((prev) => {
      const next = new Set(prev);
      next.add(key);
      return next;
    });
    if (!textRequested) {
      setTextRequested(true);
    } else if (textDiagQuery.error) {
      void textDiagQuery.refetch();
    }
  };

  const handleHideKey = (key: string) => {
    setRevealedKeys((prev) => {
      const next = new Set(prev);
      next.delete(key);
      return next;
    });
  };

  const revealAllText = () => {
    const allKeys = new Set<string>();
    effectiveDiagnostics.forEach((item, index) => {
      if (canHaveDiagnosticText(item)) {
        allKeys.add(diagnosticKey(item, index));
      }
    });
    setRevealedKeys(allKeys);
    if (!textRequested) setTextRequested(true);
    else if (textDiagQuery.error) void textDiagQuery.refetch();
  };

  const hideAllText = () => {
    setRevealedKeys(new Set());
  };

  const totalTextableCount = effectiveDiagnostics.filter((d) => canHaveDiagnosticText(d)).length;
  const allRevealed = totalTextableCount > 0 && revealedKeys.size >= totalTextableCount;

  const reqOpNormalized = normalizeOperationKey(headerOperation);

  return (
    <>
      <div
        aria-hidden="true"
        className="fixed inset-0 z-40 bg-black/30 backdrop-blur-[1px]"
        onClick={onClose}
      />
      <aside
        aria-label={isInFlight ? `在途请求 #${requestId} 详情` : `请求 #${requestId} 详情`}
        className="fixed inset-y-0 right-0 z-50 flex w-full max-w-2xl flex-col border-l border-border bg-card"
        style={{ boxShadow: "var(--shadow)" }}
      >
        {/* Sticky Drawer Header */}
        <div className="border-b border-border px-5 py-4">
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-2">
                <h2
                  ref={headingRef}
                  tabIndex={-1}
                  title={`#${requestId}`}
                  className="mono-num truncate text-[14.5px] font-semibold outline-none"
                >
                  请求 #{requestId}
                </h2>
                <button
                  type="button"
                  aria-label="复制请求 ID"
                  title="复制完整请求 ID"
                  className="inline-flex size-6 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                  onClick={() => onCopyId(requestId)}
                >
                  {copiedId === requestId ? <Check size={13} style={{ color: "var(--good-fg)" }} /> : <Copy size={13} />}
                </button>
                <Badge tone={headerStage.tone}>
                  {headerStage.label}
                </Badge>
              </div>
              <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                <DateTime value={headerStartedAt} />
                {headerOperation && <span>{helpers.formatOperationLabel(headerOperation)}</span>}
                {headerModel && <code className="text-foreground">{headerModel}</code>}
                <DrawerReasoningBadge value={headerEffort} />
                {(totalMs != null || tpsLabel) && (
                  <span className="mono-num">
                    {totalMs != null ? `${isInFlight ? "已耗时" : "总耗时"} ${formatDurationMs(totalMs)}` : ""}
                    {totalMs != null && tpsLabel ? " · " : ""}
                    {tpsLabel ?? ""}
                  </span>
                )}
              </div>
            </div>
            <Button
              variant="outline"
              className="!min-h-7.5 shrink-0 !px-2.5 !py-1 !text-xs"
              aria-label="关闭详情"
              onClick={onClose}
            >
              关闭 <X size={13} />
            </Button>
          </div>

          <div className="mt-2.5 flex flex-wrap items-center gap-2 text-xs">
            {headerCallerId && (
              gatewayKeys?.some((k) => k.id === headerCallerId)
                ? <ResourceReference category="gateway-keys" id={headerCallerId} prefix="调用方:" chip />
                : <span className="id-pill">调用方: Key #{headerCallerId}</span>
            )}
            {headerProfileId && (
              !profiles || profiles.some((p) => p.id === headerProfileId)
                ? <ResourceReference category="request-profiles" id={headerProfileId} prefix="请求配置:" chip />
                : <span className="id-pill">请求配置 #{headerProfileId}</span>
            )}
          </div>

          {gwErr && (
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
          )}
        </div>

        {/* Single-flow scrollable body */}
        <div className="min-w-0 flex-1 overflow-y-auto p-5">
          <div className="grid gap-4">
            {/* Top section: In-flight live bar OR Saved compact usage summary */}
            {isInFlight && inFlight ? (
              <div
                role="status"
                className="flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border bg-muted/30 px-3.5 py-2.5 text-xs"
              >
                <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 text-muted-foreground">
                  <span className="inline-flex items-center gap-1.5 font-medium text-foreground">
                    <span className="badge-dot animate-pulse" style={{ color: "var(--good-fg)" }} aria-hidden="true" />
                    进程内存实时快照
                  </span>
                  <span>·</span>
                  <span>阶段：<strong className="font-medium text-foreground">{helpers.inFlightStageLabels[inFlight.stage] || inFlight.stage}</strong></span>
                  <span>·</span>
                  <span className="mono-num">
                    已完成 {inFlight.attempts_completed} 次
                    {inFlight.current_attempt
                      ? ` · 正执行 #${inFlight.current_attempt.ordinal}`
                      : inFlight.stage === "waiting_retry"
                        ? " · 等待退避重试"
                        : ""}
                  </span>
                </div>
                <span className="text-[11px] text-muted-foreground">不计入统计与保存覆盖</span>
              </div>
            ) : saved ? (
              <UnifiedUsageSection
                key={saved.id}
                usageViews={saved.usage_views}
                delivery={saved.delivery}
                attemptCount={saved.attempts?.length ?? 0}
                deliveredObservation={primaryAttempt?.report?.observation}
                helpers={helpers}
              />
            ) : null}

            {/* In-flight fallback notice if request finished while inspecting */}
            {(inFlightMetaQuery.data?.fellBackFromInFlight || textDiagQuery.data?.fellBackFromInFlight) && (
              <p className="rounded-[7px] border border-border bg-muted/35 px-3 py-2 text-xs text-muted-foreground">
                该请求已结束并落库，诊断内容已无缝切换为持久化观测记录。
              </p>
            )}

            {/* Request-level diagnostics (attempt == 0), only shown if present */}
            {diagnosticsByAttempt.requestLevel.length > 0 && (
              <section aria-label="请求级诊断" className="grid gap-2 rounded-[8px] border border-border bg-muted/20 p-3.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <h3 className="text-xs font-semibold text-foreground">
                    请求级诊断 ({diagnosticsByAttempt.requestLevel.length})
                  </h3>
                </div>
                <div className="grid gap-2">
                  {diagnosticsByAttempt.requestLevel.map(({ item, key }) => (
                    <InlineDiagnosticItem
                      key={key}
                      item={item}
                      itemKey={key}
                      revealed={revealedKeys.has(key)}
                      textLoading={textRequested && textDiagQuery.isFetching}
                      textError={textDiagQuery.error instanceof Error ? textDiagQuery.error : null}
                      onReveal={() => handleRevealKey(key)}
                      onHide={() => handleHideKey(key)}
                      onRetry={() => void textDiagQuery.refetch()}
                    />
                  ))}
                </div>
              </section>
            )}

            {/* In-flight metadata error notice */}
            {isInFlight && inFlightMetaQuery.error && !textRequested && (
              <ErrorNotice error={inFlightMetaQuery.error} reload={() => void inFlightMetaQuery.refetch()} />
            )}

            {/* Execution Timeline (Attempts) */}
            <section aria-label="执行链路" className="grid gap-2">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <h3 className="text-xs font-semibold text-foreground">
                    执行链路 ({timelineEntries.length})
                  </h3>
                  {timelineEntries.length > 1 && (
                    <span className="mono-num text-[11px] text-muted-foreground">
                      按时间正序 #1 → #{timelineEntries[timelineEntries.length - 1].ordinal}
                    </span>
                  )}
                </div>
                {totalTextableCount > 1 && (
                  <button
                    type="button"
                    className="inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-xs font-medium text-primary transition-colors hover:bg-muted"
                    onClick={allRevealed ? hideAllText : revealAllText}
                  >
                    {allRevealed ? <EyeOff size={12} /> : <Eye size={12} />}
                    <span>{allRevealed ? "全部重新遮盖" : `全部加载诊断文本 (${totalTextableCount})`}</span>
                  </button>
                )}
              </div>

              {timelineEntries.length === 0 ? (
                <Empty>
                  {isInFlight
                    ? (inFlight?.stage === "waiting_retry" ? "当前处于重试退避间隔，等待发起下一次上游尝试" : "该请求尚未发起上游尝试")
                    : "本请求未发起上游尝试（可能在认证、配置、输入或路由阶段本地结束）"}
                </Empty>
              ) : (
                <div className="grid">
                  {timelineEntries.map((entry, idx) => {
                    const prev = idx > 0 ? timelineEntries[idx - 1] : undefined;
                    const prevFinishedAt = prev?.kind === "saved"
                      ? prev.attempt.finished_at
                      : prev?.kind === "inflight_completed"
                        ? prev.attempt.finished_at
                        : undefined;
                    const currStartedAt = entry.attempt.started_at;
                    const gapMs = helpers.durationMsBetween(prevFinishedAt, currStartedAt);
                    const showGap = gapMs != null && gapMs >= 200;

                    const attemptDiags = diagnosticsByAttempt.byAttempt.get(entry.ordinal) ?? [];

                    const isActive = entry.kind === "inflight_active";
                    const isDelivered = entry.kind === "saved"
                      && saved?.delivery?.attempt === entry.ordinal
                      && saved.delivery.state !== "unknown";

                    const attemptOpRaw = entry.attempt.native && entry.attempt.version && entry.attempt.operation
                      ? `${entry.attempt.native}/${entry.attempt.version}/${entry.attempt.operation}`
                      : undefined;
                    const showAttemptOp = Boolean(attemptOpRaw)
                      && normalizeOperationKey(attemptOpRaw) !== reqOpNormalized;

                    const wireModel = entry.attempt.wire_model;
                    const reportedModel = entry.kind === "saved" ? entry.attempt.reported_model : undefined;
                    const wireDiffersFromRequest = Boolean(wireModel && headerModel && wireModel !== headerModel);
                    const reportedDiffersFromWire = Boolean(reportedModel && wireModel && reportedModel !== wireModel);
                    const effortDiffers = Boolean(
                      entry.attempt.reasoning_effort &&
                      entry.attempt.reasoning_effort.trim() !== (headerEffort ?? "").trim(),
                    );

                    const modeInfo = helpers.responseModeLabel(entry.attempt.response_mode);
                    const cardTotalMs = entry.kind === "saved"
                      ? helpers.attemptTotalMs(entry.attempt)
                      : entry.attempt.elapsed_ms;
                    const cardTps = entry.kind === "saved"
                      ? helpers.formatTokensPerSec(helpers.computeDerivedTokensPerSec(entry.attempt))
                      : undefined;
                    const ttfbMs = entry.attempt.ttfb_ms;
                    const ttftMs = entry.attempt.ttft_ms;
                    const hasTiming = ttfbMs != null || ttftMs != null || cardTotalMs != null || Boolean(cardTps);

                    const hasFailedAttemptWithoutDiag = entry.kind === "saved"
                      && attemptDiags.length === 0
                      && ((entry.attempt.status ?? 0) >= 400
                        || entry.attempt.report?.terminal === "error"
                        || entry.attempt.report?.terminal === "failed");

                    const hasInFlightTextNotYetLoaded = entry.kind === "inflight_completed"
                      && entry.attempt.has_diagnostic_text
                      && attemptDiags.length === 0;

                    const cardBg = isActive
                      ? "color-mix(in srgb, var(--good-bg) 35%, transparent)"
                      : isDelivered
                        ? "var(--brand-soft)"
                        : "var(--subtle)";

                    return (
                      <div key={`${entry.kind}:${entry.ordinal}`} className="grid">
                        {idx > 0 && (
                          <div className="flex items-center gap-2 py-1 pl-4">
                            <div className="h-4 w-px bg-border" aria-hidden="true" />
                            {showGap && (
                              <span className="mono-num rounded-full border border-border/80 bg-muted/50 px-2 py-0.5 text-[11px] text-muted-foreground">
                                等待 {formatDurationMs(gapMs)}
                              </span>
                            )}
                          </div>
                        )}

                        <article
                          className="grid gap-2.5 rounded-[8px] border border-border p-3.5"
                          style={{ background: cardBg }}
                        >
                          {/* Row 1: Ordinal + Primary Badges + Status */}
                          <div className="flex flex-wrap items-center justify-between gap-2">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="id-pill">#{entry.ordinal}</span>
                              {isActive && (
                                <Badge tone="good">
                                  进行中 · {helpers.resolveInFlightPhaseLabel(entry.attempt.phase)}
                                </Badge>
                              )}
                              {isDelivered && (
                                <Badge tone={saved?.delivery?.state === "partial" ? "warn" : "good"}>
                                  {saved?.delivery?.state === "partial" ? "部分交付" : "实际交付"}
                                </Badge>
                              )}
                              {modeInfo && <Badge tone={modeInfo.tone} dot={false}>{modeInfo.label}</Badge>}
                              {entry.kind === "saved" && entry.attempt.report?.observation === "not_applicable" && (
                                <span title="二进制媒体流或无标准用量报告的操作已跳过正文缓冲">
                                  <Badge tone="neutral" dot={false}>
                                    观测：{helpers.observationStateLabels.not_applicable}
                                  </Badge>
                                </span>
                              )}
                              {entry.attempt.started_at && (
                                <span className="text-xs text-muted-foreground">
                                  <DateTime value={entry.attempt.started_at} />
                                </span>
                              )}
                            </div>

                            {isActive ? (
                              entry.attempt.status ? (
                                <Badge tone={helpers.httpStatusTone(entry.attempt.status)} dot={false} className="mono-num">
                                  HTTP {entry.attempt.status}
                                </Badge>
                              ) : null
                            ) : (
                              <CompactAttemptStatus
                                status={entry.attempt.status}
                                state={entry.attempt.state}
                                transportError={entry.attempt.transport_error}
                                transportErrorDetail={entry.attempt.transport_error_detail}
                                upstreamErrorCode={entry.attempt.upstream_error_code}
                                canceled={entry.kind === "saved" ? entry.attempt.canceled : undefined}
                                helpers={helpers}
                              />
                            )}
                          </div>

                          {/* Row 2: Compact Timing Strip */}
                          {hasTiming && (
                            <div className="mono-num flex flex-wrap items-center gap-x-3 gap-y-1 rounded-[6px] border border-border/70 bg-card/75 px-2.5 py-1.5 text-xs text-muted-foreground">
                              {ttfbMs != null && (
                                <span>TTFB <strong className="text-foreground">{formatDurationMs(ttfbMs)}</strong></span>
                              )}
                              {entry.attempt.response_mode === "sse" && ttftMs != null && (
                                <span>TTFT <strong className="text-foreground">{formatDurationMs(ttftMs)}</strong></span>
                              )}
                              {cardTotalMs != null && (
                                <span>
                                  {isActive ? "已耗时 " : "耗时 "}
                                  <strong className="text-foreground">{formatDurationMs(cardTotalMs)}</strong>
                                </span>
                              )}
                              {cardTps && (
                                <span title="基于可靠输出 Token 数与 (总耗时 - TTFT) 派生估算，不写入原始报告">
                                  速率 <strong className="text-foreground">{cardTps}</strong>
                                </span>
                              )}
                            </div>
                          )}

                          {/* Row 3: Compact Target & Model Diff Info */}
                          <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs">
                            <span className="inline-flex items-center gap-1.5">
                              <span className="text-muted-foreground">上游</span>
                              {entry.attempt.upstream_id ? (
                                <ResourceReference category="upstreams" id={entry.attempt.upstream_id} />
                              ) : (
                                <span className="text-muted-foreground">—</span>
                              )}
                            </span>
                            <span className="inline-flex items-center gap-1.5">
                              <span className="text-muted-foreground">凭据</span>
                              {entry.attempt.credential_id ? (
                                <ResourceReference category="credentials" id={entry.attempt.credential_id} />
                              ) : (
                                <span className="text-muted-foreground">—</span>
                              )}
                            </span>

                            {(wireDiffersFromRequest || (!headerModel && wireModel)) && (
                              <span className="inline-flex items-center gap-1.5">
                                <span className="text-muted-foreground">出站</span>
                                <code className="rounded bg-muted px-1.5 py-0.5 text-[11.5px] text-foreground">{wireModel}</code>
                              </span>
                            )}
                            {effortDiffers && <DrawerReasoningBadge value={entry.attempt.reasoning_effort} />}
                            {reportedDiffersFromWire && reportedModel && (
                              <span className="inline-flex items-center gap-1.5">
                                <span className="text-muted-foreground">上游回报</span>
                                <code
                                  className="rounded px-1.5 py-0.5 text-[11.5px]"
                                  style={{ background: "var(--warn-bg)", color: "var(--warn-fg)" }}
                                  title={`上游回报模型与出站模型 (${wireModel}) 不一致`}
                                >
                                  {reportedModel}
                                </code>
                              </span>
                            )}
                            {showAttemptOp && attemptOpRaw && (
                              <span className="inline-flex items-center gap-1.5">
                                <span className="text-muted-foreground">接口</span>
                                <span>{helpers.formatOperationLabel(attemptOpRaw)}</span>
                              </span>
                            )}
                          </div>

                          {/* Row 4: Inline Diagnostics & Blurred Text Gate for this Attempt */}
                          {attemptDiags.length > 0 && (
                            <div className="grid gap-2 border-t border-border/70 pt-2.5">
                              {attemptDiags.map(({ item, key }) => (
                                <InlineDiagnosticItem
                                  key={key}
                                  item={item}
                                  itemKey={key}
                                  revealed={revealedKeys.has(key)}
                                  textLoading={textRequested && textDiagQuery.isFetching}
                                  textError={textDiagQuery.error instanceof Error ? textDiagQuery.error : null}
                                  onReveal={() => handleRevealKey(key)}
                                  onHide={() => handleHideKey(key)}
                                  onRetry={() => void textDiagQuery.refetch()}
                                />
                              ))}
                            </div>
                          )}

                          {/* In-flight fallback blurred gate when snapshot says has_diagnostic_text before meta finishes */}
                          {hasInFlightTextNotYetLoaded && (
                            <div className="border-t border-border/70 pt-2.5">
                              <BlurredTextGate
                                seed={`inflight-fallback:${requestId}:${entry.ordinal}`}
                                revealed={revealedKeys.has(`inflight-fallback:${requestId}:${entry.ordinal}`)}
                                loading={inFlightMetaQuery.isFetching || (textRequested && textDiagQuery.isFetching)}
                                error={(textDiagQuery.error ?? inFlightMetaQuery.error) instanceof Error
                                  ? ((textDiagQuery.error ?? inFlightMetaQuery.error) as Error)
                                  : null}
                                onReveal={() => {
                                  setPendingRevealAttempt(entry.ordinal);
                                  handleRevealKey(`inflight-fallback:${requestId}:${entry.ordinal}`);
                                }}
                                onHide={() => handleHideKey(`inflight-fallback:${requestId}:${entry.ordinal}`)}
                                onRetry={() => void textDiagQuery.refetch()}
                              />
                            </div>
                          )}

                          {hasFailedAttemptWithoutDiag && (
                            <div className="border-t border-border/70 pt-2 text-[11.5px] text-muted-foreground">
                              未采集错误响应正文（如需留存上游报错片段，请在对应请求配置中开启「保存上游错误文本」）。
                            </div>
                          )}

                          {/* Row 5: Raw Attempt Usage JSON */}
                          {entry.kind === "saved" && entry.attempt.usage != null && (
                            <details className="border-t border-border/70 pt-2">
                              <summary className="text-xs font-medium text-primary">查看原始用量报告 (JSON)</summary>
                              <pre className="json-view mt-2">{JSON.stringify(entry.attempt.usage, null, 2)}</pre>
                            </details>
                          )}
                        </article>
                      </div>
                    );
                  })}
                </div>
              )}
            </section>
          </div>
        </div>
      </aside>
    </>
  );
}
