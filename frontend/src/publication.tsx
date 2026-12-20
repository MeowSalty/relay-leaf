import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Activity, AlertTriangle, ArrowUpRight, Check, Clock3, Plus } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import {
  blockScopeLabel, clearBodyForCooldown, clearCooldowns, cooldownTriggerLabel, formatDurationMs, listQuery,
  observationAnalyticsQuery, runtimeHealthQuery, statusQuery, type ActiveCooldown, type Application,
} from "./api";
import { nameOf, operationNames, protocols, type Credential, type GatewayKey, type Profile, type Upstream } from "./configuration";
import { notifyError, toast } from "./feedback";
import {
  formatCount, formatPct, MetricCard, RuntimeHealthComparisonTable,
  type HealthViewMode, type MetricTone,
} from "./observability-shared";
import { useOperation } from "./resources";
import {
  ApplicationBadge, Badge, Button, Confirm, Empty, ErrorNotice, IdPill, Loading, PageHeader, Panel, RefreshButton,
  ResourceReference,
} from "./ui";

interface Publication {
  request_profile_id: string;
  application: Application;
  active: boolean;
  message?: string;
}

const publicationStates = {
  ready: { title: "当前有配置正在服务", tone: "good", message: "服务配置已生效；上游可达性按真实请求判断。" },
  pending: { title: "等待配置生效", tone: "warn", message: "配置已保存，正在等待运行资源准备；请核实下方明细。" },
  unavailable: { title: "当前无服务中配置", tone: "danger", message: "尚未形成可服务的配置，请核实下方生效明细。" },
  not_configured: { title: "尚未创建请求配置", tone: "neutral", message: "按下方 3 步完成接入后即可开始转发。" },
} as const;

export function PublicationPage() {
  const queryClient = useQueryClient();
  const [autoRefresh, setAutoRefresh] = useState(false);
  const [hourlyAnchor, setHourlyAnchor] = useState(() => Date.now());
  const [healthView, setHealthView] = useState<HealthViewMode>("upstream");

  useEffect(() => {
    if (!autoRefresh) return;
    const timer = window.setInterval(() => {
      setHourlyAnchor(Date.now());
    }, 15_000);
    return () => window.clearInterval(timer);
  }, [autoRefresh]);

  const status = useQuery({
    ...statusQuery,
    refetchInterval: autoRefresh ? 15_000 : false,
  });
  const publication = useQuery({
    ...listQuery<Publication>("/publication"),
    queryKey: ["publication"],
    refetchInterval: (query) => {
      if (query.state.data?.items.some((entry) => entry.application === "pending")) return 5000;
      return autoRefresh ? 15_000 : false;
    },
  });
  const runtimeHealth = useQuery({
    ...runtimeHealthQuery({ includeBuckets: true }),
    refetchInterval: autoRefresh ? 15_000 : false,
  });
  const hourlyAnalyticsParams = useMemo(() => ({
    since: new Date(hourlyAnchor - 3600_000).toISOString(),
    until: new Date(hourlyAnchor).toISOString(),
    series_step: "5m" as const,
    top_n: 1,
  }), [hourlyAnchor]);
  const hourlyAnalytics = useQuery({
    ...observationAnalyticsQuery(hourlyAnalyticsParams),
    placeholderData: keepPreviousData,
  });
  const clearOp = useOperation<{ cleared: number }>();
  const upstreams = useQuery(listQuery<Upstream>("/upstreams"));
  const credentials = useQuery(listQuery<Credential>("/credentials"));
  const profiles = useQuery(listQuery<Profile>("/request-profiles"));
  const keys = useQuery(listQuery<GatewayKey>("/gateway-keys"));

  const publicationState = status.data?.publication;
  const state = publicationState && publicationStates[publicationState];

  const upstreamList = upstreams.data;
  const credentialList = credentials.data;
  const profileList = profiles.data;
  const keyList = keys.data;
  const publicationList = publication.data;

  const upstreamMap = useMemo(
    () => new Map((upstreamList ?? []).map((item) => [item.id, item])),
    [upstreamList],
  );

  const enabledUpstreams = upstreamList?.filter((item) => item.enabled !== false).length ?? 0;
  const enabledCredentials = credentialList?.filter((item) => item.enabled !== false).length ?? 0;
  const appliedProfiles = publicationList?.filter((item) => item.application === "applied").length ?? 0;
  const activeProfiles = publicationList?.filter((item) => item.active).length ?? 0;
  const enabledKeys = keyList?.filter((item) => item.enabled !== false).length ?? 0;

  const inventoryLoaded = upstreamList !== undefined && profileList !== undefined && keyList !== undefined;
  const step1Done = (upstreamList?.length ?? 0) > 0;
  const step2Done = (profileList?.length ?? 0) > 0;
  const step3Done = (keyList?.length ?? 0) > 0;
  const showOnboarding = !status.error && (publicationState === "not_configured" || (inventoryLoaded && (!step1Done || !step2Done || !step3Done)));
  const completedSteps = Number(step1Done) + Number(step2Done) + Number(step3Done);

  const inventoryCards = [
    {
      path: "upstreams",
      title: "上游接入",
      count: upstreamList?.length,
      sub: upstreamList ? enabledUpstreams + " 启用" : "正在核实…",
    },
    {
      path: "credentials",
      title: "上游凭据",
      count: credentialList?.length,
      sub: credentialList ? enabledCredentials + " 启用" : "正在核实…",
    },
    {
      path: "request-profiles",
      title: "请求配置",
      count: profileList?.length,
      sub: publicationList ? appliedProfiles + " 已生效" : "正在核实…",
    },
    {
      path: "gateway-keys",
      title: "网关 Key",
      count: keyList?.length,
      sub: keyList ? enabledKeys + " 独立调用方启用" : "正在核实…",
    },
  ];

  function refresh() {
    const nextAnchor = Date.now();
    if (nextAnchor === hourlyAnchor) {
      void hourlyAnalytics.refetch();
    } else {
      setHourlyAnchor(nextAnchor);
    }
    void status.refetch();
    void publication.refetch();
    void runtimeHealth.refetch();
    void upstreams.refetch();
    void credentials.refetch();
    void profiles.refetch();
    void keys.refetch();
  }

  function handleClearCooldown(item: ActiveCooldown) {
    const isSuspend = item.kind === "suspend";
    const actionName = isSuspend ? "隔离" : "冷却";
    void clearOp.run(
      () => clearCooldowns(clearBodyForCooldown(item)),
      async (res) => {
        toast.success(
          res.cleared > 0 ? `已解除运行态${actionName}` : `当前目标${actionName}已结束`,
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

  function handleClearAllCooldowns() {
    void clearOp.run(
      () => clearCooldowns({ scope: "all" }),
      async (res) => {
        toast.success(
          res.cleared > 0
            ? `已解除全部 ${res.cleared} 项冷却/隔离`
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

  const cooldowns = runtimeHealth.data?.cooldowns ?? [];
  const activeCooldownCount = cooldowns.filter((item) => item.kind !== "suspend").length;
  const activeSuspensionCount = cooldowns.filter((item) => item.kind === "suspend").length;
  const inFlightTotal = runtimeHealth.data?.in_flight_total ?? 0;

  const reqSummary = hourlyAnalytics.data?.summary.requests;
  const attSummary = hourlyAnalytics.data?.summary.attempts;
  const nonCanceledTotal = reqSummary ? reqSummary.total - reqSummary.canceled : 0;
  const successRatePct = reqSummary && nonCanceledTotal > 0 ? (reqSummary.ok / nonCanceledTotal) * 100 : null;
  const successTone: MetricTone = successRatePct == null
    ? "neutral"
    : successRatePct >= 95
      ? "good"
      : successRatePct >= 80
        ? "warn"
        : "danger";

  return <>
    <PageHeader
      title="运行概览"
      description="查看服务生效状态、近 1 小时流量速览、实时通道健康与冷却/隔离处置；上游可达性按真实请求判断。"
      actions={<>
        <Button
          variant={autoRefresh ? "default" : "outline"}
          aria-pressed={autoRefresh}
          title={autoRefresh ? "每 15 秒自动刷新运行态与近 1 小时流量，点击暂停" : "开启后每 15 秒自动刷新运行态与近 1 小时流量"}
          onClick={() => setAutoRefresh((prev) => !prev)}
        >
          <Activity size={14} className={autoRefresh ? "animate-pulse" : undefined} />
          {autoRefresh ? "自动刷新 15s" : "自动刷新"}
        </Button>
        <RefreshButton
          busy={status.isFetching || publication.isFetching || runtimeHealth.isFetching || hourlyAnalytics.isFetching}
          onClick={refresh}
          label="刷新状态"
        />
        <Link className="button button-default" to="/$category/$id" params={{ category: "upstreams", id: "new" }}>
          <Plus size={15} />新建上游接入
        </Link>
      </>}
    />
    <div className="section-stack">
      {showOnboarding && <Panel
        title="首次接入 3 步向导"
        description="依次完成以下三步即可打通数据面认证转发；全部完成后此引导卡片自动收起。"
        actions={<Badge tone={completedSteps > 0 ? "good" : "neutral"} dot={false}>已完成 {completedSteps} / 3 步</Badge>}
      >
        <div className="onboarding-grid">
          <div className="onboarding-step" data-done={step1Done || undefined} data-current={!step1Done || undefined}>
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <span className="onboarding-step-num">{step1Done ? <Check size={13} /> : "1"}</span>
                  <strong className="text-[13.5px]">新建上游与凭据</strong>
                </div>
                {step1Done && <Badge tone="good" dot={false}>已创建 {upstreamList?.length}</Badge>}
              </div>
              <p className="text-xs leading-relaxed text-muted-foreground">
                配置上游 Base URL、原生协议接口端点，并一并添加 API 密钥与可用模型目录。
              </p>
            </div>
            <div>
              <Link className={"button " + (!step1Done ? "button-default" : "button-outline")} to="/$category/$id" params={{ category: "upstreams", id: "new" }}>
                {step1Done ? "继续添加上游" : "① 新建上游接入"} <ArrowUpRight size={14} />
              </Link>
            </div>
          </div>

          <div className="onboarding-step" data-done={step2Done || undefined} data-current={(step1Done && !step2Done) || undefined}>
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <span className="onboarding-step-num">{step2Done ? <Check size={13} /> : "2"}</span>
                  <strong className="text-[13.5px]">创建请求配置</strong>
                </div>
                {step2Done && <Badge tone="good" dot={false}>已创建 {profileList?.length}</Badge>}
              </div>
              <p className="text-xs leading-relaxed text-muted-foreground">
                设定允许命中的上游与凭据范围、未登记模型直通模式，以及调度分流与重试策略。
              </p>
            </div>
            <div>
              <Link className={"button " + (step1Done && !step2Done ? "button-default" : "button-outline")} to="/$category/$id" params={{ category: "request-profiles", id: "new" }}>
                {step2Done ? "新建更多配置" : "② 创建请求配置"} <ArrowUpRight size={14} />
              </Link>
            </div>
          </div>

          <div className="onboarding-step" data-done={step3Done || undefined} data-current={(step1Done && step2Done && !step3Done) || undefined}>
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <span className="onboarding-step-num">{step3Done ? <Check size={13} /> : "3"}</span>
                  <strong className="text-[13.5px]">生成网关 Key</strong>
                </div>
                {step3Done && <Badge tone="good" dot={false}>已创建 {keyList?.length}</Badge>}
              </div>
              <p className="text-xs leading-relaxed text-muted-foreground">
                绑定请求配置并生成网关 Key，分发给客户端即可发起 API 请求。
              </p>
            </div>
            <div>
              <Link className={"button " + (step1Done && step2Done && !step3Done ? "button-default" : "button-outline")} to="/$category/$id" params={{ category: "gateway-keys", id: "new" }}>
                {step3Done ? "生成更多 Key" : "③ 生成网关 Key"} <ArrowUpRight size={14} />
              </Link>
            </div>
          </div>
        </div>
      </Panel>}

      <div className="status-board">
        <Panel className="status-overview-card">
          {status.error ? <div className="p-4"><ErrorNotice error={status.error} reload={() => void status.refetch()} /></div>
            : <div className="state-intro">
              <span className="state-icon" data-tone={state?.tone ?? "neutral"}>
                {state?.tone === "good" ? <Check size={19} /> : state?.tone === "danger" ? <AlertTriangle size={19} /> : <Activity size={19} />}
              </span>
              <div className="min-w-0 space-y-1">
                <div className="flex flex-wrap items-center gap-2">
                  <h2>{state?.title ?? (status.isLoading ? "正在读取服务状态…" : "暂无可核实的生效状态")}</h2>
                  <Badge tone={state?.tone ?? "neutral"}>{state ? "状态已核实" : "状态待核实"}</Badge>
                </div>
                <p>
                  {publicationState === "ready" && publicationList
                    ? `共 ${activeProfiles} 份请求配置服务中，${enabledKeys} 把启用网关 Key 可正常认证。`
                    : (state?.message ?? "正在同步保存与服务状态。")}
                </p>
              </div>
            </div>}
        </Panel>

        <div className="inventory-grid">
          {inventoryCards.map(({ path, title, count, sub }) =>
            <Link key={path} className="inventory-card" to="/$category" params={{ category: path }}>
              <div className="inventory-card-head">
                <span>{title}</span>
                <ArrowUpRight size={13} />
              </div>
              <div className="inventory-card-count">{count ?? "—"}</div>
              <div className="inventory-card-sub">{sub}</div>
            </Link>)}
        </div>
      </div>

      <Panel
        title="近 1 小时流量速览"
        description="来自 5 分钟预聚合统计桶（延迟分位为直方图估算）；点击进入「统计分析」查看多周期趋势与多维排行。"
        actions={
          <Link
            className="button button-quiet !min-h-7.5 !px-2 !py-1 !text-xs"
            to="/$category"
            params={{ category: "analytics" }}
            search={{ range: "1h" } as never}
          >
            进入统计分析 <ArrowUpRight size={13} />
          </Link>
        }
      >
        {hourlyAnalytics.isLoading && <Loading />}
        {hourlyAnalytics.error && (
          <div className="p-4">
            <ErrorNotice error={hourlyAnalytics.error} reload={() => void hourlyAnalytics.refetch()} />
          </div>
        )}
        {!hourlyAnalytics.error && reqSummary && reqSummary.total === 0 && (
          <div className="px-4 py-3 text-xs text-muted-foreground">
            近 1 小时暂无已落盘请求记录 · 实时调用请查看下方通道运行态或前往「明细观测」。
          </div>
        )}
        {!hourlyAnalytics.error && reqSummary && reqSummary.total > 0 && (
          <div className="grid grid-cols-2 gap-2.5 p-4 lg:grid-cols-4">
            <MetricCard
              size="compact"
              label="近 1h 请求"
              value={formatCount(reqSummary.total)}
              sub={`成功 ${formatCount(reqSummary.ok)} · 取消 ${formatCount(reqSummary.canceled)}`}
            />
            <MetricCard
              size="compact"
              label="成功率（排除取消）"
              tone={successTone}
              value={formatPct(reqSummary.ok, nonCanceledTotal)}
              sub={`一次成功 ${formatPct(reqSummary.first_try_ok, nonCanceledTotal)}`}
            />
            <MetricCard
              size="compact"
              label="失败与重试"
              tone={reqSummary.failed > 0 ? "danger" : "neutral"}
              value={formatCount(reqSummary.failed)}
              sub={`重试 ${formatCount(reqSummary.retried_requests)} 次 · 兜底 ${formatCount(reqSummary.retry_recovered)}`}
            />
            <MetricCard
              size="compact"
              label="估算总耗时 P50 / P95"
              value={`${formatDurationMs(reqSummary.duration?.p50_ms)} / ${formatDurationMs(reqSummary.duration?.p95_ms)}`}
              sub={`平均 ${formatDurationMs(reqSummary.duration?.avg_ms)} · 尝试 ${formatCount(attSummary?.total ?? 0)} 次`}
            />
          </div>
        )}
      </Panel>

      <Panel
        title="通道运行态"
        description="当前进程内存滑窗与阻挡状态（重启后重置）；仅反映真实请求，不主动探测。"
        actions={<>
          {runtimeHealth.data && (
            <Link
              className={`badge ${inFlightTotal > 0 ? "badge-good" : "badge-neutral"} mono-num cursor-pointer no-underline transition-colors hover:no-underline hover:opacity-85`}
              to="/$category"
              params={{ category: "observations" }}
              search={{ in_flight: "1" } as never}
              title="点击前往「明细观测」仅查看当前在途请求"
            >
              在途并发 {inFlightTotal} ↗
            </Link>
          )}
          {activeCooldownCount > 0 && (
            <Badge tone="warn" className="mono-num">
              {activeCooldownCount} 项冷却
            </Badge>
          )}
          {activeSuspensionCount > 0 && (
            <Badge tone="danger" className="mono-num">
              {activeSuspensionCount} 项隔离
            </Badge>
          )}
          {cooldowns.length > 0 && (
            <Confirm
              dangerous={false}
              label="一键解除全部"
              title="解除全部冷却与隔离"
              description={`将立即解除当前全部 ${cooldowns.length} 条冷却与隔离记录，不修改持久配置，也不中断在途请求。`}
              disabled={clearOp.busy}
              onConfirm={handleClearAllCooldowns}
            />
          )}
          <div className="view-switcher" role="group" aria-label="通道运行态视角">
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
        </>}
      >
        {runtimeHealth.isLoading && <Loading />}
        {runtimeHealth.error && (
          <div className="p-4">
            <ErrorNotice error={runtimeHealth.error} reload={() => void runtimeHealth.refetch()} />
          </div>
        )}
        {runtimeHealth.data && (
          <>
            {cooldowns.length === 0 ? (
              <div className="px-4 py-3 text-xs text-muted-foreground">
                当前无冷却或隔离目标 · 在途并发{" "}
                {inFlightTotal > 0 ? (
                  <Link
                    className="mono-num font-semibold text-foreground underline underline-offset-2 hover:text-primary"
                    to="/$category"
                    params={{ category: "observations" }}
                    search={{ in_flight: "1" } as never}
                    title="点击前往「明细观测」仅查看当前在途请求"
                  >
                    {inFlightTotal} ↗
                  </Link>
                ) : (
                  <strong className="mono-num text-foreground">{inFlightTotal}</strong>
                )}
              </div>
            ) : (
              <div className="table-scroll">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th scope="col">类型 / 粒度</th>
                      <th scope="col">上游接入 / 凭据</th>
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
                            <div className="flex flex-wrap items-center gap-2">
                              <ResourceReference category="upstreams" id={item.upstream_id} />
                              {item.credential_id && (
                                <>
                                  <span className="text-muted-foreground">/</span>
                                  <ResourceReference category="credentials" id={item.credential_id} />
                                </>
                              )}
                            </div>
                          </td>
                          <td>
                            {item.native_interface ? (
                              <div className="grid gap-0.5">
                                <span className="text-xs text-muted-foreground" title={`${item.native_interface}/${item.version ?? ""}/${item.operation ?? ""}`}>
                                  {ifaceLabel}{opLabel ? ` · ${opLabel}` : ""}{item.version ? ` (${item.version})` : ""}
                                </span>
                                <code className="text-xs font-medium text-foreground">{item.wire_model || "—"}</code>
                              </div>
                            ) : (
                              <span className="text-xs text-muted-foreground">—</span>
                            )}
                          </td>
                          <td>
                            <div className="grid gap-0.5">
                              <div>
                                <Badge tone={triggerTone}>
                                  {cooldownTriggerLabel(item.trigger, item.trigger_status)}
                                </Badge>
                              </div>
                              {item.reason && (
                                <span className="text-xs text-muted-foreground">{item.reason}</span>
                              )}
                            </div>
                          </td>
                          <td className="mono-num text-xs font-medium text-foreground">
                            {isSuspend && !item.until ? "手动解除" : formatDurationMs(item.remaining_ms)}
                          </td>
                          <td className="text-right">
                            <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                              <Link
                                className="button button-quiet !min-h-7 !px-2 !py-0.5 !text-xs whitespace-nowrap"
                                to="/$category"
                                params={{ category: "observations" }}
                                search={{
                                  view: "attempt",
                                  upstream_id: item.upstream_id,
                                  ...(item.credential_id ? { credential_id: item.credential_id } : {}),
                                  outcome: "failed",
                                } as never}
                              >
                                查近期失败 <ArrowUpRight size={12} />
                              </Link>
                              <Confirm
                                dangerous={false}
                                label={isSuspend ? "解除隔离" : "解除冷却"}
                                title={isSuspend ? "解除运行态隔离" : "解除被动冷却"}
                                description={`将立即解除 ${targetDesc} 的运行态${isSuspend ? "隔离" : "冷却"}，不修改持久配置，也不中断在途请求。`}
                                disabled={clearOp.busy}
                                onConfirm={() => handleClearCooldown(item)}
                              />
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}

            <div className="border-t border-border">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border bg-muted/20 px-4 py-2 text-xs font-medium text-muted-foreground">
                <span>实时渠道表现（近 1h 滑窗 + 短窗健康）</span>
                <span className="mono-num text-[11px]">
                  {healthView === "upstream"
                    ? `${runtimeHealth.data.upstreams.length} 个上游`
                    : `${runtimeHealth.data.credentials.length} 个凭据`}
                </span>
              </div>
              <RuntimeHealthComparisonTable
                mode={healthView}
                upstreams={runtimeHealth.data.upstreams}
                credentials={runtimeHealth.data.credentials}
                upstreamMap={upstreamMap}
              />
            </div>
          </>
        )}
      </Panel>

      <Panel
        title="请求配置生效明细"
        description="分别展示最近保存的生效状态与本进程当前是否服务中。"
        actions={publicationList && <Badge tone="neutral" dot={false} className="mono-num">{publicationList.length} 份配置</Badge>}
      >
        {publication.isLoading && <Loading />}
        {publication.error && <div className="p-4"><ErrorNotice error={publication.error} reload={() => void publication.refetch()} /></div>}
        {publicationList?.length === 0 && <Empty><Clock3 size={16} />
          {!status.error && publicationState === "not_configured" ? "创建请求配置后，将在此展示各配置的生效状态与服务状态。" : "当前暂无请求配置生效记录。"}
        </Empty>}
        {!!publicationList?.length && <div className="table-scroll"><table className="data-table">
          <thead>
            <tr>
              <th scope="col">请求配置</th>
              <th scope="col">最近生效状态</th>
              <th scope="col">当前服务状态</th>
              <th scope="col">关联网关 Key</th>
              <th scope="col">说明</th>
            </tr>
          </thead>
          <tbody>{publicationList.map((item) => {
            const matchedProfile = profileList?.find((profile) => profile.id === item.request_profile_id);
            const profileDisplayName = matchedProfile?.display_name?.trim();
            const boundKeys = keyList?.filter((key) => key.request_profile_id === item.request_profile_id) ?? [];
            return <tr key={item.request_profile_id}>
              <td>
                <Link className="ref-link" to="/$category/$id" params={{ category: "request-profiles", id: item.request_profile_id }}>
                  {profileDisplayName && <span>{profileDisplayName}</span>}
                  <IdPill id={item.request_profile_id} />
                </Link>
              </td>
              <td><ApplicationBadge application={item.application} /></td>
              <td><Badge tone={item.active ? "good" : "neutral"}>{item.active ? "服务中" : "未服务"}</Badge></td>
              <td className="text-xs text-muted-foreground">
                {keyList === undefined ? "—"
                  : boundKeys.length === 0 ? "未绑定 Key"
                  : <span className="mono-num">
                      {boundKeys.length} 把 Key ({boundKeys.slice(0, 3).map((k) => (k.display_name?.trim() ? nameOf(k) + " " : "") + "#" + k.id).join(", ")}{boundKeys.length > 3 ? "…" : ""})
                    </span>}
              </td>
              <td className="text-xs text-muted-foreground">{item.message || "—"}</td>
            </tr>;
          })}</tbody>
        </table></div>}
      </Panel>
    </div>
  </>;
}
