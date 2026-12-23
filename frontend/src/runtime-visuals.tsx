import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  Activity, AlertTriangle, ArrowUpRight, BarChart3, ChevronDown, ChevronUp,
  Clock3, Gauge, ListTree, RefreshCw,
} from "lucide-react";
import {
  useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import {
  APIError, blockScopeLabel, clearBodyForCooldown, clearCooldowns,
  cooldownTriggerLabel, formatDurationMs, formatSecondsLabel, formatSuccessRate,
  formatTokensPerSec, runtimeHealthQuery,
  type ActiveCooldown, type OutcomeCounts, type Protocol, type RuntimeBucket,
  type RuntimeCredential, type RuntimeFailureSummary, type RuntimeUpstream,
  type ShortWindowTarget, type TransportError, type TransportErrorDetail,
} from "./api";
import { operationNames, protocols } from "./configuration";
import { notifyError, toast } from "./feedback";
import { computeLatencyAxis } from "./observability-shared";
import {
  Badge, Button, Confirm, ErrorNotice, HelpTip, Panel, RefreshButton, ResourceReference,
} from "./ui";

// ---------------------------------------------------------------------------
// Unified Effective Health Semantics
// ---------------------------------------------------------------------------

type EffectiveHealthState = "suspended" | "degraded" | "normal" | "idle";

export type RuntimeHealthFilter = "all" | "unhealthy" | "cooling" | "active" | "idle";

type RuntimeEntryMetrics = Pick<
  RuntimeUpstream,
  | "health_tier"
  | "active_suspensions"
  | "active_cooldowns"
  | "in_flight"
  | "concurrency_limit"
  | "waiting_capacity"
  | "short_window"
  | "window"
>;

const effectiveHealthMeta: Record<
  EffectiveHealthState,
  { label: string; tone: "danger" | "warn" | "good" | "neutral"; title: string }
> = {
  suspended: {
    label: "已隔离",
    tone: "danger",
    title: "存在隔离目标，当前已暂停路由至被隔离目标",
  },
  degraded: {
    label: "降级",
    tone: "warn",
    title: "近期错误率或延迟触发降级，调度将降低该上游优先级",
  },
  normal: {
    label: "正常",
    tone: "good",
    title: "近 1 小时有真实请求且健康状态正常",
  },
  idle: {
    label: "空闲",
    tone: "neutral",
    title: "近 1 小时暂无调用记录",
  },
};

export function resolveEffectiveHealthState(
  entry?: Partial<RuntimeEntryMetrics>,
  extra?: { activeSuspensions?: number; activeCooldowns?: number },
): EffectiveHealthState {
  const suspensions = Math.max(entry?.active_suspensions ?? 0, extra?.activeSuspensions ?? 0);
  if (entry?.health_tier === "suspended" || suspensions > 0) return "suspended";
  if (entry?.health_tier === "degraded") return "degraded";
  const cooldowns = Math.max(entry?.active_cooldowns ?? 0, extra?.activeCooldowns ?? 0);
  const hasTrafficOrSignal =
    (entry?.window?.total ?? 0) > 0 ||
    (entry?.short_window?.sample_count ?? 0) > 0 ||
    (entry?.in_flight ?? 0) > 0 ||
    cooldowns > 0;
  return hasTrafficOrSignal ? "normal" : "idle";
}

function isRuntimeCompletelyIdle(
  entry?: RuntimeUpstream | RuntimeCredential,
  cooldownsCount = 0,
): boolean {
  if (!entry) return cooldownsCount === 0;
  if (entry.health_tier === "suspended" || entry.health_tier === "degraded") return false;
  if ((entry.active_suspensions ?? 0) > 0 || entry.active_cooldowns > 0 || cooldownsCount > 0) return false;
  if (entry.in_flight > 0 || (entry.waiting_capacity ?? 0) > 0) return false;
  if (entry.window.total > 0) return false;
  if ((entry.short_window?.sample_count ?? 0) > 0) return false;
  if ((entry.short_window_targets?.length ?? 0) > 0) return false;
  if (entry.last_call_at || entry.last_success_at || entry.last_failure) return false;
  return true;
}

export function matchesRuntimeHealthFilter(
  entry: RuntimeUpstream | RuntimeCredential | undefined,
  filter: RuntimeHealthFilter,
): boolean {
  if (filter === "all") return true;
  const state = resolveEffectiveHealthState(entry);
  switch (filter) {
    case "unhealthy":
      return state === "suspended" || state === "degraded";
    case "cooling":
      return (entry?.active_cooldowns ?? 0) > 0;
    case "active":
      return (
        (entry?.window.total ?? 0) > 0 ||
        (entry?.in_flight ?? 0) > 0 ||
        (entry?.short_window?.sample_count ?? 0) > 0
      );
    case "idle":
      return state === "idle";
  }
}

export function HealthStateBadge({
  state,
  className = "",
}: {
  state: EffectiveHealthState;
  className?: string;
}) {
  const meta = effectiveHealthMeta[state];
  return (
    <Badge
      tone={meta.tone}
      dot={state !== "idle"}
      title={meta.title}
      className={className}
    >
      {state === "idle" && <span aria-hidden className="badge-dot-hollow" />}
      {meta.label}
    </Badge>
  );
}

// ---------------------------------------------------------------------------
// Formatting & Drill-Down Helpers
// ---------------------------------------------------------------------------

function pad2(v: number): string {
  return String(v).padStart(2, "0");
}

function formatInteger(n: number): string {
  if (!Number.isFinite(n)) return "0";
  return Math.round(n).toLocaleString("en-US");
}

function formatErrorRatePct(rate: number): string {
  const pct = Math.max(0, Math.min(100, rate * 100));
  return `${pct >= 99.95 ? "100" : pct.toFixed(1).replace(/\.0$/, "")}%`;
}

function formatSharePct(part: number, total: number): string {
  if (total <= 0 || part <= 0) return "0%";
  const pct = (part / total) * 100;
  if (pct < 0.1) return "<0.1%";
  return `${pct >= 99.95 ? "100" : pct.toFixed(1).replace(/\.0$/, "")}%`;
}

function formatBucketClock(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function formatFullLocalTime(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

function formatRelativeTime(iso?: string, nowMs = Date.now()): string {
  if (!iso) return "—";
  const ts = Date.parse(iso);
  if (Number.isNaN(ts)) return iso;
  const diffSec = Math.max(0, Math.floor((nowMs - ts) / 1000));
  if (diffSec < 45) return "刚刚";
  if (diffSec < 3600) return `${Math.floor(diffSec / 60)} 分钟前`;
  if (diffSec < 86_400) return `${Math.floor(diffSec / 3600)} 小时前`;
  return `${Math.floor(diffSec / 86_400)} 天前`;
}

function buildDrillDownSearch(params: Record<string, string | undefined>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(params)) {
    const trimmed = v?.trim();
    if (trimmed) out[k] = trimmed;
  }
  return out;
}

const transportErrorLabels: Record<TransportError, string> = {
  connect: "连接失败",
  write: "发送失败",
  timeout: "请求超时",
  response: "读取响应失败",
  other: "传输错误",
};

const transportErrorDetailLabels: Record<TransportErrorDetail, string> = {
  dns: "DNS 解析失败",
  tls: "TLS 握手失败",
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

function formatTransportLabel(coarse?: string, detail?: string): { text: string; title: string } | undefined {
  const c = coarse?.trim() || "";
  const d = detail?.trim() || "";
  if (!c && !d) return undefined;
  const cLabel = c && Object.hasOwn(transportErrorLabels, c) ? transportErrorLabels[c as TransportError] : c;
  const dLabel = d && Object.hasOwn(transportErrorDetailLabels, d) ? transportErrorDetailLabels[d as TransportErrorDetail] : d;
  const text = dLabel && cLabel
    ? (dLabel === cLabel || d === c ? dLabel : `${cLabel} · ${dLabel}`)
    : (dLabel || cLabel);
  return { text, title: `传输错误：${[c, d].filter(Boolean).join(" / ")}` };
}

type LatencyMetricKey = "ttfb" | "ttft" | "duration";

const latencyMetricOrder: LatencyMetricKey[] = ["ttfb", "ttft", "duration"];

const latencyMetricMeta: Record<
  LatencyMetricKey,
  { key: LatencyMetricKey; label: string; title: string; color: string }
> = {
  ttfb: { key: "ttfb", label: "TTFB", title: "首响应头耗时（TTFB）", color: "var(--good-fg)" },
  ttft: { key: "ttft", label: "TTFT", title: "首内容耗时（TTFT）", color: "var(--runtime-ttft)" },
  duration: { key: "duration", label: "总耗时", title: "单次尝试总耗时", color: "var(--runtime-duration)" },
};

interface BucketLatencyStat {
  min: number;
  p50: number;
  p95: number;
  max: number;
  rawMin?: number;
  rawP95?: number;
  rawMax?: number;
  samples?: number;
  isSingle: boolean;
}

function finiteNonNegative(v: number | undefined): number | undefined {
  return v != null && Number.isFinite(v) && v >= 0 ? v : undefined;
}

function getBucketLatencyStat(
  bucket: RuntimeBucket | null,
  metric: LatencyMetricKey,
): BucketLatencyStat | null {
  if (!bucket) return null;
  let rawMin: number | undefined;
  let rawP50: number | undefined;
  let rawP95: number | undefined;
  let rawMax: number | undefined;
  let samples: number | undefined;

  if (metric === "ttfb") {
    rawMin = finiteNonNegative(bucket.ttfb_min_ms);
    rawP50 = finiteNonNegative(bucket.ttfb_p50_ms);
    rawP95 = finiteNonNegative(bucket.ttfb_p95_ms);
    rawMax = finiteNonNegative(bucket.ttfb_max_ms);
    samples = bucket.ttfb_samples;
  } else if (metric === "ttft") {
    rawMin = finiteNonNegative(bucket.ttft_min_ms);
    rawP50 = finiteNonNegative(bucket.ttft_p50_ms);
    rawP95 = finiteNonNegative(bucket.ttft_p95_ms);
    rawMax = finiteNonNegative(bucket.ttft_max_ms);
    samples = bucket.ttft_samples;
  } else {
    rawMin = finiteNonNegative(bucket.duration_min_ms);
    rawP50 = finiteNonNegative(bucket.duration_p50_ms);
    rawP95 = finiteNonNegative(bucket.duration_p95_ms);
    rawMax = finiteNonNegative(bucket.duration_max_ms);
    samples = bucket.duration_samples;
  }

  if (rawP50 == null) return null;
  const min = Math.min(rawMin ?? rawP50, rawP50);
  const p95 = Math.max(rawP95 ?? rawP50, rawP50);
  const max = Math.max(rawMax ?? p95, p95);
  const isSingle = samples === 1 || (min === max && rawP50 === p95);

  return {
    min,
    p50: rawP50,
    p95,
    max,
    rawMin,
    rawP95,
    rawMax,
    samples,
    isSingle,
  };
}

function niceEvenCountMax(maxVal: number): number {
  if (!Number.isFinite(maxVal) || maxVal <= 4) return 4;
  if (maxVal <= 6) return 6;
  if (maxVal <= 8) return 8;
  if (maxVal <= 10) return 10;
  const mag = Math.pow(10, Math.floor(Math.log10(maxVal)));
  const norm = maxVal / mag;
  const nice =
    norm <= 1 ? 1 : norm <= 2 ? 2 : norm <= 4 ? 4 : norm <= 5 ? 5 : norm <= 8 ? 8 : 10;
  const result = nice * mag;
  return result % 2 === 0 ? result : result + 1;
}

function formatAxisCount(val: number): string {
  if (!Number.isFinite(val) || val <= 0) return "0";
  if (val >= 1_000_000) return `${(val / 1_000_000).toFixed(1).replace(/\.0$/, "")}M`;
  if (val >= 10_000) return `${(val / 1_000).toFixed(1).replace(/\.0$/, "")}k`;
  return String(Math.round(val));
}

interface StackedSegmentLayout {
  key: string;
  color: string;
  topOffset: number;
  height: number;
}

export function computeStackedSegments(
  segments: { key: string; count: number; color: string }[],
  totalHeightPx: number,
  maxHeightPx: number,
  minSegPx = 2.5,
): StackedSegmentLayout[] {
  if (segments.length === 0) return [];
  const segSum = segments.reduce((acc, s) => acc + s.count, 0);
  if (segSum <= 0) return [];

  const effectiveMin = Math.min(minSegPx, maxHeightPx / segments.length);
  const clampedTotal = Math.min(maxHeightPx, Math.max(totalHeightPx, segments.length * effectiveMin));

  const heights = new Array<number>(segments.length).fill(0);
  const pinned = new Array<boolean>(segments.length).fill(false);
  let remainingH = clampedTotal;
  let remainingCount = segSum;

  for (let iter = 0; iter < segments.length; iter++) {
    let newlyPinned = false;
    for (let i = 0; i < segments.length; i++) {
      if (pinned[i]) continue;
      const share = remainingCount > 0 ? (segments[i].count / remainingCount) * remainingH : 0;
      if (share < effectiveMin) {
        heights[i] = effectiveMin;
        pinned[i] = true;
        remainingH -= effectiveMin;
        remainingCount -= segments[i].count;
        newlyPinned = true;
      }
    }
    if (!newlyPinned) break;
  }

  for (let i = 0; i < segments.length; i++) {
    if (!pinned[i]) {
      heights[i] =
        remainingCount > 0
          ? (segments[i].count / remainingCount) * Math.max(0, remainingH)
          : effectiveMin;
    }
  }

  let cursor = 0;
  return segments.map((seg, i) => {
    const h = heights[i];
    cursor += h;
    return { key: seg.key, color: seg.color, topOffset: cursor, height: h };
  });
}

function buildTopRoundedBarPath(
  x: number,
  topY: number,
  width: number,
  height: number,
  radius: number,
): string {
  const bottomY = topY + height;
  const r = Math.max(0, Math.min(radius, width / 2, height));
  if (r <= 0) {
    return `M ${x} ${bottomY} L ${x} ${topY} L ${x + width} ${topY} L ${x + width} ${bottomY} Z`;
  }
  return [
    `M ${x} ${bottomY}`,
    `L ${x} ${topY + r}`,
    `A ${r} ${r} 0 0 1 ${x + r} ${topY}`,
    `L ${x + width - r} ${topY}`,
    `A ${r} ${r} 0 0 1 ${x + width} ${topY + r}`,
    `L ${x + width} ${bottomY}`,
    "Z",
  ].join(" ");
}

export function StackedBarGroup({
  x,
  width,
  yZero,
  segments,
  opacity,
  transition = "opacity 120ms ease",
  topRadius = 2,
}: {
  x: number;
  width: number;
  yZero: number;
  segments: StackedSegmentLayout[];
  opacity: number;
  transition?: string;
  topRadius?: number;
}) {
  const rawId = useId();
  if (segments.length === 0 || width <= 0) return null;

  const totalHeight = segments[segments.length - 1].topOffset;
  if (totalHeight <= 0) return null;

  const topY = yZero - totalHeight;
  const effectiveRadius = Math.max(0, Math.min(topRadius, width / 2, totalHeight));
  const clipId = `stacked-bar-clip-${rawId.replace(/[^a-zA-Z0-9_-]/g, "")}`;

  return (
    <g style={{ opacity, transition }}>
      {effectiveRadius > 0 && (
        <defs>
          <clipPath id={clipId}>
            <path d={buildTopRoundedBarPath(x, topY, width, totalHeight, effectiveRadius)} />
          </clipPath>
        </defs>
      )}
      <g clipPath={effectiveRadius > 0 ? `url(#${clipId})` : undefined}>
        {segments.map((seg, segIdx) => {
          const nextSeg = segments[segIdx + 1];
          const overlap = nextSeg ? Math.min(0.6, nextSeg.height * 0.5) : 0;
          return (
            <rect
              key={seg.key}
              x={x}
              y={yZero - seg.topOffset - overlap}
              width={width}
              height={seg.height + overlap}
              fill={seg.color}
            />
          );
        })}
      </g>
    </g>
  );
}

function normalizeBuckets12(buckets?: RuntimeBucket[]): (RuntimeBucket | null)[] {
  if (!buckets || buckets.length === 0) {
    return Array.from({ length: 12 }, () => null);
  }
  if (buckets.length === 12) return buckets;
  if (buckets.length > 12) return buckets.slice(-12);
  const padCount = 12 - buckets.length;
  return [...Array.from({ length: padCount }, () => null), ...buckets];
}

// ---------------------------------------------------------------------------
// Portal Floating Tooltip (immune to overflow-x-auto clipping)
// ---------------------------------------------------------------------------

interface TooltipAnchor {
  rect: DOMRect;
  content: ReactNode;
}

export function FloatingPortalTooltip({ anchor }: { anchor: TooltipAnchor | null }) {
  const ref = useRef<HTMLDivElement>(null);
  const [pos, setPos] = useState<{ left: number; top: number; ready: boolean }>({
    left: -9999,
    top: -9999,
    ready: false,
  });

  useLayoutEffect(() => {
    if (!anchor || !ref.current) return;
    const tipRect = ref.current.getBoundingClientRect();
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    const margin = 10;
    const gap = 8;

    let left = anchor.rect.left + anchor.rect.width / 2 - tipRect.width / 2;
    left = Math.max(margin, Math.min(vw - tipRect.width - margin, left));

    let top = anchor.rect.top - tipRect.height - gap;
    if (top < margin) {
      top = Math.min(vh - tipRect.height - margin, anchor.rect.bottom + gap);
    }

    setPos({ left, top, ready: true });
  }, [anchor]);

  if (!anchor || typeof document === "undefined") return null;

  return createPortal(
    <div
      ref={ref}
      role="tooltip"
      className="runtime-tooltip"
      style={{
        left: `${Math.round(pos.left)}px`,
        top: `${Math.round(pos.top)}px`,
        opacity: pos.ready ? 1 : 0,
      }}
    >
      {anchor.content}
    </div>,
    document.body,
  );
}

export function usePortalTooltip() {
  const [anchor, setAnchor] = useState<TooltipAnchor | null>(null);

  const show = useCallback((el: Element, content: ReactNode) => {
    setAnchor({ rect: el.getBoundingClientRect(), content });
  }, []);

  const hide = useCallback(() => {
    setAnchor(null);
  }, []);

  useEffect(() => {
    if (!anchor) return;
    const dismiss = () => setAnchor(null);
    window.addEventListener("scroll", dismiss, true);
    window.addEventListener("resize", dismiss);
    return () => {
      window.removeEventListener("scroll", dismiss, true);
      window.removeEventListener("resize", dismiss);
    };
  }, [anchor]);

  return { anchor, show, hide };
}

function BucketTooltipContent({
  bucket,
  clickable,
  showShares = false,
  highlightMetric,
}: {
  bucket: RuntimeBucket | null;
  clickable: boolean;
  showShares?: boolean;
  highlightMetric?: LatencyMetricKey;
}) {
  if (!bucket) {
    return (
      <div className="min-w-44 text-[11.5px] text-muted-foreground">
        <div className="font-medium text-foreground">近 1 小时时段</div>
        <div className="mt-1">该时段暂无调用记录</div>
      </div>
    );
  }

  const rate = formatSuccessRate(bucket);
  const rows = [
    { label: "2xx 正常", count: bucket.success_2xx, color: "var(--good-fg)" },
    { label: "429 限流", count: bucket.rate_limited_429, color: "var(--warn-fg)" },
    { label: "其他 4xx", count: bucket.client_4xx, color: "var(--runtime-4xx)" },
    { label: "5xx/传输", count: bucket.server_or_transport, color: "var(--danger-fg)" },
    { label: "客户端取消", count: bucket.canceled, color: "var(--muted-fg)" },
  ];
  const latencyEntries = latencyMetricOrder.map((key) => ({
    meta: latencyMetricMeta[key],
    stat: getBucketLatencyStat(bucket, key),
  }));
  const hasLatency = latencyEntries.some((entry) => entry.stat != null);
  const hasExtendedLatency = latencyEntries.some(
    ({ stat }) =>
      stat != null &&
      (stat.rawMin != null ||
        stat.rawP95 != null ||
        stat.rawMax != null ||
        stat.samples != null),
  );

  return (
    <div
      className={
        "mono-num grid gap-1.5 text-[11.5px] " +
        (hasExtendedLatency
          ? "min-w-[17.5rem] max-w-[min(calc(100vw-24px),23rem)]"
          : "min-w-52 max-w-[min(calc(100vw-24px),17.5rem)]")
      }
    >
      <div className="flex items-center justify-between gap-3 border-b border-border pb-1">
        <span className="font-semibold text-foreground">
          {formatBucketClock(bucket.start)} – {formatBucketClock(bucket.end)}
        </span>
        <span className="text-muted-foreground">
          共 <strong className="text-foreground">{formatInteger(bucket.total)}</strong> 次
          {rate ? ` · ${rate}` : ""}
        </span>
      </div>

      {bucket.total === 0 ? (
        <div className="text-muted-foreground">该 5 分钟时段内暂无调用记录</div>
      ) : (
        <>
          <div className="grid gap-0.5">
            {rows.map((r) => (
              <div
                key={r.label}
                className={
                  "flex items-center justify-between gap-4 " +
                  (r.count > 0 ? "text-foreground" : "text-muted-foreground/60")
                }
              >
                <span className="inline-flex items-center gap-1.5">
                  <span
                    aria-hidden
                    className="inline-block size-2 rounded-[2px]"
                    style={{ background: r.color, opacity: r.count > 0 ? 1 : 0.35 }}
                  />
                  <span>{r.label}</span>
                </span>
                <span className={r.count > 0 ? "font-medium" : ""}>
                  {formatInteger(r.count)}
                  {showShares && r.count > 0 && (
                    <span className="ml-1 text-[10.5px] text-muted-foreground">
                      ({formatSharePct(r.count, bucket.total)})
                    </span>
                  )}
                </span>
              </div>
            ))}
          </div>

          {hasLatency && (
            hasExtendedLatency ? (
              <div className="grid gap-0.5 border-t border-border pt-1.5">
                <div className="grid grid-cols-[minmax(4.3rem,auto)_repeat(4,minmax(2.4rem,1fr))] items-center gap-x-2 px-1 text-[10px] text-muted-foreground">
                  <span>延迟分位</span>
                  <span className="text-right">Min</span>
                  <span className="text-right">P50</span>
                  <span className="text-right">P95</span>
                  <span className="text-right">Max</span>
                </div>
                {latencyEntries.map(({ meta, stat }) => {
                  const isHighlighted = highlightMetric === meta.key;
                  return (
                    <div
                      key={meta.key}
                      className={
                        "grid grid-cols-[minmax(4.3rem,auto)_repeat(4,minmax(2.4rem,1fr))] items-center gap-x-2 rounded-[4px] px-1 py-0.5 text-[10.5px] " +
                        (isHighlighted
                          ? "bg-muted/80 text-foreground"
                          : stat
                            ? "text-foreground"
                            : "text-muted-foreground/55")
                      }
                      style={
                        isHighlighted
                          ? { boxShadow: `inset 2px 0 0 ${meta.color}` }
                          : undefined
                      }
                    >
                      <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
                        <span
                          aria-hidden
                          className="inline-block size-1.5 shrink-0 rounded-full"
                          style={{ background: meta.color, opacity: stat ? 1 : 0.35 }}
                        />
                        <span className={isHighlighted ? "font-semibold text-foreground" : stat ? "text-muted-foreground" : ""}>
                          {meta.label}
                        </span>
                        {stat?.samples != null && stat.samples > 1 && (
                          <span className="text-[9.5px] text-muted-foreground/80">
                            ({formatInteger(stat.samples)})
                          </span>
                        )}
                      </span>
                      {!stat ? (
                        <span className="col-span-4 text-right text-muted-foreground/55">—</span>
                      ) : stat.samples === 1 ? (
                        <span className="col-span-4 text-right">
                          <strong className="font-semibold text-foreground">
                            {formatDurationMs(stat.p50)}
                          </strong>
                          <span className="ml-1 text-[10px] text-muted-foreground">（单样本）</span>
                        </span>
                      ) : (
                        <>
                          <span className="text-right text-muted-foreground">
                            {stat.rawMin != null ? formatDurationMs(stat.rawMin) : "—"}
                          </span>
                          <span className="text-right font-semibold text-foreground">
                            {formatDurationMs(stat.p50)}
                          </span>
                          <span className="text-right text-foreground/90">
                            {stat.rawP95 != null ? formatDurationMs(stat.rawP95) : "—"}
                          </span>
                          <span className="text-right text-muted-foreground">
                            {stat.rawMax != null ? formatDurationMs(stat.rawMax) : "—"}
                          </span>
                        </>
                      )}
                    </div>
                  );
                })}
              </div>
            ) : (
              <div className="grid grid-cols-3 gap-1.5 border-t border-border pt-1.5 text-[11px]">
                {latencyEntries.map(({ meta, stat }) => {
                  const isHighlighted = highlightMetric === meta.key;
                  return (
                    <div
                      key={meta.key}
                      className={
                        "rounded-[4px] px-1.5 py-0.5 " +
                        (isHighlighted ? "bg-muted/80" : "")
                      }
                    >
                      <div className={isHighlighted ? "font-semibold text-foreground" : "text-muted-foreground"}>
                        {meta.label} P50
                      </div>
                      <div className="font-medium text-foreground">
                        {formatDurationMs(stat?.p50)}
                      </div>
                    </div>
                  );
                })}
              </div>
            )
          )}

          {clickable && (
            <div className="border-t border-border pt-1 text-[11px] font-medium" style={{ color: "var(--brand)" }}>
              点击查看该时段明细 ↗
            </div>
          )}
        </>
      )}
    </div>
  );
}

// ---------------------------------------------------------------------------
// 12-Slot Mini Status Pills (List & Overview Tables)
// ---------------------------------------------------------------------------

interface PillVisual {
  kind: "empty" | "solid" | "split";
  color?: string;
  capColor?: string;
  capPx?: number;
}

function resolvePillVisual(bucket: RuntimeBucket | null, pillHeightPx: number): PillVisual {
  if (!bucket || bucket.total <= 0) return { kind: "empty" };
  const nonCanceled = Math.max(0, bucket.total - bucket.canceled);
  const err5xx = bucket.server_or_transport;
  const err4xx = bucket.rate_limited_429 + bucket.client_4xx;

  if (err5xx > 0) {
    if (bucket.success_2xx === 0 || (nonCanceled > 0 && err5xx / nonCanceled >= 0.5)) {
      return { kind: "solid", color: "var(--danger-fg)" };
    }
    const errRatio = (err5xx + err4xx) / Math.max(1, nonCanceled);
    const capPx = Math.max(4, Math.min(pillHeightPx - 4, Math.round(errRatio * pillHeightPx)));
    return { kind: "split", color: "var(--good-fg)", capColor: "var(--danger-fg)", capPx };
  }

  if (err4xx > 0) {
    if (bucket.success_2xx === 0 || (nonCanceled > 0 && err4xx / nonCanceled >= 0.5)) {
      return { kind: "solid", color: "var(--warn-fg)" };
    }
    const errRatio = err4xx / Math.max(1, nonCanceled);
    const capPx = Math.max(4, Math.min(pillHeightPx - 4, Math.round(errRatio * pillHeightPx)));
    return { kind: "split", color: "var(--good-fg)", capColor: "var(--warn-fg)", capPx };
  }

  if (bucket.success_2xx > 0) {
    return { kind: "solid", color: "var(--good-fg)" };
  }
  return { kind: "solid", color: "var(--muted-fg)" };
}

export function RuntimeStatusPills({
  buckets,
  upstreamId,
  credentialId,
  width = 84,
  height = 16,
  interactive = true,
}: {
  buckets?: RuntimeBucket[];
  upstreamId?: string;
  credentialId?: string;
  width?: number;
  height?: number;
  interactive?: boolean;
}) {
  const navigate = useNavigate();
  const tooltip = usePortalTooltip();
  const slots = useMemo(() => normalizeBuckets12(buckets), [buckets]);

  function openBucket(bucket: RuntimeBucket) {
    if (!interactive || bucket.total <= 0) return;
    tooltip.hide();
    void navigate({
      to: "/$category",
      params: { category: "observations" },
      search: buildDrillDownSearch({
        view: "attempt",
        upstream_id: upstreamId,
        credential_id: credentialId,
        since: bucket.start,
        until: bucket.end,
      }) as never,
    });
  }

  return (
    <>
      <div
        className="flex shrink-0 items-stretch gap-[2px]"
        style={{ width: `${width}px`, height: `${height}px` }}
        aria-label="近 1 小时 12 格状态颗粒条（由旧到新）"
      >
        {slots.map((bucket, idx) => {
          const visual = resolvePillVisual(bucket, height);
          const hasData = !!bucket && bucket.total > 0;
          const canClick = interactive && hasData;
          const key = bucket ? bucket.start : `empty-${idx}`;

          const pillInner =
            visual.kind === "split" ? (
              <span className="flex size-full flex-col overflow-hidden rounded-[2.5px]">
                <span
                  style={{
                    height: `${visual.capPx}px`,
                    background: visual.capColor,
                    flexShrink: 0,
                  }}
                />
                <span style={{ flex: 1, background: visual.color }} />
              </span>
            ) : null;

          if (canClick && bucket) {
            const aria = `${formatBucketClock(bucket.start)} 至 ${formatBucketClock(bucket.end)}，共 ${bucket.total} 次调用，点击查看明细`;
            return (
              <button
                key={key}
                type="button"
                aria-label={aria}
                className="flex-1 rounded-[2.5px] p-0 transition-opacity duration-100 hover:opacity-75 focus-visible:outline-1"
                style={
                  visual.kind === "solid"
                    ? { background: visual.color }
                    : undefined
                }
                onMouseEnter={(e) =>
                  tooltip.show(e.currentTarget, <BucketTooltipContent bucket={bucket} clickable />)
                }
                onMouseLeave={tooltip.hide}
                onFocus={(e) =>
                  tooltip.show(e.currentTarget, <BucketTooltipContent bucket={bucket} clickable />)
                }
                onBlur={tooltip.hide}
                onClick={(e) => {
                  e.stopPropagation();
                  openBucket(bucket);
                }}
              >
                {pillInner}
              </button>
            );
          }

          return (
            <div
              key={key}
              className={
                "flex-1 rounded-[2.5px] " +
                (visual.kind === "empty" ? "runtime-pill-empty" : "")
              }
              style={
                visual.kind === "solid"
                  ? { background: visual.color }
                  : undefined
              }
              onMouseEnter={(e) =>
                tooltip.show(e.currentTarget, <BucketTooltipContent bucket={bucket} clickable={false} />)
              }
              onMouseLeave={tooltip.hide}
            >
              {pillInner}
            </div>
          );
        })}
      </div>
      <FloatingPortalTooltip anchor={tooltip.anchor} />
    </>
  );
}

// ---------------------------------------------------------------------------
// List Column: RuntimeSummaryCell
// ---------------------------------------------------------------------------

function ConcurrencyChip({
  inFlight,
  limit,
  waiting,
}: {
  inFlight: number;
  limit: number;
  waiting: number;
}) {
  const ratio = limit > 0 ? Math.min(1, inFlight / limit) : 0;
  const toneColor =
    limit > 0 && ratio >= 1
      ? "var(--danger-fg)"
      : limit > 0 && ratio >= 0.8
        ? "var(--warn-fg)"
        : inFlight > 0
          ? "var(--good-fg)"
          : undefined;

  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <span
        className="mono-num inline-flex items-center gap-1 text-[11.5px]"
        style={toneColor ? { color: toneColor } : undefined}
        title={limit > 0 ? `进行中 ${inFlight} / 上限 ${limit}` : `当前进行中 ${inFlight}`}
      >
        <span className={inFlight > 0 ? "font-semibold" : "text-muted-foreground"}>
          {limit > 0 ? `${inFlight}/${limit}` : `进行中 ${inFlight}`}
        </span>
        {limit > 0 && (
          <span
            aria-hidden
            className="runtime-pill-empty inline-block h-[4px] w-5 overflow-hidden rounded-full"
          >
            <span
              className="block h-full rounded-full"
              style={{
                width: `${Math.round(ratio * 100)}%`,
                background: toneColor ?? "var(--muted-fg)",
              }}
            />
          </span>
        )}
      </span>
      {waiting > 0 && (
        <Badge
          tone="warn"
          size="sm"
          className="mono-num"
          title="等待并发槽位的请求数（多候选同时监听时可能存在重叠计数）"
        >
          排队 {waiting}
        </Badge>
      )}
    </span>
  );
}

export function RuntimeSummaryCell({
  kind,
  id,
  upstreamId,
}: {
  kind: "upstream" | "credential";
  id: string;
  upstreamId?: string;
}) {
  const query = useQuery(runtimeHealthQuery({ includeBuckets: true }));

  if (query.isLoading) {
    return (
      <div className="flex items-center gap-2.5">
        <RuntimeStatusPills interactive={false} />
        <span className="text-xs text-muted-foreground">—</span>
      </div>
    );
  }
  if (query.error || !query.data) {
    return <span className="text-xs text-muted-foreground">—</span>;
  }

  const entry = kind === "upstream"
    ? query.data.upstreams.find((u) => u.upstream_id === id)
    : query.data.credentials.find((c) => c.credential_id === id);

  const effectiveUpstreamId = kind === "upstream"
    ? id
    : (entry && "upstream_id" in entry ? entry.upstream_id : upstreamId);
  const effectiveCredentialId = kind === "credential" ? id : undefined;

  if (!entry) {
    return (
      <div className="flex items-center gap-2.5">
        <RuntimeStatusPills
          upstreamId={effectiveUpstreamId}
          credentialId={effectiveCredentialId}
          interactive={false}
        />
        <span
          className="text-xs text-muted-foreground"
          title={effectiveHealthMeta.idle.title}
        >
          空闲
        </span>
      </div>
    );
  }

  const state = resolveEffectiveHealthState(entry);
  const suspensions = entry.active_suspensions ?? 0;
  const waiting = entry.waiting_capacity ?? 0;
  const rate = formatSuccessRate(entry.window);
  const windowLabel = formatSecondsLabel(query.data.window_seconds);
  const hasCalls = entry.window.total > 0;
  const showConcurrency = entry.in_flight > 0 || entry.concurrency_limit > 0 || waiting > 0;

  const nonCanceled = entry.window.total - entry.window.canceled;
  const ratePct = nonCanceled > 0 ? (entry.window.success_2xx / nonCanceled) * 100 : null;
  const rateTone =
    ratePct == null
      ? "neutral"
      : entry.window.server_or_transport > 0 && (entry.window.success_2xx === 0 || ratePct < 90)
        ? "danger"
        : entry.window.server_or_transport > 0 || entry.window.rate_limited_429 > 0 || entry.window.client_4xx > 0
          ? "warn"
          : "good";

  const rateTextClass =
    rateTone === "danger"
      ? "font-medium text-danger"
      : rateTone === "warn"
        ? "font-medium text-warn"
        : rateTone === "good"
          ? "font-medium text-good"
          : "font-medium text-foreground";

  const completelyQuiet =
    state === "idle" &&
    !hasCalls &&
    entry.in_flight === 0 &&
    waiting === 0 &&
    entry.active_cooldowns === 0;

  return (
    <div className="flex min-w-[210px] items-center gap-2.5 text-xs">
      <RuntimeStatusPills
        buckets={entry.buckets}
        upstreamId={effectiveUpstreamId}
        credentialId={effectiveCredentialId}
      />
      <div className="flex min-w-0 flex-wrap items-center gap-1.5">
        {state === "suspended" && (
          <Badge tone="danger" dot size="sm" className="mono-num">
            {suspensions > 1 ? `隔离 ${suspensions}` : "已隔离"}
          </Badge>
        )}
        {state === "degraded" && <Badge tone="warn" dot size="sm">降级</Badge>}
        {entry.active_cooldowns > 0 && (
          <Badge tone="warn" size="sm" className="mono-num">
            冷却 {entry.active_cooldowns}
          </Badge>
        )}
        {showConcurrency && (
          <ConcurrencyChip
            inFlight={entry.in_flight}
            limit={entry.concurrency_limit}
            waiting={waiting}
          />
        )}
        {hasCalls ? (
          rate != null ? (
            <span
              className="mono-num whitespace-nowrap"
              title={`近 ${windowLabel}：共 ${entry.window.total} 次，2xx ${entry.window.success_2xx}，429 ${entry.window.rate_limited_429}，4xx ${entry.window.client_4xx}，5xx/传输 ${entry.window.server_or_transport}，取消 ${entry.window.canceled}`}
            >
              <span className={rateTextClass}>{rate}</span>
              <span className="text-muted-foreground">（{formatInteger(entry.window.total)}）</span>
            </span>
          ) : (
            <span className="mono-num text-muted-foreground">
              仅取消（{formatInteger(entry.window.canceled)}）
            </span>
          )
        ) : completelyQuiet ? (
          <span
            className="text-muted-foreground"
            title={effectiveHealthMeta.idle.title}
          >
            空闲
          </span>
        ) : null}
      </div>
    </div>
  );
}

// ---------------------------------------------------------------------------
// Detail Page 12x5m Linked Dual Charts (Outcomes Stacked Bars + Latency Range Bars)
// ---------------------------------------------------------------------------

const outcomeLegendItems = [
  { label: "2xx 正常", color: "var(--good-fg)" },
  { label: "429 限流", color: "var(--warn-fg)" },
  { label: "其他 4xx", color: "var(--runtime-4xx)" },
  { label: "5xx/传输", color: "var(--danger-fg)" },
  { label: "取消", color: "var(--muted-fg)" },
];

function useMeasuredWidth(defaultWidth = 460, minWidth = 240) {
  const containerRef = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState<number>(defaultWidth);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;
    const updateWidth = (rawW: number) => {
      if (!Number.isFinite(rawW) || rawW <= 0) return;
      const next = Math.max(minWidth, Math.round(rawW));
      setWidth((prev) => (prev === next ? prev : next));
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
  }, [minWidth]);

  return [containerRef, width] as const;
}

function RuntimeBucketChart({
  buckets,
  windowLabel,
  bucketLabel,
  upstreamId,
  credentialId,
}: {
  buckets?: RuntimeBucket[];
  windowLabel?: string;
  bucketLabel?: string;
  upstreamId?: string;
  credentialId?: string;
}) {
  const navigate = useNavigate();
  const tooltip = usePortalTooltip();
  const [outcomeContainerRef, outcomeSvgW] = useMeasuredWidth(460, 240);
  const [latencyContainerRef, latencySvgW] = useMeasuredWidth(460, 240);
  const [selectedMetric, setSelectedMetric] = useState<LatencyMetricKey | null>(null);
  const [hoverIdx, setHoverIdx] = useState<number | null>(null);

  useEffect(() => {
    setSelectedMetric(null);
    setHoverIdx(null);
  }, [upstreamId, credentialId]);

  const slots = useMemo(() => normalizeBuckets12(buckets), [buckets]);
  const visibleBuckets = useMemo(
    () => slots.filter((b): b is RuntimeBucket => b != null),
    [slots],
  );

  const hasOutcomeData = useMemo(
    () => slots.some((b) => b != null && b.total > 0),
    [slots],
  );
  const outcomeMaxRaw = useMemo(
    () => Math.max(0, ...slots.map((b) => b?.total ?? 0)),
    [slots],
  );
  const outcomeYMax = niceEvenCountMax(outcomeMaxRaw);

  const metricHasSamples = useMemo(
    () => ({
      ttfb: slots.some((b) => getBucketLatencyStat(b, "ttfb") != null),
      ttft: slots.some((b) => getBucketLatencyStat(b, "ttft") != null),
      duration: slots.some((b) => getBucketLatencyStat(b, "duration") != null),
    }),
    [slots],
  );
  const hasAnyLatencyData =
    metricHasSamples.ttfb || metricHasSamples.ttft || metricHasSamples.duration;

  const activeMetric: LatencyMetricKey = useMemo(() => {
    if (selectedMetric != null) return selectedMetric;
    if (metricHasSamples.ttfb) return "ttfb";
    if (metricHasSamples.ttft) return "ttft";
    if (metricHasSamples.duration) return "duration";
    return "ttfb";
  }, [selectedMetric, metricHasSamples]);

  const activeMetricMeta = latencyMetricMeta[activeMetric];
  const metricColor = activeMetricMeta.color;

  const latencyStats = useMemo(
    () => slots.map((b) => getBucketLatencyStat(b, activeMetric)),
    [slots, activeMetric],
  );
  const hasActiveMetricData = metricHasSamples[activeMetric];

  const latencyMaxRaw = useMemo(
    () =>
      Math.max(
        0,
        ...latencyStats.map((stat) => (stat ? stat.max : 0)),
      ),
    [latencyStats],
  );
  const { yMax: latencyYMax, ticks: latencyYTicks } = useMemo(
    () => computeLatencyAxis(latencyMaxRaw, 2),
    [latencyMaxRaw],
  );

  const firstClock = visibleBuckets.length > 0 ? formatBucketClock(visibleBuckets[0].start) : "—";
  const midBucket =
    visibleBuckets.length > 2
      ? visibleBuckets[Math.floor(visibleBuckets.length / 2)]
      : undefined;
  const midClock = midBucket ? formatBucketClock(midBucket.start) : "";
  const lastClock =
    visibleBuckets.length > 0
      ? formatBucketClock(visibleBuckets[visibleBuckets.length - 1].end)
      : "—";

  function drillDownBucket(bucket: RuntimeBucket | null) {
    if (!bucket || bucket.total <= 0) return;
    tooltip.hide();
    void navigate({
      to: "/$category",
      params: { category: "observations" },
      search: buildDrillDownSearch({
        view: "attempt",
        upstream_id: upstreamId,
        credential_id: credentialId,
        since: bucket.start,
        until: bucket.end,
      }) as never,
    });
  }

  // Shared SVG vertical geometry so both baselines line up horizontally; widths are 1:1 CSS pixels via ResizeObserver
  const svgH = 156;
  const padTop = 14;
  const padBottom = 24;
  const padRight = 12;
  const plotH = svgH - padTop - padBottom;
  const yZero = padTop + plotH;

  // Left chart: outcome counts
  const outcomePadLeft = 38;
  const outcomePlotW = Math.max(80, outcomeSvgW - outcomePadLeft - padRight);
  const outcomeSlotStepX = outcomePlotW / slots.length;
  const barW = Math.min(20, Math.max(6, outcomeSlotStepX * 0.48));
  const outcomeCenterX = (idx: number) =>
    outcomePadLeft + idx * outcomeSlotStepX + outcomeSlotStepX / 2;
  const toCountY = (val: number) =>
    padTop + plotH - (Math.max(0, val) / outcomeYMax) * plotH;

  // Right chart: latency distribution
  const latencyPadLeft = 48;
  const latencyPlotW = Math.max(80, latencySvgW - latencyPadLeft - padRight);
  const latencySlotStepX = latencyPlotW / slots.length;
  const boxW = Math.min(18, Math.max(6, latencySlotStepX * 0.42));
  const capW = Math.min(12, boxW * 0.65);
  const latencyCenterX = (idx: number) =>
    latencyPadLeft + idx * latencySlotStepX + latencySlotStepX / 2;
  const toLatencyY = (val: number) =>
    padTop + plotH - (Math.max(0, val) / latencyYMax) * plotH;

  const p50TrendPath = useMemo(() => {
    let d = "";
    let penDown = false;
    for (let i = 0; i < latencyStats.length; i++) {
      const stat = latencyStats[i];
      if (!stat) {
        penDown = false;
        continue;
      }
      const x = (latencyPadLeft + i * latencySlotStepX + latencySlotStepX / 2).toFixed(1);
      const y = (padTop + plotH - (Math.max(0, stat.p50) / latencyYMax) * plotH).toFixed(1);
      d += penDown ? ` L${x},${y}` : ` M${x},${y}`;
      penDown = true;
    }
    return d;
  }, [latencyStats, latencyYMax, latencySlotStepX, plotH]);

  function clearChartHover() {
    setHoverIdx(null);
    tooltip.hide();
  }

  return (
    <>
      <div className="grid grid-cols-1 divide-y divide-border border-b border-border last:border-b-0 lg:grid-cols-2 lg:divide-x lg:divide-y-0">
        {/* Left Section: Outcome Distribution (SVG Slim Stacked Bars) */}
        <div className="flex min-w-0 flex-col gap-2 px-4.5 py-3.5">
          <div className="flex min-h-[28px] flex-wrap items-center justify-between gap-x-2 gap-y-0.5">
            <div className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
              <span className="text-xs font-semibold text-foreground">
                {windowLabel ? `近 ${windowLabel}结果分布` : "近 1 小时结果分布"}
              </span>
              <span className="text-[11px] text-muted-foreground">
                {slots.length} × {bucketLabel || "5 分钟"}
              </span>
            </div>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-[11px] text-muted-foreground">
            <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
              {outcomeLegendItems.map((item) => (
                <span key={item.label} className="inline-flex items-center gap-1">
                  <span
                    aria-hidden
                    className="inline-block size-2 rounded-[2px]"
                    style={{ background: item.color }}
                  />
                  <span>{item.label}</span>
                </span>
              ))}
            </div>
            {visibleBuckets.length > 0 && (
              <span className="mono-num shrink-0">
                {firstClock} – {lastClock}
              </span>
            )}
          </div>

          <div ref={outcomeContainerRef} className="mt-auto min-w-0 w-full">
            <svg
              height={svgH}
              viewBox={`0 0 ${outcomeSvgW} ${svgH}`}
              className="block w-full select-none"
              style={{ height: svgH }}
              role="img"
              aria-label="近 1 小时 12 槽位结果分布堆叠柱图"
              onMouseLeave={clearChartHover}
            >
              {/* Y-axis ticks & gridlines */}
              {[0, 0.5, 1].map((ratio, i) => {
                const val = ratio * outcomeYMax;
                const y = toCountY(val);
                return (
                  <g key={i}>
                    <line
                      x1={outcomePadLeft}
                      x2={outcomeSvgW - padRight}
                      y1={y}
                      y2={y}
                      stroke="var(--border)"
                      strokeDasharray={i === 0 ? undefined : "3 3"}
                      strokeWidth={i === 0 ? "1.2" : "1"}
                    />
                    <text
                      x={outcomePadLeft - 8}
                      y={y + 3.5}
                      textAnchor="end"
                      fill="var(--muted-fg)"
                      fontSize="10.5"
                      className="mono-num"
                    >
                      {formatAxisCount(val)}
                    </text>
                  </g>
                );
              })}

              {/* Shared hover highlight column */}
              {hoverIdx != null && (
                <rect
                  x={outcomePadLeft + hoverIdx * outcomeSlotStepX + 2}
                  y={padTop}
                  width={Math.max(4, outcomeSlotStepX - 4)}
                  height={plotH}
                  rx="4"
                  fill="var(--runtime-slot-bg)"
                  opacity="0.72"
                />
              )}

              {/* Stacked outcome bars or empty state */}
              {!hasOutcomeData ? (
                <text
                  x={outcomePadLeft + outcomePlotW / 2}
                  y={padTop + plotH / 2 + 4}
                  textAnchor="middle"
                  fill="var(--muted-fg)"
                  fontSize="11.5"
                >
                  近 1 小时暂无调用记录
                </text>
              ) : (
                slots.map((bucket, idx) => {
                  const cx = outcomeCenterX(idx);
                  const isHovered = hoverIdx === idx;
                  const barOpacity = hoverIdx == null || isHovered ? 0.95 : 0.42;

                  if (!bucket || bucket.total <= 0) {
                    const tickW = Math.max(8, barW * 0.72);
                    return (
                      <line
                        key={`empty-${idx}`}
                        x1={cx - tickW / 2}
                        x2={cx + tickW / 2}
                        y1={yZero - 2}
                        y2={yZero - 2}
                        stroke="var(--border)"
                        strokeWidth="2"
                        strokeLinecap="round"
                        style={{ opacity: barOpacity, transition: "opacity 120ms ease" }}
                      />
                    );
                  }

                  const rawSegments = [
                    { key: "2xx", count: bucket.success_2xx, color: "var(--good-fg)" },
                    { key: "canceled", count: bucket.canceled, color: "var(--muted-fg)" },
                    { key: "4xx", count: bucket.client_4xx, color: "var(--runtime-4xx)" },
                    { key: "429", count: bucket.rate_limited_429, color: "var(--warn-fg)" },
                    { key: "5xx", count: bucket.server_or_transport, color: "var(--danger-fg)" },
                  ].filter((s) => s.count > 0);

                  const totalH = (bucket.total / outcomeYMax) * plotH;
                  const segs = computeStackedSegments(rawSegments, totalH, plotH, 2.5);

                  return (
                    <StackedBarGroup
                      key={bucket.start}
                      x={cx - barW / 2}
                      width={barW}
                      yZero={yZero}
                      segments={segs}
                      opacity={barOpacity}
                      transition="opacity 120ms ease"
                    />
                  );
                })
              )}

              {/* X-axis clock labels */}
              {visibleBuckets.length > 0 && (
                <>
                  <text
                    x={outcomePadLeft}
                    y={svgH - 6}
                    textAnchor="start"
                    fill="var(--muted-fg)"
                    fontSize="10.5"
                    className="mono-num"
                  >
                    {firstClock}
                  </text>
                  {midClock && (
                    <text
                      x={outcomePadLeft + outcomePlotW / 2}
                      y={svgH - 6}
                      textAnchor="middle"
                      fill="var(--muted-fg)"
                      fontSize="10.5"
                      className="mono-num"
                    >
                      {midClock}
                    </text>
                  )}
                  <text
                    x={outcomeSvgW - padRight}
                    y={svgH - 6}
                    textAnchor="end"
                    fill="var(--muted-fg)"
                    fontSize="10.5"
                    className="mono-num"
                  >
                    {lastClock}
                  </text>
                </>
              )}

              {/* Interactive per-slot hit targets */}
              {slots.map((b, idx) => {
                const hasData = !!b && b.total > 0;
                const ariaLabel =
                  hasData && b
                    ? `${formatBucketClock(b.start)} 至 ${formatBucketClock(b.end)}，共 ${b.total} 次，点击查看明细`
                    : undefined;
                return (
                  <rect
                    key={`outcome-hit-${idx}`}
                    x={outcomePadLeft + idx * outcomeSlotStepX}
                    y={padTop}
                    width={outcomeSlotStepX}
                    height={plotH}
                    rx="4"
                    fill="transparent"
                    role={hasData ? "button" : undefined}
                    tabIndex={hasData ? 0 : undefined}
                    aria-label={ariaLabel}
                    className={hasData ? "svg-hit-target cursor-pointer" : undefined}
                    onMouseEnter={(e) => {
                      setHoverIdx(idx);
                      tooltip.show(
                        e.currentTarget,
                        <BucketTooltipContent bucket={b} clickable={hasData} showShares />,
                      );
                    }}
                    onFocus={
                      hasData
                        ? (e) => {
                            setHoverIdx(idx);
                            tooltip.show(
                              e.currentTarget,
                              <BucketTooltipContent bucket={b} clickable showShares />,
                            );
                          }
                        : undefined
                    }
                    onBlur={
                      hasData
                        ? () => {
                            setHoverIdx((cur) => (cur === idx ? null : cur));
                            tooltip.hide();
                          }
                        : undefined
                    }
                    onKeyDown={
                      hasData
                        ? (e) => {
                            if (e.key === "Enter" || e.key === " ") {
                              e.preventDefault();
                              drillDownBucket(b);
                            }
                          }
                        : undefined
                    }
                    onClick={hasData ? () => drillDownBucket(b) : undefined}
                  />
                );
              })}
            </svg>
          </div>
        </div>

        {/* Right Section: Latency Distribution (SVG P50-P95 Range Bars + Min/Max Whiskers) */}
        <div className="flex min-w-0 flex-col gap-2 px-4.5 py-3.5">
          <div className="flex min-h-[28px] flex-wrap items-center justify-between gap-2">
            <span className="text-xs font-semibold text-foreground">
              {windowLabel ? `近 ${windowLabel}延迟分布` : "近 1 小时延迟分布"}
            </span>
            <div className="view-switcher" role="tablist" aria-label="延迟指标维度">
              {latencyMetricOrder.map((key) => {
                const meta = latencyMetricMeta[key];
                const isActive = activeMetric === key;
                return (
                  <button
                    key={key}
                    type="button"
                    role="tab"
                    aria-selected={isActive}
                    data-active={isActive}
                    title={meta.title}
                    onClick={() => {
                      setSelectedMetric(key);
                      setHoverIdx(null);
                      tooltip.hide();
                    }}
                  >
                    <span
                      aria-hidden
                      className="inline-block size-1.5 rounded-full"
                      style={{ background: meta.color, opacity: isActive ? 1 : 0.5 }}
                    />
                    {meta.label}
                  </button>
                );
              })}
            </div>
          </div>

          <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-[11px] text-muted-foreground">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="inline-flex items-center gap-1.5">
                <span
                  aria-hidden
                  className="inline-block h-2.5 w-3 rounded-[2px] border"
                  style={{
                    background: `color-mix(in srgb, ${metricColor} 32%, transparent)`,
                    borderColor: metricColor,
                  }}
                />
                <span>P50–P95 区间柱</span>
              </span>
              <span className="inline-flex items-center gap-1.5">
                <span
                  aria-hidden
                  className="inline-block h-[2.5px] w-3 rounded-full"
                  style={{ background: metricColor }}
                />
                <span>P50</span>
              </span>
              <span className="inline-flex items-center gap-1.5">
                <svg aria-hidden width="10" height="10" viewBox="0 0 10 10" className="inline-block shrink-0">
                  <line x1="2" x2="8" y1="1.5" y2="1.5" stroke="var(--muted-fg)" strokeWidth="1.3" strokeLinecap="round" />
                  <line x1="5" x2="5" y1="1.5" y2="8.5" stroke="var(--muted-fg)" strokeWidth="1.3" />
                  <line x1="2" x2="8" y1="8.5" y2="8.5" stroke="var(--muted-fg)" strokeWidth="1.3" strokeLinecap="round" />
                </svg>
                <span>Min / Max</span>
              </span>
            </div>
            {visibleBuckets.length > 0 && (
              <span className="mono-num shrink-0">
                {firstClock} – {lastClock}
              </span>
            )}
          </div>

          <div ref={latencyContainerRef} className="mt-auto min-w-0 w-full">
            <svg
              height={svgH}
              viewBox={`0 0 ${latencySvgW} ${svgH}`}
              className="block w-full select-none"
              style={{ height: svgH }}
              role="img"
              aria-label={`近 1 小时 ${activeMetricMeta.label} 延迟分位区间柱图`}
              onMouseLeave={clearChartHover}
            >
              {/* Y-axis ticks & gridlines */}
              {latencyYTicks.map((val, i) => {
                const y = toLatencyY(val);
                return (
                  <g key={i}>
                    <line
                      x1={latencyPadLeft}
                      x2={latencySvgW - padRight}
                      y1={y}
                      y2={y}
                      stroke="var(--border)"
                      strokeDasharray={i === 0 ? undefined : "3 3"}
                      strokeWidth={i === 0 ? "1.2" : "1"}
                    />
                    <text
                      x={latencyPadLeft - 8}
                      y={y + 3.5}
                      textAnchor="end"
                      fill="var(--muted-fg)"
                      fontSize="10.5"
                      className="mono-num"
                    >
                      {formatDurationMs(val)}
                    </text>
                  </g>
                );
              })}

              {/* Shared hover highlight column */}
              {hoverIdx != null && (
                <rect
                  x={latencyPadLeft + hoverIdx * latencySlotStepX + 2}
                  y={padTop}
                  width={Math.max(4, latencySlotStepX - 4)}
                  height={plotH}
                  rx="4"
                  fill="var(--runtime-slot-bg)"
                  opacity="0.72"
                />
              )}

              {/* Range bars + whiskers or empty state */}
              {!hasActiveMetricData ? (
                <text
                  x={latencyPadLeft + latencyPlotW / 2}
                  y={padTop + plotH / 2 + 4}
                  textAnchor="middle"
                  fill="var(--muted-fg)"
                  fontSize="11.5"
                >
                  {!hasAnyLatencyData
                    ? "近 1 小时暂无延迟数据"
                    : `近 1 小时暂无 ${activeMetricMeta.label} 数据，可切换其他指标`}
                </text>
              ) : (
                <>
                  {/* Faint P50 dashed trend line */}
                  {p50TrendPath && (
                    <path
                      d={p50TrendPath}
                      fill="none"
                      stroke={metricColor}
                      strokeWidth="1.5"
                      strokeDasharray="3 3"
                      strokeLinecap="round"
                      strokeLinejoin="round"
                      opacity="0.42"
                    />
                  )}

                  {/* Per-slot range bars / single-sample markers */}
                  {latencyStats.map((stat, idx) => {
                    if (!stat) return null;
                    const cx = latencyCenterX(idx);
                    const isHovered = hoverIdx === idx;
                    const slotOpacity = hoverIdx == null || isHovered ? 1 : 0.42;
                    const yP50 = toLatencyY(stat.p50);

                    if (stat.isSingle) {
                      return (
                        <g
                          key={`lat-${idx}`}
                          style={{ opacity: slotOpacity, transition: "opacity 120ms ease" }}
                        >
                          <line
                            x1={cx - capW / 2}
                            x2={cx + capW / 2}
                            y1={yP50}
                            y2={yP50}
                            stroke={metricColor}
                            strokeWidth="1.6"
                            strokeLinecap="round"
                            opacity="0.75"
                          />
                          <circle
                            cx={cx}
                            cy={yP50}
                            r={isHovered ? 4.4 : 3.2}
                            fill={metricColor}
                            stroke="var(--card)"
                            strokeWidth="1.5"
                          />
                        </g>
                      );
                    }

                    const yMin = toLatencyY(stat.min);
                    const yP95 = toLatencyY(stat.p95);
                    const yMax = toLatencyY(stat.max);
                    const rawBoxH = yP50 - yP95;
                    const barH = Math.max(4, rawBoxH);
                    const barTop =
                      rawBoxH >= 4
                        ? yP95
                        : Math.max(padTop, Math.min(yZero - 4, yP50 - 4));
                    const barBottom = barTop + barH;

                    return (
                      <g
                        key={`lat-${idx}`}
                        style={{ opacity: slotOpacity, transition: "opacity 120ms ease" }}
                      >
                        {/* Upper whisker (P95 -> Max) */}
                        {barTop > yMax && (
                          <>
                            <line
                              x1={cx}
                              x2={cx}
                              y1={yMax}
                              y2={barTop}
                              stroke="var(--muted-fg)"
                              strokeWidth="1.35"
                              opacity="0.72"
                            />
                            <line
                              x1={cx - capW / 2}
                              x2={cx + capW / 2}
                              y1={yMax}
                              y2={yMax}
                              stroke="var(--muted-fg)"
                              strokeWidth="1.35"
                              strokeLinecap="round"
                              opacity="0.82"
                            />
                          </>
                        )}

                        {/* Lower whisker (P50 -> Min) */}
                        {yMin > barBottom && (
                          <>
                            <line
                              x1={cx}
                              x2={cx}
                              y1={barBottom}
                              y2={yMin}
                              stroke="var(--muted-fg)"
                              strokeWidth="1.35"
                              opacity="0.72"
                            />
                            <line
                              x1={cx - capW / 2}
                              x2={cx + capW / 2}
                              y1={yMin}
                              y2={yMin}
                              stroke="var(--muted-fg)"
                              strokeWidth="1.35"
                              strokeLinecap="round"
                              opacity="0.82"
                            />
                          </>
                        )}

                        {/* P50-P95 floating range bar */}
                        <rect
                          x={cx - boxW / 2}
                          y={barTop}
                          width={boxW}
                          height={barH}
                          rx="2.5"
                          fill={metricColor}
                          fillOpacity={isHovered ? 0.42 : 0.32}
                          stroke={metricColor}
                          strokeWidth={isHovered ? 1.7 : 1.4}
                        />

                        {/* Bold P50 median line */}
                        <line
                          x1={cx - boxW / 2}
                          x2={cx + boxW / 2}
                          y1={yP50}
                          y2={yP50}
                          stroke={metricColor}
                          strokeWidth={isHovered ? 2.8 : 2.4}
                          strokeLinecap="round"
                        />
                      </g>
                    );
                  })}
                </>
              )}

              {/* X-axis clock labels */}
              {visibleBuckets.length > 0 && (
                <>
                  <text
                    x={latencyPadLeft}
                    y={svgH - 6}
                    textAnchor="start"
                    fill="var(--muted-fg)"
                    fontSize="10.5"
                    className="mono-num"
                  >
                    {firstClock}
                  </text>
                  {midClock && (
                    <text
                      x={latencyPadLeft + latencyPlotW / 2}
                      y={svgH - 6}
                      textAnchor="middle"
                      fill="var(--muted-fg)"
                      fontSize="10.5"
                      className="mono-num"
                    >
                      {midClock}
                    </text>
                  )}
                  <text
                    x={latencySvgW - padRight}
                    y={svgH - 6}
                    textAnchor="end"
                    fill="var(--muted-fg)"
                    fontSize="10.5"
                    className="mono-num"
                  >
                    {lastClock}
                  </text>
                </>
              )}

              {/* Interactive per-slot hit targets */}
              {slots.map((b, idx) => {
                const hasData = !!b && b.total > 0;
                const stat = latencyStats[idx];
                const ariaLabel =
                  hasData && b
                    ? `${formatBucketClock(b.start)} 至 ${formatBucketClock(b.end)}${stat ? `，${activeMetricMeta.label} P50 ${formatDurationMs(stat.p50)}` : ""}，点击查看明细`
                    : undefined;
                return (
                  <rect
                    key={`latency-hit-${idx}`}
                    x={latencyPadLeft + idx * latencySlotStepX}
                    y={padTop}
                    width={latencySlotStepX}
                    height={plotH}
                    rx="4"
                    fill="transparent"
                    role={hasData ? "button" : undefined}
                    tabIndex={hasData ? 0 : undefined}
                    aria-label={ariaLabel}
                    className={hasData ? "svg-hit-target cursor-pointer" : undefined}
                    onMouseEnter={(e) => {
                      setHoverIdx(idx);
                      tooltip.show(
                        e.currentTarget,
                        <BucketTooltipContent
                          bucket={b}
                          clickable={hasData}
                          showShares
                          highlightMetric={activeMetric}
                        />,
                      );
                    }}
                    onFocus={
                      hasData
                        ? (e) => {
                            setHoverIdx(idx);
                            tooltip.show(
                              e.currentTarget,
                              <BucketTooltipContent
                                bucket={b}
                                clickable
                                showShares
                                highlightMetric={activeMetric}
                              />,
                            );
                          }
                        : undefined
                    }
                    onBlur={
                      hasData
                        ? () => {
                            setHoverIdx((cur) => (cur === idx ? null : cur));
                            tooltip.hide();
                          }
                        : undefined
                    }
                    onKeyDown={
                      hasData
                        ? (e) => {
                            if (e.key === "Enter" || e.key === " ") {
                              e.preventDefault();
                              drillDownBucket(b);
                            }
                          }
                        : undefined
                    }
                    onClick={hasData ? () => drillDownBucket(b) : undefined}
                  />
                );
              })}
            </svg>
          </div>
        </div>
      </div>

      <FloatingPortalTooltip anchor={tooltip.anchor} />
    </>
  );
}

// ---------------------------------------------------------------------------
// Detail Page Sub-Sections: 4 KPI Cards, Short-Window Targets, Cooldowns
// ---------------------------------------------------------------------------

function OutcomeProportionalBar({ outcomes }: { outcomes?: OutcomeCounts }) {
  if (!outcomes || outcomes.total <= 0) {
    return <div className="runtime-pill-empty h-1.5 w-full rounded-full" aria-hidden />;
  }
  const segs = [
    { key: "2xx", value: outcomes.success_2xx, color: "var(--good-fg)" },
    { key: "429", value: outcomes.rate_limited_429, color: "var(--warn-fg)" },
    { key: "4xx", value: outcomes.client_4xx, color: "var(--runtime-4xx)" },
    { key: "5xx", value: outcomes.server_or_transport, color: "var(--danger-fg)" },
    { key: "canceled", value: outcomes.canceled, color: "var(--muted-fg)" },
  ].filter((s) => s.value > 0);

  return (
    <div className="flex h-1.5 w-full gap-px overflow-hidden rounded-full" aria-hidden>
      {segs.map((s) => (
        <div
          key={s.key}
          style={{
            flexGrow: s.value,
            minWidth: "3px",
            background: s.color,
          }}
        />
      ))}
    </div>
  );
}

function FailureTags({
  failure,
  showCredential,
}: {
  failure: RuntimeFailureSummary;
  showCredential: boolean;
}) {
  const transport = formatTransportLabel(failure.transport_error, failure.transport_error_detail);
  const statusTone =
    failure.outcome === "server_or_transport" || (failure.status != null && failure.status >= 500)
      ? "danger"
      : "warn";

  return (
    <div className="mt-1 flex flex-wrap items-center gap-1">
      {failure.status != null && failure.status > 0 && (
        <Badge tone={statusTone} size="sm" className="mono-num">
          HTTP {failure.status}
        </Badge>
      )}
      {transport && (
        <Badge
          tone="danger"
          size="sm"
          title={transport.title}
        >
          {transport.text}
        </Badge>
      )}
      {failure.upstream_error_code && (
        <code
          className="max-w-36 truncate rounded border border-border bg-muted px-1.5 py-0.5 text-[10.5px] text-foreground"
          title={`上游错误码：${failure.upstream_error_code}`}
        >
          {failure.upstream_error_code}
        </code>
      )}
      {failure.wire_model && (
        <code
          className="max-w-36 truncate rounded border border-border bg-card px-1.5 py-0.5 text-[10.5px] text-muted-foreground"
          title={`出站模型：${failure.wire_model}`}
        >
          {failure.wire_model}
        </code>
      )}
      {showCredential && failure.credential_id && (
        <Link
          to="/$category/$id"
          params={{ category: "credentials", id: failure.credential_id }}
          className="mono-num text-[11px] text-muted-foreground hover:text-foreground"
          title={`查看凭据 #${failure.credential_id}`}
        >
          凭据 #{failure.credential_id}
        </Link>
      )}
    </div>
  );
}

function ShortWindowTargetsTable({
  targets,
  kind,
  upstreamId,
}: {
  targets: ShortWindowTarget[];
  kind: "upstream" | "credential";
  upstreamId?: string;
}) {
  const sorted = useMemo(
    () =>
      [...targets].sort((a, b) => {
        if (a.degraded !== b.degraded) return a.degraded ? -1 : 1;
        if (b.error_rate !== a.error_rate) return b.error_rate - a.error_rate;
        return b.sample_count - a.sample_count;
      }),
    [targets],
  );
  const degradedCount = useMemo(
    () => sorted.filter((t) => t.degraded).length,
    [sorted],
  );

  return (
    <div className="border-b border-border last:border-b-0">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border bg-subtle px-4.5 py-2">
        <div className="flex flex-wrap items-center gap-2">
          <h3 className="tabular-nums text-xs font-semibold text-foreground">
            子目标健康状态（{sorted.length}）
          </h3>
          {degradedCount > 0 && (
            <Badge tone="warn" size="sm" className="mono-num">
              含 {degradedCount} 个降级目标
            </Badge>
          )}
        </div>
      </div>
      <div className="table-scroll">
        <table className="data-table">
          <thead>
            <tr>
              {kind === "upstream" && <th scope="col">凭据</th>}
              <th scope="col">接口类型</th>
              <th scope="col">模型</th>
              <th scope="col">状态</th>
              <th scope="col">错误率</th>
              <th scope="col" className="text-right" title="首响应头耗时（TTFB）">平滑 TTFB</th>
              <th scope="col" className="text-right">流式速率</th>
              <th scope="col" className="text-right">操作</th>
            </tr>
          </thead>
          <tbody>
            {sorted.map((t) => {
              const rowKey = `${t.credential_id}|${t.native_interface}|${t.wire_model}`;
              const protoLabel = Object.hasOwn(protocols, t.native_interface)
                ? protocols[t.native_interface as Protocol]
                : t.native_interface;
              const errColor =
                t.degraded || t.error_rate >= 0.5
                  ? "var(--danger-fg)"
                  : t.error_rate > 0
                    ? "var(--warn-fg)"
                    : undefined;
              return (
                <tr
                  key={rowKey}
                  style={t.degraded ? { background: "color-mix(in srgb, var(--warn-bg) 55%, transparent)" } : undefined}
                >
                  {kind === "upstream" && (
                    <td className="whitespace-nowrap">
                      {t.credential_id ? (
                        <ResourceReference category="credentials" id={t.credential_id} />
                      ) : (
                        <span className="text-xs text-muted-foreground">—</span>
                      )}
                    </td>
                  )}
                  <td className="whitespace-nowrap text-xs text-muted-foreground">
                    {protoLabel || "—"}
                  </td>
                  <td className="whitespace-nowrap">
                    <code className="text-xs font-medium text-foreground">
                      {t.wire_model || "—"}
                    </code>
                  </td>
                  <td className="whitespace-nowrap">
                    <Badge tone={t.degraded ? "warn" : "good"} size="sm">
                      {t.degraded ? "降级" : "正常"}
                    </Badge>
                  </td>
                  <td className="mono-num whitespace-nowrap text-xs">
                    <strong style={errColor ? { color: errColor } : undefined}>
                      {formatErrorRatePct(t.error_rate)}
                    </strong>
                    <span className="ml-1 text-[11px] text-muted-foreground">
                      （{formatInteger(t.sample_count)} 样本）
                    </span>
                  </td>
                  <td className="mono-num whitespace-nowrap text-right text-xs text-foreground">
                    {formatDurationMs(t.smoothed_ttfb_ms)}
                  </td>
                  <td className="mono-num whitespace-nowrap text-right text-xs text-foreground">
                    {formatTokensPerSec(t.tokens_per_sec) ?? "—"}
                  </td>
                  <td className="whitespace-nowrap text-right">
                    <Link
                      className="button button-quiet button-xs whitespace-nowrap"
                      to="/$category"
                      params={{ category: "observations" }}
                      search={buildDrillDownSearch({
                        view: "attempt",
                        upstream_id: upstreamId,
                        credential_id: t.credential_id,
                        wire_model: t.wire_model,
                      }) as never}
                    >
                      查看明细 <ArrowUpRight size={12} />
                    </Link>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </div>
  );
}

// ---------------------------------------------------------------------------
// Shared Cooldown Clear Hook (no circular import with resources.tsx)
// ---------------------------------------------------------------------------

function useClearCooldowns() {
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState(false);
  const running = useRef(false);

  async function clearOne(item: ActiveCooldown, kind: "upstream" | "credential") {
    if (running.current) return;
    running.current = true;
    setBusy(true);
    const isSuspend = item.kind === "suspend";
    const actionName = isSuspend ? "隔离" : "冷却";
    try {
      const res = await clearCooldowns(clearBodyForCooldown(item));
      const opLabel = item.operation ? (operationNames[item.operation] ?? item.operation) : "";
      const targetLabel =
        item.scope === "upstream"
          ? `上游 #${item.upstream_id}`
          : item.scope === "credential"
            ? `凭据 #${item.credential_id}`
            : item.wire_model || opLabel || (kind === "credential" ? `凭据 #${item.credential_id}` : "该目标");
      toast.success(
        res.cleared > 0
          ? `已解除 ${targetLabel} 的${actionName}`
          : `该目标已不在${actionName}中`,
        { dedupeKey: "cooldown-clear" },
      );
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["runtime-health"] }),
        queryClient.invalidateQueries({ queryKey: ["system-overview"] }),
      ]);
    } catch (error) {
      const err = error instanceof Error ? error : new Error(String(error));
      if (err instanceof APIError && err.status === 401) {
        await queryClient.invalidateQueries({ queryKey: ["session"] });
      }
      notifyError(err, { title: `解除${actionName}失败`, dedupeKey: "cooldown-clear-err" });
    } finally {
      running.current = false;
      setBusy(false);
    }
  }

  async function clearAll(kind: "upstream" | "credential", id: string) {
    if (running.current) return;
    running.current = true;
    setBusy(true);
    try {
      const res = await clearCooldowns(
        kind === "upstream"
          ? { scope: "upstream", upstream_id: id }
          : { scope: "credential", credential_id: id },
      );
      const scopeText = kind === "upstream" ? `上游 #${id}` : `凭据 #${id}`;
      toast.success(
        res.cleared > 0
          ? `已解除${scopeText}下全部 ${res.cleared} 项冷却/隔离`
          : "当前没有需要解除的冷却或隔离项",
        { dedupeKey: "cooldown-clear" },
      );
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ["runtime-health"] }),
        queryClient.invalidateQueries({ queryKey: ["system-overview"] }),
      ]);
    } catch (error) {
      const err = error instanceof Error ? error : new Error(String(error));
      if (err instanceof APIError && err.status === 401) {
        await queryClient.invalidateQueries({ queryKey: ["session"] });
      }
      notifyError(err, {
        title: kind === "upstream" ? "解除冷却/隔离失败" : "解除本凭据冷却/隔离失败",
        dedupeKey: "cooldown-clear-err",
      });
    } finally {
      running.current = false;
      setBusy(false);
    }
  }

  return { busy, clearOne, clearAll };
}

// ---------------------------------------------------------------------------
// Shared Detail Runtime Panel (UpstreamRuntimePanel & CredentialRuntimePanel)
// ---------------------------------------------------------------------------

function RuntimeDetailPanel({ kind, id }: { kind: "upstream" | "credential"; id: string }) {
  const [autoRefresh, setAutoRefresh] = useState(false);
  const [userExpanded, setUserExpanded] = useState<boolean | null>(null);
  const [nowMs, setNowMs] = useState(() => Date.now());
  const clearAction = useClearCooldowns();

  useEffect(() => {
    setUserExpanded(null);
  }, [id]);

  const query = useQuery({
    ...runtimeHealthQuery(kind === "upstream" ? { upstreamId: id } : { credentialId: id }),
    refetchInterval: autoRefresh ? 15_000 : false,
  });

  const entry: RuntimeUpstream | RuntimeCredential | undefined =
    kind === "upstream"
      ? query.data?.upstreams?.find((u) => u.upstream_id === id)
      : query.data?.credentials?.find((c) => c.credential_id === id);

  const cooldowns = useMemo(() => {
    const all = query.data?.cooldowns ?? [];
    return kind === "upstream"
      ? all.filter((item) => item.upstream_id === id)
      : all.filter((item) => item.credential_id === id);
  }, [query.data?.cooldowns, kind, id]);

  const activeCooldownCount = cooldowns.filter((item) => item.kind !== "suspend").length;
  const activeSuspensionCount = cooldowns.filter((item) => item.kind === "suspend").length;

  const completelyIdle = query.data ? isRuntimeCompletelyIdle(entry, cooldowns.length) : false;
  const isExpanded = userExpanded !== null ? userExpanded : !completelyIdle;

  // Keep relative timestamps reasonably fresh while expanded
  useEffect(() => {
    if (!isExpanded) return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), 30_000);
    return () => window.clearInterval(timer);
  }, [isExpanded, query.dataUpdatedAt]);

  const effectiveState = resolveEffectiveHealthState(entry, {
    activeSuspensions: activeSuspensionCount,
    activeCooldowns: activeCooldownCount,
  });
  const win = entry?.window;
  const shortWin = entry?.short_window;
  const shortTps = formatTokensPerSec(shortWin?.tokens_per_sec);
  const rate = formatSuccessRate(win);
  const windowLabel = query.data ? formatSecondsLabel(query.data.window_seconds) : "";
  const bucketLabel = query.data ? formatSecondsLabel(query.data.bucket_seconds) : "";

  const upstreamIdForLinks =
    kind === "upstream"
      ? id
      : entry && "upstream_id" in entry
        ? entry.upstream_id
        : cooldowns[0]?.upstream_id;
  const credentialIdForLinks = kind === "credential" ? id : undefined;

  const analyticsSearch = buildDrillDownSearch({
    upstream_id: upstreamIdForLinks,
    credential_id: credentialIdForLinks,
    range: "24h",
  });
  const observationsSearch = buildDrillDownSearch({
    view: "attempt",
    upstream_id: upstreamIdForLinks,
    credential_id: credentialIdForLinks,
  });

  const panelTitle = "运行态";
  const panelHelpText =
    kind === "upstream"
      ? `统计当前进程近 ${windowLabel || "1 小时"}的真实请求表现，重启后重置，不发送主动探测。`
      : `统计当前进程近 ${windowLabel || "1 小时"}的真实请求表现，重启后重置，只读展示不影响下方未保存修改。`;
  const panelTitleNode = (
    <span className="inline-flex items-center gap-1.5">
      {panelTitle}
      <HelpTip text={panelHelpText} />
    </span>
  );

  const actionControls = (
    <>
      <Link
        className="button button-quiet button-sm"
        to="/$category"
        params={{ category: "analytics" }}
        search={analyticsSearch as never}
      >
        <BarChart3 size={13} />查看统计
      </Link>
      <Link
        className="button button-quiet button-sm"
        to="/$category"
        params={{ category: "observations" }}
        search={observationsSearch as never}
      >
        <ListTree size={13} />查看明细
      </Link>
      <Button
        variant="outline"
        size="sm"
        aria-pressed={autoRefresh}
        title={autoRefresh ? "每 15 秒自动刷新运行态，点击暂停" : "开启后每 15 秒自动刷新运行态"}
        onClick={() => setAutoRefresh((prev) => !prev)}
      >
        {autoRefresh ? <span className="live-dot" aria-hidden /> : <Activity size={13} />}
        {autoRefresh ? "自动刷新 15 秒" : "自动刷新"}
      </Button>
      <Button
        variant="outline"
        size="sm"
        disabled={query.isFetching}
        onClick={() => void query.refetch()}
      >
        <RefreshCw size={13} className={query.isFetching ? "animate-spin" : undefined} />
        刷新
      </Button>
      <Button
        variant="quiet"
        size="sm"
        aria-expanded={isExpanded}
        onClick={() => setUserExpanded(isExpanded ? (completelyIdle ? null : false) : true)}
      >
        {isExpanded ? (
          <>收起 <ChevronUp size={13} /></>
        ) : completelyIdle ? (
          <>展开详情 <ChevronDown size={13} /></>
        ) : (
          <>展开 <ChevronDown size={13} /></>
        )}
      </Button>
    </>
  );

  // Loading initial snapshot — sleek compact strip avoids layout jump on idle objects
  if (query.isLoading && !query.data) {
    return (
      <section className="surface">
        <div className="flex flex-wrap items-center justify-between gap-2 px-4.5 py-2.5">
          <div className="flex items-center gap-2.5">
            <h2 className="text-[14px] font-semibold">{panelTitle}</h2>
            <span className="text-xs text-muted-foreground">正在读取运行态…</span>
          </div>
          <div className="flex items-center gap-2">
            <RefreshButton busy onClick={() => void query.refetch()} label="刷新" />
          </div>
        </div>
      </section>
    );
  }

  // Error state
  if (query.error && !query.data) {
    return (
      <Panel title={panelTitleNode} actions={actionControls}>
        <div className="p-4">
          <ErrorNotice error={query.error} reload={() => void query.refetch()} />
        </div>
      </Panel>
    );
  }

  // Smart Idle Compact Mode (single crisp row when completely idle & not manually expanded)
  if (completelyIdle && !isExpanded) {
    return (
      <section className="surface" aria-label={panelTitle}>
        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2.5 px-4.5 py-2.5">
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1.5">
            <h2 className="inline-flex items-center gap-1.5 text-[14px] font-semibold text-foreground">
              {panelTitle}
              <HelpTip text={panelHelpText} />
            </h2>
            <HealthStateBadge state="idle" />
            <RuntimeStatusPills
              buckets={entry?.buckets}
              upstreamId={upstreamIdForLinks}
              credentialId={credentialIdForLinks}
              interactive={false}
            />
            <span className="text-xs text-muted-foreground">
              近 {windowLabel || "1 小时"}暂无调用记录
            </span>
            {entry && entry.concurrency_limit > 0 && (
              <span className="mono-num text-xs text-muted-foreground">
                · 并发上限 {entry.concurrency_limit}
              </span>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-1.5">{actionControls}</div>
        </div>
      </section>
    );
  }

  // Metric computations for Expanded & Collapsed-Active views
  const waiting = entry?.waiting_capacity ?? 0;
  const limit = entry?.concurrency_limit ?? 0;
  const inFlight = entry?.in_flight ?? 0;
  const satRatio = limit > 0 ? Math.min(1, inFlight / limit) : 0;
  const satColor =
    limit > 0 && satRatio >= 1
      ? "var(--danger-fg)"
      : limit > 0 && satRatio >= 0.8
        ? "var(--warn-fg)"
        : "var(--good-fg)";

  const nonCanceled = win ? Math.max(0, win.total - win.canceled) : 0;
  const ratePct = win && nonCanceled > 0 ? (win.success_2xx / nonCanceled) * 100 : null;
  const rateColor =
    ratePct == null
      ? undefined
      : ratePct >= 95 && (win?.server_or_transport ?? 0) === 0
        ? "var(--good-fg)"
        : ratePct >= 80
          ? "var(--warn-fg)"
          : "var(--danger-fg)";

  const outcomeRows = win
    ? [
        { label: "2xx", count: win.success_2xx, color: "var(--good-fg)" },
        { label: "429", count: win.rate_limited_429, color: "var(--warn-fg)" },
        { label: "4xx", count: win.client_4xx, color: "var(--runtime-4xx)" },
        { label: "5xx/传输", count: win.server_or_transport, color: "var(--danger-fg)" },
        { label: "取消", count: win.canceled, color: "var(--muted-fg)" },
      ]
    : [];

  const shortTargets = entry?.short_window_targets ?? [];
  const hasAnyRecentActivity = Boolean(entry?.last_success_at || entry?.last_failure || entry?.last_call_at);

  return (
    <Panel
      title={panelTitleNode}
      actions={
        <>
          {/* Collapsed-active header shows compact summary badges; expanded header avoids duplication */}
          {!isExpanded && (
            <>
              <HealthStateBadge state={effectiveState} />
              <RuntimeStatusPills
                buckets={entry?.buckets}
                upstreamId={upstreamIdForLinks}
                credentialId={credentialIdForLinks}
              />
              {entry && (
                <Badge
                  tone={inFlight > 0 ? "good" : "neutral"}
                  dot={false}
                  className="mono-num"
                >
                  进行中 {inFlight}{limit > 0 ? `/${limit}` : ""}
                  {waiting > 0 ? `（排队 ${waiting}）` : ""}
                </Badge>
              )}
              {activeCooldownCount > 0 && (
                <Badge tone="warn" className="mono-num">冷却 {activeCooldownCount}</Badge>
              )}
              {activeSuspensionCount > 0 && (
                <Badge tone="danger" className="mono-num">隔离 {activeSuspensionCount}</Badge>
              )}
              {cooldowns.length > 0 && (
                <Confirm
                  dangerous={false}
                  triggerSize="sm"
                  label={kind === "upstream" ? "解除全部" : "解除本凭据全部"}
                  confirmLabel="解除全部"
                  title={kind === "upstream" ? "解除该上游全部冷却与隔离" : "解除本凭据全部冷却与隔离"}
                  description={`将立即解除${kind === "upstream" ? `上游 #${id}` : `凭据 #${id}`}下全部 ${cooldowns.length} 条冷却与隔离记录，不影响进行中的请求，也不会修改已保存配置。`}
                  disabled={clearAction.busy}
                  onConfirm={() => void clearAction.clearAll(kind, id)}
                />
              )}
            </>
          )}
          {actionControls}
        </>
      }
    >
      {isExpanded && (
        <div className="min-w-0">
          {query.error && (
            <div className="border-b border-border p-4">
              <ErrorNotice error={query.error} reload={() => void query.refetch()} />
            </div>
          )}

          {/* 4 High-Information-Density KPI Strip */}
          <div className="grid grid-cols-1 divide-y divide-border border-b border-border sm:grid-cols-2 lg:grid-cols-4 lg:divide-x lg:divide-y-0">
            {/* Metric 1: 实时状态与并发 */}
            <div className="flex min-w-0 flex-col justify-between gap-2.5 px-4.5 py-3.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium text-muted-foreground">实时状态与并发</span>
                <HealthStateBadge state={effectiveState} />
              </div>

              <div className="grid gap-1.5">
                <div className="flex flex-wrap items-baseline justify-between gap-2">
                  <div className="mono-num flex items-baseline gap-1">
                    <span
                      className="text-xl leading-none font-semibold text-foreground"
                      style={limit > 0 && satRatio >= 0.8 ? { color: satColor } : undefined}
                    >
                      {inFlight}
                    </span>
                    <span className="text-xs text-muted-foreground">
                      / {limit > 0 ? limit : "∞"} 进行中
                    </span>
                  </div>
                  {waiting > 0 && (
                    <Badge
                      tone="warn"
                      size="sm"
                      className="mono-num"
                      title="当前等待并发槽位的请求数；当单个请求同时监听多个候选上游的容量释放时，各上游排队数可能存在重叠计数。"
                    >
                      排队 {waiting}
                    </Badge>
                  )}
                </div>
                {limit > 0 && (
                  <div
                    className="runtime-pill-empty h-1.5 w-full overflow-hidden rounded-full"
                    title={`并发占用 ${Math.round(satRatio * 100)}%（${inFlight}/${limit}）`}
                  >
                    <div
                      className="h-full rounded-full transition-all"
                      style={{
                        width: `${Math.round(satRatio * 100)}%`,
                        background: satColor,
                      }}
                    />
                  </div>
                )}
              </div>

              <div className="mono-num flex flex-wrap items-center justify-between gap-x-3 gap-y-1 border-t border-border/80 pt-2 text-[11.5px]">
                <span className="text-muted-foreground">
                  错误率{" "}
                  <strong
                    className="text-foreground"
                    style={
                      shortWin && shortWin.sample_count > 0 && shortWin.error_rate > 0
                        ? { color: shortWin.error_rate >= 0.5 ? "var(--danger-fg)" : "var(--warn-fg)" }
                        : undefined
                    }
                  >
                    {shortWin && shortWin.sample_count > 0
                      ? formatErrorRatePct(shortWin.error_rate)
                      : "—"}
                  </strong>
                  {shortWin && shortWin.sample_count > 0 && (
                    <span className="ml-0.5 text-[10.5px]">({shortWin.sample_count})</span>
                  )}
                </span>
                <span
                  className="inline-flex items-center gap-1 text-muted-foreground"
                  title="短窗平滑流式输出速率"
                >
                  <Gauge size={12} aria-hidden />
                  <strong
                    className={shortTps ? "font-semibold text-foreground" : "font-normal"}
                  >
                    {shortTps ?? "—"}
                  </strong>
                </span>
              </div>
            </div>

            {/* Metric 2: 近 1 小时结果 */}
            <div className="flex min-w-0 flex-col justify-between gap-2.5 px-4.5 py-3.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium text-muted-foreground">
                  {windowLabel ? `近 ${windowLabel}结果` : "近 1 小时结果"}
                </span>
                <span className="text-[11px] text-muted-foreground">排除取消</span>
              </div>

              <div className="grid gap-1.5">
                <div className="mono-num flex flex-wrap items-baseline justify-between gap-2">
                  <span
                    className="text-xl leading-none font-semibold text-foreground"
                    style={rateColor ? { color: rateColor } : undefined}
                  >
                    {rate ?? "—"}
                  </span>
                  <span className="text-[11.5px] text-muted-foreground">
                    {win && win.total > 0
                      ? `有效 ${formatInteger(nonCanceled)} / 总 ${formatInteger(win.total)} 次`
                      : "无近期调用"}
                  </span>
                </div>
                <OutcomeProportionalBar outcomes={win} />
              </div>

              <div className="border-t border-border/80 pt-2 text-[11.5px]">
                {win && win.total > 0 ? (
                  <div className="mono-num flex flex-wrap items-center gap-x-2.5 gap-y-0.5">
                    {outcomeRows.map((item) => (
                      <span
                        key={item.label}
                        className={item.count > 0 ? "font-medium" : "text-muted-foreground/55"}
                        style={item.count > 0 ? { color: item.color } : undefined}
                      >
                        {item.label} {formatInteger(item.count)}
                      </span>
                    ))}
                  </div>
                ) : (
                  <span className="text-muted-foreground">近 {windowLabel || "1 小时"}暂无调用记录</span>
                )}
              </div>
            </div>

            {/* Metric 3: 响应延迟 (P50 / P95) */}
            <div className="flex min-w-0 flex-col justify-between gap-2 px-4.5 py-3.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium text-muted-foreground">响应延迟</span>
                <span className="mono-num grid grid-cols-[3.6rem_3.6rem] gap-1 text-right text-[11px] text-muted-foreground">
                  <span>P50</span>
                  <span>P95</span>
                </span>
              </div>

              <div className="mono-num grid gap-1 text-xs">
                <div className="grid grid-cols-[minmax(0,1fr)_3.6rem_3.6rem] items-baseline gap-1">
                  <span className="truncate text-muted-foreground" title="首响应头耗时（TTFB）">
                    TTFB 首响应头
                  </span>
                  <strong className="text-right font-semibold text-foreground">
                    {formatDurationMs(win?.ttfb_p50_ms)}
                  </strong>
                  <span className="text-right text-muted-foreground">
                    {formatDurationMs(win?.ttfb_p95_ms)}
                  </span>
                </div>
                <div className="grid grid-cols-[minmax(0,1fr)_3.6rem_3.6rem] items-baseline gap-1">
                  <span className="truncate text-muted-foreground" title="首内容耗时（TTFT）">
                    TTFT 首内容
                  </span>
                  <strong className="text-right font-semibold text-foreground">
                    {formatDurationMs(win?.ttft_p50_ms)}
                  </strong>
                  <span className="text-right text-muted-foreground">
                    {formatDurationMs(win?.ttft_p95_ms)}
                  </span>
                </div>
                <div className="grid grid-cols-[minmax(0,1fr)_3.6rem_3.6rem] items-baseline gap-1">
                  <span className="truncate text-muted-foreground">总耗时</span>
                  <strong className="text-right font-semibold text-foreground">
                    {formatDurationMs(win?.duration_p50_ms)}
                  </strong>
                  <span className="text-right text-muted-foreground">
                    {formatDurationMs(win?.duration_p95_ms)}
                  </span>
                </div>
              </div>

              <div className="mono-num flex items-center justify-between border-t border-border/80 pt-2 text-[11px] text-muted-foreground">
                <span>短窗平滑 TTFB</span>
                <span className="font-medium text-foreground">
                  {formatDurationMs(shortWin?.smoothed_ttfb_ms)}
                </span>
              </div>
            </div>

            {/* Metric 4: 最近动态 */}
            <div className="flex min-w-0 flex-col justify-between gap-2 px-4.5 py-3.5">
              <div className="flex items-center justify-between gap-2">
                <span className="text-xs font-medium text-muted-foreground">最近动态</span>
                {entry?.last_call_at && (
                  <span
                    className="mono-num inline-flex items-center gap-1 text-[11px] text-muted-foreground"
                    title={`最近调用：${formatFullLocalTime(entry.last_call_at)}`}
                  >
                    <Clock3 size={11} aria-hidden />
                    {formatRelativeTime(entry.last_call_at, nowMs)}
                  </span>
                )}
              </div>

              {!hasAnyRecentActivity ? (
                <div className="flex flex-1 items-center text-xs text-muted-foreground">
                  暂无记录
                </div>
              ) : (
                <div className="grid gap-2 text-xs">
                  <div className="flex items-center justify-between gap-2">
                    <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                      <span
                        aria-hidden
                        className="size-1.5 rounded-full"
                        style={{
                          background: entry?.last_success_at ? "var(--good-fg)" : "var(--border-strong)",
                        }}
                      />
                      最近成功
                    </span>
                    {entry?.last_success_at ? (
                      <time
                        dateTime={entry.last_success_at}
                        title={formatFullLocalTime(entry.last_success_at)}
                        className="mono-num font-medium text-foreground"
                      >
                        {formatRelativeTime(entry.last_success_at, nowMs)}
                      </time>
                    ) : (
                      <span className="text-muted-foreground">暂无</span>
                    )}
                  </div>

                  <div className="border-t border-border/80 pt-1.5">
                    <div className="flex items-center justify-between gap-2">
                      <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                        <span
                          aria-hidden
                          className="size-1.5 rounded-full"
                          style={{
                            background: entry?.last_failure
                              ? entry.last_failure.outcome === "server_or_transport"
                                ? "var(--danger-fg)"
                                : "var(--warn-fg)"
                              : "var(--border-strong)",
                          }}
                        />
                        最近失败
                      </span>
                      {entry?.last_failure ? (
                        <time
                          dateTime={entry.last_failure.at}
                          title={formatFullLocalTime(entry.last_failure.at)}
                          className="mono-num font-medium"
                          style={{
                            color:
                              entry.last_failure.outcome === "server_or_transport"
                                ? "var(--danger-fg)"
                                : "var(--warn-fg)",
                          }}
                        >
                          {formatRelativeTime(entry.last_failure.at, nowMs)}
                        </time>
                      ) : (
                        <span className="text-muted-foreground">无失败记录</span>
                      )}
                    </div>
                    {entry?.last_failure && (
                      <FailureTags
                        failure={entry.last_failure}
                        showCredential={kind === "upstream"}
                      />
                    )}
                  </div>
                </div>
              )}
            </div>
          </div>

          {/* 12x5m Linked Outcome & Latency Distribution Charts */}
          <RuntimeBucketChart
            buckets={entry?.buckets}
            windowLabel={windowLabel}
            bucketLabel={bucketLabel}
            upstreamId={upstreamIdForLinks}
            credentialId={credentialIdForLinks}
          />

          {/* Short-Window Sub-Target Breakdown */}
          {shortTargets.length > 0 && (
            <ShortWindowTargetsTable
              targets={shortTargets}
              kind={kind}
              upstreamId={upstreamIdForLinks}
            />
          )}

          {/* Active Cooldowns & Suspensions */}
          {cooldowns.length > 0 && (
            <div>
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border bg-subtle px-4.5 py-2">
                <div className="flex flex-wrap items-center gap-2">
                  <h3 className="tabular-nums text-xs font-semibold text-foreground">
                    {kind === "upstream" ? "当前冷却与隔离目标" : "当前冷却与隔离明细"}（{cooldowns.length}）
                  </h3>
                  {activeSuspensionCount > 0 && (
                    <Badge tone="danger" size="sm" className="mono-num">
                      <AlertTriangle size={10} />隔离 {activeSuspensionCount}
                    </Badge>
                  )}
                  {activeCooldownCount > 0 && (
                    <Badge tone="warn" size="sm" className="mono-num">
                      冷却 {activeCooldownCount}
                    </Badge>
                  )}
                </div>
                <Confirm
                  dangerous={false}
                  triggerSize="xs"
                  label={kind === "upstream" ? "解除该上游全部" : "解除本凭据全部"}
                  confirmLabel="解除全部"
                  title={kind === "upstream" ? "解除该上游全部冷却与隔离" : "解除本凭据全部冷却与隔离"}
                  description={`将立即解除${kind === "upstream" ? `上游 #${id}` : `凭据 #${id}`}下全部 ${cooldowns.length} 条冷却与隔离记录，不影响进行中的请求，也不会修改已保存配置。`}
                  disabled={clearAction.busy}
                  onConfirm={() => void clearAction.clearAll(kind, id)}
                />
              </div>
              <div className="table-scroll">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th scope="col">类型 / 粒度</th>
                      {kind === "upstream" && <th scope="col">凭据</th>}
                      <th scope="col">接口 / 模型</th>
                      <th scope="col">触发原因</th>
                      <th scope="col">剩余时长</th>
                      <th scope="col" className="text-right">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {cooldowns.map((item) => {
                      const isSuspend = item.kind === "suspend";
                      const scope = item.scope ?? "target";
                      const rowKey = `${item.kind ?? "cooldown"}|${scope}|${item.upstream_id}|${item.credential_id ?? ""}|${item.native_interface ?? ""}|${item.version ?? ""}|${item.operation ?? ""}|${item.wire_model ?? ""}`;
                      const ifaceLabel = item.native_interface
                        ? (Object.hasOwn(protocols, item.native_interface)
                            ? protocols[item.native_interface as Protocol]
                            : item.native_interface)
                        : "";
                      const opLabel = item.operation ? (operationNames[item.operation] ?? item.operation) : "";
                      const triggerTone = isSuspend
                        ? "danger"
                        : item.trigger === "status_429" || item.trigger === "status_4xx"
                          ? "warn"
                          : "danger";
                      const targetDesc =
                        scope === "upstream"
                          ? `上游 #${item.upstream_id}`
                          : scope === "credential"
                            ? `凭据 #${item.credential_id}`
                            : `${item.wire_model || opLabel || "该目标"}（凭据 #${item.credential_id}）`;
                      return (
                        <tr key={rowKey}>
                          <td>
                            <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
                              <Badge tone={isSuspend ? "danger" : "warn"} size="sm">
                                {isSuspend ? "隔离" : "冷却"}
                              </Badge>
                              <span>· {blockScopeLabel(scope)}</span>
                              {!isSuspend && typeof item.level === "number" && Number.isInteger(item.level) && item.level > 0 && (
                                <span className="mono-num" title={`连续失败冷却第 ${item.level} 级`}>
                                  · L{item.level}
                                </span>
                              )}
                            </div>
                          </td>
                          {kind === "upstream" && (
                            <td>
                              {item.credential_id ? (
                                <ResourceReference category="credentials" id={item.credential_id} />
                              ) : (
                                <span className="text-xs text-muted-foreground">整上游</span>
                              )}
                            </td>
                          )}
                          <td>
                            {item.native_interface ? (
                              <>
                                <span
                                  className="text-xs text-muted-foreground"
                                  title={`${item.native_interface}/${item.version ?? ""}/${item.operation ?? ""}`}
                                >
                                  {ifaceLabel}{opLabel ? ` · ${opLabel}` : ""}{item.version ? `（${item.version}）` : ""}
                                </span>{" "}
                                <code className="text-xs font-medium">{item.wire_model || "—"}</code>
                              </>
                            ) : (
                              <span className="text-xs text-muted-foreground">
                                {kind === "credential" ? "整凭据" : "—"}
                              </span>
                            )}
                          </td>
                          <td>
                            <div className="grid gap-0.5">
                              <div>
                                <Badge tone={triggerTone} size="sm">
                                  {cooldownTriggerLabel(item.trigger, item.trigger_status)}
                                </Badge>
                              </div>
                              {item.reason && (
                                <span className="text-xs text-muted-foreground">{item.reason}</span>
                              )}
                            </div>
                          </td>
                          <td className="mono-num text-xs">
                            {isSuspend && !item.until ? "手动解除" : formatDurationMs(item.remaining_ms)}
                          </td>
                          <td className="text-right">
                            <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                              <Link
                                className="button button-quiet button-xs whitespace-nowrap"
                                to="/$category"
                                params={{ category: "observations" }}
                                search={buildDrillDownSearch({
                                  view: "attempt",
                                  upstream_id: item.upstream_id,
                                  credential_id: item.credential_id,
                                  wire_model: item.wire_model,
                                  outcome: "failed",
                                }) as never}
                              >
                                查看失败 <ArrowUpRight size={12} />
                              </Link>
                              <Confirm
                                dangerous={false}
                                triggerSize="xs"
                                label={isSuspend ? "解除隔离" : "解除冷却"}
                                confirmLabel="确认解除"
                                title={isSuspend ? "解除隔离" : "解除冷却"}
                                description={`将立即解除 ${targetDesc} 的${isSuspend ? "隔离" : "冷却"}，不影响进行中的请求，也不会修改已保存配置。`}
                                disabled={clearAction.busy}
                                onConfirm={() => void clearAction.clearOne(item, kind)}
                              />
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </div>
          )}
        </div>
      )}
    </Panel>
  );
}

export function UpstreamRuntimePanel({ id }: { id: string }) {
  return <RuntimeDetailPanel kind="upstream" id={id} />;
}

export function CredentialRuntimePanel({ id }: { id: string }) {
  return <RuntimeDetailPanel kind="credential" id={id} />;
}
