import { useQuery } from "@tanstack/react-query";
import { useLocation } from "@tanstack/react-router";
import { ArrowDown, ArrowUp, Minus, Plus, X } from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { change, detailQuery, listQuery, type Marks } from "./api";
import { Badge, Button, Checkbox, Confirm, Field, IdPill, StringRows } from "./ui";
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
type UpstreamRuntime = { concurrency_limit?: number; weight?: number; priority?: number; cooldown_ms?: number; cooldown_statuses?: number[]; cooldown_transport_failure?: boolean; recovery_memory?: boolean };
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
  weight?: number;
  priority?: number;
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
  connect: "连接建立失败",
  write: "请求发送失败",
  timeout: "响应等待超时",
  response: "读取响应失败",
  other: "其他传输错误",
} as const;
type TransportFailure = keyof typeof transportFailures;
type Routing = {
  selection?: "weighted" | "priority";
  upstream_weights?: Record<string, number>;
  upstream_priorities?: Record<string, number>;
  credential_weights?: Record<string, number>;
  credential_priorities?: Record<string, number>;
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
  failover_statuses?: number[];
  failover_transport_failure?: boolean;
  failover_transport_errors?: TransportFailure[];
  failover_duplicate_transport_errors?: TransportFailure[];
  same_target_retry?: boolean;
  retry_order?: "failover_first" | "same_target_first";
  same_target_max_attempts?: number;
  same_target_retry_delay_ms?: number;
  sse_keepalive_interval_sec?: number;
  sse_keepalive_precommit?: boolean;
  sse_keepalive_precommit_delay_sec?: number;
  stream_first_byte_timeout_sec?: number;
  stream_idle_timeout_sec?: number;
  non_stream_timeout_sec?: number;
};
type SessionSource = { id: string; kind: "header" | "query" | "json"; name: string; group?: string };
export type Profile = Item & PolicyLink & {
  target_selection: Record<Dimension, Selection>;
  allow_native_passthrough: boolean;
  routing?: Routing;
};
export type GatewayKey = ConfigItem & { request_profile_id: string };

export const dimensions = { upstream: "上游接入", credential: "上游凭据" } as const;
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
    weight: value.weight,
    priority: value.priority,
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
    ...compare(original, edited, ["display_name", "labels", "policy_id", "concurrency_limit", "weight", "priority", "recovery_memory"], marks),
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

function routingPayload(routing?: Routing): Routing | undefined {
  if (!routing) return routing;
  let next: Routing = routing;
  if (!next.same_target_retry) {
    const {
      retry_order: _retryOrder,
      same_target_max_attempts: _sameTargetMaxAttempts,
      same_target_retry_delay_ms: _sameTargetRetryDelayMs,
      ...rest
    } = next;
    next = rest;
  }
  if (!next.sse_keepalive_interval_sec || next.sse_keepalive_interval_sec <= 0) {
    const {
      sse_keepalive_precommit: _precommit,
      sse_keepalive_precommit_delay_sec: _precommitDelay,
      ...rest
    } = next;
    next = rest;
  } else if (!next.sse_keepalive_precommit) {
    const { sse_keepalive_precommit_delay_sec: _precommitDelay, ...rest } = next;
    next = rest;
  }
  return next;
}

export function profilePayload(value: Profile) {
  return {
    display_name: value.display_name,
    target_selection: value.target_selection,
    allow_native_passthrough: value.allow_native_passthrough,
    policy_id: value.policy_id ?? undefined,
    routing: routingPayload(value.routing),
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
  const routingChange = change(routingPayload(original.routing), routingPayload(edited.routing), marks.routing);
  return {
    ...compare(original, edited, ["display_name", "allow_native_passthrough", "policy_id"], marks),
    ...(routingChange ? { routing: routingChange } : {}),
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
    <Field label="显示名称">
      <input data-field="display_name" placeholder="可选，便于在列表与关联处识别" value={value.display_name ?? ""}
        onChange={(event) => onChange({ ...value, display_name: event.target.value })} />
    </Field>
    {showLabels && <Field label="标签" hint="每行输入一个标签，标签内部可以包含空格。">
      <StringRows value={value.labels ?? []} onChange={(labels) => onChange({ ...value, labels })} />
    </Field>}
  </div>;
}

const commonHttpStatusNotes: Record<number, string> = {
  408: "Timeout",
  409: "Conflict",
  429: "Rate Limit",
  500: "Server Error",
  502: "Bad Gateway",
  503: "Unavailable",
  504: "Gateway Timeout",
};
const presetStatusCodes = [429, 500, 502, 503, 504];

/**
 * Structured HTTP Status Code Tag Pills Input (Fixes Bug B1: no more "429 NaN" corruption!).
 */
function StatusCodeTagsInput({ label, hint, value, onChange }: {
  label: string;
  hint?: string;
  value?: number[];
  onChange: (codes: number[] | undefined) => void;
}) {
  const codes = value ?? [];
  const [draftText, setDraftText] = useState("");
  const [invalidMsg, setInvalidMsg] = useState<string>();
  const inputRef = useRef<HTMLInputElement>(null);

  function setInputValidity(msg?: string) {
    setInvalidMsg(msg);
    inputRef.current?.setCustomValidity(msg ?? "");
  }

  function commitTokens(raw: string, keepTrailingPartial = false) {
    const trimmed = raw.trim();
    if (!trimmed) {
      setDraftText("");
      setInputValidity(undefined);
      return;
    }
    const parts = raw.split(/[\s,，;；]+/u);
    const trailing = keepTrailingPartial && !/[\s,，;；]$/u.test(raw) ? parts.pop() ?? "" : "";
    const toProcess = parts.filter(Boolean);
    if (!toProcess.length) {
      setDraftText(trailing);
      if (!trailing) setInputValidity(undefined);
      return;
    }

    const next = [...codes];
    const invalidTokens: string[] = [];
    for (const token of toProcess) {
      if (/^\d{3}$/.test(token)) {
        const num = Number(token);
        if (num >= 400 && num <= 599) {
          if (!next.includes(num)) next.push(num);
          continue;
        }
      }
      invalidTokens.push(token);
    }

    if (next.length !== codes.length) {
      onChange(next.length ? next : undefined);
    }

    const leftover = [...invalidTokens, ...(trailing ? [trailing] : [])].join(" ");
    setDraftText(leftover);
    if (invalidTokens.length > 0) {
      setInputValidity(`"${invalidTokens[0]}" 不是有效的 400–599 HTTP 错误状态码。`);
    } else {
      setInputValidity(undefined);
    }
  }

  function removeCode(target: number) {
    const next = codes.filter((code) => code !== target);
    onChange(next.length ? next : undefined);
  }

  function addPreset(code: number) {
    if (codes.includes(code)) return;
    onChange([...codes, code]);
  }

  const availablePresets = presetStatusCodes.filter((code) => !codes.includes(code));

  return <Field label={label} hint={hint} error={invalidMsg}>
    <div
      className="tag-pills-box"
      onClick={(event) => {
        if (event.target === event.currentTarget) inputRef.current?.focus();
      }}
    >
      {codes.map((code) => (
        <span key={code} className="badge badge-warn mono-num">
          <span>{code}{commonHttpStatusNotes[code] ? " " + commonHttpStatusNotes[code] : ""}</span>
          <button
            type="button"
            aria-label={"移除状态码 " + code}
            className="ml-0.5 inline-grid size-4 place-items-center rounded-full hover:bg-black/10"
            onClick={() => removeCode(code)}
          >
            <X size={11} />
          </button>
        </span>
      ))}
      <input
        ref={inputRef}
        type="text"
        inputMode="numeric"
        data-tag-input="true"
        className="tag-pills-input"
        aria-invalid={!!invalidMsg || undefined}
        placeholder={codes.length === 0 ? "输入 400–599 状态码后按回车或空格…" : "继续添加…"}
        value={draftText}
        onChange={(event) => {
          const raw = event.target.value;
          if (/[\s,，;；]/u.test(raw)) {
            commitTokens(raw, true);
          } else {
            setDraftText(raw);
            if (!raw.trim()) {
              setInputValidity(undefined);
            } else if (!/^\d{1,3}$/.test(raw.trim()) || (raw.trim().length === 3 && (Number(raw.trim()) < 400 || Number(raw.trim()) > 599))) {
              setInputValidity("请输入 400–599 范围内的三位整数 HTTP 状态码。");
            } else if (raw.trim().length < 3) {
              inputRef.current?.setCustomValidity("状态码尚未输入完整（需 400–599 三位数字），请按回车确认或清空。");
              setInvalidMsg(undefined);
            } else {
              setInputValidity(undefined);
            }
          }
        }}
        onKeyDownCapture={(event) => {
          if (event.key === "Enter" && !event.nativeEvent.isComposing) {
            event.preventDefault();
            event.stopPropagation();
            if (draftText.trim()) commitTokens(draftText, false);
          }
        }}
        onKeyDown={(event) => {
          if (event.key === "," && !event.nativeEvent.isComposing && draftText.trim()) {
            event.preventDefault();
            commitTokens(draftText, false);
          } else if (event.key === "Backspace" && draftText === "" && codes.length > 0) {
            removeCode(codes[codes.length - 1]);
          }
        }}
        onBlur={() => {
          if (draftText.trim()) commitTokens(draftText, false);
        }}
      />
    </div>
    {availablePresets.length > 0 && (
      <div className="flex flex-wrap items-center gap-1.5 pt-0.5 text-xs text-muted-foreground">
        <span>快捷填入：</span>
        {availablePresets.map((code) => (
          <button
            key={code}
            type="button"
            className="mono-num rounded-md border border-border bg-card px-1.5 py-0.5 text-[11.5px] hover:bg-muted"
            onClick={() => addPreset(code)}
          >
            +{code}
          </button>
        ))}
      </div>
    )}
  </Field>;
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
      <input data-field="upstream.default_base_url" type="url" placeholder="https://api.example.com" value={value.default_base_url ?? ""} onChange={(event) =>
        onChange({ ...value, default_base_url: event.target.value })} />
    </Field>
    <UpstreamRuntimeFields value={value.runtime_settings ?? {}} policy={!!value.policy_id}
      onChange={(runtime_settings) => onChange({ ...value, runtime_settings })} />
    </>}
    {section !== "basics" &&
    <fieldset className="form-fieldset"><legend>原生协议接口</legend>
      {unused.length > 0 && <div className="form-actions">
        {adding ? <>
          <select aria-label="选择要添加的原生接口" className="max-w-60" value={choice} onChange={(event) => setFamilyToAdd(event.target.value as Protocol)}>
            {unused.map((family) => <option key={family} value={family}>{protocols[family]}</option>)}
          </select>
          <Button onClick={() => {
            update(choice, { base_url: value.default_base_url ? "" : null, endpoints: {} });
            setOpen(choice);
            setAdding(false);
          }}>确认添加</Button>
          <Button variant="quiet" onClick={() => setAdding(false)}>取消</Button>
        </> : <Button variant="outline" onClick={() => setAdding(true)}><Plus size={15} />添加原生接口</Button>}
      </div>}
      {unused.length === families.length && <p className="text-xs text-muted-foreground">当前尚未启用任何原生接口；也可先创建上游后补充连接。</p>}
      {families.map((family) => {
        const item = value.connections?.[family];
        if (!item) return null;
        const mode = item.base_url === "" ? "inherit" : "override";
        const endpointCount = Object.keys(item.endpoints ?? {}).length;
        const baseURL = effectiveBaseURL(value, family);
        const hasConfiguredDetails = endpointCount > 0 || !!item.base_url;
        return <ProtocolDetails key={family} name={protocols[family]} summary={endpointCount + " 个操作端点"} initialOpen={open === family}>
          <Field label="地址来源">
            <select className="max-w-xs" value={mode} onChange={(event) => {
              const next = event.target.value;
              update(family, { ...item, base_url: next === "inherit" ? "" : baseURL || null });
            }}>
              <option value="inherit">继承公共默认地址</option>
              <option value="override">单独覆盖此接口地址</option>
            </select>
          </Field>
          {mode === "inherit" && <p className="font-mono text-xs text-muted-foreground">{baseURL ? "继承自：" + baseURL : "请先在基本信息填写公共默认 Base URL。"}</p>}
          {mode === "override" && <Field label="接口覆盖 Base URL"><input data-field={"upstream.connections." + family + ".base_url"} type="url" placeholder="https://"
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
          <div>
            {hasConfiguredDetails ? (
              <Confirm
                dangerous={false}
                label="移除此接口"
                title={"移除 " + protocols[family] + " 接口配置"}
                description="将从当前上游草稿中移除该接口的地址与已选操作端点（保存上游后正式生效）。"
                onConfirm={() => { update(family, undefined); setOpen(undefined); }}
              />
            ) : (
              <Button variant="quiet" onClick={() => { update(family, undefined); setOpen(undefined); }}>移除此接口</Button>
            )}
          </div>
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
      <input data-field={field} aria-label={label + "端点路径"} className="font-mono" value={value ?? previousPath} disabled={!enabled}
        placeholder={standardPath} onChange={(event) => onChange(event.target.value)} />
      {enabled && baseURL && <p className="text-xs text-muted-foreground">
        出站地址 <code className="break-all">{savedURL ?? baseURL.replace(/\/$/, "") + "/" + resolved.replace(/^\//, "")}</code>
      </p>}
    </div>
  </div>;
}

function LimitInput({ label, value, onChange, max = 100000, hint = "留空或填 0 关闭此限制。", placeholder }: EditorProps<number | undefined> & { label: string; max?: number; hint?: string; placeholder?: string }) {
  return <Field label={label} hint={hint}>
    <input type="number" min="0" max={max} step="1" placeholder={placeholder} className="mono-num" value={value ?? ""} onChange={(event) =>
      onChange(event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber)} />
  </Field>;
}

function UpstreamRuntimeFields({ value, onChange, policy }: EditorProps<UpstreamRuntime> & { policy: boolean }) {
  return <fieldset className="form-fieldset"><legend>调度权重、并发限制与故障冷却</legend>
    <div className="form-grid">
      <LimitInput label="默认权重" max={1_000_000} placeholder="1" hint="全局默认分流权重（1–1,000,000）；留空或填 0 按 1 处理，可在请求配置中按需覆盖。"
        value={value.weight} onChange={(weight) => onChange({ ...value, weight })} />
      <LimitInput label="默认优先级" max={1_000_000_000} placeholder="0" hint="整数优先级主备层级（非负整数，数值越大越优先）；留空默认 0，可在请求配置中按需覆盖。"
        value={value.priority} onChange={(priority) => onChange({ ...value, priority })} />
    </div>
    <div className="form-grid">
      <LimitInput label="并发在途请求上限" value={value.concurrency_limit} onChange={(concurrency_limit) => onChange({ ...value, concurrency_limit })} />
      <LimitInput label="冷却持续时长（毫秒）" max={86_400_000} value={value.cooldown_ms} onChange={(cooldown_ms) => onChange({ ...value, cooldown_ms })} />
    </div>
    <StatusCodeTagsInput
      label="触发冷却的 HTTP 状态码"
      hint="输入 400–599 状态码按回车或空格生成胶囊；命中后将在冷却时长内暂停优先选用该上游。"
      value={value.cooldown_statuses}
      onChange={(cooldown_statuses) => onChange({ ...value, cooldown_statuses })}
    />
    <Checkbox label="网络传输失败时也触发冷却" checked={!!value.cooldown_transport_failure}
      onChange={(cooldown_transport_failure) => onChange({ ...value, cooldown_transport_failure })} />
    {policy && <Checkbox label="启用此上游挂接策略的恢复记忆" checked={!!value.recovery_memory}
      onChange={(recovery_memory) => onChange({ ...value, recovery_memory })} />}
  </fieldset>;
}

export function ResourcePicker({ path, label, value, onChange }: EditorProps<string> & { path: string; label: string }) {
  const resource = useQuery(listQuery<Item>(path));
  return <Field label={label} hint={resource.error?.message}>
    <select required value={value} onChange={(event) => onChange(event.target.value)} disabled={resource.isPending}>
      <option value="">{resource.isPending ? "正在读取…" : "请选择…"}</option>
      {value && !resource.data?.some((item) => item.id === value) && <option value={value}>#{value}</option>}
      {resource.data?.map((item) => <option key={item.id} value={item.id}>{nameOf(item)} · #{item.id}</option>)}
    </select>
  </Field>;
}

function PolicyPicker({ value, onChange }: EditorProps<string | null | undefined>) {
  const policies = useQuery(listQuery<Item>("/policies"));
  if (policies.isPending || (policies.isError && !value)) return null;
  return <Field label="挂接 Starlark 策略" hint={policies.error?.message}>
    <select value={value ?? ""} onChange={(event) => onChange(event.target.value || null)} disabled={policies.isError}>
      <option value="">不挂接策略</option>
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
    {!hideUpstream && !value.id && !fixedUpstream && <ResourcePicker path="/upstreams" label="所属上游接入"
      value={value.upstream_id} onChange={(upstream_id) => onChange({ ...value, upstream_id })} />}
    <div className="form-grid">
      <Field label="凭据显示名称">
        <input data-field="display_name" placeholder="例如 axonhub-main" value={value.display_name ?? ""} onChange={(event) => onChange({ ...value, display_name: event.target.value })} />
      </Field>
      <Field label="认证密钥材料" hint={value.id ? "留空则保留已保存的密钥不变；各接口共用此材料。" : "必填；当前凭据下各原生接口共用此密钥材料。"}>
        <input data-field="material" type="password" autoComplete="new-password" placeholder={value.id ? "留空保持现有密钥" : "输入上游 API Key / Token"}
          value={value.material ?? ""} onChange={(event) => onChange({ ...value, material: event.target.value })} />
      </Field>
    </div>
    <details className="credential-advanced">
      <summary>凭据标签、调度权重、并发与策略高级设置</summary>
      <div className="credential-fields">
        <div className="form-grid">
          <LimitInput label="默认权重" max={1_000_000} placeholder="1" hint="全局默认分流权重（1–1,000,000）；留空或填 0 按 1 处理，可在请求配置中按需覆盖。"
            value={value.weight} onChange={(weight) => onChange({ ...value, weight: weight ?? 0 })} />
          <LimitInput label="默认优先级" max={1_000_000_000} placeholder="0" hint="同上游内凭据优先级（非负整数，数值越大越优先）；留空默认 0，可在请求配置中按需覆盖。"
            value={value.priority} onChange={(priority) => onChange({ ...value, priority: priority ?? 0 })} />
        </div>
        <Field label="标签" hint="每行输入一个标签，标签可以包含空格。">
          <StringRows value={value.labels ?? []} onChange={(labels) => onChange({ ...value, labels })} />
        </Field>
        {!hideUpstream && <PolicyPicker value={value.policy_id} onChange={(policy_id) => onChange({ ...value, policy_id })} />}
        <LimitInput label="单凭据并发在途上限" value={value.concurrency_limit} onChange={(concurrency_limit) =>
          onChange({ ...value, concurrency_limit: concurrency_limit ?? 0 })} />
        {value.policy_id && <Checkbox label="启用此凭据挂接策略的恢复记忆" checked={!!value.recovery_memory}
          onChange={(recovery_memory) => onChange({ ...value, recovery_memory })} />}
      </div>
    </details>
    <section className="credential-interfaces" aria-labelledby={groupID + "-heading"}>
      <h2 id={groupID + "-heading"} ref={interfacesHeading} tabIndex={-1} className="text-[14px] font-semibold">各接口认证与模型目录</h2>
      {multiple && <div ref={tabList} className="credential-interface-tabs" role="tablist" aria-label="选择要编辑的接口">
        {available.map((family, index) => <button key={family} className="credential-interface-tab" type="button" role="tab"
          id={groupID + "-tab-" + family} aria-controls={groupID + "-panel-" + family}
          aria-selected={family === selected} tabIndex={family === selected ? 0 : -1}
          onClick={() => selectInterface(family)} onKeyDown={(event) => handleTabKey(event, index)}>
          <strong>{protocols[family]}</strong>
          <CredentialAuthenticationStatus authentication={value.authentication?.[family]} />
        </button>)}
      </div>}
      {connectionSource && !available.length && <p className="text-xs text-muted-foreground">请先在所属上游启用至少一个原生协议接口，再配置凭据认证与模型目录。</p>}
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
            {multiple ? <CredentialAuthenticationStatus authentication={auth} /> : <CredentialAuthenticationStatus authentication={auth} />}
          </div>
          {!connected && connectionSource && <p className="text-xs text-muted-foreground">注意：所属上游当前尚未配置此接口的连接端点。</p>}
          <CredentialInterfaceAuthentication family={family} authentication={auth} hasModels={!!access} onChange={updateAuth} />
          {auth && access && <CredentialCatalogFields key={value.upstream_id} id={value.id} family={family} access={access} onChange={updateAccess}
            savedAccess={saved?.model_access?.[family]} problem={problem}
            authentication={auth} material={value.material} baseURL={connectionSource ? effectiveBaseURL(connectionSource, family) : ""} />}
          {family === "responses" && access && <Field label="Responses 续接共享作用域"
            hint="同一上游中填写相同非空作用域的有效凭据可共享严格续接绑定；留空则按单凭据隔离。">
            <input value={access.response_scope ?? ""} placeholder="可选作用域名称" onChange={(event) => updateAccess({ ...access, response_scope: event.target.value || undefined })} />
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
    <p className="text-xs text-muted-foreground">{hasModels ? "此接口的模型设置已保留；配置认证方式后可继续维护并生效。" : "为此接口启用认证方式后，即可配置与拉取可用模型目录。"}</p>
    <Button ref={focusTarget} variant="outline" onClick={() => openPhase("configure")}>配置此接口认证</Button>
  </div>;

  return <div className="credential-auth-fields">
    <div className="credential-auth-row">
      <Field label="接口认证方式">
        <select ref={modeSelect} data-field={field} value={authentication?.mode ?? ""} onChange={(event) => {
          const mode = event.target.value as Authentication["mode"];
          onChange({ mode });
          setPhase("closed");
        }}>
          {!authentication && <option value="" disabled>请选择认证方式…</option>}
          <option value="bearer">Authorization: Bearer</option>
          <option value="header">自定义 HTTP Header</option>
        </select>
      </Field>
      {authentication
        ? <Button ref={phase === "closed" ? focusTarget : undefined} variant="quiet" aria-expanded={phase === "clear"}
          aria-controls={phase === "clear" ? confirmID : undefined} onClick={() => openPhase(phase === "clear" ? "closed" : "clear")}>清除此接口认证</Button>
        : <Button variant="quiet" onClick={() => openPhase("closed")}>取消</Button>}
    </div>
    {authentication?.mode === "header" && <div className="form-grid">
      <Field label="Header 名称"><input data-field={field + ".header_name"} placeholder="例如 x-api-key" value={authentication.header_name ?? ""}
        onChange={(event) => onChange({ ...authentication, header_name: event.target.value })} /></Field>
      <Field label="材料前缀（可选）"><input data-field={field + ".prefix"} placeholder="留空直接发送材料原文" value={authentication.prefix ?? ""}
        onChange={(event) => onChange({ ...authentication, prefix: event.target.value })} /></Field>
    </div>}
    {phase === "clear" && <div id={confirmID} className="credential-auth-confirm">
      <p id={confirmID + "-hint"}>保存后，此凭据将停止用于该原生接口；已配置的模型目录设置会保留。</p>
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

/**
 * Visual Multi-Object Capsule Selector for Request Profile Conditions (Replaces blind numeric ID entry — U2).
 */
function ResourceMultiPicker({ target, label, value, onChange }: {
  target: "upstreams" | "credentials";
  label: string;
  value: string[];
  onChange: (ids: string[]) => void;
}) {
  const upstreams = useQuery(listQuery<Upstream>("/upstreams"));
  const credentials = useQuery({
    ...listQuery<Credential>("/credentials"),
    enabled: target === "credentials",
  });
  const [manualText, setManualText] = useState("");

  const list = target === "upstreams" ? (upstreams.data ?? []) : (credentials.data ?? []);
  const upstreamById = useMemo(() => new Map((upstreams.data ?? []).map((u) => [u.id, u])), [upstreams.data]);
  const selectedSet = useMemo(() => new Set(value), [value]);
  const unselected = list.filter((item) => !selectedSet.has(item.id));

  function formatOptionLabel(item: Upstream | Credential) {
    const base = item.display_name?.trim() ? `${item.display_name.trim()} · #${item.id}` : `#${item.id}`;
    if (target === "credentials" && "upstream_id" in item) {
      const owner = upstreamById.get(item.upstream_id);
      const ownerText = owner?.display_name?.trim() ? `${owner.display_name.trim()} #${owner.id}` : `#${item.upstream_id}`;
      return `${base}（所属上游：${ownerText}）`;
    }
    if (target === "upstreams" && "connections" in item) {
      const protos = Object.keys(item.connections ?? {}).map((k) => protocols[k as Protocol]);
      if (protos.length) return `${base}（${protos.join(" / ")}）`;
    }
    return base;
  }

  function addId(id: string) {
    if (!id || selectedSet.has(id)) return;
    onChange([...value, id]);
  }

  function removeId(id: string) {
    onChange(value.filter((item) => item !== id));
  }

  function commitManualIds() {
    const tokens = words(manualText).filter((tok) => /^[1-9]\d*$/.test(tok));
    if (!tokens.length) return;
    const merged = [...new Set([...value, ...tokens])];
    onChange(merged);
    setManualText("");
  }

  const noun = target === "upstreams" ? "上游接入" : "上游凭据";

  return <Field label={label} hint={`从下拉框按名称选择${noun}，也可直接在右侧粘贴数字编号按回车批量添加。`}>
    <div className="grid gap-2">
      <div className="tag-pills-box min-h-9">
        {value.length === 0 && <span className="px-1 text-xs text-muted-foreground">尚未选择任何{noun}</span>}
        {value.map((id) => {
          const found = list.find((item) => item.id === id);
          const displayName = found?.display_name?.trim();
          return (
            <span key={id} className="badge badge-neutral">
              {displayName && <span>{displayName}</span>}
              <span className="mono-num font-semibold">#{id}</span>
              <button
                type="button"
                aria-label={`移除 #${id}`}
                className="ml-0.5 inline-grid size-4 place-items-center rounded-full hover:bg-black/10"
                onClick={() => removeId(id)}
              >
                <X size={11} />
              </button>
            </span>
          );
        })}
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <select
          aria-label={"按名称添加" + noun}
          className="w-auto min-w-48 flex-1 text-xs"
          value=""
          onChange={(event) => {
            if (event.target.value) addId(event.target.value);
          }}
        >
          <option value="">
            {unselected.length > 0 ? `+ 按名称选择${noun}（可选 ${unselected.length} 项）…` : list.length === 0 ? `暂无已保存的${noun}` : `全部已保存${noun}均已添加`}
          </option>
          {unselected.map((item) => (
            <option key={item.id} value={item.id}>{formatOptionLabel(item)}</option>
          ))}
        </select>

        <div className="flex items-center gap-1.5">
          <input
            type="text"
            inputMode="numeric"
            data-tag-input="true"
            aria-label={"手动输入" + noun + "编号"}
            className="mono-num w-36 text-xs"
            placeholder="或输入编号回车…"
            value={manualText}
            onChange={(event) => setManualText(event.target.value)}
            onKeyDownCapture={(event) => {
              if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                event.preventDefault();
                event.stopPropagation();
                commitManualIds();
              }
            }}
            onBlur={commitManualIds}
          />
        </div>
      </div>
    </div>
  </Field>;
}

/**
 * Visual Label Capsules Picker with live suggestions from existing Upstreams / Credentials.
 */
function LabelPillsInput({ dimension, values, onChange }: {
  dimension: Dimension;
  values: string[];
  onChange: (values: string[]) => void;
}) {
  const upstreams = useQuery({
    ...listQuery<Upstream>("/upstreams"),
    enabled: dimension === "upstream",
  });
  const credentials = useQuery({
    ...listQuery<Credential>("/credentials"),
    enabled: dimension === "credential",
  });
  const [draft, setDraft] = useState("");

  const knownLabels = useMemo(() => {
    const source = dimension === "upstream" ? (upstreams.data ?? []) : (credentials.data ?? []);
    return [...new Set(source.flatMap((item) => item.labels ?? []))].filter((lbl) => !values.includes(lbl));
  }, [dimension, upstreams.data, credentials.data, values]);

  function addLabel(raw: string) {
    const trimmed = raw.trim();
    if (!trimmed || values.includes(trimmed)) return;
    onChange([...values, trimmed]);
    setDraft("");
  }

  return <Field label="要求的标签集合" hint="输入标签按回车生成胶囊（支持含空格的标签），或直接点击下方已有标签。">
    <div className="tag-pills-box">
      {values.map((lbl) => (
        <span key={lbl} className="badge badge-good font-mono">
          <span>{lbl}</span>
          <button
            type="button"
            aria-label={"移除标签 " + lbl}
            className="ml-0.5 inline-grid size-4 place-items-center rounded-full hover:bg-black/10"
            onClick={() => onChange(values.filter((v) => v !== lbl))}
          >
            <X size={11} />
          </button>
        </span>
      ))}
      <input
        type="text"
        data-tag-input="true"
        className="tag-pills-input font-mono"
        placeholder={values.length === 0 ? "输入标签名称按回车添加…" : "继续添加标签…"}
        value={draft}
        onChange={(event) => setDraft(event.target.value)}
        onKeyDownCapture={(event) => {
          if (event.key === "Enter" && !event.nativeEvent.isComposing) {
            event.preventDefault();
            event.stopPropagation();
            if (draft.trim()) addLabel(draft);
          }
        }}
        onKeyDown={(event) => {
          if (event.key === "Backspace" && draft === "" && values.length > 0) {
            onChange(values.slice(0, -1));
          }
        }}
        onBlur={() => { if (draft.trim()) addLabel(draft); }}
      />
    </div>
    {knownLabels.length > 0 && (
      <div className="flex flex-wrap items-center gap-1.5 pt-0.5 text-xs text-muted-foreground">
        <span>已有标签：</span>
        {knownLabels.slice(0, 10).map((lbl) => (
          <button
            key={lbl}
            type="button"
            className="rounded-md border border-border bg-card px-1.5 py-0.5 font-mono text-[11.5px] hover:bg-muted"
            onClick={() => addLabel(lbl)}
          >
            +{lbl}
          </button>
        ))}
      </div>
    )}
  </Field>;
}

function ConditionFields({ value, onChange, dimension }: EditorProps<Condition> & { dimension: Dimension }) {
  const pickerTarget: "upstreams" | "credentials" =
    dimension === "upstream" || value.object_mode === "by_upstream" ? "upstreams" : "credentials";

  return <div className="grid gap-3">
    <div className="form-grid">
      <Field label="对象筛选方式">
        <select value={value.object_mode} onChange={(event) => onChange({
          ...value, object_mode: event.target.value as Condition["object_mode"], object_ids: [],
        })}>
          <option value="none">不限具体对象（仅按标签筛选）</option>
          <option value="ids">按指定{dimensions[dimension]}对象</option>
          {dimension === "credential" && <option value="by_upstream">按凭据所属的上游接入对象</option>}
        </select>
      </Field>
      <Field label="标签匹配要求">
        <select value={value.labels?.mode ?? ""} onChange={(event) => {
          const mode = event.target.value as Labels["mode"] | "";
          onChange({ ...value, labels: mode ? { mode, values: value.labels?.values ?? [] } : null });
        }}>
          <option value="">不限标签</option>
          <option value="any">包含任一指定标签 (OR)</option>
          <option value="all">同时包含全部指定标签 (AND)</option>
        </select>
      </Field>
    </div>

    {value.object_mode !== "none" && (
      <ResourceMultiPicker
        key={value.object_mode}
        target={pickerTarget}
        label={value.object_mode === "by_upstream" ? "允许所属的上游接入对象" : "指定的" + dimensions[dimension] + "对象"}
        value={value.object_ids ?? []}
        onChange={(object_ids) => onChange({ ...value, object_ids })}
      />
    )}

    {value.labels && (
      <LabelPillsInput
        dimension={dimension}
        values={value.labels.values ?? []}
        onChange={(values) => onChange({ ...value, labels: { mode: value.labels!.mode, values } })}
      />
    )}
  </div>;
}

/**
 * Structured Object -> Weight / Priority Row Editor (Fixes Bug B5: replaces fragile `1=10` textarea!).
 */
function ObjectNumberMapEditor({ target, label, kindLabel, min, max = 1_000_000, showShare = false, values, onChange }: {
  target: "upstreams" | "credentials";
  label: string;
  kindLabel: string;
  min: number;
  max?: number;
  showShare?: boolean;
  values?: Record<string, number>;
  onChange: (next: Record<string, number> | undefined) => void;
}) {
  const upstreams = useQuery(listQuery<Upstream>("/upstreams"));
  const credentials = useQuery({
    ...listQuery<Credential>("/credentials"),
    enabled: target === "credentials",
  });
  const [customId, setCustomId] = useState("");
  const [draftInputs, setDraftInputs] = useState<Record<string, string>>({});

  const list = target === "upstreams" ? (upstreams.data ?? []) : (credentials.data ?? []);
  const upstreamById = useMemo(() => new Map((upstreams.data ?? []).map((u) => [u.id, u])), [upstreams.data]);
  const currentEntries = Object.entries(values ?? {});
  const usedIds = new Set(currentEntries.map(([id]) => id));
  const available = list.filter((item) => !usedIds.has(item.id));
  const totalWeight = showShare ? currentEntries.reduce((sum, [, num]) => sum + (Number.isFinite(num) && num > 0 ? num : 0), 0) : 0;

  function setEntry(id: string, num: number) {
    const clamped = Math.min(max, Math.max(min, Math.trunc(num)));
    const next = { ...(values ?? {}), [id]: clamped };
    onChange(Object.keys(next).length ? next : undefined);
  }

  function clearDraftInput(id: string) {
    setDraftInputs((prev) => {
      if (!Object.hasOwn(prev, id)) return prev;
      const next = { ...prev };
      delete next[id];
      return next;
    });
  }

  function removeEntry(id: string) {
    clearDraftInput(id);
    const next = { ...(values ?? {}) };
    delete next[id];
    onChange(Object.keys(next).length ? next : undefined);
  }

  function addObject(id: string) {
    if (!id || !/^[1-9]\d*$/.test(id) || usedIds.has(id)) return;
    setEntry(id, min === 0 ? 0 : 10);
  }

  const noun = target === "upstreams" ? "上游" : "凭据";

  return <div className="grid gap-2">
    <div className="flex items-center justify-between gap-2">
      <span className="text-[13px] font-semibold">{label}</span>
      <span className="text-xs text-muted-foreground">
        {min === 0 ? "非负整数，数值越大越优先；未填写的对象自动继承自身默认优先级" : "正整数权重（1–1,000,000）；未填写的对象自动继承自身默认权重"}
      </span>
    </div>

    {currentEntries.length > 0 ? (
      <div className="divide-y divide-border overflow-hidden rounded-[8px] border border-border bg-card">
        {currentEntries.map(([id, num]) => {
          const found = list.find((item) => item.id === id);
          const displayName = found?.display_name?.trim();
          const ownerId = found && "upstream_id" in found ? found.upstream_id : undefined;
          const ownerName = ownerId ? upstreamById.get(ownerId)?.display_name?.trim() : undefined;
          const pct = showShare && totalWeight > 0 && num > 0 ? Math.round((num / totalWeight) * 100) : undefined;

          return (
            <div key={id} className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs">
              <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                {displayName ? <span className="font-medium">{displayName}</span> : <span className="text-muted-foreground">{noun}</span>}
                <IdPill id={id} />
                {ownerId && (
                  <span className="text-muted-foreground">（所属：{ownerName ? `${ownerName} #${ownerId}` : `#${ownerId}`}）</span>
                )}
              </div>
              <div className="flex items-center gap-2">
                <span className="text-muted-foreground">{kindLabel}</span>
                <input
                  type="number"
                  min={min}
                  max={max}
                  step={1}
                  required
                  aria-label={`${displayName ?? "#" + id} 的${kindLabel}`}
                  className="mono-num min-h-8 w-20 px-2 py-1 text-right text-xs"
                  value={Object.hasOwn(draftInputs, id) ? draftInputs[id] : (Number.isFinite(num) ? String(num) : "")}
                  onChange={(event) => {
                    const raw = event.target.value;
                    setDraftInputs((prev) => ({ ...prev, [id]: raw }));
                    if (/^\d+$/.test(raw.trim())) {
                      const parsed = Number(raw.trim());
                      if (Number.isFinite(parsed) && parsed >= min && parsed <= max) {
                        setEntry(id, parsed);
                      }
                    }
                  }}
                  onBlur={() => {
                    const raw = draftInputs[id];
                    if (raw !== undefined && /^\d+$/.test(raw.trim())) {
                      setEntry(id, Number(raw.trim()));
                    }
                    clearDraftInput(id);
                  }}
                />
                {pct !== undefined && (
                  <Badge tone="good" dot={false} className="mono-num">{pct}% 占比</Badge>
                )}
                <Button variant="quiet" className="min-h-7 px-1.5 py-0.5 text-xs" aria-label={`移除 #${id} ${kindLabel}`} onClick={() => removeEntry(id)}>
                  <X size={13} />
                </Button>
              </div>
            </div>
          );
        })}
      </div>
    ) : (
      <div className="rounded-[8px] border border-dashed border-border px-3 py-2.5 text-xs text-muted-foreground">
        暂未配置单独的{label}（所有候选{noun}将按均等默认{kindLabel}参与调度）。
      </div>
    )}

    <div className="flex flex-wrap items-center gap-2">
      <select
        aria-label={`选择要设置${kindLabel}的${noun}`}
        className="w-auto min-w-44 flex-1 text-xs"
        value=""
        onChange={(event) => { if (event.target.value) addObject(event.target.value); }}
      >
        <option value="">
          {available.length > 0 ? `+ 选择${noun}添加${kindLabel}…` : list.length === 0 ? `暂无已保存${noun}` : `全部已保存${noun}均已添加`}
        </option>
        {available.map((item) => {
          const owner = "upstream_id" in item ? upstreamById.get(item.upstream_id) : undefined;
          const suffix = owner ? `（所属：${nameOf(owner)}）` : "";
          return <option key={item.id} value={item.id}>{nameOf(item)} · #{item.id}{suffix}</option>;
        })}
      </select>
      <div className="flex items-center gap-1.5">
        <input
          type="text"
          inputMode="numeric"
          data-tag-input="true"
          aria-label={`按编号添加${noun}${kindLabel}`}
          className="mono-num min-h-8 w-32 text-xs"
          placeholder="或填编号回车…"
          value={customId}
          onChange={(event) => setCustomId(event.target.value)}
          onKeyDownCapture={(event) => {
            if (event.key === "Enter" && !event.nativeEvent.isComposing) {
              event.preventDefault();
              event.stopPropagation();
              if (/^[1-9]\d*$/.test(customId.trim())) {
                addObject(customId.trim());
                setCustomId("");
              }
            }
          }}
        />
      </div>
    </div>
  </div>;
}

export function ProfileFields({ value, onChange }: EditorProps<Profile>) {
  const routing = value.routing ?? {};
  function updateSelection(dimension: Dimension, selection: Selection) {
    onChange({ ...value, target_selection: property(value.target_selection, dimension, selection) });
  }
  function updateRouting(nextRouting: Routing) {
    onChange({ ...value, routing: nextRouting });
  }

  return <div className="grid gap-4">
    {/* Base Identity & Entry Permissions */}
    <div className="form-grid">
      <Field label="请求配置名称">
        <input data-field="display_name" placeholder="例如 默认生产配置" value={value.display_name ?? ""}
          onChange={(event) => onChange({ ...value, display_name: event.target.value })} />
      </Field>
      <PolicyPicker value={value.policy_id} onChange={(policy_id) => onChange({ ...value, policy_id })} />
    </div>

    <div className="form-grid">
      <div className="profile-toggle-row">
        <div>
          <strong className="text-[13px]">允许未登记 model 原生直通</strong>
          <p className="text-xs text-muted-foreground">开启后，未在「公开模型」注册的请求 model 可直接转发给满足准入条件的目标。</p>
        </div>
        <input type="checkbox" aria-label="允许未登记 model 原生直通" checked={value.allow_native_passthrough}
          onChange={(event) => onChange({ ...value, allow_native_passthrough: event.target.checked })} />
      </div>
      <div className="profile-toggle-row">
        <div>
          <strong className="text-[13px]">允许不依赖 model 的操作分支</strong>
          <p className="text-xs text-muted-foreground">授权无需 model 字段的原生协议操作在此请求配置下路由转发。</p>
        </div>
        <input type="checkbox" aria-label="允许不依赖 model 的分支" checked={!!routing.allow_model_independent}
          onChange={(event) => updateRouting({ ...routing, allow_model_independent: event.target.checked })} />
      </div>
    </div>

    {/* Card 1: Candidate Admission Scope (Visual Target Selection) */}
    <section className="profile-section-card">
      <div className="profile-section-head">
        <div>
          <h3>1. 候选准入范围（可视化对象与标签选择）</h3>
          <p>仅当上游接入与所属凭据两维同时满足准入范围且未命中排除条件时，才可作为此配置的转发候选。</p>
        </div>
      </div>
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {dimensionKeys.map((dimension) => {
          const selection = value.target_selection[dimension];
          const allowCount = selection.allow?.length ?? 0;
          const excludeCount = selection.exclude?.length ?? 0;
          return (
            <div key={dimension} className="rounded-[8px] border border-border bg-card p-3.5 space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <strong className="text-[13.5px]">{dimensions[dimension]}维度</strong>
                <Badge tone={selection.allow_mode === "all" || allowCount > 0 ? "good" : "warn"} dot={false}>
                  {selection.allow_mode === "all"
                    ? `允许全部${excludeCount ? ` · 排除 ${excludeCount} 条` : ""}`
                    : allowCount > 0
                      ? `${allowCount} 条允许${excludeCount ? ` · ${excludeCount} 条排除` : ""}`
                      : "尚未添加允许条件（零候选）"}
                </Badge>
              </div>

              <Field label="基础准入模式">
                <select value={selection.allow_mode} onChange={(event) => updateSelection(dimension, {
                  ...selection, allow_mode: event.target.value as Selection["allow_mode"],
                })}>
                  <option value="matching">仅允许匹配下方「允许条件」的{dimensions[dimension]}</option>
                  <option value="all">允许全部已启用的{dimensions[dimension]}（可配合排除条件剔除）</option>
                </select>
              </Field>

              {effectKeys.map((effect) => {
                if (effect === "allow" && selection.allow_mode === "all" && !(selection.allow?.length)) return null;
                const list = selection[effect] ?? [];
                return (
                  <div key={effect} className="condition-list">
                    <div className="flex w-full items-center justify-between">
                      <h4 className="text-xs font-semibold text-muted-foreground">
                        {effects[effect]}{effect === "allow" && selection.allow_mode === "all" ? "（当前为全部允许，无需配置）" : ""}
                      </h4>
                      <Button variant="outline" className="min-h-7 px-2 py-0.5 text-xs" onClick={() => updateSelection(dimension, property(selection, effect, [
                        ...list, { object_mode: "ids", object_ids: [], labels: null },
                      ]))}>
                        <Plus size={12} />添加{effects[effect]}
                      </Button>
                    </div>
                    {list.map((condition, index, conditions) => (
                      <div className="condition" key={condition.id ?? index}>
                        <div className="flex items-center justify-between text-xs">
                          <span className="font-semibold">
                            {effects[effect]} {condition.id ? <IdPill id={condition.id} /> : `(新条件 #${index + 1})`}
                          </span>
                          <Button variant="quiet" className="min-h-6.5 px-1.5 py-0.5 text-xs" onClick={() => updateSelection(dimension, property(selection, effect,
                            conditions.filter((_, position) => position !== index)))}>
                            <Minus size={12} />移除此条件
                          </Button>
                        </div>
                        <ConditionFields dimension={dimension} value={condition} onChange={(next) => updateSelection(dimension, property(selection, effect,
                          conditions.map((item, position) => index === position ? next : item)))} />
                      </div>
                    ))}
                  </div>
                );
              })}
            </div>
          );
        })}
      </div>
    </section>

    <RoutingFields value={routing} policy={!!value.policy_id} onChange={updateRouting} />
  </div>;
}

function RoutingFields({ value, onChange, policy }: EditorProps<Routing> & { policy: boolean }) {
  return <>
    {/* Card 2: Multi-Candidate Scheduling & Visual Weights/Priorities */}
    <section className="profile-section-card">
      <div className="profile-section-head">
        <div>
          <h3>2. 多候选调度与按需覆盖</h3>
          <p>当一个请求同时匹配多个合法上游或凭据候选时，须声明明确的选择策略；下方映射仅作用于当前请求配置的按需覆盖，未填写的对象将自动继承其自身默认权重与优先级。</p>
        </div>
        <div className="w-full sm:w-56">
          <select aria-label="多候选选择策略" value={value.selection ?? ""} onChange={(event) =>
            onChange({ ...value, selection: (event.target.value || undefined) as Routing["selection"] })}>
            <option value="">未声明（仅单候选可用）</option>
            <option value="weighted">分层加权随机分流</option>
            <option value="priority">整数优先级主备切换</option>
          </select>
        </div>
      </div>

      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <ObjectNumberMapEditor
          target="upstreams"
          label="上游权重覆盖"
          kindLabel="权重"
          min={1}
          showShare
          values={value.upstream_weights}
          onChange={(upstream_weights) => onChange({ ...value, upstream_weights })}
        />
        <ObjectNumberMapEditor
          target="credentials"
          label="凭据权重覆盖"
          kindLabel="权重"
          min={1}
          showShare
          values={value.credential_weights}
          onChange={(credential_weights) => onChange({ ...value, credential_weights })}
        />
      </div>

      {value.selection === "priority" && (
        <div className="grid grid-cols-1 gap-4 border-t border-border pt-3 lg:grid-cols-2">
          <ObjectNumberMapEditor
            target="upstreams"
            label="上游主备优先级覆盖"
            kindLabel="优先级"
            min={0}
            values={value.upstream_priorities}
            onChange={(upstream_priorities) => onChange({ ...value, upstream_priorities })}
          />
          <ObjectNumberMapEditor
            target="credentials"
            label="凭据主备优先级覆盖"
            kindLabel="优先级"
            min={0}
            values={value.credential_priorities}
            onChange={(credential_priorities) => onChange({ ...value, credential_priorities })}
          />
        </div>
      )}
    </section>

    {/* Card 3: Failover, Retry Permissions & Upstream Attempt Timeouts */}
    <section className="profile-section-card">
      <div className="profile-section-head">
        <div>
          <h3>3. 故障转移、重试许可与上游超时</h3>
          <p>按发送事实严格区分未发送失败与可能已送达上游后的重复执行许可，并限制单次上游尝试的等待耗时。</p>
        </div>
        <Checkbox label="开启后续尝试（重试 / 故障转移）" checked={!!value.allow_retries}
          onChange={(allow_retries) => onChange({ ...value, allow_retries })} />
      </div>

      {value.allow_retries && (
        <div className="grid gap-4">
          <div className="form-grid">
            <Field label="单次请求总尝试次数上限（含首次）" hint="有效范围 1–32 次；留空默认最多尝试 3 次。">
              <input type="number" min={1} max={32} step={1} placeholder="3" className="mono-num max-w-40" value={value.max_attempts ?? ""}
                onChange={(event) => onChange({ ...value, max_attempts: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber })} />
            </Field>
            <div className="grid content-center gap-1.5">
              <Checkbox label="允许 Starlark 策略在上游可能已收到请求时主动申请重发" checked={!!value.allow_possible_duplicate}
                onChange={(allow_possible_duplicate) => onChange({ ...value, allow_possible_duplicate })} />
            </div>
          </div>

          <StatusCodeTagsInput
            label="触发内置故障转移 / 重试的 HTTP 状态码"
            hint="收到这些 400–599 状态码且响应尚未提交时触发，并视为允许重发。"
            value={value.failover_statuses}
            onChange={(failover_statuses) => onChange({ ...value, failover_statuses })}
          />

          <div className="grid gap-2">
            <Checkbox label="所有类型的网络传输失败均触发" checked={!!value.failover_transport_failure}
              onChange={(failover_transport_failure) => onChange({ ...value, failover_transport_failure })} />
            {!value.failover_transport_failure && (
              <TransportFailureFields label="指定触发的传输失败类别"
                value={value.failover_transport_errors ?? []}
                onChange={(failover_transport_errors) => onChange({ ...value, failover_transport_errors })} />
            )}
          </div>

          <div className="rounded-[8px] border border-border bg-card p-3.5 space-y-2.5">
            <div>
              <strong className="text-xs font-semibold">传输失败的重复发送许可</strong>
              <p className="text-xs text-muted-foreground">请求已发送或发送事实未知后发生网络传输失败时，须命中下方类别才允许重发；确认未发送的失败（如连接建立失败）无需勾选。</p>
            </div>
            <TransportFailureFields label="可能已发送时仍允许重发的传输失败类别"
              value={value.failover_duplicate_transport_errors ?? []}
              onChange={(failover_duplicate_transport_errors) => onChange({ ...value, failover_duplicate_transport_errors })} />
          </div>

          <div className="rounded-[8px] border border-border bg-card p-3.5 space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <strong className="text-xs font-semibold">同渠道退避重试</strong>
                <p className="text-xs text-muted-foreground">复用上方触发条件；关闭时每个逻辑候选最多尝试 1 次，仅切换其他候选。</p>
              </div>
              <Checkbox label="开启同渠道退避重试" checked={!!value.same_target_retry}
                onChange={(same_target_retry) => onChange({ ...value, same_target_retry })} />
            </div>
            {value.same_target_retry && (
              <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
                <Field label="多候选执行顺序">
                  <select value={value.retry_order ?? "failover_first"}
                    onChange={(event) => onChange({ ...value, retry_order: event.target.value as Routing["retry_order"] })}>
                    <option value="failover_first">优先切换其他候选</option>
                    <option value="same_target_first">优先同渠道重试</option>
                  </select>
                </Field>
                <Field label="单候选尝试次数上限（含首次）" hint="范围 1–32；留空跟随总上限。">
                  <input type="number" min={1} max={32} step={1} placeholder="跟随总上限" className="mono-num"
                    value={value.same_target_max_attempts ?? ""}
                    onChange={(event) => onChange({
                      ...value,
                      same_target_max_attempts: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber,
                    })} />
                </Field>
                <Field label="同渠道重试基础间隔（ms）" hint="范围 0–30000；切换其他候选始终 0ms。">
                  <input type="number" min={0} max={30000} step={50} placeholder="0" className="mono-num"
                    value={value.same_target_retry_delay_ms ?? ""}
                    onChange={(event) => onChange({
                      ...value,
                      same_target_retry_delay_ms: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber,
                    })} />
                </Field>
              </div>
            )}
          </div>
        </div>
      )}

      <div className="rounded-[8px] border border-border bg-card p-3.5 space-y-3">
        <div>
          <strong className="text-xs font-semibold">上游单次尝试超时</strong>
          <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
            单位秒（0–3600），默认留空或填 0 表示不限（兼容长思考模型）。响应头前/首包超时如需自动换源或重试，须开启重试并在「传输失败的重复发送许可」中勾选「响应等待超时」（timeout）；流式空闲超时与下方 SSE 流内保活可安全配合使用。
          </p>
        </div>
        <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
          <Field label="流式首包超时（秒）" hint="等待流式响应头及 2xx SSE 首个非空原始数据块的上限；超时按 timeout 参与冷却及获准换源/重试。">
            <input
              data-field="routing.stream_first_byte_timeout_sec"
              type="number"
              min={0}
              max={3600}
              step={1}
              placeholder="0（不限）"
              className="mono-num"
              value={value.stream_first_byte_timeout_sec ?? ""}
              onChange={(event) => onChange({
                ...value,
                stream_first_byte_timeout_sec: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber,
              })}
            />
          </Field>
          <Field label="流式空闲超时（秒）" hint="SSE 响应读取阶段等待上游下次数据的最大静默间隔（不受保活注释与慢客户端背压影响）；超时中断并冷却，不重试。">
            <input
              data-field="routing.stream_idle_timeout_sec"
              type="number"
              min={0}
              max={3600}
              step={1}
              placeholder="0（不限）"
              className="mono-num"
              value={value.stream_idle_timeout_sec ?? ""}
              onChange={(event) => onChange({
                ...value,
                stream_idle_timeout_sec: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber,
              })}
            />
          </Field>
          <Field label="非流式请求超时（秒）" hint="非流式请求（含 compact 与 count_tokens）单次尝试从发起到响应读取完成的总上限。">
            <input
              data-field="routing.non_stream_timeout_sec"
              type="number"
              min={0}
              max={3600}
              step={1}
              placeholder="0（不限）"
              className="mono-num"
              value={value.non_stream_timeout_sec ?? ""}
              onChange={(event) => onChange({
                ...value,
                non_stream_timeout_sec: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber,
              })}
            />
          </Field>
        </div>
      </div>
    </section>

    {/* Card 4: Session Affinity, Responses Continuation & Policy Diagnostics */}
    <section className="profile-section-card">
      <div className="profile-section-head">
        <div>
          <h3>4. 会话粘性、Responses 续接与策略记忆诊断</h3>
          <p>管理多轮对话缓存亲和性、OpenAI Responses 状态引用耐久绑定以及排障期策略诊断采集。</p>
        </div>
      </div>

      <div className="grid grid-cols-1 gap-2.5 lg:grid-cols-2">
        <label className="profile-toggle-row cursor-pointer">
          <div>
            <strong className="text-[13px]">客户会话软粘性</strong>
            <p className="text-xs text-muted-foreground">提取会话标识后，空闲 30 分钟内在最高可用优先层中优先命中同一目标。</p>
          </div>
          <input type="checkbox" checked={!!value.soft_affinity} onChange={(e) => onChange({ ...value, soft_affinity: e.target.checked })} />
        </label>

        <label className="profile-toggle-row cursor-pointer">
          <div>
            <strong className="text-[13px]">Responses 引用严格续接</strong>
            <p className="text-xs text-muted-foreground">自动观察并持久记录首个响应 ID（24 小时窗口），确保后续引用路由至兼容凭据范围。</p>
          </div>
          <input type="checkbox" checked={!!value.track_responses} onChange={(e) => onChange({ ...value, track_responses: e.target.checked })} />
        </label>

        {policy && (
          <label className="profile-toggle-row cursor-pointer">
            <div>
              <strong className="text-[13px]">启用入口策略跨请求恢复记忆</strong>
              <p className="text-xs text-muted-foreground">允许此请求配置挂接的 Starlark 策略在内存预算内保存显式跨请求修复状态。</p>
            </div>
            <input type="checkbox" checked={!!value.recovery_memory} onChange={(e) => onChange({ ...value, recovery_memory: e.target.checked })} />
          </label>
        )}

        <label className="profile-toggle-row cursor-pointer">
          <div>
            <strong className="text-[13px]">保存有界策略诊断文本</strong>
            <p className="text-xs text-muted-foreground">排障期显式开启；在观测记录中额外持久保存有界错误详情文本（默认保留 24h）。</p>
          </div>
          <input type="checkbox" checked={!!value.save_policy_error_text} onChange={(e) => onChange({ ...value, save_policy_error_text: e.target.checked })} />
        </label>
      </div>

      <div className="grid gap-3 pt-1">
        <div className="grid gap-2.5 rounded-[8px] border border-border bg-card p-3.5">
          <Field label="SSE 流内空闲保活间隔（秒）" hint="留空或 0 表示关闭；范围 1–300（建议 15）。上游已返回未压缩 text/event-stream 且在帧边界空闲时发送 : keep-alive 注释。">
            <input type="number" min={0} max={300} step={1} placeholder="0（关闭）" className="mono-num max-w-44"
              value={value.sse_keepalive_interval_sec ?? ""}
              onChange={(event) => {
                const nextInterval = event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber;
                onChange({
                  ...value,
                  sse_keepalive_interval_sec: nextInterval,
                  ...(nextInterval && nextInterval > 0 ? {} : {
                    sse_keepalive_precommit: undefined,
                    sse_keepalive_precommit_delay_sec: undefined,
                  }),
                });
              }} />
          </Field>
          {!!value.sse_keepalive_interval_sec && value.sse_keepalive_interval_sec > 0 && (
            <>
              <label className="profile-toggle-row cursor-pointer">
                <div>
                  <strong className="text-[13px]">允许首响应头前预提交保活（慢 TTFB 兼容模式）</strong>
                  <p className="text-xs text-muted-foreground">仅对流式请求生效：等待上游响应头达到下方阈值（留空时沿用上方保活间隔）仍未返回时提前提交 200 SSE 并发送保活注释。未输出业务事件前仍可换源/重试，但会放弃上游响应头透传，最终失败时改发对应协议的 SSE 错误帧。</p>
                </div>
                <input type="checkbox" checked={!!value.sse_keepalive_precommit}
                  onChange={(event) => onChange({
                    ...value,
                    sse_keepalive_precommit: event.target.checked,
                    ...(event.target.checked ? {} : { sse_keepalive_precommit_delay_sec: undefined }),
                  })} />
              </label>
              {!!value.sse_keepalive_precommit && (
                <Field label="预提交等待阈值（秒）" hint="留空或 0 沿用上方保活间隔；范围 0–600（常见 60s 反代/客户端建议 45，Cloudflare 100s 建议 80）。按整请求累计等待耗时计算，跨换源/重试不重置。">
                  <input type="number" min={0} max={600} step={1} placeholder={`沿用保活间隔（${value.sse_keepalive_interval_sec} 秒）`} className="mono-num max-w-56"
                    value={value.sse_keepalive_precommit_delay_sec ?? ""}
                    onChange={(event) => onChange({
                      ...value,
                      sse_keepalive_precommit_delay_sec: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber,
                    })} />
                </Field>
              )}
            </>
          )}
        </div>
        <SessionSources value={value.session_sources ?? []} onChange={(session_sources) => onChange({ ...value, session_sources })} />
        {!value.session_sources?.length && (
          <Field label="简写客户会话 Header（可选）" hint="仅在未配置上方「有序客户会话来源」时生效，例如 X-Session-Id。">
            <input className="max-w-sm font-mono" placeholder="例如 X-Session-Id" value={value.session_header ?? ""}
              onChange={(event) => onChange({ ...value, session_header: event.target.value || undefined })} />
          </Field>
        )}
      </div>
    </section>
  </>;
}

function TransportFailureFields({ label, value, onChange }: EditorProps<TransportFailure[]> & { label: string }) {
  return <fieldset className="form-fieldset">
    <legend className="text-xs font-semibold text-muted-foreground">{label}</legend>
    <div className="flex flex-wrap gap-x-5 gap-y-1.5">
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
  return <ProtocolDetails name="有序客户会话来源提取" summary={value.length ? value.length + " 项来源" : "未配置（可使用下方简写 Header）"}>
    <p className="text-xs text-muted-foreground">按顺序依次读取；首项有值但格式不可用时停止回退，仅在缺失时检查下一项。相同等价组共用会话命名空间。</p>
    {value.map((source, index) => <div className="condition bg-card" key={index}>
      <div className="form-grid">
        <Field label="稳定来源标识"><input required className="font-mono" placeholder="例如 client-header" value={source.id} pattern="[A-Za-z0-9_.-]+" maxLength={100}
          onChange={(event) => edit(index, { ...source, id: event.target.value })} /></Field>
        <Field label="提取位置类型"><select value={source.kind} onChange={(event) => edit(index, { ...source, kind: event.target.value as SessionSource["kind"] })}>
          <option value="header">HTTP Header</option><option value="query">URL Query 参数</option><option value="json">请求体 JSON 字段</option>
        </select></Field>
        <Field label={source.kind === "json" ? "JSON 点分对象路径" : "参数名称"}>
          <input required className="font-mono" value={source.name} placeholder={source.kind === "json" ? "metadata.session_id" : "X-Session-Id"}
            onChange={(event) => edit(index, { ...source, name: event.target.value })} /></Field>
        <Field label="共享等价组（可选）" hint="留空时此来源命名空间独立。"><input className="font-mono" value={source.group ?? ""} pattern="[A-Za-z0-9_.-]+" maxLength={100}
          onChange={(event) => edit(index, { ...source, group: event.target.value || undefined })} /></Field>
      </div>
      <div className="form-actions">
        <Button variant="quiet" className="min-h-7 px-2 text-xs" disabled={index === 0} onClick={() => move(index, index - 1)}><ArrowUp size={13} />上移</Button>
        <Button variant="quiet" className="min-h-7 px-2 text-xs" disabled={index + 1 === value.length} onClick={() => move(index, index + 1)}><ArrowDown size={13} />下移</Button>
        <Button variant="quiet" className="min-h-7 px-2 text-xs" onClick={() => onChange(value.filter((_, position) => position !== index))}><Minus size={13} />移除来源</Button>
      </div>
    </div>)}
    <div>
      <Button variant="outline" disabled={value.length >= 16} onClick={() => onChange([...value, { id: "", kind: "header", name: "" }])}>
        <Plus size={14} />添加会话提取来源
      </Button>
    </div>
  </ProtocolDetails>;
}

export function GatewayKeyFields({ value, onChange }: EditorProps<GatewayKey>) {
  return <>
    <Identity value={value} onChange={(item) => onChange({ ...value, ...item })} />
    <ResourcePicker path="/request-profiles" label="绑定请求配置" value={value.request_profile_id} onChange={(request_profile_id) => onChange({ ...value, request_profile_id })} />
  </>;
}
