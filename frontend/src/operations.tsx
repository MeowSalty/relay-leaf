import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { api, detailQuery, listQuery, type Marks, type MutationResult } from "./api";
import {
  CredentialFields, UpstreamFields, credentialPayload, dimensions, newCredential, newUpstream,
  nameOf, profileConditions, protocols, upstreamPayload, type Credential, type Dimension, type Item, type Profile, type Protocol,
} from "./configuration";
import { refreshResources, useOperation } from "./resources";
import { Button, Checkbox, Confirm, Empty, ErrorNotice, Field, Loading, MutationNotice, PageHeader, Panel } from "./ui";

type Qualification = {
  state: "known" | "unknown";
  request_profiles?: Item[];
  gaps?: { native_interface: Protocol; kind: "endpoint" | "authentication" | "model_range" }[];
};

type UpstreamAccessResult = MutationResult & {
  upstream_id: string;
  credential_id: string;
  qualification: Qualification;
};

const qualificationGaps = { endpoint: "缺少端点", authentication: "缺少认证配置或材料", model_range: "缺少有效模型范围" };

function AccessQualification({ result }: { result: UpstreamAccessResult }) {
  const query = useQuery({
    queryKey: ["resources", "/credentials/" + result.credential_id + "/qualification"],
    queryFn: ({ signal }) => api<Qualification>("/credentials/" + result.credential_id + "/qualification", { signal }),
    initialData: result.qualification,
    enabled: false,
  });
  const current = query.data;
  return <Panel title="请求配置覆盖">
    <div className="form">
      {query.error && <ErrorNotice error={query.error} />}
      {query.error || current?.state !== "known" ? <p>当前覆盖和缺项待核实。</p> : <>
        {!!current.request_profiles?.length ? <>
          <p>下列请求配置的上游与凭据条件均覆盖这两个对象。</p>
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
              ? { category: "upstreams", id: result.upstream_id }
              : { category: "credentials", id: result.credential_id }}>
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

export function UpstreamAccessPage() {
  const client = useQueryClient();
  const operation = useOperation<UpstreamAccessResult>();
  const [upstream, setUpstream] = useState(newUpstream);
  const [credential, setCredential] = useState(newCredential);
  return <>
    <PageHeader title="新建上游接入" description="一次保存上游连接、首份凭据及其模型声明。"
      parent={<Link to="/$category" params={{ category: "upstreams" }}>上游接入</Link>} />
    <div className="section-stack">
      <MutationNotice data={operation.data} />
      {operation.error && <ErrorNotice error={operation.error} />}
      {operation.blocked && !operation.data && <div className="form-actions">
        <Link className="button button-outline" to="/$category" params={{ category: "upstreams" }}>核实当前上游列表</Link>
        <Link className="button button-outline" to="/$category" params={{ category: "credentials" }}>核实当前凭据列表</Link>
      </div>}
      {operation.data && <div className="form-actions">
        <Link className="button button-default" to="/$category/$id" params={{ category: "upstreams", id: operation.data.upstream_id }}>
          打开上游 #{operation.data.upstream_id}
        </Link>
        <Link className="button button-outline" to="/$category/$id" params={{ category: "credentials", id: operation.data.credential_id }}>
          打开凭据 #{operation.data.credential_id}
        </Link>
      </div>}
      {operation.data && <AccessQualification result={operation.data} />}
    </div>
    {!operation.data && <form className="section-stack" onSubmit={(event) => {
      event.preventDefault();
      if (operation.busy || operation.blocked) return;
      void operation.run(() => api("/upstream-access", { method: "POST", body: {
        upstream: upstreamPayload(upstream), credential: credentialPayload(credential, false),
      } }), async () => {
        setCredential((current) => ({ ...current, material: undefined }));
        await refreshResources(client);
      });
    }}>
      <Panel title="上游连接"><div className="form"><UpstreamFields value={upstream} onChange={setUpstream} /></div></Panel>
      <Panel title="首份凭据"><div className="form">
        <CredentialFields value={credential} onChange={setCredential} hideUpstream upstream={upstream} />
        <div className="form-actions"><Button type="submit" disabled={operation.busy || operation.blocked}>保存上游和凭据</Button></div>
      </div></Panel>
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
          <div className="form"><CredentialFields value={credential} onChange={setCredential} hideUpstream /></div>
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
