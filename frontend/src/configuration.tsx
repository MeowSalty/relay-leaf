import { useQuery } from "@tanstack/react-query";
import { useLocation } from "@tanstack/react-router";
import { ArrowDown, ArrowUp, Minus, Plus } from "lucide-react";
import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { change, detailQuery, listQuery, type Marks } from "./api";
import { Button, Checkbox, Field, lines, StringRows } from "./ui";
import { CredentialCatalogFields } from "./credential-catalog";

export const protocols = {
  responses: "OpenAI Responses",
  chat_completions: "OpenAI Chat Completions",
  messages: "Anthropic Messages",
  gemini: "Gemini",
} as const;
export type Protocol = keyof typeof protocols;
const families = Object.keys(protocols) as Protocol[];
export const endpointPaths: Record<Protocol, Record<string, string>> = {
  responses: { "v1/generate": "/v1/responses", "v1/compact": "/v1/responses/compact" },
  chat_completions: { "v1/generate": "/v1/chat/completions" },
  messages: { "v1/generate": "/v1/messages", "v1/count_tokens": "/v1/messages/count_tokens" },
  gemini: Object.fromEntries(["v1", "v1beta"].flatMap((version) => {
    const model = "/" + version + "/models/{model}";
    return [
      [version + "/generate", model + ":generateContent"],
      [version + "/stream_generate_content", model + ":streamGenerateContent"],
      [version + "/count_tokens", model + ":countTokens"],
    ];
  })),
};
const operationNames: Record<string, string> = {
  generate: "生成", compact: "压缩上下文", count_tokens: "计算 token", stream_generate_content: "流式生成",
};
type PerProtocol<T> = Partial<Record<Protocol, T>>;

export interface Item {
  id: string;
  display_name?: string | null;
}
type PolicyLink = { policy_id?: string | null };
type ConfigItem = Item & PolicyLink & { labels?: string[]; enabled?: boolean };
export type Connection = { base_url: string | null; endpoints: Record<string, string> | null };
type UpstreamRuntime = { concurrency_limit?: number; cooldown_ms?: number; cooldown_statuses?: number[]; cooldown_transport_failure?: boolean; recovery_memory?: boolean };
export type Upstream = ConfigItem & {
  default_base_url?: string | null;
  connections: PerProtocol<Connection>;
  effective_connections?: PerProtocol<{ base_url: string; urls: Record<string, string> }>;
  runtime_settings?: UpstreamRuntime;
};
export type Authentication = { mode: "bearer" | "header"; header_name?: string; prefix?: string };
export type CatalogFilter =
  | { mode: "all" }
  | { mode: "selected"; selected?: string[] }
  | { mode: "regex"; include?: string; exclude?: string };
export type ModelAccess = {
  mode: "discovery";
  models?: string[];
  catalog_path?: string;
  catalog_filter?: CatalogFilter;
  catalog_exclude?: string[];
  auto_update?: boolean;
  response_scope?: string;
};
export type Credential = ConfigItem & {
  upstream_id: string;
  authentication: PerProtocol<Authentication>;
  model_access: PerProtocol<ModelAccess>;
  material_set?: boolean;
  material?: string;
  concurrency_limit?: number;
  recovery_memory?: boolean;
};

const authenticationLabels = { missing: "认证未配置", incomplete: "认证待补全", configured: "认证已配置" } as const;

// Match the header rules in backend/internal/database/upstream_credential_config.go for draft status.
const reservedAuthenticationHeaders = new Set([
  "host", "connection", "keep-alive", "proxy-connection", "proxy-authenticate", "proxy-authorization",
  "transfer-encoding", "content-length", "trailer", "te", "upgrade", "expect", "http2-settings",
  "content-type", "content-encoding", "accept-encoding",
  "openai-organization", "openai-project", "openai-version", "openai-beta", "anthropic-version", "anthropic-beta",
  "x-goog-user-project",
]);

function authenticationState(authentication: Authentication | undefined): keyof typeof authenticationLabels {
  if (!authentication) return "missing";
  if (authentication.mode === "header") {
    const name = authentication.header_name ?? "";
    const invalidName = !name || /[^!#$%&'*+.^_`|~A-Za-z0-9-]/.test(name) || reservedAuthenticationHeaders.has(name.toLowerCase());
    const invalidPrefix = /^[ \t]|[\x00-\x08\x0a-\x1f\x7f]/.test(authentication.prefix ?? "");
    if (invalidName || invalidPrefix) return "incomplete";
  }
  return "configured";
}

export function credentialAuthenticationCount(credential: Credential) {
  return families.filter((family) => authenticationState(credential.authentication?.[family]) === "configured").length;
}
type Labels = { mode: "all" | "any"; values: string[] };
export interface Condition {
  id?: string;
  object_mode: "none" | "ids" | "by_upstream";
  object_ids: string[];
  labels: Labels | null;
}
type Selection = { allow_mode: "all" | "matching"; allow: Condition[]; exclude: Condition[] };
export type Dimension = "upstream" | "credential";
export type Effect = "allow" | "exclude";
const transportFailures = {
  connect: "连接失败",
  write: "发送失败",
  timeout: "超时",
  response: "读取响应失败",
  other: "其他传输错误",
} as const;
type TransportFailure = keyof typeof transportFailures;
type Routing = {
  selection?: "weighted" | "priority";
  upstream_weights?: Record<string, number>;
  upstream_priorities?: Record<string, number>;
  credential_weights?: Record<string, number>;
  track_responses?: boolean;
  soft_affinity?: boolean;
  session_header?: string;
  session_sources?: SessionSource[];
  recovery_memory?: boolean;
  save_policy_error_text?: boolean;
  allow_model_independent?: boolean;
  allow_retries?: boolean;
  max_attempts?: number;
  allow_possible_duplicate?: boolean;
  allow_unchanged_replay?: boolean;
  failover_statuses?: number[];
  failover_transport_failure?: boolean;
  failover_transport_errors?: TransportFailure[];
  failover_duplicate_statuses?: number[];
  failover_duplicate_transport_errors?: TransportFailure[];
};
type SessionSource = { id: string; kind: "header" | "query" | "json"; name: string; group?: string };
export type Profile = Item & PolicyLink & {
  target_selection: Record<Dimension, Selection>;
  allow_native_passthrough: boolean;
  routing?: Routing;
};
export type GatewayKey = ConfigItem & { request_profile_id: string };

export const dimensions = { upstream: "上游接入", credential: "凭据" } as const;
export const effects = { allow: "允许条件", exclude: "排除条件" } as const;
const dimensionKeys = Object.keys(dimensions) as Dimension[];
const effectKeys = Object.keys(effects) as Effect[];

export function nameOf(item: Item) {
  return item.display_name?.trim() || "#" + item.id;
}

export const newUpstream: Upstream = { id: "", display_name: "", labels: [], connections: {} };
export const newCredential: Credential = { id: "", upstream_id: "", display_name: "", labels: [], authentication: {}, model_access: {} };
export const newProfile: Profile = {
  id: "",
  display_name: "",
  target_selection: {
    upstream: { allow_mode: "matching", allow: [], exclude: [] },
    credential: { allow_mode: "matching", allow: [], exclude: [] },
  },
  allow_native_passthrough: false,
};
export const newKey: GatewayKey = { id: "", display_name: "", request_profile_id: "" };

function property<T extends object, K extends keyof T>(object: T, key: K, value: T[K]): T {
  return { ...object, [key]: value };
}
function nested(marks: Marks, key: string): Marks {
  const value = marks[key];
  return typeof value === "object" && value !== null ? value : {};
}
function words(text: string) {
  return text.split(/[\s,，]+/u).filter(Boolean);
}
function compare<T>(original: T, edited: T, fields: (keyof T & string)[], marks: Marks) {
  return Object.fromEntries(fields.flatMap((field) => {
    const modification = change(original[field], edited[field], marks[field]);
    return modification ? [[field, modification]] : [];
  }));
}
function entries<T>(object: Record<string, T | undefined>) {
  return Object.fromEntries(Object.entries(object).filter(([, value]) => value !== undefined));
}

export function upstreamPayload(value: Upstream) {
  return {
    display_name: value.display_name,
    labels: value.labels ?? [],
    policy_id: value.policy_id ?? undefined,
    default_base_url: value.default_base_url || undefined,
    runtime_settings: value.runtime_settings,
    connections: entries(Object.fromEntries(families.map((family) => {
      const item = value.connections[family];
      if (!item) return [family, undefined];
      const endpoints = Object.fromEntries(Object.entries(item.endpoints ?? {}).map(([operation, path]) =>
        [operation, path || endpointPaths[family][operation]]));
      return [family, { base_url: item.base_url, endpoints }];
    }))),
  };
}

export function patchUpstream(original: Upstream, edited: Upstream, marks: Marks) {
  const defaultAddress = change(original.default_base_url || null, edited.default_base_url || null, marks.default_base_url);
  const connectionChanges = Object.fromEntries(families.flatMap((family) => {
    const earlier = original.connections?.[family];
    const later = edited.connections?.[family];
    const familyMarks = nested(nested(marks, "connections"), family);
    const base_url = change(earlier?.base_url ?? null, later?.base_url ?? null, familyMarks.base_url);
    const endpoints = entries(Object.fromEntries(Object.keys(endpointPaths[family]).map((operation) => [
      operation,
      change(earlier?.endpoints?.[operation] ?? null,
        later?.endpoints && Object.hasOwn(later.endpoints, operation) ? later.endpoints[operation] || endpointPaths[family][operation] : null,
        nested(familyMarks, "endpoints")[operation]),
    ])));
    return base_url || Object.keys(endpoints).length ? [[family, { base_url, endpoints }]] : [];
  }));
  return {
    ...compare(original, edited, ["display_name", "labels", "policy_id", "runtime_settings"], marks),
    ...(defaultAddress ? { default_base_url: defaultAddress } : {}),
    ...(Object.keys(connectionChanges).length ? { connections: connectionChanges } : {}),
  };
}

export function credentialPayload(value: Credential, includeUpstream = true) {
  return {
    ...(includeUpstream ? { upstream_id: value.upstream_id } : {}),
    display_name: value.display_name,
    labels: value.labels ?? [],
    policy_id: value.policy_id ?? undefined,
    concurrency_limit: value.concurrency_limit,
    recovery_memory: value.recovery_memory,
    authentication: entries(value.authentication),
    model_access: accessPayload(value.model_access),
    ...(value.material ? { material: value.material } : {}),
  };
}

export function patchCredential(original: Credential, edited: Credential, marks: Marks) {
  const authentication = entries(Object.fromEntries(families.map((family) => [
    family,
    change(original.authentication?.[family] ?? null, edited.authentication?.[family] ?? null, nested(marks, "authentication")[family]),
  ])));
  const modelAccess = change(accessPayload(original.model_access), accessPayload(edited.model_access), marks.model_access);
  return {
    ...compare(original, edited, ["display_name", "labels", "policy_id", "concurrency_limit", "recovery_memory"], marks),
    ...(Object.keys(authentication).length ? { authentication } : {}),
    ...(modelAccess ? { model_access: modelAccess } : {}),
    ...(edited.material ? { material: change(null, edited.material, marks.material) } : {}),
  };
}

export function modelAccessPayload({ mode, models, catalog_path, catalog_filter, catalog_exclude, auto_update, response_scope }: ModelAccess) {
  return {
    mode, models: models ?? [], catalog_path, catalog_filter, response_scope,
    ...(catalog_filter ? { catalog_exclude, auto_update } : {}),
  };
}

function accessPayload(value: PerProtocol<ModelAccess> = {}) {
  return entries(Object.fromEntries(families.map((family) => {
    const setting = value[family];
    if (!setting) return [family, undefined];
    return [family, modelAccessPayload(setting)];
  })));
}

export function profilePayload(value: Profile) {
  return {
    display_name: value.display_name,
    target_selection: value.target_selection,
    allow_native_passthrough: value.allow_native_passthrough,
    policy_id: value.policy_id ?? undefined,
    routing: value.routing,
  };
}

export function profileConditions(profile: Profile) {
  return dimensionKeys.flatMap((dimension) => effectKeys.flatMap((effect) =>
    (profile.target_selection[dimension][effect] ?? []).map((input) => ({ dimension, effect, input }))));
}

export function patchProfile(original: Profile, edited: Profile, marks: Marks) {
  const earlier = profileConditions(original);
  const later = profileConditions(edited);
  const getObjects = (condition: Condition) => ({ mode: condition.object_mode, ids: condition.object_ids ?? [] });
  const add = later.filter(({ input }) => !input.id);
  const deleted = earlier.filter(({ input }) => !later.some((entry) => entry.input.id === input.id)).map(({ input }) => input.id);
  const edit = Object.fromEntries(later.flatMap(({ input }) => {
    const old = earlier.find((entry) => entry.input.id && entry.input.id === input.id)?.input;
    if (!old || !input.id) return [];
    const conditionMarks = nested(nested(marks, "conditions"), input.id);
    const objects = change(getObjects(old), getObjects(input), conditionMarks.objects);
    const labels = change(old.labels, input.labels, conditionMarks.labels);
    return objects || labels ? [[input.id, { objects, labels }]] : [];
  }));
  return {
    ...compare(original, edited, ["display_name", "allow_native_passthrough", "policy_id", "routing"], marks),
    ...Object.fromEntries(dimensionKeys.flatMap((dimension) => {
      const field = dimension + "_allow_mode";
      const mode = change(original.target_selection[dimension].allow_mode, edited.target_selection[dimension].allow_mode, marks[field]);
      return mode ? [[field, mode]] : [];
    })),
    ...(add.length ? { add_conditions: add } : {}),
    ...(deleted.length ? { delete_conditions: deleted } : {}),
    ...(Object.keys(edit).length ? { edit_conditions: edit } : {}),
  };
}

export function keyPayload(value: GatewayKey) {
  return { display_name: value.display_name, request_profile_id: value.request_profile_id };
}

export function patchKey(original: GatewayKey, edited: GatewayKey, marks: Marks) {
  return compare(original, edited, ["display_name", "request_profile_id"], marks);
}

type EditorProps<T> = { value: T; onChange: (value: T) => void };
export function Identity({ value, onChange, showLabels = false }: EditorProps<ConfigItem> & { showLabels?: boolean }) {
  return <div className={showLabels ? "form-grid" : undefined}>
    <Field label="显示名称"><input data-field="display_name" value={value.display_name ?? ""} onChange={(event) => onChange({ ...value, display_name: event.target.value })} /></Field>
    {showLabels && <Field label="标签" hint="每行输入一个标签，标签可以包含空格。"><StringRows value={value.labels ?? []} onChange={(labels) => onChange({ ...value, labels })} /></Field>}
  </div>;
}

function IDInput({ value, onChange }: EditorProps<string[]>) {
  const [text, setText] = useState(() => value.join(" "));
  useEffect(() => {
    setText((previous) => JSON.stringify(words(previous)) === JSON.stringify(value) ? previous : value.join(" "));
  }, [value]);
  return <input value={text} onChange={(event) => {
    setText(event.target.value);
    onChange(words(event.target.value));
  }} />;
}

function ProtocolDetails({ name, summary, children, anchor, initialOpen }: {
  name: string; summary: string; children: ReactNode; anchor?: string; initialOpen?: boolean;
}) {
  return <details className="field-group" id={anchor} open={initialOpen || undefined}>
    <summary><strong>{name}</strong><span>{summary}</span></summary>
    <div className="field-group-content">{children}</div>
  </details>;
}

export function effectiveBaseURL(value: Upstream, family: Protocol) {
  const connection = value.connections?.[family];
  if (!connection || connection.base_url === null) return "";
  return connection.base_url || value.default_base_url || "";
}

export function UpstreamFields({ value, onChange, hidePolicy = false, interfaceCredentials, section }: EditorProps<Upstream> & {
  hidePolicy?: boolean; interfaceCredentials?: (family: Protocol) => ReactNode; section?: "basics" | "connections";
}) {
  const [original] = useState(value);
  const [adding, setAdding] = useState(false);
  const [familyToAdd, setFamilyToAdd] = useState<Protocol>();
  const [open, setOpen] = useState<Protocol>();
  function update(family: Protocol, connection: Connection | undefined) {
    onChange({ ...value, connections: property(value.connections, family, connection) });
  }
  const inheriting = families.filter((family) => value.connections?.[family]?.base_url === "");
  const unused = families.filter((family) => !value.connections?.[family]);
  const choice = familyToAdd && unused.includes(familyToAdd) ? familyToAdd : unused[0];
  return <>
    {section !== "connections" && <>
    <Identity value={value} onChange={(next) => onChange({ ...value, ...next })} showLabels />
    {!hidePolicy && <PolicyPicker value={value.policy_id} onChange={(policy_id) => onChange({ ...value, policy_id })} />}
    <Field label="公共默认 Base URL" hint={inheriting.length
      ? "修改此地址会影响 " + inheriting.map((family) => protocols[family]).join("、") + "。"
      : "启用接口后，可选择继承此地址或填写接口自己的地址。"}>
      <input data-field="upstream.default_base_url" type="url" placeholder="https://" value={value.default_base_url ?? ""} onChange={(event) =>
        onChange({ ...value, default_base_url: event.target.value })} />
    </Field>
    <UpstreamRuntimeFields value={value.runtime_settings ?? {}} policy={!!value.policy_id}
      onChange={(runtime_settings) => onChange({ ...value, runtime_settings })} />
    </>}
    {section !== "basics" &&
    <fieldset className="form-fieldset"><legend>原生接口</legend>
      {unused.length > 0 && <div className="form-actions">
        {adding ? <>
          <select aria-label="选择要添加的原生接口" value={choice} onChange={(event) => setFamilyToAdd(event.target.value as Protocol)}>
            {unused.map((family) => <option key={family} value={family}>{protocols[family]}</option>)}
          </select>
          <Button onClick={() => {
            update(choice, { base_url: value.default_base_url ? "" : null, endpoints: {} });
            setOpen(choice);
            setAdding(false);
          }}>添加接口</Button>
          <Button variant="quiet" onClick={() => setAdding(false)}>取消</Button>
        </> : <Button variant="outline" onClick={() => setAdding(true)}><Plus size={16} />添加原生接口</Button>}
      </div>}
      {unused.length === families.length && <p className="text-muted-foreground">暂无接口。可以在创建上游后补充连接。</p>}
      {families.map((family) => {
        const item = value.connections?.[family];
        if (!item) return null;
        const mode = item.base_url === "" ? "inherit" : "override";
        const endpointCount = Object.keys(item.endpoints ?? {}).length;
        const baseURL = effectiveBaseURL(value, family);
        return <ProtocolDetails key={family} name={protocols[family]} summary={endpointCount + " 个端点"} initialOpen={open === family}>
          <Field label="地址来源"><select value={mode} onChange={(event) => {
            const next = event.target.value;
            update(family, { ...item, base_url: next === "inherit" ? "" : baseURL || null });
          }}><option value="inherit">继承公共默认地址</option>
            <option value="override">覆盖接口地址</option></select></Field>
          {mode === "inherit" && <p className="text-sm text-muted-foreground">{baseURL || "请填写公共默认 Base URL。"}</p>}
          {mode === "override" && <Field label="接口 Base URL"><input data-field={"upstream.connections." + family + ".base_url"} type="url" placeholder="https://"
            value={item.base_url ?? ""} onChange={(event) => update(family, { ...item, base_url: event.target.value || null })} /></Field>}
          <div className="operation-fields">
            {Object.entries(endpointPaths[family]).map(([operation, standardPath]) => {
              const [version, name] = operation.split("/");
              const path = item.endpoints?.[operation];
              const saved = original.effective_connections?.[family];
              const savedURL = saved?.base_url === baseURL && original.connections?.[family]?.endpoints?.[operation] === path
                ? saved?.urls[operation] : undefined;
              return <EndpointPathField key={operation} label={operationNames[name] + " · " + version} value={path}
                field={"upstream.connections." + family + ".endpoints." + operation} baseURL={baseURL} standardPath={standardPath}
                savedURL={savedURL} onChange={(next) => {
                  const endpoints = { ...item.endpoints };
                  if (next === undefined) delete endpoints[operation];
                  else endpoints[operation] = next;
                  update(family, { ...item, endpoints });
                }} />;
            })}
          </div>
          {interfaceCredentials?.(family)}
          <div><Button variant="quiet" onClick={() => {
            update(family, undefined);
            setOpen(undefined);
          }}>移除接口</Button></div>
        </ProtocolDetails>;
      })}
    </fieldset>}
  </>;
}

function EndpointPathField({ label, field, value, onChange, baseURL, standardPath, savedURL }: EditorProps<string | undefined> & {
  label: string; field: string; baseURL: string; standardPath: string; savedURL?: string;
}) {
  const enabled = value !== undefined;
  const [previousPath, setPreviousPath] = useState(value ?? "");
  const resolved = value || standardPath;
  return <div className="operation-field">
    <Checkbox label={label} checked={enabled} onChange={(checked) => {
      if (!checked) setPreviousPath(value ?? "");
      onChange(checked ? previousPath : undefined);
    }} />
    <div className="grid min-w-0 gap-1">
      <input data-field={field} aria-label={label + "端点路径"} value={value ?? previousPath} disabled={!enabled}
        placeholder={standardPath} onChange={(event) => onChange(event.target.value)} />
      {enabled && baseURL && <p className="text-xs text-muted-foreground">
        出站地址 <code className="break-all">{savedURL ?? baseURL.replace(/\/$/, "") + "/" + resolved.replace(/^\//, "")}</code>
      </p>}
    </div>
  </div>;
}

function LimitInput({ label, value, onChange, max = 100000 }: EditorProps<number | undefined> & { label: string; max?: number }) {
  return <Field label={label} hint="留空或填 0 关闭。">
    <input type="number" min="0" max={max} value={value ?? ""} onChange={(event) =>
      onChange(event.target.value === "" ? undefined : event.target.valueAsNumber)} />
  </Field>;
}

function UpstreamRuntimeFields({ value, onChange, policy }: EditorProps<UpstreamRuntime> & { policy: boolean }) {
  return <fieldset className="form-fieldset"><legend>并发与冷却</legend>
    <div className="form-grid">
      <LimitInput label="并发上限" value={value.concurrency_limit} onChange={(concurrency_limit) => onChange({ ...value, concurrency_limit })} />
      <LimitInput label="冷却时长（毫秒）" max={86_400_000} value={value.cooldown_ms} onChange={(cooldown_ms) => onChange({ ...value, cooldown_ms })} />
    </div>
    <Field label="触发冷却的 HTTP 状态码" hint="填 400–599 内的状态码，使用空格分隔。">
      <IDInput value={(value.cooldown_statuses ?? []).map(String)} onChange={(codes) => onChange({
        ...value, cooldown_statuses: codes.map(Number),
      })} />
    </Field>
    <Checkbox label="传输失败时触发冷却" checked={!!value.cooldown_transport_failure}
      onChange={(cooldown_transport_failure) => onChange({ ...value, cooldown_transport_failure })} />
    {policy && <Checkbox label="启用此上游策略的恢复记忆" checked={!!value.recovery_memory}
      onChange={(recovery_memory) => onChange({ ...value, recovery_memory })} />}
  </fieldset>;
}

export function ResourcePicker({ path, label, value, onChange }: EditorProps<string> & { path: string; label: string }) {
  const resource = useQuery(listQuery<Item>(path));
  return <Field label={label} hint={resource.error?.message}>
    <select required value={value} onChange={(event) => onChange(event.target.value)} disabled={resource.isPending}>
      <option value="">{resource.isPending ? "正在读取" : "请选择"}</option>
      {value && !resource.data?.some((item) => item.id === value) && <option value={value}>#{value}</option>}
      {resource.data?.map((item) => <option key={item.id} value={item.id}>{nameOf(item)} · #{item.id}</option>)}
    </select>
  </Field>;
}

function PolicyPicker({ value, onChange }: EditorProps<string | null | undefined>) {
  const policies = useQuery(listQuery<Item>("/policies"));
  if (policies.isPending || (policies.isError && !value)) return null;
  return <Field label="挂接策略" hint={policies.error?.message}>
    <select value={value ?? ""} onChange={(event) => onChange(event.target.value || null)} disabled={policies.isError}>
      <option value="">不挂接</option>
      {value && !policies.data?.some((item) => item.id === value) && <option value={value}>#{value}</option>}
      {policies.data?.map((item) => <option key={item.id} value={item.id}>{nameOf(item)} · #{item.id}</option>)}
    </select>
  </Field>;
}

export function CredentialFields({ value, saved, onChange, hideUpstream = false, upstream, fixedUpstream, problem }: EditorProps<Credential> & {
  hideUpstream?: boolean; upstream?: Upstream; fixedUpstream?: string; saved?: Credential; problem?: { field?: string };
}) {
  const hash = useLocation({ select: (location) => location.hash });
  const upstreamQuery = useQuery({
    ...detailQuery<Upstream>("/upstreams/" + encodeURIComponent(value.upstream_id)),
    enabled: !upstream && !!value.upstream_id,
  });
  const connectionSource = upstream ?? upstreamQuery.data?.item;
  const available = families.filter((family) => connectionSource?.connections?.[family] || value.authentication?.[family] || value.model_access?.[family]);
  const [chosen, setChosen] = useState<Protocol>();
  const [dismissedProblem, setDismissedProblem] = useState<typeof problem>();
  const field = problem?.field;
  const requested = available.find((family) => field?.match(/^(authentication|model_access)\./) && field.split(".")[1] === family);
  const linked = available.find((family) => "interface-" + family === hash.replace(/^#/, ""));
  const selected = (problem !== dismissedProblem ? requested : undefined) ??
    (chosen && available.includes(chosen) ? chosen : linked ?? available[0]);
  const groupID = useId();
  const multiple = available.length > 1;
  const editor = useRef<HTMLDivElement>(null);
  const tabList = useRef<HTMLDivElement>(null);
  const interfacesHeading = useRef<HTMLHeadingElement>(null);
  const focusAfterRemoval = useRef(false);
  useEffect(() => {
    const scope = editor.current;
    if (!problem || problem === dismissedProblem || !scope || scope.closest("[hidden]")) return;
    const requestedField = problem.field;
    const control = requestedField ? Array.from(scope.querySelectorAll<HTMLElement>("[data-field]")).filter((element) =>
      !element.closest("[hidden]") && (requestedField === element.dataset.field || requestedField.startsWith(element.dataset.field + ".")),
    ).sort((left, right) => (right.dataset.field?.length ?? 0) - (left.dataset.field?.length ?? 0))[0] : undefined;
    const interfaceHeading = requested ? scope.querySelector<HTMLElement>("[data-interface]:not([hidden]) h3") : undefined;
    const error = scope.closest("[data-credential-container]")?.querySelector<HTMLElement>("[data-credential-error]");
    (control ?? interfaceHeading ?? error)?.focus();
  }, [problem, dismissedProblem, requested, selected]);

  useEffect(() => {
    if (!focusAfterRemoval.current) return;
    focusAfterRemoval.current = false;
    const target = tabList.current?.querySelector<HTMLElement>("[aria-selected=true]") ??
      editor.current?.querySelector<HTMLElement>("[data-interface]:not([hidden]) h3") ?? interfacesHeading.current;
    target?.focus();
  }, [selected]);

  function selectInterface(family: Protocol) {
    setChosen(family);
    setDismissedProblem(problem);
  }

  function handleTabKey(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    const first = 0;
    const last = available.length - 1;
    const next = event.key === "Home" ? first
      : event.key === "End" ? last
      : event.key === "ArrowRight" || event.key === "ArrowDown" ? (index + 1) % available.length
      : event.key === "ArrowLeft" || event.key === "ArrowUp" ? (index + last) % available.length
      : undefined;
    if (next === undefined) return;
    event.preventDefault();
    selectInterface(available[next]);
    tabList.current?.querySelectorAll<HTMLButtonElement>("[role=tab]")[next]?.focus();
  }

  return <div ref={editor} className="credential-fields">
    {!hideUpstream && !value.id && !fixedUpstream && <ResourcePicker path="/upstreams" label="所属上游"
      value={value.upstream_id} onChange={(upstream_id) => onChange({ ...value, upstream_id })} />}
    <div className="form-grid">
      <Field label="显示名称">
        <input data-field="display_name" value={value.display_name ?? ""} onChange={(event) => onChange({ ...value, display_name: event.target.value })} />
      </Field>
      <Field label="认证材料" hint={value.id ? "留空保留现有材料。各接口共用这份材料。" : "各接口共用这份材料。"}>
        <input data-field="material" type="password" autoComplete="new-password" value={value.material ?? ""} onChange={(event) => onChange({ ...value, material: event.target.value })} />
      </Field>
    </div>
    <details className="credential-advanced">
      <summary>凭据高级设置</summary>
      <div className="credential-fields">
        <Field label="标签" hint="每行输入一个标签，标签可以包含空格。">
          <StringRows value={value.labels ?? []} onChange={(labels) => onChange({ ...value, labels })} />
        </Field>
        {!hideUpstream && <PolicyPicker value={value.policy_id} onChange={(policy_id) => onChange({ ...value, policy_id })} />}
        <LimitInput label="凭据并发上限" value={value.concurrency_limit} onChange={(concurrency_limit) =>
          onChange({ ...value, concurrency_limit: concurrency_limit ?? 0 })} />
        {value.policy_id && <Checkbox label="启用此凭据策略的恢复记忆" checked={!!value.recovery_memory}
          onChange={(recovery_memory) => onChange({ ...value, recovery_memory })} />}
      </div>
    </details>
    <section className="credential-interfaces" aria-labelledby={groupID + "-heading"}>
      <h2 id={groupID + "-heading"} ref={interfacesHeading} tabIndex={-1} className="text-base font-semibold">接口配置</h2>
      {multiple && <div ref={tabList} className="credential-interface-tabs" role="tablist" aria-label="选择要编辑的接口">
        {available.map((family, index) => <button key={family} className="credential-interface-tab" type="button" role="tab"
          id={groupID + "-tab-" + family} aria-controls={groupID + "-panel-" + family}
          aria-selected={family === selected} tabIndex={family === selected ? 0 : -1}
          onClick={() => selectInterface(family)} onKeyDown={(event) => handleTabKey(event, index)}>
          <strong>{protocols[family]}</strong>
          <CredentialAuthenticationStatus authentication={value.authentication?.[family]} />
        </button>)}
      </div>}
      {connectionSource && !available.length && <p className="text-muted-foreground">添加原生接口后可配置认证方式与模型名单。</p>}
      {available.map((family) => {
        const auth = value.authentication?.[family];
        const access = value.model_access?.[family];
        const connected = !!connectionSource?.connections?.[family];
        function updateAuth(authentication: Authentication | undefined) {
          if (!authentication && !connected && !access) focusAfterRemoval.current = true;
          onChange({ ...value,
            authentication: property(value.authentication ?? {}, family, authentication),
            model_access: authentication && authentication.mode !== auth?.mode && !access
              ? property(value.model_access ?? {}, family, { mode: "discovery", models: [] })
              : value.model_access,
          });
        }
        function updateAccess(modelAccess: ModelAccess | undefined) {
          onChange({ ...value, model_access: property(value.model_access ?? {}, family, modelAccess) });
        }
        return <div key={family} className="credential-interface" data-interface={family} hidden={family !== selected}
          role={multiple ? "tabpanel" : undefined} id={groupID + "-panel-" + family}
          aria-labelledby={multiple ? groupID + "-tab-" + family : undefined}>
          <div className="credential-interface-heading">
            <h3 tabIndex={-1}>{protocols[family]}</h3>
            {multiple ? <span className="text-sm text-muted-foreground">正在编辑</span> : <CredentialAuthenticationStatus authentication={auth} />}
          </div>
          {!connected && connectionSource && <p className="text-sm text-muted-foreground">上游尚未配置此接口。</p>}
          <CredentialInterfaceAuthentication family={family} authentication={auth} hasModels={!!access} onChange={updateAuth} />
          {auth && access && <CredentialCatalogFields key={value.upstream_id} id={value.id} family={family} access={access} onChange={updateAccess}
            savedAccess={saved?.model_access?.[family]} problem={problem}
            authentication={auth} material={value.material} baseURL={connectionSource ? effectiveBaseURL(connectionSource, family) : ""} />}
          {family === "responses" && access && <Field label="Responses 续接共享作用域"
            hint="同一上游中，设置相同作用域的有效凭据可以按当前准入续接。留空时按单个凭据隔离。">
            <input value={access.response_scope ?? ""} onChange={(event) => updateAccess({ ...access, response_scope: event.target.value || undefined })} />
          </Field>}
        </div>;
      })}
    </section>
  </div>;
}

function CredentialAuthenticationStatus({ authentication }: { authentication?: Authentication }) {
  const state = authenticationState(authentication);
  return <span className="credential-auth-status" data-auth-state={state}>{authenticationLabels[state]}</span>;
}

function CredentialInterfaceAuthentication({ family, authentication, hasModels, onChange }: {
  family: Protocol; authentication?: Authentication; hasModels: boolean; onChange: (authentication: Authentication | undefined) => void;
}) {
  const [phase, setPhase] = useState<"closed" | "configure" | "clear">("closed");
  const focusRequested = useRef(false);
  const focusTarget = useRef<HTMLButtonElement>(null);
  const modeSelect = useRef<HTMLSelectElement>(null);
  const confirmID = useId();
  const field = "authentication." + family;

  useEffect(() => {
    if (!focusRequested.current) return;
    focusRequested.current = false;
    (phase === "configure" ? modeSelect.current : focusTarget.current)?.focus();
  }, [phase]);

  function openPhase(next: typeof phase) {
    focusRequested.current = true;
    setPhase(next);
  }

  if (!authentication && phase !== "configure") return <div className="credential-auth-empty">
    <p className="text-sm text-muted-foreground">{hasModels ? "模型设置已保留。配置认证后可继续编辑。" : "配置认证后可编辑模型名单。"}</p>
    <Button ref={focusTarget} variant="outline" onClick={() => openPhase("configure")}>配置认证</Button>
  </div>;

  return <div className="credential-auth-fields">
    <div className="credential-auth-row">
      <Field label="认证方式">
        <select ref={modeSelect} data-field={field} value={authentication?.mode ?? ""} onChange={(event) => {
          const mode = event.target.value as Authentication["mode"];
          onChange({ mode });
          setPhase("closed");
        }}>
          {!authentication && <option value="" disabled>选择认证方式</option>}
          <option value="bearer">Bearer</option>
          <option value="header">自定义 Header</option>
        </select>
      </Field>
      {authentication
        ? <Button ref={phase === "closed" ? focusTarget : undefined} variant="quiet" aria-expanded={phase === "clear"}
          aria-controls={phase === "clear" ? confirmID : undefined} onClick={() => openPhase(phase === "clear" ? "closed" : "clear")}>清除认证</Button>
        : <Button variant="quiet" onClick={() => openPhase("closed")}>取消</Button>}
    </div>
    {authentication?.mode === "header" && <div className="form-grid">
      <Field label="Header 名称"><input data-field={field + ".header_name"} value={authentication.header_name ?? ""}
        onChange={(event) => onChange({ ...authentication, header_name: event.target.value })} /></Field>
      <Field label="材料前缀"><input data-field={field + ".prefix"} value={authentication.prefix ?? ""}
        onChange={(event) => onChange({ ...authentication, prefix: event.target.value })} /></Field>
    </div>}
    {phase === "clear" && <div id={confirmID} className="credential-auth-confirm">
      <p id={confirmID + "-hint"}>保存后，此凭据将停止用于此接口。模型设置会保留。</p>
      <div className="form-actions">
        <Button ref={focusTarget} variant="outline" onClick={() => openPhase("closed")}>取消</Button>
        <Button variant="danger" aria-describedby={confirmID + "-hint"} onClick={() => {
          onChange(undefined);
          openPhase("closed");
        }}>确认清除认证</Button>
      </div>
    </div>}
  </div>;
}

function ConditionFields({ value, onChange, dimension }: EditorProps<Condition> & { dimension: Dimension }) {
  return <div className="form-grid">
    <Field label="对象范围"><select value={value.object_mode} onChange={(event) => onChange({
      ...value, object_mode: event.target.value as Condition["object_mode"], object_ids: [],
    })}>
      <option value="none">不指定对象</option><option value="ids">按对象编号</option>
      {dimension === "credential" && <option value="by_upstream">按所属上游编号</option>}
    </select></Field>
    {value.object_mode !== "none" && <Field label={value.object_mode === "by_upstream" ? "所属上游编号" : "对象编号"} hint="用空格分隔编号。">
      <IDInput key={value.object_mode} value={value.object_ids ?? []} onChange={(object_ids) => onChange({ ...value, object_ids })} />
    </Field>}
    <Field label="标签匹配"><select value={value.labels?.mode ?? ""} onChange={(event) => {
      const mode = event.target.value as Labels["mode"] | "";
      onChange({ ...value, labels: mode ? { mode, values: value.labels?.values ?? [] } : null });
    }}><option value="">不指定标签</option><option value="all">匹配全部</option><option value="any">匹配任一</option></select></Field>
    {value.labels && <Field label="标签" hint="每行输入一个标签，标签可以包含空格。">
      <StringRows value={value.labels.values ?? []} onChange={(values) => onChange({ ...value, labels: { mode: value.labels!.mode, values } })} />
    </Field>}
  </div>;
}

export function ProfileFields({ value, onChange }: EditorProps<Profile>) {
  function update(dimension: Dimension, selection: Selection) {
    onChange({ ...value, target_selection: property(value.target_selection, dimension, selection) });
  }
  return <>
    <Identity value={value} onChange={(item) => onChange({ ...value, ...item })} />
    <PolicyPicker value={value.policy_id} onChange={(policy_id) => onChange({ ...value, policy_id })} />
    <Checkbox label="允许未登记 model 原生直通" checked={value.allow_native_passthrough} onChange={(allow_native_passthrough) => onChange({ ...value, allow_native_passthrough })} />
    <fieldset className="form-fieldset"><legend>候选范围</legend>
      {dimensionKeys.map((dimension) => {
        const selection = value.target_selection[dimension];
        return <ProtocolDetails key={dimension} name={dimensions[dimension]} summary={selection.allow_mode === "all" ? "全部允许" : "按条件允许"}>
          <Field label="允许范围"><select value={selection.allow_mode} onChange={(event) => update(dimension, { ...selection, allow_mode: event.target.value as Selection["allow_mode"] })}>
            <option value="matching">仅匹配允许条件</option><option value="all">允许全部</option>
          </select></Field>
          {effectKeys.map((effect) => <div key={effect} className="condition-list">
            <h3>{effects[effect]}</h3>
            {(selection[effect] ?? []).map((condition, index, conditions) => <div className="condition" key={condition.id ?? index}>
              <ConditionFields dimension={dimension} value={condition} onChange={(next) => update(dimension, property(selection, effect,
                conditions.map((item, position) => index === position ? next : item)))} />
              <div className="form-actions"><Button variant="quiet" onClick={() => update(dimension, property(selection, effect,
                conditions.filter((_, position) => position !== index)))}><Minus size={14} />移除条件</Button></div>
            </div>)}
            <Button variant="outline" onClick={() => update(dimension, property(selection, effect, [
              ...(selection[effect] ?? []), { object_mode: "none", object_ids: [], labels: null },
            ]))}><Plus size={14} />添加{effects[effect]}</Button>
          </div>)}
        </ProtocolDetails>;
      })}
    </fieldset>
    <RoutingFields value={value.routing ?? {}} policy={!!value.policy_id} onChange={(routing) => onChange({ ...value, routing })} />
  </>;
}

function RoutingFields({ value, onChange, policy }: EditorProps<Routing> & { policy: boolean }) {
  return <fieldset className="form-fieldset"><legend>选择与请求处理</legend>
    <Field label="多候选选择"><select value={value.selection ?? ""} onChange={(event) =>
      onChange({ ...value, selection: (event.target.value || undefined) as Routing["selection"] })}>
      <option value="">未声明</option><option value="weighted">分层加权随机</option><option value="priority">整数优先级主备</option>
    </select></Field>
    <div className="form-grid">
      <IDValues label="上游权重" min={1} values={value.upstream_weights} onChange={(upstream_weights) => onChange({ ...value, upstream_weights })} />
      <IDValues label="凭据权重" min={1} values={value.credential_weights} onChange={(credential_weights) => onChange({ ...value, credential_weights })} />
      {value.selection === "priority" && <IDValues label="上游优先级" min={0} values={value.upstream_priorities}
        onChange={(upstream_priorities) => onChange({ ...value, upstream_priorities })} />}
    </div>
    <Checkbox label="启用客户会话软粘性" checked={!!value.soft_affinity} onChange={(soft_affinity) => onChange({ ...value, soft_affinity })} />
    <SessionSources value={value.session_sources ?? []} onChange={(session_sources) => onChange({ ...value, session_sources })} />
    {!value.session_sources?.length && <Field label="客户会话 Header" hint="仅在没有以上有序来源时使用。">
      <input value={value.session_header ?? ""} onChange={(event) => onChange({ ...value, session_header: event.target.value || undefined })} />
    </Field>}
    <Checkbox label="启用 Responses 引用严格续接" checked={!!value.track_responses} onChange={(track_responses) => onChange({ ...value, track_responses })} />
    <Checkbox label="允许不依赖 model 的分支" checked={!!value.allow_model_independent} onChange={(allow_model_independent) => onChange({ ...value, allow_model_independent })} />
    {policy && <Checkbox label="启用此入口策略的恢复记忆" checked={!!value.recovery_memory}
      onChange={(recovery_memory) => onChange({ ...value, recovery_memory })} />}
    <Checkbox label="保存本配置的有界策略诊断文本" checked={!!value.save_policy_error_text}
      onChange={(save_policy_error_text) => onChange({ ...value, save_policy_error_text })} />
    <Checkbox label="允许后续尝试" checked={!!value.allow_retries} onChange={(allow_retries) => onChange({ ...value, allow_retries })} />
    {value.allow_retries && <>
      <Field label="尝试次数上限" hint="包含首次尝试，范围 1–32，留空使用 3 次。">
        <input type="number" min={1} max={32} step={1} placeholder="3" value={value.max_attempts ?? ""}
          onChange={(event) => onChange({ ...value, max_attempts: event.target.value === "" ? undefined : event.target.valueAsNumber })} />
      </Field>
      <Checkbox label="允许策略在上游可能已收到请求时再次发送" checked={!!value.allow_possible_duplicate}
        onChange={(allow_possible_duplicate) => onChange({ ...value, allow_possible_duplicate })} />
      <Checkbox label="允许请求正文未经修复时重发" checked={!!value.allow_unchanged_replay}
        onChange={(allow_unchanged_replay) => onChange({ ...value, allow_unchanged_replay })} />
      <Field label="触发故障转移的 HTTP 状态码" hint="填 400–599 内的状态码，使用空格分隔。">
        <IDInput value={(value.failover_statuses ?? []).map(String)} onChange={(codes) => onChange({ ...value, failover_statuses: codes.map(Number) })} />
      </Field>
      <Checkbox label="所有传输失败均触发故障转移" checked={!!value.failover_transport_failure}
        onChange={(failover_transport_failure) => onChange({ ...value, failover_transport_failure })} />
      {!value.failover_transport_failure && <TransportFailureFields label="触发故障转移的传输失败"
        value={value.failover_transport_errors ?? []} onChange={(failover_transport_errors) => onChange({ ...value, failover_transport_errors })} />}
      <Field label="允许重发的 HTTP 状态码" hint="上游已响应。仅对同时配置为故障转移触发条件的状态码生效。">
        <IDInput value={(value.failover_duplicate_statuses ?? []).map(String)} onChange={(codes) => onChange({ ...value, failover_duplicate_statuses: codes.map(Number) })} />
      </Field>
      <TransportFailureFields label="可能已发送时允许重发的传输失败"
        value={value.failover_duplicate_transport_errors ?? []}
        onChange={(failover_duplicate_transport_errors) => onChange({ ...value, failover_duplicate_transport_errors })} />
    </>}
  </fieldset>;
}

function TransportFailureFields({ label, value, onChange }: EditorProps<TransportFailure[]> & { label: string }) {
  return <fieldset className="form-fieldset"><legend>{label}</legend>
    <div className="form-grid">
      {(Object.keys(transportFailures) as TransportFailure[]).map((kind) =>
        <Checkbox key={kind} label={transportFailures[kind]} checked={value.includes(kind)}
          onChange={(checked) => onChange(checked ? [...value, kind] : value.filter((item) => item !== kind))} />)}
    </div>
  </fieldset>;
}

function SessionSources({ value, onChange }: EditorProps<SessionSource[]>) {
  function edit(index: number, next: SessionSource) {
    onChange(value.map((source, position) => position === index ? next : source));
  }
  function move(index: number, next: number) {
    const ordered = [...value];
    [ordered[index], ordered[next]] = [ordered[next], ordered[index]];
    onChange(ordered);
  }
  return <ProtocolDetails name="客户会话来源" summary={value.length ? value.length + " 项" : "未配置"}>
    <p className="text-muted-foreground">按顺序读取。来源缺失时尝试下一项。等价组让同一会话值在组内共用作用域。</p>
    {value.map((source, index) => <div className="condition" key={index}>
      <div className="form-grid">
        <Field label="稳定来源标识"><input required value={source.id} pattern="[A-Za-z0-9_.-]+" maxLength={100}
          onChange={(event) => edit(index, { ...source, id: event.target.value })} /></Field>
        <Field label="来源类型"><select value={source.kind} onChange={(event) => edit(index, { ...source, kind: event.target.value as SessionSource["kind"] })}>
          <option value="header">Header</option><option value="query">Query</option><option value="json">JSON 字段</option>
        </select></Field>
        <Field label={source.kind === "json" ? "JSON 对象路径" : "参数名称"}>
          <input required value={source.name} placeholder={source.kind === "json" ? "metadata.session" : undefined}
            onChange={(event) => edit(index, { ...source, name: event.target.value })} /></Field>
        <Field label="等价组" hint="留空时此来源独立。"><input value={source.group ?? ""} pattern="[A-Za-z0-9_.-]+" maxLength={100}
          onChange={(event) => edit(index, { ...source, group: event.target.value || undefined })} /></Field>
      </div>
      <div className="form-actions">
        <Button variant="quiet" disabled={index === 0} onClick={() => move(index, index - 1)}><ArrowUp size={15} />上移来源</Button>
        <Button variant="quiet" disabled={index + 1 === value.length} onClick={() => move(index, index + 1)}><ArrowDown size={15} />下移来源</Button>
        <Button variant="quiet" onClick={() => onChange(value.filter((_, position) => position !== index))}><Minus size={15} />移除来源</Button>
      </div>
    </div>)}
    <div><Button variant="outline" disabled={value.length >= 16} onClick={() => onChange([...value, { id: "", kind: "header", name: "" }])}>
      <Plus size={15} />添加来源</Button></div>
  </ProtocolDetails>;
}

function IDValues({ label, min, values, onChange }: { label: string; min: number; values?: Record<string, number>; onChange: (value: Record<string, number>) => void }) {
  const input = (current?: Record<string, number>) =>
    Object.entries(current ?? {}).map(([id, number]) => id + "=" + number).join("\n");
  const [text, setText] = useState(() => input(values));
  return <Field label={label} hint={"每行填一个“编号=数值”，数值至少为 " + min + "。"}>
    <textarea rows={3} value={text} onChange={(event) => {
      const next = event.target.value;
      setText(next);
      const numberByID: Record<string, number> = {};
      for (const row of lines(next)) {
        const match = /^([1-9]\d*)=(\d+)$/.exec(row.trim());
        if (!match || Number(match[2]) < min || !Number.isSafeInteger(Number(match[2])) || Object.hasOwn(numberByID, match[1])) {
          event.target.setCustomValidity("请使用唯一的对象编号和有效数值。");
          return;
        }
        numberByID[match[1]] = Number(match[2]);
      }
      event.target.setCustomValidity("");
      onChange(numberByID);
    }} />
  </Field>;
}

export function GatewayKeyFields({ value, onChange }: EditorProps<GatewayKey>) {
  return <>
    <Identity value={value} onChange={(item) => onChange({ ...value, ...item })} />
    <ResourcePicker path="/request-profiles" label="请求配置" value={value.request_profile_id} onChange={(request_profile_id) => onChange({ ...value, request_profile_id })} />
  </>;
}
