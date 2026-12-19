import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowUpRight, ChevronDown, ChevronRight, ChevronUp, Plus, RotateCcw, Save, Search, Trash2 } from "lucide-react";
import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import {
  APIError, api, blockScopeLabel, clearBodyForCooldown, clearCooldowns, cooldownTriggerLabel, detailQuery,
  formatDurationMs, formatSecondsLabel, formatSuccessRate, formatTokensPerSec, healthTierLabel, listQuery, runtimeHealthQuery,
  type ActiveCooldown, type Detail, type HealthTier, type Marks, type MutationResult, type OutcomeCounts,
  type OutboundProxySummary, type PolicyReference, type Problem, type RuntimeBucket,
} from "./api";
import {
  CredentialCoverageMatrix, CredentialFields, GatewayKeyFields, ProfileFields, UpstreamFields, concreteAuthFullLabel,
  credentialBindingSummary, credentialPayload, effectiveAuthentication, hasNonEmptyModelConfig, keyPayload, nameOf, newCredential, newKey,
  newProfile, newUpstream, operationNames, patchCredential, patchKey, patchProfile, patchUpstream, profilePayload,
  protocols, upstreamPayload,
  type Credential, type Item, type Protocol, type Upstream,
} from "./configuration";
import {
  FloatingSaveBar, ProblemModal, classifyBlockingProblem, notifyError, notifyMutation, toast,
  useProblemModal,
} from "./feedback";
import {
  Badge, Button, Confirm, CreationActions, CredentialLayout, Empty, ErrorNotice, IdPill, Loading, MutationNotice,
  PageHeader, Panel, RefreshButton, ResourceReference, UnsavedChangesGuard, applicationLabels, revealInvalid,
} from "./ui";
import { modelResource, NewModelsPage, policyResource } from "./models-policy";
import { proxyResource } from "./proxies";

export type ResourceCategory = "upstreams" | "proxies" | "credentials" | "request-profiles" | "gateway-keys" | "models" | "policies";
export const resourceNames: Record<ResourceCategory, { title: string; noun: string; description: string; idColumnTitle?: string }> = {
  upstreams: { title: "上游接入", noun: "上游接入", description: "按原生接口管理出站连接地址、运行限制及所属凭据。" },
  proxies: { title: "出站代理", noun: "出站代理", description: "维护可复用的 HTTP/HTTPS/SOCKS5 出站代理，供上游接入按需选用。" },
  credentials: { title: "上游凭据", noun: "凭据", description: "维护所属上游的 API 密钥、模型目录范围和标签。" },
  "request-profiles": { title: "请求配置", noun: "请求配置", description: "为调用方配置上游与凭据准入范围、调度分流、重试与超时策略。" },
  "gateway-keys": {
    title: "网关 Key",
    noun: "网关 Key",
    description: "发放客户端调用网关 Key 并绑定请求配置；Key 编号即观测中的调用方 ID。",
    idColumnTitle: "编号（调用方 ID）",
  },
  models: { title: "公开模型", noun: "公开模型", description: "维护客户端请求名、Models.dev 基准关联与上游模型匹配规则。" },
  policies: { title: "策略源码", noun: "策略", description: "维护可挂接到请求配置、上游与凭据的 Starlark 请求/响应策略脚本。" },
};

type Editor<T> = (props: {
  value: T;
  saved?: T;
  onChange: (value: T) => void;
  error?: Error;
  fixedUpstream?: string;
  problem?: Problem;
  focusInterface?: { family: Protocol; seq: number };
  onOpenCredentials?: () => void;
  active?: boolean;
}) => ReactNode;
export interface Resource<T extends Item, R = PolicyReference> {
  category: ResourceCategory;
  initial: T;
  Columns: { title: string; display: (item: T) => ReactNode }[];
  Editor: Editor<T>;
  create: (value: T) => unknown;
  patch: (before: T, after: T, marks: Marks) => object;
  getEnabled?: (item: T) => boolean | undefined;
  canDelete?: boolean;
  BeforeForm?: (props: { id: string }) => ReactNode;
  Additional?: (props: { item: T; marks: Marks; references?: R[]; reload: () => Promise<void> }) => ReactNode;
  BeforeList?: () => ReactNode;
  label?: (item: T) => string;
  searchText?: (item: T) => string[];
}

let activeOperations = 0;
const operationListeners = new Set<() => void>();

function changeActiveOperations(delta: number) {
  activeOperations = Math.max(0, activeOperations + delta);
  operationListeners.forEach((listener) => listener());
}

function subscribeOperations(listener: () => void) {
  operationListeners.add(listener);
  return () => { operationListeners.delete(listener); };
}

export function useActiveOperations(): number {
  return useSyncExternalStore(subscribeOperations, () => activeOperations, () => 0);
}

export function useOperation<T>() {
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error>();
  const [data, setData] = useState<T>();
  const [cannotRead, setCannotRead] = useState(false);
  const running = useRef(false);
  async function run(
    action: () => Promise<T>,
    onSuccess?: (value: T) => Promise<void> | void,
    onError?: (error: Error, meta?: { cannotRead: boolean }) => void,
  ) {
    if (running.current) return;
    running.current = true;
    changeActiveOperations(1);
    setBusy(true);
    setError(undefined);
    setData(undefined);
    setCannotRead(false);
    try {
      const result = await action();
      setData(result);
      try {
        await onSuccess?.(result);
      } catch (refreshError) {
        const readErr = new Error("操作已获确认，当前状态重新读取失败。", { cause: refreshError });
        setError(readErr);
        setCannotRead(true);
        onError?.(readErr, { cannotRead: true });
      }
    } catch (error) {
      const err = error instanceof Error ? error : new Error(String(error));
      setError(err);
      onError?.(err, { cannotRead: false });
      if (err instanceof APIError && err.status === 401) {
        await queryClient.invalidateQueries({ queryKey: ["session"] });
      }
    } finally {
      running.current = false;
      changeActiveOperations(-1);
      setBusy(false);
    }
  }
  const blocked = cannotRead || error instanceof APIError && ["commit_unknown", "edit_baseline"].includes(error.problem.code);
  return { busy, error, data, run, blocked, cannotRead, clearError: () => { setError(undefined); setCannotRead(false); }, clearData: () => setData(undefined) };
}

export async function refreshResources(client: ReturnType<typeof useQueryClient>, excludePath?: string) {
  await Promise.all([
    client.invalidateQueries({
      queryKey: ["resources"],
      predicate: excludePath ? (query) => query.queryKey[1] !== excludePath : undefined,
    }),
    client.invalidateQueries({ queryKey: ["status"] }),
    client.invalidateQueries({ queryKey: ["publication"] }),
  ]);
}

function Enabled({ enabled }: { enabled?: boolean }) {
  if (enabled === undefined) return <span className="text-muted-foreground">未知</span>;
  return <Badge tone={enabled ? "good" : "neutral"}>{enabled ? "启用" : "停用"}</Badge>;
}

function healthTierTone(tier?: HealthTier): "good" | "warn" | "danger" {
  if (tier === "suspended") return "danger";
  if (tier === "degraded") return "warn";
  return "good";
}

function formatErrorRatePct(rate: number): string {
  const pct = rate * 100;
  return `${pct >= 99.95 ? "100" : pct.toFixed(1).replace(/\.0$/, "")}%`;
}

function RuntimeSummaryCell({ kind, id }: { kind: "upstream" | "credential"; id: string }) {
  const query = useQuery(runtimeHealthQuery());
  if (query.isLoading) return <span className="text-xs text-muted-foreground">—</span>;
  if (query.error || !query.data) return <span className="text-xs text-muted-foreground">—</span>;
  const entry = kind === "upstream"
    ? query.data.upstreams.find((u) => u.upstream_id === id)
    : query.data.credentials.find((c) => c.credential_id === id);
  if (!entry) return <span className="text-xs text-muted-foreground">无近期调用</span>;

  const rate = formatSuccessRate(entry.window);
  const windowLabel = formatSecondsLabel(query.data.window_seconds);
  const concurrencyText = entry.concurrency_limit > 0
    ? `${entry.in_flight}/${entry.concurrency_limit}`
    : `${entry.in_flight}`;
  const hasCalls = entry.window.total > 0;
  const rateTone = rate == null ? "neutral"
    : entry.window.server_or_transport > 0 || entry.window.rate_limited_429 > 0 ? "warn"
    : "good";
  const suspensions = entry.active_suspensions ?? 0;
  const isSuspended = entry.health_tier === "suspended" || suspensions > 0;
  const isDegraded = !isSuspended && entry.health_tier === "degraded";

  return <div className="flex flex-wrap items-center gap-1.5 text-xs">
    {isSuspended && (
      <Badge tone="danger" className="mono-num">
        {suspensions > 1 ? `已隔离 (${suspensions})` : "已隔离"}
      </Badge>
    )}
    {isDegraded && (
      <Badge tone="warn">降级</Badge>
    )}
    <span className="mono-num text-muted-foreground" title="当前在途并发">并发 {concurrencyText}</span>
    {entry.active_cooldowns > 0 && (
      <Badge tone="warn" className="mono-num">{entry.active_cooldowns} 冷却</Badge>
    )}
    {hasCalls ? (
      rate != null ? (
        <span title={`近 ${windowLabel}：共 ${entry.window.total} 次，2xx ${entry.window.success_2xx} 次，取消 ${entry.window.canceled} 次`}>
          <Badge tone={rateTone} dot={false} className="mono-num">
            {rate} ({entry.window.total})
          </Badge>
        </span>
      ) : (
        <span className="mono-num text-muted-foreground">仅取消 ({entry.window.canceled})</span>
      )
    ) : (
      <span className="text-muted-foreground">无近期调用</span>
    )}
  </div>;
}

function OutcomePills({ outcomes }: { outcomes: OutcomeCounts }) {
  return <div className="flex flex-wrap items-center gap-1.5 text-xs">
    <Badge tone={outcomes.success_2xx > 0 ? "good" : "neutral"} dot={false} className="mono-num">
      2xx 正常 {outcomes.success_2xx}
    </Badge>
    <Badge tone={outcomes.rate_limited_429 > 0 ? "warn" : "neutral"} dot={false} className="mono-num">
      429 限流 {outcomes.rate_limited_429}
    </Badge>
    <Badge tone={outcomes.client_4xx > 0 ? "warn" : "neutral"} dot={false} className="mono-num">
      其他 4xx {outcomes.client_4xx}
    </Badge>
    <Badge tone={outcomes.server_or_transport > 0 ? "danger" : "neutral"} dot={false} className="mono-num">
      5xx/传输 {outcomes.server_or_transport}
    </Badge>
    <Badge tone="neutral" dot={false} className="mono-num">
      客户端取消 {outcomes.canceled}
    </Badge>
  </div>;
}

function formatBucketClock(iso: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  return `${String(date.getHours()).padStart(2, "0")}:${String(date.getMinutes()).padStart(2, "0")}`;
}

function bucketDominantColor(bucket: RuntimeBucket): string {
  if (bucket.total === 0) return "var(--muted)";
  if (bucket.server_or_transport > 0 && bucket.server_or_transport >= bucket.success_2xx) return "var(--danger-fg)";
  if (bucket.rate_limited_429 > 0 && bucket.rate_limited_429 >= bucket.success_2xx) return "var(--warn-fg)";
  if (bucket.client_4xx > 0 && bucket.client_4xx >= bucket.success_2xx) return "var(--warn-fg)";
  if (bucket.success_2xx > 0) return "var(--good-fg)";
  return "var(--muted-foreground)";
}

function UpstreamRuntimePanel({ id }: { id: string }) {
  const queryClient = useQueryClient();
  const [expanded, setExpanded] = useState(true);
  const query = useQuery(runtimeHealthQuery(id));
  const clearOp = useOperation<{ cleared: number }>();

  const upstream = query.data?.upstreams.find((u) => u.upstream_id === id);
  const cooldowns = query.data?.cooldowns ?? [];
  const activeCooldownCount = cooldowns.filter((item) => item.kind !== "suspend").length;
  const activeSuspensionCount = cooldowns.filter((item) => item.kind === "suspend").length;
  const win = upstream?.window;
  const shortWin = upstream?.short_window;
  const shortTps = formatTokensPerSec(shortWin?.tokens_per_sec);
  const healthTier: HealthTier = upstream?.health_tier ?? (activeSuspensionCount > 0 ? "suspended" : "normal");
  const rate = formatSuccessRate(win);
  const buckets = upstream?.buckets ?? [];
  const maxBucketTotal = Math.max(1, ...buckets.map((b) => b.total));
  const windowLabel = query.data ? formatSecondsLabel(query.data.window_seconds) : "";
  const bucketLabel = query.data ? formatSecondsLabel(query.data.bucket_seconds) : "";

  function handleClearOne(item: ActiveCooldown) {
    const isSuspend = item.kind === "suspend";
    const actionName = isSuspend ? "隔离" : "冷却";
    void clearOp.run(
      () => clearCooldowns(clearBodyForCooldown(item)),
      async (res) => {
        const opLabel = item.operation ? (operationNames[item.operation] ?? item.operation) : "";
        const targetLabel = item.scope === "upstream"
          ? `上游 #${item.upstream_id}`
          : item.scope === "credential"
            ? `凭据 #${item.credential_id}`
            : (item.wire_model || opLabel || "该目标");
        toast.success(
          res.cleared > 0
            ? `已解除 ${targetLabel} 的运行态${actionName}`
            : `该目标已不在${actionName}中`,
          { dedupeKey: "cooldown-clear" },
        );
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ["runtime-health"] }),
          queryClient.invalidateQueries({ queryKey: ["system-overview"] }),
        ]);
      },
      (err) => {
        notifyError(err, { title: `解除${actionName}失败`, dedupeKey: "cooldown-clear-err" });
      },
    );
  }

  function handleClearAll() {
    void clearOp.run(
      () => clearCooldowns({ upstream_id: id }),
      async (res) => {
        toast.success(
          res.cleared > 0
            ? `已解除上游 #${id} 下全部 ${res.cleared} 项冷却/隔离`
            : "当前没有需要解除的冷却或隔离项",
          { dedupeKey: "cooldown-clear" },
        );
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ["runtime-health"] }),
          queryClient.invalidateQueries({ queryKey: ["system-overview"] }),
        ]);
      },
      (err) => {
        notifyError(err, { title: "解除冷却/隔离失败", dedupeKey: "cooldown-clear-err" });
      },
    );
  }

  return <Panel
    title="运行态"
    description={windowLabel
      ? `当前进程统计（近 ${windowLabel}，重启后重置）；仅反映真实请求。`
      : "当前进程统计（重启后重置）；仅反映真实请求。"}
    actions={<>
      {upstream && (
        <Badge tone={healthTierTone(healthTier)}>
          健康：{healthTierLabel(healthTier)}
        </Badge>
      )}
      {upstream && (
        <Badge tone={upstream.in_flight > 0 ? "good" : "neutral"} dot={false} className="mono-num">
          并发 {upstream.in_flight}{upstream.concurrency_limit > 0 ? `/${upstream.concurrency_limit}` : ""}
        </Badge>
      )}
      {activeCooldownCount > 0 && (
        <Badge tone="warn" className="mono-num">{activeCooldownCount} 项冷却</Badge>
      )}
      {activeSuspensionCount > 0 && (
        <Badge tone="danger" className="mono-num">{activeSuspensionCount} 项隔离</Badge>
      )}
      <RefreshButton busy={query.isFetching} onClick={() => void query.refetch()} label="刷新" />
      <Button
        variant="quiet"
        className="!min-h-7.5 !px-2 !py-1 !text-xs"
        aria-expanded={expanded}
        onClick={() => setExpanded((prev) => !prev)}
      >
        {expanded ? <>收起 <ChevronUp size={13} /></> : <>展开 <ChevronDown size={13} /></>}
      </Button>
    </>}
  >
    {expanded && (
      <div className="grid gap-3.5 p-4">
        {query.isLoading && <Loading />}
        {query.error && <ErrorNotice error={query.error} reload={() => void query.refetch()} />}
        {query.data && (
          <>
            <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-3 lg:grid-cols-6">
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">实时健康档位</div>
                <div className="mt-1 flex flex-wrap items-center gap-1.5">
                  <Badge tone={healthTierTone(healthTier)}>{healthTierLabel(healthTier)}</Badge>
                </div>
                {shortWin && (shortWin.sample_count > 0 || shortWin.smoothed_ttfb_ms != null || shortTps != null) && (
                  <div className="mono-num mt-1 text-[11px] text-muted-foreground">
                    {[
                      shortWin.sample_count > 0 ? `短窗错误率 ${formatErrorRatePct(shortWin.error_rate)}` : "",
                      shortWin.smoothed_ttfb_ms != null ? `TTFB ${formatDurationMs(shortWin.smoothed_ttfb_ms)}` : "",
                      shortTps ?? "",
                    ].filter(Boolean).join(" · ")}
                  </div>
                )}
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">实时并发</div>
                <div className="mono-num mt-0.5 text-base font-semibold text-foreground">
                  {upstream ? `${upstream.in_flight}${upstream.concurrency_limit > 0 ? ` / ${upstream.concurrency_limit}` : ""}` : "0"}
                </div>
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">{windowLabel ? `近 ${windowLabel}成功率（排除取消）` : "窗口成功率（排除取消）"}</div>
                <div className="mt-0.5 flex items-baseline gap-1.5">
                  <span className="mono-num text-base font-semibold text-foreground">{rate ?? "—"}</span>
                  <span className="mono-num text-[11.5px] text-muted-foreground">
                    {win && win.total > 0 ? `共 ${win.total} 次` : "无近期调用"}
                  </span>
                </div>
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">首响应头 TTFB (P50 / P95)</div>
                <div className="mono-num mt-0.5 text-sm font-semibold text-foreground">
                  {formatDurationMs(win?.ttfb_p50_ms)} / {formatDurationMs(win?.ttfb_p95_ms)}
                </div>
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">首事件 TTFT (P50 / P95)</div>
                <div className="mono-num mt-0.5 text-sm font-semibold text-foreground">
                  {formatDurationMs(win?.ttft_p50_ms)} / {formatDurationMs(win?.ttft_p95_ms)}
                </div>
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">总耗时 (P50 / P95)</div>
                <div className="mono-num mt-0.5 text-sm font-semibold text-foreground">
                  {formatDurationMs(win?.duration_p50_ms)} / {formatDurationMs(win?.duration_p95_ms)}
                </div>
              </div>
            </div>

            {win && <OutcomePills outcomes={win} />}

            {buckets.length > 0 && (
              <div className="grid gap-1.5">
                <div className="flex items-center justify-between text-[11.5px] text-muted-foreground">
                  <span>{windowLabel ? `近 ${windowLabel}时段分布` : "时段分布"}（{buckets.length} × {bucketLabel || "时段"}，由旧到新）</span>
                  <span className="mono-num">
                    {formatBucketClock(buckets[0].start)} — {formatBucketClock(buckets[buckets.length - 1].end)}
                  </span>
                </div>
                <div className="flex h-10 items-end gap-1 rounded-[7px] border border-border bg-muted/20 px-2 py-1.5" aria-label={windowLabel ? `近 ${windowLabel} ${bucketLabel}分桶趋势` : "时段分桶趋势"}>
                  {buckets.map((bucket) => {
                    const heightPct = bucket.total === 0 ? 14 : Math.max(22, Math.round((bucket.total / maxBucketTotal) * 100));
                    const tooltip = [
                      `${formatBucketClock(bucket.start)}–${formatBucketClock(bucket.end)}`,
                      `共 ${bucket.total} 次`,
                      bucket.total > 0 ? `2xx:${bucket.success_2xx} 429:${bucket.rate_limited_429} 4xx:${bucket.client_4xx} 5xx/传输:${bucket.server_or_transport} 取消:${bucket.canceled}` : "",
                      bucket.duration_p50_ms != null ? `总耗时 P50 ${formatDurationMs(bucket.duration_p50_ms)}` : "",
                    ].filter(Boolean).join(" · ");
                    return (
                      <div
                        key={bucket.start}
                        title={tooltip}
                        className="flex-1 rounded-[3px] transition-opacity hover:opacity-80"
                        style={{
                          height: `${heightPct}%`,
                          background: bucketDominantColor(bucket),
                          opacity: bucket.total === 0 ? 0.45 : 0.9,
                        }}
                      />
                    );
                  })}
                </div>
              </div>
            )}

            {cooldowns.length > 0 && (
              <div className="grid gap-2 border-t border-border pt-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <h3 className="text-xs font-semibold text-foreground">当前冷却与隔离目标 ({cooldowns.length})</h3>
                  <Confirm
                    dangerous={false}
                    label="解除该上游全部冷却/隔离"
                    title="解除该上游全部冷却与隔离"
                    description={`将立即解除上游 #${id} 下全部 ${cooldowns.length} 条冷却与隔离记录，不修改持久配置，也不中断在途请求。`}
                    disabled={clearOp.busy}
                    onConfirm={handleClearAll}
                  />
                </div>
                <div className="table-scroll rounded-[7px] border border-border">
                  <table className="data-table">
                    <thead>
                      <tr>
                        <th scope="col">类型 / 粒度</th>
                        <th scope="col">凭据</th>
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
                          ? (protocols[item.native_interface] ?? item.native_interface)
                          : "";
                        const opLabel = item.operation ? (operationNames[item.operation] ?? item.operation) : "";
                        const triggerTone = isSuspend
                          ? "danger"
                          : item.trigger === "status_429" || item.trigger === "status_4xx" ? "warn" : "danger";
                        const targetDesc = scope === "upstream"
                          ? `上游 #${item.upstream_id}`
                          : scope === "credential"
                            ? `凭据 #${item.credential_id}`
                            : `${item.wire_model || opLabel || "该目标"}（凭据 #${item.credential_id}）`;
                        return (
                          <tr key={rowKey}>
                            <td>
                              <div className="flex flex-wrap items-center gap-1.5">
                                <Badge tone={isSuspend ? "danger" : "warn"}>
                                  {isSuspend ? "隔离" : "冷却"}
                                </Badge>
                                <Badge tone="neutral" dot={false}>
                                  {blockScopeLabel(scope)}
                                </Badge>
                                {!isSuspend && typeof item.level === "number" && Number.isInteger(item.level) && item.level > 0 && (
                                  <Badge tone="neutral" dot={false} className="mono-num" title={`连续失败冷却第 ${item.level} 级`}>
                                    第 {item.level} 级
                                  </Badge>
                                )}
                              </div>
                            </td>
                            <td>
                              {item.credential_id
                                ? <ResourceReference category="credentials" id={item.credential_id} />
                                : <span className="text-xs text-muted-foreground">整上游</span>}
                            </td>
                            <td>
                              {item.native_interface ? (
                                <>
                                  <span className="text-xs text-muted-foreground" title={`${item.native_interface}/${item.version ?? ""}/${item.operation ?? ""}`}>
                                    {ifaceLabel}{opLabel ? ` · ${opLabel}` : ""}{item.version ? ` (${item.version})` : ""}
                                  </span>{" "}
                                  <code className="text-xs font-medium">{item.wire_model || "—"}</code>
                                </>
                              ) : (
                                <span className="text-xs text-muted-foreground">—</span>
                              )}
                            </td>
                            <td>
                              <div className="grid gap-0.5">
                                <div>
                                  <Badge tone={triggerTone}>{cooldownTriggerLabel(item.trigger, item.trigger_status)}</Badge>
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
                              <Confirm
                                dangerous={false}
                                label={isSuspend ? "解除隔离" : "解除冷却"}
                                title={isSuspend ? "解除运行态隔离" : "解除被动冷却"}
                                description={`将立即解除 ${targetDesc} 的运行态${isSuspend ? "隔离" : "冷却"}。`}
                                disabled={clearOp.busy}
                                onConfirm={() => handleClearOne(item)}
                              />
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              </div>
            )}
          </>
        )}
      </div>
    )}
  </Panel>;
}

function CredentialRuntimePanel({ id }: { id: string }) {
  const queryClient = useQueryClient();
  const [expanded, setExpanded] = useState(true);
  const query = useQuery(runtimeHealthQuery());
  const clearOp = useOperation<{ cleared: number }>();

  const credential = query.data?.credentials.find((c) => c.credential_id === id);
  const cooldowns = (query.data?.cooldowns ?? []).filter((item) => item.credential_id === id);
  const activeCooldownCount = cooldowns.filter((item) => item.kind !== "suspend").length;
  const activeSuspensionCount = cooldowns.filter((item) => item.kind === "suspend").length;
  const win = credential?.window;
  const shortWin = credential?.short_window;
  const shortTps = formatTokensPerSec(shortWin?.tokens_per_sec);
  const healthTier: HealthTier = credential?.health_tier ?? (activeSuspensionCount > 0 ? "suspended" : "normal");
  const rate = formatSuccessRate(win);
  const windowLabel = query.data ? formatSecondsLabel(query.data.window_seconds) : "";

  function handleClearOne(item: ActiveCooldown) {
    const isSuspend = item.kind === "suspend";
    const actionName = isSuspend ? "隔离" : "冷却";
    void clearOp.run(
      () => clearCooldowns(clearBodyForCooldown(item)),
      async (res) => {
        const opLabel = item.operation ? (operationNames[item.operation] ?? item.operation) : "";
        const targetLabel = item.scope === "credential"
          ? `凭据 #${item.credential_id}`
          : (item.wire_model || opLabel || "该目标");
        toast.success(
          res.cleared > 0
            ? `已解除 ${targetLabel} 的运行态${actionName}`
            : `该目标已不在${actionName}中`,
          { dedupeKey: "cooldown-clear" },
        );
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ["runtime-health"] }),
          queryClient.invalidateQueries({ queryKey: ["system-overview"] }),
        ]);
      },
      (err) => {
        notifyError(err, { title: `解除${actionName}失败`, dedupeKey: "cooldown-clear-err" });
      },
    );
  }

  function handleClearCredential() {
    void clearOp.run(
      () => clearCooldowns({ credential_id: id }),
      async (res) => {
        toast.success(
          res.cleared > 0
            ? `已解除凭据 #${id} 下全部 ${res.cleared} 项冷却/隔离`
            : "当前没有需要解除的冷却或隔离项",
          { dedupeKey: "cooldown-clear" },
        );
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ["runtime-health"] }),
          queryClient.invalidateQueries({ queryKey: ["system-overview"] }),
        ]);
      },
      (err) => {
        notifyError(err, { title: "解除本凭据冷却/隔离失败", dedupeKey: "cooldown-clear-err" });
      },
    );
  }

  return <Panel
    title="凭据运行态"
    description={windowLabel
      ? `当前进程统计（近 ${windowLabel}，重启后重置）；只读统计，不干扰下方草稿。`
      : "当前进程统计（重启后重置）；只读统计，不干扰下方草稿。"}
    actions={<>
      {(credential || cooldowns.length > 0) && (
        <Badge tone={healthTierTone(healthTier)}>
          健康：{healthTierLabel(healthTier)}
        </Badge>
      )}
      {credential && (
        <Badge tone={credential.in_flight > 0 ? "good" : "neutral"} dot={false} className="mono-num">
          并发 {credential.in_flight}{credential.concurrency_limit > 0 ? `/${credential.concurrency_limit}` : ""}
        </Badge>
      )}
      {activeCooldownCount > 0 && (
        <Badge tone="warn" className="mono-num">{activeCooldownCount} 项冷却</Badge>
      )}
      {activeSuspensionCount > 0 && (
        <Badge tone="danger" className="mono-num">{activeSuspensionCount} 项隔离</Badge>
      )}
      {!expanded && cooldowns.length > 0 && (
        <Confirm
          dangerous={false}
          label="解除本凭据冷却/隔离"
          title="解除本凭据全部冷却与隔离"
          description={`将立即解除凭据 #${id} 下全部 ${cooldowns.length} 条冷却与隔离记录，不修改持久配置，也不中断在途请求。`}
          disabled={clearOp.busy}
          onConfirm={handleClearCredential}
        />
      )}
      <RefreshButton busy={query.isFetching} onClick={() => void query.refetch()} label="刷新" />
      <Button
        variant="quiet"
        className="!min-h-7.5 !px-2 !py-1 !text-xs"
        aria-expanded={expanded}
        onClick={() => setExpanded((prev) => !prev)}
      >
        {expanded ? <>收起 <ChevronUp size={13} /></> : <>展开 <ChevronDown size={13} /></>}
      </Button>
    </>}
  >
    {expanded && (
      <div className="grid gap-3 p-3.5">
        {query.isLoading && <Loading />}
        {query.error && <ErrorNotice error={query.error} reload={() => void query.refetch()} />}
        {query.data && (
          <>
            <div className="grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-6">
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">实时健康档位</div>
                <div className="mt-1 flex flex-wrap items-center gap-1.5">
                  <Badge tone={healthTierTone(healthTier)}>{healthTierLabel(healthTier)}</Badge>
                </div>
                {shortWin && (shortWin.sample_count > 0 || shortWin.smoothed_ttfb_ms != null || shortTps != null) && (
                  <div className="mono-num mt-1 text-[11px] text-muted-foreground">
                    {[
                      shortWin.sample_count > 0 ? `短窗错误率 ${formatErrorRatePct(shortWin.error_rate)}` : "",
                      shortWin.smoothed_ttfb_ms != null ? `TTFB ${formatDurationMs(shortWin.smoothed_ttfb_ms)}` : "",
                      shortTps ?? "",
                    ].filter(Boolean).join(" · ")}
                  </div>
                )}
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">实时并发</div>
                <div className="mono-num mt-0.5 text-base font-semibold text-foreground">
                  {credential ? `${credential.in_flight}${credential.concurrency_limit > 0 ? ` / ${credential.concurrency_limit}` : ""}` : "0"}
                </div>
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">{windowLabel ? `近 ${windowLabel}成功率（排除取消）` : "窗口成功率（排除取消）"}</div>
                <div className="mt-0.5 flex items-baseline gap-1.5">
                  <span className="mono-num text-base font-semibold text-foreground">{rate ?? "—"}</span>
                  <span className="mono-num text-[11.5px] text-muted-foreground">
                    {win && win.total > 0 ? `共 ${win.total} 次` : "无近期调用"}
                  </span>
                </div>
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">首响应头 TTFB (P50 / P95)</div>
                <div className="mono-num mt-0.5 text-sm font-semibold text-foreground">
                  {formatDurationMs(win?.ttfb_p50_ms)} / {formatDurationMs(win?.ttfb_p95_ms)}
                </div>
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">首事件 TTFT (P50 / P95)</div>
                <div className="mono-num mt-0.5 text-sm font-semibold text-foreground">
                  {formatDurationMs(win?.ttft_p50_ms)} / {formatDurationMs(win?.ttft_p95_ms)}
                </div>
              </div>
              <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                <div className="text-[11.5px] text-muted-foreground">总耗时 (P50 / P95)</div>
                <div className="mono-num mt-0.5 text-sm font-semibold text-foreground">
                  {formatDurationMs(win?.duration_p50_ms)} / {formatDurationMs(win?.duration_p95_ms)}
                </div>
              </div>
            </div>

            {win && <OutcomePills outcomes={win} />}

            {cooldowns.length > 0 && (
              <div className="grid gap-2 border-t border-border pt-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <h3 className="text-xs font-semibold text-foreground">当前冷却与隔离明细 ({cooldowns.length})</h3>
                  <Confirm
                    dangerous={false}
                    label="解除本凭据冷却/隔离"
                    title="解除本凭据全部冷却与隔离"
                    description={`将立即解除凭据 #${id} 下全部 ${cooldowns.length} 条冷却与隔离记录，不修改持久配置，也不中断在途请求。`}
                    disabled={clearOp.busy}
                    onConfirm={handleClearCredential}
                  />
                </div>
                <div className="table-scroll rounded-[7px] border border-border">
                  <table className="data-table">
                    <thead>
                      <tr>
                        <th scope="col">类型 / 粒度</th>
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
                          ? (protocols[item.native_interface] ?? item.native_interface)
                          : "";
                        const opLabel = item.operation ? (operationNames[item.operation] ?? item.operation) : "";
                        const triggerTone = isSuspend
                          ? "danger"
                          : item.trigger === "status_429" || item.trigger === "status_4xx" ? "warn" : "danger";
                        const targetDesc = scope === "credential"
                          ? `凭据 #${item.credential_id}`
                          : `${item.wire_model || opLabel || "该目标"}（凭据 #${item.credential_id}）`;
                        return (
                          <tr key={rowKey}>
                            <td>
                              <div className="flex flex-wrap items-center gap-1.5">
                                <Badge tone={isSuspend ? "danger" : "warn"}>
                                  {isSuspend ? "隔离" : "冷却"}
                                </Badge>
                                <Badge tone="neutral" dot={false}>
                                  {blockScopeLabel(scope)}
                                </Badge>
                                {!isSuspend && typeof item.level === "number" && Number.isInteger(item.level) && item.level > 0 && (
                                  <Badge tone="neutral" dot={false} className="mono-num" title={`连续失败冷却第 ${item.level} 级`}>
                                    第 {item.level} 级
                                  </Badge>
                                )}
                              </div>
                            </td>
                            <td>
                              {item.native_interface ? (
                                <>
                                  <span className="text-xs text-muted-foreground" title={`${item.native_interface}/${item.version ?? ""}/${item.operation ?? ""}`}>
                                    {ifaceLabel}{opLabel ? ` · ${opLabel}` : ""}{item.version ? ` (${item.version})` : ""}
                                  </span>{" "}
                                  <code className="text-xs font-medium">{item.wire_model || "—"}</code>
                                </>
                              ) : (
                                <span className="text-xs text-muted-foreground">整凭据</span>
                              )}
                            </td>
                            <td>
                              <div className="grid gap-0.5">
                                <div>
                                  <Badge tone={triggerTone}>{cooldownTriggerLabel(item.trigger, item.trigger_status)}</Badge>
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
                              <Confirm
                                dangerous={false}
                                label={isSuspend ? "解除隔离" : "解除冷却"}
                                title={isSuspend ? "解除运行态隔离" : "解除被动冷却"}
                                description={`将立即解除 ${targetDesc} 的运行态${isSuspend ? "隔离" : "冷却"}。`}
                                disabled={clearOp.busy}
                                onConfirm={() => handleClearOne(item)}
                              />
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              </div>
            )}
          </>
        )}
      </div>
    )}
  </Panel>;
}

function UpstreamEgressCell({ proxyId }: { proxyId?: string | null }) {
  const query = useQuery({
    ...listQuery<OutboundProxySummary>("/proxies"),
    enabled: !!proxyId,
  });
  if (!proxyId) return <Badge tone="neutral" dot={false}>直连</Badge>;
  const match = query.data?.find((item) => item.id === proxyId);
  const display = match?.display_name?.trim();
  return (
    <Link className="ref-link text-xs" to="/$category/$id" params={{ category: "proxies", id: proxyId }} title={match?.url}>
      <span className="max-w-32 truncate">{display || "代理"}</span>
      <IdPill id={proxyId} />
    </Link>
  );
}

const upstreams: Resource<typeof newUpstream> = {
  category: "upstreams", initial: newUpstream, Editor: UpstreamEditor, create: upstreamPayload, patch: patchUpstream,
  getEnabled: (item) => item.enabled,
  BeforeForm: ({ id }) => <UpstreamRuntimePanel id={id} />,
  Columns: [
    {
      title: "原生接口",
      display: (item) => {
        const configured = Object.keys(item.connections ?? {}).map((key) =>
          Object.hasOwn(protocols, key) ? protocols[key as Protocol] : key);
        return configured.length ? configured.join(" · ") : <span className="text-muted-foreground">未配置</span>;
      },
    },
    {
      title: "网络出口",
      display: (item) => <UpstreamEgressCell proxyId={item.proxy_id} />,
    },
    {
      title: "标签",
      display: (item) => item.labels?.length
        ? <div className="flex flex-wrap gap-1">{item.labels.map((lbl) => <Badge key={lbl} dot={false} className="font-mono">{lbl}</Badge>)}</div>
        : <span className="text-muted-foreground">—</span>,
    },
    { title: "运行概况", display: (item) => <RuntimeSummaryCell kind="upstream" id={item.id} /> },
    { title: "状态", display: (item) => <Enabled enabled={item.enabled} /> },
  ],
};
const protocolOrder = Object.keys(protocols) as Protocol[];

function CredentialInterfacesCell({ item }: { item: Credential }) {
  const bound = protocolOrder.filter((family) => !!item.authentication?.[family]);
  const hasDormant = protocolOrder.some((family) => !item.authentication?.[family] && hasNonEmptyModelConfig(item.model_access?.[family]));
  if (!bound.length) {
    return hasDormant
      ? <Badge tone="neutral" dot={false}>未绑定（留存名单）</Badge>
      : <span className="text-xs text-muted-foreground">未绑定</span>;
  }
  return <div className="flex flex-wrap gap-1">
    {bound.map((family) => {
      const res = effectiveAuthentication(undefined, item, family);
      const proto = protocols[family];
      if (res.resolved) {
        const detailTitle = res.concrete
          ? `${proto}：${res.inherited ? "继承上游默认" : "单独覆盖"}（${concreteAuthFullLabel(res.concrete)}）`
          : `${proto}：${res.shortBadge}`;
        return res.inherited
          ? <span key={family} title={detailTitle}><Badge tone="good">{proto} · 继承</Badge></span>
          : <span key={family} title={detailTitle}><Badge tone="neutral" dot className="coverage-override-badge">{proto} · 覆盖</Badge></span>;
      }
      if (res.issue === "missing_upstream_default") {
        return <span key={family} title={`${proto}：继承上游默认，但上游该接口未设默认认证`}><Badge tone="warn">{proto} · 缺默认认证</Badge></span>;
      }
      if (res.issue === "missing_upstream_connection") {
        return <span key={family} title={`${proto}：所属上游尚未配置此接口`}><Badge tone="warn">{proto} · 上游未配</Badge></span>;
      }
      if (res.issue === "invalid_bearer_material") {
        return <span key={family} title={`${proto}：API 密钥含空白字符，与 Bearer 认证不兼容`}><Badge tone="danger">{proto} · 密钥不兼容</Badge></span>;
      }
      if (res.issue === "incomplete_header") {
        return <span key={family} title={`${proto}：自定义 Header 认证待补全`}><Badge tone="warn">{proto} · 待补全</Badge></span>;
      }
      const modeText = item.authentication?.[family]?.mode === "inherit" ? "继承" : "覆盖";
      return <Badge key={family} tone="neutral" dot={false}>{proto} · {modeText}</Badge>;
    })}
  </div>;
}

const credentials: Resource<typeof newCredential> = {
  category: "credentials", initial: newCredential, Editor: CredentialFields, create: credentialPayload, patch: patchCredential,
  getEnabled: (item) => item.enabled,
  searchText: (item) => [item.material_hint ?? ""],
  BeforeForm: ({ id }) => <CredentialRuntimePanel id={id} />,
  Columns: [
    {
      title: "所属上游",
      display: (item) => (
        <div className="grid gap-0.5">
          <ResourceReference category="upstreams" id={item.upstream_id} />
          {item.material_hint && (
            <code className="text-[11px] text-muted-foreground" title="密钥脱敏掩码">{item.material_hint}</code>
          )}
        </div>
      ),
    },
    { title: "适用接口", display: (item) => <CredentialInterfacesCell item={item} /> },
    {
      title: "标签",
      display: (item) => item.labels?.length
        ? <div className="flex flex-wrap gap-1">{item.labels.map((lbl) => <Badge key={lbl} dot={false} className="font-mono">{lbl}</Badge>)}</div>
        : <span className="text-muted-foreground">—</span>,
    },
    { title: "运行概况", display: (item) => <RuntimeSummaryCell kind="credential" id={item.id} /> },
    { title: "状态", display: (item) => <Enabled enabled={item.enabled} /> },
  ],
};
const profiles: Resource<typeof newProfile> = {
  category: "request-profiles", initial: newProfile, Editor: ProfileFields, create: profilePayload, patch: patchProfile,
  Columns: [
    {
      title: "未登记模型",
      display: (item) => {
        const mode = item.native_passthrough_mode || "disabled";
        if (mode === "credential_models") return <Badge tone="good">仅凭据名单直通</Badge>;
        if (mode === "any") return <Badge tone="warn">任意模型直通</Badge>;
        return <Badge tone="neutral" dot={false}>仅公开模型</Badge>;
      },
    },
    {
      title: "模型列表",
      display: (item) => {
        const mode = item.routing?.model_list_mode || "public_and_passthrough_models";
        if (mode === "disabled") return <Badge tone="neutral" dot={false}>已关闭 (404)</Badge>;
        if (mode === "public_only") return <Badge tone="neutral" dot={false}>仅公开模型</Badge>;
        return <Badge tone="good">公开 + 直通时名单</Badge>;
      },
    },
  ],
};
const keys: Resource<typeof newKey> = {
  category: "gateway-keys", initial: newKey, Editor: GatewayKeyFields, create: keyPayload, patch: patchKey,
  getEnabled: (item) => item.enabled,
  searchText: (item) => [item.material_hint ?? ""],
  Columns: [
    {
      title: "绑定请求配置",
      display: (item) => (
        <div className="grid gap-0.5">
          <ResourceReference category="request-profiles" id={item.request_profile_id} />
          {item.material_hint && (
            <code className="text-[11px] text-muted-foreground" title="Key 脱敏掩码">{item.material_hint}</code>
          )}
        </div>
      ),
    },
    { title: "状态", display: (item) => <Enabled enabled={item.enabled} /> },
  ],
};

export function ResourcePage({ category, id }: { category: ResourceCategory; id?: string }) {
  switch (category) {
    case "upstreams": return <ResourceView key={category} resource={upstreams} id={id} />;
    case "proxies": return <ResourceView key={category} resource={proxyResource} id={id} />;
    case "credentials": return id && id !== "new" ? <CredentialDetail key={id} id={id} />
      : <ResourceView key={category} resource={credentials} id={id} />;
    case "request-profiles": return <ResourceView key={category} resource={profiles} id={id} />;
    case "gateway-keys": return <ResourceView key={category} resource={keys} id={id} />;
    case "models": return id === "new" ? <NewModelsPage /> : <ResourceView key={category} resource={modelResource} id={id} />;
    case "policies": return <ResourceView key={category} resource={policyResource} id={id} />;
  }
}

export function NewUpstreamCredentialPage({ upstreamId }: { upstreamId: string }) {
  const query = useQuery(detailQuery<Upstream>("/upstreams/" + encodeURIComponent(upstreamId)));
  if (query.isLoading) return <Loading />;
  if (query.error) return <ErrorNotice error={query.error} reload={() => void query.refetch()} />;
  if (!query.data) return null;
  return <ResourceForm key={upstreamId} resource={credentials}
    original={{ ...newCredential, upstream_id: upstreamId }} fixedUpstream={upstreamId} />;
}

function UpstreamEditor({ value, onChange, problem, onOpenCredentials }: {
  value: Upstream; onChange: (value: Upstream) => void; problem?: Problem; onOpenCredentials?: () => void;
}) {
  const query = useQuery({
    ...listQuery<Credential>("/upstreams/" + encodeURIComponent(value.id) + "/credentials"),
    enabled: !!value.id,
  });
  return <>
    {query.error && <ErrorNotice error={query.error} message="暂时无法核实所属凭据。" reload={() => void query.refetch()} />}
    <UpstreamFields value={value} onChange={onChange} problem={problem} interfaceCredentials={value.id && !query.error ? (family) =>
      <InterfaceCredentials family={family} upstream={value} items={query.data} onOpenCredentials={onOpenCredentials} /> : undefined} />
  </>;
}

function CredentialDetail({ id }: { id: string }) {
  const query = useQuery(detailQuery<Credential>("/credentials/" + encodeURIComponent(id)));
  const upstreamQuery = useQuery({
    ...detailQuery<Upstream>("/upstreams/" + encodeURIComponent(query.data?.item.upstream_id ?? "")),
    enabled: !!query.data?.item.upstream_id,
  });
  if (!query.data) return query.error ? <ErrorNotice error={query.error} reload={() => void query.refetch()} /> : <Loading />;
  const item = query.data.item;
  const upstreamLabel = upstreamQuery.data?.item ? nameOf(upstreamQuery.data.item) + " (#" + item.upstream_id + ")" : "所属上游 #" + item.upstream_id;
  return <>
    <PageHeader title="凭据与模型" parent={<Link to="/$category/$id"
      params={{ category: "upstreams", id: item.upstream_id }}>{upstreamLabel}</Link>} />
    <CredentialWorkspace upstreamId={item.upstream_id} initial={item} />
  </>;
}

function CredentialWorkspace({ upstreamId, initial, active: workspaceActive = true }: { upstreamId: string; initial?: Credential; active?: boolean }) {
  const query = useQuery(listQuery<Credential>("/upstreams/" + encodeURIComponent(upstreamId) + "/credentials"));
  const upstreamQuery = useQuery(detailQuery<Upstream>("/upstreams/" + encodeURIComponent(upstreamId)));
  const upstream = upstreamQuery.data?.item;
  const items = query.data ?? (initial ? [initial] : []);
  const [selection, setSelection] = useState(initial?.id);
  const [opened, setOpened] = useState<string[]>(initial ? [initial.id] : []);
  const [drafts, setDrafts] = useState<Record<string, { credential: Credential; dirty: boolean }>>({});
  const [focusInterface, setFocusInterface] = useState<{ id: string; family: Protocol; seq: number }>();
  const active = items.some((item) => item.id === selection) ? selection : items[0]?.id;
  const activeItems = new Set([...opened, ...(active ? [active] : [])]);
  const anyDirty = Object.values(drafts).some((entry) => entry.dirty);

  function select(key: string, family?: Protocol) {
    setOpened((ids) => [...new Set([...ids, ...(active ? [active] : []), key])]);
    setSelection(key);
    if (family) {
      setFocusInterface((prev) => ({ id: key, family, seq: (prev?.seq ?? 0) + 1 }));
    }
  }

  return <>
    <UnsavedChangesGuard dirty={anyDirty} />
    {items.length > 0 && (
      <CredentialCoverageMatrix
        upstream={upstream}
        activeKey={active}
        onSelect={select}
        rows={items.map((item) => {
          const entry = drafts[item.id];
          const current = entry?.credential ?? item;
          return {
            key: item.id,
            id: item.id,
            title: nameOf(current),
            enabled: current.enabled,
            dirty: entry?.dirty,
            credential: current,
          };
        })}
      />
    )}
    <CredentialLayout items={items.map((item) => {
      const entry = drafts[item.id];
      const current = entry?.credential ?? item;
      const summary = credentialBindingSummary(current, upstream);
      return {
        key: item.id,
        title: nameOf(current),
        detail: <>
          <span style={summary.issueCount > 0 ? { color: summary.incompatibleMaterialCount > 0 ? "var(--danger-fg)" : "var(--warn-fg)" } : undefined}>
            {summary.text}
          </span>
          <br />
          <span className="mono-num">#{item.id}</span> · {item.enabled === true ? "启用" : item.enabled === false ? "停用" : "状态未知"}
          {item.material_hint && <> · <code className="text-[11px]">{item.material_hint}</code></>}
          {entry?.dirty && <span style={{ color: "var(--warn-fg)" }}> · 未保存草稿</span>}
        </>,
      };
    })} active={active} onSelect={(key) => select(key)}
      actions={<Link className="button button-outline" to="/upstreams/$upstreamId/credentials/new"
        params={{ upstreamId }}><Plus size={14} />新增</Link>}>
      {query.isLoading && !initial && <Loading />}
      {query.error && <ErrorNotice error={query.error} message="暂时无法核实所属凭据。" reload={() => void query.refetch()} />}
      {query.isSuccess && items.length === 0 && <Empty>暂无所属凭据，可点击左上角「新增」创建。</Empty>}
      {[...activeItems].map((id) => <section key={id} className="credential-card" hidden={id !== active}>
        <ResourceDetail
          resource={credentials}
          id={id}
          embeddedCredential
          active={workspaceActive && id === active}
          focusInterface={focusInterface?.id === id ? { family: focusInterface.family, seq: focusInterface.seq } : undefined}
          onDraftChange={(draft, dirty) => {
            setDrafts((current) => current[id]?.credential === draft && current[id]?.dirty === dirty
              ? current : { ...current, [id]: { credential: draft, dirty } });
          }}
        />
      </section>)}
    </CredentialLayout>
  </>;
}

function InterfaceCredentials({ family, upstream, items, onOpenCredentials }: {
  family: Protocol; upstream: Upstream; items?: Credential[]; onOpenCredentials?: () => void;
}) {
  const bound = items?.filter((item) => !!item.authentication?.[family]);
  const dormant = items?.filter((item) => !item.authentication?.[family] && hasNonEmptyModelConfig(item.model_access?.[family]));
  return <div className="interface-credentials">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <div>
        <h3>覆盖此接口的凭据（反查）</h3>
        <p className="text-xs text-muted-foreground">凭据归属于整个上游，可同时绑定多个原生接口；此处仅反查此接口的绑定与覆盖状态。</p>
      </div>
      {onOpenCredentials && (
        <Button variant="quiet" className="!min-h-7.5 !px-2 !py-1 !text-xs" onClick={onOpenCredentials}>
          前往「凭据与模型」管理 <ArrowUpRight size={13} />
        </Button>
      )}
    </div>
    {items === undefined ? (
      <p role="status" className="text-xs text-muted-foreground">正在读取所属凭据…</p>
    ) : !bound?.length && !dormant?.length ? (
      <p className="text-xs text-muted-foreground">暂无绑定此接口的所属凭据。</p>
    ) : (
      <div className="grid gap-2.5">
        {bound && bound.length > 0 ? (
          <ul className="interface-credential-list grid gap-2">
            {bound.map((item) => {
              const res = effectiveAuthentication(upstream, item, family);
              const access = item.model_access?.[family];
              const authBadge = res.resolved
                ? (res.inherited
                  ? <Badge tone="good">继承默认（{res.label}）</Badge>
                  : <Badge tone="neutral" dot className="coverage-override-badge">单独覆盖（{res.label}）</Badge>)
                : res.issue === "missing_upstream_default"
                  ? <Badge tone="warn">继承（缺默认认证）</Badge>
                  : res.issue === "invalid_bearer_material"
                    ? <Badge tone="danger">密钥与 Bearer 不兼容</Badge>
                    : res.issue === "missing_upstream_connection"
                      ? <Badge tone="warn">上游未配接口</Badge>
                      : <Badge tone="warn">认证待补全</Badge>;
              return <li key={item.id} className="flex flex-wrap items-center gap-2">
                <Link className="font-medium break-all" to="/$category/$id" params={{ category: "credentials", id: item.id }}
                  hash={"interface-" + family}>{nameOf(item)}</Link>
                <IdPill id={item.id} />
                <Enabled enabled={item.enabled} />
                {authBadge}
                <span className="text-xs text-muted-foreground">
                  {hasNonEmptyModelConfig(access) ? "已配置模型名单" : "暂无模型名单"}
                </span>
              </li>;
            })}
          </ul>
        ) : (
          <p className="text-xs text-muted-foreground">当前无已绑定此接口的凭据。</p>
        )}

        {dormant && dormant.length > 0 && (
          <div className="grid gap-1.5 rounded-[7px] border border-dashed border-border bg-muted/35 px-3 py-2">
            <span className="text-xs font-medium text-muted-foreground">未绑定（仅留存休眠模型设置）</span>
            <ul className="interface-credential-list grid gap-1.5 opacity-85">
              {dormant.map((item) => (
                <li key={item.id} className="flex flex-wrap items-center gap-2">
                  <Link className="text-xs font-medium text-muted-foreground break-all hover:text-foreground" to="/$category/$id"
                    params={{ category: "credentials", id: item.id }} hash={"interface-" + family}>{nameOf(item)}</Link>
                  <IdPill id={item.id} />
                  <Enabled enabled={item.enabled} />
                  <Badge tone="neutral" dot={false}>未绑定 · 留存名单</Badge>
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
    )}
  </div>;
}

function ResourceView<T extends Item, R = PolicyReference>({ resource, id }: { resource: Resource<T, R>; id?: string }) {
  if (!id) return <ResourceList resource={resource} />;
  if (id === "new") {
    return <ResourceForm key={id} resource={resource} original={resource.initial} />;
  }
  return <ResourceDetail key={id} resource={resource} id={id} />;
}

function UpstreamCredentialSwitcher({ active }: { active: "upstreams" | "credentials" }) {
  return <div className="view-switcher" role="navigation" aria-label="上游与凭据视图切换">
    <Link to="/$category" params={{ category: "upstreams" }} data-active={active === "upstreams" || undefined}>上游接入</Link>
    <Link to="/$category" params={{ category: "credentials" }} data-active={active === "credentials" || undefined}>全部凭据</Link>
  </div>;
}

function ResourceList<T extends Item, R = PolicyReference>({ resource }: { resource: Resource<T, R> }) {
  const category = resource.category;
  const names = resourceNames[category];
  const query = useQuery(listQuery<T>("/" + category));
  const [filter, setFilter] = useState("");
  const needle = filter.trim().toLocaleLowerCase();
  const label = resource.label ?? nameOf;
  const items = query.data?.filter((item) => [item.id, label(item), ...(resource.searchText?.(item) ?? [])]
    .some((value) => value.toLocaleLowerCase().includes(needle)));
  const showUpstreamCredentialSwitch = category === "upstreams" || category === "credentials";

  return <>
    <PageHeader title={names.title} description={names.description} actions={<>
      {showUpstreamCredentialSwitch && <UpstreamCredentialSwitcher active={category} />}
      <RefreshButton busy={query.isFetching} onClick={() => void query.refetch()} />
      <Link className="button button-default" to="/$category/$id" params={{ category, id: "new" }}><Plus size={15} />新建{names.noun}</Link>
    </>} />
    {resource.BeforeList && <resource.BeforeList />}
    <Panel>
      <div className="table-toolbar">
        <label className="table-search">
          <Search size={15} />
          <input aria-label="按名称或编号筛选" placeholder="按名称或编号筛选…" value={filter} onChange={(event) => setFilter(event.target.value)} />
        </label>
        <span className="mono-num">{query.data ? "共 " + (items?.length ?? 0) + " 项" : ""}</span>
      </div>
      {query.isLoading && <Loading />}
      {query.error && <div className="p-4"><ErrorNotice error={query.error} reload={() => void query.refetch()} /></div>}
      {items?.length === 0 && <Empty>{needle ? "没有匹配筛选条件的对象" : "暂无" + names.noun + "，点击右上角「新建" + names.noun + "」开始配置。"}</Empty>}
      {!!items?.length && <div className="table-scroll">
        <table className="data-table">
          <thead>
            <tr>
              <th scope="col">名称</th>
              <th scope="col">{names.idColumnTitle ?? "编号"}</th>
              {resource.Columns.map(({ title }) => <th key={title} scope="col">{title}</th>)}
              <th scope="col"><span className="sr-only">打开</span></th>
            </tr>
          </thead>
          <tbody>{items.map((item) => <tr key={item.id}>
            <td className="whitespace-nowrap"><Link className="font-medium" to="/$category/$id" params={{ category, id: item.id }}>{label(item)}</Link></td>
            <td className="table-id whitespace-nowrap"><IdPill id={item.id} /></td>
            {resource.Columns.map(({ title, display }) => <td key={title}>{display(item)}</td>)}
            <td className="text-right"><Link className="button button-quiet" to="/$category/$id" params={{ category, id: item.id }} aria-label={"编辑 " + label(item)}><ChevronRight size={16} /></Link></td>
          </tr>)}</tbody>
        </table>
      </div>}
    </Panel>
  </>;
}

function ResourceDetail<T extends Item, R = PolicyReference>({ resource, id, embeddedCredential = false, active = true, focusInterface, onDraftChange }: {
  resource: Resource<T, R>; id: string; embeddedCredential?: boolean; active?: boolean;
  focusInterface?: { family: Protocol; seq: number };
  onDraftChange?: (draft: T, dirty: boolean) => void;
}) {
  const client = useQueryClient();
  const detailPath = "/" + resource.category + "/" + encodeURIComponent(id);
  const [deleted, setDeleted] = useState(false);
  const deletedRef = useRef(false);
  const query = useQuery({
    ...detailQuery<T, R>(detailPath),
    enabled: !deleted,
  });
  useEffect(() => () => {
    if (deletedRef.current) {
      client.removeQueries({ queryKey: ["resources", detailPath], exact: true });
    }
  }, [client, detailPath]);
  if (query.isLoading && !deleted) return <Loading />;
  if (!query.data) return !deleted && query.error ? <ErrorNotice error={query.error} reload={() => void query.refetch()} /> : null;
  async function reload() {
    const current = await query.refetch();
    if (current.isSuccess) return current.data;
    throw current.error;
  }
  return <>
    {!deleted && query.error && <div className="mb-4"><ErrorNotice error={query.error} reload={() => void query.refetch()} /></div>}
    <ResourceForm resource={resource} original={query.data.item} marks={query.data.marks}
      references={query.data.references} reload={reload} embeddedCredential={embeddedCredential}
      active={active} focusInterface={focusInterface} onDraftChange={onDraftChange}
      onDeleted={() => { deletedRef.current = true; setDeleted(true); }} />
  </>;
}

function ResourceForm<T extends Item, R = PolicyReference>({ resource, original, marks, references, reload, fixedUpstream, embeddedCredential = false, active = true, focusInterface, onDraftChange, onDeleted }: {
  resource: Resource<T, R>;
  original: T;
  marks?: Marks;
  references?: R[];
  reload?: () => Promise<Detail<T, R> | undefined>;
  fixedUpstream?: string;
  embeddedCredential?: boolean;
  active?: boolean;
  focusInterface?: { family: Protocol; seq: number };
  onDraftChange?: (draft: T, dirty: boolean) => void;
  onDeleted?: () => void;
}) {
  const client = useQueryClient();
  const [baseline, setBaseline] = useState({ item: original, marks, references });
  const [draft, setDraft] = useState(original);
  const [inputVersion, setInputVersion] = useState(0);
  const [deleted, setDeleted] = useState(false);
  const [section, setSection] = useState<"settings" | "credentials">("settings");
  const [observed, setObserved] = useState<Detail<T, R>>();
  const [reading, setReading] = useState(false);
  const operation = useOperation<MutationResult>();
  const errorNoticeRef = useRef<HTMLDivElement>(null);
  const category = resource.category;
  const credential = category === "credentials";
  const splitUpstream = category === "upstreams" && !!original.id;
  const names = resourceNames[category];
  const id = baseline.item.id;
  const owningUpstream = fixedUpstream ?? ("upstream_id" in baseline.item && typeof baseline.item.upstream_id === "string" && baseline.item.upstream_id
    ? baseline.item.upstream_id : undefined);
  const path = "/" + category + (id ? "/" + id : "");
  const createdId = !id ? operation.data?.id : undefined;
  const enabled = resource.getEnabled?.(baseline.item);
  const maySubmit = !operation.busy && !operation.blocked && !deleted;
  const needReload = operation.error && operation.blocked;
  const dirty = JSON.stringify(draft) !== JSON.stringify(baseline.item);
  const problem = operation.error instanceof APIError ? operation.error.problem : undefined;
  const problemModal = useProblemModal(operation.error);
  const isFieldError = !!(problem?.field || problem?.line || problem?.code === "invalid_input");
  const showInlineError = !!operation.error && (isFieldError || (!!problemModal.kind && !problemModal.open));
  useEffect(() => { onDraftChange?.(draft, dirty); }, [onDraftChange, draft, dirty]);
  useEffect(() => {
    setBaseline((previous) => (previous.references === references ? previous : { ...previous, references }));
  }, [references]);
  useEffect(() => {
    if (!operation.error || !isFieldError) return;
    const el = errorNoticeRef.current;
    if (!el) return;
    const container = el.closest(".section-stack");
    const active = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const childFocusedField = !!active && active !== el && !!container?.contains(active) && (
      active.hasAttribute("data-field") || !!active.closest("[data-interface]")
    );
    if (!childFocusedField) {
      el.scrollIntoView({ behavior: "smooth", block: "nearest" });
      el.focus({ preventScroll: true });
    }
  }, [operation.error, isFieldError]);

  function installCurrent(current: Detail<T, R>) {
    setBaseline({ item: current.item, marks: current.marks, references: current.references });
    setDraft(current.item);
    setObserved(undefined);
    setInputVersion((version) => version + 1);
    operation.clearError();
  }

  function resetForNextCreate() {
    setBaseline({ item: original, marks, references });
    setDraft(original);
    setObserved(undefined);
    setInputVersion((version) => version + 1);
    operation.clearData();
    operation.clearError();
  }

  async function refreshConfiguration(discardDraft = false) {
    if (!reload) return;
    setReading(true);
    try {
      const current = await reload();
      if (!current) return;
      if (discardDraft || !dirty || JSON.stringify(draft) === JSON.stringify(current.item)) {
        installCurrent(current);
      } else {
        setObserved(current);
      }
    } catch (error) {
      const err = error instanceof Error ? error : new Error(String(error));
      notifyError(err, {
        title: "读取最新配置失败",
        dedupeKey: `read-config-${category}-${id}`,
        action: { label: "重试", onClick: () => void refreshConfiguration(discardDraft) },
      });
    } finally {
      setReading(false);
    }
  }

  function handleOperationError(err: Error, meta?: { cannotRead: boolean }, title?: string) {
    if (classifyBlockingProblem(err)) return;
    if (err instanceof APIError && (err.problem.field || err.problem.line || err.problem.code === "invalid_input")) return;
    notifyError(err, {
      title: meta?.cannotRead ? "状态重新读取失败" : title,
      dedupeKey: `op-err-${category}-${id || "new"}`,
      action: meta?.cannotRead && reload
        ? { label: "重新读取最新状态", onClick: () => void refreshConfiguration(false) }
        : undefined,
    });
  }

  function save() {
    if (id && !dirty) return;
    let patchBody: object | undefined;
    if (id) {
      try {
        patchBody = resource.patch(baseline.item, draft, baseline.marks ?? {});
      } catch (err) {
        void operation.run(
          () => Promise.reject(err),
          undefined,
          (opErr, meta) => handleOperationError(opErr, meta, "保存失败"),
        );
        return;
      }
      if (!Object.keys(patchBody).length) {
        toast.info("当前内容与已保存配置一致，无需保存", { dedupeKey: "save-no-changes" });
        return;
      }
    }
    void operation.run(
      async () => {
        if (!id) return api<MutationResult>(path, { method: "POST", body: resource.create(draft) });
        return api<MutationResult>(path, { method: "PATCH", body: patchBody });
      },
      async (result) => {
        if (id) {
          notifyMutation(result, {
            title: credential ? "已保存凭据" : "已保存" + names.noun,
            dedupeKey: `save-${category}-${id}`,
          });
          await updateBaseline(false);
        }
        await refreshResources(client);
      },
      (err, meta) => handleOperationError(err, meta, id ? "保存失败" : "创建" + names.noun + "失败"),
    );
  }

  async function updateBaseline(keepDraft: boolean) {
    const current = await client.fetchQuery(detailQuery<T, R>(path));
    if (keepDraft && dirty) {
      const enabledMark = current.marks.enabled;
      const currentEnabled = resource.getEnabled?.(current.item);
      if (enabledMark !== undefined) {
        setBaseline((previous) => ({ item: { ...previous.item, enabled: currentEnabled }, marks: { ...previous.marks, enabled: enabledMark }, references: current.references }));
        setDraft((previous) => ({ ...previous, enabled: currentEnabled }));
        return;
      }
      const nextFollow = "follow_catalog" in current.item ? current.item.follow_catalog : undefined;
      const nextFollowMark = current.marks.follow_catalog;
      const nextRules = "rules" in current.item ? current.item.rules : undefined;
      const nextRulesMark = current.marks.rules;
      if (nextFollow !== undefined && nextFollowMark !== undefined) {
        const baselineFollow = "follow_catalog" in baseline.item ? baseline.item.follow_catalog : undefined;
        const draftFollow = "follow_catalog" in draft ? draft.follow_catalog : undefined;
        const syncFollow = baselineFollow === draftFollow;
        setBaseline((previous) => ({
          item: { ...previous.item, follow_catalog: nextFollow, ...(nextRules !== undefined ? { rules: nextRules } : {}) },
          marks: { ...previous.marks, follow_catalog: nextFollowMark, ...(nextRulesMark !== undefined ? { rules: nextRulesMark } : {}) },
          references: current.references,
        }));
        setDraft((previous) => ({
          ...previous,
          ...(syncFollow ? { follow_catalog: nextFollow } : {}),
          ...(nextRules !== undefined ? { rules: nextRules } : {}),
        }));
        return;
      }
    }
    setBaseline({ item: current.item, marks: current.marks, references: current.references });
    if (!keepDraft || !dirty) {
      setDraft(current.item);
      setInputVersion((version) => version + 1);
      setObserved(undefined);
    }
  }

  function setEnabled(value: boolean, abort = false) {
    void operation.run(
      () => api<MutationResult>(path + "/state", { method: "POST", body: { enabled: value, abort, baseline: baseline.marks?.enabled } }),
      async (result) => {
        notifyMutation(result, {
          title: value ? "已启用" + names.noun : abort ? "已停用并强中止" + names.noun : "已停用" + names.noun,
          dedupeKey: `state-${category}-${id}`,
        });
        await updateBaseline(true);
        await refreshResources(client);
      },
      (err, meta) => handleOperationError(err, meta, value ? "启用失败" : "停用失败"),
    );
  }

  const reloadAction = reload ? <RefreshButton busy={operation.busy || reading}
    onClick={() => void refreshConfiguration()} /> : undefined;
  const formID = credential ? "save-credential-" + (id || "new") : "save-resource-" + category + "-" + (id || "new");
  const saveResult = operation.data?.result;
  const saveStatus = operation.busy ? "正在提交…"
    : problem?.code === "commit_unknown" ? "提交结果未知，请核实当前状态"
    : saveResult && operation.error ? "已保存 · " + applicationLabels[saveResult.application] + " · 当前配置读取失败"
    : saveResult ? "已保存 · " + applicationLabels[saveResult.application] + (dirty ? " · 有后续未保存修改" : "")
    : problem?.code === "edit_baseline" ? "编辑基线已失效"
    : operation.error ? (showInlineError ? "操作未完成，请查看下方错误" : "操作未完成，请查看提示")
    : dirty ? "有未保存的修改" : id ? "已与保存版本同步" : "填写认证及模型配置";

  const headerTitle = id
    ? <span className="inline-flex flex-wrap items-center gap-2.5">
        <span>{(resource.label ?? nameOf)(baseline.item)}</span>
        <IdPill id={id} />
        {enabled !== undefined && <Enabled enabled={enabled} />}
      </span>
    : "新建" + names.noun;

  const headerDescription = id
    ? (category === "gateway-keys" ? "此网关 Key 的编号 #" + id + " 即观测记录中的调用方编号（caller_id）。" : names.description)
    : names.description;

  return <>
    {!embeddedCredential && <UnsavedChangesGuard dirty={dirty && !deleted && !createdId} />}
    {!embeddedCredential && <PageHeader
      title={headerTitle}
      description={headerDescription}
      parent={owningUpstream ? <Link to="/$category/$id" params={{ category: "upstreams", id: owningUpstream }}>所属上游 #{owningUpstream}</Link>
        : <Link to="/$category" params={{ category }}>{names.title}</Link>}
      actions={id && !deleted && <>
        {dirty && <Badge tone="warn">有未保存草稿</Badge>}
        {reloadAction}
      </>} />}
    {splitUpstream && !deleted && <div className="setup-tabs mb-5" aria-label="上游配置分区">
      <Button variant="quiet" aria-pressed={section === "settings"} onClick={() => setSection("settings")}>上游连接与运行设置</Button>
      <Button variant="quiet" aria-pressed={section === "credentials"} onClick={() => setSection("credentials")}>凭据与模型</Button>
    </div>}
    {splitUpstream && !deleted && <div className="min-w-0" hidden={section !== "credentials"}><CredentialWorkspace upstreamId={id} active={section === "credentials"} /></div>}
    <div className="section-stack" data-credential-container={credential || undefined} hidden={splitUpstream && section !== "settings"}>
      {embeddedCredential && <div className="credential-editor-heading">
        <div className="flex flex-wrap items-center gap-2">
          <h2>{nameOf(baseline.item)}</h2>
          {id && <IdPill id={id} />}
          {enabled !== undefined && <Enabled enabled={enabled} />}
        </div>
        {reloadAction}
      </div>}
      {credential && !deleted && !createdId && <div className="credential-savebar">
        <div>
          <strong>{id ? "当前凭据保存状态" : "新建凭据"}</strong>
          <p role="status" className="text-xs text-muted-foreground">{saveStatus}</p>
        </div>
        <Button type="submit" form={formID} disabled={!maySubmit || reading || (!!id && !dirty)}>
          <Save size={14} />{id ? "保存当前凭据" : "创建凭据"}
        </Button>
      </div>}
      <ProblemModal
        error={operation.error}
        open={problemModal.open}
        onDismiss={problemModal.dismiss}
        onReload={
          problemModal.kind === "commit_unknown"
            ? (id && reload ? () => void refreshConfiguration(false) : undefined)
            : problemModal.kind === "edit_baseline"
              ? (!dirty && reload ? () => void refreshConfiguration(true) : undefined)
              : undefined
        }
        onReloadKeepDraft={problemModal.kind === "edit_baseline" && dirty && reload ? () => void refreshConfiguration(false) : undefined}
        onReloadDiscardDraft={problemModal.kind === "edit_baseline" && dirty && reload ? () => void refreshConfiguration(true) : undefined}
        verifyHref={problemModal.kind === "commit_unknown" && !id ? { category } : undefined}
        verifyLabel={problemModal.kind === "commit_unknown" && !id ? "查看当前" + names.title + "列表核实" : undefined}
      />
      {observed && <div className="notice notice-warn">
        <div>
          <strong>已读取服务端最新配置，当前页面仍保留您的未保存草稿</strong>
          <p>如需采用服务端最新内容，请确认放弃本地未保存草稿。</p>
          <div className="mt-2.5">
            <Confirm label="放弃草稿并载入最新配置" title="放弃当前未保存草稿"
              description="当前表单中的未保存修改将被丢弃，并替换为服务端最新保存的配置。" dangerous={false} onConfirm={() => installCurrent(observed)} />
          </div>
        </div>
      </div>}
      {((!id && !!createdId) || deleted) && <MutationNotice data={operation.data} />}
      {deleted && <div className="form-actions">
        {owningUpstream
          ? <Link className="button button-outline" to="/$category/$id" params={{ category: "upstreams", id: owningUpstream }}><RotateCcw size={14} />返回所属上游 #{owningUpstream}</Link>
          : <Link className="button button-outline" to="/$category" params={{ category }}><RotateCcw size={14} />返回{names.title}列表</Link>}
      </div>}
      {showInlineError && operation.error && (
        <div ref={errorNoticeRef} tabIndex={-1} data-credential-error={credential || undefined} className="grid gap-2">
          <ErrorNotice
            error={operation.error}
            reload={needReload && reload ? () => void refreshConfiguration(false) : undefined}
            onDismiss={problemModal.kind === "conflict_refs" ? () => operation.clearError() : undefined}
          />
          {!id && problemModal.kind === "commit_unknown" && (
            <div>
              <Link className="button button-outline" to="/$category" params={{ category }}>
                查看当前{names.title}列表核实
              </Link>
            </div>
          )}
        </div>
      )}
      {id && !deleted && resource.BeforeForm && <resource.BeforeForm id={id} />}
      {createdId ? (
        owningUpstream ? <div className="form-actions">
          <Link className="button button-default" to="/$category/$id" params={{ category, id: createdId }}>
            打开新建{names.noun} <ArrowUpRight size={14} />
          </Link>
          <Button variant="outline" onClick={resetForNextCreate}><Plus size={14} />继续新建{names.noun}</Button>
          <Link className="button button-quiet" to="/$category/$id" params={{ category: "upstreams", id: owningUpstream }}>
            <RotateCcw size={14} />返回所属上游 #{owningUpstream}
          </Link>
        </div> : <CreationActions
          openCategory={category}
          openId={createdId}
          openLabel={"打开新建" + names.noun}
          onCreateAnother={resetForNextCreate}
          createAnotherLabel={"继续新建" + names.noun}
          listCategory={category}
          listLabel={"返回" + names.title + "列表"}
        />
      ) : !deleted && (() => {
        const validateHidden = category === "request-profiles" || credential;
        const form = <form id={formID} className={credential ? "credential-form" : "form"}
          noValidate={validateHidden} onSubmit={(event) => {
            event.preventDefault();
            if (document.activeElement instanceof HTMLElement && document.activeElement.dataset.tagInput === "true") return;
            if (validateHidden && revealInvalid(event.currentTarget)) return;
            if (maySubmit && !reading && (!id || dirty)) save();
          }}>
          <fieldset disabled={operation.busy || reading} className="resource-fields">
            <resource.Editor key={inputVersion} value={draft} saved={baseline.item} onChange={setDraft}
              error={operation.error} fixedUpstream={fixedUpstream} problem={problem}
              focusInterface={focusInterface}
              active={active && (!splitUpstream || section === "settings")}
              onOpenCredentials={splitUpstream ? () => setSection("credentials") : undefined} />
          </fieldset>
          {!id && !credential && <div className="form-actions">
            <Button type="submit" disabled={!maySubmit || reading}><Save size={14} />创建{names.noun}</Button>
          </div>}
        </form>;
        return credential ? form : <Panel title={id ? "配置详情" : "基本设置"}>{form}</Panel>;
      })()}
      {id && !deleted && resource.Additional && baseline.marks && <resource.Additional item={baseline.item} marks={baseline.marks} references={baseline.references} reload={() => updateBaseline(true)} />}
      {id && !deleted && (resource.getEnabled || resource.canDelete !== false) && <Panel title={resource.getEnabled ? "日常启停与危险操作" : "危险操作"}>
        <div className="lifecycle-bar">
          {resource.getEnabled ? <div className="lifecycle-group">
            <span className="text-xs font-semibold">日常启停：</span>
            <Enabled enabled={enabled} />
            {enabled !== true && <Button variant="outline" disabled={!maySubmit} onClick={() => setEnabled(true)}>启用</Button>}
            {enabled !== false && <Confirm
              dangerous={false}
              label="常规停用"
              title={"停用" + names.noun}
              description="停用后将禁止使用此对象发起新的调用，不影响已在途的请求；后续可随时重新启用。"
              disabled={!maySubmit}
              onConfirm={() => setEnabled(false)}
            />}
            {category === "credentials" && <Link className="button button-outline" to="/$category/$id" params={{ category: "replace-credential", id }}>新建凭据并替换引用</Link>}
          </div> : <p className="text-xs text-muted-foreground">删除操作不可撤销；若当前对象仍被引用，系统将拒绝删除并列出关联项。</p>}
          <div className="danger-group">
            {resource.getEnabled && enabled !== false && <Confirm
              dangerous
              label="停用并强中止"
              title={"停用并强中止" + names.noun}
              description="立即停用并向当前仍在途的适用请求发出中止指令。本地停止核实状态将在操作结果中显示。"
              disabled={!maySubmit}
              onConfirm={() => setEnabled(false, true)}
            />}
            {resource.canDelete !== false && <Confirm
              dangerous
              label={<><Trash2 size={14} />删除{names.noun}</>}
              title={"永久删除" + names.noun}
              description="删除将从数据库永久移除此对象，并按关联规则清理或校验引用关系。"
              disabled={!maySubmit}
              onConfirm={() => void operation.run(
                () => api(path, { method: "DELETE" }),
                async () => {
                  setDeleted(true);
                  onDeleted?.();
                  toast.success("已删除" + names.noun, { dedupeKey: `delete-${category}-${id}` });
                  await refreshResources(client, path);
                },
                (err, meta) => handleOperationError(err, meta, "删除" + names.noun + "失败"),
              )}
            />}
          </div>
        </div>
      </Panel>}
      <FloatingSaveBar
        visible={!!id && !credential && !deleted && !createdId && (!splitUpstream || section === "settings") && (dirty || operation.busy)}
        busy={operation.busy}
        blocked={operation.blocked}
        disabled={!maySubmit || reading || !dirty}
        formId={formID}
        resetDisabled={reading}
        onReset={() => { setDraft(baseline.item); setInputVersion((v) => v + 1); operation.clearError(); }}
      />
    </div>
  </>;
}
