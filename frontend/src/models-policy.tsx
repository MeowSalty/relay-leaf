import { useQuery, useQueryClient } from "@tanstack/react-query";
import { lazy, Suspense, useState } from "react";
import { api, APIError, change, type Marks, type MutationResult } from "./api";
import { Identity, type Item } from "./configuration";
import { refreshResources, type Resource, useOperation } from "./resources";
import { Badge, Button, Checkbox, Confirm, DateTime, Empty, ErrorNotice, Field, Loading, MutationNotice, Panel } from "./ui";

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
type Policy = Item & { source: string };
const initialRule: Rule = { mode: "exact", pattern: "", ignore_case: false, enabled: true };
const matchLabels = { exact: "精确匹配", contains: "包含", regex: "正则表达式" };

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
  return Object.fromEntries(Object.entries({ request_name, display_name, catalog_id, follow_catalog }).filter(([, value]) => value));
}

function ModelFields({ value, onChange }: { value: Model; onChange: (value: Model) => void }) {
  return <>
    <Field label="公开请求名" hint="客户端在 model 字段使用此名称。">
      <input required value={value.request_name} onChange={(event) => onChange({ ...value, request_name: event.target.value })} />
    </Field>
    <Identity value={value} onChange={(next) => onChange({ ...value, ...next })} />
    <Field label="Models.dev 目录 ID">
      <input value={value.catalog_id ?? ""} onChange={(event) => {
        const catalog_id = event.target.value || null;
        onChange({ ...value, catalog_id, next_follow: catalog_id ? null : false });
      }} />
    </Field>
    <CatalogPicker onPick={(catalog_id) => {
      const split = catalog_id.indexOf("/");
      const defaultName = split > 0 && split + 1 < catalog_id.length ? catalog_id.slice(split + 1) : "";
      onChange({
        ...value, catalog_id, next_follow: null,
        request_name: !value.id && !value.request_name ? defaultName : value.request_name,
      });
    }} />
    {value.catalog_id && value.id && value.follow_catalog && value.next_follow !== undefined
      ? <Field label="新目录的跟随方式"><select required value={value.next_follow == null ? "" : String(value.next_follow)} onChange={(event) =>
        onChange({ ...value, next_follow: event.target.value === "" ? null : event.target.value === "true" })}>
        <option value="">请选择</option><option value="true">跟随该目录 ID</option><option value="false">仅关联目录 ID</option>
      </select></Field>
      : value.catalog_id && <Checkbox label="跟随该目录 ID" checked={value.next_follow ?? value.follow_catalog} onChange={(follow_catalog) => onChange({ ...value, follow_catalog, next_follow: undefined })} />}
  </>;
}

function CatalogPicker({ onPick }: { onPick: (id: string) => void }) {
  const client = useQueryClient();
  const [search, setSearch] = useState("");
  const [term, setTerm] = useState<string>();
  const operation = useOperation<MutationResult>();
  const query = useQuery({
    queryKey: ["catalog", term],
    enabled: term !== undefined,
    queryFn: ({ signal }) => api<{ items: { id: string; name: string }[]; fetched_at?: string }>(
      "/catalog?" + new URLSearchParams({ q: term ?? "", limit: "20" }), { signal }),
  });
  return <details className="field-group">
    <summary><strong>查询 Models.dev 目录</strong></summary>
    <div className="field-group-content">
      <Field label="目录搜索词"><input value={search} onChange={(event) => setSearch(event.target.value)} /></Field>
      <div className="form-actions">
        <Button variant="outline" disabled={query.isFetching} onClick={() => {
          if (term === search) void query.refetch();
          else setTerm(search);
        }}>搜索已保存目录</Button>
        <Confirm label="刷新目录" title="刷新 Models.dev 目录" description="从 Models.dev 下载完整目录。保存后，启用跟随的关联将按新目录检查。"
          dangerous={false} disabled={operation.busy || operation.blocked}
          onConfirm={() => void operation.run(() => api("/catalog/refresh", { method: "POST", body: {} }), async () => {
            setTerm(search);
            await query.refetch();
            await client.invalidateQueries({ queryKey: ["catalog-candidates"] });
          })} />
      </div>
      <MutationNotice data={operation.data} />
      {operation.error && <ErrorNotice error={operation.error} reload={operation.blocked ? () => {
        if (term === undefined) setTerm(search);
        else void query.refetch().then((evidence) => { if (evidence.isSuccess) operation.clearError(); });
      } : undefined} />}
      {query.isFetching && <Loading />}
      {query.error && <ErrorNotice error={query.error} />}
      {query.data?.fetched_at && <p className="text-muted-foreground">目录更新时间 <DateTime value={query.data.fetched_at} /></p>}
      {query.data?.items?.length === 0 && <Empty>当前保存目录无匹配条目</Empty>}
      {!!query.data?.items?.length && <div className="table-scroll"><table className="data-table">
        <thead><tr><th scope="col">名称</th><th scope="col">基准 ID</th><th scope="col">操作</th></tr></thead>
        <tbody>{query.data.items.map((entry) => <tr key={entry.id}>
          <td>{entry.name}</td><td><code>{entry.id}</code></td>
          <td><Button variant="outline" onClick={() => onPick(entry.id)}>关联</Button></td>
        </tr>)}</tbody>
      </table></div>}
    </div>
  </details>;
}

function RuleFields({ value, onChange }: { value: Rule; onChange: (value: Rule) => void }) {
  return <>
    <div className="form-grid">
      <Field label="匹配方式"><select value={value.mode} onChange={(event) => onChange({ ...value, mode: event.target.value as Match["mode"] })}>
        {Object.entries(matchLabels).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
      </select></Field>
      <Field label="匹配值"><input required value={value.pattern} onChange={(event) => onChange({ ...value, pattern: event.target.value })} /></Field>
    </div>
    <div className="flex flex-wrap gap-x-4">
      <Checkbox label="匹配时忽略大小写" checked={value.ignore_case} onChange={(ignore_case) => onChange({ ...value, ignore_case })} />
      <Checkbox label="启用规则" checked={value.enabled} onChange={(enabled) => onChange({ ...value, enabled })} />
    </div>
  </>;
}

function ModelRules({ item, marks, reload }: { item: Model; marks: Marks; reload: () => Promise<void> }) {
  const client = useQueryClient();
  const operation = useOperation<MutationResult>();
  const [draft, setDraft] = useState<Rule>();
  const [editBase, setEditBase] = useState<{ value: Rule; marks: Marks }>();
  const path = "/models/" + item.id + "/rules";

  function select(rule?: Rule) {
    if (!rule) {
      setDraft(initialRule);
      setEditBase(undefined);
      return;
    }
    const ruleMarks = typeof marks.rules === "object" && rule.id ? marks.rules[rule.id] : undefined;
    setDraft(rule);
    setEditBase({ value: rule, marks: typeof ruleMarks === "object" ? ruleMarks : {} });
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
  return <Panel title="实际 model 匹配规则">
    <div className="form">
      <MutationNotice data={operation.data} />
      {operation.error && <ErrorNotice error={operation.error} reload={operation.blocked ? () => void refresh() : undefined} />}
      <CatalogCandidates baseID={item.catalog_id} onPick={(wireID) => { setDraft({ ...initialRule, pattern: wireID }); setEditBase(undefined); }} />
      <div className="form-actions"><Button onClick={() => select()} disabled={operation.busy || operation.blocked}>添加规则</Button></div>
      {draft && <form className="grid gap-3" onSubmit={(event) => { event.preventDefault(); submit(); }}>
        <RuleFields value={draft} onChange={setDraft} />
        <div className="form-actions">
          <Button type="submit" disabled={operation.busy || operation.blocked}>{editBase ? "保存规则" : "创建规则"}</Button>
          <Button variant="outline" onClick={() => setDraft(undefined)}>取消</Button>
        </div>
      </form>}
    </div>
    {!item.rules?.length && <Empty>暂无规则</Empty>}
    {!!item.rules?.length && <div className="table-scroll"><table className="data-table">
      <thead><tr><th scope="col">匹配方式</th><th scope="col">匹配值</th><th scope="col">状态</th><th scope="col">操作</th></tr></thead>
      <tbody>{item.rules.map((rule) => <tr key={rule.id}>
        <td>{matchLabels[rule.mode]}{rule.ignore_case && " · 忽略大小写"}</td>
        <td><code>{rule.pattern}</code></td>
        <td><Badge tone={rule.enabled ? "good" : "neutral"}>{rule.enabled ? "启用" : "停用"}</Badge></td>
        <td><div className="form-actions">
          <Button variant="outline" onClick={() => select(rule)} disabled={operation.busy || operation.blocked}>编辑</Button>
          <Confirm label="删除" title="删除匹配规则" description="删除会移除此规则。目标仍需根据其他规则与当前准入核验。"
            disabled={operation.busy || operation.blocked}
            onConfirm={() => void operation.run(() => api(path + "/" + rule.id, { method: "DELETE" }), afterSave)} />
        </div></td>
      </tr>)}</tbody>
    </table></div>}
  </Panel>;
}

const initialModel: Model = { id: "", display_name: "", request_name: "", catalog_id: null, follow_catalog: false, rules: [] };
export const modelResource: Resource<Model> = {
  category: "models", initial: initialModel, Editor: ModelFields, patch: modelPatch, Additional: ModelRules, canDelete: false,
  label: (item) => item.request_name,
  create: ({ request_name, display_name, catalog_id, follow_catalog }) => ({ request_name, display_name, catalog_id, follow_catalog: !!catalog_id && follow_catalog }),
  Columns: [
    { title: "显示名称", display: (item) => item.display_name || "—" },
    { title: "目录 ID", display: (item) => item.catalog_id || "—" },
    { title: "跟随目录", display: (item) => item.follow_catalog ? "跟随" : "未跟随" },
  ],
};

function PolicyFields({ value, onChange, error }: { value: Policy; onChange: (value: Policy) => void; error?: Error }) {
  return <>
    <Identity value={value} onChange={(next) => onChange({ ...value, ...next })} />
    <section aria-label="策略编辑器">
      <h2 className="mb-2 font-medium">Starlark 源码</h2>
      <Suspense fallback={<Loading />}>
        <SourceEditor value={value.source} onChange={(source) => onChange({ ...value, source })}
          problem={error instanceof APIError ? error.problem : undefined} />
      </Suspense>
      <p className="mt-2 text-sm text-muted-foreground">保存时由服务端校验源码并定位错误。</p>
    </section>
  </>;
}

const initialPolicy: Policy = { id: "", display_name: "", source: "" };
export const policyResource: Resource<Policy> = {
  category: "policies", initial: initialPolicy, Editor: PolicyFields,
  create: ({ display_name, source }) => ({ display_name, source }),
  patch: (before, after, marks) => Object.fromEntries(Object.entries({
    display_name: change(before.display_name, after.display_name, marks.display_name),
    source: change(before.source, after.source, marks.source),
  }).filter(([, value]) => value)),
  Columns: [],
};

function CatalogCandidates({ baseID, onPick }: { baseID: string | null; onPick: (id: string) => void }) {
  const query = useQuery({
    queryKey: ["catalog-candidates", baseID], enabled: !!baseID,
    queryFn: ({ signal }) => api<{ base_found: boolean; fetched_at?: string; candidates: { wire_id: string; matches: { credential_id: string; upstream_id: string; native_interface: string }[] }[] }>(
      "/catalog?" + new URLSearchParams({ base_id: baseID ?? "" }), { signal }),
  });
  if (!baseID) return <p className="text-muted-foreground">关联 Models.dev 基准后可查询实际调用 ID；也可直接手工添加规则。</p>;
  return <section aria-label="目录实际调用 ID" className="grid gap-2">
    {query.isLoading && <Loading />}
    {query.error && <ErrorNotice error={query.error} reload={() => void query.refetch()} />}
    {query.data && !query.data.base_found && <p role="status" className="text-warning">当前目录未找到关联基准 {baseID}，原关联与已保存规则保留。</p>}
    {!!query.data?.candidates.length && <>
      <p className="text-muted-foreground">按完整 ID 与凭据当前名单精确对照。选择后请保存规则；命中不保证上游实时可用。</p>
      <div className="table-scroll"><table className="data-table">
        <thead><tr><th scope="col">实际调用 ID</th><th scope="col">名单精确命中</th><th scope="col">操作</th></tr></thead>
        <tbody>{query.data.candidates.map((candidate) => <tr key={candidate.wire_id}>
          <td><code>{candidate.wire_id}</code></td>
          <td>{candidate.matches.length ? candidate.matches.map((match) => <div key={match.credential_id + match.native_interface}>上游 #{match.upstream_id} · 凭据 #{match.credential_id} · {match.native_interface}</div>) : "当前无命中"}</td>
          <td><Button variant="outline" onClick={() => onPick(candidate.wire_id)}>采纳为精确规则</Button></td>
        </tr>)}</tbody>
      </table></div>
    </>}
  </section>;
}
