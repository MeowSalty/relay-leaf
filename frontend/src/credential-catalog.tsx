import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { api, APIError, type MutationResult } from "./api";
import { modelAccessPayload, type Authentication, type CatalogFilter, type ModelAccess, type Protocol } from "./configuration";
import { Button, DateTime, ErrorNotice, Field, MutationNotice, StringRows } from "./ui";

const empty: string[] = [];
const pageSize = 25;

function ModelList({ title, models, actions, pageAction, selected, excluded }: {
  title: string; models: string[]; actions?: (model: string) => ReactNode; pageAction?: (models: string[]) => ReactNode;
  selected?: ReadonlySet<string>; excluded?: ReadonlySet<string>;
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
      {(selected || excluded) && <Field label="显示目录条目">
        <select value={subset ? view : "all"} onChange={(event) => { setView(event.target.value); setPage(0); }}>
          <option value="all">全部条目</option>
          {selected && <option value="selected">已勾选</option>}
          {excluded && <option value="excluded">已排除</option>}
        </select>
      </Field>}
    </div>}
    {visible.length > 0 ? <ul className="catalog-rows">
      {visible.map((model) => <li key={model}><code>{model}</code>{actions && <div className="catalog-row-actions">{actions(model)}</div>}</li>)}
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

export function CredentialCatalogFields({ id, family, access, onChange, authentication, material, baseURL }: {
  id: string; family: Protocol; access: ModelAccess; onChange: (access: ModelAccess) => void;
  authentication?: Authentication; material?: string; baseURL: string;
}) {
  const client = useQueryClient();
  const [updated, setUpdated] = useState<MutationResult>();
  const [updateError, setUpdateError] = useState<Error>();
  const [updating, setUpdating] = useState(false);
  const [manualID, setManualID] = useState("");
  const fetchButton = useRef<HTMLButtonElement>(null);
  const [canUpdateSaved] = useState(!!id && !!access.catalog_filter);
  const filter = access.catalog_filter;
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
  const directory = candidateList ?? saved?.models;
  const directoryIDs = useMemo(() => new Set(directory), [directory]);
  const missing = selected.filter((model) => !directoryIDs.has(model));
  const updateUnknown = updateError instanceof APIError && updateError.problem.code === "commit_unknown";
  const ready = !usesDraft || (!!baseURL && !!material && !!authentication &&
    (authentication.mode === "bearer" || !!authentication.header_name));

  function choose(ids: string[], checked: boolean) {
    onChange({ ...access, catalog_filter: { mode: "selected", selected: withChoices(selected, ids, checked) } });
  }
  function exclude(ids: string[], checked: boolean) {
    onChange({ ...access, catalog_exclude: withChoices(excluded, ids, checked) });
  }
  function adopt(models: string[]) {
    onChange({ ...access, models: withChoices(manual, models, true) });
  }
  function addManual() {
    const id = manualID.trim();
    if (!id) return;
    adopt([id]);
    setManualID("");
  }
  async function updateSaved() {
    setUpdating(true);
    setUpdateError(undefined);
    setUpdated(undefined);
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
      setUpdating(false);
    }
  }

  return <fieldset className="form-fieldset">
    <legend>模型名单</legend>
    <p className="text-sm text-muted-foreground">用于发现上游模型和公开模型映射。原生直通由请求配置授权。</p>
    <div className="catalog-add-model">
      <Field label="模型 ID"><input value={manualID} placeholder="输入完整模型 ID" onChange={(event) => setManualID(event.target.value)}
        onKeyDown={(event) => { if (event.key === "Enter") { event.preventDefault(); addManual(); } }} /></Field>
      <Button variant="outline" disabled={!manualID.trim() || manualIDs.has(manualID.trim())} onClick={addManual}>添加模型</Button>
    </div>
    {manual.length > 0 && <ModelList title="手工添加" models={manual} actions={(model) =>
      <Button variant="quiet" aria-label={"移除手工模型 " + model}
        onClick={() => onChange({ ...access, models: withChoices(manual, [model], false) })}>移除</Button>} />}
    <details className="field-group" open>
      <summary><strong>上游目录</strong><span>{saved ? saved.models.length + " 项" : filter ? "已设置采纳" : "尚未采纳"}</span></summary>
      <div className="field-group-content">
        <Field label="模型列举路径" hint="留空使用原生接口的常用列举路径。">
          <input data-field={"model_access." + family + ".catalog_path"} value={access.catalog_path ?? ""} onChange={(event) =>
            onChange({ ...access, catalog_path: event.target.value || undefined })} />
        </Field>
        <div className="form-actions">
          <Button ref={fetchButton} variant="outline" disabled={!ready || updating} onClick={() => void candidates.load()}>
            {candidates.pending ? "重新获取模型列表" : "获取模型列表"}
          </Button>
          {candidates.pending && <Button variant="outline" onClick={() => {
            candidates.cancel();
            fetchButton.current?.focus();
          }}>取消获取</Button>}
          {canUpdateSaved && <Button variant="outline" disabled={updating || updateUnknown || candidates.pending}
            onClick={() => void updateSaved()}>{updating ? "正在更新目录…" : "按已保存配置更新目录"}</Button>}
        </div>
        {!ready && <p className="text-sm text-muted-foreground">获取前请填写接口地址、认证方式和材料。</p>}
        {id && !usesDraft && <p className="text-sm text-muted-foreground">获取使用已保存的连接和认证。</p>}
        {candidates.pending && <p role="status">正在等待上游返回完整模型列表。你可以取消后重新获取。</p>}
        {candidates.canceled && <p role="status">已取消获取模型列表，可以重新获取。</p>}
        {candidates.error && <ErrorNotice error={candidates.error} message={catalogError(candidates.error, "未能获取完整模型列表。")}
          showDetails={showCatalogErrorDetails(candidates.error)} />}
        <MutationNotice data={updated} />
        {updateError && <ErrorNotice error={updateError} message={catalogError(updateError, "未能更新完整目录。")}
          showDetails={showCatalogErrorDetails(updateError)}
          reload={updateUnknown ? () => { void snapshot.refetch(); void client.invalidateQueries({ queryKey: ["publication"] }); } : undefined} />}
        {snapshot.error && <ErrorNotice error={snapshot.error} message={catalogError(snapshot.error, "暂时无法核实已存目录。")}
          reload={() => void snapshot.refetch()} />}
        {(snapshot.data?.refresh.state === "refresh_failed" ||
          (saved && updateError instanceof APIError && updateError.problem.code === "catalog_fetch_failed")) && <p role="status">
          {saved ? "目录刷新失败，保留上次完整名单。" : "目录刷新失败。"}
        </p>}
        {snapshot.data?.refresh.last_success_at && <p className="text-muted-foreground">
          最近完整更新 <DateTime value={snapshot.data.refresh.last_success_at} />
        </p>}
        {snapshot.data?.state === "absent" && <p>尚无已保存的完整目录。总数未知。</p>}
        {candidateList && <details className="field-group" open>
          <summary><strong>从本次候选添加手工模型</strong><span>{candidateList.length} 项</span></summary>
          <div className="field-group-content"><ManualCandidates models={candidateList} adopted={manual} onAdopt={adopt} /></div>
        </details>}
        <Field label="采纳上游目录">
          <select data-field={"model_access." + family} value={filter?.mode ?? ""} onChange={(event) => {
            const mode = event.target.value as CatalogFilter["mode"] | "";
            onChange({ ...access, catalog_filter: mode ? { mode } : undefined, auto_update: mode ? access.auto_update : false });
          }}>
            <option value="">不采纳目录</option><option value="all">采纳全部</option><option value="selected">仅采纳勾选项</option><option value="regex">按正则采纳</option>
          </select>
        </Field>
        <label className="checkbox">
          <input type="checkbox" checked={!!access.auto_update} disabled={!filter}
            onChange={(event) => onChange({ ...access, auto_update: event.target.checked })} />
          自动更新列表
        </label>
        <p className="text-sm text-muted-foreground">
          {filter ? access.auto_update ? "保存后后台开始更新目录，随后定时更新。" : "自动更新关闭时，继续使用最近一次完整目录。"
            : "选择目录采纳方式后可开启自动更新。"}
        </p>
        {filter && !id && <p className="text-sm text-muted-foreground">保存目录采纳规则后，可在凭据详情手动更新目录或由自动更新获取。</p>}
        {filter?.mode === "regex" && <div className="form-grid">
          <Field label="只保留匹配" hint="默认区分大小写，可加 (?i)。">
            <input data-field={"model_access." + family + ".catalog_filter.include"} value={filter.include ?? ""}
              onChange={(event) => onChange({ ...access, catalog_filter: { ...filter, include: event.target.value } })} />
          </Field>
          <Field label="从目录排除匹配" hint="留空时跳过此条件。">
            <input data-field={"model_access." + family + ".catalog_filter.exclude"} value={filter.exclude ?? ""}
              onChange={(event) => onChange({ ...access, catalog_filter: { ...filter, exclude: event.target.value } })} />
          </Field>
        </div>}
        {filter && <details className="field-group">
          <summary><strong>目录排除项</strong><span>{excluded.length} 项</span></summary>
          <div className="field-group-content">
            <Field label="排除的目录模型 ID" hint="每行一个完整 ID。同名的手工模型仍参与映射。">
              <StringRows value={excluded} onChange={(models) => onChange({ ...access, catalog_exclude: models })} />
            </Field>
          </div>
        </details>}
        {directory && <details className="field-group" open={filter?.mode === "selected" || undefined}>
          <summary><strong>{candidateList ? "本次候选目录" : "已存完整目录"}</strong><span>{directory.length} 项</span></summary>
          <div className="field-group-content">
            <ModelList title={candidateList ? "本次候选目录" : "已存完整目录"} models={directory}
              selected={filter?.mode === "selected" ? selectedIDs : undefined} excluded={filter ? excludedIDs : undefined}
              actions={filter ? (model) => <>
                {filter.mode === "selected" && <ModelChoice model={model} action="采纳" checked={selectedIDs.has(model)}
                  onChange={(checked) => choose([model], checked)} />}
                <ModelChoice model={model} action="排除目录项" checked={excludedIDs.has(model)} onChange={(checked) => exclude([model], checked)} />
              </> : undefined}
              pageAction={filter?.mode === "selected" ? (visible) => <Button variant="outline" onClick={() => choose(visible, true)}>采纳本页</Button> : undefined} />
          </div>
        </details>}
        {filter?.mode === "selected" && <p role="status" className="text-sm text-muted-foreground">
          已勾选 {selected.length} 项{directory && missing.length > 0 && " · " + missing.length + " 项暂未出现在目录"}
        </p>}
        {filter?.mode === "selected" && missing.length > 0 && <details className="field-group">
          <summary><strong>查看目录外已勾选项</strong></summary>
          <div className="field-group-content"><ModelList title="目录外已勾选项" models={missing} actions={(model) =>
            <ModelChoice model={model} action="采纳" checked onChange={(checked) => choose([model], checked)} />} /></div>
        </details>}
        {filter && <DirectoryFilterPreview family={family} access={access} credential={id} snapshot={candidateList ? undefined : saved}
          draft={candidates.data} reload={id ? () => void snapshot.refetch() : undefined} />}
      </div>
    </details>
  </fieldset>;
}

function DirectoryFilterPreview({ family, access, credential, snapshot, draft, reload }: {
  family: Protocol; access: ModelAccess; credential: string; snapshot?: CatalogSnapshot; draft?: DraftCatalog; reload?: () => void;
}) {
  const input = useMemo(() => ({
    native_interface: family, model_access: modelAccessPayload(access), include_models: true,
    credential_id: snapshot?.snapshot_id ? credential : undefined,
    snapshot_id: snapshot?.snapshot_id,
    models: draft?.models ?? (snapshot?.snapshot_id ? undefined : snapshot?.models),
  }), [family, access, credential, snapshot, draft]);
  const preview = useReadPreview<typeof input, FilterPreview>("/upstream-models/filter-preview", input);
  return <div className="grid min-w-0 gap-2">
    <div><Button variant="outline" disabled={preview.pending} onClick={() => void preview.load()}>预览目录采纳与模型名单</Button></div>
    {preview.pending && <p role="status">正在计算完整目录预览…</p>}
    {preview.error && <ErrorNotice error={preview.error} message={catalogError(preview.error, "暂时无法计算目录预览。", true)}
      reload={preview.error instanceof APIError && preview.error.status === 409 ? reload : undefined} />}
    {preview.data?.state === "absent" && <p role="status">尚无完整目录，目录采纳数量未知。</p>}
    {preview.data?.state === "available" && <>
      <p role="status">{draft ? "本次候选预览" : "完整目录预览"} · 目录采纳 {preview.data.matched_total} 项 · 合并名单 {preview.data.effective_total} 项</p>
      {preview.data.matched_models && <details className="field-group">
        <summary><strong>查看规则命中</strong></summary>
        <div className="field-group-content"><ModelList title="规则命中名单" models={preview.data.matched_models} /></div>
      </details>}
      {preview.data.effective_models && <details className="field-group">
        <summary><strong>查看合并后的模型名单</strong></summary>
        <div className="field-group-content"><ModelList title="合并模型名单" models={preview.data.effective_models} /></div>
      </details>}
    </>}
  </div>;
}
