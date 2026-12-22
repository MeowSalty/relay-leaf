import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useNavigate, useRouterState } from "@tanstack/react-router";
import {
  Activity, ArrowUpRight, CalendarClock, ChevronDown, ChevronUp,
  CircleAlert, Clock3, Filter, Gauge, Globe, RotateCcw,
  X, ZoomOut,
} from "lucide-react";
import {
  useCallback, useEffect, useMemo, useRef, useState,
  type PointerEvent as ReactPointerEvent, type ReactNode,
} from "react";
import {
  credentialsQuery, formatDurationMs, formatSuccessRate, formatTokensPerSec,
  gatewayKeysQuery, observationAnalyticsQuery, requestProfilesQuery, upstreamsQuery,
  type AnalyticsBreakdownDimension, type AnalyticsBreakdownItem,
  type AnalyticsBreakdownSeries, type AnalyticsBreakdownSeriesBucket,
  type AnalyticsErrorKind, type AnalyticsSeriesPoint, type AnalyticsSeriesStep,
  type CoverageGap, type CoverageGapReason, type Credential, type GatewayKey,
  type ObservationAnalyticsParams, type ObservationCoverage, type Profile,
  type Upstream, type UsageGroup,
} from "./api";
import { nameOf } from "./configuration";
import {
  ALL_OPERATION_OPTIONS, FilterCombobox, FilterSelect, MetricCard, REASONING_EFFORT_OPTIONS,
  ResourceIdFilter, buildSearchParams, computeLatencyAxis, formatCompactNumber, formatCount,
  formatOperationShort, formatPct, isCategoryPathname, pad2, parseLocalToISO, parseSemanticGroup,
  readQueryParam, toLocalDateTimeInput, usageSemanticsLabels,
  type FilterSelectOption, type SemanticTokenMetrics,
} from "./observability-shared";
import {
  FloatingPortalTooltip, StackedBarGroup, computeStackedSegments, usePortalTooltip,
} from "./runtime-visuals";
import {
  Badge, Button, DateTime, Empty, ErrorNotice, Field, HelpTip, IdPill, Loading,
  PageHeader, Panel, RefreshButton,
} from "./ui";

type TimePresetKey = "1h" | "6h" | "24h" | "7d" | "30d" | "90d";
type TimeMode = TimePresetKey | "custom";
type TzMode = "local" | "utc";
type ChartMode = "requests" | "tokens" | "latency";
type EffectiveScope = "both" | "request" | "attempt";
type ChartBreakdownView = "standard" | "dimension";
type LatencySubMetric = "req_duration" | "ttfb" | "ttft" | "duration" | "tps";
type LatencyRenderMode = "standard" | "compact" | "band";

const DEFAULT_LATENCY_CAP_MS = 3_600_000;

function isLatencyCapped(ms: number | undefined, capMs?: number): boolean {
  return Boolean(capMs && capMs > 0 && ms != null && Number.isFinite(ms) && ms >= capMs);
}

function formatCappedLatency(ms: number | undefined, capMs?: number): string {
  if (isLatencyCapped(ms, capMs)) {
    return `≥ ${formatDurationMs(capMs)}`;
  }
  return formatDurationMs(ms);
}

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

interface DimensionMaps {
  keyMap: Map<string, GatewayKey>;
  upstreamMap: Map<string, Upstream>;
  credentialMap: Map<string, Credential>;
  profileMap: Map<string, Profile>;
}

interface ZoomSnapshot {
  timeMode: TimeMode;
  customSince: string;
  customUntil: string;
  seriesStep: AnalyticsSeriesStep;
  nowAnchor: number;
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
  { key: "model", label: "请求模型", scope: "request" },
  { key: "caller", label: "网关 Key", scope: "request" },
  { key: "upstream", label: "上游接入", scope: "attempt" },
  { key: "credential", label: "上游凭据", scope: "attempt" },
  { key: "wire_model", label: "出站模型", scope: "attempt" },
  { key: "request_profile", label: "请求配置", scope: "request" },
  { key: "operation", label: "接口操作", scope: "request" },
  { key: "reasoning_effort", label: "推理等级", scope: "request" },
];

const dimensionLabelMap: Record<AnalyticsBreakdownDimension, string> = Object.fromEntries(
  breakdownDimensions.map((d) => [d.key, d.label]),
) as Record<AnalyticsBreakdownDimension, string>;

const dimensionToFilterKey: Record<AnalyticsBreakdownDimension, keyof AnalyticsFilters> = {
  model: "model",
  caller: "caller_id",
  upstream: "upstream_id",
  credential: "credential_id",
  wire_model: "wire_model",
  request_profile: "request_profile_id",
  operation: "operation",
  reasoning_effort: "reasoning_effort",
};

const validTimePresets = new Set<TimePresetKey>(timePresets.map((p) => p.key));
const validSeriesSteps = new Set<AnalyticsSeriesStep>(seriesStepOptions.map((s) => s.value));
const validBreakdownDimensions = new Set<string>(breakdownDimensions.map((d) => d.key));

const errorKindMeta: Record<AnalyticsErrorKind, { label: string; tone: "danger" | "warn" | "neutral" }> = {
  gateway: { label: "网关", tone: "warn" },
  upstream: { label: "上游", tone: "danger" },
  transport: { label: "传输", tone: "danger" },
  policy: { label: "策略", tone: "warn" },
};

function resolveErrorKindMeta(kind: string): { label: string; tone: "danger" | "warn" | "neutral" } {
  return Object.hasOwn(errorKindMeta, kind)
    ? errorKindMeta[kind as AnalyticsErrorKind]
    : { label: kind, tone: "neutral" };
}

const gapReasonLabels: Partial<Record<string, string>> = {
  queue_full: "保存队列已满",
  save_failed: "保存失败",
  encoding_failed: "记录编码失败",
} satisfies Record<CoverageGapReason, string>;

const BREAKDOWN_TOP_COLORS = [
  "var(--brand)",
  "var(--runtime-ttft)",
  "var(--runtime-duration)",
  "var(--runtime-4xx)",
  "var(--analytics-rose)",
];
const BREAKDOWN_OTHER_COLOR = "var(--muted-fg)";

const LATENCY_METRIC_META: Record<
  LatencySubMetric,
  { key: LatencySubMetric; label: string; shortLabel: string; title: string; color: string; isAttemptMetric: boolean }
> = {
  req_duration: {
    key: "req_duration",
    label: "请求总耗时",
    shortLabel: "请求总耗时",
    title: "从收到请求到响应结束的总耗时",
    color: "var(--runtime-duration)",
    isAttemptMetric: false,
  },
  ttfb: {
    key: "ttfb",
    label: "TTFB",
    shortLabel: "TTFB",
    title: "首响应头耗时（TTFB）",
    color: "var(--good-fg)",
    isAttemptMetric: true,
  },
  ttft: {
    key: "ttft",
    label: "TTFT",
    shortLabel: "TTFT",
    title: "首内容耗时（TTFT）",
    color: "var(--runtime-ttft)",
    isAttemptMetric: true,
  },
  duration: {
    key: "duration",
    label: "总耗时",
    shortLabel: "总耗时",
    title: "单次上游尝试总耗时",
    color: "var(--runtime-duration)",
    isAttemptMetric: true,
  },
  tps: {
    key: "tps",
    label: "流式速率（tok/s）",
    shortLabel: "流式速率",
    title: "流式输出速率（Token/秒）",
    color: "#0ea5e9",
    isAttemptMetric: true,
  },
};

function finiteNonNegative(v: number | undefined): number | undefined {
  return v != null && Number.isFinite(v) && v >= 0 ? v : undefined;
}

function finitePositive(v: number | undefined): number | undefined {
  return v != null && Number.isFinite(v) && v > 0 ? v : undefined;
}

function selectScopedGroups(
  reqGroups: UsageGroup[] | undefined,
  attGroups: UsageGroup[] | undefined,
  scope: EffectiveScope,
): UsageGroup[] {
  const req = reqGroups ?? [];
  const att = attGroups ?? [];
  if (scope === "attempt") return att;
  if (scope === "request") return req;
  return req.length > 0 ? req : att;
}

function resolveDimensionPlainLabel(
  dimension: AnalyticsBreakdownDimension | string,
  key: string,
  maps: DimensionMaps,
): string {
  if (key === "__other__") return "其他";
  if (!key) return dimension === "reasoning_effort" ? "未指定" : "未归类";
  if (dimension === "caller") {
    const k = maps.keyMap.get(key);
    return k ? `${nameOf(k)}（#${key}）` : `Key #${key}`;
  }
  if (dimension === "upstream") {
    const u = maps.upstreamMap.get(key);
    return u ? `${nameOf(u)}（#${key}）` : `上游 #${key}`;
  }
  if (dimension === "credential") {
    const c = maps.credentialMap.get(key);
    return c ? `${nameOf(c)}（#${key}）` : `凭据 #${key}`;
  }
  if (dimension === "request_profile") {
    const p = maps.profileMap.get(key);
    return p ? `${nameOf(p)}（#${key}）` : `请求配置 #${key}`;
  }
  if (dimension === "operation") {
    return formatOperationShort(key);
  }
  return key;
}

function parseLocalDateInputFromQuery(raw: string): string {
  if (!raw) return "";
  const parsed = new Date(raw);
  if (Number.isNaN(parsed.getTime())) return "";
  return toLocalDateTimeInput(parsed);
}

interface ParsedAnalyticsUrlState {
  timeMode: TimeMode;
  customSince: string;
  customUntil: string;
  seriesStep: AnalyticsSeriesStep;
  tzMode: TzMode;
  breakdownBy: AnalyticsBreakdownDimension;
  filters: AnalyticsFilters;
}

const POSITIVE_INT_RE = /^[1-9]\d*$/;
const NUMERIC_ID_SEARCH_KEYS = new Set([
  "caller_id",
  "request_profile_id",
  "upstream_id",
  "credential_id",
]);

function readNormalizedIdParam(params: URLSearchParams, key: string): string {
  let val = readQueryParam(params, key);
  while (val.length >= 2 && val.startsWith("\"") && val.endsWith("\"")) {
    val = val.slice(1, -1).trim();
  }
  return val;
}

function toRouterSearchParams(record: Record<string, string>): Record<string, string | number> {
  const out: Record<string, string | number> = {};
  for (const [k, v] of Object.entries(record)) {
    if (NUMERIC_ID_SEARCH_KEYS.has(k) && POSITIVE_INT_RE.test(v)) {
      out[k] = Number(v);
    } else {
      out[k] = v;
    }
  }
  return out;
}

function parseInitialAnalyticsState(searchStr: string): ParsedAnalyticsUrlState {
  const params = new URLSearchParams(searchStr.startsWith("?") ? searchStr.slice(1) : searchStr);
  const rawRange = readQueryParam(params, "range").toLowerCase();
  const parsedSince = parseLocalDateInputFromQuery(readQueryParam(params, "since"));
  const parsedUntil = parseLocalDateInputFromQuery(readQueryParam(params, "until"));

  const rawStep = (readQueryParam(params, "step") || readQueryParam(params, "series_step")).toLowerCase();
  const seriesStep: AnalyticsSeriesStep = validSeriesSteps.has(rawStep as AnalyticsSeriesStep)
    ? (rawStep as AnalyticsSeriesStep)
    : "auto";

  const rawTz = readQueryParam(params, "tz").toLowerCase();
  const tzMode: TzMode = rawTz === "utc" ? "utc" : "local";

  const rawBreakdown = readQueryParam(params, "breakdown_by").toLowerCase();
  const breakdownBy: AnalyticsBreakdownDimension = validBreakdownDimensions.has(rawBreakdown)
    ? (rawBreakdown as AnalyticsBreakdownDimension)
    : "model";

  const filters: AnalyticsFilters = {
    caller_id: readNormalizedIdParam(params, "caller_id"),
    request_profile_id: readNormalizedIdParam(params, "request_profile_id"),
    model: readQueryParam(params, "model"),
    operation: readQueryParam(params, "operation"),
    reasoning_effort: readQueryParam(params, "reasoning_effort"),
    upstream_id: readNormalizedIdParam(params, "upstream_id"),
    credential_id: readNormalizedIdParam(params, "credential_id"),
    wire_model: readQueryParam(params, "wire_model"),
  };

  if (parsedSince || parsedUntil) {
    return {
      timeMode: "custom",
      customSince: parsedSince,
      customUntil: parsedUntil,
      seriesStep,
      tzMode,
      breakdownBy,
      filters,
    };
  }

  const timeMode: TimePresetKey = validTimePresets.has(rawRange as TimePresetKey)
    ? (rawRange as TimePresetKey)
    : "24h";
  const preset = timePresets.find((p) => p.key === timeMode) ?? timePresets[2];
  const now = Date.now();
  return {
    timeMode,
    customSince: toLocalDateTimeInput(new Date(now - preset.durationMs)),
    customUntil: toLocalDateTimeInput(new Date(now)),
    seriesStep,
    tzMode,
    breakdownBy,
    filters,
  };
}

function buildCanonicalAnalyticsSearch(state: {
  timeMode: TimeMode;
  customSince: string;
  customUntil: string;
  seriesStep: AnalyticsSeriesStep;
  tzMode: TzMode;
  breakdownBy: AnalyticsBreakdownDimension;
  filters: AnalyticsFilters;
}): Record<string, string> {
  return buildSearchParams({
    range: state.timeMode !== "custom" && state.timeMode !== "24h" ? state.timeMode : undefined,
    since: state.timeMode === "custom" ? parseLocalToISO(state.customSince) || undefined : undefined,
    until: state.timeMode === "custom" ? parseLocalToISO(state.customUntil) || undefined : undefined,
    step: state.seriesStep !== "auto" ? state.seriesStep : undefined,
    tz: state.tzMode === "utc" ? "utc" : undefined,
    breakdown_by: state.breakdownBy !== "model" ? state.breakdownBy : undefined,
    caller_id: state.filters.caller_id,
    request_profile_id: state.filters.request_profile_id,
    model: state.filters.model,
    operation: state.filters.operation,
    reasoning_effort: state.filters.reasoning_effort,
    upstream_id: state.filters.upstream_id,
    credential_id: state.filters.credential_id,
    wire_model: state.filters.wire_model,
  });
}

function canonicalSearchKey(record: Record<string, string>): string {
  return JSON.stringify(
    Object.keys(record)
      .sort()
      .map((k) => [k, record[k]]),
  );
}

function formatOffsetLabel(offsetMin: number): string {
  if (offsetMin === 0) return "UTC";
  const sign = offsetMin > 0 ? "+" : "-";
  const abs = Math.abs(offsetMin);
  const h = Math.floor(abs / 60);
  const m = abs % 60;
  return m > 0 ? `UTC${sign}${h}:${pad2(m)}` : `UTC${sign}${h}`;
}

function formatBucketTick(iso: string, step: string, tzMode: TzMode): string {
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
  if (Number.isNaN(s.getTime()) || Number.isNaN(e.getTime())) return `${startIso} – ${endIso}`;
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

function formatBucketRangeShort(startIso: string, endIso: string, tzMode: TzMode): string {
  const s = new Date(startIso);
  const e = new Date(endIso);
  if (Number.isNaN(s.getTime()) || Number.isNaN(e.getTime())) return `${startIso} – ${endIso}`;
  const mdhm = (d: Date) =>
    tzMode === "utc"
      ? `${pad2(d.getUTCMonth() + 1)}-${pad2(d.getUTCDate())} ${pad2(d.getUTCHours())}:${pad2(d.getUTCMinutes())}`
      : `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  const hm = (d: Date) =>
    tzMode === "utc"
      ? `${pad2(d.getUTCHours())}:${pad2(d.getUTCMinutes())}`
      : `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
  const sameDay = tzMode === "utc"
    ? s.getUTCFullYear() === e.getUTCFullYear() && s.getUTCMonth() === e.getUTCMonth() && s.getUTCDate() === e.getUTCDate()
    : s.getFullYear() === e.getFullYear() && s.getMonth() === e.getMonth() && s.getDate() === e.getDate();
  const suffix = tzMode === "utc" ? " UTC" : "";
  return sameDay ? `${mdhm(s)} – ${hm(e)}${suffix}` : `${mdhm(s)} – ${mdhm(e)}${suffix}`;
}

function parseCoverageGaps(coverage?: ObservationCoverage): CoverageGap[] {
  return coverage?.known_gaps ?? [];
}

function niceAxisMax(maxVal: number, minFloor = 4): number {
  if (!Number.isFinite(maxVal) || maxVal <= 0) return minFloor;
  const mag = Math.pow(10, Math.floor(Math.log10(maxVal)));
  const norm = maxVal / mag;
  const nice = norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 5 ? 5 : 10;
  return nice * mag;
}

function computeCountAxis(rawMax: number): { yMax: number; ticks: number[] } {
  if (!Number.isFinite(rawMax) || rawMax <= 0) {
    return { yMax: 4, ticks: [0, 1, 2, 3, 4] };
  }
  const targetMax = Math.ceil(rawMax);
  if (targetMax <= 4) {
    const yMax = Math.max(2, targetMax);
    return { yMax, ticks: Array.from({ length: yMax + 1 }, (_, i) => i) };
  }
  const roughStep = targetMax / 4;
  const mag = Math.pow(10, Math.floor(Math.log10(roughStep)));
  const norm = roughStep / mag;
  const niceMult =
    norm <= 1 ? 1 :
    norm <= 2 ? 2 :
    norm <= 2.5 ? (mag >= 10 ? 2.5 : 2) :
    norm <= 5 ? 5 : 10;
  const step = niceMult * mag;
  const count = Math.max(2, Math.ceil(targetMax / step));
  const yMax = step * count;
  const ticks = Array.from({ length: count + 1 }, (_, i) => i * step);
  return { yMax, ticks };
}

function formatTpsAxisTick(val: number): string {
  if (!Number.isFinite(val) || val <= 0) return "0";
  if (val >= 1000) return `${formatCompactNumber(val)} tok/s`;
  const num = Number.isInteger(val) ? String(val) : val.toFixed(1).replace(/\.0$/, "");
  return `${num} tok/s`;
}

function formatSharePct(part: number, total: number): string {
  if (total <= 0 || part <= 0) return "0%";
  const pct = (part / total) * 100;
  if (pct < 0.1) return "<0.1%";
  return `${pct >= 99.95 ? "100" : pct.toFixed(1).replace(/\.0$/, "")}%`;
}

export function AnalyticsPage() {
  const navigate = useNavigate();
  const localTzOffsetMin = useMemo(() => -new Date().getTimezoneOffset(), []);

  const pathname = useRouterState({ select: (state) => state.location.pathname });
  const searchStr = useRouterState({ select: (state) => state.location.searchStr });
  const isCurrentPage = isCategoryPathname(pathname, "analytics");
  const initialStateRef = useRef<ParsedAnalyticsUrlState | null>(null);
  if (!initialStateRef.current) {
    initialStateRef.current = parseInitialAnalyticsState(searchStr);
  }
  const lastExternalSearchRef = useRef(searchStr);
  const internalSyncKeyRef = useRef<string | null>(null);
  const skipStateToUrlOnceRef = useRef(false);

  const [timeMode, setTimeMode] = useState<TimeMode>(initialStateRef.current.timeMode);
  const [nowAnchor, setNowAnchor] = useState<number>(() => Date.now());
  const [customSince, setCustomSince] = useState<string>(initialStateRef.current.customSince);
  const [customUntil, setCustomUntil] = useState<string>(initialStateRef.current.customUntil);
  const [seriesStep, setSeriesStep] = useState<AnalyticsSeriesStep>(initialStateRef.current.seriesStep);
  const [tzMode, setTzMode] = useState<TzMode>(initialStateRef.current.tzMode);
  const [showFilters, setShowFilters] = useState<boolean>(false);
  const [draftFilters, setDraftFilters] = useState<AnalyticsFilters>(initialStateRef.current.filters);
  const [appliedFilters, setAppliedFilters] = useState<AnalyticsFilters>(initialStateRef.current.filters);
  const [autoRefresh, setAutoRefresh] = useState(false);

  const [selectedSemantics, setSelectedSemantics] = useState<string>("");
  const [chartMode, setChartMode] = useState<ChartMode>("requests");
  const [chartBreakdownView, setChartBreakdownView] = useState<ChartBreakdownView>("standard");
  const [breakdownBy, setBreakdownBy] = useState<AnalyticsBreakdownDimension>(initialStateRef.current.breakdownBy);
  const [hoveredBucketIdx, setHoveredBucketIdx] = useState<number | null>(null);
  const [zoomUndoStack, setZoomUndoStack] = useState<ZoomSnapshot[]>([]);

  const [seenModels, setSeenModels] = useState<string[]>([]);
  const [seenWireModels, setSeenWireModels] = useState<string[]>([]);

  // URL -> State sync (external navigation / browser back-forward)
  useEffect(() => {
    if (!isCurrentPage) return;
    if (searchStr === lastExternalSearchRef.current) return;
    lastExternalSearchRef.current = searchStr;
    const parsed = parseInitialAnalyticsState(searchStr);
    const urlKey = canonicalSearchKey(buildCanonicalAnalyticsSearch(parsed));
    if (internalSyncKeyRef.current === urlKey) {
      internalSyncKeyRef.current = null;
      return;
    }
    internalSyncKeyRef.current = null;
    skipStateToUrlOnceRef.current = true;
    setTimeMode(parsed.timeMode);
    setNowAnchor(Date.now());
    setCustomSince(parsed.customSince);
    setCustomUntil(parsed.customUntil);
    setSeriesStep(parsed.seriesStep);
    setTzMode(parsed.tzMode);
    setBreakdownBy(parsed.breakdownBy);
    setDraftFilters(parsed.filters);
    setAppliedFilters(parsed.filters);
    setZoomUndoStack([]);
    setHoveredBucketIdx(null);
  }, [isCurrentPage, searchStr]);

  // Catalog lookups for readable names
  const keysResult = useQuery(gatewayKeysQuery());
  const upstreamsResult = useQuery(upstreamsQuery());
  const credentialsResult = useQuery(credentialsQuery());
  const profilesResult = useQuery(requestProfilesQuery());

  const keyMap = useMemo(() => new Map((keysResult.data ?? []).map((k) => [k.id, k])), [keysResult.data]);
  const upstreamMap = useMemo(() => new Map((upstreamsResult.data ?? []).map((u) => [u.id, u])), [upstreamsResult.data]);
  const credentialMap = useMemo(() => new Map((credentialsResult.data ?? []).map((c) => [c.id, c])), [credentialsResult.data]);
  const profileMap = useMemo(() => new Map((profilesResult.data ?? []).map((p) => [p.id, p])), [profilesResult.data]);

  const dimensionMaps = useMemo<DimensionMaps>(
    () => ({ keyMap, upstreamMap, credentialMap, profileMap }),
    [keyMap, upstreamMap, credentialMap, profileMap],
  );

  // Upstream -> Credential cascading dropdown options
  const filteredCredentials = useMemo(() => {
    const all = credentialsResult.data ?? [];
    const uid = draftFilters.upstream_id.trim();
    if (!uid) return all;
    return all.filter((c) => c.upstream_id === uid);
  }, [credentialsResult.data, draftFilters.upstream_id]);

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

  // State -> URL bidirectional sync (non-default params only, replace: true)
  const desiredSearch = useMemo(
    () =>
      buildCanonicalAnalyticsSearch({
        timeMode,
        customSince,
        customUntil,
        seriesStep,
        tzMode,
        breakdownBy,
        filters: appliedFilters,
      }),
    [timeMode, customSince, customUntil, seriesStep, tzMode, breakdownBy, appliedFilters],
  );

  useEffect(() => {
    if (!isCurrentPage) return;
    if (skipStateToUrlOnceRef.current) {
      skipStateToUrlOnceRef.current = false;
      return;
    }
    if (timeOrderError) return;
    if (timeMode === "custom" && !parseLocalToISO(customSince) && !parseLocalToISO(customUntil)) return;
    const nextKey = canonicalSearchKey(desiredSearch);
    const currentKey = canonicalSearchKey(buildCanonicalAnalyticsSearch(parseInitialAnalyticsState(searchStr)));
    const urlParams = new URLSearchParams(searchStr.startsWith("?") ? searchStr.slice(1) : searchStr);
    const hasQuotedNumericId = Array.from(NUMERIC_ID_SEARCH_KEYS).some((k) => {
      const raw = urlParams.get(k);
      return Boolean(raw && raw.startsWith("\"") && raw.endsWith("\"") && POSITIVE_INT_RE.test(raw.slice(1, -1)));
    });
    if (nextKey === currentKey && !hasQuotedNumericId) return;
    internalSyncKeyRef.current = nextKey;
    void navigate({
      to: "/$category",
      params: { category: "analytics" },
      search: toRouterSearchParams(desiredSearch) as never,
      replace: true,
      resetScroll: false,
    });
  }, [isCurrentPage, desiredSearch, searchStr, timeOrderError, timeMode, customSince, customUntil, navigate]);

  const tzOffsetMin = tzMode === "local" ? localTzOffsetMin : 0;

  // Single-sided filter scope computation
  const hasReqOnlyFilter = Boolean(
    appliedFilters.model.trim() ||
    appliedFilters.request_profile_id.trim() ||
    appliedFilters.operation.trim(),
  );
  const hasAttOnlyFilter = Boolean(
    appliedFilters.upstream_id.trim() ||
    appliedFilters.credential_id.trim() ||
    appliedFilters.wire_model.trim(),
  );
  const effectiveScope: EffectiveScope =
    hasReqOnlyFilter && !hasAttOnlyFilter
      ? "request"
      : hasAttOnlyFilter && !hasReqOnlyFilter
        ? "attempt"
        : "both";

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
    placeholderData: keepPreviousData,
  });

  const data = analyticsQuery.data;
  const isUpdating = analyticsQuery.isFetching && analyticsQuery.isPlaceholderData;
  const activeBreakdownDimension: AnalyticsBreakdownDimension =
    data && validBreakdownDimensions.has(data.breakdown.dimension)
      ? (data.breakdown.dimension as AnalyticsBreakdownDimension)
      : breakdownBy;
  const activeDataTzMode: TzMode = data
    ? (data.tz_offset_min === 0 ? (localTzOffsetMin === 0 ? tzMode : "utc") : "local")
    : tzMode;

  // Reset hovered bucket whenever underlying series changes
  useEffect(() => {
    setHoveredBucketIdx(null);
  }, [data?.series]);

  // Harvest model & wire_model suggestions for filter datalists across the session
  useEffect(() => {
    if (!data) return;
    const reqCandidates: string[] = [];
    const wireCandidates: string[] = [];
    if (activeBreakdownDimension === "model") {
      for (const item of data.breakdown.items) {
        if (item.key) reqCandidates.push(item.key);
      }
    } else if (activeBreakdownDimension === "wire_model") {
      for (const item of data.breakdown.items) {
        if (item.key) wireCandidates.push(item.key);
      }
    }
    for (const err of data.errors.items) {
      if (!err.model) continue;
      if (err.upstream_id) {
        wireCandidates.push(err.model);
      }
      reqCandidates.push(err.model);
    }
    if (appliedFilters.model.trim()) reqCandidates.push(appliedFilters.model.trim());
    if (appliedFilters.wire_model.trim()) wireCandidates.push(appliedFilters.wire_model.trim());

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
  }, [data, activeBreakdownDimension, appliedFilters.model, appliedFilters.wire_model]);

  // Available semantic usage groups aligned with effectiveScope
  const availableGroups = useMemo(
    () => selectScopedGroups(data?.summary.requests.groups, data?.summary.attempts.groups, effectiveScope),
    [data, effectiveScope],
  );

  const activeSemantics: string = useMemo(() => {
    if (!availableGroups.length) return "";
    if (selectedSemantics && availableGroups.some((g) => g.semantics === selectedSemantics)) {
      return selectedSemantics;
    }
    return availableGroups[0].semantics;
  }, [availableGroups, selectedSemantics]);

  // Hover-to-scrub active bucket snapshot for top 4 KPI cards
  const hoveredPoint =
    hoveredBucketIdx != null && data?.series && hoveredBucketIdx >= 0 && hoveredBucketIdx < data.series.length
      ? data.series[hoveredBucketIdx]
      : null;

  const activeReqSummary = hoveredPoint ? hoveredPoint.requests : data?.summary.requests;
  const activeAttSummary = hoveredPoint ? hoveredPoint.attempts : data?.summary.attempts;

  const activeCardTokenMetrics: SemanticTokenMetrics | undefined = useMemo(() => {
    if (!activeReqSummary || !activeAttSummary) return undefined;
    const groups = selectScopedGroups(activeReqSummary.groups, activeAttSummary.groups, effectiveScope);
    if (!groups.length) return undefined;
    const matched = activeSemantics
      ? groups.find((g) => g.semantics === activeSemantics)
      : groups[0];
    return parseSemanticGroup(matched);
  }, [activeReqSummary, activeAttSummary, effectiveScope, activeSemantics]);

  const activeFilterChips = useMemo(() => {
    const entries: { key: keyof AnalyticsFilters; label: string; valueText: string }[] = [];
    if (appliedFilters.caller_id.trim()) {
      entries.push({
        key: "caller_id",
        label: "网关 Key",
        valueText: resolveDimensionPlainLabel("caller", appliedFilters.caller_id.trim(), dimensionMaps),
      });
    }
    if (appliedFilters.request_profile_id.trim()) {
      entries.push({
        key: "request_profile_id",
        label: "请求配置",
        valueText: resolveDimensionPlainLabel("request_profile", appliedFilters.request_profile_id.trim(), dimensionMaps),
      });
    }
    if (appliedFilters.upstream_id.trim()) {
      entries.push({
        key: "upstream_id",
        label: "上游接入",
        valueText: resolveDimensionPlainLabel("upstream", appliedFilters.upstream_id.trim(), dimensionMaps),
      });
    }
    if (appliedFilters.credential_id.trim()) {
      entries.push({
        key: "credential_id",
        label: "上游凭据",
        valueText: resolveDimensionPlainLabel("credential", appliedFilters.credential_id.trim(), dimensionMaps),
      });
    }
    if (appliedFilters.model.trim()) {
      entries.push({ key: "model", label: "请求模型", valueText: appliedFilters.model.trim() });
    }
    if (appliedFilters.wire_model.trim()) {
      entries.push({ key: "wire_model", label: "出站模型", valueText: appliedFilters.wire_model.trim() });
    }
    if (appliedFilters.operation.trim()) {
      entries.push({
        key: "operation",
        label: "接口操作",
        valueText: formatOperationShort(appliedFilters.operation.trim()),
      });
    }
    if (appliedFilters.reasoning_effort.trim()) {
      entries.push({ key: "reasoning_effort", label: "推理等级", valueText: appliedFilters.reasoning_effort.trim() });
    }
    return entries;
  }, [appliedFilters, dimensionMaps]);

  const activeFilterCount = activeFilterChips.length;
  const hasDraftFilterChanges = JSON.stringify(draftFilters) !== JSON.stringify(appliedFilters);

  const operationSelectOptions = useMemo<FilterSelectOption[]>(() => {
    const opts: FilterSelectOption[] = [{ value: "", label: "全部接口操作" }];
    if (draftFilters.operation && !ALL_OPERATION_OPTIONS.some((op) => op.value === draftFilters.operation)) {
      opts.push({ value: draftFilters.operation, label: draftFilters.operation });
    }
    for (const op of ALL_OPERATION_OPTIONS) {
      opts.push({ value: op.value, label: op.label, keywords: op.value });
    }
    return opts;
  }, [draftFilters.operation]);

  const breakdownSeries = data?.breakdown_series;
  const hasBreakdownSeries = Boolean(
    breakdownSeries &&
    data &&
    breakdownSeries.points.length === data.series.length &&
    (breakdownSeries.top_keys.length > 0 || breakdownSeries.has_other),
  );
  const effectiveBreakdownView: ChartBreakdownView =
    chartBreakdownView === "dimension" && hasBreakdownSeries ? "dimension" : "standard";

  const currentDimLabel = dimensionLabelMap[activeBreakdownDimension] ?? activeBreakdownDimension;

  function handleRefresh() {
    if (timeMode !== "custom") {
      const next = Date.now();
      if (next === nowAnchor) {
        void analyticsQuery.refetch();
      } else {
        setNowAnchor(next);
      }
    } else {
      void analyticsQuery.refetch();
    }
  }

  function applyFilterSubmit() {
    setAppliedFilters({ ...draftFilters });
  }

  function resetFilters() {
    setDraftFilters(emptyFilters);
    setAppliedFilters(emptyFilters);
  }

  function removeFilterKey(key: keyof AnalyticsFilters) {
    const update = (prev: AnalyticsFilters): AnalyticsFilters => ({ ...prev, [key]: "" });
    setAppliedFilters(update);
    setDraftFilters(update);
  }

  function toggleFocusDimensionItem(dim: AnalyticsBreakdownDimension, key: string) {
    if (!key) return;
    const field = dimensionToFilterKey[dim];
    const nextValue = appliedFilters[field] === key ? "" : key;
    const update = (prev: AnalyticsFilters): AnalyticsFilters => {
      const next = { ...prev, [field]: nextValue };
      if (field === "upstream_id" && nextValue && next.credential_id) {
        const cred = credentialMap.get(next.credential_id);
        if (cred && cred.upstream_id !== nextValue) {
          next.credential_id = "";
        }
      }
      return next;
    };
    setAppliedFilters(update);
    setDraftFilters(update);
  }

  function handleZoomRange(startIso: string, endIso: string) {
    const startDate = new Date(startIso);
    const endDate = new Date(endIso);
    if (Number.isNaN(startDate.getTime()) || Number.isNaN(endDate.getTime())) return;
    setZoomUndoStack((prev) => [
      ...prev,
      { timeMode, customSince, customUntil, seriesStep, nowAnchor },
    ]);
    setTimeMode("custom");
    setCustomSince(toLocalDateTimeInput(startDate));
    setCustomUntil(toLocalDateTimeInput(endDate));
    setSeriesStep("auto");
    setHoveredBucketIdx(null);
  }

  function handleUndoZoom() {
    setZoomUndoStack((prev) => {
      if (!prev.length) return prev;
      const last = prev[prev.length - 1];
      setTimeMode(last.timeMode);
      setCustomSince(last.customSince);
      setCustomUntil(last.customUntil);
      setSeriesStep(last.seriesStep);
      setNowAnchor(last.nowAnchor);
      setHoveredBucketIdx(null);
      return prev.slice(0, -1);
    });
  }

  function drillDownToObservations(overrides: {
    since?: string;
    until?: string;
    view?: "request" | "attempt";
    caller_id?: string;
    request_profile_id?: string;
    model?: string;
    operation?: string;
    reasoning_effort?: string;
    outcome?: string;
    upstream_id?: string;
    credential_id?: string;
    wire_model?: string;
  }) {
    const hasAttemptFilter = Boolean(
      overrides.view === "attempt" ||
      overrides.upstream_id?.trim() ||
      overrides.credential_id?.trim() ||
      overrides.wire_model?.trim() ||
      appliedFilters.upstream_id.trim() ||
      appliedFilters.credential_id.trim() ||
      appliedFilters.wire_model.trim(),
    );
    const view = overrides.view ?? (hasAttemptFilter ? "attempt" : "request");
    const search = buildSearchParams({
      since: overrides.since ?? sinceISO,
      until: overrides.until ?? untilISO,
      view,
      caller_id: overrides.caller_id ?? appliedFilters.caller_id,
      request_profile_id: view === "request" ? (overrides.request_profile_id ?? appliedFilters.request_profile_id) : undefined,
      model: view === "request" ? (overrides.model ?? appliedFilters.model) : undefined,
      operation: view === "request" ? (overrides.operation ?? appliedFilters.operation) : undefined,
      reasoning_effort: overrides.reasoning_effort ?? appliedFilters.reasoning_effort,
      outcome: overrides.outcome,
      upstream_id: view === "attempt" ? (overrides.upstream_id ?? appliedFilters.upstream_id) : undefined,
      credential_id: view === "attempt" ? (overrides.credential_id ?? appliedFilters.credential_id) : undefined,
      wire_model: view === "attempt" ? (overrides.wire_model ?? appliedFilters.wire_model) : undefined,
    });
    void navigate({
      to: "/$category",
      params: { category: "observations" },
      search: toRouterSearchParams(search) as never,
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
        text: "所选起始时间早于 1 小时数据保留上限（",
        watermark: data.retention.rollup_1h_retained_after,
        suffix: "），更早数据已按留存策略清理。",
        canSwitchTo1h: false,
      };
    }
    if (data.resolution === "5m" && Number.isFinite(reqSince) && Number.isFinite(ret5m) && reqSince < ret5m) {
      return {
        tone: "neutral" as const,
        text: "所选起始时间早于 5 分钟细粒度数据保留上限（",
        watermark: data.retention.rollup_5m_retained_after,
        suffix: "），切换为 1 小时粒度可查看更长历史。",
        canSwitchTo1h: true,
      };
    }
    return null;
  }, [data, sinceISO]);

  const gaps = parseCoverageGaps(data?.coverage);
  const latencyCapMs =
    data?.latency_cap_ms != null && Number.isFinite(data.latency_cap_ms) && data.latency_cap_ms > 0
      ? data.latency_cap_ms
      : DEFAULT_LATENCY_CAP_MS;
  const fullReqSummary = data?.summary.requests;
  const fullAttSummary = data?.summary.attempts;
  const scrubCardClass = hoveredPoint
    ? "ring-1 ring-primary/35 border-primary/40 transition-shadow"
    : "transition-shadow";

  const avgAttemptsMeta = useMemo(() => {
    if (!activeReqSummary || !activeAttSummary) return { value: "—", title: undefined as string | undefined };
    if (effectiveScope === "attempt") {
      return { value: "—", title: "当前仅筛选了尝试维度，无请求分母" };
    }
    if (effectiveScope === "request") {
      return {
        value: activeReqSummary.total > 0
          ? (activeReqSummary.total_attempts / activeReqSummary.total).toFixed(2)
          : "—",
        title: "按总尝试次数 ÷ 总请求数计算",
      };
    }
    return {
      value: activeReqSummary.total > 0
        ? (activeAttSummary.total / activeReqSummary.total).toFixed(2)
        : "—",
      title: undefined,
    };
  }, [activeReqSummary, activeAttSummary, effectiveScope]);

  const analyticsHelpText = data
    ? `展示步长：${data.series_step}（底层汇总：${data.resolution}）；时区：${formatOffsetLabel(data.tz_offset_min)}（服务端按 UTC 存储，前端按所选时区归组）；延迟 P50 / P95 由直方图估算，均值为精确计算。`
    : "服务端按 UTC 存储汇总数据，前端按所选时区展示；延迟 P50 / P95 由直方图估算，均值为精确计算。";

  return (
    <>
      <PageHeader
        title={
          <span className="inline-flex items-center gap-1.5">
            统计分析
            <HelpTip text={analyticsHelpText} />
          </span>
        }
        description="查看流量趋势、Token 消耗、延迟表现、多维排行与故障归因。"
        actions={
          <>
            <Button
              variant="quiet"
              className="!text-xs"
              title="携带当前时间范围与生效筛选查看明细"
              onClick={() => drillDownToObservations({})}
            >
              查看明细 <ArrowUpRight size={13} />
            </Button>
            <Button
              variant={autoRefresh ? "default" : "outline"}
              aria-pressed={autoRefresh}
              title={autoRefresh ? "每 30 秒自动刷新统计分析，点击暂停" : "开启后每 30 秒自动刷新统计分析"}
              onClick={() => setAutoRefresh((prev) => !prev)}
            >
              <Activity size={14} className={autoRefresh ? "animate-pulse" : undefined} />
              {autoRefresh ? "自动刷新 30 秒" : "自动刷新"}
            </Button>
            <RefreshButton
              busy={analyticsQuery.isFetching}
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
              {/* 时间预设与撤销缩放 */}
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
                        setZoomUndoStack([]);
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
                {zoomUndoStack.length > 0 && (
                  <Button
                    variant="outline"
                    className="!min-h-7.5 !px-2.5 !py-1 !text-xs border-primary/45 text-primary"
                    title="恢复至拖拽缩放前的时间范围与步长"
                    onClick={handleUndoZoom}
                  >
                    <ZoomOut size={13} />撤销缩放
                  </Button>
                )}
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
                  title="服务端统一以 UTC 存储，前端按所选时区归组并展示坐标轴"
                >
                  <button
                    type="button"
                    data-active={tzMode === "local"}
                    aria-pressed={tzMode === "local"}
                    onClick={() => setTzMode("local")}
                  >
                    <Globe size={12} />本地（{formatOffsetLabel(localTzOffsetMin)}）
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
                {tzMode === "utc" && (
                  <div className="col-span-full flex items-center gap-1.5 text-[11.5px] text-muted-foreground">
                    <Clock3 size={12} aria-hidden />
                    <span>提示：图表当前按 UTC 展示，自定义起止时间仍按本地时区（{formatOffsetLabel(localTzOffsetMin)}）输入。</span>
                  </div>
                )}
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
                  <ResourceIdFilter
                    label="网关 Key"
                    allLabel="全部网关 Key"
                    manualOptionLabel="手动输入历史网关 Key 编号…"
                    manualPlaceholder="输入历史网关 Key 数字编号…"
                    items={keysResult.data}
                    isPending={keysResult.isPending}
                    formatOption={(k) => `${nameOf(k)}（#${k.id}）`}
                    value={draftFilters.caller_id}
                    onChange={(caller_id) => setDraftFilters((prev) => ({ ...prev, caller_id }))}
                  />

                  <ResourceIdFilter
                    label="请求配置"
                    allLabel="全部请求配置"
                    manualOptionLabel="手动输入历史请求配置编号…"
                    manualPlaceholder="输入历史请求配置数字编号…"
                    items={profilesResult.data}
                    isPending={profilesResult.isPending}
                    formatOption={(p) => `${nameOf(p)}（#${p.id}）`}
                    value={draftFilters.request_profile_id}
                    onChange={(request_profile_id) => setDraftFilters((prev) => ({ ...prev, request_profile_id }))}
                  />

                  <ResourceIdFilter
                    label="上游接入"
                    allLabel="全部上游接入"
                    manualOptionLabel="手动输入历史上游编号…"
                    manualPlaceholder="输入历史上游数字编号…"
                    items={upstreamsResult.data}
                    isPending={upstreamsResult.isPending}
                    formatOption={(u) => `${nameOf(u)}（#${u.id}）`}
                    value={draftFilters.upstream_id}
                    onChange={(upstream_id) => {
                      setDraftFilters((prev) => {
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
                    allLabel={draftFilters.upstream_id ? "该上游全部凭据" : "全部上游凭据"}
                    manualOptionLabel="手动输入历史凭据编号…"
                    manualPlaceholder="输入历史凭据数字编号…"
                    items={filteredCredentials}
                    isPending={credentialsResult.isPending}
                    formatOption={(c) => `${nameOf(c)}（#${c.id}）`}
                    value={draftFilters.credential_id}
                    onChange={(credential_id) => setDraftFilters((prev) => ({ ...prev, credential_id }))}
                  />

                  <div className="field">
                    <span>请求模型</span>
                    <FilterCombobox
                      ariaLabel="请求模型"
                      mono
                      placeholder="选择或精确输入请求模型…"
                      suggestions={seenModels}
                      value={draftFilters.model}
                      onChange={(model) => setDraftFilters((prev) => ({ ...prev, model }))}
                    />
                  </div>

                  <div className="field">
                    <span>出站模型</span>
                    <FilterCombobox
                      ariaLabel="出站模型"
                      mono
                      placeholder="选择或精确输入上游出站模型…"
                      suggestions={seenWireModels}
                      value={draftFilters.wire_model}
                      onChange={(wire_model) => setDraftFilters((prev) => ({ ...prev, wire_model }))}
                    />
                  </div>

                  <div className="field">
                    <span>接口操作</span>
                    <FilterSelect
                      ariaLabel="接口操作"
                      value={draftFilters.operation}
                      options={operationSelectOptions}
                      searchable
                      searchPlaceholder="搜索协议或接口操作…"
                      emptyText="无匹配的接口操作"
                      onChange={(operation) => setDraftFilters((prev) => ({ ...prev, operation }))}
                    />
                  </div>

                  <div className="field">
                    <span>推理等级</span>
                    <FilterCombobox
                      ariaLabel="推理等级"
                      mono
                      placeholder="如 low / medium / high…"
                      suggestions={REASONING_EFFORT_OPTIONS}
                      value={draftFilters.reasoning_effort}
                      onChange={(reasoning_effort) => setDraftFilters((prev) => ({ ...prev, reasoning_effort }))}
                    />
                  </div>
                </div>

                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-xs text-muted-foreground">
                    提示：上游 / 凭据 / 出站模型筛选按尝试统计；请求模型 / 请求配置 / 接口操作按请求统计。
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

            {/* 常驻活跃筛选 Chip 栏 */}
            {activeFilterCount > 0 && (
              <div
                className="flex flex-wrap items-center gap-1.5 border-t border-border pt-2.5"
                aria-label="已生效筛选条件"
              >
                <span className="mr-0.5 text-[11.5px] font-medium text-muted-foreground">已筛选：</span>
                {activeFilterChips.map((chip) => (
                  <span key={chip.key} className="analytics-filter-chip">
                    <span className="text-muted-foreground">{chip.label}：</span>
                    <span className="max-w-[15rem] truncate font-medium text-foreground" title={chip.valueText}>
                      {chip.valueText}
                    </span>
                    <button
                      type="button"
                      className="analytics-filter-chip-remove"
                      aria-label={`移除筛选 ${chip.label}：${chip.valueText}`}
                      title={`移除「${chip.label}」筛选`}
                      onClick={() => removeFilterKey(chip.key)}
                    >
                      <X size={11} />
                    </button>
                  </span>
                ))}
                {effectiveScope !== "both" && (
                  <Badge
                    tone="neutral"
                    dot={false}
                    className="!px-2 !py-0 !text-[11px]"
                    title={effectiveScope === "request" ? "当前筛选条件作用于请求维度" : "当前筛选条件作用于上游尝试维度"}
                  >
                    {effectiveScope === "request" ? "按请求统计" : "按尝试统计"}
                  </Badge>
                )}
                <button
                  type="button"
                  className="ml-auto inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-xs text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
                  onClick={resetFilters}
                >
                  <RotateCcw size={11} />清空全部
                </button>
              </div>
            )}
          </div>
        </Panel>

        {/* 覆盖缺口提示 */}
        {gaps.length > 0 && (
          <div role="alert" className="notice notice-warn px-3.5 py-3 text-xs">
            <CircleAlert size={16} />
            <div>
              <strong>发现 {gaps.length} 段数据写入缺失</strong>
              <p>以下时段存在观测记录写入缺失，该时段统计数值可能偏低：</p>
              <ul className="mt-2 grid gap-1.5">
                {gaps.map((gap, i) => (
                  <li key={i} className="flex flex-wrap items-center gap-2 rounded-[6px] border border-current/20 bg-black/[0.03] px-2.5 py-1.5 dark:bg-white/[0.04]">
                    <DateTime value={gap.since} />
                    <span>–</span>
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
            <div className="flex flex-1 flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1">
                <span>{retentionNotice.text}</span>
                <DateTime value={retentionNotice.watermark} />
                <span>{retentionNotice.suffix}</span>
              </div>
              {retentionNotice.canSwitchTo1h && (
                <Button
                  variant="outline"
                  className="!min-h-6.5 shrink-0 !px-2 !py-0.5 !text-xs"
                  onClick={() => setSeriesStep("1h")}
                >
                  切换为 1 小时粒度
                </Button>
              )}
            </div>
          </div>
        )}

        {analyticsQuery.isLoading && !data && (
          <Panel><Loading /></Panel>
        )}

        {analyticsQuery.error && (
          <ErrorNotice error={analyticsQuery.error} reload={() => void analyticsQuery.refetch()} />
        )}

        {data && fullReqSummary && fullAttSummary && activeReqSummary && activeAttSummary && (
          <div
            className={"section-stack transition-opacity" + (isUpdating ? " opacity-70" : "")}
            aria-busy={isUpdating || undefined}
          >
            {/* 板块 1：核心汇总卡片（含固定单行悬停快照提示条，高度恒定 0 抖动） */}
            <div className="grid gap-2">
              <div
                className={
                  "flex h-7 items-center justify-between gap-2 rounded-[8px] border px-3 text-xs transition-colors " +
                  (hoveredPoint
                    ? "border-primary/40 bg-[var(--brand-soft)] text-foreground"
                    : "border-transparent bg-transparent px-0.5 text-muted-foreground")
                }
                aria-live="polite"
              >
                {hoveredPoint ? (
                  <div className="flex min-w-0 items-center gap-2 truncate">
                    <span className="size-1.5 shrink-0 rounded-full" style={{ background: "var(--brand)" }} />
                    <span className="mono-num truncate font-medium text-foreground">
                      <strong className="font-semibold" style={{ color: "var(--good-fg)" }}>时段快照：</strong>
                      {formatBucketRangeShort(hoveredPoint.start, hoveredPoint.end, activeDataTzMode)}
                      <span className="ml-1.5 font-sans font-normal text-muted-foreground">· 移出图表恢复区间总计</span>
                    </span>
                  </div>
                ) : (
                  <div className="flex min-w-0 items-center gap-1.5 truncate">
                    <span className="truncate">统计概览</span>
                  </div>
                )}
              </div>

              <div className="grid grid-cols-1 gap-3.5 md:grid-cols-2 xl:grid-cols-4">
                {/* 卡片 1：请求总量 */}
                <MetricCard
                  className={scrubCardClass}
                  label={
                    <span className="inline-flex min-w-0 flex-col">
                      <span className="whitespace-nowrap">请求总量</span>
                      {effectiveScope === "attempt" && (
                        <span
                          className="truncate text-[10.5px] font-normal text-muted-foreground"
                          title="当前仅筛选了上游 / 凭据 / 出站模型，请求总量仍反映全局请求"
                        >
                          全局请求
                        </span>
                      )}
                    </span>
                  }
                  action={
                    <Badge
                      tone={activeReqSummary.total === 0 ? "neutral" : activeReqSummary.failed > 0 ? "warn" : "good"}
                      dot={false}
                      className="mono-num tabular-nums whitespace-nowrap"
                    >
                      一次成功 {formatPct(activeReqSummary.first_try_ok, activeReqSummary.total - activeReqSummary.canceled)}
                    </Badge>
                  }
                  value={<span className="tabular-nums whitespace-nowrap">{formatCount(activeReqSummary.total)}</span>}
                  sub={
                    <div className="grid gap-2">
                      <div className="mono-num tabular-nums flex h-[1.375rem] flex-nowrap items-center gap-x-2 overflow-hidden whitespace-nowrap text-[11.5px]">
                        <span style={{ color: "var(--good-fg)" }}>成功 {formatCount(activeReqSummary.ok)}</span>
                        <span style={{ color: activeReqSummary.failed > 0 ? "var(--danger-fg)" : "var(--muted-fg)" }}>
                          失败 {formatCount(activeReqSummary.failed)}
                        </span>
                        <span className="text-muted-foreground">取消 {formatCount(activeReqSummary.canceled)}</span>
                      </div>
                      <div className="mono-num tabular-nums flex h-[1.25rem] flex-nowrap items-center justify-between gap-1 overflow-hidden border-t border-border pt-2 whitespace-nowrap text-[11px] text-muted-foreground">
                        <span className="shrink-0">重试 {formatCount(activeReqSummary.retried_requests)}</span>
                        <span className="truncate">
                          重试成功 {activeReqSummary.retried_requests > 0
                            ? `${formatCount(activeReqSummary.retry_recovered)}（${formatPct(activeReqSummary.retry_recovered, activeReqSummary.retried_requests)}）`
                            : "—"}
                        </span>
                      </div>
                    </div>
                  }
                />

                {/* 卡片 2：上游尝试成功率 */}
                <MetricCard
                  className={scrubCardClass}
                  label={
                    <span className="inline-flex min-w-0 flex-col">
                      <span className="whitespace-nowrap">上游尝试成功率</span>
                      {effectiveScope === "request" && (
                        <span
                          className="truncate text-[10.5px] font-normal text-muted-foreground"
                          title="当前仅筛选了请求模型 / 配置 / 接口操作，上游尝试统计仍反映全局尝试"
                        >
                          全局尝试
                        </span>
                      )}
                    </span>
                  }
                  action={
                    <Badge
                      tone={
                        activeAttSummary.total === 0
                          ? "neutral"
                          : activeAttSummary.outcomes.server_or_transport > 0
                            ? "danger"
                            : activeAttSummary.outcomes.rate_limited_429 > 0
                              ? "warn"
                              : "good"
                      }
                      dot={false}
                      className="mono-num tabular-nums whitespace-nowrap"
                    >
                      总尝试 {formatCount(activeAttSummary.total)}
                    </Badge>
                  }
                  value={<span className="tabular-nums whitespace-nowrap">{formatSuccessRate(activeAttSummary.outcomes) ?? "—"}</span>}
                  sub={
                    <div className="grid gap-2">
                      <div
                        className="mono-num tabular-nums flex min-h-[1.375rem] flex-wrap items-center gap-1 text-[10.5px]"
                        title={`2xx：${formatCount(activeAttSummary.outcomes.success_2xx)} · 429：${formatCount(activeAttSummary.outcomes.rate_limited_429)} · 其他 4xx：${formatCount(activeAttSummary.outcomes.client_4xx)} · 5xx/传输：${formatCount(activeAttSummary.outcomes.server_or_transport)} · 取消：${formatCount(activeAttSummary.outcomes.canceled)}`}
                      >
                        {activeAttSummary.total === 0 ? (
                          <span className="rounded bg-muted/70 px-1.5 py-0.5 text-muted-foreground">
                            暂无上游尝试
                          </span>
                        ) : (
                          <>
                            <span className="shrink-0 rounded px-1.5 py-0.5" style={{ background: "var(--good-bg)", color: "var(--good-fg)" }}>
                              2xx {formatCount(activeAttSummary.outcomes.success_2xx)}
                            </span>
                            {activeAttSummary.outcomes.rate_limited_429 > 0 && (
                              <span className="shrink-0 rounded px-1 py-0.5" style={{ background: "var(--warn-bg)", color: "var(--warn-fg)" }}>
                                429 {formatCount(activeAttSummary.outcomes.rate_limited_429)}
                              </span>
                            )}
                            {activeAttSummary.outcomes.client_4xx > 0 && (
                              <span className="shrink-0 rounded px-1 py-0.5" style={{ background: "var(--warn-bg)", color: "var(--warn-fg)" }}>
                                4xx {formatCount(activeAttSummary.outcomes.client_4xx)}
                              </span>
                            )}
                            {activeAttSummary.outcomes.server_or_transport > 0 && (
                              <span
                                className="shrink-0 rounded px-1 py-0.5"
                                style={{ background: "var(--danger-bg)", color: "var(--danger-fg)" }}
                              >
                                5xx/传输 {formatCount(activeAttSummary.outcomes.server_or_transport)}
                              </span>
                            )}
                            {activeAttSummary.outcomes.canceled > 0 && (
                              <span className="shrink-0 rounded bg-muted px-1 py-0.5 text-muted-foreground">
                                取消 {formatCount(activeAttSummary.outcomes.canceled)}
                              </span>
                            )}
                            {activeAttSummary.outcomes.rate_limited_429 === 0 &&
                              activeAttSummary.outcomes.client_4xx === 0 &&
                              activeAttSummary.outcomes.server_or_transport === 0 &&
                              activeAttSummary.outcomes.canceled === 0 && (
                                <span className="truncate text-[11px] text-muted-foreground/80">无异常状态</span>
                              )}
                          </>
                        )}
                      </div>
                      <div className="mono-num tabular-nums flex h-[1.25rem] flex-nowrap items-center justify-between gap-1 overflow-hidden border-t border-border pt-2 whitespace-nowrap text-[11px] text-muted-foreground">
                        <span className="shrink-0">平均尝试/请求</span>
                        <span className="shrink-0 text-foreground" title={avgAttemptsMeta.title}>
                          {avgAttemptsMeta.value}
                        </span>
                      </div>
                    </div>
                  }
                />

                {/* 卡片 3：Token 用量摘要（按统计口径分组，与 effectiveScope 对齐） */}
                <MetricCard
                  className={scrubCardClass}
                  label={
                    <span className="inline-flex flex-wrap items-center gap-1.5">
                      <span className="whitespace-nowrap">Token 用量</span>
                      {effectiveScope === "attempt" && (
                        <span className="rounded border border-border bg-muted/70 px-1.5 py-px text-[10px] font-normal whitespace-nowrap text-muted-foreground">
                          按尝试统计
                        </span>
                      )}
                    </span>
                  }
                  title={activeCardTokenMetrics ? `总计 ${formatCount(activeCardTokenMetrics.total)} Token` : undefined}
                  action={
                    availableGroups.length > 1 ? (
                      <FilterSelect
                        ariaLabel="选择统计口径"
                        compact
                        searchable={false}
                        minPopoverWidth={160}
                        className="w-[9.5rem]"
                        value={activeSemantics}
                        options={availableGroups.map((g) => ({
                          value: g.semantics,
                          label: usageSemanticsLabels[g.semantics] ?? g.semantics,
                        }))}
                        onChange={setSelectedSemantics}
                      />
                    ) : activeSemantics ? (
                      <Badge tone="neutral" dot={false} className="!text-[11px] whitespace-nowrap">
                        {usageSemanticsLabels[activeSemantics] ?? activeSemantics}
                      </Badge>
                    ) : undefined
                  }
                  value={<span className="tabular-nums whitespace-nowrap">{activeCardTokenMetrics ? formatCompactNumber(activeCardTokenMetrics.total) : "—"}</span>}
                  sub={
                    <div className="grid gap-2">
                      <div className="mono-num tabular-nums flex h-[1.375rem] flex-nowrap items-center gap-x-2 overflow-hidden whitespace-nowrap text-[11.5px] text-muted-foreground">
                        {activeCardTokenMetrics ? (
                          <>
                            <span className="shrink-0">输入 <strong className="text-foreground">{formatCompactNumber(activeCardTokenMetrics.totalInput)}</strong></span>
                            <span className="shrink-0">输出 <strong className="text-foreground">{formatCompactNumber(activeCardTokenMetrics.output)}</strong></span>
                            {activeCardTokenMetrics.reasoning > 0 && (
                              <span className="truncate" style={{ color: "var(--analytics-rose)" }}>
                                思考 {formatCompactNumber(activeCardTokenMetrics.reasoning)}
                              </span>
                            )}
                          </>
                        ) : (
                          <span className="truncate">暂无 Token 用量</span>
                        )}
                      </div>
                      <div className="mono-num tabular-nums flex h-[1.25rem] flex-nowrap items-center justify-between gap-1 overflow-hidden border-t border-border pt-2 whitespace-nowrap text-[11px] text-muted-foreground">
                        <span className="truncate">
                          缓存{" "}
                          <strong style={{ color: activeCardTokenMetrics && activeCardTokenMetrics.cacheRead > 0 ? "var(--good-fg)" : undefined }}>
                            {activeCardTokenMetrics
                              ? activeCardTokenMetrics.cacheRead > 0
                                ? `${formatCompactNumber(activeCardTokenMetrics.cacheRead)}（${activeCardTokenMetrics.cachePct.toFixed(1)}%）`
                                : "0"
                              : "—"}
                          </strong>
                        </span>
                        {activeCardTokenMetrics?.hasSeparateCache && activeCardTokenMetrics.cacheCreate > 0 ? (
                          <span className="shrink-0" title="Anthropic 缓存写入 Token">写缓存 {formatCompactNumber(activeCardTokenMetrics.cacheCreate)}</span>
                        ) : availableGroups.length > 1 ? (
                          <span className="shrink-0">{availableGroups.length} 个统计口径</span>
                        ) : null}
                      </div>
                    </div>
                  }
                />

                {/* 卡片 4：延迟与流式速率（严格单行不折行，防悬停高度跳动） */}
                {(() => {
                  const capLabel = formatDurationMs(latencyCapMs);
                  const capRowHint = (p50?: number, p95?: number) =>
                    isLatencyCapped(p50, latencyCapMs) || isLatencyCapped(p95, latencyCapMs)
                      ? `估算分位已触及直方图上限（${capLabel}），实际耗时可能更高；均值仍为精确计算`
                      : undefined;
                  const reqDurCapHint = capRowHint(activeReqSummary.duration.p50_ms, activeReqSummary.duration.p95_ms);
                  const ttfbCapHint = capRowHint(activeAttSummary.latency.ttfb_p50_ms, activeAttSummary.latency.ttfb_p95_ms);
                  const ttftCapHint = capRowHint(activeAttSummary.latency.ttft_p50_ms, activeAttSummary.latency.ttft_p95_ms);
                  const attDurCapHint = capRowHint(activeAttSummary.latency.duration_p50_ms, activeAttSummary.latency.duration_p95_ms);
                  const anyCardCapped =
                    effectiveScope === "request"
                      ? Boolean(reqDurCapHint || ttfbCapHint || ttftCapHint)
                      : Boolean(ttfbCapHint || ttftCapHint || attDurCapHint);
                  return (
                    <div
                      className={
                        "flex min-w-0 flex-col justify-between gap-2 rounded-[10px] border border-border bg-card px-4 py-3.5 " +
                        scrubCardClass
                      }
                      style={{ boxShadow: "var(--card-shadow)" }}
                    >
                      <div className="flex min-w-0 flex-nowrap items-center justify-between gap-2 whitespace-nowrap">
                        <span className="shrink-0 text-xs font-medium text-muted-foreground">延迟与流式速率</span>
                        <span
                          className="truncate rounded bg-muted px-1.5 py-0.5 text-[10px] text-muted-foreground"
                          title={
                            anyCardCapped
                              ? `P50 / P95 由直方图估算（部分分位已触及上限 ${capLabel}），均值为精确计算`
                              : `P50 / P95 由直方图估算（上限 ${capLabel}），均值为精确计算`
                          }
                        >
                          P50 / P95 · 均值
                        </span>
                      </div>
                      <div className="mono-num tabular-nums grid gap-1 text-[11px]">
                        {effectiveScope === "request" ? (
                          <>
                            <div
                              className="flex h-[1.35rem] flex-nowrap items-center justify-between gap-1.5 overflow-hidden rounded-[5px] bg-muted/55 px-1.5 -mx-1.5 whitespace-nowrap"
                              title={reqDurCapHint}
                            >
                              <span className="inline-flex shrink-0 items-center gap-1 font-medium text-foreground">
                                <span className="inline-block size-1.5 rounded-full" style={{ background: "var(--runtime-duration)" }} />
                                请求耗时
                              </span>
                              <span className="shrink-0 text-foreground">
                                <strong>{formatCappedLatency(activeReqSummary.duration.p50_ms, latencyCapMs)}</strong>
                                /{formatCappedLatency(activeReqSummary.duration.p95_ms, latencyCapMs)}
                                <span className="ml-1 text-[10.5px] text-muted-foreground">
                                  （均值 {formatDurationMs(activeReqSummary.duration.avg_ms)}）
                                </span>
                              </span>
                            </div>
                            <div
                              className="flex h-[1.35rem] flex-nowrap items-center justify-between gap-1.5 overflow-hidden whitespace-nowrap"
                              title={ttfbCapHint}
                            >
                              <span className="shrink-0 text-muted-foreground" title="首响应头耗时（TTFB）· 全局尝试数据">
                                TTFB <span className="text-[10px] opacity-75">全局</span>
                              </span>
                              <span className="shrink-0 text-foreground">
                                <strong>{formatCappedLatency(activeAttSummary.latency.ttfb_p50_ms, latencyCapMs)}</strong>
                                /{formatCappedLatency(activeAttSummary.latency.ttfb_p95_ms, latencyCapMs)}
                                <span className="ml-1 text-[10.5px] text-muted-foreground">
                                  （均值 {formatDurationMs(activeAttSummary.latency.ttfb_avg_ms)}）
                                </span>
                              </span>
                            </div>
                            <div
                              className="flex h-[1.35rem] flex-nowrap items-center justify-between gap-1.5 overflow-hidden whitespace-nowrap"
                              title={ttftCapHint}
                            >
                              <span className="shrink-0 text-muted-foreground" title="首内容耗时（TTFT）· 全局尝试数据">
                                TTFT <span className="text-[10px] opacity-75">全局</span>
                              </span>
                              <span className="shrink-0 text-foreground">
                                <strong>{formatCappedLatency(activeAttSummary.latency.ttft_p50_ms, latencyCapMs)}</strong>
                                /{formatCappedLatency(activeAttSummary.latency.ttft_p95_ms, latencyCapMs)}
                                <span className="ml-1 text-[10.5px] text-muted-foreground">
                                  （均值 {formatDurationMs(activeAttSummary.latency.ttft_avg_ms)}）
                                </span>
                              </span>
                            </div>
                          </>
                        ) : (
                          <>
                            <div
                              className="flex h-[1.35rem] flex-nowrap items-center justify-between gap-1.5 overflow-hidden whitespace-nowrap"
                              title={ttfbCapHint}
                            >
                              <span className="shrink-0 text-muted-foreground" title="首响应头耗时（TTFB）">TTFB</span>
                              <span className="shrink-0 text-foreground">
                                <strong>{formatCappedLatency(activeAttSummary.latency.ttfb_p50_ms, latencyCapMs)}</strong>
                                /{formatCappedLatency(activeAttSummary.latency.ttfb_p95_ms, latencyCapMs)}
                                <span className="ml-1 text-[10.5px] text-muted-foreground">
                                  （均值 {formatDurationMs(activeAttSummary.latency.ttfb_avg_ms)}）
                                </span>
                              </span>
                            </div>
                            <div
                              className="flex h-[1.35rem] flex-nowrap items-center justify-between gap-1.5 overflow-hidden whitespace-nowrap"
                              title={ttftCapHint}
                            >
                              <span className="shrink-0 text-muted-foreground" title="首内容耗时（TTFT）">TTFT</span>
                              <span className="shrink-0 text-foreground">
                                <strong>{formatCappedLatency(activeAttSummary.latency.ttft_p50_ms, latencyCapMs)}</strong>
                                /{formatCappedLatency(activeAttSummary.latency.ttft_p95_ms, latencyCapMs)}
                                <span className="ml-1 text-[10.5px] text-muted-foreground">
                                  （均值 {formatDurationMs(activeAttSummary.latency.ttft_avg_ms)}）
                                </span>
                              </span>
                            </div>
                            <div
                              className="flex h-[1.35rem] flex-nowrap items-center justify-between gap-1.5 overflow-hidden whitespace-nowrap"
                              title={attDurCapHint}
                            >
                              <span className="shrink-0 text-muted-foreground">总耗时</span>
                              <span className="shrink-0 text-foreground">
                                <strong>{formatCappedLatency(activeAttSummary.latency.duration_p50_ms, latencyCapMs)}</strong>
                                /{formatCappedLatency(activeAttSummary.latency.duration_p95_ms, latencyCapMs)}
                                <span className="ml-1 text-[10.5px] text-muted-foreground">
                                  （均值 {formatDurationMs(activeAttSummary.latency.duration_avg_ms)}）
                                </span>
                              </span>
                            </div>
                          </>
                        )}
                      </div>
                      <div className="mono-num tabular-nums flex h-[1.25rem] flex-nowrap items-center justify-between gap-1 overflow-hidden border-t border-border pt-2 whitespace-nowrap text-[11px] text-muted-foreground">
                        <span className="inline-flex shrink-0 items-center gap-1">
                          <Gauge size={12} aria-hidden />
                          有效流式速率
                          {effectiveScope === "request" && (
                            <span className="text-[10px] opacity-75">（全局）</span>
                          )}
                        </span>
                        <strong className="shrink-0 text-foreground">
                          {formatTokensPerSec(activeAttSummary.tokens_per_sec) ?? "—"}
                        </strong>
                      </div>
                    </div>
                  );
                })()}
              </div>
            </div>

            {/* 板块 2：交互式趋势总览图表 */}
            <Panel
              title="趋势总览"
              description="拖拽框选缩放，点击时间点查看明细。"
              actions={
                <div className="flex flex-wrap items-center gap-2">
                  {chartMode === "tokens" && availableGroups.length > 1 && (
                    <FilterSelect
                      ariaLabel="趋势图表统计口径"
                      compact
                      searchable={false}
                      minPopoverWidth={160}
                      className="w-[10rem]"
                      value={activeSemantics}
                      options={availableGroups.map((g) => ({
                        value: g.semantics,
                        label: usageSemanticsLabels[g.semantics] ?? g.semantics,
                      }))}
                      onChange={setSelectedSemantics}
                    />
                  )}

                  {(chartMode === "requests" || chartMode === "tokens") && (
                    <div className="view-switcher" role="group" aria-label="图表拆解方式">
                      <button
                        type="button"
                        data-active={effectiveBreakdownView === "standard"}
                        aria-pressed={effectiveBreakdownView === "standard"}
                        onClick={() => setChartBreakdownView("standard")}
                      >
                        {chartMode === "requests" ? "按结果" : "按构成"}
                      </button>
                      <button
                        type="button"
                        disabled={!hasBreakdownSeries}
                        data-active={effectiveBreakdownView === "dimension"}
                        aria-pressed={effectiveBreakdownView === "dimension"}
                        title={
                          hasBreakdownSeries
                            ? `按当前排行维度「${currentDimLabel}」Top 5 + 其他拆解堆叠趋势`
                            : "当前时段或维度暂无可拆解的排行序列数据"
                        }
                        onClick={() => setChartBreakdownView("dimension")}
                      >
                        按「{currentDimLabel}」拆解
                      </button>
                    </div>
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
                latencyCapMs={latencyCapMs}
                tzMode={activeDataTzMode}
                mode={chartMode}
                breakdownView={effectiveBreakdownView}
                breakdownSeries={breakdownSeries}
                effectiveScope={effectiveScope}
                semantics={activeSemantics}
                dimensionMaps={dimensionMaps}
                hoveredIdx={hoveredBucketIdx}
                onHoverChange={setHoveredBucketIdx}
                onZoomRange={handleZoomRange}
                onSelectBucket={(point, preferredView) => {
                  drillDownToObservations({
                    since: point.start,
                    until: point.end,
                    view: preferredView,
                  });
                }}
                hasActiveFilters={activeFilterCount > 0}
                onResetFilters={resetFilters}
              />
            </Panel>

            {/* 板块 3：多维用量与性能排行 */}
            <Panel
              title={
                <span className="inline-flex items-center gap-1.5">
                  多维用量与性能排行
                  <HelpTip text="按所选维度统计 Top 20；点击对象名称可在本页聚焦筛选，点击「查看明细」查看原始记录。" />
                </span>
              }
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
                dimension={activeBreakdownDimension}
                scope={data.breakdown.scope}
                items={data.breakdown.items}
                latencyCapMs={latencyCapMs}
                activeSemantics={activeSemantics}
                focusedKey={appliedFilters[dimensionToFilterKey[activeBreakdownDimension]]}
                keyMap={keyMap}
                upstreamMap={upstreamMap}
                credentialMap={credentialMap}
                profileMap={profileMap}
                hasActiveFilters={activeFilterCount > 0}
                onResetFilters={resetFilters}
                onToggleFocus={(item) => toggleFocusDimensionItem(activeBreakdownDimension, item.key)}
                onDrillDown={(item) => {
                  if (!item.key) return;
                  const preferAttemptView = data.breakdown.scope === "attempt";
                  if (activeBreakdownDimension === "upstream") {
                    drillDownToObservations({ view: "attempt", upstream_id: item.key });
                  } else if (activeBreakdownDimension === "credential") {
                    drillDownToObservations({ view: "attempt", credential_id: item.key });
                  } else if (activeBreakdownDimension === "wire_model") {
                    drillDownToObservations({ view: "attempt", wire_model: item.key });
                  } else if (activeBreakdownDimension === "caller") {
                    drillDownToObservations({ view: preferAttemptView ? "attempt" : "request", caller_id: item.key });
                  } else if (activeBreakdownDimension === "model") {
                    drillDownToObservations({ view: "request", model: item.key });
                  } else if (activeBreakdownDimension === "request_profile") {
                    drillDownToObservations({ view: "request", request_profile_id: item.key });
                  } else if (activeBreakdownDimension === "operation") {
                    drillDownToObservations({ view: "request", operation: item.key });
                  } else if (activeBreakdownDimension === "reasoning_effort") {
                    drillDownToObservations({ view: preferAttemptView ? "attempt" : "request", reasoning_effort: item.key });
                  } else {
                    drillDownToObservations({ view: preferAttemptView ? "attempt" : "request" });
                  }
                }}
              />
            </Panel>

            {/* 板块 4：故障与重试归因（不受悬停影响） */}
            <Panel
              title="故障与重试归因"
              description="统计重试效果与错误分布，点击错误项可查看失败明细。"
              actions={
                <Badge tone={data.errors.total > 0 ? "danger" : "good"} dot={false} className="mono-num">
                  错误事件 {formatCount(data.errors.total)}
                </Badge>
              }
            >
              <div className="grid grid-cols-1 gap-4 p-4 lg:grid-cols-12">
                {/* 左侧 5 列：重试指标 + 四类错误分布 */}
                <div className="flex min-w-0 flex-col gap-3.5 lg:col-span-5">
                  <div className="grid grid-cols-3 gap-2">
                    <MetricCard
                      size="compact"
                      label={effectiveScope === "attempt" ? "一次成功率（全局）" : "一次成功率"}
                      tone="good"
                      value={formatPct(fullReqSummary.first_try_ok, fullReqSummary.total - fullReqSummary.canceled)}
                    />
                    <MetricCard
                      size="compact"
                      label={effectiveScope === "attempt" ? "重试触发率（全局）" : "重试触发率"}
                      value={formatPct(fullReqSummary.retried_requests, fullReqSummary.total)}
                    />
                    <MetricCard
                      size="compact"
                      label={effectiveScope === "attempt" ? "重试恢复率（全局）" : "重试恢复率"}
                      value={
                        fullReqSummary.retried_requests > 0
                          ? formatPct(fullReqSummary.retry_recovered, fullReqSummary.retried_requests)
                          : "—"
                      }
                    />
                  </div>

                  <div className="grid gap-1.5">
                    <div className="text-xs font-medium text-muted-foreground">四类错误分布</div>
                    <div className="grid grid-cols-2 gap-2 sm:grid-cols-4 lg:grid-cols-2">
                      {(["gateway", "upstream", "transport", "policy"] as AnalyticsErrorKind[]).map((kind) => {
                        const count = data.errors.by_kind[kind] ?? 0;
                        const meta = errorKindMeta[kind];
                        return (
                          <div
                            key={kind}
                            className="flex items-center justify-between rounded-[7px] border border-border bg-card px-3 py-2 text-xs"
                          >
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
                  </div>
                </div>

                {/* 右侧 7 列：错误原因 Top N */}
                <div className="min-w-0 lg:col-span-7">
                  {data.errors.items.length === 0 ? (
                    <div className="flex h-full min-h-28 flex-col items-center justify-center gap-2 rounded-[8px] border border-border bg-muted/20 px-4 py-6 text-center text-xs text-muted-foreground">
                      <span>当前筛选时段内暂无错误归因记录</span>
                      {activeFilterCount > 0 && (
                        <Button variant="outline" className="!min-h-7 !px-2.5 !py-0.5 !text-xs" onClick={resetFilters}>
                          <RotateCcw size={12} />清空筛选
                        </Button>
                      )}
                    </div>
                  ) : (
                    <div className="grid gap-1.5">
                      {(() => {
                        const maxErr = Math.max(1, ...data.errors.items.map((x) => x.count));
                        return data.errors.items.slice(0, 12).map((err, idx) => {
                          const meta = resolveErrorKindMeta(err.kind);
                          const pct = Math.max(3, Math.round((err.count / maxErr) * 100));
                          const upName = err.upstream_id
                            ? (upstreamMap.get(err.upstream_id) ? nameOf(upstreamMap.get(err.upstream_id)!) : `上游 #${err.upstream_id}`)
                            : undefined;
                          return (
                            <button
                              key={`${err.kind}:${err.code}:${err.upstream_id ?? ""}:${err.model ?? ""}:${idx}`}
                              type="button"
                              className="group relative flex w-full items-center justify-between gap-2 overflow-hidden rounded-[7px] border border-border bg-card px-3 py-2 text-left text-xs transition-colors hover:border-[var(--border-strong)] hover:bg-muted/40"
                              title="点击查看对应失败明细"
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
              </div>
            </Panel>
          </div>
        )}
      </div>
    </>
  );
}

/* ============================================================================
 * 响应式交互 SVG 趋势图
 * 支持：口径自适应、Top 5 维度拆解、单指标延迟区间柱/密度自适应带、
 *       流式速率子视图、缓存命中率副轴折线、可点击图例显隐、
 *       Portal Tooltip、拖拽刷选缩放与键盘导航
 * ============================================================================ */

interface LatencyBucketStat {
  p50: number;
  p95: number;
  avg?: number;
  samples: number;
  isSingle: boolean;
}

function getAnalyticsLatencyStat(
  pt: AnalyticsSeriesPoint,
  metric: Exclude<LatencySubMetric, "tps">,
): LatencyBucketStat | null {
  let rawP50: number | undefined;
  let rawP95: number | undefined;
  let rawAvg: number | undefined;
  let samples: number;

  if (metric === "req_duration") {
    rawP50 = finiteNonNegative(pt.requests.duration.p50_ms);
    rawP95 = finiteNonNegative(pt.requests.duration.p95_ms);
    rawAvg = finiteNonNegative(pt.requests.duration.avg_ms);
    samples = pt.requests.duration.samples;
  } else if (metric === "ttfb") {
    rawP50 = finiteNonNegative(pt.attempts.latency.ttfb_p50_ms);
    rawP95 = finiteNonNegative(pt.attempts.latency.ttfb_p95_ms);
    rawAvg = finiteNonNegative(pt.attempts.latency.ttfb_avg_ms);
    samples = pt.attempts.latency.ttfb_samples;
  } else if (metric === "ttft") {
    rawP50 = finiteNonNegative(pt.attempts.latency.ttft_p50_ms);
    rawP95 = finiteNonNegative(pt.attempts.latency.ttft_p95_ms);
    rawAvg = finiteNonNegative(pt.attempts.latency.ttft_avg_ms);
    samples = pt.attempts.latency.ttft_samples;
  } else {
    rawP50 = finiteNonNegative(pt.attempts.latency.duration_p50_ms);
    rawP95 = finiteNonNegative(pt.attempts.latency.duration_p95_ms);
    rawAvg = finiteNonNegative(pt.attempts.latency.duration_avg_ms);
    samples = pt.attempts.latency.duration_samples;
  }

  if (samples <= 0 || (rawP50 == null && rawAvg == null)) return null;
  const p50 = rawP50 ?? rawAvg!;
  const p95 = Math.max(rawP95 ?? p50, p50);
  const isSingle = samples === 1 || (p50 === p95 && (rawAvg == null || Math.abs(rawAvg - p50) < 0.5));
  return { p50, p95, avg: rawAvg, samples, isSingle };
}

interface LegendItem {
  key: string;
  label: string;
  color: string;
  kind?: "swatch" | "range" | "line" | "dashed" | "diamond" | "dot";
}

interface BrushState {
  pointerId: number;
  startClientX: number;
  startIdx: number;
  currentIdx: number;
  isDragging: boolean;
}

function TrendChart({
  series,
  seriesStep,
  latencyCapMs = DEFAULT_LATENCY_CAP_MS,
  tzMode,
  mode,
  breakdownView,
  breakdownSeries,
  effectiveScope,
  semantics,
  dimensionMaps,
  hoveredIdx,
  onHoverChange,
  onZoomRange,
  onSelectBucket,
  hasActiveFilters,
  onResetFilters,
}: {
  series: AnalyticsSeriesPoint[];
  seriesStep: string;
  latencyCapMs?: number;
  tzMode: TzMode;
  mode: ChartMode;
  breakdownView: ChartBreakdownView;
  breakdownSeries?: AnalyticsBreakdownSeries;
  effectiveScope: EffectiveScope;
  semantics: string;
  dimensionMaps: DimensionMaps;
  hoveredIdx: number | null;
  onHoverChange: (idx: number | null) => void;
  onZoomRange: (startIso: string, endIso: string) => void;
  onSelectBucket: (point: AnalyticsSeriesPoint, preferredView?: "request" | "attempt") => void;
  hasActiveFilters: boolean;
  onResetFilters: () => void;
}) {
  const { anchor: tooltipAnchor, show: showTooltip, hide: hideTooltip } = usePortalTooltip();
  const plotContainerRef = useRef<HTMLDivElement>(null);
  const svgRef = useRef<SVGSVGElement>(null);
  const hitRefs = useRef<(SVGRectElement | null)[]>([]);
  const suppressClickRef = useRef(false);
  const brushRef = useRef<BrushState | null>(null);

  const [containerWidth, setContainerWidth] = useState<number>(920);
  const [selectedLatencyMetric, setSelectedLatencyMetric] = useState<LatencySubMetric | null>(null);
  const [hiddenKeys, setHiddenKeys] = useState<Set<string>>(() => new Set());
  const [focusedBucketIdx, setFocusedBucketIdx] = useState<number>(0);
  const [brush, setBrush] = useState<BrushState | null>(null);
  brushRef.current = brush;

  const n = series.length;
  const hasSeries = n > 0;

  // Measure actual plot container width via ResizeObserver so SVG renders at 1:1 CSS pixels
  useEffect(() => {
    const el = plotContainerRef.current;
    if (!el) return;
    const updateWidth = (rawW: number) => {
      if (!Number.isFinite(rawW) || rawW <= 0) return;
      const next = Math.max(260, Math.round(rawW));
      setContainerWidth((prev) => (prev === next ? prev : next));
    };
    updateWidth(el.getBoundingClientRect().width);
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver((entries) => {
      for (const entry of entries) {
        updateWidth(entry.contentRect?.width ?? el.getBoundingClientRect().width);
      }
    });
    observer.observe(el);
    return () => observer.disconnect();
  }, [hasSeries]);

  // Reset latency manual override when effectiveScope changes
  useEffect(() => {
    setSelectedLatencyMetric(null);
  }, [effectiveScope]);

  // Reset hidden legend toggles when switching views / dimensions / sub-metrics
  const breakdownDimKey = breakdownSeries?.dimension ?? "";
  useEffect(() => {
    setHiddenKeys(new Set());
  }, [mode, breakdownView, effectiveScope, breakdownDimKey, selectedLatencyMetric]);

  // Hide tooltip when hover clears externally or series changes
  useEffect(() => {
    if (hoveredIdx == null) {
      hideTooltip();
    }
  }, [hoveredIdx, hideTooltip]);

  useEffect(() => {
    setFocusedBucketIdx((cur) => (n > 0 ? Math.min(cur, n - 1) : 0));
    setBrush(null);
  }, [n]);

  // Available latency metrics order based on effectiveScope
  const latencyMetricChoices = useMemo<LatencySubMetric[]>(
    () =>
      effectiveScope === "request"
        ? ["req_duration", "ttfb", "ttft", "tps"]
        : ["ttfb", "ttft", "duration", "tps"],
    [effectiveScope],
  );

  const latencySampleFlags = useMemo<Record<LatencySubMetric, boolean>>(
    () => ({
      req_duration: series.some((pt) => getAnalyticsLatencyStat(pt, "req_duration") != null),
      ttfb: series.some((pt) => getAnalyticsLatencyStat(pt, "ttfb") != null),
      ttft: series.some((pt) => getAnalyticsLatencyStat(pt, "ttft") != null),
      duration: series.some((pt) => getAnalyticsLatencyStat(pt, "duration") != null),
      tps: series.some((pt) => finitePositive(pt.attempts.tokens_per_sec) != null),
    }),
    [series],
  );

  const activeLatencyMetric: LatencySubMetric = useMemo(() => {
    if (selectedLatencyMetric && latencyMetricChoices.includes(selectedLatencyMetric)) {
      return selectedLatencyMetric;
    }
    for (const candidate of latencyMetricChoices) {
      if (latencySampleFlags[candidate]) return candidate;
    }
    return latencyMetricChoices[0];
  }, [selectedLatencyMetric, latencyMetricChoices, latencySampleFlags]);

  const activeLatencyMeta = LATENCY_METRIC_META[activeLatencyMetric];

  // Prepare mode-specific series rows
  const isDimensionStacked = (mode === "requests" || mode === "tokens") && breakdownView === "dimension" && Boolean(breakdownSeries);

  const breakdownKeysMeta = useMemo(() => {
    if (!breakdownSeries) return [];
    const entries: { key: string; label: string; color: string }[] = breakdownSeries.top_keys.map((k, i) => ({
      key: k,
      label: resolveDimensionPlainLabel(breakdownSeries.dimension, k, dimensionMaps),
      color: BREAKDOWN_TOP_COLORS[i % BREAKDOWN_TOP_COLORS.length],
    }));
    if (breakdownSeries.has_other) {
      entries.push({
        key: "__other__",
        label: "其他",
        color: BREAKDOWN_OTHER_COLOR,
      });
    }
    return entries;
  }, [breakdownSeries, dimensionMaps]);

  const breakdownStackedRows = useMemo(() => {
    if (!isDimensionStacked || !breakdownSeries) return [];
    return breakdownSeries.points.map((bpt) => {
      const lookup = new Map<string, AnalyticsBreakdownSeriesBucket>();
      for (const item of bpt.items) {
        lookup.set(item.key, item);
      }
      if (bpt.other) {
        lookup.set(bpt.other.key || "__other__", bpt.other);
      }
      const values: Record<string, number> = {};
      for (const entry of breakdownKeysMeta) {
        const bucket = lookup.get(entry.key);
        if (!bucket) {
          values[entry.key] = 0;
          continue;
        }
        if (mode === "requests") {
          values[entry.key] = bucket.count;
        } else {
          const groups = bucket.groups ?? [];
          const matched = semantics ? groups.find((g) => g.semantics === semantics) : groups[0];
          values[entry.key] = parseSemanticGroup(matched)?.total ?? 0;
        }
      }
      return values;
    });
  }, [isDimensionStacked, breakdownSeries, breakdownKeysMeta, mode, semantics]);

  // Standard requests rows (request-scope 3-seg vs attempt-scope 5-seg)
  const useRequestScopeBars = effectiveScope === "request";
  const requestStandardRows = useMemo(() => {
    if (useRequestScopeBars) {
      return series.map((pt) => ({
        ok: pt.requests.ok,
        failed: pt.requests.failed,
        canceled: pt.requests.canceled,
        total: pt.requests.ok + pt.requests.failed + pt.requests.canceled,
      }));
    }
    return series.map((pt) => {
      const o = pt.attempts.outcomes;
      return {
        s2xx: o.success_2xx,
        rl429: o.rate_limited_429,
        c4xx: o.client_4xx,
        s5xx: o.server_or_transport,
        canceled: o.canceled,
        total: o.success_2xx + o.rate_limited_429 + o.client_4xx + o.server_or_transport + o.canceled,
      };
    });
  }, [series, useRequestScopeBars]);

  // Standard tokens rows + per-bucket cache hit rate %
  const tokenStandardRows = useMemo(() => {
    return series.map((pt) => {
      const groups = selectScopedGroups(pt.requests.groups, pt.attempts.groups, effectiveScope);
      const matched = semantics ? groups.find((g) => g.semantics === semantics) : groups[0];
      const parsed = parseSemanticGroup(matched);
      if (!parsed) {
        return {
          freshInput: 0,
          cacheRead: 0,
          output: 0,
          reasoning: 0,
          totalInput: 0,
          totalOutput: 0,
          total: 0,
          cachePct: undefined as number | undefined,
        };
      }
      const nonReasonOut = Math.max(0, parsed.output - parsed.reasoning);
      const total = parsed.freshInput + parsed.cacheRead + nonReasonOut + parsed.reasoning;
      const cachePct = parsed.totalInput > 0 ? Math.min(100, (parsed.cacheRead / parsed.totalInput) * 100) : undefined;
      return {
        freshInput: parsed.freshInput,
        cacheRead: parsed.cacheRead,
        output: nonReasonOut,
        reasoning: parsed.reasoning,
        totalInput: parsed.totalInput,
        totalOutput: parsed.output,
        total,
        cachePct,
      };
    });
  }, [series, effectiveScope, semantics]);

  const hasAnyCache = useMemo(
    () => tokenStandardRows.some((r) => r.cacheRead > 0),
    [tokenStandardRows],
  );
  const showCacheOverlay = mode === "tokens" && !isDimensionStacked && hasAnyCache && !hiddenKeys.has("cachePct");

  // Latency / TPS rows
  const latencyStats = useMemo<(LatencyBucketStat | null)[]>(() => {
    if (mode !== "latency" || activeLatencyMetric === "tps") return [];
    return series.map((pt) => getAnalyticsLatencyStat(pt, activeLatencyMetric));
  }, [series, mode, activeLatencyMetric]);

  const tpsValues = useMemo<(number | undefined)[]>(() => {
    if (mode !== "latency" || activeLatencyMetric !== "tps") return [];
    return series.map((pt) => finitePositive(pt.attempts.tokens_per_sec));
  }, [series, mode, activeLatencyMetric]);

  // SVG Geometry derived from measured container width (stepX = true CSS px per bucket)
  const W = Math.max(260, Math.round(containerWidth));
  const H = 272;
  const PAD = {
    top: 20,
    right: showCacheOverlay ? 44 : 20,
    bottom: 34,
    left: mode === "latency" ? 64 : 54,
  };
  const plotW = Math.max(120, W - PAD.left - PAD.right);
  const plotH = H - PAD.top - PAD.bottom;
  const yZero = PAD.top + plotH;
  const stepX = plotW / Math.max(1, n);
  const barW = Math.max(2.5, Math.min(26, stepX * 0.64));
  const standardBoxW = Math.max(8, Math.min(20, stepX * 0.52));
  const standardCapW = Math.min(12, standardBoxW * 0.72);
  const compactBoxW = Math.max(3.5, Math.min(10, stepX * 0.62));

  const latencyRenderMode: LatencyRenderMode =
    stepX >= 14 ? "standard" : stepX >= 6 ? "compact" : "band";
  const highDensityTps = stepX < 10;

  // Legend items per active view
  const legendItems = useMemo<LegendItem[]>(() => {
    if (isDimensionStacked) {
      return breakdownKeysMeta.map((e) => ({
        key: e.key,
        label: e.label,
        color: e.color,
        kind: "swatch",
      }));
    }
    if (mode === "requests") {
      if (useRequestScopeBars) {
        return [
          { key: "ok", label: "成功", color: "var(--good-fg)", kind: "swatch" },
          { key: "failed", label: "失败", color: "var(--danger-fg)", kind: "swatch" },
          { key: "canceled", label: "取消", color: "var(--muted-fg)", kind: "swatch" },
        ];
      }
      return [
        { key: "s2xx", label: "2xx 正常", color: "var(--good-fg)", kind: "swatch" },
        { key: "rl429", label: "429 限流", color: "var(--warn-fg)", kind: "swatch" },
        { key: "c4xx", label: "其他 4xx", color: "var(--runtime-4xx)", kind: "swatch" },
        { key: "s5xx", label: "5xx/传输", color: "var(--danger-fg)", kind: "swatch" },
        { key: "canceled", label: "取消", color: "var(--muted-fg)", kind: "swatch" },
      ];
    }
    if (mode === "tokens") {
      const base: LegendItem[] = [
        { key: "freshInput", label: "新增输入", color: "var(--runtime-ttft)", kind: "swatch" },
        { key: "cacheRead", label: "缓存命中", color: "var(--good-fg)", kind: "swatch" },
        { key: "output", label: "常规输出", color: "var(--runtime-duration)", kind: "swatch" },
        { key: "reasoning", label: "思考输出", color: "var(--analytics-rose)", kind: "swatch" },
      ];
      if (hasAnyCache) {
        base.push({ key: "cachePct", label: "缓存命中率 %", color: "var(--analytics-cache)", kind: "dashed" });
      }
      return base;
    }
    if (activeLatencyMetric === "tps") {
      return [{ key: "tps", label: "有效流式速率（tok/s）", color: "#0ea5e9", kind: "line" }];
    }
    return [
      { key: "range", label: "P50–P95 区间", color: activeLatencyMeta.color, kind: "range" },
      { key: "p50", label: "P50 中位", color: activeLatencyMeta.color, kind: "line" },
      {
        key: "avg",
        label: "精确均值",
        color: "var(--foreground)",
        kind: latencyRenderMode === "band" ? "dashed" : latencyRenderMode === "compact" ? "dot" : "diamond",
      },
    ];
  }, [
    isDimensionStacked, breakdownKeysMeta, mode, useRequestScopeBars,
    hasAnyCache, activeLatencyMetric, activeLatencyMeta.color, latencyRenderMode,
  ]);

  const toggleLegendKey = useCallback((key: string) => {
    setHiddenKeys((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  }, []);

  // Build visible stacked segments per bucket (for requests, tokens, and dimension breakdown)
  const stackedSeriesPerBucket = useMemo(() => {
    if (mode === "latency") return [];
    if (isDimensionStacked) {
      return breakdownStackedRows.map((row) => {
        const segs: { key: string; count: number; color: string }[] = [];
        for (const entry of breakdownKeysMeta) {
          if (hiddenKeys.has(entry.key)) continue;
          const val = row[entry.key] ?? 0;
          if (val > 0) segs.push({ key: entry.key, count: val, color: entry.color });
        }
        const total = segs.reduce((acc, s) => acc + s.count, 0);
        return { segs, total };
      });
    }
    if (mode === "requests") {
      if (useRequestScopeBars) {
        return requestStandardRows.map((row) => {
          const r = row as { ok: number; failed: number; canceled: number };
          const candidates = [
            { key: "ok", count: r.ok, color: "var(--good-fg)" },
            { key: "canceled", count: r.canceled, color: "var(--muted-fg)" },
            { key: "failed", count: r.failed, color: "var(--danger-fg)" },
          ];
          const segs = candidates.filter((c) => !hiddenKeys.has(c.key) && c.count > 0);
          const total = segs.reduce((acc, s) => acc + s.count, 0);
          return { segs, total };
        });
      }
      return requestStandardRows.map((row) => {
        const r = row as { s2xx: number; rl429: number; c4xx: number; s5xx: number; canceled: number };
        const candidates = [
          { key: "s2xx", count: r.s2xx, color: "var(--good-fg)" },
          { key: "canceled", count: r.canceled, color: "var(--muted-fg)" },
          { key: "c4xx", count: r.c4xx, color: "var(--runtime-4xx)" },
          { key: "rl429", count: r.rl429, color: "var(--warn-fg)" },
          { key: "s5xx", count: r.s5xx, color: "var(--danger-fg)" },
        ];
        const segs = candidates.filter((c) => !hiddenKeys.has(c.key) && c.count > 0);
        const total = segs.reduce((acc, s) => acc + s.count, 0);
        return { segs, total };
      });
    }
    // tokens standard
    return tokenStandardRows.map((row) => {
      const candidates = [
        { key: "freshInput", count: row.freshInput, color: "var(--runtime-ttft)" },
        { key: "cacheRead", count: row.cacheRead, color: "var(--good-fg)" },
        { key: "output", count: row.output, color: "var(--runtime-duration)" },
        { key: "reasoning", count: row.reasoning, color: "var(--analytics-rose)" },
      ];
      const segs = candidates.filter((c) => !hiddenKeys.has(c.key) && c.count > 0);
      const total = segs.reduce((acc, s) => acc + s.count, 0);
      return { segs, total };
    });
  }, [
    mode, isDimensionStacked, breakdownStackedRows, breakdownKeysMeta,
    hiddenKeys, useRequestScopeBars, requestStandardRows, tokenStandardRows,
  ]);

  const showLatencyRange = !hiddenKeys.has("range");
  const showLatencyP50 = !hiddenKeys.has("p50");
  const showLatencyAvg = !hiddenKeys.has("avg");
  const showTpsLine = !hiddenKeys.has("tps");

  // Compute dynamic Y-axis max based on ONLY currently visible series
  const rawMax = useMemo(() => {
    if (mode !== "latency") {
      return Math.max(0, ...stackedSeriesPerBucket.map((b) => b.total));
    }
    if (activeLatencyMetric === "tps") {
      if (!showTpsLine) return 0;
      return Math.max(0, ...tpsValues.filter((v): v is number => v != null));
    }
    let m = 0;
    for (const stat of latencyStats) {
      if (!stat) continue;
      if (showLatencyRange && stat.p95 > m) m = stat.p95;
      if ((showLatencyRange || showLatencyP50) && stat.p50 > m) m = stat.p50;
      if (showLatencyAvg && stat.avg != null && stat.avg > m) m = stat.avg;
    }
    return m;
  }, [
    mode, stackedSeriesPerBucket, activeLatencyMetric, showTpsLine,
    tpsValues, latencyStats, showLatencyRange, showLatencyP50, showLatencyAvg,
  ]);

  const { yMax, yTicks } = useMemo(() => {
    if (mode === "latency") {
      if (activeLatencyMetric === "tps") {
        const maxVal = niceAxisMax(rawMax, 10);
        return {
          yMax: maxVal,
          yTicks: [0, 0.25, 0.5, 0.75, 1].map((ratio) => ratio * maxVal),
        };
      }
      const axis = computeLatencyAxis(rawMax);
      return { yMax: axis.yMax, yTicks: axis.ticks };
    }
    const axis = computeCountAxis(rawMax);
    return { yMax: axis.yMax, yTicks: axis.ticks };
  }, [mode, activeLatencyMetric, rawMax]);

  const hasCappedVisibleLatency = useMemo(() => {
    if (mode !== "latency" || activeLatencyMetric === "tps" || latencyCapMs <= 0) return false;
    return latencyStats.some((stat) => {
      if (!stat) return false;
      if (showLatencyRange && isLatencyCapped(stat.p95, latencyCapMs)) return true;
      if ((showLatencyRange || showLatencyP50) && isLatencyCapped(stat.p50, latencyCapMs)) return true;
      return false;
    });
  }, [mode, activeLatencyMetric, latencyCapMs, latencyStats, showLatencyRange, showLatencyP50]);

  const allSeriesHidden =
    legendItems.length > 0 &&
    legendItems.every((item) => hiddenKeys.has(item.key));

  const toY = (val: number) => PAD.top + plotH - (Math.max(0, val) / yMax) * plotH;
  const toPctY = (pct: number) => PAD.top + plotH - (Math.max(0, Math.min(100, pct)) / 100) * plotH;
  const centerX = (idx: number) => PAD.left + idx * stepX + stepX / 2;

  // Dynamically choose clean x-axis tick count based on measured plot width
  const maxXTicks = Math.max(4, Math.min(10, Math.floor(plotW / 105)));
  const xTickIndices = useMemo(() => {
    if (n === 0) return [];
    const xTickStep = Math.max(1, Math.ceil(n / maxXTicks));
    const indices: number[] = [];
    for (let i = 0; i < n; i += xTickStep) indices.push(i);
    if (
      indices[indices.length - 1] !== n - 1 &&
      n > 1 &&
      n - 1 - indices[indices.length - 1] >= Math.floor(xTickStep / 2)
    ) {
      indices.push(n - 1);
    }
    return indices;
  }, [n, maxXTicks]);

  function buildPolylinePath(values: (number | undefined)[], yMapper: (v: number) => number): string {
    let d = "";
    let penDown = false;
    for (let i = 0; i < values.length; i++) {
      const v = values[i];
      if (v == null || !Number.isFinite(v)) {
        penDown = false;
        continue;
      }
      const x = centerX(i).toFixed(1);
      const y = yMapper(v).toFixed(1);
      d += penDown ? ` L${x},${y}` : ` M${x},${y}`;
      penDown = true;
    }
    return d;
  }

  // Contiguous non-null index runs (used for high-density latency bands and TPS area fills)
  function collectContiguousRuns<T>(items: (T | null | undefined)[]): [number, number][] {
    const runs: [number, number][] = [];
    let start = -1;
    for (let i = 0; i < items.length; i++) {
      if (items[i] != null) {
        if (start < 0) start = i;
      } else if (start >= 0) {
        runs.push([start, i - 1]);
        start = -1;
      }
    }
    if (start >= 0) runs.push([start, items.length - 1]);
    return runs;
  }

  // Determine preferred view when drilling down from a bucket click
  const resolveDrillDownView = useCallback((): "request" | "attempt" | undefined => {
    if (mode === "latency") {
      return activeLatencyMetric === "req_duration" ? "request" : "attempt";
    }
    if (isDimensionStacked && breakdownSeries) {
      return breakdownSeries.scope === "attempt"
        ? "attempt"
        : breakdownSeries.scope === "request"
          ? "request"
          : undefined;
    }
    if (effectiveScope === "request") return "request";
    if (effectiveScope === "attempt") return "attempt";
    return undefined;
  }, [mode, activeLatencyMetric, isDimensionStacked, breakdownSeries, effectiveScope]);

  // Build focused lightweight Portal Tooltip content for a given bucket index
  const buildBucketTooltipContent = useCallback(
    (idx: number): ReactNode => {
      const pt = series[idx];
      if (!pt) return null;
      const rangeHeader = (
        <div className="mono-num mb-1.5 flex items-center justify-between gap-3 whitespace-nowrap border-b border-border pb-1 text-[11px]">
          <strong className="font-semibold text-foreground">{formatBucketRange(pt.start, pt.end, tzMode)}</strong>
        </div>
      );

      if (isDimensionStacked && breakdownSeries) {
        const row = breakdownStackedRows[idx] ?? {};
        const visibleItems = breakdownKeysMeta
          .filter((entry) => !hiddenKeys.has(entry.key))
          .map((entry) => ({ ...entry, val: row[entry.key] ?? 0 }))
          .sort((a, b) => b.val - a.val);
        const total = visibleItems.reduce((acc, x) => acc + x.val, 0);
        const fmtVal = (v: number) => (mode === "tokens" ? formatCompactNumber(v) : formatCount(v));
        return (
          <div className="mono-num min-w-[15.5rem] max-w-[min(calc(100vw-24px),21rem)] text-[11.5px]">
            {rangeHeader}
            <div className="mb-1 flex items-center justify-between gap-3">
              <span className="text-muted-foreground">
                {mode === "tokens" ? "可见 Token 合计" : breakdownSeries.scope === "attempt" ? "可见尝试合计" : "可见请求合计"}
              </span>
              <strong className="text-foreground">{fmtVal(total)}</strong>
            </div>
            {total === 0 ? (
              <div className="text-muted-foreground">该时段无可见维度记录</div>
            ) : (
              <div className="grid gap-0.5">
                {visibleItems.map((item) => (
                  <div
                    key={item.key}
                    className={
                      "flex items-center justify-between gap-3 " +
                      (item.val > 0 ? "text-foreground" : "text-muted-foreground/55")
                    }
                  >
                    <span className="inline-flex min-w-0 items-center gap-1.5">
                      <span
                        aria-hidden
                        className="inline-block size-2 shrink-0 rounded-[2px]"
                        style={{ background: item.color, opacity: item.val > 0 ? 1 : 0.35 }}
                      />
                      <span className="truncate">{item.label}</span>
                    </span>
                    <span className="shrink-0">
                      {fmtVal(item.val)}
                      {item.val > 0 && (
                        <span className="ml-1 text-[10.5px] text-muted-foreground">
                          ({formatSharePct(item.val, total)})
                        </span>
                      )}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>
        );
      }

      if (mode === "requests") {
        if (useRequestScopeBars) {
          const r = pt.requests;
          return (
            <div className="mono-num min-w-[14.5rem] max-w-[min(calc(100vw-24px),20rem)] text-[11.5px]">
              {rangeHeader}
              <div className="grid gap-0.5">
                <div className="flex justify-between gap-3">
                  <span className="text-muted-foreground">请求总量</span>
                  <strong className="text-foreground">{formatCount(r.total)}</strong>
                </div>
                <div className="flex justify-between gap-3">
                  <span style={{ color: "var(--good-fg)" }}>成功</span>
                  <span>{formatCount(r.ok)}</span>
                </div>
                <div className="flex justify-between gap-3">
                  <span style={{ color: r.failed > 0 ? "var(--danger-fg)" : "var(--muted-fg)" }}>失败</span>
                  <span>{formatCount(r.failed)}</span>
                </div>
                <div className="flex justify-between gap-3">
                  <span className="text-muted-foreground">取消</span>
                  <span>{formatCount(r.canceled)}</span>
                </div>
                <div className="mt-0.5 flex justify-between gap-3 border-t border-border pt-1 text-[11px] text-muted-foreground">
                  <span>一次成功率</span>
                  <span style={{ color: "var(--good-fg)" }}>{formatPct(r.first_try_ok, r.total - r.canceled)}</span>
                </div>
              </div>
            </div>
          );
        }
        const o = pt.attempts.outcomes;
        const rate = formatSuccessRate(o);
        return (
          <div className="mono-num min-w-[14.5rem] max-w-[min(calc(100vw-24px),20rem)] text-[11.5px]">
            {rangeHeader}
            <div className="mb-1 flex items-center justify-between gap-3">
              <span className="text-muted-foreground">上游尝试</span>
              <span className="text-foreground">
                <strong>{formatCount(o.total)}</strong>
                {rate ? <span className="ml-1 text-muted-foreground">（{rate}）</span> : null}
              </span>
            </div>
            <div className="grid gap-0.5">
              {[
                { label: "2xx 正常", count: o.success_2xx, color: "var(--good-fg)" },
                { label: "429 限流", count: o.rate_limited_429, color: "var(--warn-fg)" },
                { label: "其他 4xx", count: o.client_4xx, color: "var(--runtime-4xx)" },
                { label: "5xx/传输", count: o.server_or_transport, color: "var(--danger-fg)" },
                { label: "取消", count: o.canceled, color: "var(--muted-fg)" },
              ].map((row) => (
                <div
                  key={row.label}
                  className={
                    "flex items-center justify-between gap-4 " +
                    (row.count > 0 ? "text-foreground" : "text-muted-foreground/55")
                  }
                >
                  <span className="inline-flex items-center gap-1.5">
                    <span
                      aria-hidden
                      className="inline-block size-2 rounded-[2px]"
                      style={{ background: row.color, opacity: row.count > 0 ? 1 : 0.35 }}
                    />
                    <span>{row.label}</span>
                  </span>
                  <span>{formatCount(row.count)}</span>
                </div>
              ))}
            </div>
          </div>
        );
      }

      if (mode === "tokens") {
        const row = tokenStandardRows[idx];
        return (
          <div className="mono-num min-w-[14.5rem] max-w-[min(calc(100vw-24px),20rem)] text-[11.5px]">
            {rangeHeader}
            <div className="grid gap-0.5">
              <div className="flex justify-between gap-3">
                <span className="text-muted-foreground">Token 总计</span>
                <strong className="text-foreground">{formatCount(row.total)}</strong>
              </div>
              <div className="flex justify-between gap-3">
                <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                  <span className="inline-block size-2 rounded-[2px]" style={{ background: "var(--runtime-ttft)" }} />
                  新增输入
                </span>
                <span>{formatCount(row.freshInput)}</span>
              </div>
              <div className="flex justify-between gap-3">
                <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                  <span className="inline-block size-2 rounded-[2px]" style={{ background: "var(--good-fg)" }} />
                  缓存命中
                </span>
                <span style={{ color: row.cacheRead > 0 ? "var(--good-fg)" : undefined }}>
                  {formatCount(row.cacheRead)}
                </span>
              </div>
              <div className="flex justify-between gap-3">
                <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                  <span className="inline-block size-2 rounded-[2px]" style={{ background: "var(--runtime-duration)" }} />
                  常规输出
                </span>
                <span>{formatCount(row.output)}</span>
              </div>
              {row.reasoning > 0 && (
                <div className="flex justify-between gap-3">
                  <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                    <span className="inline-block size-2 rounded-[2px]" style={{ background: "var(--analytics-rose)" }} />
                    思考输出
                  </span>
                  <span style={{ color: "var(--analytics-rose)" }}>{formatCount(row.reasoning)}</span>
                </div>
              )}
              <div className="mt-0.5 flex justify-between gap-3 border-t border-border pt-1">
                <span className="inline-flex items-center gap-1.5 font-medium" style={{ color: "var(--analytics-cache)" }}>
                  缓存命中率
                </span>
                <strong style={{ color: row.cachePct != null && row.cachePct > 0 ? "var(--analytics-cache)" : undefined }}>
                  {row.cachePct != null ? `${row.cachePct.toFixed(1)}%` : "—"}
                </strong>
              </div>
            </div>
          </div>
        );
      }

      // mode === "latency"
      if (activeLatencyMetric === "tps") {
        const tps = finitePositive(pt.attempts.tokens_per_sec);
        return (
          <div className="mono-num min-w-[14.5rem] max-w-[min(calc(100vw-24px),20rem)] text-[11.5px]">
            {rangeHeader}
            <div className="grid gap-1">
              <div className="flex justify-between gap-3">
                <span className="text-muted-foreground">有效流式速率</span>
                <strong style={{ color: tps != null ? "#0ea5e9" : undefined }}>
                  {formatTokensPerSec(tps) ?? "无流式样本"}
                </strong>
              </div>
              <div className="flex justify-between gap-3">
                <span className="text-muted-foreground">流式输出 Token</span>
                <span className="text-foreground">{formatCount(pt.attempts.stream_output_tokens)}</span>
              </div>
              <div className="flex justify-between gap-3">
                <span className="text-muted-foreground">流式生成耗时</span>
                <span className="text-foreground">{formatDurationMs(pt.attempts.stream_gen_ms)}</span>
              </div>
            </div>
          </div>
        );
      }

      const activeStat = latencyStats[idx];
      const metricRows: { key: Exclude<LatencySubMetric, "tps">; label: string; color: string; stat: LatencyBucketStat | null }[] = [
        ...(effectiveScope === "request"
          ? [{ key: "req_duration" as const, label: "请求总耗时", color: "var(--runtime-duration)", stat: getAnalyticsLatencyStat(pt, "req_duration") }]
          : []),
        { key: "ttfb", label: "TTFB", color: "var(--good-fg)", stat: getAnalyticsLatencyStat(pt, "ttfb") },
        { key: "ttft", label: "TTFT", color: "var(--runtime-ttft)", stat: getAnalyticsLatencyStat(pt, "ttft") },
        ...(effectiveScope !== "request"
          ? [{ key: "duration" as const, label: "总耗时", color: "var(--runtime-duration)", stat: getAnalyticsLatencyStat(pt, "duration") }]
          : []),
      ];
      const hasCappedInTooltip = metricRows.some(
        (row) =>
          row.stat != null &&
          (isLatencyCapped(row.stat.p50, latencyCapMs) || isLatencyCapped(row.stat.p95, latencyCapMs)),
      );

      return (
        <div className="mono-num min-w-[17.5rem] max-w-[min(calc(100vw-24px),23rem)] text-[11.5px]">
          <div className="mb-1.5 flex items-center justify-between gap-3 whitespace-nowrap border-b border-border pb-1 text-[11px]">
            <strong className="font-semibold text-foreground">{formatBucketRange(pt.start, pt.end, tzMode)}</strong>
            {activeStat && (
              <span className="text-muted-foreground">
                {activeStat.samples === 1 ? "单样本" : `${formatCount(activeStat.samples)} 样本`}
              </span>
            )}
          </div>
          <div className="grid gap-0.5">
            <div className="grid grid-cols-[minmax(4.6rem,auto)_repeat(3,minmax(3.1rem,1fr))] items-center gap-x-2 px-1 text-[10px] text-muted-foreground">
              <span>指标</span>
              <span className="text-right">P50</span>
              <span className="text-right">P95</span>
              <span className="text-right">均值</span>
            </div>
            {metricRows.map((row) => {
              const isAct = row.key === activeLatencyMetric;
              return (
                <div
                  key={row.key}
                  className={
                    "grid grid-cols-[minmax(4.6rem,auto)_repeat(3,minmax(3.1rem,1fr))] items-center gap-x-2 rounded-[4px] px-1 py-0.5 text-[11px] " +
                    (isAct ? "bg-muted/80 text-foreground" : row.stat ? "text-foreground" : "text-muted-foreground/55")
                  }
                  style={isAct ? { boxShadow: `inset 2px 0 0 ${row.color}` } : undefined}
                >
                  <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                    <span
                      aria-hidden
                      className="inline-block size-1.5 shrink-0 rounded-full"
                      style={{ background: row.color, opacity: row.stat ? 1 : 0.35 }}
                    />
                    <span className={isAct ? "font-semibold text-foreground" : "text-muted-foreground"}>{row.label}</span>
                  </span>
                  {row.stat ? (
                    <>
                      <span className="whitespace-nowrap text-right font-semibold">
                        {formatCappedLatency(row.stat.p50, latencyCapMs)}
                      </span>
                      <span className="whitespace-nowrap text-right">
                        {formatCappedLatency(row.stat.p95, latencyCapMs)}
                      </span>
                      <span className="whitespace-nowrap text-right text-muted-foreground">
                        {formatDurationMs(row.stat.avg)}
                      </span>
                    </>
                  ) : (
                    <span className="col-span-3 text-right text-muted-foreground/55">—</span>
                  )}
                </div>
              );
            })}
          </div>
          {hasCappedInTooltip && (
            <div className="mt-1.5 border-t border-border pt-1 text-[10.5px] leading-snug text-muted-foreground">
              ≥ {formatDurationMs(latencyCapMs)} 表示估算分位已触及直方图上限，均值仍为精确计算
            </div>
          )}
        </div>
      );
    },
    [
      series, tzMode, isDimensionStacked, breakdownSeries, breakdownStackedRows,
      breakdownKeysMeta, hiddenKeys, mode, useRequestScopeBars, tokenStandardRows,
      activeLatencyMetric, latencyStats, effectiveScope, latencyCapMs,
    ],
  );

  // Convert pointer clientX -> bucket index within [0, n-1]
  const clientXToBucketIdx = useCallback(
    (clientX: number): number => {
      const svg = svgRef.current;
      if (!svg || n <= 0) return 0;
      const rect = svg.getBoundingClientRect();
      if (rect.width <= 0) return 0;
      const svgX = ((clientX - rect.left) / rect.width) * W;
      const rawIdx = Math.floor((svgX - PAD.left) / stepX);
      return Math.max(0, Math.min(n - 1, rawIdx));
    },
    [n, W, PAD.left, stepX],
  );

  const brushActive = brush !== null;
  useEffect(() => {
    if (!brushActive) return;

    function onWindowPointerMove(e: PointerEvent) {
      const cur = brushRef.current;
      if (!cur || cur.pointerId !== e.pointerId) return;
      const dx = Math.abs(e.clientX - cur.startClientX);
      const nextIdx = clientXToBucketIdx(e.clientX);
      const nextDragging = cur.isDragging || dx >= 10;
      if (nextDragging && !cur.isDragging) {
        hideTooltip();
        onHoverChange(null);
      }
      if (nextDragging !== cur.isDragging || nextIdx !== cur.currentIdx) {
        const updated: BrushState = { ...cur, currentIdx: nextIdx, isDragging: nextDragging };
        brushRef.current = updated;
        setBrush(updated);
      }
    }

    function onWindowPointerEnd(e: PointerEvent, cancelled: boolean) {
      const cur = brushRef.current;
      if (!cur || cur.pointerId !== e.pointerId) return;
      brushRef.current = null;
      setBrush(null);
      if (cancelled) return;
      if (cur.isDragging) {
        suppressClickRef.current = true;
        window.setTimeout(() => {
          suppressClickRef.current = false;
        }, 0);
        const leftIdx = Math.min(cur.startIdx, cur.currentIdx);
        const rightIdx = Math.max(cur.startIdx, cur.currentIdx);
        if (rightIdx - leftIdx >= 1 && series[leftIdx] && series[rightIdx]) {
          onZoomRange(series[leftIdx].start, series[rightIdx].end);
        }
      }
    }

    function handleUp(e: PointerEvent) {
      onWindowPointerEnd(e, false);
    }

    function handleCancel(e: PointerEvent) {
      onWindowPointerEnd(e, true);
    }

    function handleEscape(e: KeyboardEvent) {
      if (e.key === "Escape") {
        brushRef.current = null;
        setBrush(null);
      }
    }

    window.addEventListener("pointermove", onWindowPointerMove);
    window.addEventListener("pointerup", handleUp);
    window.addEventListener("pointercancel", handleCancel);
    window.addEventListener("keydown", handleEscape);
    return () => {
      window.removeEventListener("pointermove", onWindowPointerMove);
      window.removeEventListener("pointerup", handleUp);
      window.removeEventListener("pointercancel", handleCancel);
      window.removeEventListener("keydown", handleEscape);
    };
  }, [brushActive, clientXToBucketIdx, hideTooltip, onHoverChange, onZoomRange, series]);

  function handleSvgPointerDown(e: ReactPointerEvent<SVGSVGElement>) {
    if (e.button !== 0 || n === 0) return;
    const svg = svgRef.current;
    if (!svg) return;
    const rect = svg.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return;
    const svgX = ((e.clientX - rect.left) / rect.width) * W;
    const svgY = ((e.clientY - rect.top) / rect.height) * H;
    if (svgX < PAD.left || svgX > W - PAD.right || svgY < PAD.top || svgY > yZero) return;

    const idx = clientXToBucketIdx(e.clientX);
    suppressClickRef.current = false;
    const initial: BrushState = {
      pointerId: e.pointerId,
      startClientX: e.clientX,
      startIdx: idx,
      currentIdx: idx,
      isDragging: false,
    };
    brushRef.current = initial;
    setBrush(initial);
  }

  if (!series.length) {
    return (
      <Empty>
        <span>当前筛选时段内暂无趋势数据</span>
        {hasActiveFilters && (
          <Button variant="outline" className="ml-2 !min-h-7 !px-2.5 !py-0.5 !text-xs" onClick={onResetFilters}>
            <RotateCcw size={12} />清空筛选
          </Button>
        )}
      </Empty>
    );
  }

  const brushLeftIdx = brush?.isDragging ? Math.min(brush.startIdx, brush.currentIdx) : -1;
  const brushRightIdx = brush?.isDragging ? Math.max(brush.startIdx, brush.currentIdx) : -1;
  const brushSpanCount = brush?.isDragging ? brushRightIdx - brushLeftIdx + 1 : 0;

  const hasLatencyData =
    mode === "latency" &&
    (activeLatencyMetric === "tps"
      ? tpsValues.some((v) => v != null)
      : latencyStats.some((s) => s != null));
  const hasAnyLatencySampleInSeries =
    latencySampleFlags.req_duration ||
    latencySampleFlags.ttfb ||
    latencySampleFlags.ttft ||
    latencySampleFlags.duration ||
    latencySampleFlags.tps;

  const hasStackedData =
    mode !== "latency" && stackedSeriesPerBucket.some((b) => b.total > 0);

  return (
    <div className="grid min-w-0 gap-2.5 p-4">
      {/* Sub-header row: Latency metric selector / Scope badge + interaction hint */}
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
        <div className="flex flex-wrap items-center gap-2">
          {mode === "latency" ? (
            <>
              <div className="view-switcher" role="tablist" aria-label="延迟与速率指标">
                {latencyMetricChoices.map((mKey) => {
                  const meta = LATENCY_METRIC_META[mKey];
                  const isAct = activeLatencyMetric === mKey;
                  return (
                    <button
                      key={mKey}
                      type="button"
                      role="tab"
                      aria-selected={isAct}
                      data-active={isAct}
                      title={meta.title}
                      className="!px-2.5 !py-0.5 !text-xs"
                      onClick={() => {
                        setSelectedLatencyMetric(mKey);
                        hideTooltip();
                      }}
                    >
                      <span
                        aria-hidden
                        className="inline-block size-1.5 rounded-full"
                        style={{ background: meta.color, opacity: isAct ? 1 : 0.45 }}
                      />
                      {meta.label}
                    </button>
                  );
                })}
              </div>
              {effectiveScope === "request" && activeLatencyMeta.isAttemptMetric && (
                <Badge
                  tone="neutral"
                  dot={false}
                  className="!text-[11px]"
                  title="当前仅筛选了请求模型 / 配置 / 接口操作，此处仍显示全局尝试统计"
                >
                  全局尝试
                </Badge>
              )}
              {effectiveScope === "request" && !activeLatencyMeta.isAttemptMetric && (
                <Badge tone="good" dot={false} className="!text-[11px]">
                  按请求统计
                </Badge>
              )}
            </>
          ) : (
            <>
              {isDimensionStacked && breakdownSeries ? (
                <Badge tone="neutral" dot={false} className="!text-[11px]">
                  {breakdownSeries.scope === "attempt" ? "按尝试统计" : "按请求统计"} · Top {breakdownSeries.top_keys.length}
                  {breakdownSeries.has_other ? " + 其他" : ""}
                </Badge>
              ) : mode === "requests" ? (
                <Badge tone={useRequestScopeBars ? "good" : "neutral"} dot={false} className="!text-[11px]">
                  {useRequestScopeBars ? "按请求统计" : "按尝试统计"}
                </Badge>
              ) : (
                <Badge tone="neutral" dot={false} className="!text-[11px]">
                  {effectiveScope === "attempt" ? "按尝试统计" : effectiveScope === "request" ? "按请求统计" : "Token 构成"}
                </Badge>
              )}
            </>
          )}
        </div>
      </div>

      {/* Clickable Legend Row */}
      <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
        <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1">
          {legendItems.map((item) => {
            const isHidden = hiddenKeys.has(item.key);
            return (
              <button
                key={item.key}
                type="button"
                className="analytics-legend-btn"
                data-hidden={isHidden ? "true" : "false"}
                aria-pressed={!isHidden}
                title={isHidden ? `点击重新显示「${item.label}」` : `点击隐藏「${item.label}」并重算纵轴`}
                onClick={() => toggleLegendKey(item.key)}
              >
                {item.kind === "range" ? (
                  <span
                    aria-hidden
                    className="inline-block h-2.5 w-3 rounded-[2px] border"
                    style={{
                      background: `color-mix(in srgb, ${item.color} 30%, transparent)`,
                      borderColor: item.color,
                    }}
                  />
                ) : item.kind === "line" ? (
                  <span
                    aria-hidden
                    className="inline-block h-[2.5px] w-3 rounded-full"
                    style={{ background: item.color }}
                  />
                ) : item.kind === "dashed" ? (
                  <svg aria-hidden width="14" height="8" viewBox="0 0 14 8" className="shrink-0">
                    <line
                      x1="1"
                      x2="13"
                      y1="4"
                      y2="4"
                      stroke={item.color}
                      strokeWidth="2"
                      strokeDasharray="3 2"
                      strokeLinecap="round"
                    />
                  </svg>
                ) : item.kind === "diamond" ? (
                  <svg aria-hidden width="10" height="10" viewBox="0 0 10 10" className="shrink-0">
                    <polygon points="5,1 9,5 5,9 1,5" fill={item.color} />
                  </svg>
                ) : item.kind === "dot" ? (
                  <svg aria-hidden width="10" height="10" viewBox="0 0 10 10" className="shrink-0">
                    <circle cx="5" cy="5" r="3" fill={item.color} />
                  </svg>
                ) : (
                  <span
                    aria-hidden
                    className="inline-block size-2.5 shrink-0 rounded-[3px]"
                    style={{ background: item.color }}
                  />
                )}
                <span className="max-w-[12rem] truncate">{item.label}</span>
              </button>
            );
          })}
          {hiddenKeys.size > 0 && (
            <button
              type="button"
              className="ml-1 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] font-medium text-primary hover:bg-muted/70"
              onClick={() => setHiddenKeys(new Set())}
            >
              恢复全部
            </button>
          )}
        </div>
      </div>

      {/* Main SVG Plot Area */}
      <div ref={plotContainerRef} className="relative min-w-0 w-full">
        <svg
          ref={svgRef}
          height={H}
          viewBox={`0 0 ${W} ${H}`}
          className={"block w-full select-none " + (brush?.isDragging ? "cursor-col-resize" : "")}
          style={{ touchAction: "pan-y", height: H }}
          role="img"
          aria-label="统计分析趋势图表"
          onPointerDown={handleSvgPointerDown}
          onMouseLeave={() => {
            if (!brush?.isDragging) {
              onHoverChange(null);
              hideTooltip();
            }
          }}
        >
          {/* Left Y-axis gridlines & labels */}
          {yTicks.map((tick, i) => {
            const y = toY(tick);
            const label =
              mode === "latency"
                ? activeLatencyMetric === "tps"
                  ? formatTpsAxisTick(tick)
                  : formatDurationMs(tick)
                : formatCompactNumber(tick);
            return (
              <g key={`y-${i}`}>
                <line
                  x1={PAD.left}
                  x2={W - PAD.right}
                  y1={y}
                  y2={y}
                  stroke="var(--border)"
                  strokeDasharray={i === 0 ? undefined : "3 3"}
                  strokeWidth={i === 0 ? "1.2" : "1"}
                />
                <text
                  x={PAD.left - 8}
                  y={y + 3.5}
                  textAnchor="end"
                  fill="var(--muted-fg)"
                  fontSize="10.5"
                  className="mono-num"
                >
                  {label}
                </text>
              </g>
            );
          })}

          {/* Secondary Right Y-axis for Cache Hit Rate % */}
          {showCacheOverlay && [0, 50, 100].map((pct) => {
            const y = toPctY(pct);
            return (
              <text
                key={`ry-${pct}`}
                x={W - PAD.right + 7}
                y={y + 3.5}
                textAnchor="start"
                fill="var(--analytics-cache)"
                fontSize="10"
                opacity="0.88"
                className="mono-num"
              >
                {pct}%
              </text>
            );
          })}

          {/* Hover vertical highlight column */}
          {hoveredIdx != null && !brush?.isDragging && hoveredIdx >= 0 && hoveredIdx < n && (
            <rect
              x={PAD.left + hoveredIdx * stepX}
              y={PAD.top}
              width={stepX}
              height={plotH}
              rx="3"
              fill="var(--muted)"
              opacity="0.52"
            />
          )}

          {/* Stacked Bar Charts (requests / tokens / dimension breakdown) */}
          {mode !== "latency" && (
            allSeriesHidden ? (
              <text
                x={PAD.left + plotW / 2}
                y={PAD.top + plotH / 2 + 4}
                textAnchor="middle"
                fill="var(--muted-fg)"
                fontSize="12"
              >
                已隐藏全部图例系列，点击上方图例或「恢复全部」重新显示
              </text>
            ) : !hasStackedData ? (
              <text
                x={PAD.left + plotW / 2}
                y={PAD.top + plotH / 2 + 4}
                textAnchor="middle"
                fill="var(--muted-fg)"
                fontSize="12"
              >
                {isDimensionStacked && mode === "tokens"
                  ? "当前统计口径暂无按维度拆解的 Token 数据"
                  : "当前筛选条件下所选可见系列暂无数值"}
              </text>
            ) : (
              stackedSeriesPerBucket.map((bucket, idx) => {
                const cx = centerX(idx);
                const isHov = hoveredIdx === idx;
                const opacity = hoveredIdx == null || isHov ? 0.94 : 0.42;

                if (bucket.total <= 0) {
                  if (stepX < 14) return null;
                  const tickW = Math.max(4, Math.min(barW * 0.72, 12));
                  return (
                    <line
                      key={`empty-bar-${idx}`}
                      x1={cx - tickW / 2}
                      x2={cx + tickW / 2}
                      y1={yZero - 1.5}
                      y2={yZero - 1.5}
                      stroke="var(--border)"
                      strokeWidth="1.8"
                      strokeLinecap="round"
                      opacity={opacity}
                    />
                  );
                }

                const totalH = (bucket.total / yMax) * plotH;
                const segs = computeStackedSegments(bucket.segs, totalH, plotH, Math.min(2.5, plotH / 8));
                return (
                  <StackedBarGroup
                    key={`bar-${idx}`}
                    x={cx - barW / 2}
                    width={barW}
                    yZero={yZero}
                    segments={segs}
                    opacity={opacity}
                    transition="opacity 110ms ease"
                  />
                );
              })
            )
          )}

          {/* Cache Hit Rate % Secondary Overlay Line (tokens standard view) */}
          {showCacheOverlay && (() => {
            const pctValues = tokenStandardRows.map((r) => r.cachePct);
            const pathD = buildPolylinePath(pctValues, toPctY);
            const runs = collectContiguousRuns(pctValues);
            return (
              <g pointerEvents="none">
                {pathD && (
                  <>
                    <path
                      d={pathD}
                      fill="none"
                      stroke="var(--card)"
                      strokeWidth="3.6"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                      opacity="0.72"
                    />
                    <path
                      d={pathD}
                      fill="none"
                      stroke="var(--analytics-cache)"
                      strokeWidth="1.9"
                      strokeDasharray="4 3"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                    />
                  </>
                )}
                {/* Single isolated points or low-density points */}
                {pctValues.map((pct, idx) => {
                  if (pct == null) return null;
                  const isIsolated = runs.some(([s, e]) => s === idx && e === idx);
                  if (!isIsolated && stepX < 28 && hoveredIdx !== idx) return null;
                  const isHov = hoveredIdx === idx;
                  return (
                    <circle
                      key={`cache-dot-${idx}`}
                      cx={centerX(idx)}
                      cy={toPctY(pct)}
                      r={isHov ? 4.4 : isIsolated ? 3 : 2.3}
                      fill="var(--analytics-cache)"
                      stroke="var(--card)"
                      strokeWidth={isHov ? 1.8 : 1.3}
                    />
                  );
                })}
              </g>
            );
          })()}

          {/* Latency Distribution Sub-view (Single Metric Independent Y-Axis) */}
          {mode === "latency" && activeLatencyMetric !== "tps" && (() => {
            const renderCappedTopCap = (cx: number, yTop: number, width: number, isHov: boolean) => {
              const half = width >= 8 ? width / 2 + 1.5 : Math.max(width / 2 + 1, 2.8);
              return (
                <line
                  x1={cx - half}
                  x2={cx + half}
                  y1={yTop}
                  y2={yTop}
                  stroke="var(--warn-fg)"
                  strokeWidth={isHov ? 2.2 : 1.8}
                  strokeDasharray={width >= 8 ? "2.6 1.8" : "2 1.4"}
                  strokeLinecap="round"
                />
              );
            };

            const capReferenceLine = hasCappedVisibleLatency && (() => {
              const yCap = toY(latencyCapMs);
              return (
                <g pointerEvents="none">
                  <line
                    x1={PAD.left}
                    x2={W - PAD.right}
                    y1={yCap}
                    y2={yCap}
                    stroke="var(--warn-fg)"
                    strokeOpacity="0.46"
                    strokeWidth="1.2"
                    strokeDasharray="4 3"
                  />
                  <text
                    x={W - PAD.right}
                    y={Math.max(12, yCap - 5)}
                    textAnchor="end"
                    fill="var(--warn-fg)"
                    fontSize="10"
                    opacity="0.88"
                    className="mono-num"
                  >
                    直方图上限 {formatDurationMs(latencyCapMs)}
                  </text>
                </g>
              );
            })();

            if (allSeriesHidden) {
              return (
                <text
                  x={PAD.left + plotW / 2}
                  y={PAD.top + plotH / 2 + 4}
                  textAnchor="middle"
                  fill="var(--muted-fg)"
                  fontSize="12"
                >
                  已隐藏全部延迟图层，点击上方图例或「恢复全部」重新显示
                </text>
              );
            }

            if (!hasLatencyData) {
              return (
                <text
                  x={PAD.left + plotW / 2}
                  y={PAD.top + plotH / 2 + 4}
                  textAnchor="middle"
                  fill="var(--muted-fg)"
                  fontSize="12"
                >
                  {!hasAnyLatencySampleInSeries
                    ? "当前时段内暂无延迟样本"
                    : `当前时段暂无 ${activeLatencyMeta.label} 样本，可切换其他指标`}
                </text>
              );
            }

            if (latencyRenderMode === "band") {
              /* High-density band mode (stepX < 6px): contiguous P50-P95 band + solid P50 line + dashed Avg line */
              return (
                <g>
                  {capReferenceLine}
                  {collectContiguousRuns(latencyStats).map(([runStart, runEnd]) => {
                    if (runStart === runEnd) {
                      const stat = latencyStats[runStart]!;
                      const cx = centerX(runStart);
                      const yP50 = toY(stat.p50);
                      const yP95 = toY(stat.p95);
                      const barH = Math.max(4, yP50 - yP95);
                      const barTop = Math.max(PAD.top, Math.min(yZero - 4, yP50 - barH));
                      const p95Capped = isLatencyCapped(stat.p95, latencyCapMs);
                      return (
                        <g key={`hd-single-${runStart}`}>
                          {showLatencyRange && !stat.isSingle && (
                            <>
                              <rect
                                x={cx - 3}
                                y={barTop}
                                width={6}
                                height={barH}
                                rx="2"
                                fill={activeLatencyMeta.color}
                                fillOpacity="0.30"
                                stroke={activeLatencyMeta.color}
                                strokeWidth="1.2"
                              />
                              {p95Capped && renderCappedTopCap(cx, barTop, 6, hoveredIdx === runStart)}
                            </>
                          )}
                          {showLatencyP50 && (
                            <circle
                              cx={cx}
                              cy={yP50}
                              r="3"
                              fill={activeLatencyMeta.color}
                              stroke="var(--card)"
                              strokeWidth="1.2"
                            />
                          )}
                          {showLatencyAvg && stat.avg != null && (
                            <polygon
                              points={`${cx},${toY(stat.avg) - 3} ${cx + 3},${toY(stat.avg)} ${cx},${toY(stat.avg) + 3} ${cx - 3},${toY(stat.avg)}`}
                              fill="var(--foreground)"
                              stroke="var(--card)"
                              strokeWidth="1"
                            />
                          )}
                        </g>
                      );
                    }

                    let upperEdge = "";
                    let lowerEdge = "";
                    let p50Path = "";
                    let avgPath = "";
                    let avgPen = false;

                    for (let i = runStart; i <= runEnd; i++) {
                      const stat = latencyStats[i]!;
                      const x = centerX(i).toFixed(1);
                      const y95 = toY(stat.p95).toFixed(1);
                      const y50 = toY(stat.p50).toFixed(1);
                      upperEdge += i === runStart ? `M${x},${y95}` : ` L${x},${y95}`;
                      p50Path += i === runStart ? `M${x},${y50}` : ` L${x},${y50}`;
                      if (stat.avg != null) {
                        const yA = toY(stat.avg).toFixed(1);
                        avgPath += avgPen ? ` L${x},${yA}` : ` M${x},${yA}`;
                        avgPen = true;
                      } else {
                        avgPen = false;
                      }
                    }
                    for (let i = runEnd; i >= runStart; i--) {
                      const stat = latencyStats[i]!;
                      const x = centerX(i).toFixed(1);
                      const y50 = toY(stat.p50).toFixed(1);
                      lowerEdge += ` L${x},${y50}`;
                    }
                    const bandPath = `${upperEdge}${lowerEdge} Z`;

                    return (
                      <g key={`hd-run-${runStart}`}>
                        {showLatencyRange && (
                          <>
                            <path d={bandPath} fill={activeLatencyMeta.color} fillOpacity="0.22" />
                            <path
                              d={upperEdge}
                              fill="none"
                              stroke={activeLatencyMeta.color}
                              strokeWidth="1.15"
                              strokeOpacity="0.58"
                            />
                          </>
                        )}
                        {showLatencyP50 && (
                          <path
                            d={p50Path}
                            fill="none"
                            stroke={activeLatencyMeta.color}
                            strokeWidth="2.1"
                            strokeLinejoin="round"
                            strokeLinecap="round"
                          />
                        )}
                        {showLatencyAvg && avgPath && (
                          <path
                            d={avgPath}
                            fill="none"
                            stroke="var(--foreground)"
                            strokeWidth="1.4"
                            strokeDasharray="3 3"
                            strokeOpacity="0.72"
                          />
                        )}
                      </g>
                    );
                  })}

                  {/* High-density hover vertical indicator + P95 / P50 / Avg markers */}
                  {hoveredIdx != null && !brush?.isDragging && (() => {
                    const stat = latencyStats[hoveredIdx];
                    const cx = centerX(hoveredIdx);
                    const p95Capped = stat != null && isLatencyCapped(stat.p95, latencyCapMs);
                    return (
                      <g pointerEvents="none">
                        <line
                          x1={cx}
                          x2={cx}
                          y1={PAD.top}
                          y2={yZero}
                          stroke="var(--border-strong)"
                          strokeWidth="1.2"
                          strokeDasharray="2 2"
                        />
                        {stat && showLatencyRange && (
                          <circle
                            cx={cx}
                            cy={toY(stat.p95)}
                            r="3.6"
                            fill="var(--card)"
                            stroke={p95Capped ? "var(--warn-fg)" : activeLatencyMeta.color}
                            strokeWidth="1.8"
                          />
                        )}
                        {stat && showLatencyP50 && (
                          <circle
                            cx={cx}
                            cy={toY(stat.p50)}
                            r="4.2"
                            fill={activeLatencyMeta.color}
                            stroke="var(--card)"
                            strokeWidth="1.6"
                          />
                        )}
                        {stat && showLatencyAvg && stat.avg != null && (() => {
                          const yA = toY(stat.avg);
                          const r = 4;
                          return (
                            <polygon
                              points={`${cx},${yA - r} ${cx + r},${yA} ${cx},${yA + r} ${cx - r},${yA}`}
                              fill="var(--foreground)"
                              stroke="var(--card)"
                              strokeWidth="1.3"
                            />
                          );
                        })()}
                      </g>
                    );
                  })()}
                </g>
              );
            }

            if (latencyRenderMode === "compact") {
              /* Compact range-bar mode (6px <= stepX < 14px): slim bars, crisp P50 ticks, subtle Avg dots, hover crosshair */
              const dotR = Math.max(1.7, Math.min(2.3, compactBoxW * 0.28));
              const singleDotR = Math.max(2.1, Math.min(2.8, compactBoxW * 0.34));
              const barRx = compactBoxW >= 6 ? 1.8 : 1.1;

              return (
                <g>
                  {capReferenceLine}
                  {hoveredIdx != null && !brush?.isDragging && hoveredIdx >= 0 && hoveredIdx < n && (
                    <line
                      pointerEvents="none"
                      x1={centerX(hoveredIdx)}
                      x2={centerX(hoveredIdx)}
                      y1={PAD.top}
                      y2={yZero}
                      stroke="var(--border-strong)"
                      strokeWidth="1.15"
                      strokeDasharray="2 2"
                    />
                  )}

                  {latencyStats.map((stat, idx) => {
                    if (!stat) return null;
                    const cx = centerX(idx);
                    const isHov = hoveredIdx === idx;
                    const slotOpacity = hoveredIdx == null || isHov ? 1 : 0.45;
                    const yP50 = toY(stat.p50);

                    if (stat.isSingle) {
                      const p50Capped = isLatencyCapped(stat.p50, latencyCapMs);
                      return (
                        <g
                          key={`lat-compact-single-${idx}`}
                          style={{ opacity: slotOpacity, transition: "opacity 110ms ease" }}
                        >
                          {(showLatencyP50 || showLatencyRange) && (
                            <>
                              <line
                                x1={cx - compactBoxW / 2}
                                x2={cx + compactBoxW / 2}
                                y1={yP50}
                                y2={yP50}
                                stroke={activeLatencyMeta.color}
                                strokeWidth={isHov ? 1.8 : 1.3}
                                strokeLinecap="round"
                                opacity="0.82"
                              />
                              <circle
                                cx={cx}
                                cy={yP50}
                                r={isHov ? 3.8 : singleDotR}
                                fill={activeLatencyMeta.color}
                                stroke="var(--card)"
                                strokeWidth={isHov ? 1.5 : 1}
                              />
                              {p50Capped && renderCappedTopCap(cx, Math.max(PAD.top, yP50 - (isHov ? 4.5 : 3.5)), compactBoxW, isHov)}
                            </>
                          )}
                          {!showLatencyP50 && !showLatencyRange && showLatencyAvg && stat.avg != null && (
                            <circle
                              cx={cx}
                              cy={toY(stat.avg)}
                              r={isHov ? 3.8 : dotR}
                              fill="var(--foreground)"
                              stroke="var(--card)"
                              strokeWidth={isHov ? 1.5 : 1}
                            />
                          )}
                        </g>
                      );
                    }

                    const yP95 = toY(stat.p95);
                    const rawBoxH = yP50 - yP95;
                    const barH = Math.max(3, rawBoxH);
                    const barTop = rawBoxH >= 3
                      ? yP95
                      : Math.max(PAD.top, Math.min(yZero - 3, yP50 - 3));
                    const barBottom = barTop + barH;
                    const yAvg = stat.avg != null ? toY(stat.avg) : undefined;
                    const p95Capped = isLatencyCapped(stat.p95, latencyCapMs);

                    return (
                      <g
                        key={`lat-compact-bar-${idx}`}
                        style={{ opacity: slotOpacity, transition: "opacity 110ms ease" }}
                      >
                        {showLatencyAvg && showLatencyRange && yAvg != null && yAvg < barTop && (
                          <line
                            x1={cx}
                            x2={cx}
                            y1={yAvg}
                            y2={barTop}
                            stroke="var(--foreground)"
                            strokeWidth={isHov ? 1.2 : 0.9}
                            opacity={isHov ? 0.8 : 0.48}
                          />
                        )}
                        {showLatencyAvg && showLatencyRange && yAvg != null && yAvg > barBottom && (
                          <line
                            x1={cx}
                            x2={cx}
                            y1={barBottom}
                            y2={yAvg}
                            stroke="var(--foreground)"
                            strokeWidth={isHov ? 1.2 : 0.9}
                            opacity={isHov ? 0.8 : 0.48}
                          />
                        )}

                        {showLatencyRange && (
                          <>
                            <rect
                              x={cx - compactBoxW / 2}
                              y={barTop}
                              width={compactBoxW}
                              height={barH}
                              rx={barRx}
                              fill={activeLatencyMeta.color}
                              fillOpacity={isHov ? 0.44 : 0.30}
                              stroke={activeLatencyMeta.color}
                              strokeWidth={isHov ? 1.5 : 1}
                            />
                            {p95Capped && renderCappedTopCap(cx, barTop, compactBoxW, isHov)}
                          </>
                        )}

                        {showLatencyP50 && (
                          <line
                            x1={cx - compactBoxW / 2}
                            x2={cx + compactBoxW / 2}
                            y1={yP50}
                            y2={yP50}
                            stroke={activeLatencyMeta.color}
                            strokeWidth={isHov ? 2.3 : 1.75}
                            strokeLinecap="round"
                          />
                        )}

                        {showLatencyAvg && yAvg != null && (
                          <circle
                            cx={cx}
                            cy={yAvg}
                            r={isHov ? 3.8 : dotR}
                            fill="var(--foreground)"
                            stroke="var(--card)"
                            strokeWidth={isHov ? 1.5 : 0.9}
                          />
                        )}
                      </g>
                    );
                  })}
                </g>
              );
            }

            /* Standard density mode (stepX >= 14px): P50-P95 floating rounded bars + bold P50 + faint dashed trend + Avg diamond */
            return (
              <g>
                {capReferenceLine}
                {showLatencyP50 && (() => {
                  const p50TrendPath = buildPolylinePath(
                    latencyStats.map((s) => s?.p50),
                    toY,
                  );
                  return p50TrendPath ? (
                    <path
                      d={p50TrendPath}
                      fill="none"
                      stroke={activeLatencyMeta.color}
                      strokeWidth="1.5"
                      strokeDasharray="3 3"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                      opacity="0.42"
                    />
                  ) : null;
                })()}

                {latencyStats.map((stat, idx) => {
                  if (!stat) return null;
                  const cx = centerX(idx);
                  const isHov = hoveredIdx === idx;
                  const slotOpacity = hoveredIdx == null || isHov ? 1 : 0.42;
                  const yP50 = toY(stat.p50);

                  if (stat.isSingle) {
                    const p50Capped = isLatencyCapped(stat.p50, latencyCapMs);
                    return (
                      <g
                        key={`lat-single-${idx}`}
                        style={{ opacity: slotOpacity, transition: "opacity 110ms ease" }}
                      >
                        {(showLatencyP50 || showLatencyRange) && (
                          <>
                            <line
                              x1={cx - standardCapW / 2}
                              x2={cx + standardCapW / 2}
                              y1={yP50}
                              y2={yP50}
                              stroke={activeLatencyMeta.color}
                              strokeWidth="1.7"
                              strokeLinecap="round"
                              opacity="0.78"
                            />
                            <circle
                              cx={cx}
                              cy={yP50}
                              r={isHov ? 4.6 : 3.4}
                              fill={activeLatencyMeta.color}
                              stroke="var(--card)"
                              strokeWidth="1.5"
                            />
                            {p50Capped && renderCappedTopCap(cx, Math.max(PAD.top, yP50 - (isHov ? 5.5 : 4.5)), standardBoxW, isHov)}
                          </>
                        )}
                        {!showLatencyP50 && !showLatencyRange && showLatencyAvg && stat.avg != null && (
                          <polygon
                            points={`${cx},${toY(stat.avg) - 4} ${cx + 4},${toY(stat.avg)} ${cx},${toY(stat.avg) + 4} ${cx - 4},${toY(stat.avg)}`}
                            fill="var(--foreground)"
                            stroke="var(--card)"
                            strokeWidth="1.3"
                          />
                        )}
                      </g>
                    );
                  }

                  const yP95 = toY(stat.p95);
                  const rawBoxH = yP50 - yP95;
                  const barH = Math.max(4, rawBoxH);
                  const barTop = rawBoxH >= 4
                    ? yP95
                    : Math.max(PAD.top, Math.min(yZero - 4, yP50 - 4));
                  const barBottom = barTop + barH;
                  const yAvg = stat.avg != null ? toY(stat.avg) : undefined;
                  const diamondR = isHov ? 4.3 : 3.3;
                  const p95Capped = isLatencyCapped(stat.p95, latencyCapMs);

                  return (
                    <g
                      key={`lat-bar-${idx}`}
                      style={{ opacity: slotOpacity, transition: "opacity 110ms ease" }}
                    >
                      {/* Connector stem when Avg falls outside P50-P95 bar */}
                      {showLatencyAvg && showLatencyRange && yAvg != null && yAvg < barTop && (
                        <line
                          x1={cx}
                          x2={cx}
                          y1={yAvg}
                          y2={barTop}
                          stroke="var(--foreground)"
                          strokeWidth="1.2"
                          opacity="0.65"
                        />
                      )}
                      {showLatencyAvg && showLatencyRange && yAvg != null && yAvg > barBottom && (
                        <line
                          x1={cx}
                          x2={cx}
                          y1={barBottom}
                          y2={yAvg}
                          stroke="var(--foreground)"
                          strokeWidth="1.2"
                          opacity="0.65"
                        />
                      )}

                      {/* P50-P95 floating rounded range bar */}
                      {showLatencyRange && (
                        <>
                          <rect
                            x={cx - standardBoxW / 2}
                            y={barTop}
                            width={standardBoxW}
                            height={barH}
                            rx="2.5"
                            fill={activeLatencyMeta.color}
                            fillOpacity={isHov ? 0.42 : 0.30}
                            stroke={activeLatencyMeta.color}
                            strokeWidth={isHov ? 1.7 : 1.35}
                          />
                          {p95Capped && renderCappedTopCap(cx, barTop, standardBoxW, isHov)}
                        </>
                      )}

                      {/* Bold P50 median line */}
                      {showLatencyP50 && (
                        <line
                          x1={cx - standardBoxW / 2}
                          x2={cx + standardBoxW / 2}
                          y1={yP50}
                          y2={yP50}
                          stroke={activeLatencyMeta.color}
                          strokeWidth={isHov ? 2.8 : 2.4}
                          strokeLinecap="round"
                        />
                      )}

                      {/* Exact Avg diamond marker */}
                      {showLatencyAvg && yAvg != null && (
                        <polygon
                          points={`${cx},${yAvg - diamondR} ${cx + diamondR},${yAvg} ${cx},${yAvg + diamondR} ${cx - diamondR},${yAvg}`}
                          fill="var(--foreground)"
                          stroke="var(--card)"
                          strokeWidth="1.3"
                        />
                      )}
                    </g>
                  );
                })}
              </g>
            );
          })()}

          {/* Streaming Tokens/sec (tps) Sub-view */}
          {mode === "latency" && activeLatencyMetric === "tps" && (
            !showTpsLine ? (
              <text
                x={PAD.left + plotW / 2}
                y={PAD.top + plotH / 2 + 4}
                textAnchor="middle"
                fill="var(--muted-fg)"
                fontSize="12"
              >
                已隐藏流式速率图层，点击上方图例重新显示
              </text>
            ) : !hasLatencyData ? (
              <text
                x={PAD.left + plotW / 2}
                y={PAD.top + plotH / 2 + 4}
                textAnchor="middle"
                fill="var(--muted-fg)"
                fontSize="12"
              >
                当前时段内暂无有效流式速率样本（仅统计含流式生成耗时的样本）
              </text>
            ) : highDensityTps ? (
              /* High density (stepX < 10px): contiguous area fill + crisp line */
              <g>
                {collectContiguousRuns(tpsValues).map(([runStart, runEnd]) => {
                  if (runStart === runEnd) {
                    const cx = centerX(runStart);
                    const y = toY(tpsValues[runStart]!);
                    return (
                      <circle
                        key={`tps-single-${runStart}`}
                        cx={cx}
                        cy={y}
                        r={hoveredIdx === runStart ? 4.6 : 3.2}
                        fill="#0ea5e9"
                        stroke="var(--card)"
                        strokeWidth="1.5"
                      />
                    );
                  }
                  let linePath = "";
                  for (let i = runStart; i <= runEnd; i++) {
                    const x = centerX(i).toFixed(1);
                    const y = toY(tpsValues[i]!).toFixed(1);
                    linePath += i === runStart ? `M${x},${y}` : ` L${x},${y}`;
                  }
                  const areaPath = `${linePath} L${centerX(runEnd).toFixed(1)},${yZero.toFixed(1)} L${centerX(runStart).toFixed(1)},${yZero.toFixed(1)} Z`;
                  return (
                    <g key={`tps-run-${runStart}`}>
                      <path d={areaPath} fill="#0ea5e9" fillOpacity="0.18" />
                      <path
                        d={linePath}
                        fill="none"
                        stroke="#0ea5e9"
                        strokeWidth="2.1"
                        strokeLinejoin="round"
                        strokeLinecap="round"
                      />
                    </g>
                  );
                })}
                {hoveredIdx != null && !brush?.isDragging && (
                  <g pointerEvents="none">
                    <line
                      x1={centerX(hoveredIdx)}
                      x2={centerX(hoveredIdx)}
                      y1={PAD.top}
                      y2={yZero}
                      stroke="var(--border-strong)"
                      strokeWidth="1.2"
                      strokeDasharray="2 2"
                    />
                    {tpsValues[hoveredIdx] != null && (
                      <circle
                        cx={centerX(hoveredIdx)}
                        cy={toY(tpsValues[hoveredIdx]!)}
                        r="4.5"
                        fill="#0ea5e9"
                        stroke="var(--card)"
                        strokeWidth="1.8"
                      />
                    )}
                  </g>
                )}
              </g>
            ) : (() => {
              /* Standard / compact bar density (stepX >= 10px): soft rounded bars + top connecting line */
              const tpsRuns = collectContiguousRuns(tpsValues);
              const tpsBarRx = barW >= 7 ? 3 : 1.6;
              return (
                <g>
                  {tpsValues.map((val, idx) => {
                    if (val == null) return null;
                    const cx = centerX(idx);
                    const yTop = toY(val);
                    const h = Math.max(3, yZero - yTop);
                    const isHov = hoveredIdx === idx;
                    const opacity = hoveredIdx == null || isHov ? 1 : 0.44;
                    return (
                      <rect
                        key={`tps-bar-${idx}`}
                        x={cx - barW / 2}
                        y={yZero - h}
                        width={barW}
                        height={h}
                        rx={tpsBarRx}
                        fill="#0ea5e9"
                        fillOpacity={isHov ? 0.45 : 0.28}
                        stroke="#0ea5e9"
                        strokeWidth={isHov ? 1.6 : stepX < 16 ? 1.0 : 1.25}
                        style={{ opacity, transition: "opacity 110ms ease" }}
                      />
                    );
                  })}
                  {(() => {
                    const lineD = buildPolylinePath(tpsValues, toY);
                    return lineD ? (
                      <path
                        d={lineD}
                        fill="none"
                        stroke="#0ea5e9"
                        strokeWidth={stepX < 16 ? 1.7 : 2}
                        strokeLinecap="round"
                        strokeLinejoin="round"
                        opacity="0.88"
                      />
                    ) : null;
                  })()}
                  {tpsValues.map((val, idx) => {
                    if (val == null) return null;
                    const isHov = hoveredIdx === idx;
                    const isIsolated = tpsRuns.some(([s, e]) => s === idx && e === idx);
                    if (!isHov && !isIsolated && stepX < 16) return null;
                    const baseR = isIsolated ? 2.8 : stepX < 22 ? 2.2 : 3;
                    return (
                      <circle
                        key={`tps-dot-${idx}`}
                        cx={centerX(idx)}
                        cy={toY(val)}
                        r={isHov ? 4.5 : baseR}
                        fill="#0ea5e9"
                        stroke="var(--card)"
                        strokeWidth={isHov ? 1.6 : 1.3}
                      />
                    );
                  })}
                </g>
              );
            })()
          )}

          {/* Brush-to-Zoom Selection Overlay */}
          {brush?.isDragging && brushLeftIdx >= 0 && brushRightIdx >= 0 && (() => {
            const x1 = PAD.left + brushLeftIdx * stepX;
            const x2 = PAD.left + (brushRightIdx + 1) * stepX;
            const selW = Math.max(4, x2 - x1);
            const label =
              brushSpanCount >= 2
                ? `${formatBucketRangeShort(series[brushLeftIdx].start, series[brushRightIdx].end, tzMode)} · 松开缩放`
                : "继续拖动选择至少 2 个时段";
            const approxW = Math.min(plotW - 12, Math.max(130, label.length * 7.2 + 20));
            const midX = Math.max(
              PAD.left + approxW / 2 + 4,
              Math.min(W - PAD.right - approxW / 2 - 4, x1 + selW / 2),
            );
            return (
              <g pointerEvents="none">
                <rect
                  x={x1}
                  y={PAD.top}
                  width={selW}
                  height={plotH}
                  fill="var(--brand)"
                  fillOpacity="0.16"
                />
                <line x1={x1} x2={x1} y1={PAD.top} y2={yZero} stroke="var(--brand)" strokeWidth="1.6" />
                <line x1={x2} x2={x2} y1={PAD.top} y2={yZero} stroke="var(--brand)" strokeWidth="1.6" />
                <rect
                  x={midX - approxW / 2}
                  y={PAD.top + 6}
                  width={approxW}
                  height={22}
                  rx="6"
                  fill="var(--elevated)"
                  stroke="var(--brand)"
                  strokeWidth="1"
                />
                <text
                  x={midX}
                  y={PAD.top + 20.5}
                  textAnchor="middle"
                  fill="var(--foreground)"
                  fontSize="10.5"
                  className="mono-num"
                >
                  {label}
                </text>
              </g>
            );
          })()}

          {/* X-axis tick labels */}
          {xTickIndices.map((idx) => {
            const cx = centerX(idx);
            const clampRight = idx === n - 1 && cx + 36 > W - 2;
            const clampLeft = idx === 0 && cx - 36 < PAD.left - 8;
            const anchor = clampRight ? "end" : clampLeft ? "start" : "middle";
            const x = clampRight ? W - 4 : clampLeft ? PAD.left : cx;
            return (
              <text
                key={`xtick-${idx}`}
                x={x}
                y={H - 10}
                textAnchor={anchor}
                fill="var(--muted-fg)"
                fontSize="10.5"
                className="mono-num"
              >
                {formatBucketTick(series[idx].start, seriesStep, tzMode)}
              </text>
            );
          })}

          {/* Interactive per-bucket hit targets (hover scrub, click drill-down, keyboard roving focus) */}
          {series.map((pt, idx) => {
            const ariaLabel = `${formatBucketRange(pt.start, pt.end, tzMode)}，请求 ${pt.requests.total} 次，尝试 ${pt.attempts.total} 次，按 Enter 查看明细，左右方向键切换时段`;
            return (
              <rect
                key={`hit-${idx}`}
                ref={(el) => {
                  hitRefs.current[idx] = el;
                }}
                x={PAD.left + idx * stepX}
                y={PAD.top}
                width={stepX}
                height={plotH}
                fill="transparent"
                role="button"
                tabIndex={idx === focusedBucketIdx ? 0 : -1}
                aria-label={ariaLabel}
                className={"svg-hit-target " + (brush?.isDragging ? "cursor-col-resize" : "cursor-pointer")}
                onMouseEnter={(e) => {
                  if (brush?.isDragging) return;
                  onHoverChange(idx);
                  showTooltip(e.currentTarget, buildBucketTooltipContent(idx));
                }}
                onFocus={(e) => {
                  setFocusedBucketIdx(idx);
                  onHoverChange(idx);
                  showTooltip(e.currentTarget, buildBucketTooltipContent(idx));
                }}
                onBlur={() => {
                  onHoverChange(null);
                  hideTooltip();
                }}
                onKeyDown={(e) => {
                  if (e.key === "ArrowLeft") {
                    e.preventDefault();
                    const prev = Math.max(0, idx - 1);
                    setFocusedBucketIdx(prev);
                    hitRefs.current[prev]?.focus();
                  } else if (e.key === "ArrowRight") {
                    e.preventDefault();
                    const next = Math.min(n - 1, idx + 1);
                    setFocusedBucketIdx(next);
                    hitRefs.current[next]?.focus();
                  } else if (e.key === "Enter" || e.key === " ") {
                    e.preventDefault();
                    hideTooltip();
                    onSelectBucket(pt, resolveDrillDownView());
                  } else if (e.key === "Escape") {
                    e.preventDefault();
                    brushRef.current = null;
                    setBrush(null);
                    onHoverChange(null);
                    hideTooltip();
                  }
                }}
                onClick={() => {
                  if (suppressClickRef.current) {
                    suppressClickRef.current = false;
                    return;
                  }
                  hideTooltip();
                  onSelectBucket(pt, resolveDrillDownView());
                }}
              />
            );
          })}
        </svg>

        <FloatingPortalTooltip anchor={tooltipAnchor} />
      </div>
    </div>
  );
}

/* ============================================================================
 * 多维用量与性能排行表格
 * 支持：双侧合并指标展示（caller/reasoning_effort）、点击对象名一键聚焦本页、
 *       行右侧独立「明细 ↗」按钮下钻原始观测
 * ============================================================================ */

function BreakdownTable({
  dimension,
  scope,
  items,
  latencyCapMs = DEFAULT_LATENCY_CAP_MS,
  activeSemantics,
  focusedKey,
  keyMap,
  upstreamMap,
  credentialMap,
  profileMap,
  hasActiveFilters,
  onResetFilters,
  onToggleFocus,
  onDrillDown,
}: {
  dimension: AnalyticsBreakdownDimension;
  scope: string;
  items: AnalyticsBreakdownItem[];
  latencyCapMs?: number;
  activeSemantics: string;
  focusedKey: string;
  keyMap: Map<string, GatewayKey>;
  upstreamMap: Map<string, Upstream>;
  credentialMap: Map<string, Credential>;
  profileMap: Map<string, Profile>;
  hasActiveFilters: boolean;
  onResetFilters: () => void;
  onToggleFocus: (item: AnalyticsBreakdownItem) => void;
  onDrillDown: (item: AnalyticsBreakdownItem) => void;
}) {
  if (!items.length) {
    return (
      <Empty>
        <span>当前筛选条件下暂无该维度的排行数据</span>
        {hasActiveFilters && (
          <Button variant="outline" className="ml-2 !min-h-7 !px-2.5 !py-0.5 !text-xs" onClick={onResetFilters}>
            <RotateCcw size={12} />清空筛选
          </Button>
        )}
      </Empty>
    );
  }

  const maxCount = Math.max(1, ...items.map((x) => x.count));
  const totalCount = items.reduce((sum, x) => sum + x.count, 0);
  const isAttemptScope = scope === "attempt";
  const hasAttemptTelemetry =
    isAttemptScope ||
    items.some((item) => item.latency != null || item.tokens_per_sec != null || item.attempt_count != null);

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
            <th scope="col">{isAttemptScope ? "成功率 / 结果分布" : "成功率 / 一次成功 / 重试"}</th>
            <th scope="col">Token 用量</th>
            <th scope="col">{hasAttemptTelemetry ? "耗时（P50 / P95 / 均值）" : "总耗时（P50 / P95 / 均值）"}</th>
            {hasAttemptTelemetry && <th scope="col" className="text-right">流式速率</th>}
            <th scope="col" className="w-[1%] text-right">明细</th>
          </tr>
        </thead>
        <tbody>
          {items.map((item) => {
            const barPct = Math.max(2, Math.round((item.count / maxCount) * 100));
            const sharePct = formatPct(item.count, totalCount);
            const chosenGroup = activeSemantics
              ? item.groups.find((g) => g.semantics === activeSemantics) ?? item.groups[0]
              : item.groups[0];
            const usage: SemanticTokenMetrics | undefined = parseSemanticGroup(chosenGroup);
            const clickable = Boolean(item.key);
            const isFocused = Boolean(item.key && focusedKey === item.key);
            const hasItemLatency = Boolean(
              item.latency &&
              (item.latency.ttfb_samples > 0 || item.latency.ttft_samples > 0 || item.latency.duration_samples > 0),
            );
            return (
              <tr
                key={item.key || "__empty__"}
                style={isFocused ? { background: "color-mix(in srgb, var(--brand-soft) 65%, transparent)" } : undefined}
              >
                <td>
                  <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                    {clickable ? (
                      <button
                        type="button"
                        className="group inline-flex max-w-full items-center gap-1.5 rounded-[5px] px-1 py-0.5 -mx-1 text-left transition-colors hover:bg-muted/70 hover:text-primary"
                        aria-pressed={isFocused}
                        title={isFocused ? "点击取消本页聚焦筛选" : "点击在统计分析页内聚焦筛选该对象"}
                        onClick={() => onToggleFocus(item)}
                      >
                        {renderDimensionLabel(item.key)}
                      </button>
                    ) : (
                      renderDimensionLabel(item.key)
                    )}
                    {isFocused && (
                      <Badge tone="good" dot={false} className="!px-1.5 !py-0 !text-[10.5px]">
                        已聚焦
                      </Badge>
                    )}
                  </div>
                </td>
                <td>
                  <div className="grid gap-1">
                    <div className="mono-num flex items-baseline justify-between gap-2 text-xs">
                      <strong className="text-foreground">
                        {formatCount(item.count)}
                        {!isAttemptScope && item.attempt_count != null && item.attempt_count > 0 && item.attempt_count !== item.count && (
                          <span className="ml-1 text-[10.5px] font-normal text-muted-foreground" title="合并尝试总次数">
                            （{formatCount(item.attempt_count)} 次尝试）
                          </span>
                        )}
                      </strong>
                      <span className="text-[11px] text-muted-foreground">{sharePct}</span>
                    </div>
                    <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                      <div
                        className="h-full rounded-full"
                        style={{ width: `${barPct}%`, background: "var(--brand)" }}
                      />
                    </div>
                  </div>
                </td>
                <td className="mono-num whitespace-nowrap text-xs">
                  {isAttemptScope && item.outcomes ? (
                    <div className="grid gap-0.5">
                      <strong className="text-foreground">{formatSuccessRate(item.outcomes) ?? "—"}</strong>
                      <span className="text-[11px] text-muted-foreground">
                        2xx {formatCount(item.outcomes.success_2xx)}
                        {item.outcomes.rate_limited_429 > 0 ? ` · 429 ${formatCount(item.outcomes.rate_limited_429)}` : ""}
                        {item.outcomes.client_4xx > 0 ? ` · 4xx ${formatCount(item.outcomes.client_4xx)}` : ""}
                        {item.outcomes.server_or_transport > 0 ? ` · 5xx/传输 ${formatCount(item.outcomes.server_or_transport)}` : ""}
                        {item.outcomes.canceled > 0 ? ` · 取消 ${formatCount(item.outcomes.canceled)}` : ""}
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
                        {(item.retried_requests ?? 0) > 0 ? `（重试成功 ${formatCount(item.retry_recovered ?? 0)}）` : ""}
                      </span>
                    </div>
                  )}
                </td>
                <td className="mono-num whitespace-nowrap text-xs">
                  {usage ? (
                    <div className="grid gap-0.5">
                      <div className="flex flex-wrap items-baseline gap-1.5">
                        <strong className="text-foreground">{formatCompactNumber(usage.total)}</strong>
                        {usage.cacheRead > 0 && (
                          <span className="text-[11px]" style={{ color: "var(--good-fg)" }}>
                            缓存 {usage.cachePct.toFixed(1)}%
                          </span>
                        )}
                        {usage.reasoning > 0 && (
                          <span className="text-[11px]" style={{ color: "var(--analytics-rose)" }}>
                            思考 {formatCompactNumber(usage.reasoning)}
                          </span>
                        )}
                      </div>
                      <div className="text-[11px] text-muted-foreground" title="输入 / 输出 Token">
                        入 {formatCompactNumber(usage.totalInput)} · 出 {formatCompactNumber(usage.output)}
                        {item.groups.length > 1 ? ` · ${usageSemanticsLabels[usage.semantics] ?? usage.semantics}` : ""}
                      </div>
                    </div>
                  ) : (
                    <span className="text-muted-foreground">—</span>
                  )}
                </td>
                {(() => {
                  const durP50 = hasItemLatency && item.latency
                    ? (item.latency.duration_samples > 0 ? item.latency.duration_p50_ms : item.duration?.p50_ms)
                    : item.duration?.p50_ms;
                  const durP95 = hasItemLatency && item.latency
                    ? (item.latency.duration_samples > 0 ? item.latency.duration_p95_ms : item.duration?.p95_ms)
                    : item.duration?.p95_ms;
                  const durAvg = hasItemLatency && item.latency
                    ? (item.latency.duration_samples > 0 ? item.latency.duration_avg_ms : item.duration?.avg_ms)
                    : item.duration?.avg_ms;
                  const rowCapped = hasItemLatency && item.latency
                    ? [
                        item.latency.ttfb_p50_ms,
                        item.latency.ttfb_p95_ms,
                        item.latency.ttft_p50_ms,
                        item.latency.ttft_p95_ms,
                        durP50,
                        durP95,
                      ].some((v) => isLatencyCapped(v, latencyCapMs))
                    : [durP50, durP95].some((v) => isLatencyCapped(v, latencyCapMs));
                  const capTitle = rowCapped
                    ? `部分估算分位已触及直方图上限（${formatDurationMs(latencyCapMs)}），均值仍为精确计算`
                    : undefined;

                  return (
                    <td className="mono-num whitespace-nowrap text-xs text-muted-foreground" title={capTitle}>
                      {hasItemLatency && item.latency ? (
                        <div className="grid gap-0.5">
                          <div>
                            <span title="首响应头耗时（TTFB）">TTFB</span> {formatCappedLatency(item.latency.ttfb_p50_ms, latencyCapMs)}/{formatCappedLatency(item.latency.ttfb_p95_ms, latencyCapMs)}
                            {" · "}
                            <span title="首内容耗时（TTFT）">TTFT</span> {formatCappedLatency(item.latency.ttft_p50_ms, latencyCapMs)}/{formatCappedLatency(item.latency.ttft_p95_ms, latencyCapMs)}
                          </div>
                          <div>
                            总耗时{" "}
                            <strong className="text-foreground">
                              {formatCappedLatency(durP50, latencyCapMs)}
                            </strong>
                            /
                            {formatCappedLatency(durP95, latencyCapMs)}
                            <span className="ml-1 text-[11px]">
                              （均值 {formatDurationMs(durAvg)}）
                            </span>
                          </div>
                        </div>
                      ) : item.duration && item.duration.samples > 0 ? (
                        <div>
                          <strong className="text-foreground">{formatCappedLatency(durP50, latencyCapMs)}</strong>
                          {" / "}{formatCappedLatency(durP95, latencyCapMs)}
                          <span className="ml-1 text-[11px]">（均值 {formatDurationMs(durAvg)}）</span>
                        </div>
                      ) : (
                        <span>—</span>
                      )}
                    </td>
                  );
                })()}
                {hasAttemptTelemetry && (
                  <td className="mono-num whitespace-nowrap text-right text-xs font-medium text-foreground">
                    {formatTokensPerSec(item.tokens_per_sec) ?? <span className="text-muted-foreground">—</span>}
                  </td>
                )}
                <td className="whitespace-nowrap text-right">
                  {clickable ? (
                    <button
                      type="button"
                      className="button button-quiet !min-h-7 !px-2 !py-0.5 !text-xs whitespace-nowrap"
                      title="查看该对象的原始记录"
                      onClick={() => onDrillDown(item)}
                    >
                      查看明细 <ArrowUpRight size={12} />
                    </button>
                  ) : (
                    <span className="text-xs text-muted-foreground">—</span>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
