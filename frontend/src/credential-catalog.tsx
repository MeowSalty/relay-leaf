import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useEffect, useId, useMemo, useRef, useState, type ClipboardEvent } from "react";
import { Check, Plus, RefreshCw, Search, SlidersHorizontal, X } from "lucide-react";
import { api, APIError, type MutationResult } from "./api";
import {
  hasBearerMaterialWhitespace, modelAccessPayload,
  type CatalogFilter, type ConcreteAuthentication, type EffectiveAuthenticationIssue, type ModelAccess, type Protocol,
} from "./configuration";
import { ProblemModal, notifyMutation, useProblemModal } from "./feedback";
import { Badge, Button, DateTime, Empty, ErrorNotice, Field } from "./ui";

const empty: string[] = [];
const pageSize = 25;

function withChoices(values: string[], ids: string[], checked: boolean) {
  if (checked) return [...new Set([...values, ...ids])];
  const removed = new Set(ids);
  return values.filter((id) => !removed.has(id));
}

function parseModelIDs(raw: string): string[] {
  return [...new Set(raw.split(/[\s,，;；]+/).map((s) => s.trim()).filter(Boolean))];
}

function pasteMultilineIDs(event: ClipboardEvent<HTMLInputElement>, current: string, setValue: (next: string) => void) {
  const text = event.clipboardData.getData("text");
  if (!/[\r\n]/.test(text)) return;
  event.preventDefault();
  const normalized = text.replace(/[\r\n]+/g, ", ");
  const input = event.currentTarget;
  const start = input.selectionStart ?? current.length;
  const end = input.selectionEnd ?? current.length;
  setValue(current.slice(0, start) + normalized + current.slice(end));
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
  ["invalid_proxy_id", "所选出站代理编号格式无效，请在上游接入中重新选择网络出口。"],
  ["proxy_not_found", "所选出站代理不存在或已被删除，请在上游接入中重新选择网络出口。"],
  ["invalid_authentication", "请检查接口认证方式（或所属上游该接口的默认认证）。使用自定义 Header 时，请填写有效的名称和前缀。"],
  ["invalid_material", "请填写有效的认证材料。使用或继承 Bearer 认证时，材料应为单个不含空白字符的 token。"],
  ["missing_connection", "请在所属上游配置此接口的连接地址。"],
  ["missing_authentication", "该接口尚未获得有效认证：请绑定此接口并在上游设置默认认证，或在此凭据中单独覆盖认证方式后保存。"],
  ["upstream_disabled", "所属上游已停用。请启用后再获取模型列表。"],
  ["credential_disabled", "此凭据已停用。请启用后再获取模型列表。"],
  ["missing_catalog_filter", "请先选择目录采纳方式并保存，再更新持久目录快照。"],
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
    case "upstream_unreachable": return "无法连接上游目录。请检查接口地址、所选出站代理、网络和 TLS 证书。";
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
          ?? (filter ? "请检查目录筛选声明、正则语法和排除项。" : fallback);
      }
      case "conflict": return "目录快照已更新，请重新读取后预览。";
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
  ["none", "不使用目录"],
  ["all", "全部目录"],
  ["exclude", "排除部分"],
  ["selected", "仅选部分"],
  ["regex", "正则匹配"],
] as const;
type Range = typeof ranges[number][0];

type WorkbenchSubset = "all" | "manual" | "selected" | "excluded";

export function CredentialCatalogFields({ id, family, access, savedAccess, onChange, authentication, authIssue, material, baseURL, proxyId, problem }: {
  id: string; family: Protocol; access: ModelAccess; savedAccess?: ModelAccess; onChange: (access: ModelAccess) => void;
  authentication?: ConcreteAuthentication; authIssue?: EffectiveAuthenticationIssue | "incomplete_header";
  material?: string; baseURL: string; proxyId?: string | null; problem?: { field?: string };
}) {
  const client = useQueryClient();
  const uid = useId();
  const [updateError, setUpdateError] = useState<Error>();
  const [updating, setUpdating] = useState(false);
  const updatingRef = useRef(false);
  const [snapshotChecked, setSnapshotChecked] = useState(false);
  const [editExclusions, setEditExclusions] = useState(() => (access.catalog_exclude?.length ?? 0) > 0 && access.catalog_filter?.mode === "all");
  const [showExclusions, setShowExclusions] = useState(false);
  const [showManual, setShowManual] = useState(false);
  const [manualID, setManualID] = useState("");
  const [excludeID, setExcludeID] = useState("");
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [search, setSearch] = useState("");
  const [subsetView, setSubsetView] = useState<WorkbenchSubset>("all");
  const [page, setPage] = useState(0);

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
  const effectiveProxyId = proxyId || null;
  const draftRequest = useMemo(() => ({
    native_interface: family,
    base_url: baseURL,
    catalog_path: access.catalog_path,
    proxy_id: effectiveProxyId,
    authentication,
    material,
  }), [family, baseURL, access.catalog_path, effectiveProxyId, authentication, material]);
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

  // Prefer fresh candidate preview when explicitly fetched in draft/preview, otherwise stored snapshot D.
  const directory = candidateList ?? saved?.models;
  const savedIDs = useMemo(() => new Set(saved?.models ?? empty), [saved?.models]);
  const candidateIDs = useMemo(() => new Set(candidateList ?? empty), [candidateList]);
  const directoryIDs = useMemo(() => new Set(directory ?? empty), [directory]);

  // Unified single-table model universe (no duplicate stacked tables!)
  const rows = useMemo(
    () => [...new Set([...(directory ?? empty), ...(saved?.models ?? empty), ...manual, ...selected])],
    [directory, saved?.models, manual, selected],
  );

  const canUpdate = !!id && !!savedAccess?.catalog_filter;
  const updateUnknown = updateError instanceof APIError && updateError.problem.code === "commit_unknown";
  const problemModal = useProblemModal(updateUnknown ? updateError : undefined);
  const ready = !usesDraft || (
    !!baseURL &&
    !!material &&
    !!authentication &&
    (authentication.mode === "bearer" ? !hasBearerMaterialWhitespace(material) : !!authentication.header_name)
  );
  const field = "model_access." + family;
  const advancedVisible = showAdvanced || !!problem?.field?.startsWith(field + ".catalog_path");
  const range: Range = filter?.mode === "all" && editExclusions ? "exclude" : filter?.mode ?? "none";
  const canStopCatalog = !access.auto_update && excluded.length === 0;

  const previewInput = useMemo(() => ({
    native_interface: family,
    model_access: modelAccessPayload(access),
    include_models: true,
    credential_id: !candidateList && (saved?.snapshot_id || (id && !saved)) ? id || undefined : undefined,
    snapshot_id: !candidateList ? saved?.snapshot_id : undefined,
    models: candidateList ?? (saved && !saved.snapshot_id ? saved.models : undefined),
  }), [family, access, id, saved, candidateList]);
  const preview = useReadPreview<typeof previewInput, FilterPreview>("/upstream-models/filter-preview", previewInput);
  const matchedIDs = useMemo(() => preview.data?.matched_models ? new Set(preview.data.matched_models) : undefined,
    [preview.data?.matched_models]);

  function changeRange(next: Range) {
    if (next === "none" && !canStopCatalog) return;
    if (filter?.mode === "selected") remembered.current.selected = filter;
    if (filter?.mode === "regex") remembered.current.regex = filter;
    const nextFilter = next === "none" ? undefined : next === "exclude" ? { mode: "all" } as const
      : next === "all" ? { mode: "all" } as const : remembered.current[next] ?? { mode: next };
    onChange({ ...access, catalog_filter: nextFilter });
    setEditExclusions(next === "exclude");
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
    if (nextModel) exclusionButtons.current.get(nextModel)?.focus();
  }
  function adoptManual(models: string[]) {
    onChange({ ...access, models: withChoices(manual, models, true) });
  }
  function removeManual(model: string) {
    onChange({ ...access, models: withChoices(manual, [model], false) });
  }
  const newManualIDs = useMemo(() => parseModelIDs(manualID).filter((m) => !manualIDs.has(m)), [manualID, manualIDs]);
  const newExcludeIDs = useMemo(() => parseModelIDs(excludeID).filter((m) => !excludedIDs.has(m)), [excludeID, excludedIDs]);

  function addManual() {
    if (!newManualIDs.length) return;
    adoptManual(newManualIDs);
    setManualID("");
    setShowManual(false);
    manualButton.current?.focus();
  }
  function addExclusion() {
    if (!filter || !newExcludeIDs.length) return;
    exclude(newExcludeIDs, true);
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
    setSnapshotChecked(false);
    try {
      const result = await api<MutationResult>(path + "/refresh-models", {
        method: "POST", body: { native_interface: family, adopt_catalog: true },
      });
      notifyMutation(result, { title: "已刷新上游模型目录", dedupeKey: `catalog-refresh-${id}-${family}` });
      stored.clear();
      await client.invalidateQueries({ queryKey: ["publication"] });
    } catch (error) {
      setUpdateError(error instanceof Error ? error : new Error(String(error)));
      if (error instanceof APIError && error.status === 401) void client.invalidateQueries({ queryKey: ["session"] });
    } finally {
      await snapshot.refetch();
      updatingRef.current = false;
      setUpdating(false);
    }
  }

  function modelSourceLabel(model: string) {
    const inSaved = savedIDs.has(model);
    const inCandidate = candidateIDs.has(model);
    const hand = manualIDs.has(model);
    if ((inSaved || inCandidate) && hand) {
      return inSaved ? "目录快照 + 手动" : "在线预览 + 手动";
    }
    if (inSaved) return candidateList && !inCandidate ? "已存快照（新预览未见）" : "目录快照";
    if (inCandidate) return "在线预览";
    if (hand) return "手动添加";
    return directory ? "已勾选（当前目录暂缺）" : "已勾选（待核实目录）";
  }

  function modelEffectiveBadge(model: string): { tone: "good" | "warn" | "danger" | "neutral"; text: string; dot?: boolean } {
    const hand = manualIDs.has(model);
    const inDirectory = directoryIDs.has(model);
    const excludedHere = excludedIDs.has(model);
    const chosen = selectedIDs.has(model);

    if (!filter) {
      return hand
        ? { tone: "good", text: "已纳入（手动）" }
        : { tone: "neutral", text: "未纳入", dot: false };
    }
    if (!inDirectory) {
      if (hand) return { tone: "good", text: "已纳入（手动）" };
      if (chosen) {
        return {
          tone: "warn",
          text: (directory ? "已勾选 · 目录暂缺" : "已勾选 · 目录待获取") + (excludedHere ? " · 已排除" : ""),
        };
      }
      return { tone: "neutral", text: "不在当前目录", dot: false };
    }
    if (excludedHere) {
      if (hand) return { tone: "good", text: "已纳入（手动）" };
      return { tone: "danger", text: "已排除", dot: false };
    }
    if (filter.mode === "selected") {
      if (chosen) return { tone: "good", text: "已纳入" };
      return hand ? { tone: "good", text: "已纳入（手动）" } : { tone: "neutral", text: "未勾选", dot: false };
    }
    if (filter.mode === "regex") {
      if (!matchedIDs) {
        return hand ? { tone: "good", text: "已纳入（手动）" } : { tone: "warn", text: "待预览" };
      }
      if (matchedIDs.has(model)) {
        return { tone: "good", text: "已纳入" };
      }
      return hand ? { tone: "good", text: "已纳入（手动）" } : { tone: "neutral", text: "未命中", dot: false };
    }
    return { tone: "good", text: "已纳入" };
  }

  // Filtering and pagination for the unified single table
  const needle = search.trim().toLowerCase();
  const activeSubsetSet = subsetView === "manual" ? manualIDs
    : subsetView === "selected" && filter?.mode === "selected" ? selectedIDs
    : subsetView === "excluded" && excluded.length > 0 ? excludedIDs
    : undefined;
  const effectiveSubset = activeSubsetSet ? subsetView : "all";

  const filteredRows = useMemo(() => (needle || activeSubsetSet)
    ? rows.filter((model) => (!activeSubsetSet || activeSubsetSet.has(model)) && (!needle || model.toLowerCase().includes(needle)))
    : rows, [rows, needle, activeSubsetSet]);

  const totalPages = Math.max(1, Math.ceil(filteredRows.length / pageSize));
  const currentPage = Math.min(page, totalPages - 1);
  const start = currentPage * pageSize;
  const visibleRows = filteredRows.slice(start, start + pageSize);

  return <section className="credential-catalog" aria-label="模型目录">
    <div className="credential-catalog-heading">
      <div>
        <h3>模型目录</h3>
        <p>为公开模型映射提供可发现的实际 model ID，并作为请求配置「仅凭据已采纳名单」直通模式的精确匹配名单（直通模式由请求配置单独设定：关闭 / 仅凭据名单 / 任意模型）。</p>
      </div>
    </div>

    {/* 1. Unified Source Status & Online Fetch/Refresh Bar */}
    <div className="catalog-source">
      <div className="min-w-0 space-y-0.5">
        <div className="flex flex-wrap items-center gap-2">
          <strong className="text-[13px]">
            {saved
              ? `已存目录快照 · ${saved.models.length} 项`
              : candidateList
                ? `在线预览 · ${candidateList.length} 项`
                : snapshot.isLoading
                  ? "正在读取已存目录…"
                  : "尚无目录快照"}
          </strong>
          {candidateList && saved && <Badge tone="warn" dot={false}>当前展示在线预览 {candidateList.length} 项</Badge>}
          {snapshot.data?.refresh.state === "refresh_failed" && <Badge tone="warn">上次刷新失败（保留既有快照）</Badge>}
        </div>
        <p role="status" className="text-xs text-muted-foreground">
          手动添加 <strong className="mono-num text-foreground">{manual.length}</strong> 项
          {filter && <> · 已排除 <strong className="mono-num text-foreground">{excluded.length}</strong> 项</>}
          {snapshot.data?.refresh.last_success_at && <> · 上次刷新 <DateTime value={snapshot.data.refresh.last_success_at} /></>}
        </p>
      </div>

      <div className="flex flex-wrap items-center gap-2.5">
        <label className="checkbox text-xs" title={!filter ? "选择目录范围后可开启自动更新" : undefined}>
          <input type="checkbox" checked={!!access.auto_update} disabled={!filter}
            onChange={(event) => onChange({ ...access, auto_update: event.target.checked })} />
          自动更新
        </label>

        {canUpdate && !usesDraft && (
          <Button variant="outline" disabled={updating || (updateUnknown && !snapshotChecked)} onClick={() => void updateSaved()}>
            <RefreshCw size={13} className={updating ? "animate-spin" : ""} />
            {updating ? "正在刷新目录…" : "刷新目录"}
          </Button>
        )}

        {(!canUpdate || usesDraft || candidateList !== undefined) && (
          <Button ref={fetchButton} variant="outline" disabled={!ready || updating || candidates.pending} onClick={() => void candidates.load()}>
            <RefreshCw size={13} className={candidates.pending ? "animate-spin" : ""} />
            {candidates.pending ? "正在获取预览…" : candidateList ? "重新获取预览" : "获取目录预览"}
          </Button>
        )}

        {canUpdate && !usesDraft && candidateList === undefined && (
          <Button ref={fetchButton} variant="quiet" disabled={updating || candidates.pending} onClick={() => void candidates.load()}>
            预览最新目录
          </Button>
        )}

        {candidates.pending && (
          <Button variant="quiet" onClick={() => { candidates.cancel(); fetchButton.current?.focus(); }}>
            取消
          </Button>
        )}
      </div>
    </div>

    {!ready && usesDraft && (
      <p className="text-xs text-muted-foreground">
        {authIssue === "missing_upstream_default"
          ? "提示：所属上游该接口尚未设置默认认证；请先在上游设置默认认证或在此切换为单独覆盖，再点击「获取目录预览」。"
          : authIssue === "missing_upstream_connection"
            ? "提示：所属上游尚未配置此接口连接地址，暂无法获取目录预览。"
            : authIssue === "invalid_bearer_material"
              ? "提示：当前密钥材料含空白字符，与 Bearer 认证不兼容；请修正密钥或切换为自定义 Header 后再获取预览。"
              : authIssue === "incomplete_header"
                ? "提示：请先补全有效的自定义 Header 名称与前缀，再点击「获取目录预览」。"
                : "提示：填写有效接口 Base URL、有效认证方式及密钥材料后，可点击「获取目录预览」拉取模型列表。"}
      </p>
    )}
    {!usesDraft && authIssue && (
      <p className="text-xs text-muted-foreground">
        {authIssue === "missing_upstream_default"
          ? "提示：所属上游该接口尚未设置默认认证，在线获取或刷新目录前请先在上游补充默认认证或切换为单独覆盖。"
          : authIssue === "invalid_bearer_material"
            ? "提示：当前密钥材料与 Bearer 认证不兼容，在线获取或刷新目录前请先修正密钥材料或切换为自定义 Header。"
            : authIssue === "missing_upstream_connection"
              ? "提示：所属上游尚未配置此接口连接地址，暂无法在线获取或刷新目录。"
              : "提示：当前接口认证尚未填写完整，补全并保存后可在线刷新目录。"}
      </p>
    )}
    {id && !canUpdate && filter && (
      <p className="text-xs text-muted-foreground">提示：保存当前凭据的目录范围后，即可持久刷新并采用完整目录快照。</p>
    )}
    {!id && filter && (
      <p className="text-xs text-muted-foreground">
        提示：目录范围（{ranges.find(([k]) => k === range)?.[1]}）将随新凭据一并保存{access.auto_update ? "并在后台自动拉取首份快照" : "，保存后可在凭据详情刷新完整快照"}；保存前也可将下方预览条目直接加入手动保留。
      </p>
    )}

    <ProblemModal
      error={updateUnknown ? updateError : undefined}
      open={problemModal.open}
      onDismiss={problemModal.dismiss}
      titleOverride="目录刷新提交结果未知"
      descriptionOverride={snapshotChecked
        ? "已重新读取当前目录快照，原次刷新结果仍保持未知。"
        : "请先核实当前已存目录快照及运行发布状态。"}
      onReload={() => void verify()}
      verifyLabel="核实当前目录"
      extraAction={
        <Link
          to="/$category"
          params={{ category: "publication" }}
          className="button button-outline"
          target="_blank"
          rel="noopener"
        >
          查看发布状态（新标签页）
        </Link>
      }
    />

    {updateError && (updateUnknown ? (!problemModal.open && <div role="alert" className="notice notice-warn">
      <div className="grid min-w-0 gap-2">
        <strong>目录刷新提交结果未知</strong>
        <p>{snapshotChecked ? "已重新读取当前目录快照，原次刷新结果仍保持未知。" : "请先核实当前已存目录快照及运行发布状态。"}</p>
        <div className="form-actions">
          <Button variant="outline" disabled={snapshot.isFetching} onClick={() => void verify()}>核实当前目录</Button>
          <Link to="/$category" params={{ category: "publication" }} className="button button-quiet"
            target="_blank" rel="noopener">查看发布状态（新标签页）</Link>
        </div>
      </div>
    </div>) : <ErrorNotice error={updateError} message={catalogError(updateError, "未能刷新完整目录。")}
      showDetails={showCatalogErrorDetails(updateError)} />)}

    {snapshot.error && <ErrorNotice error={snapshot.error} message={catalogError(snapshot.error, "暂时无法核实已存目录。")}
      reload={() => void snapshot.refetch()} />}

    {candidates.canceled && <p role="status" className="text-xs text-muted-foreground">已取消本次在线获取，可随时重新发起。</p>}
    {candidates.error && <ErrorNotice error={candidates.error} message={catalogError(candidates.error, "未能获取完整模型列表。")}
      showDetails={showCatalogErrorDetails(candidates.error)} />}

    {/* 2. Single Segmented Range Picker + Quick Exclusion & Manual Add Strip */}
    <div className="flex flex-wrap items-center justify-between gap-2.5" data-field={field + ".catalog_filter"} tabIndex={-1}>
      <div className="flex flex-wrap items-center gap-1.5" role="group" aria-label="目录范围">
        <span className="text-xs font-medium text-muted-foreground">目录范围：</span>
        {ranges.map(([key, label]) => {
          const active = range === key;
          const disabled = key === "none" && !canStopCatalog;
          const suffix = key === "all" && directory ? ` (${directory.length})`
            : key === "selected" && selected.length > 0 ? ` (${selected.length})`
            : "";
          return <Button
            key={key}
            variant={active ? "default" : "outline"}
            className="min-h-7.5 px-2.5 py-1 text-xs"
            aria-pressed={active}
            disabled={disabled}
            title={disabled ? "切回不使用目录前，请先关闭自动更新并清除排除项" : undefined}
            onClick={() => changeRange(key)}
          >
            {label}{suffix}
          </Button>;
        })}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        {excluded.length > 0 && (
          <Button variant="outline" className="min-h-7.5 px-2.5 py-1 text-xs" aria-expanded={showExclusions} aria-controls={uid + "-exclusions"}
            onClick={() => setShowExclusions(!showExclusions)}>
            排除项 {excluded.length}
          </Button>
        )}
        <Button variant="outline" className="min-h-7.5 px-2.5 py-1 text-xs" ref={manualButton} aria-expanded={showManual}
          onClick={() => setShowManual(!showManual)}>
          <Plus size={13} />手动添加模型
        </Button>
      </div>
    </div>

    {filter && !canStopCatalog && (
      <p className="text-xs text-muted-foreground">如需切回「不使用目录」，请先关闭自动更新并清空排除项。</p>
    )}

    {/* Expandable Exclusion Pills Strip */}
    <section id={uid + "-exclusions"} className="catalog-exclusions" aria-label="目录排除项" hidden={!showExclusions || !excluded.length}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-xs font-semibold">已设定的目录排除项（仅扣除目录贡献，不影响手动添加项）：</span>
        <Button variant="quiet" className="min-h-7 px-2 py-0.5 text-xs" onClick={() => removeExclusion()}>清除全部排除项</Button>
      </div>
      <div className="flex flex-wrap gap-1.5">
        {excluded.map((model) => (
          <span key={model} className="badge badge-danger font-mono">
            <span>{model}</span>
            {manualIDs.has(model) && <span className="font-sans opacity-80">（手动保留）</span>}
            <button
              type="button"
              aria-label={"取消排除 " + model}
              className="ml-0.5 inline-grid size-4 place-items-center rounded-full hover:bg-black/10"
              ref={(button) => {
                if (button) exclusionButtons.current.set(model, button);
                else exclusionButtons.current.delete(model);
              }}
              onClick={() => removeExclusion(model)}
            >
              <X size={11} />
            </button>
          </span>
        ))}
      </div>
    </section>

    {/* Expandable Manual Model ID Input */}
    {showManual && (
      <div className="field rounded-[8px] border border-border p-3" style={{ background: "var(--subtle)" }}>
        <label htmlFor={uid + "-manual-id"}>手动添加模型 ID</label>
        <div className="catalog-input-line">
          <input
            id={uid + "-manual-id"}
            autoFocus
            placeholder="例如 deepseek-reasoner, claude-opus-4-6（支持逗号、空格或换行分隔多个）"
            value={manualID}
            onChange={(event) => setManualID(event.target.value)}
            onPaste={(event) => pasteMultilineIDs(event, manualID, setManualID)}
            onKeyDown={(event) => { if (event.key === "Enter" && !event.nativeEvent.isComposing) { event.preventDefault(); addManual(); } }}
          />
          <div className="flex items-center gap-1.5">
            <Button variant="default" disabled={!newManualIDs.length} onClick={addManual}>
              {newManualIDs.length > 1 ? `添加 (${newManualIDs.length})` : "添加"}
            </Button>
            <Button variant="quiet" onClick={() => setShowManual(false)}>收起</Button>
          </div>
        </div>
        <small>手动添加的模型始终参与公开映射发现，不受目录缺失或目录排除影响。</small>
      </div>
    )}

    {/* Regex Filter Inputs */}
    {filter?.mode === "regex" && (
      <div className="grid min-w-0 gap-2.5 rounded-[8px] border border-border p-3" style={{ background: "var(--subtle)" }}>
        <div className="form-grid">
          <Field label="保留匹配正则 (Include)" hint="Go 正则局部匹配，默认区分大小写，可加 (?i)。留空保留全部。">
            <input className="font-mono" placeholder="例如 ^(claude|deepseek|gemini)-" data-field={field + ".catalog_filter.include"} value={filter.include ?? ""}
              onChange={(event) => onChange({ ...access, catalog_filter: { ...filter, include: event.target.value } })} />
          </Field>
          <Field label="排除匹配正则 (Exclude)" hint="命中此正则的目录模型将被剔除；留空跳过。">
            <input className="font-mono" placeholder="例如 preview|legacy" data-field={field + ".catalog_filter.exclude"} value={filter.exclude ?? ""}
              onChange={(event) => onChange({ ...access, catalog_filter: { ...filter, exclude: event.target.value } })} />
          </Field>
        </div>
        <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
          <Button variant="outline" className="min-h-7.5 px-2.5 py-1 text-xs" disabled={preview.pending} onClick={() => void preview.load()}>
            {preview.pending ? "正在预览正则命中…" : "预览正则命中结果"}
          </Button>
          {preview.data?.state === "available" && (
            <span className="text-muted-foreground">
              目录命中 <strong className="mono-num text-foreground">{preview.data.matched_total}</strong> 项 · 合并手动后生效 <strong className="mono-num text-foreground">{preview.data.effective_total}</strong> 项
            </span>
          )}
        </div>
        {preview.error && <ErrorNotice error={preview.error} message={catalogError(preview.error, "正则预览失败，请检查表达式语法。", true)}
          reload={id && preview.error instanceof APIError && preview.error.status === 409 ? () => void snapshot.refetch() : undefined} />}
      </div>
    )}

    {/* 3. ONE Unified Single-Table Model Workbench */}
    <div className="overflow-hidden rounded-[8px] border border-border bg-card">
      <div className="table-toolbar">
        <div className="flex flex-1 flex-wrap items-center gap-2">
          <label className="table-search">
            <Search size={14} />
            <input
              type="search"
              aria-label="搜索模型 ID"
              placeholder="按模型 ID 搜索…"
              value={search}
              onChange={(event) => { setSearch(event.target.value); setPage(0); }}
            />
          </label>
          {rows.length > 0 && (manual.length > 0 || filter?.mode === "selected" || excluded.length > 0) && (
            <select
              aria-label="筛选显示子集"
              className="w-auto max-w-44 text-xs"
              value={effectiveSubset}
              onChange={(event) => { setSubsetView(event.target.value as WorkbenchSubset); setPage(0); }}
            >
              <option value="all">全部条目 ({rows.length})</option>
              {filter?.mode === "selected" && <option value="selected">已勾选 ({selected.length})</option>}
              {excluded.length > 0 && <option value="excluded">已排除 ({excluded.length})</option>}
              {manual.length > 0 && <option value="manual">手动添加 ({manual.length})</option>}
            </select>
          )}
        </div>
        <span role="status" className="mono-num text-xs text-muted-foreground">
          {rows.length === 0 ? "0 项"
            : `${(needle || activeSubsetSet) ? `筛选 ${filteredRows.length} / 总计 ${rows.length} 项` : `共 ${rows.length} 项`}${visibleRows.length > 0 ? ` · 显示 ${start + 1}–${start + visibleRows.length}` : ""}`}
        </span>
      </div>

      {visibleRows.length > 0 ? (
        <div className="table-scroll">
          <table className="data-table">
            <thead>
              <tr>
                <th scope="col">模型调用 ID</th>
                <th scope="col">来源</th>
                <th scope="col">当前生效状态</th>
                <th scope="col" className="text-right">行内操作</th>
              </tr>
            </thead>
            <tbody>
              {visibleRows.map((model) => {
                const eff = modelEffectiveBadge(model);
                const isSelected = selectedIDs.has(model);
                const isExcluded = excludedIDs.has(model);
                const isManual = manualIDs.has(model);
                const inDir = directoryIDs.has(model);

                return <tr key={model}>
                  <td className="font-mono text-xs font-medium break-all">{model}</td>
                  <td className="text-xs text-muted-foreground">{modelSourceLabel(model)}</td>
                  <td><Badge tone={eff.tone} dot={eff.dot ?? true}>{eff.text}</Badge></td>
                  <td className="text-right">
                    <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                      {filter?.mode === "selected" && (inDir || isSelected) && (
                        <Button
                          variant={isSelected ? "outline" : "default"}
                          className="min-h-7 px-2 py-0.5 text-xs"
                          aria-label={(isSelected ? "取消勾选 " : "勾选采纳 ") + model}
                          onClick={() => choose([model], !isSelected)}
                        >
                          {isSelected ? "取消勾选" : <><Check size={12} />勾选采纳</>}
                        </Button>
                      )}

                      {filter && filter.mode !== "selected" && inDir && (
                        <Button
                          variant="outline"
                          className="min-h-7 px-2 py-0.5 text-xs"
                          aria-label={(isExcluded ? "恢复纳入 " : "排除此项 ") + model}
                          onClick={() => exclude([model], !isExcluded)}
                        >
                          {isExcluded ? "恢复纳入" : "排除此项"}
                        </Button>
                      )}

                      {isManual ? (
                        <Button
                          variant="quiet"
                          className="min-h-7 px-2 py-0.5 text-xs"
                          aria-label={"移除手动项 " + model}
                          onClick={() => removeManual(model)}
                        >
                          移除手动项
                        </Button>
                      ) : (!saved || !filter) && (
                        <Button
                          variant="outline"
                          className="min-h-7 px-2 py-0.5 text-xs"
                          aria-label={"手动保留 " + model}
                          onClick={() => adoptManual([model])}
                        >
                          手动保留
                        </Button>
                      )}
                    </div>
                  </td>
                </tr>;
              })}
            </tbody>
          </table>
        </div>
      ) : (
        <Empty>
          {needle || activeSubsetSet
            ? "没有匹配当前搜索或筛选条件的模型 ID。"
            : "当前暂无模型条目；可点击上方「获取目录预览」拉取模型目录，或点击「手动添加模型」直接添加。"}
        </Empty>
      )}

      {(totalPages > 1 || (visibleRows.length > 0 && (filter?.mode === "selected" || !filter || !saved))) && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border px-4 py-2.5 text-xs">
          <div className="flex flex-wrap items-center gap-2">
            {totalPages > 1 && <>
              <Button variant="outline" className="min-h-7.5 px-2.5 py-1 text-xs" disabled={currentPage === 0} onClick={() => setPage(currentPage - 1)}>上一页</Button>
              <span className="mono-num text-muted-foreground">第 {currentPage + 1} / {totalPages} 页</span>
              <Button variant="outline" className="min-h-7.5 px-2.5 py-1 text-xs" disabled={currentPage + 1 >= totalPages} onClick={() => setPage(currentPage + 1)}>下一页</Button>
            </>}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {filter?.mode === "selected" && visibleRows.some((m) => directoryIDs.has(m) && !selectedIDs.has(m)) && (
              <Button variant="outline" className="min-h-7.5 px-2.5 py-1 text-xs"
                onClick={() => choose(visibleRows.filter((m) => directoryIDs.has(m)), true)}>
                勾选本页目录项
              </Button>
            )}
            {(!filter || !saved) && visibleRows.some((m) => !manualIDs.has(m)) && (
              <Button variant="outline" className="min-h-7.5 px-2.5 py-1 text-xs"
                onClick={() => adoptManual(visibleRows)}>
                本页手动保留
              </Button>
            )}
          </div>
        </div>
      )}
    </div>

    {/* 4. Compact Server Preview & Advanced Directory Settings */}
    <div className="flex flex-wrap items-center justify-between gap-2 pt-1 text-xs">
      <div className="flex flex-wrap items-center gap-2">
        <Button variant="quiet" className="min-h-7.5 px-2 py-1 text-xs" aria-expanded={advancedVisible} onClick={() => setShowAdvanced(!showAdvanced)}>
          <SlidersHorizontal size={13} />{advancedVisible ? "收起目录高级设置" : "目录高级设置"}
        </Button>
        {filter && preview.data?.state === "available" && (
          <span role="status" className="text-muted-foreground">
            {saved || previewInput.credential_id ? "生效预览" : "候选预览"}：目录贡献 <strong className="mono-num text-foreground">{preview.data.matched_total}</strong> 项 · 合并生效 <strong className="mono-num text-foreground">{preview.data.effective_total}</strong> 项
          </span>
        )}
        {filter && preview.data?.state === "absent" && (
          <span role="status" className="text-muted-foreground">尚无目录快照，当前仅手动添加 {manual.length} 项参与映射。</span>
        )}
      </div>
    </div>

    {advancedVisible && (
      <div className="grid min-w-0 gap-3 rounded-[8px] border border-border p-3.5" style={{ background: "var(--subtle)" }}>
        <div className="form-grid">
          <Field label="自定义模型列举路径" hint="留空时自动采用该原生协议的标准模型列举路径（如 /v1/models）。">
            <input data-field={field + ".catalog_path"} placeholder="留空使用默认路径" value={access.catalog_path ?? ""}
              onChange={(event) => onChange({ ...access, catalog_path: event.target.value || undefined })} />
          </Field>
          <div className="field">
            <label htmlFor={uid + "-exclude-id"}>预置目录排除项</label>
            <div className="catalog-input-line">
              <input
                id={uid + "-exclude-id"}
                placeholder="输入要排除的模型 ID（支持逗号、空格或换行分隔多个）"
                value={excludeID}
                onChange={(event) => setExcludeID(event.target.value)}
                onPaste={(event) => pasteMultilineIDs(event, excludeID, setExcludeID)}
                onKeyDown={(event) => { if (event.key === "Enter" && !event.nativeEvent.isComposing) { event.preventDefault(); addExclusion(); } }}
              />
              <Button variant="outline" disabled={!filter || !newExcludeIDs.length} onClick={addExclusion}>
                {newExcludeIDs.length > 1 ? `添加排除 (${newExcludeIDs.length})` : "添加排除"}
              </Button>
            </div>
            <small>可在目录拉取前预先登记需排除的目录模型 ID。</small>
          </div>
        </div>
        {filter && (
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="outline" className="min-h-8 text-xs" disabled={preview.pending} onClick={() => void preview.load()}>
              {preview.pending ? "正在预览生效数量…" : "预览生效数量"}
            </Button>
            {preview.error && filter.mode !== "regex" && (
              <ErrorNotice error={preview.error} message={catalogError(preview.error, "暂时无法计算目录预览。", true)}
                reload={id && preview.error instanceof APIError && preview.error.status === 409 ? () => void snapshot.refetch() : undefined} />
            )}
          </div>
        )}
      </div>
    )}
  </section>;
}
