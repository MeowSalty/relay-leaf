import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Check, Plus, RefreshCw, Save, Search, Trash2 } from "lucide-react";
import { lazy, Suspense, useState } from "react";
import { api, APIError, change, type Marks, type MutationResult } from "./api";
import { Identity, protocols, type Item, type Protocol } from "./configuration";
import { refreshResources, type Resource, useOperation } from "./resources";
import {
  Badge, Button, Checkbox, Confirm, DateTime, Empty, ErrorNotice, Field, IdPill, Loading,
  MutationNotice, Panel, ResourceReference,
} from "./ui";

const SourceEditor = lazy(() => import("./source-editor"));

type Match = { mode: "exact" | "contains" | "regex"; pattern: string; ignore_case: boolean };
type Rule = Match & { id?: string; enabled: boolean };
type Model = Item & {
  request_name: string;
  catalog_id: string | null;
  follow_catalog: boolean;
  rules: Rule[];
  next_follow?: boolean | null;
};
type Policy = Item & {
  source: string;
  line_count?: number;
  upstream_count?: number;
  credential_count?: number;
  request_profile_count?: number;
};

const initialRule: Rule = { mode: "exact", pattern: "", ignore_case: false, enabled: true };
const matchLabels: Record<Match["mode"], string> = {
  exact: "精确匹配",
  contains: "包含子串",
  regex: "正则表达式",
};

function modelPatch(before: Model, after: Model, marks: Marks) {
  const request_name = change(before.request_name, after.request_name, marks.request_name);
  const display_name = change(before.display_name, after.display_name, marks.display_name);
  const catalog_id = change(before.catalog_id ?? null, after.catalog_id ?? null, marks.catalog_id);
  const pickedFollow = after.next_follow ?? after.follow_catalog;
  let follow_catalog = change(before.follow_catalog, pickedFollow, marks.follow_catalog);
  if (before.follow_catalog && catalog_id?.value) {
    if (after.next_follow == null) throw new Error("请选择是否继续跟随新的目录 ID。");
    if (!follow_catalog && typeof marks.follow_catalog === "string") {
      follow_catalog = { baseline: marks.follow_catalog, value: pickedFollow };
    }
  }
  return Object.fromEntries(
    Object.entries({ request_name, display_name, catalog_id, follow_catalog }).filter(([, value]) => value),
  );
}

function ModelFields({ value, onChange }: { value: Model; onChange: (value: Model) => void }) {
  return (
    <>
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
        <Identity value={value} onChange={(next) => onChange({ ...value, ...next })} />
      </div>

      <div className="profile-section-card">
        <div className="profile-section-head">
          <h3>Models.dev 基准目录关联</h3>
          <div className="flex flex-wrap items-center gap-2">
            {value.catalog_id ? (
              <>
                <Badge tone={value.next_follow ?? value.follow_catalog ? "good" : "neutral"}>
                  {value.next_follow ?? value.follow_catalog ? "跟随更新" : "仅关联基准"}
                </Badge>
                <Button
                  variant="quiet"
                  onClick={() => onChange({ ...value, catalog_id: null, follow_catalog: false, next_follow: false })}
                >
                  取消关联
                </Button>
              </>
            ) : (
              <Badge tone="neutral" dot={false}>未关联</Badge>
            )}
          </div>
        </div>

        <Field label="Models.dev 目录 ID">
          <input
            className="font-mono"
            placeholder="例如 openai/gpt-4.1（留空表示不关联）"
            value={value.catalog_id ?? ""}
            onChange={(event) => {
              const catalog_id = event.target.value || null;
              onChange({ ...value, catalog_id, next_follow: catalog_id ? null : false });
            }}
          />
        </Field>

        {value.catalog_id && value.id && value.follow_catalog && value.next_follow !== undefined ? (
          <Field label="新目录的跟随方式">
            <select
              required
              value={value.next_follow == null ? "" : String(value.next_follow)}
              onChange={(event) =>
                onChange({ ...value, next_follow: event.target.value === "" ? null : event.target.value === "true" })
              }
            >
              <option value="">请选择…</option>
              <option value="true">跟随该目录 ID</option>
              <option value="false">仅关联目录 ID</option>
            </select>
          </Field>
        ) : (
          value.catalog_id && (
            <div className="profile-toggle-row">
              <div>
                <div className="text-[13px] font-medium">跟随该目录 ID 更新</div>
                <div className="text-xs text-muted-foreground">更新目录时自动同步该基准下的 wire model 范围，不影响手工规则。</div>
              </div>
              <input
                type="checkbox"
                aria-label="跟随该目录 ID"
                checked={value.next_follow ?? value.follow_catalog}
                onChange={(event) => onChange({ ...value, follow_catalog: event.target.checked, next_follow: undefined })}
              />
            </div>
          )
        )}

        <CatalogPicker
          defaultOpen={!value.id}
          currentCatalogID={value.catalog_id}
          onPick={(entry) => {
            const split = entry.id.indexOf("/");
            const defaultName = split > 0 && split + 1 < entry.id.length ? entry.id.slice(split + 1) : "";
            onChange({
              ...value,
              catalog_id: entry.id,
              next_follow: null,
              request_name: !value.id && !value.request_name ? defaultName : value.request_name,
              display_name: !value.display_name?.trim() && entry.name ? entry.name : value.display_name,
            });
          }}
        />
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
  const query = useQuery({
    queryKey: ["catalog-status"],
    queryFn: ({ signal }) => api<{ fetched_at?: string }>("/catalog?limit=1", { signal }),
  });
  const fetchedAt = query.data?.fetched_at;

  return (
    <div className="mb-4 grid gap-3">
      <section aria-label="Models.dev 基准目录状态" className="surface px-4.5 py-2.5">
        <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-xs">
            <span className="font-semibold text-foreground">Models.dev 基准目录</span>
            {query.isLoading ? (
              <span className="text-muted-foreground">正在读取快照状态…</span>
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
              <Badge tone="warn">尚未拉取</Badge>
            )}
          </div>
          <Confirm
            label={<><RefreshCw size={14} className={operation.busy ? "animate-spin" : ""} />更新目录</>}
            title="更新 Models.dev 基准目录"
            description="从 Models.dev 下载最新完整目录快照并写入本地数据库。保存后，开启「跟随更新」的公开模型将按新目录重新核查候选范围。"
            dangerous={false}
            disabled={operation.busy || operation.blocked}
            onConfirm={() =>
              void operation.run(
                () => api("/catalog/refresh", { method: "POST", body: {} }),
                () => invalidateCatalogQueries(client),
              )
            }
          />
        </div>
      </section>
      {query.error && (
        <ErrorNotice error={query.error} message="暂时无法读取本地目录快照状态。" reload={() => void query.refetch()} />
      )}
      <MutationNotice data={operation.data} />
      {operation.error && (
        <ErrorNotice
          error={operation.error}
          reload={
            operation.blocked
              ? () =>
                  void query.refetch().then((evidence) => {
                    if (evidence.isSuccess) operation.clearError();
                  })
              : undefined
          }
        />
      )}
    </div>
  );
}

function CatalogPicker({
  defaultOpen = false,
  currentCatalogID,
  onPick,
}: {
  defaultOpen?: boolean;
  currentCatalogID: string | null;
  onPick: (entry: { id: string; name: string }) => void;
}) {
  const client = useQueryClient();
  const [search, setSearch] = useState("");
  const [term, setTerm] = useState<string>();
  const operation = useOperation<MutationResult>();
  const query = useQuery({
    queryKey: ["catalog", term],
    enabled: term !== undefined,
    queryFn: ({ signal }) =>
      api<{ items: { id: string; name: string }[]; fetched_at?: string }>(
        "/catalog?" + new URLSearchParams({ q: term ?? "", limit: "20" }),
        { signal },
      ),
  });
  return (
    <details className="field-group bg-card" open={defaultOpen}>
      <summary>
        <strong>查询 Models.dev 目录</strong>
      </summary>
      <div className="field-group-content">
        <div className="field">
          <label htmlFor="models-catalog-search">目录搜索词</label>
          <div className="catalog-input-line">
            <input
              id="models-catalog-search"
              placeholder="输入模型名称或 provider/model 关键字…"
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                  event.preventDefault();
                  if (term === search) void query.refetch();
                  else setTerm(search);
                }
              }}
            />
            <div className="form-actions">
              <Button
                variant="outline"
                disabled={query.isFetching}
                onClick={() => {
                  if (term === search) void query.refetch();
                  else setTerm(search);
                }}
              >
                <Search size={14} />搜索目录
              </Button>
              <Confirm
                label={<><RefreshCw size={14} className={operation.busy ? "animate-spin" : ""} />更新目录</>}
                title="更新 Models.dev 基准目录"
                description="从 Models.dev 下载完整目录快照。保存后，启用跟随的公开模型关联将按新目录检查。"
                dangerous={false}
                disabled={operation.busy || operation.blocked}
                onConfirm={() =>
                  void operation.run(
                    () => api("/catalog/refresh", { method: "POST", body: {} }),
                    async () => {
                      setTerm(search);
                      await invalidateCatalogQueries(client);
                      await query.refetch();
                    },
                  )
                }
              />
            </div>
          </div>
        </div>
        <MutationNotice data={operation.data} />
        {operation.error && (
          <ErrorNotice
            error={operation.error}
            reload={
              operation.blocked
                ? () => {
                    if (term === undefined) setTerm(search);
                    else
                      void query.refetch().then((evidence) => {
                        if (evidence.isSuccess) operation.clearError();
                      });
                  }
                : undefined
            }
          />
        )}
        {query.isFetching && <Loading />}
        {query.error && <ErrorNotice error={query.error} />}
        {query.data?.fetched_at && (
          <p className="text-xs text-muted-foreground">
            目录快照更新时间：<DateTime value={query.data.fetched_at} />
          </p>
        )}
        {query.data?.items?.length === 0 && (
          <Empty>
            {query.data.fetched_at
              ? "当前已保存目录中无匹配条目"
              : "本地尚未拉取 Models.dev 快照，可点击右侧「更新目录」获取"}
          </Empty>
        )}
        {!!query.data?.items?.length && (
          <div className="table-scroll rounded-[7px] border border-border">
            <table className="data-table">
              <thead>
                <tr>
                  <th scope="col">名称</th>
                  <th scope="col">基准 ID</th>
                  <th scope="col" className="text-right">操作</th>
                </tr>
              </thead>
              <tbody>
                {query.data.items.map((entry) => {
                  const active = currentCatalogID === entry.id;
                  return (
                    <tr key={entry.id}>
                      <td className="font-medium">{entry.name}</td>
                      <td><code className="text-xs">{entry.id}</code></td>
                      <td className="text-right">
                        {active ? (
                          <Badge tone="good"><Check size={12} />当前已选</Badge>
                        ) : (
                          <Button variant="outline" onClick={() => onPick(entry)}>关联基准</Button>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </details>
  );
}

function RuleFields({ value, onChange }: { value: Rule; onChange: (value: Rule) => void }) {
  return (
    <>
      <div className="form-grid">
        <Field label="匹配方式" hint={value.mode === "regex" ? "使用 Go RE2 语法。" : undefined}>
          <select
            value={value.mode}
            onChange={(event) => onChange({ ...value, mode: event.target.value as Match["mode"] })}
          >
            {Object.entries(matchLabels).map(([key, label]) => (
              <option key={key} value={key}>{label}</option>
            ))}
          </select>
        </Field>
        <Field label="匹配模式 (wire model)">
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

function ModelRules({ item, marks, reload }: { item: Model; marks: Marks; reload: () => Promise<void> }) {
  const client = useQueryClient();
  const operation = useOperation<MutationResult>();
  const [draft, setDraft] = useState<Rule>();
  const [editBase, setEditBase] = useState<{ value: Rule; marks: Marks }>();
  const path = "/models/" + item.id + "/rules";
  const rules = item.rules ?? [];
  const enabledCount = rules.filter((rule) => rule.enabled).length;

  function ruleMarkRecord(ruleId?: string): Marks {
    if (!ruleId || typeof marks.rules !== "object" || marks.rules === null) return {};
    const entry = marks.rules[ruleId];
    return typeof entry === "object" && entry !== null ? entry : {};
  }

  function select(rule?: Rule) {
    if (!rule) {
      setDraft(initialRule);
      setEditBase(undefined);
      return;
    }
    setDraft(rule);
    setEditBase({ value: rule, marks: ruleMarkRecord(rule.id) });
  }

  async function refresh() {
    await reload();
    setDraft(undefined);
    setEditBase(undefined);
    operation.clearError();
  }

  async function afterSave() {
    setDraft(undefined);
    setEditBase(undefined);
    await reload();
    await refreshResources(client);
  }

  function submit() {
    if (!draft || operation.blocked || operation.busy) return;
    void operation.run(async () => {
      if (!editBase) return api(path, { method: "POST", body: draft });
      const match = ({ mode, pattern, ignore_case }: Rule): Match => ({ mode, pattern, ignore_case });
      const body = {
        match: change(match(editBase.value), match(draft), editBase.marks.match),
        enabled: change(editBase.value.enabled, draft.enabled, editBase.marks.enabled),
      };
      if (!body.match && !body.enabled) throw new Error("没有要保存的修改。");
      return api(path + "/" + draft.id, { method: "PATCH", body });
    }, afterSave);
  }

  function toggleEnabled(rule: Rule) {
    if (!rule.id || operation.blocked || operation.busy) return;
    const ruleMarks = ruleMarkRecord(rule.id);
    void operation.run(async () => {
      const enabled = change(rule.enabled, !rule.enabled, ruleMarks.enabled);
      return api(path + "/" + rule.id, { method: "PATCH", body: { enabled } });
    }, afterSave);
  }

  const exactPatterns = new Set(rules.filter((rule) => rule.mode === "exact").map((rule) => rule.pattern));
  const showRulesBody = !!(operation.data || operation.error || item.catalog_id || draft);

  return (
    <Panel
      title="实际 wire model 匹配规则"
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
      {showRulesBody && (
        <div className="form">
          <MutationNotice data={operation.data} />
          {operation.error && (
            <ErrorNotice error={operation.error} reload={operation.blocked ? () => void refresh() : undefined} />
          )}

          <CatalogCandidates
            baseID={item.catalog_id}
            existingExactPatterns={exactPatterns}
            onPick={(wireID) => {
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
                  <span>{editBase ? "编辑匹配规则" : "新建匹配规则"}</span>
                  {editBase && draft.id && <IdPill id={draft.id} />}
                </h3>
              </div>
              <RuleFields value={draft} onChange={setDraft} />
              <div className="form-actions">
                <Button type="submit" disabled={operation.busy || operation.blocked}>
                  <Save size={14} />{editBase ? "保存规则" : "创建规则"}
                </Button>
                <Button
                  variant="outline"
                  onClick={() => {
                    setDraft(undefined);
                    setEditBase(undefined);
                  }}
                >
                  取消
                </Button>
              </div>
            </form>
          )}
        </div>
      )}

      {!rules.length && <Empty>暂无匹配规则</Empty>}
      {!!rules.length && (
        <div className={showRulesBody ? "table-scroll border-t border-border" : "table-scroll"}>
          <table className="data-table">
            <thead>
              <tr>
                <th scope="col">规则编号</th>
                <th scope="col">匹配方式</th>
                <th scope="col">匹配值 (wire model)</th>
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
                        <Badge tone="neutral" dot={false}>{matchLabels[rule.mode]}</Badge>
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
                          description="删除将永久移除此匹配规则；实际路由目标仍按剩余启用规则及调用方请求配置准入条件判定。"
                          disabled={operation.busy || operation.blocked}
                          onConfirm={() =>
                            void operation.run(() => api(path + "/" + rule.id, { method: "DELETE" }), afterSave)
                          }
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

const initialModel: Model = {
  id: "",
  display_name: "",
  request_name: "",
  catalog_id: null,
  follow_catalog: false,
  rules: [],
};

export const modelResource: Resource<Model> = {
  category: "models",
  initial: initialModel,
  Editor: ModelFields,
  patch: modelPatch,
  Additional: ModelRules,
  BeforeList: CatalogStatusStrip,
  label: (item) => item.request_name,
  create: ({ request_name, display_name, catalog_id, follow_catalog }) => ({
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
      title: "Models.dev 基准",
      display: (item) =>
        item.catalog_id ? (
          <code className="text-xs">{item.catalog_id}</code>
        ) : (
          <span className="text-muted-foreground">未关联</span>
        ),
    },
    {
      title: "基准跟随",
      display: (item) => (
        <Badge tone={item.follow_catalog ? "good" : "neutral"}>
          {item.follow_catalog ? "跟随更新" : "未跟随"}
        </Badge>
      ),
    },
    {
      title: "匹配规则",
      display: (item) => {
        const rules = item.rules ?? [];
        if (!rules.length) return <span className="text-muted-foreground">暂无规则</span>;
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
  value: Policy;
  onChange: (value: Policy) => void;
  error?: Error;
}) {
  const sourceText = value.source ?? "";
  const liveLineCount = sourceText.length === 0 ? 0 : sourceText.split(/\r?\n/).length;
  return (
    <>
      <Identity value={value} onChange={(next) => onChange({ ...value, ...next })} />
      <section aria-label="策略编辑器" className="grid gap-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-[13.5px] font-semibold">Starlark 源码</h2>
          <Badge tone="neutral" dot={false} className="mono-num">{liveLineCount} 行</Badge>
        </div>
        <Suspense fallback={<Loading />}>
          <SourceEditor
            value={sourceText}
            onChange={(source) => onChange({ ...value, source })}
            problem={error instanceof APIError ? error.problem : undefined}
          />
        </Suspense>
        <p className="text-xs text-muted-foreground">
          保存时由服务端编译校验 Starlark 语法与钩子签名；若存在语法错误将在上方编辑器中高亮定位到具体行列。
        </p>
      </section>
    </>
  );
}

const initialPolicy: Policy = { id: "", display_name: "", source: "" };
export const policyResource: Resource<Policy> = {
  category: "policies",
  initial: initialPolicy,
  Editor: PolicyFields,
  create: ({ display_name, source }) => ({ display_name, source }),
  patch: (before, after, marks) =>
    Object.fromEntries(
      Object.entries({
        display_name: change(before.display_name, after.display_name, marks.display_name),
        source: change(before.source, after.source, marks.source),
      }).filter(([, value]) => value),
    ),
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
      title: "当前挂接引用",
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

function CatalogCandidates({ baseID, existingExactPatterns, onPick }: {
  baseID: string | null;
  existingExactPatterns?: ReadonlySet<string>;
  onPick: (id: string) => void;
}) {
  const client = useQueryClient();
  const refreshOperation = useOperation<MutationResult>();
  const query = useQuery({
    queryKey: ["catalog-candidates", baseID],
    enabled: !!baseID,
    queryFn: ({ signal }) =>
      api<{
        base_found: boolean;
        fetched_at?: string;
        candidates: {
          wire_id: string;
          matches: { credential_id: string; upstream_id: string; native_interface: string }[];
        }[];
      }>("/catalog?" + new URLSearchParams({ base_id: baseID ?? "" }), { signal }),
  });

  if (!baseID) return null;

  return (
    <section aria-label="目录实际调用 ID" className="profile-section-card">
      <div className="profile-section-head">
        <h3 className="inline-flex flex-wrap items-center gap-2">
          <span>Models.dev 基准候选对照</span>
          <code className="rounded bg-card px-1.5 py-0.5 text-xs font-normal">{baseID}</code>
        </h3>
      </div>

      <MutationNotice data={refreshOperation.data} />
      {refreshOperation.error && (
        <ErrorNotice
          error={refreshOperation.error}
          reload={
            refreshOperation.blocked
              ? () =>
                  void query.refetch().then((evidence) => {
                    if (evidence.isSuccess) refreshOperation.clearError();
                  })
              : undefined
          }
        />
      )}
      {query.isLoading && <Loading />}
      {query.error && <ErrorNotice error={query.error} reload={() => void query.refetch()} />}
      {query.data && !query.data.base_found && (
        <div role="status" className="notice notice-warn">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <strong>当前本地目录快照中未找到关联基准 <code>{baseID}</code></strong>
              <p>原有基准关联与已保存的匹配规则均不受影响；可更新 Models.dev 目录后重新核查。</p>
            </div>
            <Confirm
              label={<><RefreshCw size={14} className={refreshOperation.busy ? "animate-spin" : ""} />更新目录</>}
              title="更新 Models.dev 基准目录"
              description="从 Models.dev 下载最新完整目录快照并写入本地数据库。保存后，将重新核查当前关联基准及启用跟随的公开模型。"
              dangerous={false}
              disabled={refreshOperation.busy || refreshOperation.blocked}
              onConfirm={() =>
                void refreshOperation.run(
                  () => api("/catalog/refresh", { method: "POST", body: {} }),
                  () => invalidateCatalogQueries(client),
                )
              }
            />
          </div>
        </div>
      )}
      {query.data?.base_found && query.data.candidates.length === 0 && (
        <Empty>该基准下暂无候选调用 ID</Empty>
      )}
      {!!query.data?.candidates.length && (
        <div className="table-scroll rounded-[7px] border border-border bg-card">
          <table className="data-table">
            <thead>
              <tr>
                <th scope="col">候选实际调用 ID</th>
                <th scope="col">凭据名单精确命中</th>
                <th scope="col" className="text-right">操作</th>
              </tr>
            </thead>
            <tbody>
              {query.data.candidates.map((candidate) => {
                const alreadyAdded = existingExactPatterns?.has(candidate.wire_id) ?? false;
                return (
                  <tr key={candidate.wire_id}>
                    <td>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <code className="text-xs font-medium">{candidate.wire_id}</code>
                        {alreadyAdded && <Badge tone="good" dot={false}>已配置精确规则</Badge>}
                      </div>
                    </td>
                    <td>
                      {candidate.matches.length ? (
                        <div className="grid gap-1.5">
                          {candidate.matches.map((match) => {
                            const protocolLabel =
                              protocols[match.native_interface as Protocol] ?? match.native_interface;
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
                      <Button variant="outline" onClick={() => onPick(candidate.wire_id)}>
                        采纳为精确规则
                      </Button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
