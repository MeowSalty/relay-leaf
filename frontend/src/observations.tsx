import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { api, type MutationResult } from "./api";
import { useOperation } from "./resources";
import { Badge, Button, Confirm, DateTime, Empty, ErrorNotice, Field, Loading, MutationNotice, PageHeader, Panel, RefreshButton } from "./ui";

type Attempt = {
  request_id?: string;
  ordinal?: number;
  started_at?: string;
  upstream_id?: string;
  credential_id?: string;
  wire_model?: string;
  reported_model?: string;
  status?: number;
  state?: string;
  usage?: unknown;
};
type Observation = {
  id: string;
  started_at: string;
  caller_id?: string;
  request_profile_id?: string;
  operation?: string;
  model?: string;
  stage: string;
  delivery?: unknown;
  attempts?: Attempt[];
  usage_views?: UsageViews;
};
type Counter = { value?: string; completeness?: string; source?: string };
type UsageViews = {
  delivery_state: string;
  delivery?: { counters?: Record<string, Counter>; completeness: string };
  groups?: { semantics: string; counters: Record<string, Counter> }[];
  unclassified?: number;
};
type Filters = { since: string; until: string; caller_id: string; limit: string; upstream_id: string; credential_id: string; wire_model: string };
type ClearResult = MutationResult & { logical_complete: boolean; physical_complete: boolean };
const emptyFilters: Filters = { since: "", until: "", caller_id: "", limit: "50", upstream_id: "", credential_id: "", wire_model: "" };

function queryFilter(filters: Filters, attempts = false) {
  const query = new URLSearchParams({ limit: filters.limit });
  if (filters.since) query.set("since", new Date(filters.since).toISOString());
  if (filters.until) query.set("until", new Date(filters.until).toISOString());
  if (filters.caller_id) query.set("caller_id", filters.caller_id);
  if (attempts) {
    if (filters.upstream_id) query.set("upstream_id", filters.upstream_id);
    if (filters.credential_id) query.set("credential_id", filters.credential_id);
    if (filters.wire_model) query.set("wire_model", filters.wire_model);
  }
  return query.toString();
}

export function ObservationsPage() {
  const [draft, setDraft] = useState(emptyFilters);
  const [filters, setFilters] = useState(emptyFilters);
  const [selection, setSelection] = useState<string>();
  const [byAttempt, setByAttempt] = useState(false);
  const [statsView, setStatsView] = useState<"delivery" | "all">("delivery");
  const [showStats, setShowStats] = useState(false);
  const [until, setUntil] = useState("");
  const [scope, setScope] = useState<"main" | "text">("text");
  const clear = useOperation<ClearResult>();
  const query = useQuery({
    queryKey: ["observations", filters],
    enabled: !byAttempt,
    queryFn: ({ signal }) => api<{ items: Observation[]; coverage?: unknown }>("/observations?" + queryFilter(filters), { signal }),
  });
  const attempts = useQuery({
    queryKey: ["observation-attempts", filters],
    enabled: byAttempt,
    queryFn: ({ signal }) => api<{ items: Attempt[]; coverage?: unknown }>("/observations/attempts?" + queryFilter(filters, true), { signal }),
  });
  const stats = useQuery({
    queryKey: ["observation-stats", filters, byAttempt, statsView],
    enabled: showStats,
    queryFn: ({ signal }) => {
      const path = byAttempt ? "/observations/attempts/stats?" : "/observations/stats?view=" + statsView + "&";
      return api<{ stats: { count: number; groups: NonNullable<UsageViews["groups"]>; unclassified: number; unknown_start?: number }; coverage?: unknown }>(
        path + queryFilter(filters, byAttempt), { signal });
    },
  });
  const selected = query.data?.items?.find((item) => item.id === selection);
  const coverage = (showStats && stats.data ? stats.data : byAttempt ? attempts.data : query.data)?.coverage;
  const items = query.data?.items ?? [];

  async function refresh() {
    const result = await (byAttempt ? attempts.refetch() : query.refetch());
    if (showStats) await stats.refetch();
    if (result.isSuccess) clear.clearError();
  }
  return <>
    <PageHeader title="用量与观测" description="查询已保存的请求、发送尝试和上游用量报告。"
      actions={<RefreshButton busy={byAttempt ? attempts.isFetching : query.isFetching} onClick={() => void refresh()} />} />
    <div className="section-stack">
      <Panel title={byAttempt ? "筛选尝试" : "筛选请求"}>
        <form className="form" onSubmit={(event) => {
          event.preventDefault();
          setSelection(undefined);
          setFilters(draft);
        }}>
          <div className="form-actions">
            <Button variant={byAttempt ? "outline" : "default"} aria-pressed={!byAttempt} onClick={() => { setSelection(undefined); setByAttempt(false); }}>按请求查询</Button>
            <Button variant={byAttempt ? "default" : "outline"} aria-pressed={byAttempt} onClick={() => { setSelection(undefined); setByAttempt(true); }}>按尝试查询</Button>
          </div>
          <div className="form-grid">
            <Field label="开始时间（本地）"><input type="datetime-local" value={draft.since} onChange={(event) => setDraft({ ...draft, since: event.target.value })} /></Field>
            <Field label="结束时间（本地）"><input type="datetime-local" value={draft.until} onChange={(event) => setDraft({ ...draft, until: event.target.value })} /></Field>
            <Field label="调用方编号"><input value={draft.caller_id} onChange={(event) => setDraft({ ...draft, caller_id: event.target.value })} /></Field>
            <Field label="最多显示"><input type="number" required min="1" max="200" value={draft.limit} onChange={(event) => setDraft({ ...draft, limit: event.target.value })} /></Field>
            {byAttempt && <>
              <Field label="上游编号"><input value={draft.upstream_id} onChange={(event) => setDraft({ ...draft, upstream_id: event.target.value })} /></Field>
              <Field label="凭据编号"><input value={draft.credential_id} onChange={(event) => setDraft({ ...draft, credential_id: event.target.value })} /></Field>
              <Field label="出站 model"><input value={draft.wire_model} onChange={(event) => setDraft({ ...draft, wire_model: event.target.value })} /></Field>
            </>}
          </div>
          <div className="form-actions"><Button type="submit">查询观测</Button></div>
        </form>
      </Panel>
      <CoverageNotice value={coverage} />
      {!byAttempt && <Panel title="已保存请求">
        {query.isLoading && <Loading />}
        {query.error && <div className="p-4"><ErrorNotice error={query.error} reload={() => void refresh()} /></div>}
        {query.data && <div className="table-toolbar">
          <span>{items.length} 条记录</span>

        </div>}
        {query.data && !items.length && <Empty>暂无符合条件的已保存记录</Empty>}
        {!!items.length && <div className="table-scroll"><table className="data-table">
          <thead><tr><th scope="col">请求</th><th scope="col">开始时间</th><th scope="col">调用方</th><th scope="col">原生操作</th><th scope="col">model</th><th scope="col">状态</th></tr></thead>
          <tbody>{items.map((item) => <tr key={item.id}>
            <td><Button variant="quiet" onClick={() => setSelection(item.id)} aria-pressed={selection === item.id}>#{item.id}</Button></td>
            <td><DateTime value={item.started_at} /></td>
            <td>{item.caller_id ?? "—"}</td>
            <td>{item.operation ?? "—"}</td>
            <td>{item.model ?? "—"}</td>
            <td><Badge>{item.stage}</Badge></td>
          </tr>)}</tbody>
        </table></div>}
      </Panel>}
      {byAttempt && <Panel title="已保存尝试">
        {attempts.isLoading && <Loading />}
        {attempts.error && <div className="p-4"><ErrorNotice error={attempts.error} reload={() => void attempts.refetch()} /></div>}
        {attempts.data?.items?.length === 0 && <Empty>暂无符合条件的已保存尝试</Empty>}
        {attempts.data && <div className="table-toolbar"><span>{attempts.data.items?.length ?? 0} 条记录</span><Badge tone="warn">保存覆盖待核实</Badge></div>}
        {!!attempts.data?.items?.length && <div className="table-scroll"><table className="data-table">
          <thead><tr><th scope="col">请求 / 序号</th><th scope="col">尝试开始时间</th><th scope="col">上游 / 凭据</th><th scope="col">出站 model</th><th scope="col">状态</th><th scope="col">报告</th></tr></thead>
          <tbody>{attempts.data.items.map((item) => <tr key={item.request_id + "/" + item.ordinal}>
            <td><code>{item.request_id} / {item.ordinal}</code></td><td>{item.started_at ? <DateTime value={item.started_at} /> : "未知"}</td>
            <td>{item.upstream_id ?? "—"} / {item.credential_id ?? "—"}</td><td>{item.wire_model ?? "—"}</td>
            <td>{item.status ?? item.state ?? "—"}</td>
            <td>{item.usage != null && <details><summary>查看报告</summary><pre className="json-view">{JSON.stringify(item.usage, null, 2)}</pre></details>}</td>
          </tr>)}</tbody>
        </table></div>}
      </Panel>}
      <Panel title={byAttempt ? "尝试统计" : "请求统计"} description="统计涵盖筛选范围内的已保存记录。">
        <div className="form">
          {!byAttempt && <Field label="请求用量视图"><select value={statsView} onChange={(event) => setStatsView(event.target.value as "delivery" | "all")}>
            <option value="delivery">实际交付尝试</option><option value="all">全部尝试</option>
          </select></Field>}
          <div className="form-actions"><Button variant="outline" onClick={() => { if (showStats) void stats.refetch(); else setShowStats(true); }}>读取统计</Button></div>
          {stats.isLoading && <Loading />}
          {stats.error && <ErrorNotice error={stats.error} reload={() => void stats.refetch()} />}
          {stats.data && <>
            <p>{stats.data.stats.count} 条已保存记录 · 保存覆盖待核实</p>
            {!!stats.data.stats.unclassified && <p>计量语义待核实 {stats.data.stats.unclassified} 项</p>}
            {!!stats.data.stats.unknown_start && <p>尝试开始时间未知 {stats.data.stats.unknown_start} 项</p>}
            {stats.data.stats.groups.map((group) => <div className="grid gap-2" key={group.semantics}>
              <h3 className="font-medium">{groupLabels[group.semantics] ?? group.semantics}</h3><CountTable counts={group.counters} />
            </div>)}
          </>}
        </div>
      </Panel>
      {selected && <Panel title={"请求 #" + selected.id} description={selected.request_profile_id ? "请求配置 #" + selected.request_profile_id : undefined}>
        {selected.usage_views && <RequestUsage value={selected.usage_views} />}
        {!selected.attempts?.length && <Empty>暂无本请求的已保存尝试</Empty>}
        {!!selected.attempts?.length && <div className="table-scroll"><table className="data-table">
          <thead><tr><th scope="col">上游 / 凭据</th><th scope="col">出站 / 报告 model</th><th scope="col">HTTP 状态</th><th scope="col">尝试状态</th><th scope="col">用量报告</th></tr></thead>
          <tbody>{selected.attempts.map((attempt, index) => <tr key={index}>
            <td>{attempt.upstream_id ?? "—"} / {attempt.credential_id ?? "—"}</td>
            <td>{attempt.wire_model ?? "—"} / {attempt.reported_model ?? "—"}</td>
            <td>{attempt.status ?? "—"}</td><td>{attempt.state ?? "—"}</td>
            <td>{attempt.usage == null ? "—" : <details><summary>查看报告</summary><pre className="json-view">{JSON.stringify(attempt.usage, null, 2)}</pre></details>}</td>
          </tr>)}</tbody>
        </table></div>}
        <Diagnostics key={selected.id} id={selected.id} />
      </Panel>}
      <Panel title="清理历史记录" description="按范围与截止时间清理已经保存的记录。">
        <div className="form">
          <MutationNotice data={clear.data} />
          {clear.data && <p role="status">逻辑清理 {clear.data.logical_complete ? "完成" : "待核实"} · 物理清理 {clear.data.physical_complete ? "完成" : "待核实"}</p>}
          {clear.error && <ErrorNotice error={clear.error} reload={clear.blocked ? () => void refresh() : undefined} />}
          <div className="form-grid">
            <Field label="清理范围"><select value={scope} onChange={(event) => setScope(event.target.value as "main" | "text")}>
              <option value="text">仅诊断文本</option><option value="main">主记录及其关联数据</option>
            </select></Field>
            <Field label="截止时间（本地）" hint="按请求开始时间清理至所填时刻，精确到秒。">
              <input type="datetime-local" step="1" value={until} onChange={(event) => setUntil(event.target.value)} />
            </Field>
          </div>
          <div className="form-actions"><Confirm label="清理记录" title="清理历史记录" description="指定范围内早于截止时间的记录将被清理，请确认范围与时间。"
            disabled={!until || clear.busy || clear.blocked} onConfirm={() => void clear.run(() => api("/observations/clear", {
              method: "POST", body: { scope, until: new Date(until).toISOString() },
            }), async () => { await refresh(); })} /></div>
        </div>
      </Panel>
    </div>
  </>;
}

type Diagnostic = { attempt?: number; policy_id?: string; revision?: string; window?: string; category: string; at?: string; text?: string; text_state?: string; truncated?: boolean };
function Diagnostics({ id }: { id: string }) {
  const [text, setText] = useState(false);
  const [requested, setRequested] = useState(false);
  const query = useQuery({
    queryKey: ["diagnostics", id, text],
    enabled: requested,
    queryFn: ({ signal }) => api<{ items: Diagnostic[] }>("/observations/" + encodeURIComponent(id) + "/diagnostics" + (text ? "?text=true" : ""), { signal }),
    gcTime: 0,
  });
  return <section className="form border-t border-border" aria-label="诊断">
    <div className="form-actions">
      <Button variant="outline" onClick={() => { setText(false); if (!requested) setRequested(true); else if (!text) void query.refetch(); }}>读取结构化诊断</Button>
      {text ? <Button variant="outline" onClick={() => setText(false)}>隐藏诊断文本</Button>
        : <Confirm label="读取诊断文本" title="读取诊断文本" description="已保存的诊断文本可能包含业务敏感内容。" dangerous={false}
          onConfirm={() => { setRequested(true); setText(true); }} />}
    </div>
    {query.isLoading && <Loading />}
    {query.error && <ErrorNotice error={query.error} />}
    {query.data?.items.length === 0 && <Empty>暂无已保存诊断</Empty>}
    {query.data?.items.map((item, index) => <article key={index} className="grid gap-1">
      <p><strong>{item.category}</strong>{item.window && " · " + item.window}{item.attempt && " · 尝试 #" + item.attempt}</p>
      {item.policy_id && <p>策略 #{item.policy_id}{item.revision && <> · <code>{item.revision}</code></>}</p>}
      {item.at && <DateTime value={item.at} />}
      {item.text && <pre className="json-view">{item.text}</pre>}
      {text && item.text_state === "policy_excluded" && <p>文本已按保留规则退出。</p>}
      {text && item.truncated && <p>文本已截断。</p>}
    </article>)}
  </section>;
}

const countLabels: Record<string, string> = {
  input: "输入", output: "输出", total: "总计", cached_input: "缓存输入",
  cache_creation_input: "写入缓存", cache_read_input: "读取缓存", reasoning: "推理",
  thinking_output: "思考输出", thoughts: "思考", tool_use_prompt: "工具输入",
  input_count: "预计输入", total_count: "预计总计", cached_input_count: "预计缓存输入",
};
const completenessLabels: Record<string, string> = { complete: "完整", partial: "部分", unknown: "未知", null: "无报告" };
const groupLabels: Record<string, string> = {
  openai_generation: "OpenAI 生成", anthropic_generation: "Anthropic 生成", gemini_generation: "Gemini 生成",
  "responses/compact": "Responses 压缩", "messages/count_tokens": "Messages 预计数", "gemini/count_tokens": "Gemini 预计数",
};

function CountTable({ counts }: { counts: Record<string, Counter> }) {
  return <div className="table-scroll"><table className="data-table">
    <thead><tr><th scope="col">计量角色</th><th scope="col">报告值</th><th scope="col">来源或覆盖</th></tr></thead>
    <tbody>{Object.entries(counts).map(([key, item]) =>
      <tr key={key}><td>{countLabels[key] ?? key}</td><td className="font-mono">{item.value ?? "—"}</td>
        <td>{item.source ?? (item.completeness ? completenessLabels[item.completeness] ?? item.completeness : "—")}</td></tr>)}</tbody>
  </table></div>;
}

function RequestUsage({ value }: { value: UsageViews }) {
  const reports = value.delivery?.counters;
  return <div className="grid gap-4 p-5">
    <div className="grid gap-2">
      <h3 className="font-semibold">实际交付尝试</h3>
      {!!reports && Object.keys(reports).length > 0
        ? <><Badge>{completenessLabels[value.delivery!.completeness] ?? value.delivery!.completeness}</Badge><CountTable counts={reports} /></>
        : <p className="text-muted-foreground">{value.delivery_state === "unknown" ? "交付来源待核实" : "暂无该次交付的用量报告"}</p>}
    </div>
    <div className="grid gap-2">
      <h3 className="font-semibold">全部尝试的已知小计</h3>
      {!!value.unclassified && <p className="text-muted-foreground">{value.unclassified} 次尝试的计量语义待核实。</p>}
      {!value.groups?.length && <p className="text-muted-foreground">暂无可归组的小计</p>}
      {value.groups?.map((group) => <div className="grid gap-2" key={group.semantics}>
        <h4 className="font-medium">{groupLabels[group.semantics] ?? group.semantics}</h4><CountTable counts={group.counters} />
      </div>)}
    </div>
  </div>;
}

function CoverageNotice({ value }: { value: unknown }) {
  const gaps = value && typeof value === "object" && "known_gaps" in value && Array.isArray(value.known_gaps) ? value.known_gaps as { since: string; until: string; reason: string }[] : [];
  return <Panel title="保存覆盖">
    <div className="p-4 grid gap-2"><Badge tone="warn">保存覆盖待核实</Badge>
      <p>统计仅包含已保存样本。没有缺口证据也不能证明覆盖完整。</p>
      {!!gaps.length && <><p>所选时段存在以下全局保存缺口，不能据此归因于当前筛选的调用方或目标。</p>
        <ul>{gaps.map((gap, i) => <li key={i}><DateTime value={gap.since} /> — <DateTime value={gap.until} />：{gap.reason === "queue_full" ? "保存队列已满" : gap.reason === "save_failed" ? "保存失败" : gap.reason === "encoding_failed" ? "记录编码失败" : gap.reason}</li>)}</ul></>}
    </div>
  </Panel>;
}
