import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronRight, Eye, EyeOff, Plus, Save, Search, Trash2 } from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { APIError, api, detailQuery, listQuery, type Detail, type Marks, type MutationResult } from "./api";
import {
  CredentialFields, GatewayKeyFields, ProfileFields, UpstreamFields, credentialAuthenticationCount, credentialPayload,
  keyPayload, nameOf, newCredential, newKey, newProfile, newUpstream, patchCredential, patchKey,
  patchProfile, patchUpstream, profilePayload, protocols, upstreamPayload,
  type Credential, type Item, type Protocol, type Upstream,
} from "./configuration";
import { Badge, Button, Confirm, CredentialLayout, Empty, ErrorNotice, Loading, MutationNotice, PageHeader, Panel, RefreshButton, SecretValue, applicationLabels, revealInvalid } from "./ui";
import { modelResource, policyResource } from "./models-policy";

export type ResourceCategory = "upstreams" | "credentials" | "request-profiles" | "gateway-keys" | "models" | "policies";
export const resourceNames: Record<ResourceCategory, { title: string; noun: string; description: string }> = {
  upstreams: { title: "上游接入", noun: "上游接入", description: "按原生接口管理出站连接及所属凭据。" },
  credentials: { title: "上游凭据", noun: "凭据", description: "维护所属上游的认证材料、使用范围和标签。" },
  "request-profiles": { title: "请求配置", noun: "请求配置", description: "为调用方设定上游与凭据的准入范围。" },
  "gateway-keys": { title: "网关 Key", noun: "网关 Key", description: "为调用方发放 Key 并绑定独立的请求配置。" },
  models: { title: "模型映射", noun: "公开模型", description: "维护客户端请求名、目录关联和实际 model 匹配规则。" },
  policies: { title: "策略源码", noun: "策略", description: "维护可挂接到请求配置、上游与凭据的 Starlark 源码。" },
};

type Editor<T> = (props: { value: T; saved?: T; onChange: (value: T) => void; error?: Error; fixedUpstream?: string; problem?: { field?: string } }) => ReactNode;
export interface Resource<T extends Item> {
  category: ResourceCategory;
  initial: T;
  Columns: { title: string; display: (item: T) => ReactNode }[];
  Editor: Editor<T>;
  create: (value: T) => unknown;
  patch: (before: T, after: T, marks: Marks) => object;
  getEnabled?: (item: T) => boolean | undefined;
  secret?: boolean;
  canDelete?: boolean;
  Additional?: (props: { item: T; marks: Marks; reload: () => Promise<void> }) => ReactNode;
  label?: (item: T) => string;
}

export function useOperation<T>() {
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<Error>();
  const [data, setData] = useState<T>();
  const [cannotRead, setCannotRead] = useState(false);
  const running = useRef(false);
  async function run(action: () => Promise<T>, onSuccess?: (value: T) => Promise<void> | void) {
    if (running.current) return;
    running.current = true;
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
        setError(new Error("操作已获确认，当前状态重新读取失败。", { cause: refreshError }));
        setCannotRead(true);
      }
    } catch (error) {
      setError(error instanceof Error ? error : new Error(String(error)));
      if (error instanceof APIError && error.status === 401) {
        await queryClient.invalidateQueries({ queryKey: ["session"] });
      }
    } finally {
      running.current = false;
      setBusy(false);
    }
  }
  const blocked = cannotRead || error instanceof APIError && ["commit_unknown", "edit_baseline"].includes(error.problem.code);
  return { busy, error, data, run, blocked, clearError: () => { setError(undefined); setCannotRead(false); }, clearData: () => setData(undefined) };
}

export async function refreshResources(client: ReturnType<typeof useQueryClient>) {
  await Promise.all([
    client.invalidateQueries({ queryKey: ["resources"] }),
    client.invalidateQueries({ queryKey: ["status"] }),
    client.invalidateQueries({ queryKey: ["publication"] }),
  ]);
}

function Enabled({ enabled }: { enabled?: boolean }) {
  if (enabled === undefined) return <span className="text-muted-foreground">未知</span>;
  return <Badge tone={enabled ? "good" : "neutral"}>{enabled ? "启用" : "停用"}</Badge>;
}

const upstreams: Resource<typeof newUpstream> = {
  category: "upstreams", initial: newUpstream, Editor: UpstreamEditor, create: upstreamPayload, patch: patchUpstream,
  getEnabled: (item) => item.enabled,
  Columns: [
    { title: "原生接口", display: (item) => Object.keys(item.connections ?? {}).map((key) => protocols[key as keyof typeof protocols]).join(" · ") || "—" },
    { title: "标签", display: (item) => item.labels?.join(" · ") || "—" },
    { title: "状态", display: (item) => <Enabled enabled={item.enabled} /> },
  ],
};
const credentials: Resource<typeof newCredential> = {
  category: "credentials", initial: newCredential, Editor: CredentialFields, create: credentialPayload, patch: patchCredential,
  getEnabled: (item) => item.enabled, secret: true,
  Columns: [
    { title: "所属上游", display: (item) => <Link to="/$category/$id" params={{ category: "upstreams", id: item.upstream_id }}>#{item.upstream_id}</Link> },
    { title: "标签", display: (item) => item.labels?.join(" · ") || "—" },
    { title: "状态", display: (item) => <Enabled enabled={item.enabled} /> },
  ],
};
const profiles: Resource<typeof newProfile> = {
  category: "request-profiles", initial: newProfile, Editor: ProfileFields, create: profilePayload, patch: patchProfile,
  Columns: [{ title: "未登记 model", display: (item) => item.allow_native_passthrough ? "允许原生直通" : "禁止直通" }],
};
const keys: Resource<typeof newKey> = {
  category: "gateway-keys", initial: newKey, Editor: GatewayKeyFields, create: keyPayload, patch: patchKey,
  getEnabled: (item) => item.enabled, secret: true,
  Columns: [
    { title: "请求配置", display: (item) => <Link to="/$category/$id" params={{ category: "request-profiles", id: item.request_profile_id }}>#{item.request_profile_id}</Link> },
    { title: "状态", display: (item) => <Enabled enabled={item.enabled} /> },
  ],
};

export function ResourcePage({ category, id }: { category: ResourceCategory; id?: string }) {
  switch (category) {
    case "upstreams": return <ResourceView key={category} resource={upstreams} id={id} />;
    case "credentials": return id && id !== "new" ? <CredentialDetail key={id} id={id} />
      : <ResourceView key={category} resource={credentials} id={id} />;
    case "request-profiles": return <ResourceView key={category} resource={profiles} id={id} />;
    case "gateway-keys": return <ResourceView key={category} resource={keys} id={id} />;
    case "models": return <ResourceView key={category} resource={modelResource} id={id} />;
    case "policies": return <ResourceView key={category} resource={policyResource} id={id} />;
  }
}

export function NewUpstreamCredentialPage({ upstreamId }: { upstreamId: string }) {
  const query = useQuery(detailQuery("/upstreams/" + encodeURIComponent(upstreamId)));
  if (query.isLoading) return <Loading />;
  if (query.error) return <ErrorNotice error={query.error} reload={() => void query.refetch()} />;
  if (!query.data) return null;
  return <ResourceForm key={upstreamId} resource={credentials}
    original={{ ...newCredential, upstream_id: upstreamId }} fixedUpstream={upstreamId} />;
}

function UpstreamEditor({ value, onChange }: { value: Upstream; onChange: (value: Upstream) => void }) {
  const query = useQuery({
    ...listQuery<Credential>("/upstreams/" + encodeURIComponent(value.id) + "/credentials"),
    enabled: !!value.id,
  });
  return <>
    {query.error && <ErrorNotice error={query.error} message="暂时无法核实所属凭据。" reload={() => void query.refetch()} />}
    <UpstreamFields value={value} onChange={onChange} interfaceCredentials={value.id && !query.error ? (family) =>
      <InterfaceCredentials family={family} items={query.data} /> : undefined} />
  </>;
}

function CredentialDetail({ id }: { id: string }) {
  const query = useQuery(detailQuery<Credential>("/credentials/" + encodeURIComponent(id)));
  if (!query.data) return query.error ? <ErrorNotice error={query.error} reload={() => void query.refetch()} /> : <Loading />;
  const item = query.data.item;
  return <>
    <PageHeader title="凭据与模型" parent={<Link to="/$category/$id"
      params={{ category: "upstreams", id: item.upstream_id }}>所属上游 #{item.upstream_id}</Link>} />
    <CredentialWorkspace upstreamId={item.upstream_id} initial={item} />
  </>;
}

function CredentialWorkspace({ upstreamId, initial }: { upstreamId: string; initial?: Credential }) {
  const query = useQuery(listQuery<Credential>("/upstreams/" + encodeURIComponent(upstreamId) + "/credentials"));
  const items = query.data ?? (initial ? [initial] : []);
  const [selection, setSelection] = useState(initial?.id);
  const [opened, setOpened] = useState<string[]>(initial ? [initial.id] : []);
  const [summaries, setSummaries] = useState<Record<string, { authenticationCount: number; dirty: boolean }>>({});
  const active = items.some((item) => item.id === selection) ? selection : items[0]?.id;
  const activeItems = new Set([...opened, ...(active ? [active] : [])]);
  function select(key: string) {
    setOpened((ids) => [...new Set([...ids, ...(active ? [active] : []), key])]);
    setSelection(key);
  }

  return <CredentialLayout items={items.map((item) => ({
    key: item.id, title: nameOf(item),
    detail: <>{summaries[item.id]?.authenticationCount ?? credentialAuthenticationCount(item)} 个接口已配置认证
      <br />#{item.id} · {item.enabled === true ? "启用" : item.enabled === false ? "停用" : "状态未知"}
      {summaries[item.id]?.dirty && " · 未保存"}</>,
  }))} active={active} onSelect={select}
    actions={<Link className="button button-outline" to="/upstreams/$upstreamId/credentials/new"
      params={{ upstreamId }}><Plus size={15} />新增</Link>}>
    {query.isLoading && !initial && <Loading />}
    {query.error && <ErrorNotice error={query.error} message="暂时无法核实所属凭据。" reload={() => void query.refetch()} />}
    {query.isSuccess && items.length === 0 && <Empty>暂无所属凭据。</Empty>}
    {[...activeItems].map((id) => <section key={id} className="credential-card" hidden={id !== active}>
      <ResourceDetail resource={credentials} id={id} embeddedCredential onDraftChange={(draft, dirty) => {
        const authenticationCount = credentialAuthenticationCount(draft);
        setSummaries((current) => current[id]?.authenticationCount === authenticationCount && current[id]?.dirty === dirty
          ? current : { ...current, [id]: { authenticationCount, dirty } });
      }} />
    </section>)}
  </CredentialLayout>;
}

function InterfaceCredentials({ family, items }: { family: Protocol; items?: Credential[] }) {
  const applicable = items?.filter((item) => !!item.authentication?.[family] || !!item.model_access?.[family]);
  return <div className="interface-credentials">
    <h3>接口凭据</h3>
    {applicable === undefined ? <p role="status">正在读取所属凭据…</p> : applicable.length === 0
      ? <p className="text-sm text-muted-foreground">暂无为此接口配置认证或模型名单的凭据。</p>
      : <CredentialLinks items={applicable} family={family} />}
  </div>;
}

function CredentialLinks({ items, family }: { items: Credential[]; family?: Protocol }) {
  if (!items.length) return null;
  return <ul className="interface-credential-list grid gap-2">
    {items.map((item) => {
      const auth = family ? item.authentication?.[family] : undefined;
      const access = family ? item.model_access?.[family] : undefined;
      return <li key={item.id} className="flex flex-wrap items-center gap-2">
        <Link className="font-medium break-all" to="/$category/$id" params={{ category: "credentials", id: item.id }}
          hash={family ? "interface-" + family : undefined}>{nameOf(item)}</Link>
        <span className="text-xs text-muted-foreground">#{item.id}</span>
        <Enabled enabled={item.enabled} />
        {family && <span className="text-xs text-muted-foreground">
          {auth?.mode === "header" ? auth.header_name || "自定义 Header" : auth?.mode === "bearer" ? "Bearer" : "缺少认证方式"}
          {" · "}
          {access ? "已配置模型名单" : "暂无模型名单"}
        </span>}
      </li>;
    })}
  </ul>;
}

function ResourceView<T extends Item>({ resource, id }: { resource: Resource<T>; id?: string }) {
  if (!id) return <ResourceList resource={resource} />;
  if (id === "new") {
    return <ResourceForm key={id} resource={resource} original={resource.initial} />;
  }
  return <ResourceDetail key={id} resource={resource} id={id} />;
}

function ResourceList<T extends Item>({ resource }: { resource: Resource<T> }) {
  const category = resource.category;
  const names = resourceNames[category];
  const query = useQuery(listQuery<T>("/" + category));
  const [filter, setFilter] = useState("");
  const needle = filter.trim().toLocaleLowerCase();
  const label = resource.label ?? nameOf;
  const items = query.data?.filter((item) => [item.id, label(item)].some((value) => value.toLocaleLowerCase().includes(needle)));
  return <>
    <PageHeader title={names.title} description={names.description} actions={<>
      <RefreshButton busy={query.isFetching} onClick={() => void query.refetch()} />
      {category === "upstreams" && <Link className="button button-quiet" to="/$category" params={{ category: "credentials" }}>全部上游凭据</Link>}
      <Link className="button button-default" to="/$category/$id" params={{ category, id: "new" }}><Plus size={16} />新建{names.noun}</Link>
    </>} />
    <Panel>
      <div className="table-toolbar">
        <label className="table-search"><Search size={16} /><input aria-label="按名称或编号筛选" placeholder="按名称或编号筛选" value={filter} onChange={(event) => setFilter(event.target.value)} /></label>
        <span>{query.data ? items?.length + " 项" : ""}</span>
      </div>
      {query.isLoading && <Loading />}
      {query.error && <div className="p-4"><ErrorNotice error={query.error} reload={() => void query.refetch()} /></div>}
      {items?.length === 0 && <Empty>{needle ? "没有匹配的结果" : "暂无" + names.noun}</Empty>}
      {!!items?.length && <div className="table-scroll">
        <table className="data-table">
          <thead><tr><th scope="col">名称</th><th scope="col">编号</th>{resource.Columns.map(({ title }) => <th key={title} scope="col">{title}</th>)}<th scope="col"><span className="sr-only">打开</span></th></tr></thead>
          <tbody>{items.map((item) => <tr key={item.id}>
            <td><Link className="font-medium" to="/$category/$id" params={{ category, id: item.id }}>{label(item)}</Link></td>
            <td className="table-id">{item.id}</td>
            {resource.Columns.map(({ title, display }) => <td key={title}>{display(item)}</td>)}
            <td><Link className="button button-quiet" to="/$category/$id" params={{ category, id: item.id }} aria-label={"编辑 " + label(item)}><ChevronRight size={17} /></Link></td>
          </tr>)}</tbody>
        </table>
      </div>}
    </Panel>
  </>;
}

function ResourceDetail<T extends Item>({ resource, id, embeddedCredential = false, onDraftChange }: {
  resource: Resource<T>; id: string; embeddedCredential?: boolean; onDraftChange?: (draft: T, dirty: boolean) => void;
}) {
  const query = useQuery(detailQuery<T>("/" + resource.category + "/" + encodeURIComponent(id)));
  const [formVersion, setFormVersion] = useState(0);
  if (query.isLoading) return <Loading />;
  if (!query.data) return query.error && <ErrorNotice error={query.error} reload={() => void query.refetch()} />;
  async function reload() {
    const current = await query.refetch();
    if (current.isSuccess) {
      if (!embeddedCredential && resource.category !== "upstreams") setFormVersion((version) => version + 1);
      return current.data;
    }
    throw current.error;
  }
  return <>
    {query.error && <div className="mb-4"><ErrorNotice error={query.error} reload={() => void query.refetch()} /></div>}
    <ResourceForm key={formVersion} resource={resource} original={query.data.item} marks={query.data.marks}
      reload={reload} embeddedCredential={embeddedCredential} onDraftChange={onDraftChange} />
  </>;
}

function ResourceForm<T extends Item>({ resource, original, marks, reload, fixedUpstream, embeddedCredential = false, onDraftChange }: {
  resource: Resource<T>;
  original: T;
  marks?: Marks;
  reload?: () => Promise<Detail<T> | undefined>;
  fixedUpstream?: string;
  embeddedCredential?: boolean;
  onDraftChange?: (draft: T, dirty: boolean) => void;
}) {
  const client = useQueryClient();
  const [baseline, setBaseline] = useState({ item: original, marks });
  const [draft, setDraft] = useState(original);
  const [inputVersion, setInputVersion] = useState(0);
  const [deleted, setDeleted] = useState(false);
  const [secret, setSecret] = useState<string>();
  const [section, setSection] = useState<"settings" | "credentials">("settings");
  const [observed, setObserved] = useState<Detail<T>>();
  const [reading, setReading] = useState(false);
  const [readError, setReadError] = useState<Error>();
  const operation = useOperation<MutationResult>();
  const secretRequest = useOperation<{ material: string }>();
  const category = resource.category;
  const credential = category === "credentials";
  const splitUpstream = category === "upstreams" && !!original.id;
  const protectDraft = credential || splitUpstream;
  const names = resourceNames[category];
  const id = baseline.item.id;
  const owningUpstream = fixedUpstream ?? ("upstream_id" in baseline.item && typeof baseline.item.upstream_id === "string"
    ? baseline.item.upstream_id : undefined);
  const path = "/" + category + (id ? "/" + id : "");
  const currentId = id || operation.data?.id;
  const enabled = resource.getEnabled?.(baseline.item);
  const maySubmit = !operation.busy && !operation.blocked && !deleted;
  const needReload = operation.error && operation.blocked;
  const dirty = JSON.stringify(draft) !== JSON.stringify(baseline.item);
  useEffect(() => { onDraftChange?.(draft, dirty); }, [onDraftChange, draft, dirty]);

  function installCurrent(current: Detail<T>) {
    setBaseline({ item: current.item, marks: current.marks });
    setDraft(current.item);
    setObserved(undefined);
    setInputVersion((version) => version + 1);
    operation.clearError();
  }

  async function refreshConfiguration() {
    setReading(true);
    setReadError(undefined);
    try {
      const current = await reload?.();
      if (!current) return;
      if (dirty) setObserved(current);
      else installCurrent(current);
    } catch (error) {
      setReadError(error as Error);
    } finally {
      setReading(false);
    }
  }

  function save() {
    void operation.run(async () => {
      if (!id) return api<MutationResult>(path, { method: "POST", body: resource.create(draft) });
      const body = resource.patch(baseline.item, draft, baseline.marks ?? {});
      if (!Object.keys(body).length) throw new Error("没有要保存的修改。");
      return api<MutationResult>(path, { method: "PATCH", body });
    }, async () => {
      if (id) await updateBaseline(false);
      await refreshResources(client);
    });
  }

  async function updateBaseline(keepDraft: boolean) {
    const current = await client.fetchQuery(detailQuery<T>(path));
    if (credential && keepDraft) {
      const enabledMark = current.marks.enabled;
      const enabled = resource.getEnabled?.(current.item);
      setBaseline((previous) => ({ item: { ...previous.item, enabled }, marks: { ...previous.marks, enabled: enabledMark } }));
      setDraft((previous) => ({ ...previous, enabled }));
      return;
    }
    setBaseline({ item: current.item, marks: current.marks });
    if (!keepDraft) {
      setDraft(current.item);
      setInputVersion((version) => version + 1);
      setObserved(undefined);
    }
  }

  function setEnabled(value: boolean, abort = false) {
    void operation.run(() => api<MutationResult>(path + "/state", { method: "POST", body: { enabled: value, abort, baseline: baseline.marks?.enabled } }), async () => {
      await updateBaseline(true);
      await refreshResources(client);
    });
  }

  const reloadAction = reload ? <RefreshButton busy={operation.busy || reading}
    onClick={() => void (protectDraft ? refreshConfiguration() : reload().catch(() => {}))} /> : undefined;
  const formID = credential ? "save-credential-" + (id || "new") : undefined;
  const problem = operation.error instanceof APIError ? operation.error.problem : undefined;
  const saveResult = operation.data?.result;
  const saveStatus = operation.busy ? "正在提交"
    : problem?.code === "commit_unknown" ? "提交结果未知，请核实当前状态"
    : saveResult && operation.error ? "已保存 · " + applicationLabels[saveResult.application] + " · 当前配置读取失败"
    : saveResult ? "已保存 · " + applicationLabels[saveResult.application] + (dirty ? " · 有后续修改" : "")
    : problem?.code === "edit_baseline" ? "编辑基线已失效"
    : operation.error ? "操作未完成，请查看错误"
    : dirty ? "有未保存的修改" : id ? "没有未保存的修改" : "填写认证及模型配置";
  return <>
    {!embeddedCredential && <PageHeader title={id ? (resource.label ?? nameOf)(baseline.item) : "新建" + names.noun} description={id ? <>编号 <code>{id}</code></> : names.description}
      parent={owningUpstream ? <Link to="/$category/$id" params={{ category: "upstreams", id: owningUpstream }}>所属上游</Link>
        : <Link to="/$category" params={{ category }}>{names.title}</Link>}
      actions={id && !deleted && <>
        {reloadAction}
      </>} />}
    {splitUpstream && !deleted && <div className="setup-tabs mb-5" aria-label="上游配置分区">
      <Button variant="quiet" aria-pressed={section === "settings"} onClick={() => setSection("settings")}>上游配置</Button>
      <Button variant="quiet" aria-pressed={section === "credentials"} onClick={() => setSection("credentials")}>凭据与模型</Button>
    </div>}
    {splitUpstream && !deleted && <div hidden={section !== "credentials"}><CredentialWorkspace upstreamId={id} /></div>}
    <div className="section-stack" data-credential-container={credential || undefined} hidden={splitUpstream && section !== "settings"}>
      {embeddedCredential && <div className="credential-editor-heading">
        <h2>{nameOf(baseline.item)}</h2>{reloadAction}
      </div>}
      {credential && !deleted && <div className="credential-savebar">
        <div><strong>{id ? "保存当前凭据" : "新建凭据"}</strong>
          <p role="status" className="text-muted-foreground">{saveStatus}</p>
        </div>
        <Button type="submit" form={formID} disabled={!maySubmit || reading || (!!id && !dirty)}><Save size={15} />{id ? "保存凭据" : "创建凭据"}</Button>
      </div>}
      {readError && <ErrorNotice error={readError} reload={() => void refreshConfiguration()} />}
      {observed && <div className="notice notice-warn">
        <div><p>已重新读取当前配置，仍保留未保存的草稿。</p>
          <Confirm label="放弃草稿并载入当前配置" title="放弃当前编辑草稿"
            description="当前对象的未保存修改将被放弃。" dangerous={false} onConfirm={() => installCurrent(observed)} />
        </div>
      </div>}
      <MutationNotice data={operation.data} />
      {operation.error && <div tabIndex={credential ? -1 : undefined} data-credential-error={credential || undefined}>
        <ErrorNotice error={operation.error} reload={needReload && reload
          ? () => void (protectDraft ? refreshConfiguration() : reload().catch(() => {})) : undefined} />
      </div>}
      {!id && operation.blocked && <div><Link className="button button-outline" to="/$category" params={{ category }}>查看当前列表</Link></div>}
      {!id && currentId ? <div><Link className="button button-outline" to="/$category/$id" params={{ category, id: currentId }}>打开新建{names.noun}</Link></div>
        : !deleted && (() => {
          const validateHidden = category === "request-profiles" || credential;
          const form = <form id={formID} className={credential ? "credential-form" : "form"}
            noValidate={validateHidden} onSubmit={(event) => {
              event.preventDefault();
              if (validateHidden && revealInvalid(event.currentTarget)) return;
              if (maySubmit && !reading && (!credential || !id || dirty)) save();
            }}>
            <fieldset disabled={protectDraft && (operation.busy || reading)} className="resource-fields">
              <resource.Editor key={inputVersion} value={draft} saved={baseline.item} onChange={setDraft}
                error={operation.error} fixedUpstream={fixedUpstream} problem={problem} />
            </fieldset>
            {!credential && <div className="form-actions"><Button type="submit" disabled={!maySubmit}><Save size={15} />{id ? "保存修改" : "创建" + names.noun}</Button></div>}
          </form>;
          return credential ? form : <Panel title={id ? "配置字段" : "基本设置"}>{form}</Panel>;
        })()}
      {id && !deleted && resource.Additional && baseline.marks && <resource.Additional item={baseline.item} marks={baseline.marks} reload={() => updateBaseline(true)} />}
      {id && !deleted && resource.secret && <Panel title="秘密材料" description="单独请求并显示当前材料。">
        <div className="form">
          {secretRequest.error && <ErrorNotice error={secretRequest.error} />}
          <div className="form-actions">
            {secret === undefined
              ? <Confirm label={<><Eye size={16} />查看材料</>} title="查看秘密材料" description="材料将显示在当前页面。请确保当前屏幕可安全查看。" dangerous={false}
                disabled={secretRequest.busy} onConfirm={() => void secretRequest.run(() => api(path + "/secret"), (result) => { setSecret(result.material); secretRequest.clearData(); })} />
              : <Button variant="outline" onClick={() => setSecret(undefined)}><EyeOff size={16} />隐藏材料</Button>}
          </div>
          {secret !== undefined && <SecretValue value={secret} />}
        </div>
      </Panel>}
      {id && !deleted && (resource.getEnabled || resource.canDelete !== false) && <Panel title={resource.getEnabled ? "使用状态与删除" : "删除"}>
        <div className="form">
          {resource.getEnabled && <div className="form-actions">
            <Enabled enabled={enabled} />
            {enabled !== true && <Button variant="outline" disabled={!maySubmit} onClick={() => setEnabled(true)}>启用</Button>}
            {enabled !== false && <>
              <Confirm label="停用" title={"停用" + names.noun} description="停用将禁止仍未开始的发送。" disabled={!maySubmit} onConfirm={() => setEnabled(false)} />
              <Confirm label="停用并中止" title={"停用并中止" + names.noun} description="停用并向仍在进行的适用请求发出中止指令。当前停止状态将在结果中显示。" disabled={!maySubmit} onConfirm={() => setEnabled(false, true)} />
            </>}
            {category === "credentials" && <Link className="button button-outline" to="/$category/$id" params={{ category: "replace-credential", id }}>新建并替换引用</Link>}
          </div>}
          {resource.canDelete !== false && <div className="form-actions"><Confirm label={<><Trash2 size={15} />删除{names.noun}</>} title={"删除" + names.noun}
            description="删除将从数据库移除此对象，并按关联规则处理引用。"
            disabled={!maySubmit} onConfirm={() => void operation.run(() => api(path, { method: "DELETE" }), async () => {
              setSecret(undefined);
              setDeleted(true);
              await refreshResources(client);
            })} /></div>}
        </div>
      </Panel>}
    </div>
  </>;
}
