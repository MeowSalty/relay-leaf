import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Activity, ArrowUpRight, Check, ChevronDown, ChevronUp, Clock3, Plus } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import {
  blockScopeLabel, clearBodyForCooldown, clearCooldowns, cooldownTriggerLabel, credentialsQuery,
  formatDurationMs, gatewayKeysQuery, observationAnalyticsQuery, publicationQuery,
  requestProfilesQuery, runtimeHealthQuery, statusQuery, upstreamsQuery,
  type ActiveCooldown, type Application, type Credential, type GatewayKey, type Profile,
  type Protocol, type Publication, type RuntimeCredential, type RuntimeUpstream, type Upstream,
} from "./api";
import { nameOf, operationNames, protocols } from "./configuration";
import { notifyError, toast } from "./feedback";
import {
  formatCount, formatPct, MetricCard, RuntimeHealthComparisonTable,
  type HealthViewMode, type MetricTone,
} from "./observability-shared";
import { useOperation } from "./resources";
import { resolveEffectiveHealthState } from "./runtime-visuals";
import {
  ApplicationBadge, Badge, Button, Confirm, Empty, ErrorNotice, HelpTip, IdPill, Loading, PageHeader, Panel,
  RefreshButton, ResourceReference,
} from "./ui";

function isApplication(value: string): value is Application {
  return value === "applied" || value === "pending" || value === "failed" || value === "not_applicable";
}

type OverviewRuntimeFilter = "all" | "attention" | "active" | "idle";
type PublicationFilter = "all" | "attention" | "active";

const DEFAULT_RUNTIME_VISIBLE_ROWS = 8;
const DEFAULT_PUBLICATION_VISIBLE_ROWS = 6;

const overviewRuntimeFilterOptions: { key: OverviewRuntimeFilter; label: string }[] = [
  { key: "all", label: "全部" },
  { key: "attention", label: "异常与冷却" },
  { key: "active", label: "有流量" },
  { key: "idle", label: "空闲" },
];

const publicationFilterOptions: { key: PublicationFilter; label: string }[] = [
  { key: "all", label: "全部" },
  { key: "attention", label: "异常与未服务" },
  { key: "active", label: "服务中" },
];

function compareResourceId(a: string, b: string): number {
  const numA = Number(a);
  const numB = Number(b);
  if (Number.isFinite(numA) && Number.isFinite(numB) && numA !== numB) {
    return numA - numB;
  }
  return a.localeCompare(b);
}

function isRuntimeSevere(entry: RuntimeUpstream | RuntimeCredential): boolean {
  const state = resolveEffectiveHealthState(entry);
  return state === "suspended" || state === "degraded" || (entry.active_suspensions ?? 0) > 0;
}

function isRuntimeAttention(entry: RuntimeUpstream | RuntimeCredential): boolean {
  return isRuntimeSevere(entry) || entry.active_cooldowns > 0;
}

function isRuntimeActive(entry: RuntimeUpstream | RuntimeCredential): boolean {
  return (
    entry.window.total > 0 ||
    entry.in_flight > 0 ||
    (entry.waiting_capacity ?? 0) > 0 ||
    (entry.short_window?.sample_count ?? 0) > 0
  );
}

function matchesOverviewRuntimeFilter(
  entry: RuntimeUpstream | RuntimeCredential,
  filter: OverviewRuntimeFilter,
): boolean {
  switch (filter) {
    case "all":
      return true;
    case "attention":
      return isRuntimeAttention(entry);
    case "active":
      return isRuntimeActive(entry);
    case "idle":
      return resolveEffectiveHealthState(entry) === "idle";
  }
}

function runtimeSortPriority(entry: RuntimeUpstream | RuntimeCredential, disabled: boolean): number {
  const state = resolveEffectiveHealthState(entry);
  if (state === "suspended" || (entry.active_suspensions ?? 0) > 0) return 0;
  if (state === "degraded") return 1;
  if (entry.active_cooldowns > 0) return 2;
  if (isRuntimeActive(entry)) return 3;
  if (disabled) return 5;
  return 4;
}

function isPublicationIssue(item: Publication): boolean {
  return item.application === "failed" || item.application === "pending";
}

function isPublicationAttention(item: Publication): boolean {
  return isPublicationIssue(item) || !item.active;
}

function matchesPublicationFilter(item: Publication, filter: PublicationFilter): boolean {
  switch (filter) {
    case "all":
      return true;
    case "attention":
      return isPublicationAttention(item);
    case "active":
      return item.active;
  }
}

function publicationSortPriority(item: Publication): number {
  if (item.application === "failed") return 0;
  if (item.application === "pending") return 1;
  if (!item.active) return 2;
  return 3;
}

const publicationStates = {
  ready: { title: "当前有配置正在服务", tone: "good", message: "服务配置已生效，可正常接收请求。" },
  pending: { title: "等待配置生效", tone: "warn", message: "配置已保存，正在等待运行资源准备；请核实下方明细。" },
  unavailable: { title: "当前无服务中配置", tone: "danger", message: "尚未形成可服务的配置，请核实下方生效明细。" },
  not_configured: { title: "尚未创建请求配置", tone: "neutral", message: "按下方 3 步完成接入后即可开始转发。" },
} as const;

export function PublicationPage() {
  const queryClient = useQueryClient();
  const [autoRefresh, setAutoRefresh] = useState(false);
  const [hourlyAnchor, setHourlyAnchor] = useState(() => Date.now());
  const [healthView, setHealthView] = useState<HealthViewMode>("upstream");
  const [healthFilter, setHealthFilter] = useState<OverviewRuntimeFilter>("all");
  const [healthExpanded, setHealthExpanded] = useState(false);
  const [publicationFilter, setPublicationFilter] = useState<PublicationFilter>("all");
  const [publicationExpanded, setPublicationExpanded] = useState(false);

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
    ...publicationQuery(),
    refetchInterval: (query) => {
      if (query.state.data?.items?.some((entry) => entry.application === "pending")) return 5000;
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
  const upstreams = useQuery(upstreamsQuery());
  const credentials = useQuery(credentialsQuery());
  const profiles = useQuery(requestProfilesQuery());
  const keys = useQuery(gatewayKeysQuery());

  const publicationState = status.data?.publication;
  const state = publicationState && publicationStates[publicationState];

  const upstreamList: Upstream[] | undefined = upstreams.data;
  const credentialList: Credential[] | undefined = credentials.data;
  const profileList: Profile[] | undefined = profiles.data;
  const keyList: GatewayKey[] | undefined = keys.data;
  const publicationList: Publication[] | undefined = publication.data;

  const upstreamMap = useMemo(
    () => new Map((upstreamList ?? []).map((item) => [item.id, item])),
    [upstreamList],
  );
  const credentialMap = useMemo(
    () => new Map((credentialList ?? []).map((item) => [item.id, item])),
    [credentialList],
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
      sub: keyList ? enabledKeys + " 启用" : "正在核实…",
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
          res.cleared > 0 ? `已解除${actionName}` : `当前目标${actionName}已结束`,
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

  const sortedRuntimeUpstreams = useMemo(() => {
    const list = runtimeHealth.data?.upstreams ?? [];
    return [...list].sort((a, b) => {
      const aDisabled = upstreamMap.get(a.upstream_id)?.enabled === false;
      const bDisabled = upstreamMap.get(b.upstream_id)?.enabled === false;
      const diff = runtimeSortPriority(a, aDisabled) - runtimeSortPriority(b, bDisabled);
      return diff !== 0 ? diff : compareResourceId(a.upstream_id, b.upstream_id);
    });
  }, [runtimeHealth.data?.upstreams, upstreamMap]);

  const sortedRuntimeCredentials = useMemo(() => {
    const list = runtimeHealth.data?.credentials ?? [];
    return [...list].sort((a, b) => {
      const aDisabled =
        credentialMap.get(a.credential_id)?.enabled === false ||
        upstreamMap.get(a.upstream_id)?.enabled === false;
      const bDisabled =
        credentialMap.get(b.credential_id)?.enabled === false ||
        upstreamMap.get(b.upstream_id)?.enabled === false;
      const diff = runtimeSortPriority(a, aDisabled) - runtimeSortPriority(b, bDisabled);
      if (diff !== 0) return diff;
      const upDiff = compareResourceId(a.upstream_id, b.upstream_id);
      return upDiff !== 0 ? upDiff : compareResourceId(a.credential_id, b.credential_id);
    });
  }, [runtimeHealth.data?.credentials, credentialMap, upstreamMap]);

  const activeRuntimeRows = healthView === "upstream" ? sortedRuntimeUpstreams : sortedRuntimeCredentials;

  const runtimeFilterSummary = useMemo(() => {
    const counts: Record<OverviewRuntimeFilter, number> = {
      all: activeRuntimeRows.length,
      attention: 0,
      active: 0,
      idle: 0,
    };
    let hasSevere = false;
    for (const row of activeRuntimeRows) {
      if (isRuntimeAttention(row)) {
        counts.attention++;
        if (isRuntimeSevere(row)) hasSevere = true;
      }
      if (isRuntimeActive(row)) counts.active++;
      if (resolveEffectiveHealthState(row) === "idle") counts.idle++;
    }
    return { counts, hasSevere };
  }, [activeRuntimeRows]);

  const filteredRuntimeUpstreams = useMemo(
    () => sortedRuntimeUpstreams.filter((item) => matchesOverviewRuntimeFilter(item, healthFilter)),
    [sortedRuntimeUpstreams, healthFilter],
  );
  const filteredRuntimeCredentials = useMemo(
    () => sortedRuntimeCredentials.filter((item) => matchesOverviewRuntimeFilter(item, healthFilter)),
    [sortedRuntimeCredentials, healthFilter],
  );

  const filteredRuntimeRows = healthView === "upstream" ? filteredRuntimeUpstreams : filteredRuntimeCredentials;
  const filteredRuntimeAttentionCount = useMemo(
    () => filteredRuntimeRows.filter(isRuntimeAttention).length,
    [filteredRuntimeRows],
  );
  const runtimeVisibleLimit = Math.max(DEFAULT_RUNTIME_VISIBLE_ROWS, filteredRuntimeAttentionCount);
  const runtimeCanCollapse = filteredRuntimeRows.length > runtimeVisibleLimit;
  const runtimeHiddenCount = runtimeCanCollapse && !healthExpanded
    ? filteredRuntimeRows.length - runtimeVisibleLimit
    : 0;
  const visibleRuntimeUpstreams = healthView === "upstream" && runtimeCanCollapse && !healthExpanded
    ? filteredRuntimeUpstreams.slice(0, runtimeVisibleLimit)
    : filteredRuntimeUpstreams;
  const visibleRuntimeCredentials = healthView === "credential" && runtimeCanCollapse && !healthExpanded
    ? filteredRuntimeCredentials.slice(0, runtimeVisibleLimit)
    : filteredRuntimeCredentials;

  const sortedPublications = useMemo(() => {
    const list = publicationList ?? [];
    return [...list].sort((a, b) => {
      const diff = publicationSortPriority(a) - publicationSortPriority(b);
      return diff !== 0 ? diff : compareResourceId(a.request_profile_id, b.request_profile_id);
    });
  }, [publicationList]);

  const publicationFilterSummary = useMemo(() => {
    const counts: Record<PublicationFilter, number> = {
      all: sortedPublications.length,
      attention: 0,
      active: 0,
    };
    let hasFailed = false;
    let hasPending = false;
    for (const item of sortedPublications) {
      if (isPublicationAttention(item)) counts.attention++;
      if (item.application === "failed") hasFailed = true;
      if (item.application === "pending") hasPending = true;
      if (item.active) counts.active++;
    }
    return { counts, hasFailed, hasPending };
  }, [sortedPublications]);

  const filteredPublications = useMemo(
    () => sortedPublications.filter((item) => matchesPublicationFilter(item, publicationFilter)),
    [sortedPublications, publicationFilter],
  );
  const filteredPublicationIssueCount = useMemo(
    () => filteredPublications.filter(isPublicationIssue).length,
    [filteredPublications],
  );
  const publicationVisibleLimit = Math.max(DEFAULT_PUBLICATION_VISIBLE_ROWS, filteredPublicationIssueCount);
  const publicationCanCollapse = filteredPublications.length > publicationVisibleLimit;
  const publicationHiddenCount = publicationCanCollapse && !publicationExpanded
    ? filteredPublications.length - publicationVisibleLimit
    : 0;
  const visiblePublications = publicationCanCollapse && !publicationExpanded
    ? filteredPublications.slice(0, publicationVisibleLimit)
    : filteredPublications;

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
      description="查看服务状态、近 1 小时流量与上游运行态。"
      actions={<>
        <Button
          variant="outline"
          aria-pressed={autoRefresh}
          title={autoRefresh ? "每 15 秒自动刷新运行态与近 1 小时流量，点击暂停" : "开启后每 15 秒自动刷新运行态与近 1 小时流量"}
          onClick={() => setAutoRefresh((prev) => !prev)}
        >
          {autoRefresh ? <span className="live-dot" aria-hidden /> : <Activity size={14} />}
          {autoRefresh ? "自动刷新 15 秒" : "自动刷新"}
        </Button>
        <RefreshButton
          busy={status.isFetching || publication.isFetching || runtimeHealth.isFetching || hourlyAnalytics.isFetching}
          onClick={refresh}
          label="刷新状态"
        />
        <Link
          className={"button " + (showOnboarding ? "button-default" : "button-outline")}
          to="/$category/$id"
          params={{ category: "upstreams", id: "new" }}
        >
          <Plus size={15} />新建上游接入
        </Link>
      </>}
    />
    <div className="section-stack">
      {showOnboarding && <Panel
        title="首次接入 3 步向导"
        description="依次完成以下三步即可开始转发请求；完成后此卡片自动收起。"
        actions={
          <span className={"mono-num text-xs " + (completedSteps > 0 ? "font-medium text-good" : "text-muted-foreground")}>
            已完成 {completedSteps} / 3 步
          </span>
        }
      >
        <div className="onboarding-grid">
          <div className="onboarding-step" data-done={step1Done || undefined} data-current={!step1Done || undefined}>
            <div className="space-y-1.5">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <span className="onboarding-step-num">{step1Done ? <Check size={13} /> : "1"}</span>
                  <strong className="text-[13.5px]">新建上游与凭据</strong>
                </div>
                {step1Done && <span className="mono-num text-xs font-medium text-good">已创建 {upstreamList?.length}</span>}
              </div>
              <p className="text-xs leading-relaxed text-muted-foreground">
                填写上游地址（Base URL）和协议类型，并添加 API 密钥与可用模型。
              </p>
            </div>
            <div>
              <Link className={"button " + (!step1Done ? "button-default" : "button-outline")} to="/$category/$id" params={{ category: "upstreams", id: "new" }}>
                {step1Done ? "继续添加上游" : "新建上游接入"} <ArrowUpRight size={14} />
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
                {step2Done && <span className="mono-num text-xs font-medium text-good">已创建 {profileList?.length}</span>}
              </div>
              <p className="text-xs leading-relaxed text-muted-foreground">
                指定允许使用的上游与凭据、未配置模型的转发方式，以及分流和重试规则。
              </p>
            </div>
            <div>
              <Link className={"button " + (step1Done && !step2Done ? "button-default" : "button-outline")} to="/$category/$id" params={{ category: "request-profiles", id: "new" }}>
                {step2Done ? "新建更多配置" : "创建请求配置"} <ArrowUpRight size={14} />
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
                {step3Done && <span className="mono-num text-xs font-medium text-good">已创建 {keyList?.length}</span>}
              </div>
              <p className="text-xs leading-relaxed text-muted-foreground">
                绑定请求配置并生成网关 Key，提供给客户端即可发起 API 请求。
              </p>
            </div>
            <div>
              <Link className={"button " + (step1Done && step2Done && !step3Done ? "button-default" : "button-outline")} to="/$category/$id" params={{ category: "gateway-keys", id: "new" }}>
                {step3Done ? "生成更多 Key" : "生成网关 Key"} <ArrowUpRight size={14} />
              </Link>
            </div>
          </div>
        </div>
      </Panel>}

      <Panel>
        <div className="status-strip">
          <div className="status-strip-main">
            {status.error ? (
              <div className="w-full min-w-0">
                <ErrorNotice error={status.error} reload={() => void status.refetch()} />
              </div>
            ) : (
              <>
                <span
                  className="status-strip-dot"
                  data-tone={state?.tone === "good" || state?.tone === "warn" || state?.tone === "danger" ? state.tone : undefined}
                  aria-hidden
                />
                <div className="min-w-0 space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <h2 className="text-[14.5px] font-semibold text-foreground">
                      {state?.title ?? (status.isLoading ? "正在读取服务状态…" : "暂无可核实的生效状态")}
                    </h2>
                    {!state && (
                      <span className="text-xs text-muted-foreground">
                        {status.isLoading ? "读取中" : "状态待核实"}
                      </span>
                    )}
                  </div>
                  <p className="tabular-nums text-xs leading-5 text-muted-foreground">
                    {publicationState === "ready" && publicationList
                      ? `共 ${activeProfiles} 份请求配置服务中，${enabledKeys} 把启用网关 Key 可正常认证。`
                      : (state?.message ?? "正在同步保存与服务状态。")}
                  </p>
                </div>
              </>
            )}
          </div>

          <div className="status-strip-metrics">
            {inventoryCards.map(({ path, title, count, sub }) => (
              <Link key={path} className="status-strip-item" to="/$category" params={{ category: path }}>
                <div className="status-strip-head">
                  <span>{title}</span>
                  <ArrowUpRight size={13} />
                </div>
                <div className="status-strip-count">{count ?? "—"}</div>
                <div className="status-strip-sub">{sub}</div>
              </Link>
            ))}
          </div>
        </div>
      </Panel>

      <Panel
        title={
          <span className="inline-flex items-center gap-1.5">
            近 1 小时流量速览
            <HelpTip text="基于 5 分钟汇总统计，延迟分位为直方图估算；上游可达性按真实请求判断。" />
          </span>
        }
        actions={
          <Link
            className="button button-quiet button-sm"
            to="/$category"
            params={{ category: "analytics" }}
            search={{ range: "1h" } as never}
          >
            查看统计 <ArrowUpRight size={13} />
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
            近 1 小时暂无已完成请求记录；实时状态请查看下方上游运行态或前往「明细观测」。
          </div>
        )}
        {!hourlyAnalytics.error && reqSummary && reqSummary.total > 0 && (
          <div className="grid grid-cols-2 divide-y divide-border lg:grid-cols-4 lg:divide-x lg:divide-y-0">
            <MetricCard
              size="compact"
              variant="flat"
              label="近 1 小时请求"
              value={formatCount(reqSummary.total)}
              sub={`成功 ${formatCount(reqSummary.ok)} · 取消 ${formatCount(reqSummary.canceled)}`}
            />
            <MetricCard
              size="compact"
              variant="flat"
              label="成功率（排除取消）"
              tone={successTone}
              value={formatPct(reqSummary.ok, nonCanceledTotal)}
              sub={`一次成功 ${formatPct(reqSummary.first_try_ok, nonCanceledTotal)}`}
            />
            <MetricCard
              size="compact"
              variant="flat"
              label="失败与重试"
              tone={reqSummary.failed > 0 ? "danger" : "neutral"}
              value={formatCount(reqSummary.failed)}
              sub={`重试 ${formatCount(reqSummary.retried_requests)} 次 · 重试成功 ${formatCount(reqSummary.retry_recovered)}`}
            />
            <MetricCard
              size="compact"
              variant="flat"
              label="总耗时 P50 / P95"
              value={`${formatDurationMs(reqSummary.duration?.p50_ms)} / ${formatDurationMs(reqSummary.duration?.p95_ms)}`}
              sub={`均值 ${formatDurationMs(reqSummary.duration?.avg_ms)} · 尝试 ${formatCount(attSummary?.total ?? 0)} 次`}
            />
          </div>
        )}
      </Panel>

      <Panel
        title={
          <span className="inline-flex items-center gap-1.5">
            上游运行态
            <HelpTip text="反映当前进程近 1 小时的真实请求表现与阻挡状态，重启后重置，不发送主动探测。" />
          </span>
        }
        actions={<>
          {runtimeHealth.data && (
            <Link
              className={`badge ${inFlightTotal > 0 ? "badge-good" : "badge-neutral"} mono-num cursor-pointer no-underline transition-colors hover:no-underline hover:opacity-85`}
              to="/$category"
              params={{ category: "observations" }}
              search={{ in_flight: "1" } as never}
              title="点击前往「明细观测」仅查看当前进行中的请求"
            >
              进行中 {inFlightTotal} ↗
            </Link>
          )}
          {activeCooldownCount > 0 && (
            <Badge tone="warn" className="mono-num">
              冷却 {activeCooldownCount}
            </Badge>
          )}
          {activeSuspensionCount > 0 && (
            <Badge tone="danger" className="mono-num">
              隔离 {activeSuspensionCount}
            </Badge>
          )}
          {cooldowns.length > 0 && (
            <Confirm
              dangerous={false}
              triggerSize="sm"
              label="解除全部"
              confirmLabel="解除全部"
              title="解除全部冷却与隔离"
              description={`将立即解除当前全部 ${cooldowns.length} 条冷却与隔离记录，不影响进行中的请求，也不会修改已保存配置。`}
              disabled={clearOp.busy}
              onConfirm={handleClearAllCooldowns}
            />
          )}
          <div className="view-switcher" role="group" aria-label="上游运行态视角">
            <button
              type="button"
              data-active={healthView === "upstream"}
              aria-pressed={healthView === "upstream"}
              onClick={() => { setHealthView("upstream"); setHealthExpanded(false); }}
            >
              按上游
            </button>
            <button
              type="button"
              data-active={healthView === "credential"}
              aria-pressed={healthView === "credential"}
              onClick={() => { setHealthView("credential"); setHealthExpanded(false); }}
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
                当前无冷却或隔离目标。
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
                        ? (Object.hasOwn(protocols, item.native_interface)
                            ? protocols[item.native_interface as Protocol]
                            : item.native_interface)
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
                                  {ifaceLabel}{opLabel ? ` · ${opLabel}` : ""}{item.version ? `（${item.version}）` : ""}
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
                                <Badge tone={triggerTone} size="sm">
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
                                className="button button-quiet button-xs whitespace-nowrap"
                                to="/$category"
                                params={{ category: "observations" }}
                                search={{
                                  view: "attempt",
                                  upstream_id: item.upstream_id,
                                  ...(item.credential_id ? { credential_id: item.credential_id } : {}),
                                  outcome: "failed",
                                } as never}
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
                <span>{healthView === "upstream" ? "上游实时表现（近 1 小时）" : "凭据实时表现（近 1 小时）"}</span>
                {activeRuntimeRows.length > 0 ? (
                  <div className="runtime-filter-group" role="group" aria-label="按运行状态筛选">
                    {overviewRuntimeFilterOptions.map((opt) => {
                      const count = runtimeFilterSummary.counts[opt.key];
                      const active = healthFilter === opt.key;
                      const dotColor = !active && count > 0
                        ? opt.key === "attention"
                          ? (runtimeFilterSummary.hasSevere ? "var(--danger-fg)" : "var(--warn-fg)")
                          : opt.key === "active"
                            ? "var(--good-fg)"
                            : undefined
                        : undefined;
                      return (
                        <button
                          key={opt.key}
                          type="button"
                          className="runtime-filter-pill"
                          data-active={active}
                          aria-pressed={active}
                          onClick={() => { setHealthFilter(opt.key); setHealthExpanded(false); }}
                        >
                          {dotColor && (
                            <span
                              aria-hidden
                              className="size-1.5 rounded-full"
                              style={{ background: dotColor }}
                            />
                          )}
                          <span>{opt.label}</span>
                          <span className="runtime-filter-count mono-num text-[11px]">
                            {count}
                          </span>
                        </button>
                      );
                    })}
                  </div>
                ) : (
                  <span className="mono-num text-[11px]">
                    {healthView === "upstream" ? "0 个上游" : "0 个凭据"}
                  </span>
                )}
              </div>
              <RuntimeHealthComparisonTable
                mode={healthView}
                upstreams={visibleRuntimeUpstreams}
                credentials={visibleRuntimeCredentials}
                upstreamMap={upstreamMap}
                credentialMap={credentialMap}
                emptyContent={activeRuntimeRows.length > 0 && healthFilter !== "all" ? (
                  <div className="flex flex-wrap items-center justify-center gap-2">
                    <span>
                      当前没有符合「{overviewRuntimeFilterOptions.find((o) => o.key === healthFilter)?.label}」条件的
                      {healthView === "upstream" ? "上游" : "凭据"}
                    </span>
                    <Button
                      variant="outline"
                      size="xs"
                      onClick={() => { setHealthFilter("all"); setHealthExpanded(false); }}
                    >
                      查看全部
                    </Button>
                  </div>
                ) : undefined}
              />
              {runtimeCanCollapse && (
                <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border bg-subtle/60 px-4 py-2 text-xs text-muted-foreground">
                  <Button
                    variant="quiet"
                    size="xs"
                    className="tabular-nums"
                    onClick={() => setHealthExpanded((prev) => !prev)}
                  >
                    {healthExpanded ? (
                      <>
                        <ChevronUp size={13} />
                        收起至前 {runtimeVisibleLimit} 项
                      </>
                    ) : (
                      <>
                        <ChevronDown size={13} />
                        展开其余 {runtimeHiddenCount} 个{healthView === "upstream" ? "上游" : "凭据"}
                      </>
                    )}
                  </Button>
                  <Link
                    className="button button-quiet button-xs"
                    to="/$category"
                    params={{ category: healthView === "upstream" ? "upstreams" : "credentials" }}
                  >
                    前往{healthView === "upstream" ? "上游列表" : "凭据列表"} <ArrowUpRight size={12} />
                  </Link>
                </div>
              )}
            </div>
          </>
        )}
      </Panel>

      <Panel
        title={
          <span className="inline-flex items-center gap-1.5">
            请求配置生效明细
            <HelpTip text="「最近生效状态」为配置保存后的应用结果，「当前服务状态」表示本进程当前是否正在服务。" />
          </span>
        }
        actions={publicationList && publicationList.length > 0 ? (
          <div className="runtime-filter-group" role="group" aria-label="按请求配置生效状态筛选">
            {publicationFilterOptions.map((opt) => {
              const count = publicationFilterSummary.counts[opt.key];
              const active = publicationFilter === opt.key;
              const dotColor = !active && count > 0
                ? opt.key === "attention"
                  ? (publicationFilterSummary.hasFailed
                      ? "var(--danger-fg)"
                      : publicationFilterSummary.hasPending
                        ? "var(--warn-fg)"
                        : undefined)
                  : opt.key === "active"
                    ? "var(--good-fg)"
                    : undefined
                : undefined;
              return (
                <button
                  key={opt.key}
                  type="button"
                  className="runtime-filter-pill"
                  data-active={active}
                  aria-pressed={active}
                  onClick={() => { setPublicationFilter(opt.key); setPublicationExpanded(false); }}
                >
                  {dotColor && (
                    <span
                      aria-hidden
                      className="size-1.5 rounded-full"
                      style={{ background: dotColor }}
                    />
                  )}
                  <span>{opt.label}</span>
                  <span className="runtime-filter-count mono-num text-[11px]">
                    {count}
                  </span>
                </button>
              );
            })}
          </div>
        ) : publicationList ? (
          <Badge tone="neutral" className="mono-num">0 份配置</Badge>
        ) : undefined}
      >
        {publication.isLoading && <Loading />}
        {publication.error && <div className="p-4"><ErrorNotice error={publication.error} reload={() => void publication.refetch()} /></div>}
        {publicationList?.length === 0 && <Empty><Clock3 size={16} />
          {!status.error && publicationState === "not_configured" ? "创建请求配置后，将在此展示各配置的生效状态与服务状态。" : "当前暂无请求配置生效记录。"}
        </Empty>}
        {!!publicationList?.length && filteredPublications.length === 0 && (
          <Empty>
            <div className="flex flex-wrap items-center justify-center gap-2">
              <span>
                当前没有符合「{publicationFilterOptions.find((o) => o.key === publicationFilter)?.label}」条件的请求配置
              </span>
              <Button
                variant="outline"
                size="xs"
                onClick={() => { setPublicationFilter("all"); setPublicationExpanded(false); }}
              >
                查看全部
              </Button>
            </div>
          </Empty>
        )}
        {!!visiblePublications.length && (
          <>
            <div className="table-scroll"><table className="data-table">
              <thead>
                <tr>
                  <th scope="col">请求配置</th>
                  <th scope="col">最近生效状态</th>
                  <th scope="col">当前服务状态</th>
                  <th scope="col">关联网关 Key</th>
                  <th scope="col">说明</th>
                </tr>
              </thead>
              <tbody>{visiblePublications.map((item) => {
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
                  <td>
                    {isApplication(item.application)
                      ? <ApplicationBadge application={item.application} />
                      : item.application
                        ? <Badge tone="neutral">{item.application}</Badge>
                        : null}
                  </td>
                  <td><Badge tone={item.active ? "good" : "neutral"}>{item.active ? "服务中" : "未服务"}</Badge></td>
                  <td className="text-xs text-muted-foreground">
                    {keyList === undefined ? "—"
                      : boundKeys.length === 0 ? "未绑定 Key"
                      : <span className="mono-num">
                          {boundKeys.length} 把 Key（{boundKeys.slice(0, 3).map((k) => (k.display_name?.trim() ? nameOf(k) + " " : "") + "#" + k.id).join("、")}{boundKeys.length > 3 ? "…" : ""}）
                        </span>}
                  </td>
                  <td className="text-xs text-muted-foreground">{item.message || "—"}</td>
                </tr>;
              })}</tbody>
            </table></div>
            {publicationCanCollapse && (
              <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border bg-subtle/60 px-4 py-2 text-xs text-muted-foreground">
                <Button
                  variant="quiet"
                  size="xs"
                  className="tabular-nums"
                  onClick={() => setPublicationExpanded((prev) => !prev)}
                >
                  {publicationExpanded ? (
                    <>
                      <ChevronUp size={13} />
                      收起至前 {publicationVisibleLimit} 份
                    </>
                  ) : (
                    <>
                      <ChevronDown size={13} />
                      展开其余 {publicationHiddenCount} 份配置
                    </>
                  )}
                </Button>
                <Link
                  className="button button-quiet button-xs"
                  to="/$category"
                  params={{ category: "request-profiles" }}
                >
                  前往请求配置 <ArrowUpRight size={12} />
                </Link>
              </div>
            )}
          </>
        )}
      </Panel>
    </div>
  </>;
}
