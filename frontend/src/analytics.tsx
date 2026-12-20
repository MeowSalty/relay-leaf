import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  Activity, AlertTriangle, ArrowUpRight, CalendarClock, ChevronDown, ChevronUp,
  CircleAlert, Clock3, Filter, Gauge, Globe, Info, Layers, RotateCcw, Sparkles, TrendingUp,
} from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState } from "react";
import {
  formatDurationMs, formatSuccessRate, formatTokensPerSec, healthTierLabel, listQuery,
  observationAnalyticsQuery, runtimeHealthQuery,
  type AnalyticsBreakdownDimension, type AnalyticsBreakdownItem, type AnalyticsErrorKind,
  type AnalyticsSeriesPoint, type AnalyticsSeriesStep, type CoverageGap, type CoverageGapReason,
  type HealthTier, type ObservationAnalyticsParams, type ObservationCoverage,
  type RuntimeCredential, type RuntimeUpstream, type UsageCounter, type UsageGroup,
  type UsageSemantics,
} from "./api";
import {
  endpointPaths, nameOf, operationNames, protocols,
  type Credential, type GatewayKey, type Item, type Protocol, type Upstream,
} from "./configuration";
import {
  Badge, Button, DateTime, Empty, ErrorNotice, Field, IdPill, Loading,
  PageHeader, Panel, RefreshButton, ResourceReference,
} from "./ui";

type TimePresetKey = "1h" | "6h" | "24h" | "7d" | "30d" | "90d";
type TimeMode = TimePresetKey | "custom";
type TzMode = "local" | "utc";
type ChartMode = "requests" | "tokens" | "latency";
type HealthViewMode = "upstream" | "credential";

interface AnalyticsFilters {
  caller_id: string;
  upstream_id: string;
  credential_id: string;
  request_profile_id: string;
  model: string;
  wire_model: string;
  operation: string;
  reasoning_effort: string;
}

const emptyFilters: AnalyticsFilters = {
  caller_id: "",
  upstream_id: "",
  credential_id: "",
  request_profile_id: "",
  model: "",
  wire_model: "",
  operation: "",
  reasoning_effort: "",
};

const timePresets: { key: TimePresetKey; label: string; durationMs: number }[] = [
  { key: "1h", label: "近 1 小时", durationMs: 60 * 60 * 1000 },
  { key: "6h", label: "近 6 小时", durationMs: 6 * 60 * 60 * 1000 },
  { key: "24h", label: "近 24 小时", durationMs: 24 * 60 * 60 * 1000 },
  { key: "7d", label: "近 7 天", durationMs: 7 * 24 * 60 * 60 * 1000 },
  { key: "30d", label: "近 30 天", durationMs: 30 * 24 * 60 * 60 * 1000 },
  { key: "90d", label: "近 90 天", durationMs: 90 * 24 * 60 * 60 * 1000 },
];

const seriesStepOptions: { value: AnalyticsSeriesStep; label: string }[] = [
  { value: "auto", label: "自动" },
  { value: "5m", label: "5 分钟" },
  { value: "1h", label: "1 小时" },
  { value: "day", label: "按天" },
];

const breakdownDimensions: { key: AnalyticsBreakdownDimension; label: string; scope: "request" | "attempt" }[] = [
  { key: "model", label: "公开模型", scope: "request" },
  { key: "caller", label: "调用方 Key", scope: "request" },
  { key: "upstream", label: "上游接入", scope: "attempt" },
  { key: "credential", label: "上游凭据", scope: "attempt" },
  { key: "wire_model", label: "出站模型", scope: "attempt" },
  { key: "request_profile", label: "请求配置", scope: "request" },
  { key: "operation", label: "接口类型", scope: "request" },
  { key: "reasoning_effort", label: "推理等级", scope: "request" },
];

const usageSemanticsLabels: Record<UsageSemantics, string> = {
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

const errorKindMeta: Record<AnalyticsErrorKind, { label: string; tone: "danger" | "warn" | "neutral" }> = {
  gateway: { label: "网关", tone: "warn" },
  upstream: { label: "上游", tone: "danger" },
  transport: { label: "传输", tone: "danger" },
  policy: { label: "策略", tone: "warn" },
};

const gapReasonLabels: Record<CoverageGapReason, string> = {
  queue_full: "保存队列已满",
  save_failed: "保存失败",
  encoding_failed: "记录编码失败",
};

const ALL_OPERATION_OPTIONS: { value: string; label: string }[] = (Object.keys(endpointPaths) as Protocol[]).flatMap(
  (proto) =>
    Object.keys(endpointPaths[proto]).map((verOp) => {
      const slash = verOp.indexOf("/");
      const version = slash >= 0 ? verOp.slice(0, slash) : "";
      const op = slash >= 0 ? verOp.slice(slash + 1) : verOp;
      const value = `${proto}/${verOp}`;
      const label = `${protocols[proto]} · ${operationNames[op] ?? op} (${version})`;
      return { value, label };
    }),
);

function pad2(v: number): string {
  return String(v).padStart(2, "0");
}

function toLocalDateTimeInput(date: Date): string {
  return `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}T${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
}

function parseLocalToISO(localVal: string): string {
  if (!localVal) return "";
  const d = new Date(localVal);
  return Number.isNaN(d.getTime()) ? "" : d.toISOString();
}

function formatOffsetLabel(offsetMin: number): string {
  if (offsetMin === 0) return "UTC";
  const sign = offsetMin > 0 ? "+" : "-";
  const abs = Math.abs(offsetMin);
  const h = Math.floor(abs / 60);
  const m = abs % 60;
  return m > 0 ? `UTC${sign}${h}:${pad2(m)}` : `UTC${sign}${h}`;
}

function formatCount(n: number): string {
  if (!Number.isFinite(n)) return "0";
  return Math.round(n).toLocaleString("en-US");
}

function formatCompact(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2).replace(/\.?0+$/, "")}B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1).replace(/\.0$/, "")}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1).replace(/\.0$/, "")}k`;
  return String(Math.round(n));
}

function formatPct(num: number, denom: number): string {
  if (denom <= 0 || !Number.isFinite(num) || !Number.isFinite(denom)) return "—";
  const pct = Math.max(0, Math.min(100, (num / denom) * 100));
  return `${pct >= 99.95 ? "100" : pct.toFixed(1).replace(/\.0$/, "")}%`;
}

function parseCounter(counter?: UsageCounter): number {
  if (!counter?.value) return 0;
  const n = Number(counter.value);
  return Number.isFinite(n) && n > 0 ? n : 0;
}

interface SemanticTokenMetrics {
  semantics: UsageSemantics;
  totalInput: number;
  freshInput: number;
  cacheRead: number;
  cacheCreate: number;
  cachePct: number;
  output: number;
  reasoning: number;
  total: number;
  hasSeparateCache: boolean;
  extraCounters: { key: string; label: string; value: number }[];
}

const extraCounterLabels: Record<string, string> = {
  tool_use_prompt: "工具输入",
  input_count: "预计输入",
  total_count: "预计总计",
  cached_input_count: "预计缓存",
};

function parseSemanticGroup(group?: UsageGroup): SemanticTokenMetrics | undefined {
  if (!group?.counters) return undefined;
  const c = group.counters;
  const inputRaw = parseCounter(c.input) || parseCounter(c.input_count);
  const output = parseCounter(c.output);
  const cachedIncluded = parseCounter(c.cached_input) || parseCounter(c.cached_input_count);
  const cacheReadSeparate = parseCounter(c.cache_read_input);
  const cacheCreate = parseCounter(c.cache_creation_input);
  const reasoning = parseCounter(c.reasoning) || parseCounter(c.thinking_output) || parseCounter(c.thoughts);
  const explicitTotal = parseCounter(c.total) || parseCounter(c.total_count);

  const hasSeparateCache = c.cache_read_input !== undefined || c.cache_creation_input !== undefined;
  const cacheRead = hasSeparateCache ? cacheReadSeparate : cachedIncluded;
  const totalInput = hasSeparateCache ? inputRaw + cacheReadSeparate + cacheCreate : inputRaw;
  const freshInput = hasSeparateCache ? inputRaw + cacheCreate : Math.max(0, inputRaw - cachedIncluded);
  const total = explicitTotal > 0 ? explicitTotal : totalInput + output;

  const cachePct = cacheRead > 0 && totalInput > 0
    ? Math.min(100, (cacheRead / totalInput) * 100)
    : 0;

  const knownKeys = new Set([
    "input", "input_count", "output", "cached_input", "cached_input_count",
    "cache_read_input", "cache_creation_input", "reasoning", "thinking_output",
    "thoughts", "total", "total_count",
  ]);
  const extraCounters = Object.entries(c)
    .filter(([k]) => !knownKeys.has(k))
    .map(([k, v]) => ({ key: k, label: extraCounterLabels[k] ?? k, value: parseCounter(v) }))
    .filter((x) => x.value > 0);

  return {
    semantics: group.semantics,
    totalInput,
    freshInput,
    cacheRead,
    cacheCreate,
    cachePct,
    output,
    reasoning,
    total,
    hasSeparateCache,
    extraCounters,
  };
}

function formatOperationShort(operation?: string): string {
  if (!operation) return "—";
  const parts = operation.split("/");
  if (parts.length >= 3) {
    const family = parts[0];
    const version = parts[1];
    const op = parts.slice(2).join("/");
    const protoLabel = Object.hasOwn(protocols, family) ? protocols[family as Protocol] : family;
    const opLabel = operationNames[op] ?? op;
    return `${protoLabel} · ${opLabel} (${version})`;
  }
  return operationNames[operation] ?? operation;
}

function formatBucketTick(iso: string, step: "5m" | "1h" | "day", tzMode: TzMode): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  if (tzMode === "utc") {
    const mm = pad2(d.getUTCMonth() + 1);
    const dd = pad2(d.getUTCDate());
    const hh = pad2(d.getUTCHours());
    const mi = pad2(d.getUTCMinutes());
    if (step === "day") return `${mm}-${dd}`;
    if (step === "1h") return `${mm}-${dd} ${hh}:00`;
    return `${hh}:${mi}`;
  }
  const mm = pad2(d.getMonth() + 1);
  const dd = pad2(d.getDate());
  const hh = pad2(d.getHours());
  const mi = pad2(d.getMinutes());
  if (step === "day") return `${mm}-${dd}`;
  if (step === "1h") return `${mm}-${dd} ${hh}:00`;
  return `${hh}:${mi}`;
}

function formatBucketRange(startIso: string, endIso: string, tzMode: TzMode): string {
  const s = new Date(startIso);
  const e = new Date(endIso);
  if (Number.isNaN(s.getTime()) || Number.isNaN(e.getTime())) return `${startIso} ~ ${endIso}`;
  const fmt = (d: Date) => {
    if (tzMode === "utc") {
      return `${d.getUTCFullYear()}-${pad2(d.getUTCMonth() + 1)}-${pad2(d.getUTCDate())} ${pad2(d.getUTCHours())}:${pad2(d.getUTCMinutes())} UTC`;
    }
    return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  };
  const sameDay = tzMode === "utc"
    ? s.getUTCFullYear() === e.getUTCFullYear() && s.getUTCMonth() === e.getUTCMonth() && s.getUTCDate() === e.getUTCDate()
    : s.getFullYear() === e.getFullYear() && s.getMonth() === e.getMonth() && s.getDate() === e.getDate();
  if (sameDay) {
    const endTime = tzMode === "utc"
      ? `${pad2(e.getUTCHours())}:${pad2(e.getUTCMinutes())} UTC`
      : `${pad2(e.getHours())}:${pad2(e.getMinutes())}`;
    const startPart = tzMode === "utc"
      ? `${s.getUTCFullYear()}-${pad2(s.getUTCMonth() + 1)}-${pad2(s.getUTCDate())} ${pad2(s.getUTCHours())}:${pad2(s.getUTCMinutes())}`
      : `${s.getFullYear()}-${pad2(s.getMonth() + 1)}-${pad2(s.getDate())} ${pad2(s.getHours())}:${pad2(s.getMinutes())}`;
    return `${startPart} – ${endTime}`;
  }
  return `${fmt(s)} – ${fmt(e)}`;
}

function parseCoverageGaps(coverage?: ObservationCoverage): CoverageGap[] {
  if (!coverage || typeof coverage === "string") return [];
  return Array.isArray(coverage.known_gaps) ? coverage.known_gaps : [];
}

function healthTone(tier?: HealthTier): "good" | "warn" | "danger" {
  if (tier === "suspended") return "danger";
  if (tier === "degraded") return "warn";
  return "good";
}

function niceAxisMax(maxVal: number): number {
  if (maxVal <= 0) return 4;
  const mag = Math.pow(10, Math.floor(Math.log10(maxVal)));
  const norm = maxVal / mag;
  const nice = norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 5 ? 5 : 10;
  return nice * mag;
}

function buildObservationsSearch(params: Record<string, string | undefined>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(params)) {
    if (v?.trim()) out[k] = v.trim();
  }
  return out;
}

export function AnalyticsPage() {
  const navigate = useNavigate();
  const baseId = useId();
  const localTzOffsetMin = useMemo(() => -new Date().getTimezoneOffset(), []);

  const [timeMode, setTimeMode] = useState<TimeMode>("24h");
  const [nowAnchor, setNowAnchor] = useState<number>(() => Date.now());
  const [customSince, setCustomSince] = useState<string>(() => toLocalDateTimeInput(new Date(Date.now() - 24 * 60 * 60 * 1000)));
  const [customUntil, setCustomUntil] = useState<string>(() => toLocalDateTimeInput(new Date()));
  const [seriesStep, setSeriesStep] = useState<AnalyticsSeriesStep>("auto");
  const [tzMode, setTzMode] = useState<TzMode>("local");
  const [showFilters, setShowFilters] = useState(false);
  const [draftFilters, setDraftFilters] = useState<AnalyticsFilters>(emptyFilters);
  const [appliedFilters, setAppliedFilters] = useState<AnalyticsFilters>(emptyFilters);
  const [autoRefresh, setAutoRefresh] = useState(false);

  const [selectedSemantics, setSelectedSemantics] = useState<UsageSemantics | "">("");
  const [chartMode, setChartMode] = useState<ChartMode>("requests");
  const [breakdownBy, setBreakdownBy] = useState<AnalyticsBreakdownDimension>("model");
  const [healthView, setHealthView] = useState<HealthViewMode>("upstream");

  // Catalog lookups for readable names
  const keysQuery = useQuery(listQuery<GatewayKey>("/gateway-keys"));
  const upstreamsQuery = useQuery(listQuery<Upstream>("/upstreams"));
  const credentialsQuery = useQuery(listQuery<Credential>("/credentials"));
  const profilesQuery = useQuery(listQuery<Item>("/request-profiles"));

  const keyMap = useMemo(() => new Map((keysQuery.data ?? []).map((k) => [k.id, k])), [keysQuery.data]);
  const upstreamMap = useMemo(() => new Map((upstreamsQuery.data ?? []).map((u) => [u.id, u])), [upstreamsQuery.data]);
  const credentialMap = useMemo(() => new Map((credentialsQuery.data ?? []).map((c) => [c.id, c])), [credentialsQuery.data]);
  const profileMap = useMemo(() => new Map((profilesQuery.data ?? []).map((p) => [p.id, p])), [profilesQuery.data]);

  // Auto-refresh anchor every 30s when enabled and in preset mode
  useEffect(() => {
    if (!autoRefresh) return;
    const timer = window.setInterval(() => {
      if (timeMode !== "custom") {
        setNowAnchor(Date.now());
      }
    }, 30_000);
    return () => window.clearInterval(timer);
  }, [autoRefresh, timeMode]);

  const { sinceISO, untilISO, timeOrderError } = useMemo(() => {
    if (timeMode === "custom") {
      const s = parseLocalToISO(customSince);
      const u = parseLocalToISO(customUntil);
      const bad = Boolean(s && u && Date.parse(s) > Date.parse(u));
      return { sinceISO: s, untilISO: u, timeOrderError: bad };
    }
    const preset = timePresets.find((p) => p.key === timeMode) ?? timePresets[2];
    const untilDate = new Date(nowAnchor);
    const sinceDate = new Date(nowAnchor - preset.durationMs);
    return { sinceISO: sinceDate.toISOString(), untilISO: untilDate.toISOString(), timeOrderError: false };
  }, [timeMode, nowAnchor, customSince, customUntil]);

  const tzOffsetMin = tzMode === "local" ? localTzOffsetMin : 0;

  const analyticsParams: ObservationAnalyticsParams = useMemo(() => ({
    since: sinceISO || undefined,
    until: untilISO || undefined,
    series_step: seriesStep,
    tz_offset_min: tzOffsetMin,
    caller_id: appliedFilters.caller_id || undefined,
    request_profile_id: appliedFilters.request_profile_id || undefined,
    model: appliedFilters.model || undefined,
    operation: appliedFilters.operation || undefined,
    reasoning_effort: appliedFilters.reasoning_effort || undefined,
    upstream_id: appliedFilters.upstream_id || undefined,
    credential_id: appliedFilters.credential_id || undefined,
    wire_model: appliedFilters.wire_model || undefined,
    breakdown_by: breakdownBy,
    top_n: 20,
  }), [sinceISO, untilISO, seriesStep, tzOffsetMin, appliedFilters, breakdownBy]);

  const analyticsQuery = useQuery({
    ...observationAnalyticsQuery(analyticsParams),
    enabled: !timeOrderError,
    refetchInterval: autoRefresh ? 30_000 : false,
  });

  const runtimeHealth = useQuery({
    ...runtimeHealthQuery(),
    refetchInterval: autoRefresh ? 15_000 : false,
  });

  const data = analyticsQuery.data;

  // Available semantic usage groups (prefer request groups, fallback to attempt groups)
  const availableGroups = useMemo(() => {
    const reqGroups = data?.summary.requests.groups ?? [];
    const attGroups = data?.summary.attempts.groups ?? [];
    return reqGroups.length > 0 ? reqGroups : attGroups;
  }, [data]);

  const activeSemantics: UsageSemantics | "" = useMemo(() => {
    if (!availableGroups.length) return "";
    if (selectedSemantics && availableGroups.some((g) => g.semantics === selectedSemantics)) {
      return selectedSemantics;
    }
    return availableGroups[0].semantics;
  }, [availableGroups, selectedSemantics]);

  const activeGroupMetrics = useMemo(() => {
    if (!activeSemantics) return undefined;
    const match = availableGroups.find((g) => g.semantics === activeSemantics);
    return parseSemanticGroup(match);
  }, [availableGroups, activeSemantics]);

  const activeFilterCount = useMemo(
    () => Object.values(appliedFilters).filter((v) => v.trim() !== "").length,
    [appliedFilters],
  );

  const hasDraftFilterChanges = JSON.stringify(draftFilters) !== JSON.stringify(appliedFilters);

  function handleRefresh() {
    if (timeMode !== "custom") {
      setNowAnchor(Date.now());
    } else {
      void analyticsQuery.refetch();
    }
    void runtimeHealth.refetch();
  }

  function applyFilterSubmit() {
    setAppliedFilters({ ...draftFilters });
  }

  function resetFilters() {
    setDraftFilters(emptyFilters);
    setAppliedFilters(emptyFilters);
  }

  function drillDownToObservations(overrides: {
    since?: string;
    until?: string;
    view?: "request" | "attempt";
    caller_id?: string;
    model?: string;
    reasoning_effort?: string;
    outcome?: string;
    upstream_id?: string;
    credential_id?: string;
    wire_model?: string;
  }) {
    const hasAttemptFilter = Boolean(
      overrides.view === "attempt" ||
      overrides.upstream_id ||
      overrides.credential_id ||
      overrides.wire_model ||
      appliedFilters.upstream_id ||
      appliedFilters.credential_id ||
      appliedFilters.wire_model,
    );
    const view = overrides.view ?? (hasAttemptFilter ? "attempt" : "request");
    const search = buildObservationsSearch({
      since: overrides.since ?? sinceISO,
      until: overrides.until ?? untilISO,
      view,
      caller_id: overrides.caller_id ?? appliedFilters.caller_id,
      model: view === "request" ? (overrides.model ?? appliedFilters.model) : undefined,
      reasoning_effort: overrides.reasoning_effort ?? appliedFilters.reasoning_effort,
      outcome: overrides.outcome,
      upstream_id: view === "attempt" ? (overrides.upstream_id ?? appliedFilters.upstream_id) : undefined,
      credential_id: view === "attempt" ? (overrides.credential_id ?? appliedFilters.credential_id) : undefined,
      wire_model: view === "attempt" ? (overrides.wire_model ?? appliedFilters.wire_model) : undefined,
    });
    void navigate({
      to: "/$category",
      params: { category: "observations" },
      search: search as never,
    });
  }

  // Retention hints
  const retentionNotice = useMemo(() => {
    if (!data?.retention || !sinceISO) return null;
    const reqSince = Date.parse(sinceISO);
    const ret1h = Date.parse(data.retention.rollup_1h_retained_after);
    const ret5m = Date.parse(data.retention.rollup_5m_retained_after);
    if (Number.isFinite(reqSince) && Number.isFinite(ret1h) && reqSince < ret1h) {
      return {
        tone: "warn" as const,
        text: `所选起始时间早于 1 小时预聚合保留水位（`,
        watermark: data.retention.rollup_1h_retained_after,
        suffix: "），更早时段的统计数据已按留存策略清理。",
      };
    }
    if (data.resolution === "5m" && Number.isFinite(reqSince) && Number.isFinite(ret5m) && reqSince < ret5m) {
      return {
        tone: "neutral" as const,
        text: "所选起始时间早于 5 分钟预聚合保留水位（",
        watermark: data.retention.rollup_5m_retained_after,
        suffix: "），早于该时刻的 5 分钟细粒度桶已裁切；切换为「1 小时」粒度可查看更长历史。",
      };
    }
    return null;
  }, [data, sinceISO]);

  const gaps = parseCoverageGaps(data?.coverage);
  const reqSummary = data?.summary.requests;
  const attSummary = data?.summary.attempts;

  return (
    <>
      <PageHeader
        title="统计分析"
        description="基于预聚合统计桶查看多周期流量趋势、Token 消耗、估算延迟分位、多维排行与实时渠道表现。"
        actions={
          <>
            <Link
              className="button button-quiet !text-xs"
              to="/$category"
              params={{ category: "observations" }}
            >
              前往明细观测 <ArrowUpRight size={13} />
            </Link>
            <Button
              variant={autoRefresh ? "default" : "outline"}
              aria-pressed={autoRefresh}
              title={autoRefresh ? "每 30 秒自动刷新统计与实时健康，点击暂停" : "开启后每 30 秒自动刷新统计与实时健康"}
              onClick={() => setAutoRefresh((prev) => !prev)}
            >
              <Activity size={14} className={autoRefresh ? "animate-pulse" : undefined} />
              {autoRefresh ? "自动刷新 30s" : "自动刷新"}
            </Button>
            <RefreshButton
              busy={analyticsQuery.isFetching || runtimeHealth.isFetching}
              onClick={handleRefresh}
            />
          </>
        }
      />

      <div className="section-stack">
        {/* 顶部控制条 */}
        <Panel>
          <div className="grid gap-3 p-4">
            <div className="flex flex-wrap items-center justify-between gap-2.5">
              {/* 时间预设 */}
              <div className="catalog-controls" role="group" aria-label="统计时间范围">
                {timePresets.map((preset) => {
                  const active = timeMode === preset.key;
                  return (
                    <Button
                      key={preset.key}
                      variant="outline"
                      aria-pressed={active}
                      className={"!min-h-7.5 !px-2.5 !py-1 !text-xs" + (active ? " catalog-range-active" : "")}
                      onClick={() => {
                        setTimeMode(preset.key);
                        setNowAnchor(Date.now());
                      }}
                    >
                      {preset.label}
                    </Button>
                  );
                })}
                <Button
                  variant="outline"
                  aria-pressed={timeMode === "custom"}
                  className={"!min-h-7.5 !px-2.5 !py-1 !text-xs" + (timeMode === "custom" ? " catalog-range-active" : "")}
                  onClick={() => setTimeMode("custom")}
                >
                  <CalendarClock size={13} />自定义
                </Button>
              </div>

              {/* 粒度、时区与筛选展开 */}
              <div className="flex flex-wrap items-center gap-2">
                <div className="view-switcher" role="group" aria-label="时间粒度">
                  {seriesStepOptions.map((opt) => (
                    <button
                      key={opt.value}
                      type="button"
                      data-active={seriesStep === opt.value}
                      aria-pressed={seriesStep === opt.value}
                      onClick={() => setSeriesStep(opt.value)}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>

                <div
                  className="view-switcher"
                  role="group"
                  aria-label="时区显示"
                  title="服务端统一以 UTC 存储预聚合桶，前端按所选时区归组与展示坐标轴"
                >
                  <button
                    type="button"
                    data-active={tzMode === "local"}
                    aria-pressed={tzMode === "local"}
                    onClick={() => setTzMode("local")}
                  >
                    <Globe size={12} />本地 ({formatOffsetLabel(localTzOffsetMin)})
                  </button>
                  <button
                    type="button"
                    data-active={tzMode === "utc"}
                    aria-pressed={tzMode === "utc"}
                    onClick={() => setTzMode("utc")}
                  >
                    UTC
                  </button>
                </div>

                <Button
                  variant={showFilters || activeFilterCount > 0 ? "default" : "outline"}
                  className="!min-h-7.5 !px-2.5 !py-1 !text-xs"
                  aria-expanded={showFilters}
                  onClick={() => setShowFilters((prev) => !prev)}
                >
                  <Filter size={13} />
                  维度筛选
                  {activeFilterCount > 0 && (
                    <span className="mono-num ml-0.5 rounded-full bg-white/20 px-1.5 text-[11px]">{activeFilterCount}</span>
                  )}
                  {showFilters ? <ChevronUp size={13} /> : <ChevronDown size={13} />}
                </Button>
              </div>
            </div>

            {/* 自定义起止时间 */}
            {timeMode === "custom" && (
              <div className="grid grid-cols-1 items-start gap-3 rounded-[8px] border border-border bg-muted/35 p-3 sm:grid-cols-2">
                <Field label="开始时间（本地）" error={timeOrderError ? "开始时间不能晚于结束时间。" : undefined}>
                  <input
                    type="datetime-local"
                    value={customSince}
                    onChange={(e) => setCustomSince(e.target.value)}
                  />
                </Field>
                <Field label="结束时间（本地）">
                  <input
                    type="datetime-local"
                    value={customUntil}
                    onChange={(e) => setCustomUntil(e.target.value)}
                  />
                </Field>
              </div>
            )}

            {/* 可展开维度筛选 */}
            {showFilters && (
              <form
                className="grid gap-3 rounded-[8px] border border-border bg-muted/25 p-3.5"
                onSubmit={(e) => {
                  e.preventDefault();
                  applyFilterSubmit();
                }}
              >
                <div className="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
                  <Field label="调用方 Key">
                    <select
                      aria-label="调用方 Key"
                      value={draftFilters.caller_id}
                      onChange={(e) => setDraftFilters((prev) => ({ ...prev, caller_id: e.target.value }))}
                    >
                      <option value="">全部调用方</option>
                      {(keysQuery.data ?? []).map((k) => (
                        <option key={k.id} value={k.id}>{nameOf(k)} (#{k.id})</option>
                      ))}
                    </select>
                  </Field>

                  <Field label="请求配置">
                    <select
                      aria-label="请求配置"
                      value={draftFilters.request_profile_id}
                      onChange={(e) => setDraftFilters((prev) => ({ ...prev, request_profile_id: e.target.value }))}
                    >
                      <option value="">全部请求配置</option>
                      {(profilesQuery.data ?? []).map((p) => (
                        <option key={p.id} value={p.id}>{nameOf(p)} (#{p.id})</option>
                      ))}
                    </select>
                  </Field>

                  <Field label="上游接入">
                    <select
                      aria-label="上游接入"
                      value={draftFilters.upstream_id}
                      onChange={(e) => setDraftFilters((prev) => ({ ...prev, upstream_id: e.target.value }))}
                    >
                      <option value="">全部上游接入</option>
                      {(upstreamsQuery.data ?? []).map((u) => (
                        <option key={u.id} value={u.id}>{nameOf(u)} (#{u.id})</option>
                      ))}
                    </select>
                  </Field>

                  <Field label="上游凭据">
                    <select
                      aria-label="上游凭据"
                      value={draftFilters.credential_id}
                      onChange={(e) => setDraftFilters((prev) => ({ ...prev, credential_id: e.target.value }))}
                    >
                      <option value="">全部上游凭据</option>
                      {(credentialsQuery.data ?? []).map((c) => (
                        <option key={c.id} value={c.id}>{nameOf(c)} (#{c.id})</option>
                      ))}
                    </select>
                  </Field>

                  <Field label="公开模型">
                    <input
                      placeholder="精确匹配公开请求模型…"
                      value={draftFilters.model}
                      onChange={(e) => setDraftFilters((prev) => ({ ...prev, model: e.target.value }))}
                    />
                  </Field>

                  <Field label="出站模型">
                    <input
                      placeholder="精确匹配上游出站模型…"
                      value={draftFilters.wire_model}
                      onChange={(e) => setDraftFilters((prev) => ({ ...prev, wire_model: e.target.value }))}
                    />
                  </Field>

                  <Field label="接口操作">
                    <select
                      aria-label="接口操作"
                      value={draftFilters.operation}
                      onChange={(e) => setDraftFilters((prev) => ({ ...prev, operation: e.target.value }))}
                    >
                      <option value="">全部接口操作</option>
                      {ALL_OPERATION_OPTIONS.map((op) => (
                        <option key={op.value} value={op.value}>{op.label}</option>
                      ))}
                    </select>
                  </Field>

                  <Field label="推理等级">
                    <input
                      list={`${baseId}-effort`}
                      placeholder="如 low / medium / high…"
                      value={draftFilters.reasoning_effort}
                      onChange={(e) => setDraftFilters((prev) => ({ ...prev, reasoning_effort: e.target.value }))}
                    />
                    <datalist id={`${baseId}-effort`}>
                      <option value="none" />
                      <option value="minimal" />
                      <option value="low" />
                      <option value="medium" />
                      <option value="high" />
                      <option value="xhigh" />
                      <option value="max" />
                    </datalist>
                  </Field>
                </div>

                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs text-muted-foreground">
                    提示：上游 / 凭据 / 出站模型筛选作用于上游尝试统计与趋势；公开模型 / 请求配置 / 接口操作作用于请求统计。
                  </span>
                  <div className="form-actions">
                    <Button type="submit" disabled={!hasDraftFilterChanges && activeFilterCount === 0}>
                      应用筛选
                    </Button>
                    {(activeFilterCount > 0 || Object.values(draftFilters).some(Boolean)) && (
                      <Button variant="quiet" onClick={resetFilters}>
                        <RotateCcw size={13} />清空筛选
                      </Button>
                    )}
                  </div>
                </div>
              </form>
            )}

            {/* 当前分辨率与口径元信息条 */}
            <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border pt-2.5 text-xs text-muted-foreground">
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                {data && (
                  <>
                    <span className="inline-flex items-center gap-1">
                      <Layers size={12} aria-hidden />
                      底层桶：<strong className="mono-num text-foreground">{data.resolution}</strong>
                      {" · "}展示步长：<strong className="mono-num text-foreground">{data.series_step}</strong>
                    </span>
                    <span>
                      时区：<strong className="mono-num text-foreground">{formatOffsetLabel(data.tz_offset_min)}</strong>（服务端 UTC 存储，前端按所选时区归组）
                    </span>
                  </>
                )}
              </div>
              <div className="flex flex-wrap items-center gap-2">
                {gaps.length === 0 && data && (
                  <span className="inline-flex items-center gap-1.5 rounded-full border border-border bg-muted/50 px-2 py-0.5 text-[11.5px]">
                    <span className="size-1.5 rounded-full" style={{ background: "var(--good-fg)" }} />
                    未发现写入缺失
                  </span>
                )}
                <span className="inline-flex items-center gap-1 rounded-full border border-border bg-muted/40 px-2 py-0.5 text-[11.5px]">
                  <Info size={11} aria-hidden />
                  直方图估算分位 · 均值精确
                </span>
              </div>
            </div>
          </div>
        </Panel>

        {/* 覆盖缺口提示 */}
        {gaps.length > 0 && (
          <div role="alert" className="notice notice-warn px-3.5 py-3 text-xs">
            <CircleAlert size={16} />
            <div>
              <strong>统计完整度待核实 · 发现 {gaps.length} 段观测写入缺失</strong>
              <p>所选时段内存在全局观测写入缺失（不归因于单一调用方或上游），预聚合统计仅覆盖已落库样本：</p>
              <ul className="mt-2 grid gap-1.5">
                {gaps.map((gap, i) => (
                  <li key={i} className="flex flex-wrap items-center gap-2 rounded-[6px] border border-current/20 bg-black/[0.03] px-2.5 py-1.5 dark:bg-white/[0.04]">
                    <DateTime value={gap.since} />
                    <span>—</span>
                    <DateTime value={gap.until} />
                    <Badge tone="warn">{gapReasonLabels[gap.reason] ?? gap.reason}</Badge>
                  </li>
                ))}
              </ul>
            </div>
          </div>
        )}

        {/* 留存水位提示 */}
        {retentionNotice && (
          <div role="status" className={`notice ${retentionNotice.tone === "warn" ? "notice-warn" : ""} px-3.5 py-2.5 text-xs`}>
            <Clock3 size={15} />
            <div className="flex flex-wrap items-center gap-1">
              <span>{retentionNotice.text}</span>
              <DateTime value={retentionNotice.watermark} />
              <span>{retentionNotice.suffix}</span>
            </div>
          </div>
        )}

        {analyticsQuery.isLoading && (
          <Panel><Loading /></Panel>
        )}

        {analyticsQuery.error && (
          <ErrorNotice error={analyticsQuery.error} reload={() => void analyticsQuery.refetch()} />
        )}

        {data && reqSummary && attSummary && (
          <>
            {/* 板块 1：核心汇总卡片 */}
            <div className="grid grid-cols-1 gap-3.5 md:grid-cols-2 xl:grid-cols-4">
              {/* 卡片 1：请求总量 */}
              <div className="surface flex flex-col justify-between gap-2.5 p-4">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground">请求总量</span>
                  <Badge tone={reqSummary.failed > 0 ? "warn" : "good"} dot={false} className="mono-num">
                    一次成功 {formatPct(reqSummary.first_try_ok, reqSummary.total - reqSummary.canceled)}
                  </Badge>
                </div>
                <div>
                  <div className="mono-num text-[26px] leading-none font-semibold text-foreground">
                    {formatCount(reqSummary.total)}
                  </div>
                  <div className="mono-num mt-2 flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs">
                    <span style={{ color: "var(--good-fg)" }}>成功 {formatCount(reqSummary.ok)}</span>
                    <span style={{ color: reqSummary.failed > 0 ? "var(--danger-fg)" : "var(--muted-fg)" }}>
                      失败 {formatCount(reqSummary.failed)}
                    </span>
                    <span className="text-muted-foreground">取消 {formatCount(reqSummary.canceled)}</span>
                  </div>
                </div>
                <div className="mono-num flex flex-wrap items-center justify-between gap-1 border-t border-border pt-2 text-[11.5px] text-muted-foreground">
                  <span>重试请求 {formatCount(reqSummary.retried_requests)}</span>
                  <span>
                    重试兜底 {reqSummary.retried_requests > 0
                      ? `${formatCount(reqSummary.retry_recovered)} (${formatPct(reqSummary.retry_recovered, reqSummary.retried_requests)})`
                      : "—"}
                  </span>
                </div>
              </div>

              {/* 卡片 2：尝试成功率与结果分布 */}
              <div className="surface flex flex-col justify-between gap-2.5 p-4">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground">上游尝试成功率</span>
                  <Badge
                    tone={
                      attSummary.outcomes.server_or_transport > 0
                        ? "danger"
                        : attSummary.outcomes.rate_limited_429 > 0
                          ? "warn"
                          : "good"
                    }
                    dot={false}
                    className="mono-num"
                  >
                    总尝试 {formatCount(attSummary.total)}
                  </Badge>
                </div>
                <div>
                  <div className="mono-num text-[26px] leading-none font-semibold text-foreground">
                    {formatSuccessRate(attSummary.outcomes) ?? "—"}
                  </div>
                  <div className="mono-num mt-2 flex flex-wrap items-center gap-1.5 text-[11.5px]">
                    <span className="rounded px-1.5 py-0.5" style={{ background: "var(--good-bg)", color: "var(--good-fg)" }}>
                      2xx {formatCount(attSummary.outcomes.success_2xx)}
                    </span>
                    {attSummary.outcomes.rate_limited_429 > 0 && (
                      <span className="rounded px-1.5 py-0.5" style={{ background: "var(--warn-bg)", color: "var(--warn-fg)" }}>
                        429 {formatCount(attSummary.outcomes.rate_limited_429)}
                      </span>
                    )}
                    {attSummary.outcomes.client_4xx > 0 && (
                      <span className="rounded px-1.5 py-0.5" style={{ background: "var(--warn-bg)", color: "var(--warn-fg)" }}>
                        4xx {formatCount(attSummary.outcomes.client_4xx)}
                      </span>
                    )}
                    {attSummary.outcomes.server_or_transport > 0 && (
                      <span className="rounded px-1.5 py-0.5" style={{ background: "var(--danger-bg)", color: "var(--danger-fg)" }}>
                        5xx/传输 {formatCount(attSummary.outcomes.server_or_transport)}
                      </span>
                    )}
                    {attSummary.outcomes.canceled > 0 && (
                      <span className="rounded bg-muted px-1.5 py-0.5 text-muted-foreground">
                        取消 {formatCount(attSummary.outcomes.canceled)}
                      </span>
                    )}
                  </div>
                </div>
                <div className="mono-num flex items-center justify-between border-t border-border pt-2 text-[11.5px] text-muted-foreground">
                  <span>平均尝试/请求</span>
                  <span className="text-foreground">
                    {reqSummary.total > 0 ? (attSummary.total / reqSummary.total).toFixed(2) : "—"}
                  </span>
                </div>
              </div>

              {/* 卡片 3：Token 用量摘要（按单语义分组，不跨组硬加） */}
              <div className="surface flex flex-col justify-between gap-2.5 p-4">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground">Token 用量（按语义组）</span>
                  {availableGroups.length > 1 ? (
                    <select
                      aria-label="选择计量语义分组"
                      className="!min-h-6 !w-auto max-w-[10.5rem] !rounded-md !px-2 !py-0.5 !text-[11px]"
                      value={activeSemantics}
                      onChange={(e) => setSelectedSemantics(e.target.value as UsageSemantics)}
                    >
                      {availableGroups.map((g) => (
                        <option key={g.semantics} value={g.semantics}>
                          {usageSemanticsLabels[g.semantics] ?? g.semantics}
                        </option>
                      ))}
                    </select>
                  ) : activeSemantics ? (
                    <Badge tone="neutral" dot={false} className="!text-[11px]">
                      {usageSemanticsLabels[activeSemantics] ?? activeSemantics}
                    </Badge>
                  ) : null}
                </div>
                {activeGroupMetrics ? (
                  <>
                    <div>
                      <div
                        className="mono-num text-[26px] leading-none font-semibold text-foreground"
                        title={`总计 ${formatCount(activeGroupMetrics.total)} Tokens`}
                      >
                        {formatCompact(activeGroupMetrics.total)}
                      </div>
                      <div className="mono-num mt-2 flex flex-wrap items-center gap-x-2.5 gap-y-1 text-xs text-muted-foreground">
                        <span>输入 <strong className="text-foreground">{formatCompact(activeGroupMetrics.totalInput)}</strong></span>
                        <span>输出 <strong className="text-foreground">{formatCompact(activeGroupMetrics.output)}</strong></span>
                        {activeGroupMetrics.reasoning > 0 && (
                          <span className="text-violet-600 dark:text-violet-400">
                            思考 {formatCompact(activeGroupMetrics.reasoning)}
                          </span>
                        )}
                      </div>
                    </div>
                    <div className="mono-num flex flex-wrap items-center justify-between gap-1 border-t border-border pt-2 text-[11.5px] text-muted-foreground">
                      <span>
                        缓存命中{" "}
                        <strong style={{ color: activeGroupMetrics.cacheRead > 0 ? "var(--good-fg)" : undefined }}>
                          {activeGroupMetrics.cacheRead > 0
                            ? `${formatCompact(activeGroupMetrics.cacheRead)} (${activeGroupMetrics.cachePct.toFixed(1).replace(/\.0$/, "")}%)`
                            : "0"}
                        </strong>
                      </span>
                      {activeGroupMetrics.hasSeparateCache && activeGroupMetrics.cacheCreate > 0 ? (
                        <span title="Anthropic 缓存写入 Tokens">建缓存 {formatCompact(activeGroupMetrics.cacheCreate)}</span>
                      ) : availableGroups.length > 1 ? (
                        <span>共 {availableGroups.length} 语义组</span>
                      ) : null}
                    </div>
                  </>
                ) : (
                  <div className="py-3 text-xs text-muted-foreground">当前时段暂无已归类 Token 用量。</div>
                )}
              </div>

              {/* 卡片 4：延迟与输出速率 */}
              <div className="surface flex flex-col justify-between gap-2.5 p-4">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs font-medium text-muted-foreground">延迟与流式速率</span>
                  <span
                    className="rounded bg-muted px-1.5 py-0.5 text-[10.5px] text-muted-foreground"
                    title="P50/P95 由对数桶直方图估算，均值由精确累计和计算"
                  >
                    直方图估算 · 均值精确
                  </span>
                </div>
                <div className="grid gap-1.5 text-xs mono-num">
                  <div className="flex items-baseline justify-between gap-2">
                    <span className="text-muted-foreground">TTFB P50 / P95</span>
                    <span className="text-foreground">
                      <strong>{formatDurationMs(attSummary.latency.ttfb_p50_ms)}</strong>
                      {" / "}{formatDurationMs(attSummary.latency.ttfb_p95_ms)}
                      <span className="ml-1 text-[11px] text-muted-foreground">
                        (均 {formatDurationMs(attSummary.latency.ttfb_avg_ms)})
                      </span>
                    </span>
                  </div>
                  <div className="flex items-baseline justify-between gap-2">
                    <span className="text-muted-foreground">TTFT P50 / P95</span>
                    <span className="text-foreground">
                      <strong>{formatDurationMs(attSummary.latency.ttft_p50_ms)}</strong>
                      {" / "}{formatDurationMs(attSummary.latency.ttft_p95_ms)}
                      <span className="ml-1 text-[11px] text-muted-foreground">
                        (均 {formatDurationMs(attSummary.latency.ttft_avg_ms)})
                      </span>
                    </span>
                  </div>
                  <div className="flex items-baseline justify-between gap-2">
                    <span className="text-muted-foreground">总耗时 P50 / P95</span>
                    <span className="text-foreground">
                      <strong>{formatDurationMs(attSummary.latency.duration_p50_ms)}</strong>
                      {" / "}{formatDurationMs(attSummary.latency.duration_p95_ms)}
                      <span className="ml-1 text-[11px] text-muted-foreground">
                        (均 {formatDurationMs(attSummary.latency.duration_avg_ms)})
                      </span>
                    </span>
                  </div>
                </div>
                <div className="mono-num flex items-center justify-between border-t border-border pt-2 text-[11.5px] text-muted-foreground">
                  <span className="inline-flex items-center gap-1"><Gauge size={12} aria-hidden />有效流式速率</span>
                  <strong className="text-foreground">
                    {formatTokensPerSec(attSummary.tokens_per_sec) ?? "—"}
                  </strong>
                </div>
              </div>
            </div>

            {/* 板块 2：交互式趋势总览图表 */}
            <Panel
              title="趋势总览"
              description="点击任意时间桶可直接下钻至「用量与观测」查看该时段原始明细。"
              actions={
                <div className="flex flex-wrap items-center gap-2">
                  {chartMode === "tokens" && availableGroups.length > 1 && (
                    <select
                      aria-label="趋势图表语义分组"
                      className="!min-h-7.5 !w-auto !rounded-md !px-2 !py-0.5 !text-xs"
                      value={activeSemantics}
                      onChange={(e) => setSelectedSemantics(e.target.value as UsageSemantics)}
                    >
                      {availableGroups.map((g) => (
                        <option key={g.semantics} value={g.semantics}>
                          {usageSemanticsLabels[g.semantics] ?? g.semantics}
                        </option>
                      ))}
                    </select>
                  )}
                  <div className="view-switcher" role="tablist" aria-label="趋势图表指标">
                    <button
                      type="button"
                      role="tab"
                      aria-selected={chartMode === "requests"}
                      data-active={chartMode === "requests"}
                      onClick={() => setChartMode("requests")}
                    >
                      请求与结果
                    </button>
                    <button
                      type="button"
                      role="tab"
                      aria-selected={chartMode === "tokens"}
                      data-active={chartMode === "tokens"}
                      onClick={() => setChartMode("tokens")}
                    >
                      Token 消耗
                    </button>
                    <button
                      type="button"
                      role="tab"
                      aria-selected={chartMode === "latency"}
                      data-active={chartMode === "latency"}
                      onClick={() => setChartMode("latency")}
                    >
                      延迟与速率
                    </button>
                  </div>
                </div>
              }
            >
              <TrendChart
                series={data.series}
                seriesStep={data.series_step}
                tzMode={tzMode}
                mode={chartMode}
                semantics={activeSemantics}
                onSelectBucket={(point) => {
                  drillDownToObservations({
                    since: point.start,
                    until: point.end,
                    view: chartMode === "latency" ? "attempt" : undefined,
                  });
                }}
              />
            </Panel>

            {/* 板块 3：多维用量与性能排行 */}
            <Panel
              title="多维用量与性能排行"
              description="按所选维度统计 Top 20 流量、成功率、缓存命中、延迟分位与流式速率；点击对象名称一键下钻明细。"
              actions={
                <div className="view-switcher" role="tablist" aria-label="排行维度">
                  {breakdownDimensions.map((dim) => (
                    <button
                      key={dim.key}
                      type="button"
                      role="tab"
                      aria-selected={breakdownBy === dim.key}
                      data-active={breakdownBy === dim.key}
                      onClick={() => setBreakdownBy(dim.key)}
                    >
                      {dim.label}
                    </button>
                  ))}
                </div>
              }
            >
              <BreakdownTable
                dimension={breakdownBy}
                scope={data.breakdown.scope}
                items={data.breakdown.items}
                activeSemantics={activeSemantics}
                keyMap={keyMap}
                upstreamMap={upstreamMap}
                credentialMap={credentialMap}
                profileMap={profileMap}
                onDrillDown={(item) => {
                  if (!item.key) return;
                  if (breakdownBy === "upstream") {
                    drillDownToObservations({ view: "attempt", upstream_id: item.key });
                  } else if (breakdownBy === "credential") {
                    drillDownToObservations({ view: "attempt", credential_id: item.key });
                  } else if (breakdownBy === "wire_model") {
                    drillDownToObservations({ view: "attempt", wire_model: item.key });
                  } else if (breakdownBy === "caller") {
                    drillDownToObservations({ view: "request", caller_id: item.key });
                  } else if (breakdownBy === "model") {
                    drillDownToObservations({ view: "request", model: item.key });
                  } else if (breakdownBy === "reasoning_effort") {
                    drillDownToObservations({ view: "request", reasoning_effort: item.key });
                  } else {
                    drillDownToObservations({ view: "request" });
                  }
                }}
              />
            </Panel>

            {/* 板块 4：故障与重试归因 + 实时渠道横评 */}
            <div className="grid grid-cols-1 gap-4 xl:grid-cols-12">
              {/* 左栏：故障与重试归因 */}
              <div className="min-w-0 xl:col-span-5">
                <Panel
                  title="故障与重试归因"
                  description="统计重试触发、重试兜底成功率及四类错误分布；点击错误原因下钻排查失败记录。"
                  actions={
                    <Badge tone={data.errors.total > 0 ? "danger" : "good"} dot={false} className="mono-num">
                      错误事件 {formatCount(data.errors.total)}
                    </Badge>
                  }
                >
                  <div className="grid gap-3.5 p-4">
                    {/* 重试与一次成功率三格 */}
                    <div className="grid grid-cols-3 gap-2">
                      <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                        <div className="text-[11px] text-muted-foreground">一次成功率</div>
                        <div className="mono-num mt-0.5 text-sm font-semibold" style={{ color: "var(--good-fg)" }}>
                          {formatPct(reqSummary.first_try_ok, reqSummary.total - reqSummary.canceled)}
                        </div>
                      </div>
                      <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                        <div className="text-[11px] text-muted-foreground">重试触发率</div>
                        <div className="mono-num mt-0.5 text-sm font-semibold text-foreground">
                          {formatPct(reqSummary.retried_requests, reqSummary.total)}
                        </div>
                      </div>
                      <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                        <div className="text-[11px] text-muted-foreground">重试兜底率</div>
                        <div className="mono-num mt-0.5 text-sm font-semibold text-foreground">
                          {reqSummary.retried_requests > 0
                            ? formatPct(reqSummary.retry_recovered, reqSummary.retried_requests)
                            : "—"}
                        </div>
                      </div>
                    </div>

                    {/* 四类错误分布 */}
                    <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
                      {(["gateway", "upstream", "transport", "policy"] as AnalyticsErrorKind[]).map((kind) => {
                        const count = data.errors.by_kind[kind] ?? 0;
                        const meta = errorKindMeta[kind];
                        return (
                          <div key={kind} className="flex items-center justify-between rounded-[7px] border border-border bg-card px-2.5 py-1.5 text-xs">
                            <span className="text-muted-foreground">{meta.label}</span>
                            <strong
                              className="mono-num"
                              style={count > 0 ? { color: meta.tone === "danger" ? "var(--danger-fg)" : "var(--warn-fg)" } : undefined}
                            >
                              {formatCount(count)}
                            </strong>
                          </div>
                        );
                      })}
                    </div>

                    {/* 错误原因 Top N */}
                    {data.errors.items.length === 0 ? (
                      <div className="rounded-[8px] border border-border bg-muted/20 py-6 text-center text-xs text-muted-foreground">
                        当前筛选时段内暂无错误归因记录
                      </div>
                    ) : (
                      <div className="grid gap-1.5">
                        {(() => {
                          const maxErr = Math.max(1, ...data.errors.items.map((x) => x.count));
                          return data.errors.items.slice(0, 12).map((err, idx) => {
                            const meta = errorKindMeta[err.kind] ?? { label: err.kind, tone: "neutral" as const };
                            const pct = Math.max(3, Math.round((err.count / maxErr) * 100));
                            const upName = err.upstream_id
                              ? (upstreamMap.get(err.upstream_id) ? nameOf(upstreamMap.get(err.upstream_id)!) : `上游 #${err.upstream_id}`)
                              : undefined;
                            return (
                              <button
                                key={`${err.kind}:${err.code}:${err.upstream_id ?? ""}:${err.model ?? ""}:${idx}`}
                                type="button"
                                className="group relative flex w-full items-center justify-between gap-2 overflow-hidden rounded-[7px] border border-border bg-card px-3 py-2 text-left text-xs transition-colors hover:border-[var(--border-strong)] hover:bg-muted/40"
                                title="点击下钻「用量与观测」查看对应失败记录"
                                onClick={() => {
                                  if (err.upstream_id) {
                                    drillDownToObservations({
                                      view: "attempt",
                                      upstream_id: err.upstream_id,
                                      outcome: "failed",
                                    });
                                  } else {
                                    drillDownToObservations({
                                      view: "request",
                                      model: err.model || undefined,
                                      outcome: "failed",
                                    });
                                  }
                                }}
                              >
                                <span
                                  aria-hidden="true"
                                  className="pointer-events-none absolute inset-y-0 left-0 opacity-20 transition-opacity group-hover:opacity-30"
                                  style={{
                                    width: `${pct}%`,
                                    background: meta.tone === "danger" ? "var(--danger-fg)" : "var(--warn-fg)",
                                  }}
                                />
                                <div className="relative flex min-w-0 flex-wrap items-center gap-1.5">
                                  <Badge tone={meta.tone} dot={false} className="!px-1.5 !py-0 !text-[11px]">
                                    {meta.label}
                                  </Badge>
                                  <code className="truncate font-semibold text-foreground">{err.code}</code>
                                  {upName && <span className="text-[11px] text-muted-foreground">· {upName}</span>}
                                  {err.model && <span className="mono-num text-[11px] text-muted-foreground">· {err.model}</span>}
                                </div>
                                <span className="mono-num relative shrink-0 font-semibold text-foreground">
                                  {formatCount(err.count)}
                                </span>
                              </button>
                            );
                          });
                        })()}
                      </div>
                    )}
                  </div>
                </Panel>
              </div>

              {/* 右栏：实时渠道表现横评（零数据库开销，复用 /runtime/health） */}
              <div className="min-w-0 xl:col-span-7">
                <Panel
                  title="实时渠道表现横评"
                  description="来自当前进程内存滑窗（零数据库查询开销），点击渠道名称跳转资源详情。"
                  actions={
                    <div className="flex flex-wrap items-center gap-2">
                      {runtimeHealth.data && (
                        <Badge tone="neutral" dot={false} className="mono-num">
                          在途 {runtimeHealth.data.in_flight_total}
                        </Badge>
                      )}
                      <div className="view-switcher" role="group" aria-label="实时横评视角">
                        <button
                          type="button"
                          data-active={healthView === "upstream"}
                          aria-pressed={healthView === "upstream"}
                          onClick={() => setHealthView("upstream")}
                        >
                          按上游
                        </button>
                        <button
                          type="button"
                          data-active={healthView === "credential"}
                          aria-pressed={healthView === "credential"}
                          onClick={() => setHealthView("credential")}
                        >
                          按凭据
                        </button>
                      </div>
                    </div>
                  }
                >
                  {runtimeHealth.isLoading && <Loading />}
                  {runtimeHealth.error && (
                    <div className="p-4">
                      <ErrorNotice error={runtimeHealth.error} reload={() => void runtimeHealth.refetch()} />
                    </div>
                  )}
                  {runtimeHealth.data && (
                    <RuntimeHealthComparisonTable
                      mode={healthView}
                      upstreams={runtimeHealth.data.upstreams}
                      credentials={runtimeHealth.data.credentials}
                      upstreamMap={upstreamMap}
                    />
                  )}
                </Panel>
              </div>
            </div>
          </>
        )}
      </div>
    </>
  );
}

/* ============================================================================
 * 响应式交互 SVG 趋势图（零重型依赖，支持深浅主题与窄屏）
 * ============================================================================ */

function TrendChart({
  series,
  seriesStep,
  tzMode,
  mode,
  semantics,
  onSelectBucket,
}: {
  series: AnalyticsSeriesPoint[];
  seriesStep: "5m" | "1h" | "day";
  tzMode: TzMode;
  mode: ChartMode;
  semantics: UsageSemantics | "";
  onSelectBucket: (point: AnalyticsSeriesPoint) => void;
}) {
  const [hoverIdx, setHoverIdx] = useState<number | null>(null);
  const svgRef = useRef<SVGSVGElement>(null);

  if (!series.length) {
    return <Empty>当前筛选时段内暂无趋势序列数据</Empty>;
  }

  const W = 920;
  const H = 264;
  const PAD = { top: 18, right: 20, bottom: 34, left: 54 };
  const plotW = W - PAD.left - PAD.right;
  const plotH = H - PAD.top - PAD.bottom;
  const n = series.length;
  const stepX = plotW / Math.max(1, n);
  const barW = Math.max(3, Math.min(28, stepX * 0.68));

  // Prepare mode-specific series data
  const requestRows = series.map((pt) => {
    const o = pt.attempts.outcomes;
    const total = o.success_2xx + o.rate_limited_429 + o.client_4xx + o.server_or_transport + o.canceled;
    return {
      ok: o.success_2xx,
      rl429: o.rate_limited_429,
      c4xx: o.client_4xx,
      s5xx: o.server_or_transport,
      canceled: o.canceled,
      total,
    };
  });

  const tokenRows = series.map((pt) => {
    const groups = pt.requests.groups.length > 0 ? pt.requests.groups : pt.attempts.groups;
    const matched = semantics ? groups.find((g) => g.semantics === semantics) : groups[0];
    const parsed = parseSemanticGroup(matched);
    if (!parsed) {
      return { freshInput: 0, cacheRead: 0, output: 0, reasoning: 0, total: 0 };
    }
    const nonReasonOut = Math.max(0, parsed.output - parsed.reasoning);
    const total = parsed.freshInput + parsed.cacheRead + nonReasonOut + parsed.reasoning;
    return {
      freshInput: parsed.freshInput,
      cacheRead: parsed.cacheRead,
      output: nonReasonOut,
      reasoning: parsed.reasoning,
      total,
    };
  });

  const latencyRows = series.map((pt) => ({
    ttfb50: pt.attempts.latency.ttfb_p50_ms,
    ttfb95: pt.attempts.latency.ttfb_p95_ms,
    ttft50: pt.attempts.latency.ttft_p50_ms,
    ttft95: pt.attempts.latency.ttft_p95_ms,
    dur50: pt.attempts.latency.duration_p50_ms,
    dur95: pt.attempts.latency.duration_p95_ms,
  }));

  const rawMax =
    mode === "requests"
      ? Math.max(0, ...requestRows.map((r) => r.total))
      : mode === "tokens"
        ? Math.max(0, ...tokenRows.map((r) => r.total))
        : Math.max(
            0,
            ...latencyRows.flatMap((r) =>
              [r.ttfb50, r.ttfb95, r.ttft50, r.ttft95, r.dur50, r.dur95].filter((v): v is number => v != null),
            ),
          );

  const yMax = niceAxisMax(rawMax);
  const yTicks = [0, 0.25, 0.5, 0.75, 1].map((ratio) => ratio * yMax);
  const toY = (val: number) => PAD.top + plotH - (Math.max(0, val) / yMax) * plotH;
  const centerX = (idx: number) => PAD.left + idx * stepX + stepX / 2;

  // Choose at most 7 clean x-axis tick indices
  const xTickStep = Math.max(1, Math.ceil(n / 7));
  const xTickIndices: number[] = [];
  for (let i = 0; i < n; i += xTickStep) xTickIndices.push(i);
  if (xTickIndices[xTickIndices.length - 1] !== n - 1 && n > 1 && n - 1 - xTickIndices[xTickIndices.length - 1] >= Math.floor(xTickStep / 2)) {
    xTickIndices.push(n - 1);
  }

  function buildLinePath(values: (number | undefined)[]): string {
    let d = "";
    let penDown = false;
    for (let i = 0; i < values.length; i++) {
      const v = values[i];
      if (v == null || !Number.isFinite(v)) {
        penDown = false;
        continue;
      }
      const x = centerX(i).toFixed(1);
      const y = toY(v).toFixed(1);
      d += penDown ? ` L${x},${y}` : ` M${x},${y}`;
      penDown = true;
    }
    return d;
  }

  const hoveredPoint = hoverIdx != null && hoverIdx >= 0 && hoverIdx < n ? series[hoverIdx] : null;
  const hoveredLeftPct = hoverIdx != null ? ((centerX(hoverIdx) / W) * 100) : 50;

  // Legend items per mode
  const legendItems =
    mode === "requests"
      ? [
          { label: "2xx 正常", color: "var(--good-fg)" },
          { label: "429 限流", color: "var(--warn-fg)" },
          { label: "其他 4xx", color: "#d97706" },
          { label: "5xx / 传输", color: "var(--danger-fg)" },
          { label: "取消", color: "var(--muted-fg)" },
        ]
      : mode === "tokens"
        ? [
            { label: "新增输入", color: "#3b82f6" },
            { label: "缓存命中", color: "var(--good-fg)" },
            { label: "常规输出", color: "#8b5cf6" },
            { label: "思考输出", color: "#ec4899" },
          ]
        : [
            { label: "TTFB P50 / P95(虚线)", color: "var(--good-fg)" },
            { label: "TTFT P50 / P95(虚线)", color: "#3b82f6" },
            { label: "总耗时 P50 / P95(虚线)", color: "#8b5cf6" },
          ];

  return (
    <div className="grid gap-2.5 p-4">
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
        <div className="flex flex-wrap items-center gap-x-3.5 gap-y-1">
          {legendItems.map((item) => (
            <span key={item.label} className="inline-flex items-center gap-1.5">
              <span className="inline-block size-2.5 rounded-[3px]" style={{ background: item.color }} aria-hidden="true" />
              <span>{item.label}</span>
            </span>
          ))}
        </div>
        <span className="inline-flex items-center gap-1 text-[11.5px]">
          <TrendingUp size={12} aria-hidden />
          悬浮查看详情 · 点击柱子或时间点下钻明细
        </span>
      </div>

      <div className="relative w-full">
        <svg
          ref={svgRef}
          viewBox={`0 0 ${W} ${H}`}
          className="block h-auto w-full select-none"
          role="img"
          aria-label="统计分析趋势图表"
          onMouseLeave={() => setHoverIdx(null)}
        >
          {/* Y-axis gridlines & labels */}
          {yTicks.map((tick, i) => {
            const y = toY(tick);
            const label =
              mode === "latency"
                ? formatDurationMs(tick)
                : formatCompact(tick);
            return (
              <g key={i}>
                <line
                  x1={PAD.left}
                  x2={W - PAD.right}
                  y1={y}
                  y2={y}
                  stroke="var(--border)"
                  strokeDasharray={i === 0 ? undefined : "3 3"}
                  strokeWidth="1"
                />
                <text
                  x={PAD.left - 8}
                  y={y + 4}
                  textAnchor="end"
                  fill="var(--muted-fg)"
                  fontSize="11"
                  className="mono-num"
                >
                  {label}
                </text>
              </g>
            );
          })}

          {/* Hover vertical highlight column */}
          {hoverIdx != null && (
            <rect
              x={PAD.left + hoverIdx * stepX}
              y={PAD.top}
              width={stepX}
              height={plotH}
              fill="var(--muted)"
              opacity="0.45"
            />
          )}

          {/* Stacked bars for requests */}
          {mode === "requests" && requestRows.map((row, idx) => {
            const x = centerX(idx) - barW / 2;
            const segments = [
              { val: row.ok, color: "var(--good-fg)" },
              { val: row.rl429, color: "var(--warn-fg)" },
              { val: row.c4xx, color: "#d97706" },
              { val: row.s5xx, color: "var(--danger-fg)" },
              { val: row.canceled, color: "var(--muted-fg)" },
            ];
            let acc = 0;
            return (
              <g key={idx}>
                {segments.map((seg, si) => {
                  if (seg.val <= 0) return null;
                  const yBottom = toY(acc);
                  acc += seg.val;
                  const yTop = toY(acc);
                  const h = Math.max(1, yBottom - yTop);
                  return (
                    <rect
                      key={si}
                      x={x}
                      y={yTop}
                      width={barW}
                      height={h}
                      rx={si === segments.length - 1 ? 2 : 0}
                      fill={seg.color}
                      opacity={hoverIdx == null || hoverIdx === idx ? 0.92 : 0.45}
                    />
                  );
                })}
              </g>
            );
          })}

          {/* Stacked bars for tokens */}
          {mode === "tokens" && tokenRows.map((row, idx) => {
            const x = centerX(idx) - barW / 2;
            const segments = [
              { val: row.freshInput, color: "#3b82f6" },
              { val: row.cacheRead, color: "var(--good-fg)" },
              { val: row.output, color: "#8b5cf6" },
              { val: row.reasoning, color: "#ec4899" },
            ];
            let acc = 0;
            return (
              <g key={idx}>
                {segments.map((seg, si) => {
                  if (seg.val <= 0) return null;
                  const yBottom = toY(acc);
                  acc += seg.val;
                  const yTop = toY(acc);
                  const h = Math.max(1, yBottom - yTop);
                  return (
                    <rect
                      key={si}
                      x={x}
                      y={yTop}
                      width={barW}
                      height={h}
                      fill={seg.color}
                      opacity={hoverIdx == null || hoverIdx === idx ? 0.92 : 0.45}
                    />
                  );
                })}
              </g>
            );
          })}

          {/* Multi-series lines for latency */}
          {mode === "latency" && (
            <g fill="none">
              <path d={buildLinePath(latencyRows.map((r) => r.dur95))} stroke="#8b5cf6" strokeWidth="1.5" strokeDasharray="4 3" opacity="0.65" />
              <path d={buildLinePath(latencyRows.map((r) => r.ttft95))} stroke="#3b82f6" strokeWidth="1.5" strokeDasharray="4 3" opacity="0.65" />
              <path d={buildLinePath(latencyRows.map((r) => r.ttfb95))} stroke="var(--good-fg)" strokeWidth="1.5" strokeDasharray="4 3" opacity="0.65" />
              <path d={buildLinePath(latencyRows.map((r) => r.dur50))} stroke="#8b5cf6" strokeWidth="2.2" />
              <path d={buildLinePath(latencyRows.map((r) => r.ttft50))} stroke="#3b82f6" strokeWidth="2.2" />
              <path d={buildLinePath(latencyRows.map((r) => r.ttfb50))} stroke="var(--good-fg)" strokeWidth="2.2" />

              {hoverIdx != null && (() => {
                const r = latencyRows[hoverIdx];
                const cx = centerX(hoverIdx);
                return (
                  <g>
                    {r.dur50 != null && <circle cx={cx} cy={toY(r.dur50)} r="4" fill="#8b5cf6" stroke="var(--card)" strokeWidth="1.5" />}
                    {r.ttft50 != null && <circle cx={cx} cy={toY(r.ttft50)} r="4" fill="#3b82f6" stroke="var(--card)" strokeWidth="1.5" />}
                    {r.ttfb50 != null && <circle cx={cx} cy={toY(r.ttfb50)} r="4" fill="var(--good-fg)" stroke="var(--card)" strokeWidth="1.5" />}
                  </g>
                );
              })()}
            </g>
          )}

          {/* X-axis tick labels */}
          {xTickIndices.map((idx) => (
            <text
              key={idx}
              x={centerX(idx)}
              y={H - 10}
              textAnchor="middle"
              fill="var(--muted-fg)"
              fontSize="11"
              className="mono-num"
            >
              {formatBucketTick(series[idx].start, seriesStep, tzMode)}
            </text>
          ))}

          {/* Interactive hit targets per bucket */}
          {series.map((pt, idx) => (
            <rect
              key={`hit-${idx}`}
              x={PAD.left + idx * stepX}
              y={PAD.top}
              width={stepX}
              height={plotH}
              fill="transparent"
              className="cursor-pointer"
              onMouseEnter={() => setHoverIdx(idx)}
              onClick={() => onSelectBucket(pt)}
            />
          ))}
        </svg>

        {/* Floating Tooltip */}
        {hoveredPoint && hoverIdx != null && (
          <div
            className="pointer-events-none absolute top-2 z-20 w-64 max-w-[calc(100%-1rem)] rounded-[8px] border border-border px-3 py-2.5 text-xs"
            style={{
              background: "var(--elevated)",
              boxShadow: "var(--shadow)",
              left: hoveredLeftPct > 60 ? undefined : `calc(${Math.min(72, hoveredLeftPct + 2)}%)`,
              right: hoveredLeftPct > 60 ? `calc(${Math.max(2, 100 - hoveredLeftPct + 2)}%)` : undefined,
            }}
          >
            <div className="mono-num mb-1.5 border-b border-border pb-1 text-[11px] font-semibold text-foreground">
              {formatBucketRange(hoveredPoint.start, hoveredPoint.end, tzMode)}
            </div>

            {mode === "requests" && (
              <div className="mono-num grid gap-1 text-[11.5px]">
                <div className="flex justify-between">
                  <span className="text-muted-foreground">请求总量</span>
                  <strong className="text-foreground">{formatCount(hoveredPoint.requests.total)}</strong>
                </div>
                <div className="flex justify-between">
                  <span className="text-muted-foreground">一次成功率</span>
                  <span style={{ color: "var(--good-fg)" }}>
                    {formatPct(hoveredPoint.requests.first_try_ok, hoveredPoint.requests.total - hoveredPoint.requests.canceled)}
                  </span>
                </div>
                <div className="flex justify-between">
                  <span className="text-muted-foreground">重试请求 / 兜底</span>
                  <span>
                    {formatCount(hoveredPoint.requests.retried_requests)} / {formatCount(hoveredPoint.requests.retry_recovered)}
                  </span>
                </div>
                <div className="mt-0.5 flex flex-wrap gap-x-2 gap-y-0.5 border-t border-border pt-1 text-[11px]">
                  <span style={{ color: "var(--good-fg)" }}>2xx:{hoveredPoint.attempts.outcomes.success_2xx}</span>
                  <span style={{ color: "var(--warn-fg)" }}>429:{hoveredPoint.attempts.outcomes.rate_limited_429}</span>
                  <span>4xx:{hoveredPoint.attempts.outcomes.client_4xx}</span>
                  <span style={{ color: "var(--danger-fg)" }}>5xx/传:{hoveredPoint.attempts.outcomes.server_or_transport}</span>
                  <span className="text-muted-foreground">取:{hoveredPoint.attempts.outcomes.canceled}</span>
                </div>
              </div>
            )}

            {mode === "tokens" && (() => {
              const row = tokenRows[hoverIdx];
              const groups = hoveredPoint.requests.groups.length > 0 ? hoveredPoint.requests.groups : hoveredPoint.attempts.groups;
              const parsed = parseSemanticGroup(semantics ? groups.find((g) => g.semantics === semantics) : groups[0]);
              return (
                <div className="mono-num grid gap-1 text-[11.5px]">
                  <div className="flex justify-between">
                    <span className="text-muted-foreground">总计</span>
                    <strong className="text-foreground">{formatCount(parsed?.total ?? row.total)}</strong>
                  </div>
                  <div className="flex justify-between">
                    <span className="text-muted-foreground">新增输入</span>
                    <span>{formatCount(row.freshInput)}</span>
                  </div>
                  <div className="flex justify-between">
                    <span className="text-muted-foreground">缓存命中</span>
                    <span style={{ color: "var(--good-fg)" }}>
                      {formatCount(row.cacheRead)}
                      {parsed && parsed.cacheRead > 0 ? ` (${parsed.cachePct.toFixed(1).replace(/\.0$/, "")}%)` : ""}
                    </span>
                  </div>
                  <div className="flex justify-between">
                    <span className="text-muted-foreground">输出 / 思考</span>
                    <span>{formatCount(parsed?.output ?? row.output)} / {formatCount(row.reasoning)}</span>
                  </div>
                </div>
              );
            })()}

            {mode === "latency" && (
              <div className="mono-num grid gap-1 text-[11.5px]">
                <div className="flex justify-between gap-2">
                  <span className="text-muted-foreground">TTFB P50/P95/均</span>
                  <span>
                    {formatDurationMs(hoveredPoint.attempts.latency.ttfb_p50_ms)} / {formatDurationMs(hoveredPoint.attempts.latency.ttfb_p95_ms)} / {formatDurationMs(hoveredPoint.attempts.latency.ttfb_avg_ms)}
                  </span>
                </div>
                <div className="flex justify-between gap-2">
                  <span className="text-muted-foreground">TTFT P50/P95/均</span>
                  <span>
                    {formatDurationMs(hoveredPoint.attempts.latency.ttft_p50_ms)} / {formatDurationMs(hoveredPoint.attempts.latency.ttft_p95_ms)} / {formatDurationMs(hoveredPoint.attempts.latency.ttft_avg_ms)}
                  </span>
                </div>
                <div className="flex justify-between gap-2">
                  <span className="text-muted-foreground">总耗时 P50/P95/均</span>
                  <span>
                    {formatDurationMs(hoveredPoint.attempts.latency.duration_p50_ms)} / {formatDurationMs(hoveredPoint.attempts.latency.duration_p95_ms)} / {formatDurationMs(hoveredPoint.attempts.latency.duration_avg_ms)}
                  </span>
                </div>
                <div className="flex justify-between border-t border-border pt-1">
                  <span className="text-muted-foreground">流式速率</span>
                  <strong className="text-foreground">{formatTokensPerSec(hoveredPoint.attempts.tokens_per_sec) ?? "—"}</strong>
                </div>
              </div>
            )}

            <div className="mt-1.5 text-[10.5px] text-primary">点击查看该时段原始观测 →</div>
          </div>
        )}
      </div>
    </div>
  );
}

/* ============================================================================
 * 多维用量与性能排行表格
 * ============================================================================ */

function BreakdownTable({
  dimension,
  scope,
  items,
  activeSemantics,
  keyMap,
  upstreamMap,
  credentialMap,
  profileMap,
  onDrillDown,
}: {
  dimension: AnalyticsBreakdownDimension;
  scope: "request" | "attempt";
  items: AnalyticsBreakdownItem[];
  activeSemantics: UsageSemantics | "";
  keyMap: Map<string, GatewayKey>;
  upstreamMap: Map<string, Upstream>;
  credentialMap: Map<string, Credential>;
  profileMap: Map<string, Item>;
  onDrillDown: (item: AnalyticsBreakdownItem) => void;
}) {
  if (!items.length) {
    return <Empty>当前筛选条件下暂无该维度的排行数据</Empty>;
  }

  const maxCount = Math.max(1, ...items.map((x) => x.count));
  const isAttemptScope = scope === "attempt";

  function renderDimensionLabel(key: string) {
    if (!key) {
      return <span className="text-xs text-muted-foreground">{dimension === "reasoning_effort" ? "未指定" : "未归类"}</span>;
    }
    if (dimension === "caller") {
      const k = keyMap.get(key);
      return (
        <span className="inline-flex items-center gap-1.5">
          <span className="font-medium text-foreground">{k ? nameOf(k) : "Key"}</span>
          <IdPill id={key} />
        </span>
      );
    }
    if (dimension === "upstream") {
      const u = upstreamMap.get(key);
      return (
        <span className="inline-flex items-center gap-1.5">
          <span className="font-medium text-foreground">{u ? nameOf(u) : "上游"}</span>
          <IdPill id={key} />
        </span>
      );
    }
    if (dimension === "credential") {
      const c = credentialMap.get(key);
      return (
        <span className="inline-flex items-center gap-1.5">
          <span className="font-medium text-foreground">{c ? nameOf(c) : "凭据"}</span>
          <IdPill id={key} />
        </span>
      );
    }
    if (dimension === "request_profile") {
      const p = profileMap.get(key);
      return (
        <span className="inline-flex items-center gap-1.5">
          <span className="font-medium text-foreground">{p ? nameOf(p) : "请求配置"}</span>
          <IdPill id={key} />
        </span>
      );
    }
    if (dimension === "operation") {
      return <span className="text-xs font-medium text-foreground">{formatOperationShort(key)}</span>;
    }
    return <code className="text-xs font-semibold text-foreground">{key}</code>;
  }

  return (
    <div className="table-scroll">
      <table className="data-table">
        <thead>
          <tr>
            <th scope="col">维度对象</th>
            <th scope="col" className="min-w-[8.5rem]">{isAttemptScope ? "尝试次数 / 占比" : "请求次数 / 占比"}</th>
            <th scope="col">{isAttemptScope ? "成功率 & 结果分布" : "成功率 / 一次成功 / 重试"}</th>
            <th scope="col">Token 用量（含缓存与思考）</th>
            <th scope="col">{isAttemptScope ? "TTFB · TTFT · 总耗时 (P50/P95/均)" : "总耗时 (P50 / P95 / 均)"}</th>
            {isAttemptScope && <th scope="col" className="text-right">流式速率</th>}
          </tr>
        </thead>
        <tbody>
          {items.map((item) => {
            const pct = Math.max(2, Math.round((item.count / maxCount) * 100));
            const chosenGroup = activeSemantics
              ? item.groups.find((g) => g.semantics === activeSemantics) ?? item.groups[0]
              : item.groups[0];
            const usage = parseSemanticGroup(chosenGroup);
            const clickable = Boolean(item.key);
            return (
              <tr key={item.key || "__empty__"}>
                <td>
                  {clickable ? (
                    <button
                      type="button"
                      className="group inline-flex max-w-full items-center gap-1.5 text-left hover:text-primary"
                      title="点击下钻至「用量与观测」查看明细"
                      onClick={() => onDrillDown(item)}
                    >
                      {renderDimensionLabel(item.key)}
                      <ArrowUpRight size={12} className="shrink-0 text-muted-foreground opacity-60 group-hover:opacity-100" />
                    </button>
                  ) : (
                    renderDimensionLabel(item.key)
                  )}
                </td>
                <td>
                  <div className="grid gap-1">
                    <div className="mono-num flex items-baseline justify-between gap-2 text-xs">
                      <strong className="text-foreground">{formatCount(item.count)}</strong>
                      <span className="text-[11px] text-muted-foreground">{pct}%</span>
                    </div>
                    <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                      <div
                        className="h-full rounded-full"
                        style={{ width: `${pct}%`, background: "var(--brand)" }}
                      />
                    </div>
                  </div>
                </td>
                <td className="mono-num whitespace-nowrap text-xs">
                  {isAttemptScope && item.outcomes ? (
                    <div className="grid gap-0.5">
                      <strong className="text-foreground">{formatSuccessRate(item.outcomes) ?? "—"}</strong>
                      <span className="text-[11px] text-muted-foreground">
                        2xx:{item.outcomes.success_2xx}
                        {item.outcomes.rate_limited_429 > 0 ? ` · 429:${item.outcomes.rate_limited_429}` : ""}
                        {item.outcomes.client_4xx > 0 ? ` · 4xx:${item.outcomes.client_4xx}` : ""}
                        {item.outcomes.server_or_transport > 0 ? ` · 5xx:${item.outcomes.server_or_transport}` : ""}
                        {item.outcomes.canceled > 0 ? ` · 取:${item.outcomes.canceled}` : ""}
                      </span>
                    </div>
                  ) : (
                    <div className="grid gap-0.5">
                      <div>
                        <strong className="text-foreground">
                          {formatPct(item.ok ?? 0, item.count - (item.canceled ?? 0))}
                        </strong>
                        <span className="ml-1.5 text-[11px] text-muted-foreground">
                          一次 {formatPct(item.first_try_ok ?? 0, item.count - (item.canceled ?? 0))}
                        </span>
                      </div>
                      <span className="text-[11px] text-muted-foreground">
                        失败 {formatCount(item.failed ?? 0)} · 重试 {formatCount(item.retried_requests ?? 0)}
                        {(item.retried_requests ?? 0) > 0 ? ` (兜底 ${formatCount(item.retry_recovered ?? 0)})` : ""}
                      </span>
                    </div>
                  )}
                </td>
                <td className="mono-num whitespace-nowrap text-xs">
                  {usage ? (
                    <div className="grid gap-0.5">
                      <div className="flex flex-wrap items-baseline gap-1.5">
                        <strong className="text-foreground">{formatCompact(usage.total)}</strong>
                        {usage.cacheRead > 0 && (
                          <span className="text-[11px]" style={{ color: "var(--good-fg)" }}>
                            缓 {usage.cachePct.toFixed(0)}%
                          </span>
                        )}
                        {usage.reasoning > 0 && (
                          <span className="text-[11px] text-violet-600 dark:text-violet-400">
                            思 {formatCompact(usage.reasoning)}
                          </span>
                        )}
                      </div>
                      <div className="text-[11px] text-muted-foreground">
                        ↑{formatCompact(usage.totalInput)} ↓{formatCompact(usage.output)}
                        {item.groups.length > 1 ? ` · ${usageSemanticsLabels[usage.semantics] ?? usage.semantics}` : ""}
                      </div>
                    </div>
                  ) : (
                    <span className="text-muted-foreground">—</span>
                  )}
                </td>
                <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                  {isAttemptScope && item.latency ? (
                    <div className="grid gap-0.5">
                      <div>
                        B {formatDurationMs(item.latency.ttfb_p50_ms)}/{formatDurationMs(item.latency.ttfb_p95_ms)}
                        {" · "}
                        T {formatDurationMs(item.latency.ttft_p50_ms)}/{formatDurationMs(item.latency.ttft_p95_ms)}
                      </div>
                      <div>
                        总 <strong className="text-foreground">{formatDurationMs(item.latency.duration_p50_ms)}</strong>
                        /{formatDurationMs(item.latency.duration_p95_ms)}
                        <span className="ml-1 text-[11px]">(均 {formatDurationMs(item.latency.duration_avg_ms)})</span>
                      </div>
                    </div>
                  ) : item.duration ? (
                    <div>
                      <strong className="text-foreground">{formatDurationMs(item.duration.p50_ms)}</strong>
                      {" / "}{formatDurationMs(item.duration.p95_ms)}
                      <span className="ml-1 text-[11px]">(均 {formatDurationMs(item.duration.avg_ms)})</span>
                    </div>
                  ) : (
                    <span>—</span>
                  )}
                </td>
                {isAttemptScope && (
                  <td className="mono-num whitespace-nowrap text-right text-xs font-medium text-foreground">
                    {formatTokensPerSec(item.tokens_per_sec) ?? <span className="text-muted-foreground">—</span>}
                  </td>
                )}
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

/* ============================================================================
 * 实时渠道表现横评表格（复用 GET /runtime/health）
 * ============================================================================ */

function RuntimeHealthComparisonTable({
  mode,
  upstreams,
  credentials,
  upstreamMap,
}: {
  mode: HealthViewMode;
  upstreams: RuntimeUpstream[];
  credentials: RuntimeCredential[];
  upstreamMap: Map<string, Upstream>;
}) {
  const rows = mode === "upstream" ? upstreams : credentials;
  if (!rows.length) {
    return (
      <Empty>
        <div className="inline-flex items-center gap-1.5">
          <Sparkles size={14} />当前进程暂无活跃上游或凭据运行态记录
        </div>
      </Empty>
    );
  }

  return (
    <div className="table-scroll">
      <table className="data-table">
        <thead>
          <tr>
            <th scope="col">{mode === "upstream" ? "上游接入" : "上游凭据"}</th>
            <th scope="col">健康状态</th>
            <th scope="col" className="text-right">并发 / 上限</th>
            <th scope="col">短窗错误率 / TTFB / tok/s</th>
            <th scope="col">近 1h 成功率 & P50/P95</th>
          </tr>
        </thead>
        <tbody>
          {mode === "upstream"
            ? upstreams.map((u) => {
                const sw = u.short_window;
                const rate = formatSuccessRate(u.window);
                const errPct = sw && sw.sample_count > 0 ? `${(sw.error_rate * 100).toFixed(1).replace(/\.0$/, "")}%` : "—";
                return (
                  <tr key={u.upstream_id}>
                    <td className="whitespace-nowrap">
                      <ResourceReference category="upstreams" id={u.upstream_id} />
                    </td>
                    <td className="whitespace-nowrap">
                      <div className="flex flex-wrap items-center gap-1">
                        <Badge tone={healthTone(u.health_tier)}>
                          {healthTierLabel(u.health_tier)}
                        </Badge>
                        {u.active_cooldowns > 0 && (
                          <Badge tone="warn" dot={false} className="mono-num !text-[11px]">
                            冷却 {u.active_cooldowns}
                          </Badge>
                        )}
                        {(u.active_suspensions ?? 0) > 0 && (
                          <Badge tone="danger" dot={false} className="mono-num !text-[11px]">
                            <AlertTriangle size={10} />隔离 {u.active_suspensions}
                          </Badge>
                        )}
                      </div>
                    </td>
                    <td className="mono-num whitespace-nowrap text-right text-xs">
                      <strong className="text-foreground">{u.in_flight}</strong>
                      <span className="text-muted-foreground"> / {u.concurrency_limit > 0 ? u.concurrency_limit : "∞"}</span>
                    </td>
                    <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                      <div>
                        错 <strong className={sw && sw.error_rate > 0 ? "text-foreground" : ""}>{errPct}</strong>
                        {" · "}TTFB {formatDurationMs(sw?.smoothed_ttfb_ms)}
                      </div>
                      <div className="text-[11px]">
                        {formatTokensPerSec(sw?.tokens_per_sec) ?? "速率 —"}
                        {sw ? ` (${sw.sample_count} 样本)` : ""}
                      </div>
                    </td>
                    <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                      <div>
                        <strong className="text-foreground">{rate ?? "—"}</strong>
                        <span className="ml-1 text-[11px]">({u.window.total} 次)</span>
                      </div>
                      <div className="text-[11px]">
                        B {formatDurationMs(u.window.ttfb_p50_ms)}/{formatDurationMs(u.window.ttfb_p95_ms)}
                        {" · "}总 {formatDurationMs(u.window.duration_p50_ms)}
                      </div>
                    </td>
                  </tr>
                );
              })
            : credentials.map((c) => {
                const sw = c.short_window;
                const rate = formatSuccessRate(c.window);
                const errPct = sw && sw.sample_count > 0 ? `${(sw.error_rate * 100).toFixed(1).replace(/\.0$/, "")}%` : "—";
                const parentUpstream = upstreamMap.get(c.upstream_id);
                return (
                  <tr key={c.credential_id}>
                    <td className="whitespace-nowrap">
                      <div className="grid gap-0.5">
                        <ResourceReference category="credentials" id={c.credential_id} />
                        <span className="text-[11px] text-muted-foreground">
                          {parentUpstream ? nameOf(parentUpstream) : `上游 #${c.upstream_id}`}
                        </span>
                      </div>
                    </td>
                    <td className="whitespace-nowrap">
                      <div className="flex flex-wrap items-center gap-1">
                        <Badge tone={healthTone(c.health_tier)}>
                          {healthTierLabel(c.health_tier)}
                        </Badge>
                        {c.active_cooldowns > 0 && (
                          <Badge tone="warn" dot={false} className="mono-num !text-[11px]">
                            冷却 {c.active_cooldowns}
                          </Badge>
                        )}
                        {(c.active_suspensions ?? 0) > 0 && (
                          <Badge tone="danger" dot={false} className="mono-num !text-[11px]">
                            <AlertTriangle size={10} />隔离 {c.active_suspensions}
                          </Badge>
                        )}
                      </div>
                    </td>
                    <td className="mono-num whitespace-nowrap text-right text-xs">
                      <strong className="text-foreground">{c.in_flight}</strong>
                      <span className="text-muted-foreground"> / {c.concurrency_limit > 0 ? c.concurrency_limit : "∞"}</span>
                    </td>
                    <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                      <div>
                        错 <strong className={sw && sw.error_rate > 0 ? "text-foreground" : ""}>{errPct}</strong>
                        {" · "}TTFB {formatDurationMs(sw?.smoothed_ttfb_ms)}
                      </div>
                      <div className="text-[11px]">
                        {formatTokensPerSec(sw?.tokens_per_sec) ?? "速率 —"}
                        {sw ? ` (${sw.sample_count} 样本)` : ""}
                      </div>
                    </td>
                    <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                      <div>
                        <strong className="text-foreground">{rate ?? "—"}</strong>
                        <span className="ml-1 text-[11px]">({c.window.total} 次)</span>
                      </div>
                      <div className="text-[11px]">
                        B {formatDurationMs(c.window.ttfb_p50_ms)}/{formatDurationMs(c.window.ttfb_p95_ms)}
                        {" · "}总 {formatDurationMs(c.window.duration_p50_ms)}
                      </div>
                    </td>
                  </tr>
                );
              })}
        </tbody>
      </table>
    </div>
  );
}
