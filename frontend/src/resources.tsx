import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Activity, ArrowUpRight, ChevronRight, Plus, RotateCcw, Save, Search, Trash2 } from "lucide-react";
import { useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import {
  APIError, createResource, credentialDetailQuery, deleteResource, isRestrictableCategory,
  patchResource, proxiesQuery, resourceDetailPath, resourceDetailQuery, resourceListQuery,
  runtimeHealthQuery, setResourceState, upstreamCredentialsQuery, upstreamDetailQuery,
  type Detail, type GatewayKey, type Marks, type MutationResult, type Problem, type Profile,
  type Protocol, type ResourceCategory, type ResourceCreateBodyMap, type ResourcePatchBodyMap,
  type ResourceReferenceMap,
} from "./api";
import {
  CredentialCoverageMatrix, CredentialFields, GatewayKeyFields, ProfileFields, UpstreamFields, concreteAuthFullLabel,
  clearCatalogPreviews, credentialBindingSummary, credentialPayload, effectiveAuthentication, hasNonEmptyModelConfig, keyPayload, nameOf, newCredential, newKey,
  newProfile, newUpstream, patchCredential, patchKey, patchProfile, patchUpstream, profilePayload,
  protocols, upstreamPayload,
  withCatalogPreview, type Credential, type Item, type Upstream,
} from "./configuration";
import {
  FloatingSaveBar, ProblemModal, classifyBlockingProblem, notifyError, notifyMutation, toast,
  useProblemModal,
} from "./feedback";
import {
  CredentialRuntimePanel, RuntimeSummaryCell, UpstreamRuntimePanel, matchesRuntimeHealthFilter,
  type RuntimeHealthFilter,
} from "./runtime-visuals";
import {
  Badge, Button, Confirm, CreationActions, CredentialLayout, Empty, ErrorNotice, IdPill, Loading, MutationNotice,
  PageHeader, Panel, RefreshButton, ResourceReference, UnsavedChangesGuard, applicationLabels, revealInvalid,
} from "./ui";
import { modelResource, NewModelsPage, policyResource } from "./models-policy";
import { proxyResource } from "./proxies";

export const resourceNames: Record<ResourceCategory, { title: string; noun: string; description: string; idColumnTitle?: string }> = {
  upstreams: { title: "上游接入", noun: "上游接入", description: "按原生接口管理出站连接地址、运行限制及所属凭据。" },
  proxies: { title: "出站代理", noun: "出站代理", description: "维护可复用的 HTTP/HTTPS/SOCKS5 出站代理，供上游接入按需选用。" },
  credentials: { title: "上游凭据", noun: "凭据", description: "维护所属上游的 API 密钥、模型目录范围和标签。" },
  "request-profiles": { title: "请求配置", noun: "请求配置", description: "为网关 Key 配置可用的上游与凭据范围、调度分流、重试与超时规则。" },
  "gateway-keys": {
    title: "网关 Key",
    noun: "网关 Key",
    description: "创建客户端调用所需的网关 Key 并绑定请求配置；编号即观测中的调用方 ID。",
    idColumnTitle: "编号（调用方 ID）",
  },
  models: { title: "公开模型", noun: "公开模型", description: "维护客户端请求名、Models.dev 目录关联与上游模型匹配规则。" },
  policies: { title: "策略脚本", noun: "策略", description: "维护可挂接到请求配置、上游与凭据的 Starlark 请求/响应策略脚本。" },
};

type Editor<T> = (props: {
  value: T;
  saved?: T;
  onChange: (value: T) => void;
  error?: Error;
  fixedUpstream?: string;
  problem?: Problem;
  focusInterface?: { family: Protocol; seq: number };
  inputVersion?: number;
  onCatalogPreview: (family: Protocol, token?: string) => void;
  dirty: boolean;
  busy: boolean;
  onOpenCredentials?: () => void;
  active?: boolean;
}) => ReactNode;
export interface Resource<
  C extends ResourceCategory = ResourceCategory,
  T extends Item = Item,
  R = ResourceReferenceMap[C],
> {
  category: C;
  initial: T;
  Columns: { title: string; display: (item: T) => ReactNode }[];
  Editor: Editor<T>;
  create: (value: T) => ResourceCreateBodyMap[C];
  patch: (before: T, after: T, marks: Marks) => ResourcePatchBodyMap[C];
  getEnabled?: (item: T) => boolean | undefined;
  BeforeForm?: (props: { id: string }) => ReactNode;
  Additional?: (props: { item: T; marks: Marks; references?: R[]; reload: () => Promise<void> }) => ReactNode;
  ToolbarExtra?: () => ReactNode;
  label?: (item: T) => string;
  searchText?: (item: T) => string[];
}

function toDetail<T extends Item, R>(raw: { item: unknown; marks: Marks; references?: unknown }): Detail<T, R> {
  return {
    item: raw.item as T,
    marks: raw.marks,
    references: Array.isArray(raw.references) ? (raw.references as R[]) : undefined,
  };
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

function UpstreamEgressCell({ proxyId }: { proxyId?: string | null }) {
  const query = useQuery({
    ...proxiesQuery(),
    enabled: !!proxyId,
  });
  if (!proxyId) return <span className="text-xs text-muted-foreground">直连</span>;
  const match = query.data?.find((item) => item.id === proxyId);
  const display = match?.display_name?.trim();
  return (
    <Link className="ref-link text-xs" to="/$category/$id" params={{ category: "proxies", id: proxyId }} title={match?.url}>
      <span className="max-w-32 truncate">{display || "代理"}</span>
      <IdPill id={proxyId} />
    </Link>
  );
}

const upstreams: Resource<"upstreams", Upstream> = {
  category: "upstreams", initial: newUpstream, Editor: UpstreamEditor, create: upstreamPayload, patch: patchUpstream,
  getEnabled: (item) => item.enabled,
  searchText: (item) => [
    ...(item.labels ?? []),
    ...Object.keys(item.connections ?? {}).flatMap((key) =>
      Object.hasOwn(protocols, key) ? [key, protocols[key as Protocol]] : [key]),
  ],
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
        ? <div className="flex flex-wrap gap-1">{item.labels.map((lbl) => <span key={lbl} className="tag-chip">{lbl}</span>)}</div>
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
      ? <Badge tone="neutral" dot={false}>已解绑（保留模型配置）</Badge>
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

const credentials: Resource<"credentials", Credential> = {
  category: "credentials", initial: newCredential, Editor: CredentialFields, create: credentialPayload, patch: patchCredential,
  getEnabled: (item) => item.enabled,
  searchText: (item) => [item.material_hint ?? "", ...(item.labels ?? [])],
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
        ? <div className="flex flex-wrap gap-1">{item.labels.map((lbl) => <span key={lbl} className="tag-chip">{lbl}</span>)}</div>
        : <span className="text-muted-foreground">—</span>,
    },
    { title: "运行概况", display: (item) => <RuntimeSummaryCell kind="credential" id={item.id} upstreamId={item.upstream_id} /> },
    { title: "状态", display: (item) => <Enabled enabled={item.enabled} /> },
  ],
};
const profiles: Resource<"request-profiles", Profile> = {
  category: "request-profiles", initial: newProfile, Editor: ProfileFields, create: profilePayload, patch: patchProfile,
  Columns: [
    {
      title: "未登记模型",
      display: (item) => {
        const mode = item.native_passthrough_mode || "disabled";
        if (mode === "credential_models") return <span className="text-xs text-foreground">仅凭据名单直通</span>;
        if (mode === "any") return <Badge tone="warn" size="sm">任意模型直通</Badge>;
        return <span className="text-xs text-muted-foreground">仅公开模型</span>;
      },
    },
    {
      title: "模型列表",
      display: (item) => {
        const mode = item.routing?.model_list_mode || "public_and_passthrough_models";
        if (mode === "disabled") return <span className="text-xs text-muted-foreground">已关闭（404）</span>;
        if (mode === "public_only") return <span className="text-xs text-muted-foreground">仅公开模型</span>;
        return <span className="text-xs text-foreground">公开 + 直通名单</span>;
      },
    },
  ],
};
const keys: Resource<"gateway-keys", GatewayKey> = {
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
  const query = useQuery(upstreamDetailQuery(upstreamId));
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
    ...upstreamCredentialsQuery(value.id),
    enabled: !!value.id,
  });
  return <>
    {query.error && <ErrorNotice error={query.error} message="暂时无法核实所属凭据。" reload={() => void query.refetch()} />}
    <UpstreamFields value={value} onChange={onChange} problem={problem} interfaceCredentials={value.id && !query.error ? (family) =>
      <InterfaceCredentials family={family} upstream={value} items={query.data} onOpenCredentials={onOpenCredentials} /> : undefined} />
  </>;
}

function CredentialDetail({ id }: { id: string }) {
  const query = useQuery(credentialDetailQuery(id));
  const upstreamQuery = useQuery({
    ...upstreamDetailQuery(query.data?.item.upstream_id ?? ""),
    enabled: !!query.data?.item.upstream_id,
  });
  if (!query.data) return query.error ? <ErrorNotice error={query.error} reload={() => void query.refetch()} /> : <Loading />;
  const item = query.data.item;
  const upstreamLabel = upstreamQuery.data?.item ? nameOf(upstreamQuery.data.item) + "（#" + item.upstream_id + "）" : "所属上游 #" + item.upstream_id;
  return <>
    <PageHeader title="凭据与模型" parent={<Link to="/$category/$id"
      params={{ category: "upstreams", id: item.upstream_id }}>{upstreamLabel}</Link>} />
    <CredentialWorkspace upstreamId={item.upstream_id} initial={item} />
  </>;
}

function CredentialWorkspace({ upstreamId, initial, active: workspaceActive = true }: { upstreamId: string; initial?: Credential; active?: boolean }) {
  const query = useQuery(upstreamCredentialsQuery(upstreamId));
  const upstreamQuery = useQuery(upstreamDetailQuery(upstreamId));
  const upstream = upstreamQuery.data?.item;
  const items: Credential[] = query.data ?? (initial ? [initial] : []);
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
          <span className={summary.issueCount > 0 ? (summary.incompatibleMaterialCount > 0 ? "text-danger" : "text-warn") : undefined}>
            {summary.text}
          </span>
          <br />
          <span className="mono-num">#{item.id}</span> · {item.enabled ? "启用" : "停用"}
          {item.material_hint && <> · <code className="text-[11px]">{item.material_hint}</code></>}
          {entry?.dirty && <span className="text-warn"> · 未保存</span>}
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
        <h3>使用此接口的凭据</h3>
        <p className="text-xs text-muted-foreground">查看所属上游下已绑定此接口的凭据与生效认证方式。</p>
      </div>
      {onOpenCredentials && (
        <Button variant="quiet" size="sm" onClick={onOpenCredentials}>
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
          <ul className="grid gap-2">
            {bound.map((item) => {
              const res = effectiveAuthentication(upstream, item, family);
              const access = item.model_access?.[family];
              const authNode = res.resolved
                ? (res.inherited
                  ? <span className="text-xs text-good">继承默认（{res.label}）</span>
                  : <span className="text-xs font-medium text-foreground">单独覆盖（{res.label}）</span>)
                : res.issue === "missing_upstream_default"
                  ? <Badge tone="warn" size="sm">继承（缺默认认证）</Badge>
                  : res.issue === "invalid_bearer_material"
                    ? <Badge tone="danger" size="sm">密钥与 Bearer 不兼容</Badge>
                    : res.issue === "missing_upstream_connection"
                      ? <Badge tone="warn" size="sm">上游未配接口</Badge>
                      : <Badge tone="warn" size="sm">认证待补全</Badge>;
              return <li key={item.id} className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                <Link className="font-medium break-all" to="/$category/$id" params={{ category: "credentials", id: item.id }}
                  hash={"interface-" + family}>{nameOf(item)}</Link>
                <IdPill id={item.id} />
                {item.enabled === false && <Badge tone="neutral" size="sm">停用</Badge>}
                <span className="text-muted-foreground/60" aria-hidden>·</span>
                {authNode}
                <span className="text-muted-foreground/60" aria-hidden>·</span>
                <span className="text-muted-foreground">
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
            <span className="text-xs font-medium text-muted-foreground">已解绑（保留已配模型）</span>
            <ul className="grid gap-1.5 opacity-85">
              {dormant.map((item) => (
                <li key={item.id} className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                  <Link className="font-medium text-muted-foreground break-all hover:text-foreground" to="/$category/$id"
                    params={{ category: "credentials", id: item.id }} hash={"interface-" + family}>{nameOf(item)}</Link>
                  <IdPill id={item.id} />
                  {item.enabled === false && <span className="text-muted-foreground">· 停用</span>}
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
    )}
  </div>;
}

function ResourceView<C extends ResourceCategory, T extends Item, R = ResourceReferenceMap[C]>({ resource, id }: {
  resource: Resource<C, T, R>;
  id?: string;
}) {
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

const runtimeFilterOptions: { key: RuntimeHealthFilter; label: string }[] = [
  { key: "all", label: "全部" },
  { key: "unhealthy", label: "异常" },
  { key: "cooling", label: "冷却中" },
  { key: "active", label: "近期活跃" },
  { key: "idle", label: "空闲" },
];

function ResourceList<C extends ResourceCategory, T extends Item, R = ResourceReferenceMap[C]>({ resource }: {
  resource: Resource<C, T, R>;
}) {
  const category = resource.category;
  const names = resourceNames[category];
  const isRuntimeCategory = category === "upstreams" || category === "credentials";
  const [autoRefresh, setAutoRefresh] = useState(false);
  const [healthFilter, setHealthFilter] = useState<RuntimeHealthFilter>("all");
  const [filter, setFilter] = useState("");

  const query = useQuery(resourceListQuery(category));
  const listItems = query.data as unknown as T[] | undefined;
  const runtimeQuery = useQuery({
    ...runtimeHealthQuery({ includeBuckets: true }),
    enabled: isRuntimeCategory,
    refetchInterval: isRuntimeCategory && autoRefresh ? 15_000 : false,
  });

  const runtimeMap = useMemo(() => {
    const map = new Map<string, (typeof runtimeQuery.data extends undefined ? never : NonNullable<typeof runtimeQuery.data>["upstreams"][number] | NonNullable<typeof runtimeQuery.data>["credentials"][number])>();
    if (!isRuntimeCategory || !runtimeQuery.data) return map;
    if (category === "upstreams") {
      for (const u of runtimeQuery.data.upstreams) map.set(u.upstream_id, u);
    } else {
      for (const c of runtimeQuery.data.credentials) map.set(c.credential_id, c);
    }
    return map;
  }, [isRuntimeCategory, category, runtimeQuery.data]);

  const needle = filter.trim().toLocaleLowerCase();
  const label = resource.label ?? nameOf;
  const textMatchedItems = useMemo(
    () =>
      listItems?.filter((item) =>
        [item.id, label(item), ...(resource.searchText?.(item) ?? [])].some((value) =>
          value.toLocaleLowerCase().includes(needle),
        ),
      ),
    [listItems, label, resource, needle],
  );

  const healthCounts = useMemo(() => {
    const counts: Record<RuntimeHealthFilter, number> = {
      all: textMatchedItems?.length ?? 0,
      unhealthy: 0,
      cooling: 0,
      active: 0,
      idle: 0,
    };
    if (!isRuntimeCategory || !textMatchedItems) return counts;
    for (const item of textMatchedItems) {
      const rt = runtimeMap.get(item.id);
      if (matchesRuntimeHealthFilter(rt, "unhealthy")) counts.unhealthy++;
      if (matchesRuntimeHealthFilter(rt, "cooling")) counts.cooling++;
      if (matchesRuntimeHealthFilter(rt, "active")) counts.active++;
      if (matchesRuntimeHealthFilter(rt, "idle")) counts.idle++;
    }
    return counts;
  }, [isRuntimeCategory, textMatchedItems, runtimeMap]);

  const items = useMemo(() => {
    if (!textMatchedItems) return undefined;
    if (!isRuntimeCategory || healthFilter === "all") return textMatchedItems;
    return textMatchedItems.filter((item) => matchesRuntimeHealthFilter(runtimeMap.get(item.id), healthFilter));
  }, [textMatchedItems, isRuntimeCategory, healthFilter, runtimeMap]);

  const hasFilterActive = Boolean(needle || (isRuntimeCategory && healthFilter !== "all"));

  function handleRefresh() {
    void query.refetch();
    if (isRuntimeCategory) {
      void runtimeQuery.refetch();
    }
  }

  return <>
    <PageHeader title={names.title} description={names.description} actions={<>
      {isRuntimeCategory && <UpstreamCredentialSwitcher active={category} />}
      {isRuntimeCategory && (
        <Button
          variant="outline"
          aria-pressed={autoRefresh}
          title={autoRefresh ? "每 15 秒自动刷新运行态，点击暂停" : "开启后每 15 秒自动刷新运行态"}
          onClick={() => setAutoRefresh((prev) => !prev)}
        >
          {autoRefresh ? <span className="live-dot" aria-hidden /> : <Activity size={14} />}
          {autoRefresh ? "自动刷新 15 秒" : "自动刷新"}
        </Button>
      )}
      <RefreshButton busy={query.isFetching || (isRuntimeCategory && runtimeQuery.isFetching)} onClick={handleRefresh} />
      <Link className="button button-default" to="/$category/$id" params={{ category, id: "new" }}><Plus size={15} />新建{names.noun}</Link>
    </>} />
    <Panel>
      <div className="table-toolbar">
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-2.5">
          <label className="table-search">
            <Search size={15} />
            <input
              aria-label={isRuntimeCategory ? "按名称、编号、标签或接口筛选" : "按名称或编号筛选"}
              placeholder={category === "upstreams" ? "按名称、编号、标签或接口筛选…" : "按名称或编号筛选…"}
              value={filter}
              onChange={(event) => setFilter(event.target.value)}
            />
          </label>
          {isRuntimeCategory && (
            <div className="runtime-filter-group" role="group" aria-label="按运行健康状态筛选">
              {runtimeFilterOptions.map((opt) => {
                const count = healthCounts[opt.key];
                const active = healthFilter === opt.key;
                const dotTone = !active && count > 0
                  ? opt.key === "unhealthy"
                    ? "text-danger"
                    : opt.key === "cooling"
                      ? "text-warn"
                      : opt.key === "active"
                        ? "text-good"
                        : undefined
                  : undefined;
                return (
                  <button
                    key={opt.key}
                    type="button"
                    className="runtime-filter-pill"
                    data-active={active}
                    aria-pressed={active}
                    onClick={() => setHealthFilter(opt.key)}
                  >
                    {dotTone && (
                      <span
                        aria-hidden
                        className={"badge-dot " + dotTone}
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
          )}
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-3">
          {resource.ToolbarExtra && <resource.ToolbarExtra />}
          <span className="mono-num shrink-0">{query.data ? "共 " + (items?.length ?? 0) + " 项" : ""}</span>
        </div>
      </div>
      {query.isLoading && <Loading />}
      {query.error && <div className="p-4"><ErrorNotice error={query.error} reload={() => void query.refetch()} /></div>}
      {items?.length === 0 && <Empty>
        {hasFilterActive ? (
          <div className="flex flex-wrap items-center justify-center gap-2">
            <span>没有匹配的{names.noun}</span>
            <Button
              variant="outline"
              size="xs"
              onClick={() => { setFilter(""); setHealthFilter("all"); }}
            >
              重置筛选
            </Button>
          </div>
        ) : ("暂无" + names.noun + "，点击右上角「新建" + names.noun + "」开始配置。")}
      </Empty>}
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

function ResourceDetail<C extends ResourceCategory, T extends Item, R = ResourceReferenceMap[C]>({
  resource, id, embeddedCredential = false, active = true, focusInterface, onDraftChange,
}: {
  resource: Resource<C, T, R>; id: string; embeddedCredential?: boolean; active?: boolean;
  focusInterface?: { family: Protocol; seq: number };
  onDraftChange?: (draft: T, dirty: boolean) => void;
}) {
  const client = useQueryClient();
  const detailPath = resourceDetailPath(resource.category, id);
  const [deleted, setDeleted] = useState(false);
  const deletedRef = useRef(false);
  const query = useQuery({
    ...resourceDetailQuery(resource.category, id),
    enabled: !deleted,
  });
  useEffect(() => () => {
    if (deletedRef.current) {
      client.removeQueries({ queryKey: ["resources", detailPath], exact: true });
    }
  }, [client, detailPath]);
  if (query.isLoading && !deleted) return <Loading />;
  if (!query.data) return !deleted && query.error ? <ErrorNotice error={query.error} reload={() => void query.refetch()} /> : null;
  const detail = toDetail<T, R>(query.data);
  async function reload(): Promise<Detail<T, R> | undefined> {
    const current = await query.refetch();
    if (!current.isSuccess) throw current.error;
    if (resource.category === "credentials") {
      const catalogs = { queryKey: ["resources", detailPath + "/catalog-models"] };
      const owner = (current.data?.item as Credential | undefined)?.upstream_id;
      await client.cancelQueries(catalogs);
      await Promise.all([
        client.invalidateQueries(catalogs),
        owner && client.invalidateQueries({ queryKey: upstreamDetailQuery(owner).queryKey }),
      ]);
    }
    return current.data ? toDetail<T, R>(current.data) : undefined;
  }
  return <>
    {!deleted && query.error && <div className="mb-4"><ErrorNotice error={query.error} reload={() => void query.refetch()} /></div>}
    <ResourceForm resource={resource} original={detail.item} marks={detail.marks}
      references={detail.references} reload={reload} embeddedCredential={embeddedCredential}
      active={active} focusInterface={focusInterface} onDraftChange={onDraftChange}
      onDeleted={() => { deletedRef.current = true; setDeleted(true); }} />
  </>;
}

function ResourceForm<C extends ResourceCategory, T extends Item, R = ResourceReferenceMap[C]>({
  resource, original, marks, references, reload, fixedUpstream, embeddedCredential = false, active = true, focusInterface, onDraftChange, onDeleted,
}: {
  resource: Resource<C, T, R>;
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
  const [discardVersion, setDiscardVersion] = useState(0);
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
  const detailPath = id ? resourceDetailPath(category, id) : undefined;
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

  function installCurrent(current: Detail<T, R>, discardDraft: boolean) {
    setBaseline({ item: current.item, marks: current.marks, references: current.references });
    setDraft(current.item);
    setObserved(undefined);
    if (discardDraft) setDiscardVersion((version) => version + 1);
    if (!credential || discardDraft) setInputVersion((version) => version + 1);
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
        installCurrent(current, discardDraft);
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

  async function save() {
    if (!maySubmit || reading || (id && !dirty)) return;
    let patchBody: ResourcePatchBodyMap[C] | undefined;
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
    await operation.run(
      async () => {
        if (!id) return createResource(category, resource.create(draft));
        return patchResource(category, id, patchBody!);
      },
      async (result) => {
        if (id) {
          notifyMutation(result, {
            title: credential ? "已保存凭据" : "已保存" + names.noun,
            dedupeKey: `save-${category}-${id}`,
          });
          if (credential) {
            // The write is confirmed even if reading the new baseline fails.
            setDraft(clearCatalogPreviews);
            setInputVersion((version) => version + 1);
            // An initial GET without cached data can otherwise be reused by invalidateQueries.
            await client.cancelQueries({ queryKey: ["resources", detailPath + "/catalog-models"] });
            try {
              await updateBaseline(false);
            } finally {
              await refreshResources(client, detailPath);
            }
            return;
          }
          await updateBaseline(false);
        }
        await refreshResources(client);
      },
      (err, meta) => {
        if (credential && err instanceof APIError && err.problem.code === "commit_unknown") {
          setDraft(clearCatalogPreviews);
          setInputVersion((version) => version + 1);
        }
        handleOperationError(err, meta, id ? "保存失败" : "创建" + names.noun + "失败");
      },
    );
  }

  async function updateBaseline(keepDraft: boolean) {
    if (credential) {
      // Don't reuse a detail request started before this write.
      await client.cancelQueries({ queryKey: ["resources", detailPath], exact: true });
    }
    const current = toDetail<T, R>(await client.fetchQuery(resourceDetailQuery(category, id)));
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
      if (!credential || keepDraft) setInputVersion((version) => version + 1);
      setObserved(undefined);
    }
  }

  function setEnabled(value: boolean, abort = false) {
    if (!isRestrictableCategory(category)) return;
    void operation.run(
      () => {
        const mark = baseline.marks?.enabled;
        if (typeof mark !== "string") {
          return Promise.reject(new APIError(0, { code: "edit_baseline", message: "此字段缺少当前编辑标记。请重新读取该对象。" }));
        }
        return setResourceState(category, id, { enabled: value, abort, baseline: mark });
      },
      async (result) => {
        notifyMutation(result, {
          title: value ? "已启用" + names.noun : abort ? "已停用并中止" + names.noun : "已停用" + names.noun,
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
  const pendingCatalogs = credential ? Object.keys((draft as Item & Pick<Credential, "catalog_previews">).catalog_previews ?? {}) : [];
  const saveAppLabel = saveResult ? applicationLabels[saveResult.application] : "";
  const saveStatus = operation.busy ? "正在提交…"
    : problem?.code === "commit_unknown" ? "无法确认是否保存成功，请刷新核实"
    : saveResult && operation.error ? ["已保存", saveAppLabel, "当前配置读取失败"].filter(Boolean).join(" · ")
    : saveResult ? ["已保存", saveAppLabel, dirty ? "有未保存修改" : ""].filter(Boolean).join(" · ")
    : problem?.code === "edit_baseline" ? "配置已被更新"
    : operation.error ? (showInlineError ? "操作未完成，请查看下方错误" : "操作未完成，请查看提示")
    : dirty ? "有未保存修改" : id ? "已保存" : "填写密钥与模型配置";

  const headerTitle = id
    ? <span className="inline-flex flex-wrap items-center gap-2.5">
        <span>{(resource.label ?? nameOf)(baseline.item)}</span>
        <IdPill id={id} />
        {enabled !== undefined && <Enabled enabled={enabled} />}
      </span>
    : "新建" + names.noun;

  const headerDescription = id
    ? (category === "gateway-keys" ? "编号 #" + id + " 可在「统计分析」与「明细观测」中按此网关 Key 筛选。" : names.description)
    : names.description;

  return <>
    {!embeddedCredential && <UnsavedChangesGuard dirty={dirty && !deleted && !createdId} />}
    {!embeddedCredential && <PageHeader
      title={headerTitle}
      description={headerDescription}
      parent={owningUpstream ? <Link to="/$category/$id" params={{ category: "upstreams", id: owningUpstream }}>所属上游 #{owningUpstream}</Link>
        : <Link to="/$category" params={{ category }}>{names.title}</Link>}
      actions={id && !deleted && <>
        {dirty && <Badge tone="warn">有未保存修改</Badge>}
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
          <p role="status" className="text-xs text-muted-foreground">
            {saveStatus}
            {pendingCatalogs.length > 0 && !operation.busy && !operation.blocked && ` · 将采用 ${pendingCatalogs.length} 份目录预览`}
          </p>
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
          <strong>已读取服务端最新配置，当前页面仍保留您的未保存修改</strong>
          <p>如需采用服务端最新内容，请确认放弃本地未保存修改。</p>
          <div className="mt-2.5">
            <Confirm label="放弃修改并载入最新配置" title="放弃当前未保存修改" confirmLabel="放弃并载入"
              description="当前表单中的未保存修改将被丢弃，并替换为服务端最新保存的配置。" dangerous={false} onConfirm={() => installCurrent(observed, true)} />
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
        const form = <form id={formID} className={credential ? undefined : "form"}
          noValidate={validateHidden} onSubmit={(event) => {
            event.preventDefault();
            if (document.activeElement instanceof HTMLElement && document.activeElement.dataset.tagInput === "true") return;
            if (validateHidden && revealInvalid(event.currentTarget)) return;
            void save();
          }}>
          <fieldset disabled={operation.busy || reading} className="resource-fields">
            <resource.Editor key={credential && id ? id + "-" + discardVersion : inputVersion}
              value={draft} saved={credential && id ? original : baseline.item} onChange={setDraft}
              error={operation.error} fixedUpstream={fixedUpstream} problem={problem}
              focusInterface={focusInterface}
              inputVersion={inputVersion}
              busy={operation.busy || reading}
              dirty={dirty}
              onCatalogPreview={(family, token) => {
                setDraft((current) => withCatalogPreview(current, family, token));
                if (token && problem?.field === "catalog_previews." + family) operation.clearError();
              }}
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
      {id && !deleted && <Panel title={resource.getEnabled ? "日常启停与危险操作" : "危险操作"}>
        <div className="lifecycle-bar">
          {resource.getEnabled ? <div className="lifecycle-group">
            <span className="text-xs font-semibold">日常启停：</span>
            <Enabled enabled={enabled} />
            {enabled !== true && <Button variant="outline" disabled={!maySubmit} onClick={() => setEnabled(true)}>启用</Button>}
            {enabled !== false && <Confirm
              dangerous={false}
              label="停用"
              title={"停用" + names.noun}
              confirmLabel="确认停用"
              description="停用后不再接收新请求，不影响进行中的请求；后续可随时重新启用。"
              disabled={!maySubmit}
              onConfirm={() => setEnabled(false)}
            />}
            {category === "credentials" && <Link className="button button-outline" to="/$category/$id" params={{ category: "replace-credential", id }}>新建凭据并替换引用</Link>}
          </div> : <p className="text-xs text-muted-foreground">删除后无法恢复；若仍被其他配置引用，系统会阻止删除并列出关联项。</p>}
          <div className="danger-group">
            {resource.getEnabled && enabled !== false && <Confirm
              dangerous
              label="停用并强中止"
              title={"停用并强中止" + names.noun}
              confirmLabel="停用并中止"
              description="立即停用并中止当前进行中的请求，正在生成的回复会被立即中断报错。"
              disabled={!maySubmit}
              onConfirm={() => setEnabled(false, true)}
            />}
            <Confirm
              dangerous
              label={<><Trash2 size={14} />删除{names.noun}</>}
              title={"永久删除" + names.noun}
              confirmLabel="永久删除"
              description="删除后无法恢复；若仍被其他配置引用，系统会阻止删除并列出关联项。"
              disabled={!maySubmit}
              onConfirm={() => void operation.run(
                () => deleteResource(category, id),
                async () => {
                  setDeleted(true);
                  onDeleted?.();
                  toast.success("已删除" + names.noun, { dedupeKey: `delete-${category}-${id}` });
                  await refreshResources(client, detailPath);
                },
                (err, meta) => handleOperationError(err, meta, "删除" + names.noun + "失败"),
              )}
            />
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
