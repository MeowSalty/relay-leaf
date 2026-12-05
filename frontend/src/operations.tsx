import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Plus, Save } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { api, APIError, detailQuery, listQuery, type Marks, type MutationResult } from "./api";
import {
  CredentialFields, UpstreamFields, credentialAuthenticationCount, credentialPayload, dimensions, newCredential, newUpstream,
  endpointPaths, nameOf, profileConditions, protocols, upstreamPayload,
  type Credential, type Dimension, type Item, type Profile, type Protocol, type Upstream,
} from "./configuration";
import { refreshResources, useOperation } from "./resources";
import { Button, Checkbox, Confirm, CredentialLayout, Empty, ErrorNotice, Field, Loading, MutationNotice, PageHeader, Panel } from "./ui";

type Qualification = {
  state: "known" | "unknown";
  request_profiles?: Item[];
  gaps?: { native_interface: Protocol; kind: "endpoint" | "authentication" }[];
};

type UpstreamAccessResult = MutationResult & {
  upstream_id: string;
  credential_ids: string[];
  qualifications?: Record<string, Qualification>;
};

const qualificationGaps = { endpoint: "缺少端点", authentication: "缺少认证配置或材料" };

function AccessQualification({ upstreamId, credentialId, initial }: {
  upstreamId: string; credentialId: string; initial?: Qualification;
}) {
  const query = useQuery({
    queryKey: ["resources", "/credentials/" + credentialId + "/qualification"],
    queryFn: ({ signal }) => api<Qualification>("/credentials/" + credentialId + "/qualification", { signal }),
    initialData: initial,
    enabled: false,
  });
  const current = query.data;
  return <Panel title={"凭据 #" + credentialId + " 的请求配置覆盖"}>
    <div className="form">
      {query.error && <ErrorNotice error={query.error} />}
      {query.error || current?.state !== "known" ? <p>当前覆盖和缺项待核实。</p> : <>
        {!!current.request_profiles?.length ? <>
          <p>这些请求配置的上游与凭据条件均匹配。</p>
          <ul className="grid gap-2">
            {current.request_profiles.map((profile) => <li key={profile.id}>
              <Link className="font-medium" to="/$category/$id" params={{ category: "request-profiles", id: profile.id }}>{nameOf(profile)}</Link>
            </li>)}
          </ul>
        </> : <div className="grid gap-2">
          <p>暂无请求配置同时覆盖该上游和凭据。</p>
          <div><Link className="button button-outline" to="/$category" params={{ category: "request-profiles" }}>打开请求配置</Link></div>
        </div>}
        {!!current.gaps?.length && <ul className="grid gap-2">
          {current.gaps.map(({ native_interface, kind }) => <li key={native_interface + kind}>
            {protocols[native_interface]} · {qualificationGaps[kind]} ·{" "}
            <Link className="font-medium" to="/$category/$id" params={kind === "endpoint"
              ? { category: "upstreams", id: upstreamId }
              : { category: "credentials", id: credentialId }}>
              {kind === "endpoint" ? "编辑上游" : "编辑凭据"}
            </Link>
          </li>)}
        </ul>}
      </>}
      <div className="form-actions">
        <Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>查询当前覆盖和缺项</Button>
        <Link className="button button-outline" to="/$category" params={{ category: "publication" }}>查看当前发布状态</Link>
      </div>
    </div>
  </Panel>;
}

const setupTabs = { basics: "基本信息", connections: "接口连接", credentials: "凭据与模型" };
type SetupTab = keyof typeof setupTabs;
type SetupProblem = { tab: SetupTab; field?: string; credential?: number; message?: string };

function validateSetup(upstream: Upstream, credentials: Credential[]): SetupProblem | undefined {
  function validBase(raw: string) {
    try {
      const url = new URL(raw);
      return /^https?:\/\//.test(raw) && !!url.hostname && !/[\s?#\\]/.test(raw) && !url.username && !url.password;
    } catch {
      return false;
    }
  }
  if (upstream.default_base_url && !validBase(upstream.default_base_url)) {
    return { tab: "basics", field: "upstream.default_base_url", message: "请填写有效的公共默认 Base URL。" };
  }
  for (const [family, item] of Object.entries(upstream.connections)) {
    if (!item) continue;
    const inherited = item.base_url === "";
    if (!validBase((inherited ? upstream.default_base_url : item.base_url) ?? "")) {
      return inherited ? { tab: "basics", field: "upstream.default_base_url", message: "继承地址的接口需要有效的公共默认 Base URL。" }
        : { tab: "connections", field: "upstream.connections." + family + ".base_url", message: "请填写有效的接口 Base URL。" };
    }
    for (const [operation, edited] of Object.entries(item.endpoints ?? {})) {
      const path = edited || endpointPaths[family as Protocol][operation];
      if (/[\s?#\\]/.test(path) || path.startsWith("//") || (!path.includes("/") && path.includes(":")) ||
          (family === "gemini" && (path.match(/\{model\}/g)?.length ?? 0) !== 1)) {
        return { tab: "connections", field: "upstream.connections." + family + ".endpoints." + operation, message: "请检查操作端点路径。" };
      }
    }
  }
  for (const [index, credential] of credentials.entries()) {
    if (!credential.material) return { tab: "credentials", credential: index, field: "material", message: "请填写认证材料。" };
    for (const [family, auth] of Object.entries(credential.authentication)) {
      if (auth?.mode === "header" && !auth.header_name) return {
        tab: "credentials", credential: index, field: "authentication." + family + ".header_name", message: "请填写 Header 名称。",
      };
    }
  }
}

export function UpstreamAccessPage() {
  const client = useQueryClient();
  const operation = useOperation<UpstreamAccessResult>();
  const result = operation.data;
  const [upstream, setUpstream] = useState(newUpstream);
  const [credentials, setCredentials] = useState<{ key: number; value: Credential }[]>([]);
  const nextKey = useRef(1);
  const [editor, setEditor] = useState<number>();
  const [tab, setTab] = useState<SetupTab>("basics");
  const [problem, setProblem] = useState<SetupProblem>();
  const form = useRef<HTMLFormElement>(null);

  function reveal(next: SetupProblem) {
    const credential = next.credential === undefined ? undefined : credentials[next.credential];
    setTab(next.tab);
    setEditor(credential?.key);
    setProblem(next);
  }
  useEffect(() => {
    if (!(operation.error instanceof APIError)) return;
    const field = operation.error.problem.field ?? "";
    const credential = /^credentials\.(\d+)(?:\.(.+))?$/.exec(field);
    if (credential) reveal({ tab: "credentials", credential: Number(credential[1]), field: credential[2], message: operation.error.message });
    else if (field.startsWith("upstream")) reveal({ tab: field.includes(".connections") ? "connections" : "basics", field, message: operation.error.message });
  // Follow the result of a single submission, including the credential order it used.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [operation.error]);
  useEffect(() => {
    if (!problem) return;
    const panel = form.current?.querySelector<HTMLElement>("#upstream-setup-" + problem.tab);
    const editorScope = problem.credential === undefined ? panel : panel?.querySelector<HTMLElement>("[data-credential-editor]:not([hidden])");
    if (problem.credential !== undefined && editorScope) return;
    const field = [...(editorScope?.querySelectorAll<HTMLElement>("[data-field]") ?? [])]
      .find((element) => element.dataset.field === problem.field);
    let detail = field?.closest("details");
    while (detail) { detail.open = true; detail = detail.parentElement?.closest("details") ?? null; }
    (field ?? form.current?.querySelector<HTMLElement>("[data-setup-error]") ?? panel)?.focus();
  }, [problem]);

  function addCredential() {
    const key = nextKey.current++;
    setCredentials((items) => [...items, { key, value: { ...newCredential } }]);
    setEditor(key);
  }

  return <>
    <PageHeader title="新建上游接入" description="配置出站连接，按需添加凭据。"
      parent={<Link to="/$category" params={{ category: "upstreams" }}>上游接入</Link>} />
    <div className="section-stack">
      <MutationNotice data={operation.data} />
      {operation.error && !(problem?.message && operation.error instanceof APIError && operation.error.problem.code === "invalid_input") &&
        <ErrorNotice error={operation.error} />}
      {operation.blocked && !operation.data && <div className="form-actions">
        <Link className="button button-outline" to="/$category" params={{ category: "upstreams" }}>核实当前上游列表</Link>
      </div>}
      {operation.data && <div className="form-actions">
        <Link className="button button-default" to="/$category/$id" params={{ category: "upstreams", id: operation.data.upstream_id }}>
          打开上游 #{operation.data.upstream_id}
        </Link>
        {operation.data.credential_ids.map((id) => <Link key={id} className="button button-outline" to="/$category/$id"
          params={{ category: "credentials", id }}>打开凭据 #{id}</Link>)}
      </div>}
      {result?.credential_ids.map((id) => <AccessQualification key={id} upstreamId={result.upstream_id}
        credentialId={id} initial={result.qualifications?.[id]} />)}
    </div>
    {!operation.data && <form ref={form} className="section-stack" noValidate onSubmit={(event) => {
      event.preventDefault();
      if (operation.busy || operation.blocked) return;
      const draft = credentials.map(({ value }) => value);
      const invalid = validateSetup(upstream, draft);
      if (invalid) { reveal(invalid); return; }
      setProblem(undefined);
      void operation.run(() => api("/upstream-access", { method: "POST", body: {
        upstream: upstreamPayload(upstream), credentials: draft.map((credential) => credentialPayload(credential, false)),
      } }), async () => {
        setCredentials([]);
        await refreshResources(client);
      });
    }}>
      <fieldset className="section-stack min-w-0" disabled={operation.busy}>
        <div className="credential-savebar">
          <span className="text-muted-foreground">统一创建上游及 {credentials.length} 份凭据</span>
          <Button type="submit" disabled={operation.blocked}><Save size={15} />创建上游</Button>
        </div>
        <div className="setup-tabs" role="tablist" aria-label="上游配置分区">
          {Object.entries(setupTabs).map(([key, label], index, entries) => <button key={key} type="button" role="tab"
            id={"upstream-setup-tab-" + key} aria-selected={tab === key} aria-controls={"upstream-setup-" + key}
            tabIndex={tab === key ? 0 : -1} onClick={() => { setTab(key as SetupTab); setProblem(undefined); }}
            onKeyDown={(event) => {
              if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return;
              event.preventDefault();
              const next = event.key === "Home" ? 0 : event.key === "End" ? entries.length - 1
                : (index + (event.key === "ArrowRight" ? 1 : -1) + entries.length) % entries.length;
              const nextKey = entries[next][0] as SetupTab;
              setTab(nextKey);
              setProblem(undefined);
              document.getElementById("upstream-setup-tab-" + nextKey)?.focus();
            }}>{label}</button>)}
        </div>
        {problem?.message && problem.credential === undefined &&
          <p role="alert" tabIndex={-1} data-setup-error className="notice notice-error">{problem.message}</p>}
        <div role="tabpanel" hidden={tab !== "basics"} id="upstream-setup-basics" aria-labelledby="upstream-setup-tab-basics">
          <Panel><div className="form"><UpstreamFields section="basics" value={upstream} onChange={setUpstream} /></div></Panel>
        </div>
        <div role="tabpanel" hidden={tab !== "connections"} id="upstream-setup-connections" aria-labelledby="upstream-setup-tab-connections">
          <Panel><div className="form"><UpstreamFields section="connections" value={upstream} onChange={setUpstream} /></div></Panel>
        </div>
        <div role="tabpanel" hidden={tab !== "credentials"} id="upstream-setup-credentials" aria-labelledby="upstream-setup-tab-credentials">
          <CredentialLayout items={credentials.map(({ key, value }, index) => ({
            key: String(key), title: value.display_name?.trim() || "凭据 " + (index + 1),
            detail: credentialAuthenticationCount(value) + " 个接口已配置认证",
          }))} active={editor === undefined ? undefined : String(editor)} onSelect={(key) => {
            setEditor(Number(key));
            setProblem(undefined);
          }} actions={<Button variant="outline" onClick={addCredential}><Plus size={16} />添加凭据</Button>}>
            {credentials.length === 0 && <Empty>暂无凭据。创建上游后仍可添加。</Empty>}
            {credentials.map(({ key, value }, index) => <section key={key} className="credential-card" data-credential-editor data-credential-container
              hidden={editor !== key} aria-label={value.display_name?.trim() || "凭据 " + (index + 1)}>
              <div className="credential-editor-heading">
                <h2>{value.display_name?.trim() || "凭据 " + (index + 1)}</h2>
                <Button variant="quiet" onClick={() => {
                  const next = credentials[index + 1] ?? credentials[index - 1];
                  setCredentials((items) => items.filter((item) => item.key !== key));
                  setEditor(next?.key);
                  setProblem(undefined);
                }}>移除凭据</Button>
              </div>
              {editor === key && problem?.message && <p role="alert" tabIndex={-1} data-credential-error className="notice notice-error">
                {problem.message}
              </p>}
              <CredentialFields value={value} onChange={(updated) => setCredentials((items) =>
                items.map((item) => item.key === key ? { ...item, value: updated } : item))}
                hideUpstream upstream={upstream} problem={editor === key ? problem : undefined} />
            </section>)}
          </CredentialLayout>
        </div>
      </fieldset>
    </form>}
  </>;
}

export function MinimalAccessPage() {
  const client = useQueryClient();
  const operation = useOperation<MutationResult>();
  const [upstream, setUpstream] = useState(newUpstream);
  const [credential, setCredential] = useState(newCredential);
  const [profileName, setProfileName] = useState("");
  const [keyName, setKeyName] = useState("");
  const [allowNative, setAllowNative] = useState(false);
  return <>
    <PageHeader title="最小接入" description="在一个事务中创建上游接入、凭据、请求配置和网关 Key。" />
    <div className="section-stack">
      <MutationNotice data={operation.data} />
      {operation.error && <ErrorNotice error={operation.error} />}
      {operation.blocked && <div><Link className="button button-outline" to="/$category" params={{ category: "gateway-keys" }}>核实当前网关 Key</Link></div>}
    </div>
    {!operation.data && <form className="section-stack mt-4" onSubmit={(event) => {
      event.preventDefault();
      if (operation.busy || operation.blocked) return;
      void operation.run(() => api("/minimal-access", { method: "POST", body: {
        upstream: upstreamPayload(upstream),
        credential: credentialPayload(credential, false),
        request_profile_display_name: profileName,
        gateway_key_display_name: keyName,
        allow_native_passthrough: allowNative,
      } }), async () => { await refreshResources(client); });
    }}>
      <Panel title="上游接入"><div className="form"><UpstreamFields value={upstream} onChange={setUpstream} hidePolicy /></div></Panel>
      <Panel title="上游凭据"><div className="form"><CredentialFields value={credential} onChange={setCredential} hideUpstream upstream={upstream} /></div></Panel>
      <Panel title="请求配置和网关 Key">
        <div className="form">
          <div className="form-grid">
            <Field label="请求配置名称"><input value={profileName} onChange={(event) => setProfileName(event.target.value)} /></Field>
            <Field label="网关 Key 名称"><input value={keyName} onChange={(event) => setKeyName(event.target.value)} /></Field>
          </div>
          <Checkbox label="允许未登记 model 原生直通" checked={allowNative} onChange={setAllowNative} />
          <div className="form-actions"><Button type="submit" disabled={operation.busy || operation.blocked}>创建接入</Button></div>
        </div>
      </Panel>
    </form>}
  </>;
}

type RenameInput = { dimension: Dimension | "both"; from: string; to: string };
interface RenamePreview extends RenameInput {
  locations: { dimension: Dimension; id: string; condition: boolean }[];
  scope_baseline: string;
}

export function LabelRenamePage() {
  const client = useQueryClient();
  const [input, setInput] = useState<RenameInput>({ dimension: "both", from: "", to: "" });
  const [preview, setPreview] = useState<RenamePreview>();
  const previewOperation = useOperation<Omit<RenamePreview, keyof RenameInput>>();
  const rename = useOperation<MutationResult>();
  const hasMatches = !!preview?.locations?.length;

  function update(next: RenameInput) {
    setInput(next);
    setPreview(undefined);
  }
  function loadPreview() {
    setPreview(undefined);
    void previewOperation.run(() => api("/labels/rename-preview", { method: "POST", body: input }), (value) => {
      setPreview({ ...input, ...value });
      rename.clearError();
    });
  }
  return <>
    <PageHeader title="标签改名" description="先读取所选维度的引用范围，再一次性提交改名。" />
    <div className="section-stack">
      <MutationNotice data={rename.data} />
      {rename.error && <ErrorNotice error={rename.error} reload={rename.blocked ? loadPreview : undefined} />}
      <Panel title="查找标签">
        <form className="form" onSubmit={(event) => { event.preventDefault(); loadPreview(); }}>
          {previewOperation.error && <ErrorNotice error={previewOperation.error} />}
          <Field label="维护范围"><select value={input.dimension} onChange={(event) => update({ ...input, dimension: event.target.value as RenameInput["dimension"] })}>
            <option value="both">上游和凭据</option><option value="upstream">上游接入</option><option value="credential">凭据</option>
          </select></Field>
          <div className="form-grid">
            <Field label="原标签"><input required value={input.from} onChange={(event) => update({ ...input, from: event.target.value })} /></Field>
            <Field label="新标签"><input required value={input.to} onChange={(event) => update({ ...input, to: event.target.value })} /></Field>
          </div>
          <div className="form-actions"><Button type="submit" variant="outline" disabled={previewOperation.busy || rename.busy}>预览影响范围</Button></div>
        </form>
      </Panel>
      {preview && <Panel title="命中位置" description={preview.from + " → " + preview.to}>
        {hasMatches ? <>
          <div className="table-scroll"><table className="data-table">
            <thead><tr><th scope="col">维度</th><th scope="col">位置</th><th scope="col">编号</th></tr></thead>
            <tbody>{preview.locations.map((item) => <tr key={[item.dimension, item.id, item.condition].join("-")}>
              <td>{dimensions[item.dimension]}</td><td>{item.condition ? "配置条件" : "对象标签"}</td><td className="table-id">{item.id}</td>
            </tr>)}</tbody>
          </table></div>
          <div className="form"><div className="form-actions">
            <Confirm label="提交标签改名" title="提交标签改名" description="将在以上匹配位置原子替换标签，范围发生变化时保存将被拒绝。"
              disabled={rename.busy || rename.blocked || preview.dimension !== input.dimension || preview.from !== input.from || preview.to !== input.to} onConfirm={() => void rename.run(() => api("/labels/rename", { method: "POST", body: {
                ...input, scope_baseline: preview.scope_baseline,
              } }), async () => {
                setPreview(undefined);
                await refreshResources(client);
              })} />
          </div></div>
        </> : <Empty>当前没有匹配位置</Empty>}
      </Panel>}
    </div>
  </>;
}

function objectMark(marks: Marks, id: string) {
  const conditions = marks.conditions;
  const condition = typeof conditions === "object" ? conditions[id] : undefined;
  const mark = typeof condition === "object" ? condition.objects : undefined;
  if (typeof mark !== "string") throw new Error("所选条件的当前引用标记不可用，请核实请求配置。");
  return mark;
}

export function ReplaceCredentialPage({ id }: { id: string }) {
  const client = useQueryClient();
  const old = useQuery(detailQuery<Credential>("/credentials/" + encodeURIComponent(id)));
  const profiles = useQuery(listQuery<Profile>("/request-profiles"));
  const operation = useOperation<MutationResult>();
  const [credential, setCredential] = useState(newCredential);
  const [selected, setSelected] = useState<string[]>([]);
  const references = profiles.data?.flatMap((profile) => profileConditions(profile).flatMap(({ dimension, effect, input }) => {
    if (dimension !== "credential" || input.object_mode !== "ids" || !input.id || !input.object_ids?.includes(id)) return [];
    return [{ key: profile.id + "/" + input.id, profile, condition: input.id, effect }];
  }));
  async function refresh() {
    const result = await profiles.refetch();
    if (result.isSuccess) {
      setSelected([]);
      operation.clearError();
    }
  }
  function submit() {
    if (!references || !selected.length || operation.busy || operation.blocked) return;
    void operation.run(async () => {
      const chosen = references.filter((entry) => selected.includes(entry.key));
      if (chosen.length !== selected.length) throw new Error("所选引用已变化，请重新核实并选择。");
      const details = await Promise.all([...new Set(chosen.map((reference) => reference.profile.id))]
        .map((profileId) => client.fetchQuery(detailQuery<Profile>("/request-profiles/" + profileId))));
      return api("/credentials/" + encodeURIComponent(id) + "/replace", { method: "POST", body: {
        credential: credentialPayload(credential, false),
        references: chosen.map(({ profile, condition }) => {
          const current = details.find((detail) => detail.item.id === profile.id);
          const currentCondition = current && profileConditions(current.item).find(({ dimension, input }) =>
            dimension === "credential" && input.id === condition && input.object_mode === "ids" && input.object_ids?.includes(id));
          if (!current || !currentCondition) throw new Error("所选引用已变化，请重新核实并选择。");
          return { request_profile_id: profile.id, condition_id: condition, objects_baseline: objectMark(current.marks, condition) };
        }),
      } });
    }, async () => { await refreshResources(client); });
  }
  return <>
    <PageHeader title="新建凭据并替换引用" description="新凭据归属同一上游。已选条件的替换与新建将一同保存。"
      parent={<Link to="/$category/$id" params={{ category: "credentials", id }}>原凭据 #{id}</Link>} />
    <div className="section-stack">
      <MutationNotice data={operation.data} />
      {operation.error && <ErrorNotice error={operation.error} reload={operation.blocked ? () => void refresh() : undefined} />}
      {(old.isLoading || profiles.isLoading) && <Loading />}
      {(old.error || profiles.error) && <ErrorNotice error={(old.error || profiles.error)!} reload={() => { void old.refetch(); void refresh(); }} />}
      {!operation.data && old.data && references && <form className="section-stack" onSubmit={(event) => { event.preventDefault(); submit(); }}>
        <Panel title="新凭据" description={"所属上游 #" + old.data.item.upstream_id}>
          <div className="form">
            <CredentialFields value={{ ...credential, upstream_id: old.data.item.upstream_id }} onChange={setCredential} hideUpstream />
          </div>
        </Panel>
        <Panel title="选择要替换的引用">
          <div className="form">
            {references.length === 0 && <Empty>暂无显式引用</Empty>}
            {references.map((entry) => <Checkbox key={entry.key} checked={selected.includes(entry.key)}
              label={nameOf(entry.profile) + " · " + (entry.effect === "allow" ? "允许" : "排除") + "条件 #" + entry.condition}
              onChange={(checked) => setSelected((keys) => checked ? [...keys, entry.key] : keys.filter((key) => key !== entry.key))} />)}
            <div className="form-actions"><Button type="submit" disabled={!selected.length || operation.busy || operation.blocked}>创建并替换所选引用</Button></div>
          </div>
        </Panel>
      </form>}
    </div>
  </>;
}
