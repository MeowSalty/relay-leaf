import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { ChevronDown } from "lucide-react";
import { api, APIError, type MutationResult } from "./api";
import { modelAccessPayload, type Authentication, type CatalogFilter, type ModelAccess, type Protocol } from "./configuration";
import { Button, DateTime, ErrorNotice, Field, MutationNotice } from "./ui";

const empty: string[] = [];
const pageSize = 25;

function ModelList({ title, models, actions, pageAction, selected, excluded, status, viewLabel = "显示目录条目" }: {
  title: string; models: string[]; actions?: (model: string) => ReactNode; pageAction?: (models: string[]) => ReactNode;
  selected?: ReadonlySet<string>; excluded?: ReadonlySet<string>;
  status?: (model: string) => { text: string; muted?: boolean } | undefined; viewLabel?: string;
}) {
  const [search, setSearch] = useState("");
  const [view, setView] = useState("all");
  const [page, setPage] = useState(0);
  const needle = search.trim().toLowerCase();
  const subset = view === "selected" ? selected : view === "excluded" ? excluded : undefined;
  const matches = useMemo(() => needle || subset
    ? models.filter((id) => (!subset || subset.has(id)) && (!needle || id.toLowerCase().includes(needle)))
    : models, [models, needle, subset]);
  const pages = Math.max(1, Math.ceil(matches.length / pageSize));
  const current = Math.min(page, pages - 1);
  const start = current * pageSize;
  const visible = matches.slice(start, start + pageSize);
  return <fieldset className="form-fieldset catalog-list">
    <legend>{title}</legend>
    <p role="status" className="text-sm text-muted-foreground">
      完整名单 {models.length} 项{(needle || subset) && " · " + (subset ? "筛选" : "搜索") + "命中 " + matches.length + " 项"}
      {visible.length > 0 && " · 显示 " + (start + 1) + "–" + (start + visible.length) + " / " + matches.length}
    </p>
    {models.length > 0 && <div className={selected || excluded ? "form-grid" : undefined}>
      <Field label={title + "搜索"}><input type="search" placeholder="按完整 ID 或片段搜索"
        value={search} onChange={(event) => { setSearch(event.target.value); setPage(0); }} /></Field>
      {(selected || excluded) && <Field label={viewLabel}>
        <select value={subset ? view : "all"} onChange={(event) => { setView(event.target.value); setPage(0); }}>
          <option value="all">全部条目</option>
          {selected && <option value="selected">已勾选</option>}
          {excluded && <option value="excluded">已排除</option>}
        </select>
      </Field>}
    </div>}
    {visible.length > 0 ? <ul className="catalog-rows">
      {visible.map((model) => {
        const badge = status?.(model);
        return <li key={model}>
          <div className={badge?.muted ? "catalog-model text-muted-foreground" : "catalog-model"}>
            <code>{model}</code>{badge && <span className="catalog-label">{badge.text}</span>}
          </div>
          {actions && <div className="catalog-row-actions">{actions(model)}</div>}
        </li>;
      })}
    </ul> : <p className="text-sm">{needle || subset ? "没有匹配的模型 ID。" : "名单为空。"}</p>}
    <div className="form-actions">
      {pages > 1 && <>
        <Button variant="outline" disabled={current === 0} onClick={() => setPage(current - 1)}>上一页</Button>
        <span className="text-sm text-muted-foreground">第 {current + 1} / {pages} 页</span>
        <Button variant="outline" disabled={current + 1 >= pages} onClick={() => setPage(current + 1)}>下一页</Button>
      </>}
      {visible.length > 0 && pageAction?.(visible)}
    </div>
  </fieldset>;
}

function ModelChoice({ model, action, checked, disabled, onChange }: {
  model: string; action: string; checked: boolean; disabled?: boolean; onChange: (checked: boolean) => void;
}) {
  return <label className="checkbox">
    <input type="checkbox" aria-label={action + " " + model} checked={checked} disabled={disabled}
      onChange={(event) => onChange(event.target.checked)} />{action}
  </label>;
}

function withChoices(values: string[], ids: string[], checked: boolean) {
  if (checked) return [...new Set([...values, ...ids])];
  const removed = new Set(ids);
  return values.filter((id) => !removed.has(id));
}

function ManualCandidates({ models, adopted, onAdopt }: {
  models: string[]; adopted: string[]; onAdopt: (models: string[]) => void;
}) {
  const [selected, setSelected] = useState<string[]>([]);
  const adoptedIDs = useMemo(() => new Set(adopted), [adopted]);
  const selectedIDs = useMemo(() => new Set(selected), [selected]);
  const pending = selected.filter((model) => !adoptedIDs.has(model));
  return <>
    <ModelList title="模型候选" models={models} actions={(model) => <ModelChoice model={model}
      action={adoptedIDs.has(model) ? "已采纳" : "选择候选"} disabled={adoptedIDs.has(model)}
      checked={adoptedIDs.has(model) || selectedIDs.has(model)} onChange={(checked) => setSelected(withChoices(selected, [model], checked))} />}
      pageAction={(visible) => <Button variant="outline" onClick={() => setSelected(withChoices(selected, visible, true))}>选择本页候选</Button>} />
    <div><Button variant="outline" disabled={!pending.length} onClick={() => { onAdopt(pending); setSelected([]); }}>
      采纳所选模型{pending.length > 0 && "（" + pending.length + "）"}
    </Button></div>
  </>;
}

type CatalogSnapshot = {
  state: "absent" | "available";
  snapshot_id?: string;
  models: string[];
  refresh: { state: "unknown" | "current" | "refresh_failed"; last_attempt_at?: string; last_success_at?: string };
};
type FilterPreview = {
  state: "absent" | "available";
  matched_total?: number;
  effective_total?: number;
  matched_models?: string[];
  effective_models?: string[];
};
type DraftCatalog = { models: string[] };

const catalogInputMessages = new Map([
  ["invalid_native_interface", "请选择支持模型列举的原生接口。"],
  ["invalid_base_url", "请填写有效的接口 Base URL。"],
  ["invalid_catalog_path", "请检查模型列举路径，或留空使用默认路径。"],
  ["invalid_authentication", "请检查接口认证方式。使用自定义 Header 时，请填写有效的名称和前缀。"],
  ["invalid_material", "请填写有效的认证材料。Bearer 材料应为单个 token。"],
  ["missing_connection", "请在所属上游配置此接口的连接地址。"],
  ["missing_authentication", "请在此凭据中配置该接口的认证方式并保存。"],
  ["upstream_disabled", "所属上游已停用。请启用后再获取模型列表。"],
  ["credential_disabled", "此凭据已停用。请启用后再获取模型列表。"],
  ["missing_catalog_filter", "请先选择目录采纳方式并保存，再更新目录。"],
]);

function catalogDetails(error: APIError) {
  const details = error.problem.details;
  return details && typeof details === "object" ? details as Record<string, unknown> : undefined;
}

function catalogFetchMessage(details: Record<string, unknown> | undefined, fallback: string) {
  switch (details?.kind) {
    case "upstream_http_status": {
      const status = details.upstream_status;
      if (typeof status !== "number" || !Number.isInteger(status) || status < 100 || status > 599) return fallback;
      if (status === 401 || status === 403) return "上游拒绝了目录请求（HTTP " + status + "）。请检查认证方式、凭据和模型列举权限。";
      if (status === 404) return "上游找不到模型列举地址（HTTP 404）。请检查接口地址和列举路径。";
      return "上游目录返回 HTTP " + status + "。请检查上游服务和列举地址，稍后可重试。";
    }
    case "upstream_unreachable": return "无法连接上游目录。请检查接口地址、网络和 TLS 证书。";
    case "timeout": return "等待上游目录响应超时。请检查上游服务或稍后重试。";
    case "invalid_response": return "上游返回的模型列表无效或不完整。请检查列举接口和响应格式。";
    case "response_too_large": return "上游模型列表超过读取限额。请检查列举地址或使用返回较小目录的接口。";
    case "canceled": return "本次目录获取已取消，可重新获取。";
    default: return fallback;
  }
}

function catalogError(error: Error, fallback: string, filter = false) {
  if (error instanceof APIError) {
    const details = catalogDetails(error);
    switch (error.problem.code) {
      case "authentication_required": return "请重新登录管理账号。";
      case "catalog_fetch_failed": return catalogFetchMessage(details, fallback);
      case "invalid_input": {
        const reason = details?.reason;
        return (typeof reason === "string" ? catalogInputMessages.get(reason) : undefined)
          ?? (filter ? "请检查目录筛选声明、正则和人工例外。" : fallback);
      }
      case "conflict": return "目录已更新，请重新读取后预览。";
      case "not_found": return "找不到所属凭据。";
      case "network": return "无法连接管理服务。";
    }
  }
  return fallback;
}

function showCatalogErrorDetails(error: Error) {
  if (!(error instanceof APIError)) return true;
  if (error.problem.code === "catalog_fetch_failed") return false;
  const reason = catalogDetails(error)?.reason;
  return error.problem.code !== "invalid_input" || typeof reason !== "string" || !catalogInputMessages.has(reason);
}

// Invalidate data as soon as its input changes, including changes before the abort effect runs.
function useReadPreview<Input extends object, Result>(path: string, input: Input, source: object = input) {
  const client = useQueryClient();
  const controller = useRef<AbortController | null>(null);
  const [response, setResponse] = useState<{ source: object; data?: Result; error?: Error; pending?: boolean; canceled?: boolean }>();
  useEffect(() => () => controller.current?.abort(), [path, input, source]);
  async function load() {
    controller.current?.abort();
    const active = new AbortController();
    controller.current = active;
    setResponse({ source, pending: true });
    try {
      const data = await api<Result>(path, { method: "POST", body: input, readOnly: true, signal: active.signal });
      if (!active.signal.aborted) setResponse({ source, data });
    } catch (error) {
      if (active.signal.aborted) return;
      setResponse({ source, error: error as Error });
      if (error instanceof APIError && error.status === 401) void client.invalidateQueries({ queryKey: ["session"] });
    } finally {
      if (controller.current === active) controller.current = null;
    }
  }
  function stop() {
    controller.current?.abort();
    controller.current = null;
  }
  const current = response?.source === source ? response : undefined;
  return {
    ...current, load,
    cancel: () => { stop(); setResponse({ source, canceled: true }); },
    clear: () => { stop(); setResponse(undefined); },
  };
}

const ranges = [
  ["none", "不采纳目录"], ["all", "全部目录"], ["exclude", "排除部分"],
  ["selected", "仅选部分"], ["regex", "按规则"],
] as const;
type Range = typeof ranges[number][0];

export function CredentialCatalogFields({ id, family, access, savedAccess, onChange, authentication, material, baseURL, problem }: {
  id: string; family: Protocol; access: ModelAccess; savedAccess?: ModelAccess; onChange: (access: ModelAccess) => void;
  authentication?: Authentication; material?: string; baseURL: string; problem?: { field?: string };
}) {
  const client = useQueryClient();
  const uid = useId();
  const [updated, setUpdated] = useState<MutationResult>();
  const [updateError, setUpdateError] = useState<Error>();
  const [updating, setUpdating] = useState(false);
  const updatingRef = useRef(false);
  const [snapshotChecked, setSnapshotChecked] = useState(false);
  const [rangeOpen, setRangeOpen] = useState(false);
  const [editExclusions, setEditExclusions] = useState(false);
  const [showExclusions, setShowExclusions] = useState(false);
  const [showManual, setShowManual] = useState(false);
  const [manualID, setManualID] = useState("");
  const [excludeID, setExcludeID] = useState("");
  const [candidateOpen, setCandidateOpen] = useState(false);
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [showPreview, setShowPreview] = useState(false);
  const rangeTrigger = useRef<HTMLButtonElement>(null);
  const fetchButton = useRef<HTMLButtonElement>(null);
  const manualButton = useRef<HTMLButtonElement>(null);
  const exclusionButtons = useRef(new Map<string, HTMLButtonElement>());
  const filter = access.catalog_filter;
  const remembered = useRef<{ selected?: Extract<CatalogFilter, { mode: "selected" }>; regex?: Extract<CatalogFilter, { mode: "regex" }> }>({});
  const manual = access.models ?? empty;
  const selected = filter?.mode === "selected" ? filter.selected ?? empty : empty;
  const excluded = access.catalog_exclude ?? empty;
  const selectedIDs = useMemo(() => new Set(selected), [selected]);
  const excludedIDs = useMemo(() => new Set(excluded), [excluded]);
  const manualIDs = useMemo(() => new Set(manual), [manual]);
  const path = "/credentials/" + encodeURIComponent(id);
  const draftRequest = useMemo(() => ({ native_interface: family, base_url: baseURL, catalog_path: access.catalog_path, authentication, material }),
    [family, baseURL, access.catalog_path, authentication, material]);
  const storedRequest = useMemo(() => ({ native_interface: family }), [family]);
  const storedSource = useMemo(() => ({ id, draftRequest }), [id, draftRequest]);
  const draft = useReadPreview<typeof draftRequest, DraftCatalog>("/upstream-models/preview", draftRequest);
  const stored = useReadPreview<typeof storedRequest, DraftCatalog>(path + "/refresh-models", storedRequest, storedSource);
  const snapshot = useQuery({
    queryKey: ["resources", path + "/catalog-models", family],
    queryFn: ({ signal }) => api<CatalogSnapshot>(path + "/catalog-models?native_interface=" + family, { signal }),
    enabled: !!id,
  });
  const saved = snapshot.data?.state === "available" ? snapshot.data : undefined;
  const usesDraft = !id || !!material;
  const candidates = usesDraft ? draft : stored;
  const candidateList = candidates.data?.models;
  const directory = saved?.models ?? candidateList;
  const directoryIDs = useMemo(() => new Set(directory), [directory]);
  const rows = useMemo(() => [...new Set([...(directory ?? empty), ...manual, ...selected])], [directory, manual, selected]);
  const canUpdate = !!id && !!savedAccess?.catalog_filter;
  const updateUnknown = updateError instanceof APIError && updateError.problem.code === "commit_unknown";
  const ready = !usesDraft || (!!baseURL && !!material && !!authentication &&
    (authentication.mode === "bearer" || !!authentication.header_name));
  const field = "model_access." + family;
  const advancedVisible = showAdvanced || !!problem?.field?.startsWith(field + ".catalog_path");
  const range = filter?.mode === "all" && editExclusions ? "exclude" : filter?.mode ?? "none";
  const editingExclusions = editExclusions && !!filter && filter.mode !== "selected";

  const previewInput = useMemo(() => ({
    native_interface: family, model_access: modelAccessPayload(access), include_models: true,
    credential_id: saved?.snapshot_id || (id && !candidateList && !saved) ? id || undefined : undefined,
    snapshot_id: saved?.snapshot_id,
    models: saved ? saved.snapshot_id ? undefined : saved.models : candidateList,
  }), [family, access, id, saved, candidateList]);
  const preview = useReadPreview<typeof previewInput, FilterPreview>("/upstream-models/filter-preview", previewInput);
  const matchedIDs = useMemo(() => preview.data?.matched_models ? new Set(preview.data.matched_models) : undefined,
    [preview.data?.matched_models]);

  function changeRange(next: Range) {
    if (filter?.mode === "selected") remembered.current.selected = filter;
    if (filter?.mode === "regex") remembered.current.regex = filter;
    const nextFilter = next === "none" ? undefined : next === "exclude" ? { mode: "all" } as const
      : next === "all" ? { mode: "all" } as const : remembered.current[next] ?? { mode: next };
    onChange({ ...access, catalog_filter: nextFilter });
    setEditExclusions(next === "exclude");
    setRangeOpen(false);
    rangeTrigger.current?.focus();
  }

  function choose(ids: string[], checked: boolean) {
    onChange({ ...access, catalog_filter: { mode: "selected", selected: withChoices(selected, ids, checked) } });
  }
  function exclude(ids: string[], checked: boolean) {
    const next = withChoices(excluded, ids, checked);
    onChange({ ...access, catalog_exclude: next });
    if (!next.length) setShowExclusions(false);
  }
  function removeExclusion(model?: string) {
    const next = model ? withChoices(excluded, [model], false) : [];
    onChange({ ...access, catalog_exclude: next });
    if (!next.length) setShowExclusions(false);
    const nextModel = model && next[Math.min(excluded.indexOf(model), next.length - 1)];
    (nextModel && exclusionButtons.current.get(nextModel) || rangeTrigger.current)?.focus();
  }
  function adopt(models: string[]) {
    onChange({ ...access, models: withChoices(manual, models, true) });
  }
  function addManual() {
    const model = manualID.trim();
    if (!model || manualIDs.has(model)) return;
    adopt([model]);
    setManualID("");
    setShowManual(false);
    manualButton.current?.focus();
  }
  function addExclusion() {
    const model = excludeID.trim();
    if (!filter || !model || excludedIDs.has(model)) return;
    exclude([model], true);
    setExcludeID("");
  }
  async function verify() {
    const current = await snapshot.refetch();
    await client.invalidateQueries({ queryKey: ["publication"] });
    if (current.isSuccess) setSnapshotChecked(true);
  }
  async function updateSaved() {
    if (updatingRef.current) return;
    updatingRef.current = true;
    setUpdating(true);
    setUpdateError(undefined);
    setUpdated(undefined);
    setSnapshotChecked(false);
    try {
      const result = await api<MutationResult>(path + "/refresh-models", {
        method: "POST", body: { native_interface: family, adopt_catalog: true },
      });
      setUpdated(result);
      stored.clear();
      await client.invalidateQueries({ queryKey: ["publication"] });
    } catch (error) {
      setUpdateError(error as Error);
      if (error instanceof APIError && error.status === 401) void client.invalidateQueries({ queryKey: ["session"] });
    } finally {
      await snapshot.refetch();
      updatingRef.current = false;
      setUpdating(false);
    }
  }

  function status(model: string) {
    const hand = manualIDs.has(model);
    const inDirectory = directoryIDs.has(model);
    const excludedHere = excludedIDs.has(model);
    const chosen = selectedIDs.has(model);
    if (!inDirectory) {
      if (chosen) return { text: (directory ? "已勾选 · 暂缺" : "已勾选 · 目录待核实") + (excludedHere ? " · 仍排除" : "") + (hand ? " · 手工保留" : ""), muted: !hand };
      return hand ? { text: "手工" } : undefined;
    }
    if (excludedHere && filter) {
      return { text: chosen ? "已勾选 · 目录仍排除" + (hand ? " · 手工保留" : "")
        : hand ? "手工保留 · 目录已排除" : "未纳入 · 目录已排除", muted: !hand };
    }
    if (filter?.mode === "regex" && !matchedIDs) return { text: hand ? "手工 · 目录待预览" : "规则待预览" };
    const matched = filter?.mode === "all" || (filter?.mode === "selected" && chosen) || matchedIDs?.has(model);
    if (matched) return hand ? { text: saved ? "目录 + 手工" : "候选匹配 + 手工" } : undefined;
    return { text: hand ? "手工" : "未纳入", muted: !hand };
  }

  const candidateControls = <>
    <div className="form-actions">
      <Button ref={fetchButton} variant="outline" disabled={!ready || updating} onClick={() => void candidates.load()}>
        {candidates.pending ? "重新获取候选" : "获取模型候选"}
      </Button>
      {candidates.pending && <Button variant="quiet" onClick={() => {
        candidates.cancel();
        fetchButton.current?.focus();
      }}>取消获取</Button>}
    </div>
    {!ready && <p className="text-muted-foreground">获取前请填写接口地址、认证方式和材料。</p>}
    {id && !usesDraft && <p className="text-muted-foreground">候选请求使用已保存的连接和认证。</p>}
    {candidates.pending && <p role="status">正在等待上游返回完整模型列表。</p>}
    {candidates.canceled && <p role="status">已取消获取，可重新获取。</p>}
    {candidates.error && <ErrorNotice error={candidates.error} message={catalogError(candidates.error, "未能获取完整模型列表。")}
      showDetails={showCatalogErrorDetails(candidates.error)} />}
    {candidateList && <ManualCandidates models={candidateList} adopted={manual} onAdopt={adopt} />}
  </>;

  return <section className="credential-catalog" aria-label="模型名单">
    <div className="credential-catalog-heading">
      <div><h3>模型名单</h3><p>用于公开模型映射。原生直通由请求配置授权。</p></div>
      <label className="checkbox">
        <input type="checkbox" checked={!!access.auto_update} disabled={!filter}
          onChange={(event) => onChange({ ...access, auto_update: event.target.checked })} />
        自动更新目录
      </label>
    </div>
    <div className="catalog-source">
      <div>
        <strong>上游模型目录</strong>
        <p role="status">
          {saved ? saved.models.length ? "已存完整目录 · " + saved.models.length + " 项" : "完整目录 · 0 项"
            : snapshot.data?.state === "absent" || !id ? "尚无完整目录 · 总数未知" : snapshot.isPending ? "正在读取目录" : "目录待核实"}
          {snapshot.data?.refresh.last_success_at && <> · <DateTime value={snapshot.data.refresh.last_success_at} /></>}
        </p>
      </div>
      {canUpdate && <Button variant="outline" disabled={updating || updateUnknown && !snapshotChecked}
        onClick={() => void updateSaved()}>{updating ? "正在刷新目录…" : "刷新目录"}</Button>}
    </div>
    {canUpdate && <p className="text-sm text-muted-foreground">刷新使用已保存的连接、认证及目录筛选，当前草稿可另行保存。</p>}
    {id && !canUpdate && filter && <p className="text-sm text-muted-foreground">保存当前采纳方式后可刷新目录。</p>}
    {filter && !id && <p className="text-sm text-muted-foreground">保存后可在凭据详情更新完整目录。候选可在保存前加入手工名单。</p>}
    {filter && access.auto_update && <p className="text-sm text-muted-foreground">保存后将按已保存配置自动刷新。</p>}
    {updated && <div className="grid gap-2" aria-label="目录刷新结果"><strong>目录刷新结果</strong><MutationNotice data={updated} /></div>}
    {updateError && (updateUnknown ? <div role="alert" className="notice notice-warn">
      <div className="grid min-w-0 gap-2">
        <strong>目录刷新提交结果未知</strong>
        <p>{snapshotChecked ? "已读取当前目录，原次刷新结果仍未知。" : "请核实当前目录及发布状态。"}</p>
        <div className="form-actions">
          <Button variant="outline" disabled={snapshot.isFetching} onClick={() => void verify()}>核实当前目录</Button>
          <Link to="/$category" params={{ category: "publication" }} className="button button-quiet"
            target="_blank" rel="noopener">查看发布状态（新标签页）</Link>
        </div>
      </div>
    </div> : <ErrorNotice error={updateError} message={catalogError(updateError, "未能刷新完整目录。")}
      showDetails={showCatalogErrorDetails(updateError)} />)}
    {snapshot.error && <ErrorNotice error={snapshot.error} message={catalogError(snapshot.error, "暂时无法核实已存目录。")}
      reload={() => void snapshot.refetch()} />}
    {(snapshot.data?.refresh.state === "refresh_failed" || updateError instanceof APIError && updateError.problem.code === "catalog_fetch_failed") &&
      <p role="status" className="text-sm text-muted-foreground">{saved ? "目录刷新失败，保留上次完整名单。" : "目录刷新失败。"}</p>}
    {!id && candidateControls}
    {id && <div className="grid gap-3">
      <div><Button variant="quiet" aria-expanded={candidateOpen} onClick={() => setCandidateOpen(!candidateOpen)}>读取候选作手工添加</Button></div>
      <div className="grid gap-3" hidden={!candidateOpen}>{candidateControls}</div>
    </div>}
    <div className="catalog-controls">
      <Button variant="outline" className="catalog-range-active" ref={rangeTrigger} aria-expanded={rangeOpen} aria-controls={uid + "-range"}
        data-field={field + ".catalog_filter"} onClick={() => setRangeOpen(!rangeOpen)}>
        {ranges.find(([key]) => key === range)?.[1]}<ChevronDown aria-hidden size={15} />
      </Button>
      <div id={uid + "-range"} className="catalog-controls" hidden={!rangeOpen}>
        {ranges.filter(([key]) => key !== range).map(([key, label]) => <Button key={key} variant="outline" className="catalog-range"
          disabled={key === "none" && (!!access.auto_update || excluded.length > 0)}
          onClick={() => changeRange(key)}>{label}</Button>)}
      </div>
      {excluded.length > 0 && <Button variant="outline" className="catalog-range" aria-expanded={showExclusions} aria-controls={uid + "-exclusions"}
        onClick={() => setShowExclusions(!showExclusions)}>额外排除 {excluded.length} 项</Button>}
    </div>
    {rangeOpen && filter && (!!access.auto_update || excluded.length > 0) &&
      <p className="text-sm text-muted-foreground">停止采纳前，请关闭自动更新并清除已有目录排除项。</p>}
    <section id={uid + "-exclusions"} className="catalog-exclusions" aria-label="额外排除模型" hidden={!showExclusions || !excluded.length}>
      <ModelList title="额外排除模型" models={excluded} status={(model) => ({
        text: [directory ? (directoryIDs.has(model) ? "" : "暂缺") : "目录待核实", manualIDs.has(model) ? "手工保留" : ""].filter(Boolean).join(" · "),
      })} actions={(model) => <Button variant="quiet" aria-label={"取消排除 " + model} ref={(button) => {
        if (button) exclusionButtons.current.set(model, button);
        else exclusionButtons.current.delete(model);
      }} onClick={() => removeExclusion(model)}>取消排除</Button>} />
      <div><Button variant="quiet" onClick={() => removeExclusion()}>清除全部目录排除项</Button></div>
    </section>
    {filter?.mode === "regex" && <div className="grid min-w-0 gap-2">
      <div className="form-grid">
        <Field label="只保留匹配" hint="默认区分大小写，可加 (?i)。">
          <input data-field={field + ".catalog_filter.include"} value={filter.include ?? ""}
            onChange={(event) => onChange({ ...access, catalog_filter: { ...filter, include: event.target.value } })} />
        </Field>
        <Field label="从目录排除匹配" hint="留空时跳过此条件。">
          <input data-field={field + ".catalog_filter.exclude"} value={filter.exclude ?? ""}
            onChange={(event) => onChange({ ...access, catalog_filter: { ...filter, exclude: event.target.value } })} />
        </Field>
      </div>
      <div><Button variant="quiet" aria-expanded={editingExclusions} onClick={() => setEditExclusions(!editExclusions)}>
        {editingExclusions ? "完成排除" : "排除个别模型"}
      </Button></div>
    </div>}
    {filter?.mode === "selected" && <p className="text-sm text-muted-foreground">
      已勾选 {selected.length} 项{excluded.length > 0 && " · 额外排除仍适用于已勾选的模型"}
    </p>}
    {editingExclusions && <p className="text-sm text-muted-foreground">勾选要从目录排除的模型，手工同名项保留。</p>}
    <div className="catalog-model-head">
      <strong>{saved ? "目录与手工模型" : candidateList ? "候选目录与手工模型" : "模型条目"}</strong>
      <Button variant="quiet" ref={manualButton} aria-expanded={showManual} onClick={() => setShowManual(!showManual)}>手工添加</Button>
    </div>
    {showManual && <div className="catalog-input-line">
      <Field label="完整模型 ID"><input autoFocus value={manualID} onChange={(event) => setManualID(event.target.value)}
        onKeyDown={(event) => { if (event.key === "Enter" && !event.nativeEvent.isComposing) { event.preventDefault(); addManual(); } }} /></Field>
      <Button variant="outline" disabled={!manualID.trim() || manualIDs.has(manualID.trim())} onClick={addManual}>添加模型</Button>
    </div>}
    <ModelList title="当前接口模型" models={rows} status={status}
      selected={filter?.mode === "selected" ? selectedIDs : undefined} excluded={excludedIDs} viewLabel="显示模型条目"
      actions={(model) => <>
        {filter?.mode === "selected" && (directoryIDs.has(model) || selectedIDs.has(model)) && <ModelChoice model={model} action="采纳"
          checked={selectedIDs.has(model)} onChange={(checked) => choose([model], checked)} />}
        {editingExclusions && directoryIDs.has(model) && <ModelChoice model={model} action="从目录排除"
          checked={excludedIDs.has(model)} onChange={(checked) => exclude([model], checked)} />}
        {manualIDs.has(model) && <Button variant="quiet" aria-label={"移除手工模型 " + model}
          onClick={() => { onChange({ ...access, models: withChoices(manual, [model], false) }); manualButton.current?.focus(); }}>移除手工项</Button>}
      </>}
      pageAction={filter?.mode === "selected" ? (visible) => {
        const available = visible.filter((model) => directoryIDs.has(model));
        return available.length > 0 && <Button variant="outline" onClick={() => choose(available, true)}>采纳本页目录项</Button>;
      } : undefined} />
    {filter && <div className="grid min-w-0 gap-2">
      <div><Button variant="outline" disabled={preview.pending} onClick={() => { setShowPreview(true); void preview.load(); }}>
        预览目录采纳与模型名单
      </Button></div>
      {preview.pending && <p role="status">正在计算完整目录预览…</p>}
      {preview.error && <ErrorNotice error={preview.error} message={catalogError(preview.error, "暂时无法计算目录预览。", true)}
        reload={id && preview.error instanceof APIError && preview.error.status === 409 ? () => void snapshot.refetch() : undefined} />}
      {preview.data?.state === "absent" && <p role="status">尚无完整目录，目录采纳数量未知。</p>}
      {preview.data?.state === "available" && <p role="status">{saved || previewInput.credential_id ? "完整目录预览" : "本次候选预览"}
        {" · 目录采纳 "}{preview.data.matched_total} 项 · 合并名单 {preview.data.effective_total} 项</p>}
      {showPreview && preview.data?.state === "available" && !!preview.data.effective_models?.length &&
        <details><summary>查看生效名单预览</summary><ModelList title="合并模型名单" models={preview.data.effective_models} /></details>}
    </div>}
    <div className="grid min-w-0 gap-2">
      <div><Button variant="quiet" aria-expanded={advancedVisible} onClick={() => setShowAdvanced(!showAdvanced)}>目录高级设置</Button></div>
      <div className="grid min-w-0 gap-3" hidden={!advancedVisible}>
        <Field label="模型列举路径" hint="留空使用原生接口的常用列举路径。">
          <input data-field={field + ".catalog_path"} value={access.catalog_path ?? ""}
            onChange={(event) => onChange({ ...access, catalog_path: event.target.value || undefined })} />
        </Field>
        <div className="catalog-input-line">
          <Field label="按完整 ID 添加目录排除项"><input value={excludeID} onChange={(event) => setExcludeID(event.target.value)}
            onKeyDown={(event) => { if (event.key === "Enter" && !event.nativeEvent.isComposing) { event.preventDefault(); addExclusion(); } }} /></Field>
          <Button variant="outline" disabled={!filter || !excludeID.trim() || excludedIDs.has(excludeID.trim())} onClick={addExclusion}>添加排除项</Button>
        </div>
      </div>
    </div>
  </section>;
}
