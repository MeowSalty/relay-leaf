import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { AlertCircle, ArrowRight, ArrowUpRight, Plus, RotateCcw, Save, Search } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import {
  APIError, createUpstreamAccess, credentialDetailQuery, credentialQualificationQuery, previewLabelRename,
  renameLabels, replaceCredential, requestProfileDetailQuery, requestProfilesQuery,
  type CreatedIDBody, type LabelRenameLocation, type LabelRenamePreview, type LabelRenameRequest,
  type MutationResult, type ProblemDetails, type ProfileEditMarks, type Protocol, type Qualification,
  type UpstreamAccessResult,
} from "./api";
import {
  CredentialCoverageMatrix, CredentialFields, UpstreamFields, concreteAuthError, credentialBindingSummary,
  credentialPayload, dimensions, endpointPaths, hasBearerMaterialWhitespace, nameOf, newCredential, newUpstream,
  profileConditions, protocols, upstreamPayload, withCatalogPreview,
} from "./configuration";
import { ProblemModal, classifyBlockingProblem, notifyError, notifyMutation, useProblemModal } from "./feedback";
import { refreshResources, useOperation } from "./resources";
import {
  Badge, Button, Checkbox, Confirm, CreationActions, CredentialLayout, Empty, ErrorNotice, Field, IdPill,
  Loading, MutationNotice, PageHeader, Panel, ResourceReference, UnsavedChangesGuard, translateErrorMessage,
  translateProblem,
} from "./ui";

function AccessQualification({ upstreamId, credentialId, initial }: {
  upstreamId: string; credentialId: string; initial?: Qualification;
}) {
  const query = useQuery({
    ...credentialQualificationQuery(credentialId),
    initialData: initial,
    enabled: false,
  });
  const current = query.data;
  return <Panel title={"凭据 #" + credentialId + " 的可用性检查"}>
    <div className="form">
      {query.error && <ErrorNotice error={query.error} />}
      {query.error || current?.state !== "known" ? <p className="text-muted-foreground">当前关联请求配置与缺项待核实。</p> : <>
        {!!current.request_profiles?.length ? <>
          <p>以下请求配置已包含此凭据：</p>
          <div className="flex flex-wrap gap-2">
            {current.request_profiles.map((profile) =>
              <ResourceReference key={profile.id} category="request-profiles" id={profile.id} chip />)}
          </div>
        </> : <div className="grid gap-2">
          <p className="text-muted-foreground">当前没有请求配置覆盖此上游和凭据，需配置后才能通过网关 Key 调用。</p>
          <div className="form-actions">
            <Link className="button button-outline" to="/$category/$id" params={{ category: "request-profiles", id: "new" }}>
              <Plus size={14} />新建请求配置
            </Link>
            <Link className="button button-quiet" to="/$category" params={{ category: "request-profiles" }}>查看请求配置</Link>
          </div>
        </div>}
        {!!current.gaps?.length && <ul className="grid gap-2 text-xs">
          {current.gaps.map(({ native_interface, kind, reason }) => {
            const proto = Object.hasOwn(protocols, native_interface) ? protocols[native_interface] : native_interface;
            const ifaceHash = "interface-" + native_interface;
            if (kind === "endpoint") {
              return <li key={`${native_interface}-${kind}`} className="flex flex-wrap items-center gap-2">
                <Badge tone="warn">{proto} · 缺少端点</Badge>
                <Link className="inline-flex items-center gap-0.5 font-medium" to="/$category/$id" params={{ category: "upstreams", id: upstreamId }}>
                  补充端点 <ArrowUpRight size={12} />
                </Link>
              </li>;
            }
            if (reason === "missing_upstream_default") {
              return <li key={`${native_interface}-${kind}-${reason}`} className="flex flex-wrap items-center gap-2">
                <Badge tone="warn">{proto} · 未设默认认证</Badge>
                <Link className="inline-flex items-center gap-0.5 font-medium" to="/$category/$id" params={{ category: "upstreams", id: upstreamId }}>
                  设置上游默认认证 <ArrowUpRight size={12} />
                </Link>
                <Link className="inline-flex items-center gap-0.5 text-muted-foreground hover:text-foreground" to="/$category/$id"
                  params={{ category: "credentials", id: credentialId }} hash={ifaceHash}>
                  或在凭据中单独指定 <ArrowUpRight size={12} />
                </Link>
              </li>;
            }
            if (reason === "invalid_bearer_material") {
              return <li key={`${native_interface}-${kind}-${reason}`} className="flex flex-wrap items-center gap-2">
                <Badge tone="danger">{proto} · 密钥格式不兼容</Badge>
                <span className="text-muted-foreground">密钥含空格，与 Bearer 认证不兼容</span>
                <Link className="inline-flex items-center gap-0.5 font-medium" to="/$category/$id" params={{ category: "credentials", id: credentialId }} hash={ifaceHash}>
                  前往修正 <ArrowUpRight size={12} />
                </Link>
              </li>;
            }
            return <li key={`${native_interface}-${kind}-${reason ?? "unbound"}`} className="flex flex-wrap items-center gap-2">
              <Badge tone="warn">{proto} · 未绑定接口</Badge>
              <Link className="inline-flex items-center gap-0.5 font-medium" to="/$category/$id" params={{ category: "credentials", id: credentialId }} hash={ifaceHash}>
                前往绑定 <ArrowUpRight size={12} />
              </Link>
            </li>;
          })}
        </ul>}
      </>}
      <div className="form-actions">
        <Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>重新检查</Button>
        <Link className="button button-quiet" to="/$category" params={{ category: "publication" }}>查看运行概览</Link>
      </div>
    </div>
  </Panel>;
}

const setupTabs = { basics: "基本信息", connections: "接口连接", credentials: "凭据与模型" };
type SetupTab = keyof typeof setupTabs;
type SetupProblem = { tab: SetupTab; field?: string; credential?: number; message?: string; line?: number; column?: number; code?: string; details?: ProblemDetails };

function validateSetup(upstream: typeof newUpstream, credentials: (typeof newCredential)[]): SetupProblem | undefined {
  function validBase(raw: string) {
    try {
      const url = new URL(raw);
      return /^https?:\/\//.test(raw) && !!url.hostname && !/[\s?#\\]/.test(raw) && !url.username && !url.password;
    } catch {
      return false;
    }
  }
  if (upstream.default_base_url && !validBase(upstream.default_base_url)) {
    return { tab: "basics", field: "upstream.default_base_url", message: "请填写有效的公共默认 Base URL（以 http:// 或 https:// 开头，不含查询参数或账号密码）。" };
  }
  for (const [family, item] of Object.entries(upstream.connections)) {
    if (!item) continue;
    const inherited = item.base_url === "";
    if (!validBase((inherited ? upstream.default_base_url : item.base_url) ?? "")) {
      return inherited ? { tab: "basics", field: "upstream.default_base_url", message: "继承默认地址的接口需要填写有效的公共默认 Base URL。" }
        : { tab: "connections", field: "upstream.connections." + family + ".base_url", message: "请为该原生接口填写有效的覆盖 Base URL。" };
    }
    if (item.default_authentication?.mode === "header") {
      const authErr = concreteAuthError({
        mode: "header",
        header_name: item.default_authentication.header_name,
        prefix: item.default_authentication.prefix,
      });
      if (authErr) {
        const proto = Object.hasOwn(protocols, family) ? protocols[family as Protocol] : family;
        return {
          tab: "connections",
          field: "upstream.connections." + family + ".default_authentication." + authErr.field,
          message: `${proto} 接口默认认证：${authErr.message}`,
        };
      }
    }
    for (const [operation, edited] of Object.entries(item.endpoints ?? {})) {
      const path = edited || endpointPaths[family as Protocol]?.[operation] || "";
      if (!path || /[\s?#\\]/.test(path) || path.startsWith("//") || (!path.includes("/") && path.includes(":")) ||
          (family === "gemini" && (path.match(/\{model\}/g)?.length ?? 0) !== 1)) {
        return { tab: "connections", field: "upstream.connections." + family + ".endpoints." + operation, message: "请检查接口操作端点路径格式（Gemini 端点须包含一个 {model} 占位符）。" };
      }
    }
  }
  for (const [index, credential] of credentials.entries()) {
    if (!credential.material) return { tab: "credentials", credential: index, field: "material", message: "请填写此凭据的 API 密钥。" };
    for (const [family, auth] of Object.entries(credential.authentication)) {
      if (!auth || auth.mode === "inherit") continue;
      if (auth.mode === "header") {
        const authErr = concreteAuthError({
          mode: "header",
          header_name: auth.header_name,
          prefix: auth.prefix,
        });
        if (authErr) {
          return {
            tab: "credentials",
            credential: index,
            field: "authentication." + family + "." + authErr.field,
            message: authErr.message,
          };
        }
      } else if (auth.mode === "bearer" && hasBearerMaterialWhitespace(credential.material)) {
        return {
          tab: "credentials",
          credential: index,
          field: "material",
          message: "覆盖为 Bearer 认证时，API 密钥不能包含空白字符。",
        };
      }
    }
  }
}

export function UpstreamAccessPage() {
  const client = useQueryClient();
  const operation = useOperation<UpstreamAccessResult>();
  const result = operation.data;
  const [upstream, setUpstream] = useState(newUpstream);
  const [credentials, setCredentials] = useState<{ key: number; value: typeof newCredential }[]>([]);
  const nextKey = useRef(1);
  const [editor, setEditor] = useState<number>();
  const [focusInterface, setFocusInterface] = useState<{ key: number; family: Protocol; seq: number }>();
  const [tab, setTab] = useState<SetupTab>("basics");
  const [problem, setProblem] = useState<SetupProblem>();
  const [formKey, setFormKey] = useState(0);
  const form = useRef<HTMLFormElement>(null);

  const setupDirty = !result && (JSON.stringify(upstream) !== JSON.stringify(newUpstream) || credentials.length > 0);
  const previewCount = credentials.reduce((n, { value }) => n + Object.keys(value.catalog_previews ?? {}).length, 0);
  const problemModal = useProblemModal(operation.error);
  const isInvalidInput = operation.error instanceof APIError && (
    operation.error.problem.code === "invalid_input" || !!operation.error.problem.field || !!operation.error.problem.line
  );
  const handledBySetupProblem = !!(problem?.message && isInvalidInput);
  const showInlineError = !!operation.error && !handledBySetupProblem && (
    isInvalidInput || (!!problemModal.kind && !problemModal.open)
  );

  function reveal(next: SetupProblem) {
    const credential = next.credential === undefined ? undefined : credentials[next.credential];
    setTab(next.tab);
    setEditor(credential?.key);
    setProblem(next);
  }
  useEffect(() => {
    if (!(operation.error instanceof APIError)) return;
    const field = operation.error.problem.field ?? "";
    const { line, column, code, details } = operation.error.problem;
    const message = line
      ? (translateErrorMessage(operation.error.problem.message) || operation.error.message)
      : translateProblem(operation.error, operation.error.problem).title;
    const credential = /^credentials\.(\d+)(?:\.(.+))?$/.exec(field);
    if (credential) reveal({ tab: "credentials", credential: Number(credential[1]), field: credential[2], message, line, column, code, details });
    else if (field.startsWith("upstream")) reveal({ tab: field.includes(".connections") ? "connections" : "basics", field, message, line, column, code, details });
  // Follow the result of a single submission, including the credential order it used.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [operation.error]);
  useEffect(() => {
    if (!problem) return;
    const panel = form.current?.querySelector<HTMLElement>("#upstream-setup-" + problem.tab);
    const editorScope = problem.credential === undefined ? panel : panel?.querySelector<HTMLElement>("[data-credential-editor]:not([hidden])");
    if (problem.credential !== undefined && editorScope) return;
    const field = problem.field
      ? [...(editorScope?.querySelectorAll<HTMLElement>("[data-field]") ?? [])]
          .filter((element) => problem.field === element.dataset.field || problem.field?.startsWith(element.dataset.field + "."))
          .sort((left, right) => (right.dataset.field?.length ?? 0) - (left.dataset.field?.length ?? 0))[0]
      : undefined;
    let detail = field?.closest("details");
    while (detail) { detail.open = true; detail = detail.parentElement?.closest("details") ?? null; }
    (field ?? form.current?.querySelector<HTMLElement>("[data-setup-error]") ?? panel)?.focus();
  }, [problem]);

  function addCredential() {
    const key = nextKey.current++;
    setCredentials((items) => [...items, { key, value: { ...newCredential, policy_bindings: [] } }]);
    setEditor(key);
  }

  function resetForNextCreate() {
    setUpstream(newUpstream);
    setCredentials([]);
    setEditor(undefined);
    setFocusInterface(undefined);
    setTab("basics");
    setProblem(undefined);
    setFormKey((k) => k + 1);
    operation.clearData();
    operation.clearError();
  }

  return <>
    <UnsavedChangesGuard dirty={setupDirty} />
    <PageHeader title="新建上游接入" description="配置上游连接与所属凭据，也可以先建上游、之后再补充凭据。"
      parent={<Link to="/$category" params={{ category: "upstreams" }}>上游接入</Link>} />
    <div className="section-stack">
      <ProblemModal
        error={operation.error}
        open={problemModal.open}
        onDismiss={problemModal.dismiss}
        verifyHref={{ category: "upstreams" }}
        verifyLabel="查看上游列表核实"
      />
      <MutationNotice data={operation.data} />
      {showInlineError && operation.error && (
        <ErrorNotice
          error={operation.error}
          onDismiss={problemModal.kind === "conflict_refs" ? () => operation.clearError() : undefined}
        />
      )}
      {showInlineError && operation.blocked && !operation.data && <div className="form-actions">
        <Link className="button button-outline" to="/$category" params={{ category: "upstreams" }}>查看上游列表核实</Link>
      </div>}
      {result && <CreationActions
        openCategory="upstreams"
        openId={result.upstream_id}
        openLabel={"打开上游 #" + result.upstream_id}
        onCreateAnother={resetForNextCreate}
        createAnotherLabel="继续新建"
        listCategory="upstreams"
        listLabel="返回上游列表"
        extra={result.credential_ids.map((credId) => <Link key={credId} className="button button-outline" to="/$category/$id"
          params={{ category: "credentials", id: credId }}>打开凭据 #{credId} <ArrowUpRight size={13} /></Link>)}
      />}
      {result?.credential_ids.map((id) => <AccessQualification key={id} upstreamId={result.upstream_id}
        credentialId={id} initial={result.qualifications?.[id]} />)}
    </div>
    {!operation.data && <form key={formKey} ref={form} className="section-stack" noValidate onSubmit={(event) => {
      event.preventDefault();
      if (document.activeElement instanceof HTMLElement && document.activeElement.dataset.tagInput === "true") return;
      if (operation.busy || operation.blocked) return;
      const draft = credentials.map(({ value }) => value);
      const invalid = validateSetup(upstream, draft);
      if (invalid) { reveal(invalid); return; }
      setProblem(undefined);
      void operation.run(
        () => createUpstreamAccess({
          upstream: upstreamPayload(upstream),
          credentials: draft.map((credential) => credentialPayload(credential, false)),
        }),
        async () => {
          setCredentials([]);
          await refreshResources(client);
        },
        (err) => {
          if (classifyBlockingProblem(err)) return;
          if (err instanceof APIError && (err.problem.code === "invalid_input" || !!err.problem.field || !!err.problem.line)) return;
          notifyError(err);
        },
      );
    }}>
      <fieldset className="section-stack min-w-0" disabled={operation.busy}>
        <div className="credential-savebar">
          <div className="flex flex-wrap items-center gap-2">
            <strong>新建草稿</strong>
            <span className="text-xs text-muted-foreground">
              {credentials.length > 0 ? `将一并保存上游连接与 ${credentials.length} 份凭据` : "仅保存上游连接（可随时补充凭据）"}
              {previewCount > 0 && ` · 将采用 ${previewCount} 份目录预览`}
            </span>
            {setupDirty && <Badge tone="warn">未保存</Badge>}
          </div>
          <Button type="submit" disabled={operation.blocked}>
            <Save size={14} />{operation.busy ? "正在创建…" : "创建上游接入"}
          </Button>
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
            }}>{label}{key === "credentials" && credentials.length > 0 ? `（${credentials.length}）` : ""}</button>)}
        </div>
        {problem?.message && problem.credential === undefined && (
          <div role="alert" tabIndex={-1} data-setup-error className="notice notice-error">
            <AlertCircle size={16} aria-hidden />
            <div>
              {problem.message}{problem.line ? `（第 ${problem.line} 行，第 ${problem.column ?? 1} 列）` : ""}
            </div>
          </div>
        )}
        <div role="tabpanel" hidden={tab !== "basics"} id="upstream-setup-basics" aria-labelledby="upstream-setup-tab-basics">
          <Panel><div className="form">
            <UpstreamFields
              section="basics"
              value={upstream}
              onChange={setUpstream}
              fieldPrefix="upstream."
              problem={problem?.credential === undefined ? problem : undefined}
            />
          </div></Panel>
        </div>
        <div role="tabpanel" hidden={tab !== "connections"} id="upstream-setup-connections" aria-labelledby="upstream-setup-tab-connections">
          <Panel><div className="form">
            <UpstreamFields
              section="connections"
              value={upstream}
              onChange={setUpstream}
              fieldPrefix="upstream."
              problem={problem?.credential === undefined ? problem : undefined}
            />
          </div></Panel>
        </div>
        <div role="tabpanel" className="min-w-0" hidden={tab !== "credentials"} id="upstream-setup-credentials" aria-labelledby="upstream-setup-tab-credentials">
          {credentials.length > 0 && (
            <CredentialCoverageMatrix
              upstream={upstream}
              activeKey={editor === undefined ? undefined : String(editor)}
              onSelect={(selectedKey, family) => {
                const numericKey = Number(selectedKey);
                setEditor(numericKey);
                setProblem(undefined);
                if (family) {
                  setFocusInterface((prev) => ({ key: numericKey, family, seq: (prev?.seq ?? 0) + 1 }));
                }
              }}
              rows={credentials.map(({ key, value }, index) => ({
                key: String(key),
                title: value.display_name?.trim() || "凭据 " + (index + 1),
                credential: value,
              }))}
            />
          )}
          <CredentialLayout items={credentials.map(({ key, value }, index) => {
            const summary = credentialBindingSummary(value, upstream);
            return {
              key: String(key),
              title: value.display_name?.trim() || "凭据 " + (index + 1),
              detail: <span className={summary.issueCount > 0 ? (summary.incompatibleMaterialCount > 0 ? "text-danger" : "text-warn") : undefined}>
                {summary.text}
              </span>,
            };
          })} active={editor === undefined ? undefined : String(editor)} onSelect={(key) => {
            setEditor(Number(key));
            setProblem(undefined);
          }} actions={<Button variant="outline" onClick={addCredential}><Plus size={14} />添加凭据</Button>}>
            {credentials.length === 0 && <Panel><Empty>暂未添加凭据，可点击「添加凭据」一并创建，或创建上游后再补充。</Empty></Panel>}
            {credentials.map(({ key, value }, index) => <section key={key} className="credential-card" data-credential-editor data-credential-container
              hidden={editor !== key} aria-label={value.display_name?.trim() || "凭据 " + (index + 1)}>
              <Panel>
                <div className="form">
                  <div className="credential-editor-heading">
                    <h2>{value.display_name?.trim() || "凭据 " + (index + 1)}</h2>
                    <Button variant="quiet" onClick={() => {
                      const next = credentials[index + 1] ?? credentials[index - 1];
                      setCredentials((items) => items.filter((item) => item.key !== key));
                      setEditor(next?.key);
                      setProblem(undefined);
                    }}>移除此凭据</Button>
                  </div>
                  {editor === key && problem?.message && (
                    <div role="alert" tabIndex={-1} data-credential-error className="notice notice-error">
                      <AlertCircle size={16} aria-hidden />
                      <div>
                        {problem.message}{problem.line ? `（第 ${problem.line} 行，第 ${problem.column ?? 1} 列）` : ""}
                      </div>
                    </div>
                  )}
                  <CredentialFields value={value} onChange={(updated) => setCredentials((items) =>
                    items.map((item) => item.key === key ? { ...item, value: updated } : item))}
                    active={tab === "credentials" && editor === key} busy={operation.busy}
                    onCatalogPreview={(family, token) => {
                      setCredentials((items) => items.map((item) => item.key === key
                        ? { ...item, value: withCatalogPreview(item.value, family, token) } : item));
                      if (token && problem?.credential === index && problem.field === "catalog_previews." + family) {
                        setProblem(undefined);
                        operation.clearError();
                      }
                    }}
                    hideUpstream upstream={upstream} problem={editor === key ? problem : undefined}
                    focusInterface={focusInterface?.key === key ? { family: focusInterface.family, seq: focusInterface.seq } : undefined} />
                </div>
              </Panel>
            </section>)}
          </CredentialLayout>
        </div>
      </fieldset>
    </form>}
  </>;
}

type LabelRenameForm = Required<Pick<LabelRenameRequest, "dimension" | "from" | "to">>;

export function LabelRenamePage() {
  const client = useQueryClient();
  const [input, setInput] = useState<LabelRenameForm>({ dimension: "both", from: "", to: "" });
  const [preview, setPreview] = useState<LabelRenameForm & LabelRenamePreview>();
  const previewOperation = useOperation<LabelRenamePreview>();
  const rename = useOperation<MutationResult>();
  const hasMatches = !!preview?.locations?.length;
  const sameLabel = input.from.trim() !== "" && input.from.trim() === input.to.trim();
  const problemModal = useProblemModal(rename.error);
  const isInlineRenameError = rename.error instanceof APIError && (
    rename.error.problem.code === "invalid_input" ||
    (rename.error.problem.code === "conflict" && !problemModal.kind)
  );
  const showInlineRenameError = !!rename.error && (isInlineRenameError || (!!problemModal.kind && !problemModal.open));

  function update(next: LabelRenameForm) {
    setInput(next);
    setPreview(undefined);
  }
  function loadPreview() {
    if (sameLabel) return;
    setPreview(undefined);
    void previewOperation.run(() => previewLabelRename(input), (value) => {
      setPreview({ ...input, ...value });
      rename.clearError();
    });
  }
  return <>
    <PageHeader title="标签改名" description="批量修改上游或凭据的标签，并同步更新请求配置中的标签筛选条件。" />
    <div className="section-stack">
      <ProblemModal
        error={rename.error}
        open={problemModal.open}
        onDismiss={problemModal.dismiss}
        onReload={loadPreview}
      />
      {showInlineRenameError && rename.error && (
        <ErrorNotice
          error={rename.error}
          reload={rename.blocked ? loadPreview : undefined}
          onDismiss={problemModal.kind === "conflict_refs" ? () => rename.clearError() : undefined}
        />
      )}
      <Panel title="设定改名范围与标签">
        <form className="form" onSubmit={(event) => { event.preventDefault(); loadPreview(); }}>
          {previewOperation.error && <ErrorNotice error={previewOperation.error} />}
          <Field label="改名范围">
            <select value={input.dimension} onChange={(event) => update({ ...input, dimension: event.target.value as LabelRenameForm["dimension"] })}>
              <option value="both">上游接入与上游凭据（同时修改）</option>
              <option value="upstream">仅上游接入</option>
              <option value="credential">仅上游凭据</option>
            </select>
          </Field>
          <div className="form-grid">
            <Field label="原标签名称">
              <input required placeholder="例如 legacy-region" value={input.from} onChange={(event) => update({ ...input, from: event.target.value })} />
            </Field>
            <Field label="替换为新标签" error={sameLabel ? "新标签名称不能与原标签相同。" : undefined}>
              <input required placeholder="例如 east-prod" aria-invalid={sameLabel || undefined}
                value={input.to} onChange={(event) => update({ ...input, to: event.target.value })} />
            </Field>
          </div>
          <div className="form-actions">
            <Button type="submit" variant={preview ? "outline" : "default"} disabled={previewOperation.busy || rename.busy || sameLabel}>
              <Search size={14} />{previewOperation.busy ? "正在预览…" : "预览影响范围"}
            </Button>
          </div>
        </form>
      </Panel>
      {preview && <Panel
        title="影响范围预览"
        description={<span className="inline-flex items-center gap-1.5 font-mono text-xs">
          <code>{preview.from}</code> <ArrowRight size={13} /> <code>{preview.to}</code>
        </span>}
        actions={<span className="mono-num text-xs text-muted-foreground">{preview.locations.length} 处匹配</span>}
      >
        {hasMatches ? <>
          <div className="table-scroll"><table className="data-table">
            <thead>
              <tr>
                <th scope="col">对象类型</th>
                <th scope="col">来源位置</th>
                <th scope="col">关联对象</th>
              </tr>
            </thead>
            <tbody>{preview.locations.map((item: LabelRenameLocation) => <tr key={[item.dimension, item.id, item.condition].join("-")}>
              <td><Badge tone="neutral" size="sm">{dimensions[item.dimension]}</Badge></td>
              <td>{item.condition ? "请求配置筛选条件" : "对象自身标签"}</td>
              <td>
                {item.condition ? (
                  item.request_profile_id ? (
                    <span className="inline-flex flex-wrap items-center gap-2">
                      <ResourceReference category="request-profiles" id={item.request_profile_id} />
                      <span className="mono-num text-xs text-muted-foreground">（条件 #{item.id}）</span>
                    </span>
                  ) : <span className="mono-num">条件 #{item.id}</span>
                ) : (
                  <ResourceReference category={item.dimension === "upstream" ? "upstreams" : "credentials"} id={item.id} />
                )}
              </td>
            </tr>)}</tbody>
          </table></div>
          <div className="form border-t border-border"><div className="form-actions">
            <Confirm
              dangerous={false}
              triggerVariant="default"
              label="应用改名"
              title="批量更新标签？"
              confirmLabel="确认改名"
              description={`将在以上 ${preview.locations.length} 处把标签「${preview.from}」统一更新为「${preview.to}」；若相关配置在此期间有变动，本次提交会自动取消。`}
              disabled={rename.busy || rename.blocked || preview.dimension !== input.dimension || preview.from !== input.from || preview.to !== input.to}
              onConfirm={() => void rename.run(
                () => renameLabels({ ...input, scope_baseline: preview.scope_baseline }),
                async (result) => {
                  notifyMutation(result, { title: "已完成标签改名", dedupeKey: "label-rename" });
                  setPreview(undefined);
                  await refreshResources(client);
                },
                (err) => {
                  if (classifyBlockingProblem(err)) return;
                  if (err instanceof APIError && (err.problem.code === "invalid_input" || err.problem.code === "conflict")) return;
                  notifyError(err, { title: "标签改名失败", dedupeKey: "label-rename-err" });
                },
              )}
            />
          </div></div>
        </> : <Empty>在所选范围内未找到使用标签 <code>{preview.from}</code> 的对象或筛选条件。</Empty>}
      </Panel>}
    </div>
  </>;
}

function objectMark(marks: ProfileEditMarks, id: string) {
  const mark = marks.conditions?.[id]?.objects;
  if (typeof mark !== "string") throw new Error("所选请求配置内容已更新，请刷新页面后重试。");
  return mark;
}

export function ReplaceCredentialPage({ id }: { id: string }) {
  const client = useQueryClient();
  const old = useQuery(credentialDetailQuery(id));
  const profiles = useQuery(requestProfilesQuery());
  const operation = useOperation<CreatedIDBody>();
  const [credential, setCredential] = useState<typeof newCredential>(() => ({ ...newCredential, policy_bindings: [] }));
  const [selected, setSelected] = useState<string[]>([]);

  const replaceDirty = !operation.data && (JSON.stringify(credential) !== JSON.stringify(newCredential) || selected.length > 0);
  const problemModal = useProblemModal(operation.error);
  const isFieldError = operation.error instanceof APIError && (
    !!operation.error.problem.field || !!operation.error.problem.line || operation.error.problem.code === "invalid_input"
  );
  const showInlineError = !!operation.error && (isFieldError || (!!problemModal.kind && !problemModal.open));
  const credentialProblem = useMemo(() => {
    if (!(operation.error instanceof APIError) || !operation.error.problem.field) return undefined;
    return {
      ...operation.error.problem,
      field: operation.error.problem.field.replace(/^credential\./, ""),
    };
  }, [operation.error]);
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
    const upstreamId = old.data?.item.upstream_id;
    if (!upstreamId || !references || !selected.length || operation.busy || operation.blocked) return;
    void operation.run(async () => {
      const chosen = references.filter((entry) => selected.includes(entry.key));
      if (chosen.length !== selected.length) throw new Error("所选引用已变化，请刷新后重新选择。");
      const details = await Promise.all([...new Set(chosen.map((reference) => reference.profile.id))]
        .map((profileId) => client.fetchQuery(requestProfileDetailQuery(profileId))));
      return replaceCredential(id, {
        credential: credentialPayload({ ...credential, upstream_id: upstreamId }),
        references: chosen.map(({ profile, condition }) => {
          const current = details.find((detail) => detail.item.id === profile.id);
          const currentCondition = current && profileConditions(current.item).find(({ dimension, input }) =>
            dimension === "credential" && input.id === condition && input.object_mode === "ids" && input.object_ids?.includes(id));
          if (!current || !currentCondition) throw new Error("所选引用已变化，请刷新后重新选择。");
          return { request_profile_id: profile.id, condition_id: condition, objects_baseline: objectMark(current.marks, condition) };
        }),
      });
    }, async () => { setCredential(newCredential); await refreshResources(client); }, (err) => {
      if (classifyBlockingProblem(err)) return;
      if (err instanceof APIError && (err.problem.field || err.problem.line || err.problem.code === "invalid_input")) return;
      notifyError(err, { action: { label: "刷新列表", onClick: () => void refresh() } });
    });
  }
  return <>
    <UnsavedChangesGuard dirty={replaceDirty} />
    <PageHeader title="新建凭据并替换引用" description="新凭据沿用同一上游，与所选请求配置引用的切换将一并保存。"
      parent={<Link to="/$category/$id" params={{ category: "credentials", id }}>原凭据 #{id}</Link>} />
    <div className="section-stack">
      <ProblemModal
        error={operation.error}
        open={problemModal.open}
        onDismiss={problemModal.dismiss}
        onReload={() => void refresh()}
      />
      <MutationNotice data={operation.data} />
      {operation.data?.id && <div className="form-actions">
        <Link className="button button-default" to="/$category/$id" params={{ category: "credentials", id: operation.data.id }}>
          打开新凭据 #{operation.data.id} <ArrowUpRight size={14} />
        </Link>
        <Link className="button button-outline" to="/$category/$id" params={{ category: "credentials", id }}>
          <RotateCcw size={14} />返回原凭据 #{id}
        </Link>
      </div>}
      {showInlineError && operation.error && (
        <ErrorNotice
          error={operation.error}
          reload={operation.blocked ? () => void refresh() : undefined}
          onDismiss={problemModal.kind === "conflict_refs" ? () => operation.clearError() : undefined}
        />
      )}
      {(old.isLoading || profiles.isLoading) && <Loading />}
      {(old.error || profiles.error) && <ErrorNotice error={(old.error || profiles.error)!} reload={() => { void old.refetch(); void refresh(); }} />}
      {!operation.data && old.data && references && <form className="section-stack" onSubmit={(event) => {
        event.preventDefault();
        if (document.activeElement instanceof HTMLElement && document.activeElement.dataset.tagInput === "true") return;
        submit();
      }}>
        <Panel title="新凭据配置" description={<span className="inline-flex items-center gap-1.5">所属上游：<ResourceReference category="upstreams" id={old.data.item.upstream_id} /></span>}>
          <fieldset className="form" disabled={operation.busy}>
            <CredentialFields value={{ ...credential, upstream_id: old.data.item.upstream_id }} onChange={setCredential}
              busy={operation.busy} hideUpstream problem={credentialProblem}
              onCatalogPreview={(family, token) => {
                setCredential((current) => withCatalogPreview(current, family, token));
                if (token && credentialProblem?.field === "catalog_previews." + family) operation.clearError();
              }} />
          </fieldset>
        </Panel>
        <Panel
          title="选择要同步切换的请求配置"
          description="仅列出直接指定此凭据的请求配置。"
        >
          <div className="form">
            {references.length === 0 && (
              <Empty>
                <div className="grid gap-2">
                  <span>暂无请求配置直接指定此凭据。</span>
                  <div>
                    <Link
                      className="button button-outline"
                      to="/upstreams/$upstreamId/credentials/new"
                      params={{ upstreamId: old.data.item.upstream_id }}
                    >
                      直接为所属上游新建凭据 <ArrowUpRight size={13} />
                    </Link>
                  </div>
                </div>
              </Empty>
            )}
            {references.map((entry) => <Checkbox key={entry.key} checked={selected.includes(entry.key)}
              label={<span className="inline-flex flex-wrap items-center gap-1.5">
                <span>{nameOf(entry.profile)}</span>
                <IdPill id={entry.profile.id} />
                <span className="text-muted-foreground">· {entry.effect === "allow" ? "允许" : "排除"}条件 #{entry.condition}</span>
              </span>}
              onChange={(checked) => setSelected((keys) => checked ? [...keys, entry.key] : keys.filter((key) => key !== entry.key))} />)}
            {references.length > 0 && (
              <div className="form-actions">
                <Button type="submit" disabled={!selected.length || operation.busy || operation.blocked}>
                  {operation.busy ? "正在提交…" : "创建并替换引用"}
                </Button>
              </div>
            )}
          </div>
        </Panel>
      </form>}
    </div>
  </>;
}
