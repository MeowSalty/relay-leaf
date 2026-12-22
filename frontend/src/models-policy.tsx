import * as AlertDialog from "@radix-ui/react-alert-dialog";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  ArrowUpRight, Check, ChevronDown, Copy, FileCode2, ListPlus, Plus, RefreshCw, Save, Search, Sparkles, Trash2, X,
} from "lucide-react";
import { lazy, Suspense, useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import {
  APIError, catalogCandidatesQuery, catalogStatusQuery, change, createModel, createModelRule, deleteModelRule,
  getCatalog, patchModel, patchModelRule, refreshCatalog,
  type CatalogCandidate, type CatalogEntry, type Marks, type ModelEdit, type ModelRule, type ModelRuleEdit,
  type ModelRuleMatch, type MutationResult, type NewPublicModel, type PolicyEdit, type PolicyInput,
  type PolicyOwnerKind, type PolicyReference, type PolicySource, type PolicySummary, type PublicModel,
} from "./api";
import { Identity, protocols } from "./configuration";
import { classifyBlockingProblem, notifyError, notifyMutation, ProblemModal, toast, useProblemModal } from "./feedback";
import { buildPolicyFixPrompt, POLICY_TEMPLATES, STARLARK_LLM_SPEC, type PolicyTemplate } from "./policy-assist";
import { refreshResources, type Resource, useOperation } from "./resources";
import {
  Badge, Button, Checkbox, Confirm, CreationActions, DateTime, Empty, ErrorNotice, Field, HelpTip, IdPill, Loading,
  MutationNotice, PageHeader, Panel, ResourceReference, UnsavedChangesGuard,
} from "./ui";

const SourceEditor = lazy(() => import("./source-editor"));

type ModelDraft = PublicModel & { next_follow?: boolean | null };
type PolicyDraft = PolicySource & Partial<Pick<PolicySummary, "line_count" | "upstream_count" | "credential_count" | "request_profile_count">>;
type MatchMode = "exact" | "contains" | "regex";

const initialRule: ModelRule = { mode: "exact", pattern: "", ignore_case: false, enabled: true };
const matchLabels: Record<MatchMode, string> = {
  exact: "精确匹配",
  contains: "包含",
  regex: "正则表达式",
};

function matchModeLabel(mode: string): string {
  return Object.hasOwn(matchLabels, mode) ? matchLabels[mode as MatchMode] : mode;
}

function modelPatch(before: ModelDraft, after: ModelDraft, marks: Marks): ModelEdit {
  const request_name = change(before.request_name, after.request_name, marks.request_name);
  const display_name = change(before.display_name, after.display_name, marks.display_name);
  const catalog_id = change(before.catalog_id ?? null, after.catalog_id ?? null, marks.catalog_id);
  const pickedFollow = after.next_follow ?? after.follow_catalog;
  let follow_catalog = change(before.follow_catalog, pickedFollow, marks.follow_catalog);
  if (before.follow_catalog && catalog_id?.value) {
    if (after.next_follow == null) throw new Error("请选择是否自动跟随新目录的候选模型");
    if (!follow_catalog && typeof marks.follow_catalog === "string") {
      follow_catalog = { baseline: marks.follow_catalog, value: pickedFollow };
    }
  }
  const patch: ModelEdit = {};
  if (request_name) patch.request_name = request_name;
  if (display_name) patch.display_name = display_name;
  if (catalog_id) patch.catalog_id = catalog_id;
  if (follow_catalog) patch.follow_catalog = follow_catalog;
  return patch;
}

const catalogRefreshDescription = "下载最新 Models.dev 目录到本地；开启自动跟随的公开模型将同步更新目录候选模型。";

function defaultRequestNameFromCatalog(catalogID: string) {
  const split = catalogID.indexOf("/");
  return split > 0 && split + 1 < catalogID.length ? catalogID.slice(split + 1) : catalogID;
}

function useDebouncedValue(value: string, delay = 180) {
  const [debounced, setDebounced] = useState(value);
  useEffect(() => {
    const timer = window.setTimeout(() => setDebounced(value), delay);
    return () => window.clearTimeout(timer);
  }, [value, delay]);
  return debounced;
}

function CatalogRefreshHint() {
  const client = useQueryClient();
  const operation = useOperation<MutationResult>();
  const problemModal = useProblemModal(operation.error);
  const statusQuery = useQuery(catalogStatusQuery());
  const fetchedAt = statusQuery.data?.fetched_at;

  function reloadStatus() {
    void statusQuery.refetch().then((evidence) => {
      if (evidence.isSuccess) operation.clearError();
    });
  }

  const showBlockingFallback =
    !!operation.error &&
    ((!!problemModal.kind && !problemModal.open) || (operation.blocked && !problemModal.kind));

  return (
    <div className="grid gap-2">
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 text-xs text-muted-foreground">
        <span className="inline-flex flex-wrap items-center gap-1.5">
          {statusQuery.isLoading ? (
            "正在读取 Models.dev 目录状态…"
          ) : statusQuery.isError ? (
            "暂时无法读取 Models.dev 目录状态"
          ) : statusQuery.data?.unavailable ? (
            "Models.dev 目录暂不可用，已保存的配置不受影响，请更新目录"
          ) : fetchedAt ? (
            <>
              <span>Models.dev 目录更新于</span>
              <DateTime value={fetchedAt} />
            </>
          ) : (
            "尚未拉取 Models.dev 目录，可直接手填或先更新目录"
          )}
        </span>
        <Confirm
          label={<><RefreshCw size={12} className={operation.busy ? "animate-spin" : ""} />更新目录</>}
          title="更新 Models.dev 目录"
          description={catalogRefreshDescription}
          confirmLabel="更新目录"
          dangerous={false}
          disabled={operation.busy || operation.blocked}
          onConfirm={() =>
            void operation.run(
              () => refreshCatalog(),
              async (result) => {
                notifyMutation(result, { title: "Models.dev 目录已更新", dedupeKey: "catalog-refresh" });
                await invalidateCatalogQueries(client);
              },
              (err) => {
                if (!classifyBlockingProblem(err)) {
                  notifyError(err, { title: "Models.dev 目录更新失败", dedupeKey: "catalog-refresh-err" });
                }
              },
            )
          }
        />
      </div>
      <ProblemModal
        error={operation.error}
        open={problemModal.open}
        onDismiss={problemModal.dismiss}
        onReload={reloadStatus}
      />
      {showBlockingFallback && operation.error && (
        <ErrorNotice error={operation.error} reload={reloadStatus} />
      )}
    </div>
  );
}

function CatalogCombobox({
  value,
  onChange,
  onPick,
  onClear,
  placeholder = "输入关键字搜索或手填，例如 openai/gpt-4.1（留空表示不关联）",
  disabled = false,
  ariaLabel = "Models.dev 目录 ID",
}: {
  value: string;
  onChange: (next: string) => void;
  onPick: (entry: CatalogEntry) => void;
  onClear?: () => void;
  placeholder?: string;
  disabled?: boolean;
  ariaLabel?: string;
}) {
  const listId = useId();
  const [open, setOpen] = useState(false);
  const [activeIndex, setActiveIndex] = useState(-1);
  const [popoverStyle, setPopoverStyle] = useState<{
    left: number;
    width: number;
    top?: number;
    bottom?: number;
    maxHeight: number;
  }>();
  const anchorRef = useRef<HTMLDivElement>(null);
  const closeTimer = useRef<number | undefined>(undefined);
  const debounced = useDebouncedValue(value.trim(), 180);

  const query = useQuery({
    queryKey: ["catalog", "combobox", debounced],
    enabled: open,
    queryFn: ({ signal }) => getCatalog({ q: debounced, limit: 20 }, signal),
  });

  const items = query.data?.items ?? [];

  useEffect(() => {
    setActiveIndex(-1);
  }, [debounced, open]);

  useEffect(() => () => {
    if (closeTimer.current !== undefined) window.clearTimeout(closeTimer.current);
  }, []);

  useLayoutEffect(() => {
    if (!open || disabled) return;
    function updatePosition() {
      const rect = anchorRef.current?.getBoundingClientRect();
      if (!rect) return;
      const gap = 4;
      const margin = 12;
      const spaceBelow = window.innerHeight - rect.bottom - gap - margin;
      const spaceAbove = rect.top - gap - margin;
      const flipUp = spaceBelow < 180 && spaceAbove > spaceBelow;
      const maxHeight = Math.max(120, Math.min(260, flipUp ? spaceAbove : spaceBelow));
      setPopoverStyle(
        flipUp
          ? { left: rect.left, width: rect.width, bottom: window.innerHeight - rect.top + gap, maxHeight }
          : { left: rect.left, width: rect.width, top: rect.bottom + gap, maxHeight },
      );
    }
    updatePosition();
    window.addEventListener("scroll", updatePosition, true);
    window.addEventListener("resize", updatePosition);
    return () => {
      window.removeEventListener("scroll", updatePosition, true);
      window.removeEventListener("resize", updatePosition);
    };
  }, [open, disabled]);

  function selectEntry(entry: CatalogEntry) {
    if (closeTimer.current !== undefined) window.clearTimeout(closeTimer.current);
    onPick(entry);
    setOpen(false);
    setActiveIndex(-1);
  }

  return (
    <div className="catalog-combobox">
      <div ref={anchorRef} className="catalog-combobox-input-wrap">
        <input
          type="text"
          role="combobox"
          aria-label={ariaLabel}
          aria-expanded={open}
          aria-controls={open ? listId : undefined}
          aria-autocomplete="list"
          autoComplete="off"
          disabled={disabled}
          className="font-mono catalog-combobox-input"
          placeholder={placeholder}
          value={value}
          onFocus={() => {
            if (closeTimer.current !== undefined) window.clearTimeout(closeTimer.current);
            setOpen(true);
          }}
          onBlur={() => {
            closeTimer.current = window.setTimeout(() => setOpen(false), 140);
          }}
          onChange={(event) => {
            onChange(event.target.value);
            if (!open) setOpen(true);
          }}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if (event.key === "ArrowDown") {
              event.preventDefault();
              if (!open) {
                setOpen(true);
                return;
              }
              if (items.length > 0) setActiveIndex((idx) => (idx + 1) % items.length);
            } else if (event.key === "ArrowUp") {
              event.preventDefault();
              if (items.length > 0) setActiveIndex((idx) => (idx <= 0 ? items.length - 1 : idx - 1));
            } else if (event.key === "Enter" && open && activeIndex >= 0 && items[activeIndex]) {
              event.preventDefault();
              selectEntry(items[activeIndex]);
            } else if (event.key === "Escape" && open) {
              event.preventDefault();
              setOpen(false);
            }
          }}
        />
        {value && !disabled && (
          <button
            type="button"
            className="catalog-combobox-clear"
            aria-label="清除 Models.dev 目录关联"
            title="取消关联"
            onMouseDown={(event) => event.preventDefault()}
            onClick={() => {
              if (onClear) onClear();
              else onChange("");
            }}
          >
            <X size={14} />
          </button>
        )}
      </div>

      {open && !disabled && popoverStyle && createPortal(
        <div
          id={listId}
          role="listbox"
          className="catalog-combobox-popover"
          style={{
            left: popoverStyle.left,
            width: popoverStyle.width,
            top: popoverStyle.top,
            bottom: popoverStyle.bottom,
          }}
        >
          {query.isFetching && !items.length && (
            <div className="catalog-combobox-empty">正在检索 Models.dev 目录…</div>
          )}
          {query.isError && (
            <div className="catalog-combobox-empty text-destructive">
              目录查询失败，仍可直接手填目录 ID
            </div>
          )}
          {!query.isFetching && !query.isError && items.length === 0 && (
            <div className="catalog-combobox-empty">
              {query.data?.unavailable
                ? "Models.dev 目录暂不可用，可直接手填或先更新目录"
                : query.data?.fetched_at
                ? "Models.dev 目录中无匹配条目，可直接保留手填值"
                : "尚未拉取 Models.dev 目录，可直接手填或先更新目录"}
            </div>
          )}
          {items.length > 0 && (
            <div className="catalog-combobox-list" style={{ maxHeight: popoverStyle.maxHeight }}>
              {items.map((entry, index) => {
                const selected = value.trim() === entry.id;
                const active = index === activeIndex;
                return (
                  <button
                    key={entry.id}
                    type="button"
                    role="option"
                    aria-selected={selected}
                    data-active={active || undefined}
                    className="catalog-combobox-option"
                    onMouseDown={(event) => {
                      event.preventDefault();
                      selectEntry(entry);
                    }}
                    onMouseEnter={() => setActiveIndex(index)}
                  >
                    <span className="min-w-0 grid gap-0.5">
                      <span className="truncate text-[13px] font-medium text-foreground">{entry.name}</span>
                      <code className="truncate text-xs text-muted-foreground">{entry.id}</code>
                    </span>
                    {selected ? (
                      <Badge tone="good" className="shrink-0"><Check size={12} />已选</Badge>
                    ) : (
                      <span className="shrink-0 text-xs text-muted-foreground">选择</span>
                    )}
                  </button>
                );
              })}
            </div>
          )}
        </div>,
        document.body,
      )}
    </div>
  );
}

function nextFollowOnCatalogChange(prevCatalog: string | null | undefined, nextCatalog: string | null | undefined, currentFollow: boolean) {
  const hasNext = !!nextCatalog?.trim();
  if (!hasNext) return false;
  const hadPrev = !!prevCatalog?.trim();
  return hadPrev ? currentFollow : true;
}

function nextFollowForEdit(value: ModelDraft, nextCatalog: string | null): boolean | null {
  const hasNext = !!nextCatalog?.trim();
  if (!hasNext) return false;
  if (value.id && value.follow_catalog) return null;
  return nextFollowOnCatalogChange(value.catalog_id, nextCatalog, value.next_follow ?? value.follow_catalog);
}

function ModelFields({ value, onChange }: { value: ModelDraft; onChange: (value: ModelDraft) => void }) {
  const followEffective = value.next_follow ?? value.follow_catalog;
  const requireFollowChoice = !!(value.catalog_id && value.id && value.follow_catalog && value.next_follow !== undefined);

  return (
    <>
      <div className="grid gap-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <label className="text-[13px] font-medium text-foreground">Models.dev 目录 ID</label>
          {value.catalog_id ? (
            <Badge tone={followEffective ? "good" : "neutral"}>
              {followEffective ? "自动跟随" : "仅关联"}
            </Badge>
          ) : (
            <Badge tone="neutral" dot={false}>未关联</Badge>
          )}
        </div>

        <CatalogCombobox
          value={value.catalog_id ?? ""}
          onChange={(next) => {
            const catalog_id = next || null;
            onChange({ ...value, catalog_id, next_follow: nextFollowForEdit(value, catalog_id) });
          }}
          onClear={() => onChange({ ...value, catalog_id: null, follow_catalog: false, next_follow: false })}
          onPick={(entry) => {
            const defaultName = defaultRequestNameFromCatalog(entry.id);
            onChange({
              ...value,
              catalog_id: entry.id,
              next_follow: nextFollowForEdit(value, entry.id),
              request_name: !value.id && !value.request_name ? defaultName : value.request_name,
              display_name: !value.display_name?.trim() && entry.name ? entry.name : value.display_name,
            });
          }}
        />

        <CatalogRefreshHint />

        {requireFollowChoice ? (
          <Field label="新目录的跟随方式" hint="目录已变更，请确认是否自动跟随新目录的候选模型">
            <select
              required
              value={value.next_follow == null ? "" : String(value.next_follow)}
              onChange={(event) =>
                onChange({ ...value, next_follow: event.target.value === "" ? null : event.target.value === "true" })
              }
            >
              <option value="">请选择…</option>
              <option value="true">自动跟随新目录候选</option>
              <option value="false">仅关联，不自动跟随</option>
            </select>
          </Field>
        ) : (
          value.catalog_id && (
            <div className="profile-toggle-row">
              <div>
                <div className="text-[13px] font-medium">自动跟随目录候选模型</div>
                <div className="text-xs text-muted-foreground">启用该目录项下的全部候选模型并随目录更新同步，不影响手工规则。</div>
              </div>
              <input
                type="checkbox"
                aria-label="自动跟随目录候选模型"
                checked={followEffective}
                onChange={(event) => onChange({ ...value, follow_catalog: event.target.checked, next_follow: undefined })}
              />
            </div>
          )
        )}
      </div>

      <div className="form-grid">
        <Field label="公开请求名">
          <input
            required
            className="font-mono"
            placeholder="例如 gpt-4.1 或 claude-sonnet-4-5"
            value={value.request_name}
            onChange={(event) => onChange({ ...value, request_name: event.target.value })}
          />
        </Field>
        <Identity value={value} onChange={(next) => onChange({ ...value, display_name: next.display_name ?? null })} />
      </div>
    </>
  );
}

type DraftRowStatus =
  | { kind: "idle" }
  | { kind: "submitting" }
  | { kind: "created"; id: string; result: MutationResult }
  | { kind: "unknown"; message: string }
  | { kind: "error"; message: string };

type ModelDraftRow = {
  uid: number;
  request_name: string;
  display_name: string;
  catalog_id: string;
  follow_catalog: boolean;
  status: DraftRowStatus;
};

function makeEmptyDraftRow(uid: number): ModelDraftRow {
  return { uid, request_name: "", display_name: "", catalog_id: "", follow_catalog: false, status: { kind: "idle" } };
}

function isRowTouched(row: ModelDraftRow) {
  return !!(row.request_name.trim() || row.display_name.trim() || row.catalog_id.trim() || row.follow_catalog);
}

function errorMessageOf(error: unknown) {
  if (error instanceof APIError) return error.problem.message || error.message;
  if (error instanceof Error) return error.message;
  return "提交失败，请重试";
}

function BatchCatalogPicker({
  selectedCatalogIDs,
  onToggle,
  onClose,
}: {
  selectedCatalogIDs: ReadonlySet<string>;
  onToggle: (entry: CatalogEntry) => void;
  onClose: () => void;
}) {
  const [search, setSearch] = useState("");
  const debounced = useDebouncedValue(search.trim(), 180);
  const query = useQuery({
    queryKey: ["catalog", "batch-picker", debounced],
    queryFn: ({ signal }) => getCatalog({ q: debounced, limit: 30 }, signal),
  });
  const items = query.data?.items ?? [];

  return (
    <div className="profile-section-card">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h3 className="text-[13.5px] font-semibold text-foreground">从 Models.dev 目录快速多选</h3>
          <p className="text-xs text-muted-foreground">点击模型即可加入或移出下方待创建列表</p>
        </div>
        <Button variant="quiet" onClick={onClose}>
          <X size={14} />收起
        </Button>
      </div>

      <label className="table-search bg-card">
        <Search size={15} />
        <input
          aria-label="搜索 Models.dev 目录"
          placeholder="输入模型名称或 provider/model 过滤，例如 glm、gpt、claude…"
          value={search}
          onChange={(event) => setSearch(event.target.value)}
        />
      </label>

      <CatalogRefreshHint />

      {query.isFetching && !items.length && <Loading />}
      {query.error && <ErrorNotice error={query.error} reload={() => void query.refetch()} />}
      {!query.isFetching && !query.error && items.length === 0 && (
        <Empty>
          {query.data?.unavailable
            ? "Models.dev 目录暂不可用，请先更新目录"
            : query.data?.fetched_at
            ? "Models.dev 目录中无匹配条目"
            : "尚未拉取 Models.dev 目录，请先更新目录"}
        </Empty>
      )}
      {items.length > 0 && (
        <div className="catalog-picker-chips" role="group" aria-label="Models.dev 目录候选模型">
          {items.map((entry) => {
            const active = selectedCatalogIDs.has(entry.id);
            return (
              <button
                key={entry.id}
                type="button"
                aria-pressed={active}
                data-active={active || undefined}
                className="catalog-picker-chip"
                onClick={() => onToggle(entry)}
              >
                {active ? <Check size={13} /> : <Plus size={13} />}
                <span className="font-medium">{entry.name}</span>
                <code className="text-[11px] opacity-80">{defaultRequestNameFromCatalog(entry.id)}</code>
              </button>
            );
          })}
        </div>
      )}
    </div>
  );
}

export function NewModelsPage() {
  const client = useQueryClient();
  const nextUid = useRef(2);
  const [rows, setRows] = useState<ModelDraftRow[]>(() => [makeEmptyDraftRow(1)]);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [singleResult, setSingleResult] = useState<MutationResult>();
  const [singleError, setSingleError] = useState<Error>();
  const [batchSummary, setBatchSummary] = useState<{ created: number; failed: number; unknown: number }>();

  const isMulti = rows.length > 1;
  const singleProblemModal = useProblemModal(!isMulti ? singleError : undefined);
  const singleCreatedId = !isMulti && rows[0]?.status.kind === "created" ? rows[0].status.id : undefined;
  const hasPendingDirty = rows.some((row) => row.status.kind !== "created" && isRowTouched(row));
  const selectedCatalogIDs = new Set(rows.map((row) => row.catalog_id.trim()).filter(Boolean));
  const pendingRows = rows.filter((row) => row.status.kind !== "created" && row.status.kind !== "unknown");

  function updateRow(uid: number, patch: Partial<ModelDraftRow>) {
    setRows((current) =>
      current.map((row) => {
        if (row.uid !== uid) return row;
        const next = { ...row, ...patch };
        if (row.status.kind === "error") next.status = { kind: "idle" };
        return next;
      }),
    );
    setSingleError(undefined);
    setBatchSummary(undefined);
  }

  function addEmptyRow() {
    const uid = nextUid.current++;
    setRows((current) => [...current, makeEmptyDraftRow(uid)]);
    setSingleResult(undefined);
    setSingleError(undefined);
    setBatchSummary(undefined);
  }

  function removeRow(uid: number) {
    setRows((current) => {
      if (current.length <= 1) return [makeEmptyDraftRow(nextUid.current++)];
      return current.filter((row) => row.uid !== uid);
    });
    setBatchSummary(undefined);
  }

  function toggleCatalogEntry(entry: CatalogEntry) {
    setRows((current) => {
      const existingIndex = current.findIndex((row) => row.catalog_id.trim() === entry.id);
      if (existingIndex >= 0) {
        if (current[existingIndex].status.kind === "created" || current[existingIndex].status.kind === "unknown") {
          return current;
        }
        if (current.length === 1) return [makeEmptyDraftRow(nextUid.current++)];
        return current.filter((_, index) => index !== existingIndex);
      }
      const nextDraft = {
        request_name: defaultRequestNameFromCatalog(entry.id),
        display_name: entry.name,
        catalog_id: entry.id,
        follow_catalog: true,
        status: { kind: "idle" as const },
      };
      if (current.length === 1 && !isRowTouched(current[0]) && current[0].status.kind === "idle") {
        return [{ ...current[0], ...nextDraft }];
      }
      return [...current, { uid: nextUid.current++, ...nextDraft }];
    });
    setSingleResult(undefined);
    setSingleError(undefined);
    setBatchSummary(undefined);
  }

  function resetAll() {
    setRows([makeEmptyDraftRow(nextUid.current++)]);
    setSingleResult(undefined);
    setSingleError(undefined);
    setBatchSummary(undefined);
  }

  async function submitAll() {
    if (submitting || pendingRows.length === 0) return;

    // Validate pending rows and detect duplicate request names within batch
    const seenNames = new Set<string>();
    for (const row of rows) {
      if (row.status.kind === "created" || row.status.kind === "unknown") {
        const existingName = row.request_name.trim();
        if (existingName) seenNames.add(existingName);
      }
    }

    let validationFailed = false;
    const validated = rows.map((row) => {
      if (row.status.kind === "created" || row.status.kind === "unknown") return row;
      const req = row.request_name.trim();
      if (!req) {
        validationFailed = true;
        return { ...row, status: { kind: "error" as const, message: "请填写公开请求名" } };
      }
      if (seenNames.has(req)) {
        validationFailed = true;
        return { ...row, status: { kind: "error" as const, message: "与本批其他条目的公开请求名重复" } };
      }
      seenNames.add(req);
      return row;
    });

    if (validationFailed) {
      setRows(validated);
      if (!isMulti) {
        setSingleError(new Error("请先填写公开请求名"));
      }
      return;
    }

    setSubmitting(true);
    setSingleError(undefined);
    setSingleResult(undefined);
    setBatchSummary(undefined);

    let created = 0;
    let failed = 0;
    let unknown = 0;
    const snapshot = validated;

    for (const row of snapshot) {
      if (row.status.kind === "created" || row.status.kind === "unknown") continue;
      setRows((current) =>
        current.map((item) => (item.uid === row.uid ? { ...item, status: { kind: "submitting" } } : item)),
      );
      const catalogID = row.catalog_id.trim() || null;
      const body: NewPublicModel = {
        request_name: row.request_name.trim(),
        display_name: row.display_name.trim(),
        catalog_id: catalogID,
        follow_catalog: !!catalogID && row.follow_catalog,
      };
      try {
        const result = await createModel(body);
        created++;
        const id = result.id ?? "";
        setRows((current) =>
          current.map((item) => (item.uid === row.uid ? { ...item, status: { kind: "created", id, result } } : item)),
        );
        if (!isMulti) setSingleResult(result);
      } catch (error) {
        const isUnknown = error instanceof APIError && error.problem.code === "commit_unknown";
        if (isUnknown) {
          unknown++;
          setRows((current) =>
            current.map((item) =>
              item.uid === row.uid
                ? { ...item, status: { kind: "unknown", message: "状态待核实，请前往公开模型列表核实后再决定是否重试。" } }
                : item,
            ),
          );
        } else {
          failed++;
          setRows((current) =>
            current.map((item) =>
              item.uid === row.uid ? { ...item, status: { kind: "error", message: errorMessageOf(error) } } : item,
            ),
          );
        }
        if (!isMulti) {
          setSingleError(error instanceof Error ? error : new Error(errorMessageOf(error)));
        }
      }
    }

    if (created > 0) {
      await refreshResources(client);
    }
    if (isMulti) {
      setBatchSummary({ created, failed, unknown });
    }
    setSubmitting(false);
  }

  const singleRow = rows[0];
  const singleBlocked = !isMulti && singleRow?.status.kind === "unknown";

  return (
    <>
      <UnsavedChangesGuard dirty={hasPendingDirty} />
      <PageHeader
        title="新建公开模型"
        description="填写客户端请求名，可关联 Models.dev 目录，支持单条或批量创建。"
        parent={<Link to="/$category" params={{ category: "models" }}>公开模型</Link>}
      />

      <ProblemModal
        error={!isMulti ? singleError : undefined}
        open={singleProblemModal.open}
        onDismiss={singleProblemModal.dismiss}
        verifyHref={{ category: "models" }}
        verifyLabel="查看当前公开模型列表核实"
      />

      <div className="section-stack">
        {!isMulti && <MutationNotice data={singleResult} />}
        {!isMulti && singleError && !singleProblemModal.open && <ErrorNotice error={singleError} />}
        {singleBlocked && !singleProblemModal.open && (
          <div>
            <Link className="button button-outline" to="/$category" params={{ category: "models" }}>
              查看当前公开模型列表核实
            </Link>
          </div>
        )}

        {singleCreatedId ? (
          <CreationActions
            openCategory="models"
            openId={singleCreatedId}
            openLabel="打开新建公开模型"
            onCreateAnother={resetAll}
            createAnotherLabel="继续新建公开模型"
            listCategory="models"
            listLabel="返回公开模型列表"
          />
        ) : (
          <Panel
            title={isMulti ? `基本设置（共 ${rows.length} 条）` : "基本设置"}
            actions={
              <div className="flex flex-wrap items-center gap-2">
                <Button
                  variant={pickerOpen ? "default" : "outline"}
                  disabled={submitting}
                  onClick={() => setPickerOpen((open) => !open)}
                >
                  <ListPlus size={14} />从目录批量挑选
                </Button>
                <Button variant="outline" disabled={submitting} onClick={addEmptyRow}>
                  <Plus size={14} />再加一条
                </Button>
              </div>
            }
          >
            <form
              className="form"
              onSubmit={(event) => {
                event.preventDefault();
                void submitAll();
              }}
            >
              {pickerOpen && (
                <BatchCatalogPicker
                  selectedCatalogIDs={selectedCatalogIDs}
                  onToggle={toggleCatalogEntry}
                  onClose={() => setPickerOpen(false)}
                />
              )}

              {batchSummary && (
                <div
                  role="status"
                  className={
                    batchSummary.failed > 0 || batchSummary.unknown > 0
                      ? "notice notice-warn"
                      : "notice notice-ok"
                  }
                >
                  <div>
                    <strong>
                      批量提交完成：成功 {batchSummary.created} 条
                      {batchSummary.failed > 0 ? `，失败 ${batchSummary.failed} 条` : ""}
                      {batchSummary.unknown > 0 ? `，状态待核实 ${batchSummary.unknown} 条` : ""}
                    </strong>
                    <p>
                      {batchSummary.failed > 0 || batchSummary.unknown > 0
                        ? "已成功的条目无需重复提交；可修正失败条目后继续提交，状态待核实的条目请先在列表中核实。"
                        : "所有公开模型均已创建，可点击对应条目进入详情配置匹配规则，或返回列表查看。"}
                    </p>
                  </div>
                </div>
              )}

              {!isMulti && singleRow ? (
                <fieldset disabled={submitting} className="resource-fields">
                  <div className="grid gap-3">
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <label className="text-[13px] font-medium text-foreground">Models.dev 目录 ID</label>
                      {singleRow.catalog_id.trim() ? (
                        <Badge tone={singleRow.follow_catalog ? "good" : "neutral"}>
                          {singleRow.follow_catalog ? "自动跟随" : "仅关联"}
                        </Badge>
                      ) : (
                        <Badge tone="neutral" dot={false}>未关联</Badge>
                      )}
                    </div>
                    <CatalogCombobox
                      value={singleRow.catalog_id}
                      onChange={(next) =>
                        updateRow(singleRow.uid, {
                          catalog_id: next,
                          follow_catalog: nextFollowOnCatalogChange(singleRow.catalog_id, next, singleRow.follow_catalog),
                        })
                      }
                      onClear={() => updateRow(singleRow.uid, { catalog_id: "", follow_catalog: false })}
                      onPick={(entry) =>
                        updateRow(singleRow.uid, {
                          catalog_id: entry.id,
                          follow_catalog: nextFollowOnCatalogChange(singleRow.catalog_id, entry.id, singleRow.follow_catalog),
                          request_name: singleRow.request_name.trim()
                            ? singleRow.request_name
                            : defaultRequestNameFromCatalog(entry.id),
                          display_name: singleRow.display_name.trim() ? singleRow.display_name : entry.name,
                        })
                      }
                    />
                    {!pickerOpen && <CatalogRefreshHint />}
                    {singleRow.catalog_id.trim() && (
                      <div className="profile-toggle-row">
                        <div>
                          <div className="text-[13px] font-medium">自动跟随目录候选模型</div>
                          <div className="text-xs text-muted-foreground">
                            启用该目录项下的全部候选模型并随目录更新同步，不影响手工规则。
                          </div>
                        </div>
                        <input
                          type="checkbox"
                          aria-label="自动跟随目录候选模型"
                          checked={singleRow.follow_catalog}
                          onChange={(event) => updateRow(singleRow.uid, { follow_catalog: event.target.checked })}
                        />
                      </div>
                    )}
                  </div>

                  <div className="form-grid">
                    <Field label="公开请求名">
                      <input
                        required
                        className="font-mono"
                        placeholder="例如 gpt-4.1 或 claude-sonnet-4-5"
                        value={singleRow.request_name}
                        onChange={(event) => updateRow(singleRow.uid, { request_name: event.target.value })}
                      />
                    </Field>
                    <Field label="显示名称">
                      <input
                        placeholder="可选，留空时展示公开请求名"
                        value={singleRow.display_name}
                        onChange={(event) => updateRow(singleRow.uid, { display_name: event.target.value })}
                      />
                    </Field>
                  </div>
                </fieldset>
              ) : (
                <div className="grid gap-3">
                  {!pickerOpen && <CatalogRefreshHint />}
                  {rows.map((row, index) => {
                    const locked = submitting || row.status.kind === "created" || row.status.kind === "unknown";
                    const hasCatalog = !!row.catalog_id.trim();
                    return (
                      <div key={row.uid} className="profile-section-card">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="mono-num text-xs font-medium text-muted-foreground">#{index + 1}</span>
                            {row.status.kind === "submitting" && <Badge tone="neutral">提交中…</Badge>}
                            {row.status.kind === "created" && (
                              <>
                                <Badge tone="good">已创建</Badge>
                                {row.status.id && (
                                  <Link
                                    className="inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline"
                                    to="/$category/$id"
                                    params={{ category: "models", id: row.status.id }}
                                  >
                                    打开详情 <ArrowUpRight size={12} />
                                  </Link>
                                )}
                              </>
                            )}
                            {row.status.kind === "unknown" && (
                              <Badge tone="warn">状态待核实</Badge>
                            )}
                            {row.status.kind === "error" && (
                              <Badge tone="danger">创建失败</Badge>
                            )}
                          </div>
                          <div className="flex flex-wrap items-center gap-3">
                            <label
                              className={
                                hasCatalog
                                  ? "inline-flex items-center gap-1.5 text-xs text-foreground"
                                  : "inline-flex items-center gap-1.5 text-xs text-muted-foreground opacity-60"
                              }
                            >
                              <input
                                type="checkbox"
                                disabled={locked || !hasCatalog}
                                checked={hasCatalog && row.follow_catalog}
                                onChange={(event) => updateRow(row.uid, { follow_catalog: event.target.checked })}
                              />
                              自动跟随
                            </label>
                            {row.status.kind !== "created" && row.status.kind !== "unknown" && (
                              <Button
                                variant="quiet"
                                disabled={submitting}
                                onClick={() => removeRow(row.uid)}
                              >
                                <Trash2 size={13} />移除
                              </Button>
                            )}
                          </div>
                        </div>

                        <div className="grid gap-3 md:grid-cols-3">
                          <div className="field">
                            <span>Models.dev 目录 ID</span>
                            <CatalogCombobox
                              disabled={locked}
                              value={row.catalog_id}
                              placeholder="搜索或留空"
                              ariaLabel={`第 ${index + 1} 条 Models.dev 目录 ID`}
                              onChange={(next) =>
                                updateRow(row.uid, {
                                  catalog_id: next,
                                  follow_catalog: nextFollowOnCatalogChange(row.catalog_id, next, row.follow_catalog),
                                })
                              }
                              onClear={() => updateRow(row.uid, { catalog_id: "", follow_catalog: false })}
                              onPick={(entry) =>
                                updateRow(row.uid, {
                                  catalog_id: entry.id,
                                  follow_catalog: nextFollowOnCatalogChange(row.catalog_id, entry.id, row.follow_catalog),
                                  request_name: row.request_name.trim()
                                    ? row.request_name
                                    : defaultRequestNameFromCatalog(entry.id),
                                  display_name: row.display_name.trim() ? row.display_name : entry.name,
                                })
                              }
                            />
                          </div>
                          <Field label="公开请求名">
                            <input
                              required
                              disabled={locked}
                              className="font-mono"
                              placeholder="例如 gpt-4.1 或 claude-sonnet-4-5"
                              value={row.request_name}
                              onChange={(event) => updateRow(row.uid, { request_name: event.target.value })}
                            />
                          </Field>
                          <Field label="显示名称">
                            <input
                              disabled={locked}
                              placeholder="可选"
                              value={row.display_name}
                              onChange={(event) => updateRow(row.uid, { display_name: event.target.value })}
                            />
                          </Field>
                        </div>

                        {(row.status.kind === "error" || row.status.kind === "unknown") && (
                          <p
                            role="alert"
                            className={
                              row.status.kind === "unknown"
                                ? "text-xs text-[var(--warn-fg)]"
                                : "text-xs text-destructive"
                            }
                          >
                            {row.status.message}
                          </p>
                        )}
                      </div>
                    );
                  })}
                </div>
              )}

              <div className="form-actions">
                {pendingRows.length > 0 ? (
                  <Button type="submit" disabled={submitting || singleBlocked}>
                    <Save size={14} />
                    {submitting
                      ? "正在提交…"
                      : isMulti
                        ? `批量创建（${pendingRows.length}）`
                        : "创建公开模型"}
                  </Button>
                ) : (
                  <Button variant="default" onClick={resetAll}>
                    <Plus size={14} />继续新建公开模型
                  </Button>
                )}
                {isMulti && (
                  <Link className="button button-outline" to="/$category" params={{ category: "models" }}>
                    返回公开模型列表
                  </Link>
                )}
              </div>
            </form>
          </Panel>
        )}
      </div>
    </>
  );
}

async function invalidateCatalogQueries(client: ReturnType<typeof useQueryClient>) {
  await Promise.all([
    client.invalidateQueries({ queryKey: ["catalog-status"] }),
    client.invalidateQueries({ queryKey: ["catalog"] }),
    client.invalidateQueries({ queryKey: ["catalog-candidates"] }),
    refreshResources(client),
  ]);
}

function CatalogStatusStrip() {
  const client = useQueryClient();
  const operation = useOperation<MutationResult>();
  const problemModal = useProblemModal(operation.error);
  const query = useQuery(catalogStatusQuery());
  const fetchedAt = query.data?.fetched_at;

  function reloadStatus() {
    void query.refetch().then((evidence) => {
      if (evidence.isSuccess) operation.clearError();
    });
  }

  const showBlockingFallback =
    !!operation.error &&
    ((!!problemModal.kind && !problemModal.open) || (operation.blocked && !problemModal.kind));

  return (
    <div className="mb-4 grid gap-3">
      <section aria-label="Models.dev 目录状态" className="surface px-4.5 py-2.5">
        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-xs">
            <span className="font-semibold text-foreground">Models.dev 目录</span>
            {query.isLoading ? (
              <span className="text-muted-foreground">正在读取目录状态…</span>
            ) : query.isError ? (
              <Badge tone="danger">读取失败</Badge>
            ) : fetchedAt ? (
              <>
                <Badge tone="good">已缓存</Badge>
                <span className="inline-flex items-center gap-1.5 text-muted-foreground">
                  <span>最近更新于</span>
                  <DateTime value={fetchedAt} />
                </span>
              </>
            ) : (
              <Badge tone="warn">{query.data?.unavailable ? "目录暂不可用，请更新目录" : "尚未拉取"}</Badge>
            )}
          </div>
          <Confirm
            label={<><RefreshCw size={14} className={operation.busy ? "animate-spin" : ""} />更新目录</>}
            title="更新 Models.dev 目录"
            description={catalogRefreshDescription}
            confirmLabel="更新目录"
            dangerous={false}
            disabled={operation.busy || operation.blocked}
            onConfirm={() =>
              void operation.run(
                () => refreshCatalog(),
                async (result) => {
                  notifyMutation(result, { title: "Models.dev 目录已更新", dedupeKey: "catalog-refresh" });
                  await invalidateCatalogQueries(client);
                },
                (err) => {
                  if (!classifyBlockingProblem(err)) {
                    notifyError(err, { title: "Models.dev 目录更新失败", dedupeKey: "catalog-refresh-err" });
                  }
                },
              )
            }
          />
        </div>
      </section>
      <ProblemModal
        error={operation.error}
        open={problemModal.open}
        onDismiss={problemModal.dismiss}
        onReload={reloadStatus}
      />
      {query.error && (
        <ErrorNotice error={query.error} message="暂时无法读取 Models.dev 目录状态" reload={() => void query.refetch()} />
      )}
      {showBlockingFallback && operation.error && (
        <ErrorNotice error={operation.error} reload={reloadStatus} />
      )}
    </div>
  );
}

function RuleFields({ value, onChange }: { value: ModelRule; onChange: (value: ModelRule) => void }) {
  return (
    <>
      <div className="form-grid">
        <Field label="匹配方式" hint={value.mode === "regex" ? "使用 RE2 正则语法（不支持前瞻/回溯）" : undefined}>
          <select
            value={value.mode}
            onChange={(event) => onChange({ ...value, mode: event.target.value })}
          >
            {Object.entries(matchLabels).map(([key, label]) => (
              <option key={key} value={key}>{label}</option>
            ))}
          </select>
        </Field>
        <Field label="匹配内容">
          <input
            required
            className="font-mono"
            placeholder={value.mode === "regex" ? "例如 ^gpt-4\\.1(-\\d{4}-\\d{2}-\\d{2})?$" : "例如 gpt-4.1-2025-04-14"}
            value={value.pattern}
            onChange={(event) => onChange({ ...value, pattern: event.target.value })}
          />
        </Field>
      </div>
      <div className="flex flex-wrap gap-x-5 gap-y-1">
        <Checkbox
          label="匹配时忽略大小写"
          checked={value.ignore_case}
          onChange={(ignore_case) => onChange({ ...value, ignore_case })}
        />
        <Checkbox
          label="启用此规则"
          checked={value.enabled}
          onChange={(enabled) => onChange({ ...value, enabled })}
        />
      </div>
    </>
  );
}

function ModelRules({ item, marks, reload }: { item: ModelDraft; marks: Marks; reload: () => Promise<void> }) {
  const client = useQueryClient();
  const operation = useOperation<MutationResult>();
  const problemModal = useProblemModal(operation.error);
  const [errorSource, setErrorSource] = useState<"form" | "action">();
  const [draft, setDraft] = useState<ModelRule>();
  const [editBase, setEditBase] = useState<{ value: ModelRule; marks: Marks }>();
  const rules = item.rules ?? [];
  const enabledCount = rules.filter((rule) => rule.enabled).length;

  const ruleUnchanged =
    !!editBase &&
    !!draft &&
    JSON.stringify({
      mode: editBase.value.mode,
      pattern: editBase.value.pattern,
      ignore_case: editBase.value.ignore_case,
      enabled: editBase.value.enabled,
    }) ===
      JSON.stringify({
        mode: draft.mode,
        pattern: draft.pattern,
        ignore_case: draft.ignore_case,
        enabled: draft.enabled,
      });

  function ruleMarkRecord(ruleId?: string): Marks {
    if (!ruleId || typeof marks.rules !== "object" || marks.rules === null) return {};
    const entry = marks.rules[ruleId];
    return typeof entry === "object" && entry !== null ? entry : {};
  }

  function clearFormErrorIfIdle() {
    if (!operation.blocked && errorSource === "form") {
      operation.clearError();
      setErrorSource(undefined);
    }
  }

  function select(rule?: ModelRule) {
    clearFormErrorIfIdle();
    if (!rule) {
      setDraft(initialRule);
      setEditBase(undefined);
      return;
    }
    setDraft(rule);
    setEditBase({ value: rule, marks: ruleMarkRecord(rule.id) });
  }

  async function refresh() {
    try {
      await reload();
      setDraft(undefined);
      setEditBase(undefined);
      setErrorSource(undefined);
      operation.clearError();
    } catch (err) {
      notifyError(err instanceof Error ? err : new Error(String(err)), { title: "重新读取规则失败" });
    }
  }

  async function afterSave() {
    setDraft(undefined);
    setEditBase(undefined);
    setErrorSource(undefined);
    await reload();
    await refreshResources(client);
  }

  function handleOperationError(err: Error, failTitle: string, allowInlineFormError: boolean) {
    if (classifyBlockingProblem(err)) return;
    if (
      allowInlineFormError &&
      err instanceof APIError &&
      (err.problem.code === "invalid_input" || err.problem.code === "conflict")
    ) {
      return;
    }
    notifyError(err, err.message.startsWith("操作已获确认") ? undefined : { title: failTitle });
  }

  function submit() {
    if (!draft || operation.blocked || operation.busy || ruleUnchanged) return;
    const isEdit = !!editBase;
    setErrorSource("form");
    void operation.run(
      async () => {
        if (!editBase) {
          return createModelRule(item.id, {
            mode: draft.mode,
            pattern: draft.pattern,
            ignore_case: draft.ignore_case,
            enabled: draft.enabled,
          });
        }
        if (!draft.id) throw new Error("缺少规则编号，请重新读取规则后再试。");
        const match = ({ mode, pattern, ignore_case }: ModelRule): ModelRuleMatch => ({ mode, pattern, ignore_case });
        const matchChange = change(match(editBase.value), match(draft), editBase.marks.match);
        const enabledChange = change(editBase.value.enabled, draft.enabled, editBase.marks.enabled);
        const body: ModelRuleEdit = {};
        if (matchChange) body.match = matchChange;
        if (enabledChange) body.enabled = enabledChange;
        return patchModelRule(item.id, draft.id, body);
      },
      async (result) => {
        notifyMutation(result, { title: isEdit ? "已保存匹配规则" : "已添加匹配规则" });
        await afterSave();
      },
      (err) => handleOperationError(err, isEdit ? "保存匹配规则失败" : "添加匹配规则失败", true),
    );
  }

  function toggleEnabled(rule: ModelRule) {
    const ruleId = rule.id;
    if (!ruleId || operation.blocked || operation.busy) return;
    const ruleMarks = ruleMarkRecord(ruleId);
    const nextEnabled = !rule.enabled;
    setErrorSource("action");
    void operation.run(
      async () => {
        const enabled = change(rule.enabled, nextEnabled, ruleMarks.enabled);
        return patchModelRule(item.id, ruleId, enabled ? { enabled } : {});
      },
      async (result) => {
        notifyMutation(result, { title: nextEnabled ? "已启用匹配规则" : "已停用匹配规则" });
        await afterSave();
      },
      (err) => handleOperationError(err, nextEnabled ? "启用匹配规则失败" : "停用匹配规则失败", false),
    );
  }

  function toggleFollowCatalog() {
    if (!item.catalog_id || operation.blocked || operation.busy) return;
    const nextFollow = !item.follow_catalog;
    setErrorSource("action");
    void operation.run(
      async () => {
        const follow_catalog = change(item.follow_catalog, nextFollow, marks.follow_catalog);
        return patchModel(item.id, follow_catalog ? { follow_catalog } : {});
      },
      async (result) => {
        notifyMutation(result, { title: nextFollow ? "已开启自动跟随" : "已关闭自动跟随" });
        await afterSave();
      },
      (err) => handleOperationError(err, nextFollow ? "开启自动跟随失败" : "关闭自动跟随失败", false),
    );
  }

  const exactPatterns = new Set(rules.filter((rule) => rule.mode === "exact").map((rule) => rule.pattern));
  const showBlockingFallback =
    !!operation.error &&
    ((!!problemModal.kind && !problemModal.open) || (operation.blocked && !problemModal.kind));
  const showFormInlineError =
    !!draft &&
    errorSource === "form" &&
    !!operation.error &&
    !problemModal.kind &&
    operation.error instanceof APIError &&
    (operation.error.problem.code === "invalid_input" || operation.error.problem.code === "conflict");
  const showRulesBody = !!(showBlockingFallback || item.catalog_id || draft);

  return (
    <Panel
      title="上游模型匹配规则"
      actions={
        <div className="flex flex-wrap items-center gap-2">
          {rules.length > 0 && (
            <Badge tone={enabledCount > 0 ? "good" : "neutral"} dot={false} className="mono-num">
              {enabledCount} 启用 / 共 {rules.length} 条
            </Badge>
          )}
          <Button
            variant={draft && !editBase ? "outline" : "default"}
            onClick={() => select()}
            disabled={operation.busy || operation.blocked}
          >
            <Plus size={14} />添加规则
          </Button>
        </div>
      }
    >
      <ProblemModal
        error={operation.error}
        open={problemModal.open}
        onDismiss={problemModal.dismiss}
        onReload={() => void refresh()}
      />
      {showRulesBody && (
        <div className="form">
          {showBlockingFallback && operation.error && (
            <ErrorNotice error={operation.error} reload={() => void refresh()} />
          )}

          <CatalogCandidates
            baseID={item.catalog_id}
            followCatalog={item.follow_catalog}
            toggleDisabled={operation.busy || operation.blocked}
            onToggleFollow={toggleFollowCatalog}
            existingExactPatterns={exactPatterns}
            onPick={(wireID) => {
              clearFormErrorIfIdle();
              setDraft({ ...initialRule, pattern: wireID });
              setEditBase(undefined);
            }}
          />

          {draft && (
            <form
              className="profile-section-card"
              onSubmit={(event) => {
                event.preventDefault();
                submit();
              }}
            >
              <div className="profile-section-head">
                <h3 className="inline-flex flex-wrap items-center gap-2">
                  <span>{editBase ? "编辑匹配规则" : "添加匹配规则"}</span>
                  {editBase && draft.id && <IdPill id={draft.id} />}
                </h3>
              </div>
              {showFormInlineError && operation.error && <ErrorNotice error={operation.error} />}
              <RuleFields value={draft} onChange={setDraft} />
              <div className="form-actions">
                <Button type="submit" disabled={operation.busy || operation.blocked || ruleUnchanged}>
                  <Save size={14} />{editBase ? "保存规则" : "添加规则"}
                </Button>
                <Button
                  variant="outline"
                  onClick={() => {
                    setDraft(undefined);
                    setEditBase(undefined);
                    clearFormErrorIfIdle();
                  }}
                >
                  取消
                </Button>
              </div>
            </form>
          )}
        </div>
      )}

      {!rules.length && (
        <Empty>
          {item.follow_catalog && item.catalog_id
            ? "暂无手工规则（已开启自动跟随，目录候选模型会自动参与匹配）"
            : "暂无手工匹配规则"}
        </Empty>
      )}
      {!!rules.length && (
        <div className={showRulesBody ? "table-scroll border-t border-border" : "table-scroll"}>
          <table className="data-table">
            <thead>
              <tr>
                <th scope="col">规则编号</th>
                <th scope="col">匹配方式</th>
                <th scope="col">匹配内容</th>
                <th scope="col">状态</th>
                <th scope="col" className="text-right">操作</th>
              </tr>
            </thead>
            <tbody>
              {rules.map((rule) => {
                const isEditing = !!rule.id && editBase?.value.id === rule.id;
                return (
                  <tr
                    key={rule.id}
                    style={isEditing ? { backgroundColor: "var(--brand-soft)" } : undefined}
                  >
                    <td className="table-id">{rule.id ? <IdPill id={rule.id} /> : "—"}</td>
                    <td>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Badge tone="neutral" dot={false}>{matchModeLabel(rule.mode)}</Badge>
                        {rule.ignore_case && <Badge tone="neutral" dot={false}>忽略大小写</Badge>}
                      </div>
                    </td>
                    <td><code className="text-xs font-medium break-all">{rule.pattern}</code></td>
                    <td>
                      <Badge tone={rule.enabled ? "good" : "neutral"}>
                        {rule.enabled ? "启用" : "停用"}
                      </Badge>
                    </td>
                    <td>
                      <div className="form-actions justify-end">
                        <Button
                          variant="outline"
                          onClick={() => select(rule)}
                          disabled={operation.busy || operation.blocked}
                        >
                          {isEditing ? "编辑中" : "编辑"}
                        </Button>
                        <Button
                          variant="quiet"
                          onClick={() => toggleEnabled(rule)}
                          disabled={operation.busy || operation.blocked}
                        >
                          {rule.enabled ? "停用" : "启用"}
                        </Button>
                        <Confirm
                          label={<><Trash2 size={13} />删除</>}
                          title="删除匹配规则"
                          description="删除后无法恢复，该模型将按剩余启用规则继续匹配上游模型。"
                          confirmLabel="确认删除"
                          disabled={operation.busy || operation.blocked || !rule.id}
                          onConfirm={() => {
                            const ruleId = rule.id;
                            if (!ruleId) return;
                            setErrorSource("action");
                            void operation.run(
                              () => deleteModelRule(item.id, ruleId),
                              async (result) => {
                                notifyMutation(result, { title: "已删除匹配规则" });
                                await afterSave();
                              },
                              (err) => handleOperationError(err, "删除匹配规则失败", false),
                            );
                          }}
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
    </Panel>
  );
}

const initialModel: ModelDraft = {
  id: "",
  display_name: "",
  request_name: "",
  catalog_id: null,
  follow_catalog: false,
  rules: [],
};

export const modelResource: Resource<"models", ModelDraft> = {
  category: "models",
  initial: initialModel,
  Editor: ModelFields,
  patch: modelPatch,
  Additional: ModelRules,
  BeforeList: CatalogStatusStrip,
  label: (item) => item.request_name,
  create: ({ request_name, display_name, catalog_id, follow_catalog }): NewPublicModel => ({
    request_name,
    display_name,
    catalog_id,
    follow_catalog: !!catalog_id && follow_catalog,
  }),
  Columns: [
    {
      title: "显示名称",
      display: (item) =>
        item.display_name?.trim() ? item.display_name : <span className="text-muted-foreground">—</span>,
    },
    {
      title: "Models.dev 目录",
      display: (item) =>
        item.catalog_id ? (
          <code className="text-xs">{item.catalog_id}</code>
        ) : (
          <span className="text-muted-foreground">未关联</span>
        ),
    },
    {
      title: "自动跟随",
      display: (item) =>
        item.catalog_id ? (
          <Badge tone={item.follow_catalog ? "good" : "neutral"}>
            {item.follow_catalog ? "自动跟随" : "仅关联"}
          </Badge>
        ) : (
          <Badge tone="neutral" dot={false}>未关联</Badge>
        ),
    },
    {
      title: "匹配规则",
      display: (item) => {
        const rules = item.rules ?? [];
        if (!rules.length) {
          return (
            <span className="text-muted-foreground">
              {item.follow_catalog && item.catalog_id ? "仅自动跟随" : "暂无规则"}
            </span>
          );
        }
        const enabledCount = rules.filter((rule) => rule.enabled).length;
        return (
          <Badge tone={enabledCount > 0 ? "good" : "neutral"} dot={false} className="mono-num">
            {enabledCount} 启用 / 共 {rules.length} 条
          </Badge>
        );
      },
    },
  ],
};

function PolicyFields({ value, onChange, error }: {
  value: PolicyDraft;
  onChange: (value: PolicyDraft) => void;
  error?: Error;
}) {
  const sourceText = value.source ?? "";
  const liveLineCount = sourceText.length === 0 ? 0 : sourceText.split(/\r?\n/).length;
  const sourceProblem =
    error instanceof APIError &&
    (error.problem.line != null || error.problem.field === "source" || error.problem.code === "invalid_input")
      ? error.problem
      : undefined;

  const templateMenuId = useId();
  const [templateMenuOpen, setTemplateMenuOpen] = useState(false);
  const [pendingTemplate, setPendingTemplate] = useState<PolicyTemplate | null>(null);
  const [popoverStyle, setPopoverStyle] = useState<{
    left: number;
    width: number;
    top?: number;
    bottom?: number;
    maxHeight: number;
  }>();
  const templateTriggerRef = useRef<HTMLButtonElement>(null);
  const templatePopoverRef = useRef<HTMLDivElement>(null);

  const [copiedSpec, setCopiedSpec] = useState(false);
  const [copiedFix, setCopiedFix] = useState(false);
  const specTimerRef = useRef<number | undefined>(undefined);
  const fixTimerRef = useRef<number | undefined>(undefined);

  useEffect(
    () => () => {
      if (specTimerRef.current !== undefined) window.clearTimeout(specTimerRef.current);
      if (fixTimerRef.current !== undefined) window.clearTimeout(fixTimerRef.current);
    },
    [],
  );

  useLayoutEffect(() => {
    if (!templateMenuOpen) {
      setPopoverStyle(undefined);
      return;
    }
    function updatePosition() {
      const box = templateTriggerRef.current?.getBoundingClientRect();
      if (!box) return;
      const gap = 4;
      const margin = 12;
      const viewportLimit = Math.max(200, window.innerWidth - margin * 2);
      const width = Math.min(Math.max(box.width, 360), viewportLimit);
      const maxLeft = Math.max(margin, window.innerWidth - width - margin);
      const left = Math.min(Math.max(margin, box.left), maxLeft);
      const spaceBelow = window.innerHeight - box.bottom - gap - margin;
      const spaceAbove = box.top - gap - margin;
      const flipUp = spaceBelow < 220 && spaceAbove > spaceBelow;
      const maxHeight = Math.max(140, Math.min(380, flipUp ? spaceAbove : spaceBelow));
      setPopoverStyle(
        flipUp
          ? { left, width, bottom: window.innerHeight - box.top + gap, maxHeight }
          : { left, width, top: box.bottom + gap, maxHeight },
      );
    }
    updatePosition();
    window.addEventListener("scroll", updatePosition, true);
    window.addEventListener("resize", updatePosition);
    return () => {
      window.removeEventListener("scroll", updatePosition, true);
      window.removeEventListener("resize", updatePosition);
    };
  }, [templateMenuOpen]);

  useEffect(() => {
    if (!templateMenuOpen) return;
    function handlePointerDown(event: PointerEvent) {
      const target = event.target as Node | null;
      if (!target) return;
      if (templateTriggerRef.current?.contains(target) || templatePopoverRef.current?.contains(target)) return;
      setTemplateMenuOpen(false);
    }
    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === "Escape") {
        setTemplateMenuOpen(false);
        templateTriggerRef.current?.focus();
      }
    }
    document.addEventListener("pointerdown", handlePointerDown);
    document.addEventListener("keydown", handleKeyDown);
    return () => {
      document.removeEventListener("pointerdown", handlePointerDown);
      document.removeEventListener("keydown", handleKeyDown);
    };
  }, [templateMenuOpen]);

  function applyTemplate(template: PolicyTemplate) {
    onChange({ ...value, source: template.source });
    toast.success(`已插入模板「${template.label}」`, { dedupeKey: "policy-template" });
  }

  function handleSelectTemplate(template: PolicyTemplate) {
    setTemplateMenuOpen(false);
    if (sourceText.trim() === "") {
      applyTemplate(template);
    } else {
      setPendingTemplate(template);
    }
  }

  async function copyToClipboard(text: string): Promise<boolean> {
    if (!navigator.clipboard?.writeText) {
      toast.warn("复制失败，请检查浏览器剪贴板权限（需在 HTTPS 或本地环境下使用）", { duration: 4000, dedupeKey: "clipboard-copy" });
      return false;
    }
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      toast.warn("复制失败，请检查浏览器剪贴板权限（需在 HTTPS 或本地环境下使用）", { duration: 4000, dedupeKey: "clipboard-copy" });
      return false;
    }
  }

  async function handleCopySpec() {
    if (specTimerRef.current !== undefined) window.clearTimeout(specTimerRef.current);
    const ok = await copyToClipboard(STARLARK_LLM_SPEC);
    if (!ok) return;
    setCopiedSpec(true);
    toast.success("已复制 AI 编写规范，可直接粘贴给 AI", { dedupeKey: "clipboard-copy" });
    specTimerRef.current = window.setTimeout(() => setCopiedSpec(false), 2000);
  }

  async function handleCopyFixPrompt() {
    if (!sourceProblem) return;
    if (fixTimerRef.current !== undefined) window.clearTimeout(fixTimerRef.current);
    const ok = await copyToClipboard(buildPolicyFixPrompt(sourceText, sourceProblem));
    if (!ok) return;
    setCopiedFix(true);
    toast.success("已复制当前源码、报错与 AI 编写规范", { dedupeKey: "clipboard-copy" });
    fixTimerRef.current = window.setTimeout(() => setCopiedFix(false), 2000);
  }

  return (
    <>
      <Identity value={value} onChange={(next) => onChange({ ...value, display_name: next.display_name ?? null })} />
      <section aria-label="策略编辑器" className="grid gap-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <h2 className="text-[13.5px] font-semibold">Starlark 源码</h2>
            <Badge tone="neutral" dot={false} className="mono-num">{liveLineCount} 行</Badge>
          </div>
          <div className="flex flex-wrap items-center gap-1.5">
            <Button
              ref={templateTriggerRef}
              variant="outline"
              type="button"
              aria-haspopup="menu"
              aria-expanded={templateMenuOpen}
              aria-controls={templateMenuOpen ? templateMenuId : undefined}
              onClick={() => setTemplateMenuOpen((prev) => !prev)}
            >
              <FileCode2 size={13} />
              插入模板
              <ChevronDown size={13} data-open={templateMenuOpen || undefined} className="filter-chevron" />
            </Button>
            <Button variant="outline" type="button" onClick={() => void handleCopySpec()}>
              {copiedSpec ? <Check size={13} /> : <Copy size={13} />}
              {copiedSpec ? "已复制规范" : "复制 AI 编写规范"}
            </Button>
            {sourceProblem && (
              <Button variant="outline" type="button" onClick={() => void handleCopyFixPrompt()}>
                {copiedFix ? <Check size={13} /> : <Sparkles size={13} />}
                {copiedFix ? "已复制修复提示" : "复制给 AI 修复"}
              </Button>
            )}
          </div>
        </div>
        {templateMenuOpen && popoverStyle && createPortal(
          <div
            ref={templatePopoverRef}
            id={templateMenuId}
            role="menu"
            aria-label="策略模板"
            className="filter-popover"
            style={{
              left: popoverStyle.left,
              width: popoverStyle.width,
              top: popoverStyle.top,
              bottom: popoverStyle.bottom,
            }}
          >
            <div className="filter-popover-list" style={{ maxHeight: popoverStyle.maxHeight }}>
              {POLICY_TEMPLATES.map((template) => (
                <button
                  key={template.id}
                  type="button"
                  role="menuitem"
                  className="filter-popover-option !items-start"
                  onClick={() => handleSelectTemplate(template)}
                >
                  <div className="grid min-w-0 flex-1 gap-1 py-0.5">
                    <span className="font-medium text-foreground">{template.label}</span>
                    <div className="flex flex-wrap items-center gap-1">
                      {template.hooks.map((hook) => (
                        <code
                          key={hook}
                          className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground"
                        >
                          {hook}
                        </code>
                      ))}
                    </div>
                    <span className="text-xs leading-snug text-muted-foreground">{template.summary}</span>
                  </div>
                </button>
              ))}
            </div>
          </div>,
          document.body,
        )}
        <AlertDialog.Root
          open={pendingTemplate != null}
          onOpenChange={(open) => {
            if (!open) setPendingTemplate(null);
          }}
        >
          <AlertDialog.Portal>
            <AlertDialog.Overlay className="dialog-overlay" />
            <AlertDialog.Content className="dialog-content">
              <AlertDialog.Title className="text-base font-semibold">覆盖当前 Starlark 源码？</AlertDialog.Title>
              <AlertDialog.Description className="mt-2 text-[13px] leading-relaxed text-muted-foreground">
                {pendingTemplate
                  ? `插入模板「${pendingTemplate.label}」将替换编辑器中当前的全部源码内容。`
                  : "插入模板将替换编辑器中当前的全部源码内容。"}
              </AlertDialog.Description>
              <div className="dialog-actions">
                <AlertDialog.Cancel asChild>
                  <Button variant="outline" type="button">取消</Button>
                </AlertDialog.Cancel>
                <AlertDialog.Action asChild>
                  <Button
                    variant="danger"
                    type="button"
                    onClick={() => {
                      if (pendingTemplate) {
                        applyTemplate(pendingTemplate);
                        setPendingTemplate(null);
                      }
                    }}
                  >
                    确认覆盖
                  </Button>
                </AlertDialog.Action>
              </div>
            </AlertDialog.Content>
          </AlertDialog.Portal>
        </AlertDialog.Root>
        <Suspense fallback={<Loading />}>
          <SourceEditor
            value={sourceText}
            onChange={(source) => onChange({ ...value, source })}
            problem={error instanceof APIError ? error.problem : undefined}
          />
        </Suspense>
        <p className="text-xs text-muted-foreground">
          保存时自动校验语法与钩子签名并定位报错行；也可在本地运行{" "}
          <code>relay-leaf policy check</code> / <code>policy test</code> 离线验证。
        </p>
      </section>
    </>
  );
}

const referenceOwnerLabels: Record<PolicyOwnerKind, { label: string; category: "request-profiles" | "upstreams" | "credentials" }> = {
  request_profile: { label: "请求配置", category: "request-profiles" },
  upstream: { label: "上游", category: "upstreams" },
  credential: { label: "凭据", category: "credentials" },
};

function PolicyReferencesPanel({ references }: { references?: PolicyReference[] }) {
  const items = references ?? [];
  const activeCount = items.filter((ref) => ref.runtime_active).length;

  return (
    <Panel
      title="使用此策略的配置"
      description="已保存的挂接含停用项；仅当所属对象与挂接均启用时才会生效"
      actions={
        items.length > 0 ? (
          <>
            <Badge tone="neutral" dot={false} className="mono-num">
              已保存 {items.length} 处
            </Badge>
            <Badge tone={activeCount > 0 ? "good" : "neutral"} dot={false} className="mono-num">
              当前生效 {activeCount} 处
            </Badge>
          </>
        ) : undefined
      }
    >
      {items.length === 0 ? (
        <Empty>暂无已挂接的配置</Empty>
      ) : (
        <div className="table-scroll">
          <table className="data-table">
            <thead>
              <tr>
                <th scope="col">对象类型</th>
                <th scope="col">所属对象</th>
                <th scope="col">顺序</th>
                <th scope="col">挂接状态</th>
                <th scope="col">
                  <span className="inline-flex items-center gap-1">
                    恢复记忆
                    <HelpTip text="开启后，策略可记住该上游的参数兼容情况，后续请求自动避开已知错误" />
                  </span>
                </th>
                <th scope="col">当前生效</th>
              </tr>
            </thead>
            <tbody>
              {items.map((ref) => {
                const owner = Object.hasOwn(referenceOwnerLabels, ref.owner_kind)
                  ? referenceOwnerLabels[ref.owner_kind as PolicyOwnerKind]
                  : undefined;
                return (
                  <tr key={`${ref.owner_kind}-${ref.owner_id}-${ref.position}`}>
                    <td>
                      <Badge tone="neutral" dot={false}>
                        {owner?.label ?? ref.owner_kind}
                      </Badge>
                    </td>
                    <td>
                      {owner ? (
                        <ResourceReference
                          category={owner.category}
                          id={ref.owner_id}
                          fallbackName={ref.display_name}
                        />
                      ) : (
                        <IdPill id={ref.owner_id} />
                      )}
                    </td>
                    <td className="mono-num whitespace-nowrap text-xs">第 {ref.position} 项</td>
                    <td>
                      <Badge tone={ref.enabled ? "good" : "neutral"} dot={ref.enabled}>
                        {ref.enabled ? "已启用" : "已停用"}
                      </Badge>
                    </td>
                    <td className="whitespace-nowrap">
                      {ref.recovery_memory ? (
                        <Badge tone="good" dot={false}>开启</Badge>
                      ) : (
                        <span className="text-xs text-muted-foreground">关闭</span>
                      )}
                    </td>
                    <td>
                      <Badge tone={ref.runtime_active ? "good" : "neutral"} dot={ref.runtime_active}>
                        {ref.runtime_active ? "生效中" : "未生效"}
                      </Badge>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </Panel>
  );
}

const initialPolicy: PolicyDraft = { id: "", display_name: "", source: "" };
export const policyResource: Resource<"policies", PolicyDraft, PolicyReference> = {
  category: "policies",
  initial: initialPolicy,
  Editor: PolicyFields,
  Additional: PolicyReferencesPanel,
  create: ({ display_name, source }): PolicyInput => ({ display_name, source }),
  patch: (before, after, marks): PolicyEdit => {
    const display_name = change(before.display_name, after.display_name, marks.display_name);
    const source = change(before.source ?? "", after.source ?? "", marks.source);
    const result: PolicyEdit = {};
    if (display_name) result.display_name = display_name;
    if (source) result.source = source;
    return result;
  },
  Columns: [
    {
      title: "源码规模",
      display: (item) => (
        <Badge tone="neutral" dot={false} className="mono-num">
          {item.line_count ?? 0} 行
        </Badge>
      ),
    },
    {
      title: "已挂接配置",
      display: (item) => {
        const refs = [
          { key: "request-profiles", label: "请求配置", count: item.request_profile_count ?? 0 },
          { key: "upstreams", label: "上游", count: item.upstream_count ?? 0 },
          { key: "credentials", label: "凭据", count: item.credential_count ?? 0 },
        ].filter((entry) => entry.count > 0);
        if (!refs.length) return <span className="text-muted-foreground">未挂接</span>;
        return (
          <div className="flex flex-wrap items-center gap-1.5">
            {refs.map((entry) => (
              <Badge key={entry.key} tone="good" dot={false}>
                <span>
                  {entry.label} <span className="mono-num">×{entry.count}</span>
                </span>
              </Badge>
            ))}
          </div>
        );
      },
    },
  ],
};

function CatalogCandidates({
  baseID,
  followCatalog,
  toggleDisabled,
  onToggleFollow,
  existingExactPatterns,
  onPick,
}: {
  baseID: string | null;
  followCatalog: boolean;
  toggleDisabled?: boolean;
  onToggleFollow?: () => void;
  existingExactPatterns?: ReadonlySet<string>;
  onPick: (id: string) => void;
}) {
  const client = useQueryClient();
  const refreshOperation = useOperation<MutationResult>();
  const refreshProblemModal = useProblemModal(refreshOperation.error);
  const [onlyMatched, setOnlyMatched] = useState(false);
  const query = useQuery({
    ...catalogCandidatesQuery(baseID ?? ""),
    enabled: !!baseID,
  });

  useEffect(() => {
    setOnlyMatched(false);
  }, [baseID]);

  if (!baseID) return null;

  const rawCandidates: CatalogCandidate[] = query.data?.candidates ?? [];
  const matchedCount = rawCandidates.filter((candidate) => candidate.matches.length > 0).length;
  const sortedCandidates = [...rawCandidates].sort((a, b) => {
    const aMatched = a.matches.length > 0 ? 1 : 0;
    const bMatched = b.matches.length > 0 ? 1 : 0;
    if (aMatched !== bMatched) return bMatched - aMatched;
    return 0;
  });
  const visibleCandidates = onlyMatched
    ? sortedCandidates.filter((candidate) => candidate.matches.length > 0)
    : sortedCandidates;

  return (
    <section aria-label="目录候选模型" className="profile-section-card">
      <div className="profile-section-head">
        <div className="min-w-0 grid gap-1">
          <h3 className="inline-flex flex-wrap items-center gap-2">
            <span>Models.dev 目录候选模型</span>
            <code className="rounded bg-card px-1.5 py-0.5 text-xs font-normal">{baseID}</code>
            {followCatalog ? (
              <Badge tone="good">自动跟随</Badge>
            ) : (
              <Badge tone="neutral">仅关联</Badge>
            )}
          </h3>
          <p className="text-xs text-muted-foreground">
            {followCatalog
              ? "以下目录候选模型会自动参与匹配并随目录更新；如需固定某条，可转为手工规则。"
              : "以下目录候选模型不会自动生效；可开启自动跟随，或按需采纳为手工规则。"}
          </p>
        </div>
        {onToggleFollow && (
          <div className="shrink-0">
            <Button
              variant={followCatalog ? "outline" : "default"}
              disabled={toggleDisabled}
              onClick={onToggleFollow}
            >
              {followCatalog ? "关闭自动跟随" : "开启自动跟随"}
            </Button>
          </div>
        )}
      </div>

      <ProblemModal
        error={refreshOperation.error}
        open={refreshProblemModal.open}
        onDismiss={refreshProblemModal.dismiss}
        onReload={() =>
          void query.refetch().then((evidence) => {
            if (evidence.isSuccess) refreshOperation.clearError();
          })
        }
      />
      {!!refreshOperation.error &&
        ((!!refreshProblemModal.kind && !refreshProblemModal.open) ||
          (refreshOperation.blocked && !refreshProblemModal.kind)) && (
          <ErrorNotice
            error={refreshOperation.error}
            reload={() =>
              void query.refetch().then((evidence) => {
                if (evidence.isSuccess) refreshOperation.clearError();
              })
            }
          />
        )}
      {query.isLoading && <Loading />}
      {query.error && <ErrorNotice error={query.error} reload={() => void query.refetch()} />}
      {query.data && !query.data.base_found && (
        <div role="status" className="notice notice-warn">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <strong>{query.data.unavailable ? "Models.dev 目录暂不可用，暂时无法核查" : "Models.dev 目录中未找到"} <code>{baseID}</code></strong>
              <p>原有目录关联和手工规则均不受影响，可更新 Models.dev 目录后重新核查。</p>
            </div>
            <Confirm
              label={<><RefreshCw size={14} className={refreshOperation.busy ? "animate-spin" : ""} />更新目录</>}
              title="更新 Models.dev 目录"
              description={catalogRefreshDescription}
              confirmLabel="更新目录"
              dangerous={false}
              disabled={refreshOperation.busy || refreshOperation.blocked}
              onConfirm={() =>
                void refreshOperation.run(
                  () => refreshCatalog(),
                  async (result) => {
                    notifyMutation(result, { title: "Models.dev 目录已更新", dedupeKey: "catalog-refresh" });
                    await invalidateCatalogQueries(client);
                  },
                  (err) => {
                    if (!classifyBlockingProblem(err)) {
                      notifyError(err, { title: "Models.dev 目录更新失败", dedupeKey: "catalog-refresh-err" });
                    }
                  },
                )
              }
            />
          </div>
        </div>
      )}
      {query.data?.base_found && rawCandidates.length === 0 && (
        <Empty>该目录项下暂无候选模型</Empty>
      )}
      {!!rawCandidates.length && (
        <div className="grid gap-2.5">
          <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
            <span className="mono-num">
              共 {rawCandidates.length} 条目录候选模型，其中 {matchedCount} 条已命中当前凭据名单（已置顶）
            </span>
            <label className="inline-flex cursor-pointer items-center gap-1.5 text-foreground">
              <input
                type="checkbox"
                checked={onlyMatched}
                onChange={(event) => setOnlyMatched(event.target.checked)}
              />
              仅看命中凭据（{matchedCount}）
            </label>
          </div>
          {visibleCandidates.length === 0 ? (
            <Empty>暂无目录候选模型命中上游凭据名单，可取消勾选「仅看命中凭据」查看全部</Empty>
          ) : (
            <div className="table-scroll rounded-[7px] border border-border bg-card">
              <table className="data-table">
                <thead>
                  <tr>
                    <th scope="col">目录候选模型</th>
                    <th scope="col">命中凭据名单</th>
                    <th scope="col" className="text-right">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {visibleCandidates.map((candidate) => {
                    const alreadyAdded = existingExactPatterns?.has(candidate.wire_id) ?? false;
                    return (
                      <tr key={candidate.wire_id}>
                        <td>
                          <div className="flex flex-wrap items-center gap-1.5">
                            <code className="text-xs font-medium">{candidate.wire_id}</code>
                            {alreadyAdded && <Badge tone="neutral" dot={false}>已转为手工规则</Badge>}
                          </div>
                        </td>
                        <td>
                          {candidate.matches.length ? (
                            <div className="grid gap-1.5">
                              {candidate.matches.map((match) => {
                                const protocolLabel = protocols[match.native_interface] ?? match.native_interface;
                                return (
                                  <div
                                    key={match.credential_id + "-" + match.native_interface}
                                    className="flex flex-wrap items-center gap-1.5 text-xs"
                                  >
                                    <span className="text-muted-foreground">上游</span>
                                    <ResourceReference category="upstreams" id={match.upstream_id} />
                                    <span className="text-muted-foreground">· 凭据</span>
                                    <ResourceReference category="credentials" id={match.credential_id} />
                                    <span className="text-muted-foreground">·</span>
                                    <Badge tone="neutral" dot={false}>{protocolLabel}</Badge>
                                  </div>
                                );
                              })}
                            </div>
                          ) : (
                            <span className="text-xs text-muted-foreground">当前无凭据名单命中</span>
                          )}
                        </td>
                        <td className="text-right">
                          <Button variant={followCatalog ? "quiet" : "outline"} onClick={() => onPick(candidate.wire_id)}>
                            {followCatalog ? "转为手工规则" : "采纳为精确规则"}
                          </Button>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </div>
      )}
    </section>
  );
}
