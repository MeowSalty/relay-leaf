import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ClipboardEvent } from "react";
import { Check, Plus, RefreshCw, Search, SlidersHorizontal, X } from "lucide-react";
import {
  APIError, adoptCredentialRefreshModels, credentialCatalogModelsQuery, credentialCatalogStatusQuery,
  previewUpstreamFilter, previewUpstreamModels,
  type CatalogFilter, type CatalogSnapshot, type FilterPreview, type ModelAccess, type ProblemDetails,
  type Protocol, type UpstreamAuthMode, type UpstreamCatalogPreview,
  type UpstreamFilterPreviewRequest, type UpstreamModelsPreviewResult,
} from "./api";
import {
  hasBearerMaterialWhitespace, modelAccessPayload,
  type ConcreteAuthentication, type EffectiveAuthenticationIssue,
} from "./configuration";
import { ProblemModal, notifyMutation, useProblemModal } from "./feedback";
import { Badge, Button, catalogParameterErrors, DateTime, Empty, ErrorNotice, Field } from "./ui";

const empty: string[] = [];
const pageSize = 25;
const refreshWatchMs = 90_000;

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

const catalogInputMessages = new Map([
  ...Object.entries(catalogParameterErrors),
  ["invalid_native_interface", "请选择支持模型列举的原生接口。"],
  ["invalid_base_url", "请填写有效的接口 Base URL。"],
  ["invalid_catalog_path", "请检查模型列举路径，或留空使用默认路径。"],
  ["invalid_proxy_id", "所选出站代理编号格式无效，请在上游接入中重新选择网络出口。"],
  ["proxy_not_found", "所选出站代理不存在或已被删除，请在上游接入中重新选择网络出口。"],
  ["invalid_authentication", "请检查接口认证方式（或所属上游该接口的默认认证）。使用自定义 Header 时，请填写有效的名称和前缀。"],
  ["invalid_material", "请填写有效的 API 密钥；使用或继承 Bearer 认证时不能包含空白字符。"],
  ["missing_connection", "请在所属上游配置此接口的连接地址。"],
  ["missing_authentication", "该接口尚未获得有效认证：请绑定此接口并在上游设置默认认证，或在此凭据中单独覆盖认证方式后保存。"],
  ["upstream_disabled", "所属上游已停用。请启用后再获取模型列表。"],
  ["credential_disabled", "此凭据已停用。请启用后再获取模型列表。"],
  ["missing_catalog_filter", "请先选择模型范围并保存，再刷新已保存目录。"],
]);

function catalogFetchMessage(details: ProblemDetails | undefined, fallback: string) {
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
    const details = error.problem.details;
    switch (error.problem.code) {
      case "authentication_required": return "请重新登录管理账号。";
      case "catalog_fetch_failed": return catalogFetchMessage(details, fallback);
      case "invalid_input": {
        const reason = details?.reason;
        return (reason ? catalogInputMessages.get(reason) : undefined)
          ?? (filter ? "请检查模型范围、正则语法和排除项。" : fallback);
      }
      case "conflict": return details?.reason === "catalog_changed"
        ? "目录来源或预览已变化，请核实当前配置并刷新预览。"
        : "已保存目录已更新，请重新读取后再预览。";
      case "not_found": return "找不到所属凭据。";
      case "network": return "无法连接管理服务。";
    }
  }
  return fallback;
}

function showCatalogErrorDetails(error: Error) {
  if (!(error instanceof APIError)) return true;
  if (error.problem.code === "catalog_fetch_failed") return false;
  const reason = error.problem.details?.reason;
  return error.problem.code !== "invalid_input" || !reason || !catalogInputMessages.has(reason);
}

// Invalidate data as soon as its input changes, including changes before the abort effect runs.
function useReadPreview<Result>(fetcher: (signal: AbortSignal) => Promise<Result>, source: object, active: boolean) {
  const client = useQueryClient();
  const controller = useRef<AbortController | null>(null);
  const [response, setResponse] = useState<{ source: object; data?: Result; error?: Error; pending?: boolean; canceled?: boolean }>();
  // The editor stays mounted across saves. Release stale inputs, including draft credentials.
  if (response && response.source !== source) setResponse(undefined);
  useLayoutEffect(() => () => controller.current?.abort(), [source]);
  useLayoutEffect(() => {
    if (!active && response?.pending) {
      controller.current?.abort();
      setResponse(undefined);
    }
  }, [active, response]);
  async function load() {
    controller.current?.abort();
    const active = new AbortController();
    controller.current = active;
    setResponse({ source, pending: true });
    try {
      const data = await fetcher(active.signal);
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

type CatalogPairs = NonNullable<ModelAccess["catalog_headers"]>;

function CatalogRequestPairs({ field, label, example, pairs = [], onChange, errorField, errorMessage }: {
  field: string; label: string; example: string; pairs?: CatalogPairs; onChange: (pairs?: CatalogPairs) => void;
  errorField?: string; errorMessage: string;
}) {
  const group = useRef<HTMLFieldSetElement>(null);
  const focusRow = useRef<number | null>(null);
  const errorID = useId();
  const invalid = errorField === field || errorField?.startsWith(field + ".");
  useEffect(() => {
    const row = focusRow.current;
    if (row === null) return;
    focusRow.current = null;
    (group.current?.querySelectorAll<HTMLInputElement>("input[data-field$='.name']")[row] ?? group.current?.querySelector("button"))?.focus();
  }, [pairs]);

  return <fieldset ref={group} className="@container min-w-0 border-t border-border pt-3" aria-label={label}
    tabIndex={-1} data-field={field} aria-describedby={invalid ? errorID : undefined}>
    <div className="flex flex-wrap items-center justify-between gap-2">
      <span className="text-[13px] font-medium">{label} <span className="mono-num text-xs text-muted-foreground">{pairs.length}/32</span></span>
      <Button size="sm" variant="outline" disabled={pairs.length >= 32}
        onClick={() => {
          focusRow.current = pairs.length;
          onChange([...pairs, { name: "", value: "" }]);
        }}><Plus size={13} />添加{label}</Button>
    </div>
    {pairs.map((pair, index) => (
      <div key={index} className="mt-2 grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-2 @sm:grid-cols-[minmax(0,2fr)_minmax(0,3fr)_auto]">
        {(["name", "value"] as const).map((key) => {
          const path = field + "." + index + "." + key;
          const bad = errorField === path || (key === "name" && errorField === field + "." + index);
          return <input key={key} data-field={path} value={pair[key]} autoComplete="off" spellCheck={false}
            className="col-start-1 @sm:col-auto" aria-label={label + " " + (index + 1) + (key === "name" ? " 名称" : " 值")}
            aria-invalid={bad || undefined} aria-describedby={bad ? errorID : undefined}
            placeholder={key === "name" ? "名称，如 " + example : "值"}
            onChange={(event) => onChange(pairs.map((p, i) => i === index ? { ...p, [key]: event.target.value } : p))} />;
        })}
        <Button variant="quiet-danger" size="sm" className="col-start-2 row-start-1 @sm:col-auto @sm:row-auto"
          aria-label={"删除" + label + " " + (index + 1)} onClick={() => {
            const next = pairs.filter((_, i) => i !== index);
            focusRow.current = Math.max(0, Math.min(index, next.length - 1));
            onChange(next.length ? next : undefined);
          }}><X size={15} /></Button>
      </div>
    ))}
    {invalid && <p role="alert" id={errorID} className="field-error mt-2">{errorMessage}</p>}
  </fieldset>;
}

function catalogParameters(access?: ModelAccess) {
  return JSON.stringify([access?.catalog_path ?? "", access?.catalog_headers ?? [], access?.catalog_query ?? []]);
}

function useCatalogSnapshot(id: string, family: Protocol, active: boolean, automatic: boolean) {
  const enabled = !!id && active;
  const snapshot = useQuery({ ...credentialCatalogModelsQuery(id, family), enabled });
  const refresh = snapshot.data?.refresh;
  const watching = enabled && !!refresh && !snapshot.isFetching && !snapshot.error && (automatic || !!refresh.activity);
  const status = useQuery({
    ...credentialCatalogStatusQuery(id, family),
    enabled: watching,
    refetchInterval: (query) => {
      const elapsed = Date.now() - snapshot.dataUpdatedAt;
      const busy = query.state.data?.activity || refresh?.activity;
      // An unknown result can precede the first automatic job. Once a
      // completed result is visible, only keep polling for actual work.
      if (!busy && refresh?.state !== "unknown") return false;
      if (elapsed >= (busy ? refreshWatchMs : 8_000)) return false;
      return elapsed < 2_000 ? 500 : elapsed < 8_000 ? 2_000 : 5_000;
    },
  });
  const current = watching && status.dataUpdatedAt > snapshot.dataUpdatedAt ? status.data : undefined;
  const { refetch } = snapshot;
  const sawActivity = useRef(false);
  useEffect(() => {
    if (!current || !refresh) return;
    const finished = (refresh.activity || sawActivity.current) && !current.activity;
    sawActivity.current = !!current.activity;
    if (finished || current.last_attempt_at !== refresh.last_attempt_at || current.state !== refresh.state) {
      void refetch();
    }
  }, [current, refresh, refetch]);
  const activity = current ? current.activity : refresh?.activity;
  const watchExpired = !!activity && status.dataUpdatedAt - snapshot.dataUpdatedAt >= refreshWatchMs;
  return { snapshot, activity, watchExpired, statusError: watching && status.error };
}

export function CredentialCatalogFields({
  id, family, access, savedAccess, onChange, authentication, authIssue, material, baseURL, proxyId, problem,
  active, dirty, busy, binding, savedSource, inputVersion, pendingToken, onPendingToken,
}: {
  id: string; family: Protocol; access: ModelAccess; savedAccess?: ModelAccess; onChange: (access: ModelAccess) => void;
  authentication?: ConcreteAuthentication; authIssue?: EffectiveAuthenticationIssue | "incomplete_header";
  material?: string; baseURL: string; proxyId?: string | null; problem?: { field?: string; details?: ProblemDetails };
  active: boolean; dirty: boolean; busy?: boolean;
  binding: UpstreamAuthMode; savedSource: string; inputVersion?: number;
  pendingToken?: string; onPendingToken: (token?: string) => void;
}) {
  const client = useQueryClient();
  const uid = useId();
  const [refreshFailure, setRefreshFailure] = useState<{ error: Error; source: string; lastSuccess?: string }>();
  const [updating, setUpdating] = useState(false);
  const updatingRef = useRef(false);
  const [snapshotChecked, setSnapshotChecked] = useState(false);
  const [editExclusions, setEditExclusions] = useState(() => (access.catalog_exclude?.length ?? 0) > 0 && access.catalog_filter?.mode === "all");
  const [showExclusions, setShowExclusions] = useState(false);
  const [showManual, setShowManual] = useState(false);
  const [manualID, setManualID] = useState("");
  const [excludeID, setExcludeID] = useState("");
  const [advancedVisible, setShowAdvanced] = useState(false);
  const [search, setSearch] = useState("");
  const [subsetView, setSubsetView] = useState<WorkbenchSubset>("all");
  const [page, setPage] = useState(0);

  const fetchButton = useRef<HTMLButtonElement>(null);
  const manualButton = useRef<HTMLButtonElement>(null);
  const exclusionButtons = useRef(new Map<string, HTMLButtonElement>());
  const filter = access.catalog_filter;
  const remembered = useRef<{ selected?: CatalogFilter; regex?: CatalogFilter }>({});

  const manual = access.models ?? empty;
  const selected = filter?.mode === "selected" ? filter.selected ?? empty : empty;
  const excluded = access.catalog_exclude ?? empty;
  const selectedIDs = useMemo(() => new Set(selected), [selected]);
  const excludedIDs = useMemo(() => new Set(excluded), [excluded]);
  const manualIDs = useMemo(() => new Set(manual), [manual]);

  const effectiveProxyId = proxyId || null;
  const { mode, header_name, prefix } = authentication ?? {};
  const draftRequest: UpstreamCatalogPreview = {
    credential_id: id || undefined,
    native_interface: family,
    base_url: baseURL,
    catalog_path: access.catalog_path,
    catalog_headers: access.catalog_headers,
    catalog_query: access.catalog_query,
    proxy_id: effectiveProxyId,
    authentication,
    material,
  };
  const { snapshot, activity, watchExpired, statusError } = useCatalogSnapshot(id, family, active, !!savedAccess?.auto_update);
  const saved: CatalogSnapshot | undefined = snapshot.data?.state === "available" ? snapshot.data : undefined;
  const parameters = catalogParameters(access);
  const sourceKey = JSON.stringify([id, family, baseURL, effectiveProxyId, binding, mode, header_name, prefix, parameters, savedSource]);
  // A change of material invalidates the request without putting the secret in an identifier or cache.
  const source = useMemo(() => ({}), [sourceKey, material, inputVersion, savedAccess]);
  const refreshError = refreshFailure?.error;
  const updateUnknown = refreshError instanceof APIError && refreshError.problem.code === "commit_unknown";
  const updateError = updateUnknown || (refreshFailure?.source === sourceKey &&
    (!saved?.refresh.last_success_at || saved.refresh.last_success_at === refreshFailure.lastSuccess))
    ? refreshError : undefined;
  const candidates = useReadPreview<UpstreamModelsPreviewResult>(
    (signal) => previewUpstreamModels(draftRequest, signal),
    source, active && !busy,
  );
  const candidateList = candidates.data?.models;
  const candidateToken = candidates.data?.preview_token;

  // Prefer a freshly fetched candidate preview over the stored catalog snapshot.
  const directory = candidateList ?? saved?.models;
  const directoryIDs = useMemo(() => new Set(directory ?? empty), [directory]);
  const canKeepManual = candidateList !== undefined || !saved || !filter;

  // Keep explicit choices visible even if they are absent from the new directory.
  const rows = useMemo(
    () => [...new Set([...(directory ?? empty), ...manual, ...selected])],
    [directory, manual, selected],
  );

  const problemModal = useProblemModal(updateUnknown ? updateError : undefined);
  const ready = !!baseURL && (!!material || (!!id && material === undefined)) && !!authentication &&
    (authentication.mode === "bearer" ? !hasBearerMaterialWhitespace(material) : !!authentication.header_name);
  const field = "model_access." + family;
  const range: Range = filter?.mode === "all"
    ? (editExclusions ? "exclude" : "all")
    : filter?.mode === "selected" || filter?.mode === "regex"
      ? filter.mode
      : "none";
  const canStopCatalog = !access.auto_update && excluded.length === 0;

  const previewInput = useMemo<UpstreamFilterPreviewRequest>(() => ({
    native_interface: family,
    model_access: modelAccessPayload(access),
    include_models: true,
    ...(candidateToken ? { preview_token: candidateToken }
      : saved && !saved.snapshot_id ? { models: saved.models }
      : { credential_id: id || undefined, snapshot_id: saved?.snapshot_id }),
  }), [family, access, id, saved, candidateToken]);
  const preview = useReadPreview<FilterPreview>(
    (signal) => previewUpstreamFilter(previewInput, signal),
    previewInput, active && !busy,
  );
  const token = filter ? candidateToken : undefined;
  useLayoutEffect(() => {
    if (pendingToken !== token) onPendingToken(token);
  }, [pendingToken, token, onPendingToken]);
  const tokenField = "catalog_previews." + family;
  const invalidToken = preview.error instanceof APIError && preview.error.problem.details?.reason === "catalog_changed"
    ? preview.error : problem?.details?.reason === "catalog_changed" && problem.field === tokenField ? problem : undefined;
  const [expiredSource, setExpiredSource] = useState<object>();
  useLayoutEffect(() => {
    if (invalidToken) {
      candidates.clear();
      setExpiredSource(source);
    }
  }, [invalidToken]);
  const expired = expiredSource === source;
  const canUpdate = !!id && !dirty && !!savedAccess?.catalog_filter && !candidateList && !candidates.pending && !expired;
  const matchedIDs = useMemo(() => preview.data?.matched_models ? new Set(preview.data.matched_models) : undefined,
    [preview.data?.matched_models]);

  const advanced = useRef<HTMLDivElement>(null);
  const sourceError = candidates.error ?? updateError;
  const previewError = [sourceError, preview.error].find((e) =>
    e instanceof APIError && /(?:^|\.)catalog_(headers|query|path)(?:\.|$)/.test(e.problem.field ?? ""));
  const previewField = previewError instanceof APIError
    ? field + "." + previewError.problem.field?.replace(/^.*\.(?=catalog_)/, "") : undefined;
  const errorField = previewField ?? problem?.field;
  // Render the target before the enclosing credential editor focuses a save error.
  const [lastProblem, setLastProblem] = useState<typeof problem | Error>();
  if (lastProblem !== (previewError ?? problem)) {
    setLastProblem(previewError ?? problem);
    if (errorField?.startsWith(field + ".") && /\.catalog_(headers|query|path)(?:\.|$)/.test(errorField)) setShowAdvanced(true);
  }
  useEffect(() => {
    if (previewField && !advanced.current?.closest("[hidden]")) {
      Array.from(advanced.current?.querySelectorAll<HTMLElement>("[data-field]") ?? [])
        .find((control) => control.dataset.field === previewField)?.focus();
    }
  }, [previewField, previewError]);

  function changeRange(next: Range) {
    if (next === "none" && !canStopCatalog) return;
    if (filter?.mode === "selected") remembered.current.selected = filter;
    if (filter?.mode === "regex") remembered.current.regex = filter;
    const nextFilter: CatalogFilter | undefined = next === "none" ? undefined
      : next === "exclude" || next === "all" ? { mode: "all" }
      : remembered.current[next] ?? { mode: next };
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
    await client.cancelQueries({ queryKey: credentialCatalogModelsQuery(id, family).queryKey });
    const current = await snapshot.refetch();
    await client.invalidateQueries({ queryKey: ["publication"] });
    if (current.isSuccess) setSnapshotChecked(true);
  }
  async function updateSaved() {
    if (!canUpdate || updatingRef.current || (updateUnknown && !snapshotChecked)) return;
    updatingRef.current = true;
    setUpdating(true);
    try {
      setRefreshFailure(undefined);
      setSnapshotChecked(false);
      const result = await adoptCredentialRefreshModels(id, family);
      notifyMutation(result, { title: "已刷新上游模型目录", dedupeKey: `catalog-refresh-${id}-${family}` });
      await client.invalidateQueries({ queryKey: ["publication"] });
    } catch (error) {
      setRefreshFailure({
        error: error instanceof Error ? error : new Error(String(error)), source: sourceKey,
        lastSuccess: saved?.refresh.last_success_at,
      });
      if (error instanceof APIError && error.status === 401) void client.invalidateQueries({ queryKey: ["session"] });
    } finally {
      await client.cancelQueries({ queryKey: credentialCatalogModelsQuery(id, family).queryKey });
      await snapshot.refetch();
      updatingRef.current = false;
      setUpdating(false);
    }
  }

  function modelSourceLabel(model: string) {
    const hand = manualIDs.has(model);
    if (directoryIDs.has(model)) return (candidateList ? "目录预览" : "已保存目录") + (hand ? " + 手动" : "");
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
    if (filter.mode === "selected" && !chosen) {
      return hand ? { tone: "good", text: "已纳入（手动）" } : { tone: "neutral", text: "未勾选", dot: false };
    }
    if (filter.mode === "regex") {
      if (!matchedIDs) {
        return hand ? { tone: "good", text: "已纳入（手动）" } : { tone: "warn", text: "待预览" };
      }
      if (!matchedIDs.has(model)) {
        return hand ? { tone: "good", text: "已纳入（手动）" } : { tone: "neutral", text: "未命中", dot: false };
      }
    }
    if (candidateList) {
      return hand ? { tone: "good", text: "已纳入（手动）" } : { tone: "warn", text: "预览命中 · 待保存" };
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
  const refreshUnknownTitle = "无法确认目录是否刷新成功";
  const waitingForDirectory = !directory && (snapshot.isLoading || !!activity || updating || candidates.pending);

  return <section className="credential-catalog" aria-label="模型目录">
    <div className="credential-catalog-heading">
      <div>
        <h3>模型目录</h3>
        <p>用于公开模型匹配；开启「仅凭据名单直通」时，也决定此凭据允许直通的模型范围。</p>
      </div>
    </div>

    {/* 1. Unified Source Status & Online Fetch/Refresh Bar */}
    <div className="catalog-source" data-field={tokenField} tabIndex={-1}>
      <div className="min-w-0 space-y-0.5">
        <div className="flex flex-wrap items-center gap-2" role="status">
          <strong className="text-[13px]">
            {candidateList
              ? `目录预览 · ${candidateList.length} 项`
              : saved
                ? saved.models.length ? `已保存目录 · ${saved.models.length} 项` : "已保存空目录 · 0 项"
                : snapshot.isLoading
                  ? "正在读取已保存目录…"
                  : snapshot.error ? "已保存目录读取失败" : "尚未保存目录"}
          </strong>
          {candidateList && <Badge tone={filter ? "warn" : "neutral"} dot={false}>
            {filter ? "待随凭据保存" : "仅预览"}
          </Badge>}
          {activity && <Badge tone="warn">{watchExpired ? "已停止跟踪，请重新读取目录"
            : activity === "queued" ? "目录刷新排队中" : "正在刷新目录…"}</Badge>}
          {snapshot.data?.refresh.state === "refresh_failed" && <Badge tone="warn">上次刷新失败{saved && "（继续使用已保存目录）"}</Badge>}
        </div>
        <p role="status" className="text-xs text-muted-foreground">
          手动添加 <strong className="mono-num text-foreground">{manual.length}</strong> 项
          {candidateList && saved && <> · 已保存目录 {saved.models.length} 项</>}
          {filter && <> · 已排除 <strong className="mono-num text-foreground">{excluded.length}</strong> 项</>}
          {snapshot.data?.refresh.last_success_at && <> · 上次成功 <DateTime value={snapshot.data.refresh.last_success_at} /></>}
        </p>
      </div>

      <div className="flex flex-wrap items-center gap-2.5">
        <label className="checkbox text-xs" title={!filter ? "选择模型范围后可开启自动更新" : undefined}>
          <input type="checkbox" checked={!!access.auto_update} disabled={!filter}
            onChange={(event) => onChange({ ...access, auto_update: event.target.checked })} />
          自动更新
        </label>

        {canUpdate ? (
          <Button variant="outline" disabled={updating || !!activity || (updateUnknown && !snapshotChecked)}
            onClick={() => void updateSaved()}>
            <RefreshCw size={13} className={updating ? "animate-spin" : ""} />
            {updating ? "正在刷新目录…" : "刷新目录"}
          </Button>
        ) : (
          <Button ref={fetchButton} variant="outline" disabled={!ready || updating || candidates.pending || busy}
            onClick={() => { setExpiredSource(undefined); void candidates.load(); }}>
            <RefreshCw size={13} className={candidates.pending ? "animate-spin" : ""} />
            {candidates.pending ? "正在获取预览…" : "刷新预览"}
          </Button>
        )}

        {activity && !updating && <Button variant="quiet" disabled={snapshot.isFetching} onClick={() => void snapshot.refetch()}>
          重新读取目录
        </Button>}

        {candidateList && (
          <Button variant="quiet" onClick={() => { candidates.clear(); fetchButton.current?.focus(); }}>
            放弃预览
          </Button>
        )}

        {candidates.pending && (
          <Button variant="quiet" onClick={() => { candidates.cancel(); fetchButton.current?.focus(); }}>
            取消
          </Button>
        )}
      </div>
    </div>

    {expired && <p role="alert" className="text-xs text-warn">目录预览已失效。可重新预览，或直接保存配置。手动添加的模型和筛选设置已保留。</p>}
    {!ready && !canUpdate ? (
      <p className="text-xs text-muted-foreground">
        {authIssue
          ? "请先处理上方认证配置问题，再获取或刷新在线目录。"
          : id && material === "" ? "请填写新密钥或取消更换后再刷新预览。"
          : "填写接口地址与 API 密钥后，可获取目录预览。"}
      </p>
    ) : !canUpdate && !expired && (
      <p className="text-xs text-muted-foreground">
        {candidateList
          ? filter
            ? "保存凭据时将采用完整目录，按当前范围筛选。预览最长保留 30 分钟。"
            : "可手动保留模型，或选择目录范围后随凭据保存完整目录。"
          : "按当前配置获取目录预览，不会保存凭据或更新已保存目录。"}
      </p>
    )}

    <ProblemModal
      error={updateUnknown ? updateError : undefined}
      open={problemModal.open}
      onDismiss={problemModal.dismiss}
      titleOverride={refreshUnknownTitle}
      descriptionOverride={snapshotChecked
        ? "已重新读取当前目录，但仍无法确认刚才那次刷新是否生效。"
        : "与服务端连接中断，请先刷新核实当前已保存的目录内容。"}
      onReload={() => void verify()}
      verifyLabel="重新读取目录"
      extraAction={
        <Link
          to="/$category"
          params={{ category: "publication" }}
          className="button button-outline"
          target="_blank"
          rel="noopener"
        >
          查看运行概览（新标签页）
        </Link>
      }
    />

    {updateError && (updateUnknown ? (!problemModal.open && <div role="alert" className="notice notice-warn">
      <div className="grid min-w-0 gap-2">
        <strong>{refreshUnknownTitle}</strong>
        <p>{snapshotChecked ? "已重新读取当前目录，但仍无法确认刚才那次刷新是否生效。" : "与服务端连接中断，请先刷新核实当前已保存的目录内容。"}</p>
        <div className="form-actions">
          <Button variant="outline" disabled={snapshot.isFetching} onClick={() => void verify()}>重新读取目录</Button>
          <Link to="/$category" params={{ category: "publication" }} className="button button-quiet"
            target="_blank" rel="noopener">查看运行概览（新标签页）</Link>
        </div>
      </div>
    </div>) : <ErrorNotice error={updateError} message={catalogError(updateError, "未能刷新完整目录。")}
      showDetails={showCatalogErrorDetails(updateError)} />)}

    {snapshot.error && <ErrorNotice error={snapshot.error} message={catalogError(snapshot.error, "暂时无法读取已保存目录。")}
      reload={() => void snapshot.refetch()} />}
    {statusError && <ErrorNotice error={statusError} message="暂时无法核实目录刷新进度。" reload={() => void snapshot.refetch()} />}

    {candidates.canceled && <p role="status" className="text-xs text-muted-foreground">已取消本次在线获取，可随时重新发起。</p>}
    {candidates.error && <ErrorNotice error={candidates.error} message={catalogError(candidates.error, "未能获取完整模型列表。")}
      showDetails={showCatalogErrorDetails(candidates.error)} />}

    {/* 2. Single Segmented Range Picker + Quick Exclusion & Manual Add Strip */}
    <div className="flex flex-wrap items-center justify-between gap-2.5" data-field={field + ".catalog_filter"} tabIndex={-1}>
      <div className="flex flex-wrap items-center gap-2">
        <span className="text-xs font-medium text-muted-foreground">模型范围</span>
        <div className="view-switcher" role="group" aria-label="模型范围">
          {ranges.map(([key, label]) => {
            const active = range === key;
            const disabled = key === "none" && !canStopCatalog;
            const suffix = key === "all" && directory ? `（${directory.length}）`
              : key === "selected" && selected.length > 0 ? `（${selected.length}）`
              : "";
            return <button
              key={key}
              type="button"
              data-active={active || undefined}
              aria-pressed={active}
              disabled={disabled}
              title={disabled ? "切回「不使用目录」前，请先关闭自动更新并清空排除项" : undefined}
              onClick={() => changeRange(key)}
            >
              {label}{suffix}
            </button>;
          })}
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-2">
        {excluded.length > 0 && (
          <Button variant="outline" size="sm" aria-expanded={showExclusions} aria-controls={uid + "-exclusions"}
            onClick={() => setShowExclusions(!showExclusions)}>
            排除项 {excluded.length}
          </Button>
        )}
        <Button variant="outline" size="sm" ref={manualButton} aria-expanded={showManual}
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
        <span className="text-xs font-semibold">已排除的目录模型（不影响手动添加的模型）：</span>
        <Button variant="quiet" size="xs" onClick={() => removeExclusion()}>清空排除项</Button>
      </div>
      <div className="flex flex-wrap gap-1.5">
        {excluded.map((model) => (
          <span key={model} className="badge badge-danger font-mono">
            <span>{model}</span>
            {manualIDs.has(model) && <span className="font-sans opacity-80">（手动保留）</span>}
            <button
              type="button"
              aria-label={"取消排除 " + model}
              className="badge-remove"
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
      <div className="field rounded-[var(--radius-md)] border border-border bg-subtle p-3">
        <label htmlFor={uid + "-manual-id"}>手动添加模型 ID</label>
        <div className="catalog-input-line">
          <input
            id={uid + "-manual-id"}
            autoFocus
            placeholder="例如 deepseek-reasoner, claude-opus-4-6"
            value={manualID}
            onChange={(event) => setManualID(event.target.value)}
            onPaste={(event) => pasteMultilineIDs(event, manualID, setManualID)}
            onKeyDown={(event) => { if (event.key === "Enter" && !event.nativeEvent.isComposing) { event.preventDefault(); addManual(); } }}
          />
          <div className="flex items-center gap-1.5">
            <Button variant="default" disabled={!newManualIDs.length} onClick={addManual}>
              {newManualIDs.length > 1 ? `添加（${newManualIDs.length}）` : "添加"}
            </Button>
            <Button variant="quiet" onClick={() => setShowManual(false)}>收起</Button>
          </div>
        </div>
        <small>支持逗号、空格或换行批量输入；手动添加的模型始终生效，不受目录缺失或排除项影响。</small>
      </div>
    )}

    {/* Regex Filter Inputs */}
    {filter?.mode === "regex" && (
      <div className="grid min-w-0 gap-2.5 rounded-[var(--radius-md)] border border-border bg-subtle p-3">
        <div className="form-grid">
          <Field label="保留匹配正则（Include）" hint="Go 正则局部匹配，默认区分大小写，可加 (?i)；留空保留全部。">
            <input className="font-mono" placeholder="例如 ^(claude|deepseek|gemini)-" data-field={field + ".catalog_filter.include"} value={filter.include ?? ""}
              onChange={(event) => onChange({ ...access, catalog_filter: { ...filter, include: event.target.value } })} />
          </Field>
          <Field label="排除匹配正则（Exclude）" hint="命中此正则的目录模型会被剔除；留空跳过。">
            <input className="font-mono" placeholder="例如 preview|legacy" data-field={field + ".catalog_filter.exclude"} value={filter.exclude ?? ""}
              onChange={(event) => onChange({ ...access, catalog_filter: { ...filter, exclude: event.target.value } })} />
          </Field>
        </div>
        <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
          <Button variant="outline" size="sm" disabled={preview.pending} onClick={() => void preview.load()}>
            {preview.pending ? "正在预览正则命中…" : "预览正则命中结果"}
          </Button>
          {preview.data?.state === "available" && (
            <span className="text-muted-foreground">
              目录匹配 <strong className="mono-num text-foreground">{preview.data.matched_total}</strong> 项 · 合并手动后预计纳入 <strong className="mono-num text-foreground">{preview.data.effective_total}</strong> 项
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
              <option value="all">全部条目（{rows.length}）</option>
              {filter?.mode === "selected" && <option value="selected">已勾选（{selected.length}）</option>}
              {excluded.length > 0 && <option value="excluded">已排除（{excluded.length}）</option>}
              {manual.length > 0 && <option value="manual">手动添加（{manual.length}）</option>}
            </select>
          )}
        </div>
        <span role="status" className="mono-num text-xs text-muted-foreground">
          {rows.length === 0 ? waitingForDirectory ? "等待读取目录" : !directory && id ? "目录总数未知" : "0 项"
            : `${(needle || activeSubsetSet) ? `筛选 ${filteredRows.length} / 总计 ${rows.length} 项` : `共 ${rows.length} 项`}${visibleRows.length > 0 ? ` · 显示 ${start + 1}–${start + visibleRows.length}` : ""}`}
        </span>
      </div>

      {visibleRows.length > 0 ? (
        <div className="table-scroll">
          <table className="data-table">
            <thead>
              <tr>
                <th scope="col">模型 ID</th>
                <th scope="col">来源</th>
                <th scope="col">生效状态</th>
                <th scope="col" className="text-right">操作</th>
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
                          size="xs"
                          aria-label={(isSelected ? "取消勾选 " : "勾选采纳 ") + model}
                          onClick={() => choose([model], !isSelected)}
                        >
                          {isSelected ? "取消勾选" : <><Check size={12} />勾选采纳</>}
                        </Button>
                      )}

                      {filter && filter.mode !== "selected" && inDir && (
                        <Button
                          variant="outline"
                          size="xs"
                          aria-label={(isExcluded ? "恢复纳入 " : "排除此项 ") + model}
                          onClick={() => exclude([model], !isExcluded)}
                        >
                          {isExcluded ? "恢复纳入" : "排除此项"}
                        </Button>
                      )}

                      {isManual ? (
                        <Button
                          variant="quiet"
                          size="xs"
                          aria-label={"移除手动项 " + model}
                          onClick={() => removeManual(model)}
                        >
                          移除手动项
                        </Button>
                      ) : canKeepManual && (
                        <Button
                          variant="outline"
                          size="xs"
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
            : watchExpired ? "暂时无法确认刷新结果，请重新读取目录。"
            : waitingForDirectory ? "正在获取目录，完成后会自动更新此列表。"
            : candidateList ? "本次预览返回空目录，可手动添加模型。"
            : directory ? "当前目录为空，可手动添加模型。"
            : "尚无可用目录，可获取完整目录或手动添加模型。"}
        </Empty>
      )}

      {(totalPages > 1 || (visibleRows.length > 0 && (filter?.mode === "selected" || !filter || !saved))) && (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border px-4 py-2.5 text-xs">
          <div className="flex flex-wrap items-center gap-2">
            {totalPages > 1 && <>
              <Button variant="outline" size="sm" disabled={currentPage === 0} onClick={() => setPage(currentPage - 1)}>上一页</Button>
              <span className="mono-num text-muted-foreground">第 {currentPage + 1} / {totalPages} 页</span>
              <Button variant="outline" size="sm" disabled={currentPage + 1 >= totalPages} onClick={() => setPage(currentPage + 1)}>下一页</Button>
            </>}
          </div>
          <div className="flex flex-wrap items-center gap-2">
            {filter?.mode === "selected" && visibleRows.some((m) => directoryIDs.has(m) && !selectedIDs.has(m)) && (
              <Button variant="outline" size="sm"
                onClick={() => choose(visibleRows.filter((m) => directoryIDs.has(m)), true)}>
                勾选本页目录项
              </Button>
            )}
            {canKeepManual && visibleRows.some((m) => !manualIDs.has(m)) && (
              <Button variant="outline" size="sm"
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
        <Button variant="quiet" size="sm" aria-expanded={advancedVisible} onClick={() => setShowAdvanced(!advancedVisible)}>
          <SlidersHorizontal size={13} />{advancedVisible ? "收起高级设置" : "高级设置"}
        </Button>
        {filter && preview.data?.state === "available" && (
          <span role="status" className="text-muted-foreground">
            {candidateList ? "候选预览" : "生效预览"}：目录匹配 <strong className="mono-num text-foreground">{preview.data.matched_total}</strong> 项 · 合并后预计纳入 <strong className="mono-num text-foreground">{preview.data.effective_total}</strong> 项
          </span>
        )}
        {filter && preview.data?.state === "absent" && (
          <span role="status" className="text-muted-foreground">尚未保存目录，当前仅手动添加的 {manual.length} 项生效。</span>
        )}
      </div>
    </div>

    {advancedVisible && (
      <div ref={advanced} className="grid min-w-0 gap-3 rounded-[var(--radius-md)] border border-border bg-subtle p-3.5">
        <div className="form-grid">
          <Field label="自定义模型列表路径" hint="留空自动使用协议默认路径（如 /v1/models）。">
            <input data-field={field + ".catalog_path"} placeholder="留空使用默认路径" value={access.catalog_path ?? ""}
              onChange={(event) => onChange({ ...access, catalog_path: event.target.value || undefined })} />
          </Field>
          <div className="field">
            <label htmlFor={uid + "-exclude-id"}>提前排除</label>
            <div className="catalog-input-line">
              <input
                id={uid + "-exclude-id"}
                placeholder="例如 gpt-4-0314, text-davinci-003"
                value={excludeID}
                onChange={(event) => setExcludeID(event.target.value)}
                onPaste={(event) => pasteMultilineIDs(event, excludeID, setExcludeID)}
                onKeyDown={(event) => { if (event.key === "Enter" && !event.nativeEvent.isComposing) { event.preventDefault(); addExclusion(); } }}
              />
              <Button variant="outline" disabled={!filter || !newExcludeIDs.length} onClick={addExclusion}>
                {newExcludeIDs.length > 1 ? `添加排除（${newExcludeIDs.length}）` : "添加排除"}
              </Button>
            </div>
            <small>支持逗号、空格或换行批量输入，可在拉取目录前提前排除指定模型。</small>
          </div>
        </div>
        <p className="text-xs leading-5 text-muted-foreground">
          额外请求头和查询参数仅用于此凭据在当前接口获取上游模型列表，不随模型调用发送。项目或工作区请与调用侧保持一致。
          <strong className="text-foreground">这些配置以明文保存，请勿填写密钥。</strong>
        </p>
        <CatalogRequestPairs field={field + ".catalog_headers"} label="额外请求头" example="OpenAI-Project"
          pairs={access.catalog_headers} onChange={(catalog_headers) => onChange({ ...access, catalog_headers })}
          errorField={errorField} errorMessage={catalogParameterErrors.invalid_catalog_header} />
        <CatalogRequestPairs field={field + ".catalog_query"} label="查询参数" example="workspace"
          pairs={access.catalog_query} onChange={(catalog_query) => onChange({ ...access, catalog_query })}
          errorField={errorField} errorMessage={catalogParameterErrors.invalid_catalog_query} />
        {filter && (
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="outline" size="sm" disabled={preview.pending} onClick={() => void preview.load()}>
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
