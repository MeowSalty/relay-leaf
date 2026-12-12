import { useQuery } from "@tanstack/react-query";
import { BarChart3, CalendarClock, CircleAlert, Eraser, RotateCcw, Search, X } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { api, listQuery, type MutationResult } from "./api";
import {
  nameOf, protocols, type Credential, type GatewayKey, type Item, type Protocol, type Upstream,
} from "./configuration";
import { useOperation } from "./resources";
import {
  Badge, Button, Confirm, DateTime, Empty, ErrorNotice, Field, IdPill, Loading,
  MutationNotice, PageHeader, Panel, RefreshButton, ResourceReference,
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
  counters: Record<string, Counter>;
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

type Attempt = {
  request_id?: string;
  ordinal?: number;
  started_at?: string;
  finished_at?: string;
  sending?: string;
  transport_error?: string;
  upstream_id?: string;
  credential_id?: string;
  native?: string;
  version?: string;
  operation?: string;
  wire_model?: string;
  reported_model?: string;
  status?: number;
  state?: string;
  usage?: unknown;
};

type Observation = {
  id: string;
  started_at: string;
  caller_id?: string;
  request_profile_id?: string;
  profile_revision?: string;
  operation?: string;
  model?: string;
  model_state?: string;
  authentication?: string;
  stage: string;
  delivery?: DeliveryFact;
  attempts?: Attempt[];
  usage_views?: UsageViews;
};

type Diagnostic = {
  attempt?: number;
  policy_id?: string;
  revision?: string;
  window?: string;
  category: string;
  at?: string;
  text?: string;
  text_state?: string;
  truncated?: boolean;
};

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
};

type Filters = {
  since: string;
  until: string;
  caller_id: string;
  limit: string;
  upstream_id: string;
  credential_id: string;
  wire_model: string;
};

type ClearResult = MutationResult & {
  logical_complete: boolean;
  physical_complete: boolean;
};

type TimePresetKey = "15m" | "1h" | "24h" | "7d" | "all";
type ActiveTimeMode = TimePresetKey | "custom";
type DrawerTab = "usage" | "attempts" | "diagnostics";

const emptyFilters: Filters = {
  since: "",
  until: "",
  caller_id: "",
  limit: "50",
  upstream_id: "",
  credential_id: "",
  wire_model: "",
};

const timePresets: { key: TimePresetKey; label: string; durationMs: number }[] = [
  { key: "15m", label: "近 15 分钟", durationMs: 15 * 60 * 1000 },
  { key: "1h", label: "近 1 小时", durationMs: 60 * 60 * 1000 },
  { key: "24h", label: "近 24 小时", durationMs: 24 * 60 * 60 * 1000 },
  { key: "7d", label: "近 7 天", durationMs: 7 * 24 * 60 * 60 * 1000 },
  { key: "all", label: "不限时间", durationMs: 0 },
];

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

function queryFilter(filters: Filters, attempts = false): string {
  const query = new URLSearchParams({ limit: normalizeLimit(filters.limit) });
  const sinceISO = toISOOrEmpty(filters.since);
  const untilISO = toISOOrEmpty(filters.until);
  if (sinceISO) query.set("since", sinceISO);
  if (untilISO) query.set("until", untilISO);
  if (filters.caller_id.trim()) query.set("caller_id", filters.caller_id.trim());
  if (attempts) {
    if (filters.upstream_id.trim()) query.set("upstream_id", filters.upstream_id.trim());
    if (filters.credential_id.trim()) query.set("credential_id", filters.credential_id.trim());
    if (filters.wire_model.trim()) query.set("wire_model", filters.wire_model.trim());
  }
  return query.toString();
}

function hasInvalidTimeOrder(since: string, until: string): boolean {
  if (!since || !until) return false;
  const start = new Date(since).getTime();
  const end = new Date(until).getTime();
  return !Number.isNaN(start) && !Number.isNaN(end) && start > end;
}

function hasActiveFilter(filters: Filters, byAttempt: boolean): boolean {
  if (filters.since || filters.until || filters.caller_id.trim() || filters.limit !== "50") return true;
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

function resolveRequestStage(item: Observation): { label: string; tone: "good" | "warn" | "danger" | "neutral" } {
  if (item.stage === "delivery") {
    const deliveryState = item.delivery?.state ?? item.usage_views?.delivery_state;
    const deliveredOrdinal = item.delivery?.attempt;
    const deliveredAttempt = deliveredOrdinal && item.attempts && deliveredOrdinal > 0 && deliveredOrdinal <= item.attempts.length
      ? item.attempts[deliveredOrdinal - 1]
      : undefined;
    const status = deliveredAttempt?.status;
    if (deliveryState === "partial") return { label: "部分交付", tone: "warn" };
    if (deliveryState === "unknown") return { label: "交付待核实", tone: "warn" };
    if (status && status >= 500) return { label: `上游错误 (${status})`, tone: "danger" };
    if (status && status >= 400) return { label: `上游错误 (${status})`, tone: "warn" };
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

function httpStatusTone(status: number): "good" | "warn" | "danger" | "neutral" {
  if (status >= 200 && status < 300) return "good";
  if (status >= 400 && status < 500) return "warn";
  if (status >= 500) return "danger";
  return "neutral";
}

function AttemptStatusBadges({ status, state, transportError }: {
  status?: number;
  state?: string;
  transportError?: string;
}) {
  const mappedState = state ? attemptStateLabels[state] : undefined;
  const stateTone = mappedState
    ? (state === "ended" && status && status >= 400 ? "neutral" : mappedState.tone)
    : "neutral";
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
    {transportError && (
      <span className="text-xs text-muted-foreground">
        {transportErrorLabels[transportError] ?? transportError}
      </span>
    )}
    {status == null && !state && <span className="text-muted-foreground">—</span>}
  </div>;
}

function formatOperationLabel(operation?: string): string {
  if (!operation) return "—";
  const parts = operation.split("/");
  if (parts.length === 3) {
    const [family, version, op] = parts;
    const familyLabel = Object.hasOwn(protocols, family) ? protocols[family as Protocol] : family;
    return `${familyLabel} · ${version}/${op}`;
  }
  return operation;
}

function CallerIdentityCell({ callerId, keys }: { callerId?: string; keys?: GatewayKey[] }) {
  if (!callerId) return <span className="text-muted-foreground">—</span>;
  const matched = keys?.find((entry) => entry.id === callerId);
  if (matched) {
    const displayName = matched.display_name?.trim();
    return <span className="inline-flex flex-wrap items-center gap-1.5">
      <span className={displayName ? "font-medium text-foreground" : "text-muted-foreground"}>
        {displayName || "Key"}
      </span>
      <IdPill id={callerId} />
    </span>;
  }
  return <span className="mono-num text-xs text-muted-foreground">Key #{callerId}</span>;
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
  const [draft, setDraft] = useState<Filters>(emptyFilters);
  const [filters, setFilters] = useState<Filters>(emptyFilters);
  const [timeMode, setTimeMode] = useState<ActiveTimeMode>("all");
  const [showTimeDetails, setShowTimeDetails] = useState(false);

  const [selection, setSelection] = useState<string>();
  const [drawerTab, setDrawerTab] = useState<DrawerTab>("usage");
  const [byAttempt, setByAttempt] = useState(false);

  const [statsView, setStatsView] = useState<"delivery" | "all">("delivery");
  const [showStatsPanel, setShowStatsPanel] = useState(false);
  const [showClearPanel, setShowClearPanel] = useState(false);

  const [clearUntil, setClearUntil] = useState("");
  const [clearScope, setClearScope] = useState<"main" | "text">("text");
  const clear = useOperation<ClearResult>();

  const drawerHeadingRef = useRef<HTMLHeadingElement>(null);
  const pendingFocusDrawer = useRef(false);
  const tabsBaseId = useId();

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

  const query = useQuery({
    queryKey: ["observations", filters],
    enabled: !byAttempt,
    queryFn: ({ signal }) =>
      api<{ items: Observation[]; coverage?: unknown }>("/observations?" + queryFilter(filters), { signal }),
  });

  const attempts = useQuery({
    queryKey: ["observation-attempts", filters],
    enabled: byAttempt,
    queryFn: ({ signal }) =>
      api<{ items: Attempt[]; coverage?: unknown }>("/observations/attempts?" + queryFilter(filters, true), { signal }),
  });

  const stats = useQuery({
    queryKey: ["observation-stats", filters, byAttempt, statsView],
    enabled: showStatsPanel,
    queryFn: ({ signal }) => {
      const path = byAttempt ? "/observations/attempts/stats?" : "/observations/stats?view=" + statsView + "&";
      return api<{ stats: StatsPayload; coverage?: unknown }>(path + queryFilter(filters, byAttempt), { signal });
    },
  });

  const items = query.data?.items ?? [];
  const attemptItems = attempts.data?.items ?? [];
  const selected = !byAttempt && selection ? items.find((item) => item.id === selection) : undefined;
  const coverage = (showStatsPanel && stats.data ? stats.data : byAttempt ? attempts.data : query.data)?.coverage;
  const timeRangeError = hasInvalidTimeOrder(draft.since, draft.until) ? "开始时间不能晚于结束时间。" : undefined;

  useEffect(() => {
    if (!selected || !pendingFocusDrawer.current) return;
    pendingFocusDrawer.current = false;
    const heading = drawerHeadingRef.current;
    if (heading) {
      heading.focus({ preventScroll: true });
      if (typeof heading.scrollIntoView === "function") {
        heading.scrollIntoView({ behavior: "smooth", block: "nearest" });
      }
    }
  }, [selected]);

  function selectRequest(id: string) {
    pendingFocusDrawer.current = true;
    setSelection(id);
  }

  function applyTimePreset(preset: { key: TimePresetKey; durationMs: number }) {
    const since = preset.durationMs > 0 ? toLocalDateTimeInput(new Date(Date.now() - preset.durationMs)) : "";
    const nextFilters: Filters = {
      ...draft,
      since,
      until: "",
      limit: normalizeLimit(draft.limit),
    };
    setTimeMode(preset.key);
    setDraft(nextFilters);
    setSelection(undefined);
    setFilters(nextFilters);
  }

  function resetAllFilters() {
    setTimeMode("all");
    setDraft(emptyFilters);
    setSelection(undefined);
    setFilters(emptyFilters);
  }

  async function refresh() {
    const result = await (byAttempt ? attempts.refetch() : query.refetch());
    if (showStatsPanel) await stats.refetch();
    if (result.isSuccess) clear.clearError();
  }

  const isSplitView = !byAttempt && !!selected;

  return <>
    <PageHeader
      title="用量与观测"
      description="查询已保存的请求、Attempt 发送尝试、上游用量报告与策略诊断。"
      actions={<>
        <Button
          variant={showStatsPanel ? "default" : "outline"}
          aria-pressed={showStatsPanel}
          aria-expanded={showStatsPanel}
          onClick={() => setShowStatsPanel((prev) => !prev)}
        >
          <BarChart3 size={14} />聚合统计
        </Button>
        <Button
          variant={showClearPanel ? "default" : "outline"}
          aria-pressed={showClearPanel}
          aria-expanded={showClearPanel}
          onClick={() => setShowClearPanel((prev) => !prev)}
        >
          <Eraser size={14} />清理历史记录…
        </Button>
        <RefreshButton
          busy={byAttempt ? attempts.isFetching : query.isFetching}
          onClick={() => void refresh()}
        />
      </>}
    />

    <div className="section-stack">
      <Panel>
        <form
          className="grid min-w-0 grid-cols-[minmax(0,1fr)] gap-3.5 p-4"
          onSubmit={(event) => {
            event.preventDefault();
            if (timeRangeError) {
              setShowTimeDetails(true);
              return;
            }
            const normalized: Filters = { ...draft, limit: normalizeLimit(draft.limit) };
            setDraft(normalized);
            setSelection(undefined);
            setFilters(normalized);
          }}
        >
          <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border pb-3">
            <div className="view-switcher" role="group" aria-label="观测查询粒度">
              <button
                type="button"
                data-active={!byAttempt}
                aria-pressed={!byAttempt}
                onClick={() => {
                  setSelection(undefined);
                  setByAttempt(false);
                }}
              >
                按请求查询
              </button>
              <button
                type="button"
                data-active={byAttempt}
                aria-pressed={byAttempt}
                onClick={() => {
                  setSelection(undefined);
                  setByAttempt(true);
                }}
              >
                按 Attempt 尝试查询
              </button>
            </div>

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
                精确起止 / 上限 ({draft.limit || "50"})
              </Button>
            </div>
          </div>

          <div className={byAttempt
            ? "grid grid-cols-1 items-end gap-3 sm:grid-cols-2 lg:grid-cols-5"
            : "grid grid-cols-1 items-end gap-3 sm:grid-cols-[minmax(0,22rem)_auto]"}>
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

            <div className="form-actions">
              <Button type="submit">查询观测</Button>
              {(hasActiveFilter(draft, byAttempt) || hasActiveFilter(filters, byAttempt)) && (
                <Button variant="quiet" onClick={resetAllFilters}>
                  <RotateCcw size={13} />重置
                </Button>
              )}
            </div>
          </div>

          {(showTimeDetails || timeMode === "custom" || !!timeRangeError) && (
            <div className="grid grid-cols-1 items-start gap-3 rounded-[8px] border border-border bg-muted/35 p-3 sm:grid-cols-3">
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
              <Field label="最多显示（1–200 条）">
                <input
                  type="number"
                  required
                  min="1"
                  max="200"
                  className="mono-num"
                  value={draft.limit}
                  onChange={(event) => setDraft({ ...draft, limit: event.target.value })}
                />
              </Field>
            </div>
          )}
        </form>
      </Panel>

      <CoverageBanner value={coverage} />

      {showClearPanel && (
        <Panel
          title="清理历史记录"
          description="按保留范围与截止时刻清理已落库记录；逻辑水位提交后立即对查询生效。"
          actions={<Button variant="quiet" onClick={() => setShowClearPanel(false)}>收起 <X size={14} /></Button>}
        >
          <div className="form">
            <MutationNotice data={clear.data} />
            {clear.data && (
              <p role="status" className="text-xs text-muted-foreground">
                逻辑清理 {clear.data.logical_complete ? "完成" : "待核实"} · 物理空间回收 {clear.data.physical_complete ? "完成" : "待核实"}
              </p>
            )}
            {clear.error && (
              <ErrorNotice error={clear.error} reload={clear.blocked ? () => void refresh() : undefined} />
            )}
            <div className="form-grid">
              <Field label="清理范围">
                <select value={clearScope} onChange={(event) => setClearScope(event.target.value as "main" | "text")}>
                  <option value="text">仅诊断文本（保留请求与用量主记录）</option>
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
                    async () => {
                      await refresh();
                    },
                  )}
              />
            </div>
          </div>
        </Panel>
      )}

      {showStatsPanel && (
        <Panel
          title={byAttempt ? "Attempt 尝试聚合统计" : "请求用量聚合统计"}
          description="统计仅汇总当前筛选范围内的已落库记录，不同计量语义分组独立小计。"
          actions={<>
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
            <RefreshButton busy={stats.isFetching} label="刷新统计" onClick={() => void stats.refetch()} />
            <Button variant="quiet" onClick={() => setShowStatsPanel(false)}>收起 <X size={14} /></Button>
          </>}
        >
          <div className="form">
            {stats.isLoading && <Loading />}
            {stats.error && <ErrorNotice error={stats.error} reload={() => void stats.refetch()} />}
            {stats.data && <>
              <div className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                <span>
                  共纳入 <strong className="mono-num text-foreground">{stats.data.stats.count}</strong> 条已保存{byAttempt ? "尝试" : "请求"}
                </span>
                <Badge tone="warn">保存覆盖待核实</Badge>
                {!!stats.data.stats.unclassified && (
                  <Badge tone="neutral">计量语义待核实 {stats.data.stats.unclassified} 项</Badge>
                )}
                {!!stats.data.stats.unknown_start && (
                  <Badge tone="neutral">尝试开始时间未知 {stats.data.stats.unknown_start} 项</Badge>
                )}
              </div>
              {!stats.data.stats.groups.length && (
                <Empty>当前筛选范围内暂无可归组的用量计数</Empty>
              )}
              {stats.data.stats.groups.map((group) => (
                <div className="grid gap-2" key={group.semantics}>
                  <h3 className="text-[13px] font-semibold">{groupLabels[group.semantics] ?? group.semantics}</h3>
                  <CountTable counts={group.counters} />
                </div>
              ))}
            </>}
          </div>
        </Panel>
      )}

      {!byAttempt && (
        <div className={isSplitView ? "grid grid-cols-1 xl:grid-cols-12 gap-4 items-start" : undefined}>
          <div className={isSplitView ? "min-w-0 xl:col-span-7" : undefined}>
            <Panel title="已保存请求">
              {query.isLoading && <Loading />}
              {query.error && (
                <div className="p-4">
                  <ErrorNotice error={query.error} reload={() => void refresh()} />
                </div>
              )}
              {query.data && (
                <div className="table-toolbar">
                  <span>
                    当前显示 <strong className="mono-num text-foreground">{items.length}</strong> 条请求
                    {items.length > 0 && " · 点击任意请求行可在侧栏查看用量、Attempts 与策略诊断"}
                  </span>
                  {selected && (
                    <Button variant="quiet" className="!min-h-7 !px-2 !py-0.5 !text-xs" onClick={() => setSelection(undefined)}>
                      取消选中 #{selected.id.slice(0, 8)}
                    </Button>
                  )}
                </div>
              )}
              {query.data && !items.length && <Empty>暂无符合筛选条件的已保存请求记录</Empty>}
              {!!items.length && (
                <div className="table-scroll">
                  <table className="data-table">
                    <thead>
                      <tr>
                        <th scope="col">请求</th>
                        <th scope="col">开始时间</th>
                        <th scope="col">调用方</th>
                        <th scope="col">原生操作 / 模型</th>
                        <th scope="col">状态与尝试</th>
                      </tr>
                    </thead>
                    <tbody>
                      {items.map((item) => {
                        const isSelected = selected?.id === item.id;
                        const stageInfo = resolveRequestStage(item);
                        const attemptCount = item.attempts?.length ?? 0;
                        return (
                          <tr
                            key={item.id}
                            className="cursor-pointer transition-colors"
                            style={isSelected ? { background: "var(--brand-soft)" } : undefined}
                            onClick={() => selectRequest(item.id)}
                          >
                            <td>
                              <Button
                                variant="quiet"
                                className="mono-num !px-2 !py-1 !text-xs font-semibold"
                                aria-pressed={isSelected}
                                onClick={(event) => {
                                  event.stopPropagation();
                                  selectRequest(item.id);
                                }}
                              >
                                #{item.id}
                              </Button>
                            </td>
                            <td className="whitespace-nowrap">
                              <DateTime value={item.started_at} />
                            </td>
                            <td>
                              <CallerIdentityCell callerId={item.caller_id} keys={gatewayKeysQuery.data} />
                            </td>
                            <td>
                              <div className="grid gap-0.5">
                                <span className="text-xs text-muted-foreground">{formatOperationLabel(item.operation)}</span>
                                {item.model ? <code className="text-xs font-medium">{item.model}</code> : <span className="text-xs text-muted-foreground">—</span>}
                              </div>
                            </td>
                            <td>
                              <div className="flex flex-wrap items-center gap-2">
                                <span title={"阶段: " + item.stage}>
                                  <Badge tone={stageInfo.tone}>{stageInfo.label}</Badge>
                                </span>
                                <span className="mono-num text-xs text-muted-foreground">{attemptCount} 次尝试</span>
                              </div>
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </Panel>
          </div>

          {selected && (
            <aside
              aria-label={`请求 #${selected.id} 详情`}
              className="surface order-first min-w-0 xl:order-none xl:col-span-5 xl:sticky xl:top-4 xl:flex xl:max-h-[calc(100dvh-2rem)] xl:flex-col"
            >
              <div className="border-b border-border px-4.5 py-3.5">
                <div className="flex items-start justify-between gap-2">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <h2
                        ref={drawerHeadingRef}
                        tabIndex={-1}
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
                    </div>
                  </div>
                  <Button
                    variant="outline"
                    className="!min-h-7.5 shrink-0 !px-2.5 !py-1 !text-xs"
                    aria-label="关闭详情"
                    onClick={() => setSelection(undefined)}
                  >
                    关闭详情 <X size={13} />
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
              </div>

              <div className="setup-tabs px-4.5 pt-1.5" role="tablist" aria-label="请求详情视图">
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
                  策略诊断
                </button>
              </div>

              <div className="min-w-0 xl:flex-1 xl:overflow-y-auto">
                {drawerTab === "usage" && (
                  <div
                    role="tabpanel"
                    id={tabsBaseId + "-panel-usage"}
                    aria-labelledby={tabsBaseId + "-tab-usage"}
                  >
                    {selected.usage_views ? (
                      <RequestUsage value={selected.usage_views} delivery={selected.delivery} />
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
                    className="grid gap-3 p-4.5"
                  >
                    {!selected.attempts?.length && <Empty>暂无本请求的已保存发送尝试</Empty>}
                    {selected.attempts?.map((attempt, index) => {
                      const ordinal = attempt.ordinal ?? index + 1;
                      const isDelivered = selected.delivery?.attempt === ordinal && selected.delivery.state !== "unknown";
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
                            />
                          </div>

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
                            </div>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="text-muted-foreground">报告 model：</span>
                              {attempt.reported_model ? <code>{attempt.reported_model}</code> : <span>—</span>}
                            </div>
                          </div>

                          {attempt.usage != null && (
                            <details className="border-t border-border/70 pt-2">
                              <summary className="text-xs font-medium text-primary">查看原始用量报告 (JSON)</summary>
                              <pre className="json-view mt-2">{JSON.stringify(attempt.usage, null, 2)}</pre>
                            </details>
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
          )}
        </div>
      )}

      {byAttempt && (
        <Panel title="已保存 Attempt 尝试">
          {attempts.isLoading && <Loading />}
          {attempts.error && (
            <div className="p-4">
              <ErrorNotice error={attempts.error} reload={() => void attempts.refetch()} />
            </div>
          )}
          {attempts.data && (
            <div className="table-toolbar">
              <span>
                当前显示 <strong className="mono-num text-foreground">{attemptItems.length}</strong> 条发送尝试
              </span>
            </div>
          )}
          {attempts.data && !attemptItems.length && <Empty>暂无符合筛选条件的已保存发送尝试</Empty>}
          {!!attemptItems.length && (
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th scope="col">请求 / 序号</th>
                    <th scope="col">尝试开始时间</th>
                    <th scope="col">上游接入</th>
                    <th scope="col">上游凭据</th>
                    <th scope="col">出站 / 报告 model</th>
                    <th scope="col">状态</th>
                    <th scope="col">原始报告</th>
                  </tr>
                </thead>
                <tbody>
                  {attemptItems.map((item, idx) => (
                    <tr key={(item.request_id ?? "req") + "/" + (item.ordinal ?? idx)}>
                      <td>
                        <div className="flex flex-wrap items-center gap-1.5">
                          <code className="text-xs">{item.request_id ?? "—"}</code>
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
                        <div className="grid gap-0.5">
                          {item.wire_model ? <code className="text-xs font-medium">{item.wire_model}</code> : <span className="text-muted-foreground">—</span>}
                          {item.reported_model && item.reported_model !== item.wire_model && (
                            <span className="text-xs text-muted-foreground">报告: <code>{item.reported_model}</code></span>
                          )}
                        </div>
                      </td>
                      <td>
                        <AttemptStatusBadges
                          status={item.status}
                          state={item.state}
                          transportError={item.transport_error}
                        />
                      </td>
                      <td>
                        {item.usage != null ? (
                          <details>
                            <summary className="text-xs font-medium text-primary">查看报告</summary>
                            <pre className="json-view mt-1.5">{JSON.stringify(item.usage, null, 2)}</pre>
                          </details>
                        ) : (
                          <span className="text-muted-foreground">—</span>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Panel>
      )}
    </div>
  </>;
}

function Diagnostics({ id }: { id: string }) {
  const [text, setText] = useState(false);
  const [requested, setRequested] = useState(false);
  const query = useQuery({
    queryKey: ["diagnostics", id, text],
    enabled: requested,
    queryFn: ({ signal }) =>
      api<{ items: Diagnostic[] }>(
        "/observations/" + encodeURIComponent(id) + "/diagnostics" + (text ? "?text=true" : ""),
        { signal },
      ),
    gcTime: 0,
  });

  return <section className="form" aria-label="策略诊断">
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
        <Button variant="outline" onClick={() => setText(false)}>隐藏诊断文本</Button>
      ) : (
        <Confirm
          label="读取诊断文本"
          title="读取诊断文本"
          description="已保存的诊断文本可能包含请求或响应相关的业务敏感内容，确认继续读取？"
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
        按需加载本请求的策略执行诊断记录；结构化元数据与敏感诊断文本分离读取。
      </p>
    )}
    {query.isLoading && <Loading />}
    {query.error && <ErrorNotice error={query.error} />}
    {query.data?.items.length === 0 && <Empty>本请求暂无已保存策略诊断</Empty>}

    {!!query.data?.items.length && (
      <div className="grid gap-2.5">
        {query.data.items.map((item, index) => (
          <article key={index} className="grid gap-1.5 rounded-[8px] border border-border bg-muted/35 p-3.5 text-xs">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1.5">
                <strong className="text-[13px] text-foreground">{item.category}</strong>
                {item.window && <Badge dot={false}>{item.window}</Badge>}
                {item.attempt != null && item.attempt > 0 && <span className="id-pill">尝试 #{item.attempt}</span>}
              </div>
              {item.at && <DateTime value={item.at} />}
            </div>

            {item.policy_id && (
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="text-muted-foreground">策略：</span>
                <ResourceReference category="policies" id={item.policy_id} />
                {item.revision && (
                  <>
                    <span className="text-muted-foreground">· 版本</span>
                    <code>{item.revision}</code>
                  </>
                )}
              </div>
            )}

            {item.text && <pre className="json-view mt-1">{item.text}</pre>}
            {text && item.text_state === "policy_excluded" && (
              <p className="text-muted-foreground">诊断文本已按保留规则退出或过期清理。</p>
            )}
            {text && item.truncated && (
              <p className="text-muted-foreground">诊断文本超出单条预算，已截断保存。</p>
            )}
          </article>
        ))}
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
  partial: "部分",
  unknown: "未知",
  null: "无报告",
};

const groupLabels: Record<string, string> = {
  openai_generation: "OpenAI 生成",
  anthropic_generation: "Anthropic 生成",
  gemini_generation: "Gemini 生成",
  "responses/compact": "Responses 压缩",
  "messages/count_tokens": "Messages 预计数",
  "gemini/count_tokens": "Gemini 预计数",
};

function CountTable({ counts }: { counts: Record<string, Counter> }) {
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
        {Object.entries(counts).map(([key, item]) => (
          <tr key={key}>
            <td>{countLabels[key] ?? key}</td>
            <td className="mono-num text-right font-semibold">{item.value ?? "—"}</td>
            <td className="text-xs text-muted-foreground">
              {item.source ?? (item.completeness ? completenessLabels[item.completeness] ?? item.completeness : "—")}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  </div>;
}

function RequestUsage({ value, delivery }: { value: UsageViews; delivery?: DeliveryFact }) {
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
            <Badge tone={deliveryCompleteness === "complete" ? "good" : "warn"}>
              {completenessLabels[deliveryCompleteness] ?? deliveryCompleteness}
            </Badge>
          )}
        </div>
      </div>
      {hasDeliveryCounters ? (
        <CountTable counts={reports} />
      ) : (
        <p className="rounded-[7px] border border-border bg-muted/35 px-3 py-2.5 text-xs text-muted-foreground">
          {value.delivery_state === "unknown" ? "交付来源待核实，无法归属具体尝试用量。" : "暂无该次实际交付的用量报告。"}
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

  if (gaps.length === 0) {
    return <div role="status" className="notice notice-warn items-center px-3.5 py-2.5 text-xs">
      <CircleAlert size={15} />
      <div>
        <strong>ⓘ 保存覆盖待核实：</strong>
        统计与列表仅涵盖已落库样本；当前所选时段未发现已知队列丢弃或写入缺口（样本不作计费级全覆盖承诺）。
      </div>
    </div>;
  }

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
