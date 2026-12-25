import * as AlertDialog from "@radix-ui/react-alert-dialog";
import { useQuery } from "@tanstack/react-query";
import { Link, useLocation } from "@tanstack/react-router";
import { AlertCircle, ArrowDown, ArrowUp, ArrowUpRight, Check, CircleAlert, Plus, Search, Trash2, X } from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import {
  change, credentialsQuery, getCredentialSecret, getGatewayKeySecret, policiesQuery, proxiesQuery,
  resourceListQuery, upstreamDetailQuery, upstreamsQuery,
  type CapacityWaitMode, type Credential as ApiCredential, type CredentialEditInput,
  type CredentialInput, type GatewayKey, type GatewayKeyCreateRequest, type GatewayKeyPatchRequest,
  type Marks, type ModelAccess, type ModelAccessInput, type ModelListMode, type NativePassthroughMode,
  type PolicyBinding, type ProblemDetails, type Profile, type ProfileCreateRequest,
  type ProfilePatchRequest, type Protocol, type RetryRule, type RetryRuleMode, type Routing,
  type SessionSource, type TargetConditionAdd, type TargetConditionPatch, type TargetConditionView,
  type TargetDimension, type TargetEffect, type TargetLabels, type TargetLabelsInput,
  type TargetObjectEdit, type TargetRangeView, type TransportError, type Upstream as ApiUpstream,
  type UpstreamAuth, type UpstreamAuthMode, type UpstreamConfig, type UpstreamConnection,
  type UpstreamConnectionEdit, type UpstreamConnectionInput, type UpstreamEdit, type UpstreamRuntime,
} from "./api";
import { InlineSecretField, SecretInput } from "./secret-field";
import { Badge, Button, Checkbox, Confirm, Field, HelpTip, IdPill, translateErrorMessage } from "./ui";
import { CredentialCatalogFields } from "./credential-catalog";

export const protocols: Record<Protocol, string> = {
  openai: "OpenAI",
  anthropic: "Anthropic",
  gemini: "Gemini",
};
const families = Object.keys(protocols) as Protocol[];
export const endpointPaths: Record<Protocol, Record<string, string>> = {
  openai: {
    "v1/responses": "/v1/responses",
    "v1/responses_compact": "/v1/responses/compact",
    "v1/responses_input_tokens": "/v1/responses/input_tokens",
    "v1/chat_completions": "/v1/chat/completions",
    "v1/embeddings": "/v1/embeddings",
    "v1/images_generations": "/v1/images/generations",
    "v1/audio_speech": "/v1/audio/speech",
    "v1/moderations": "/v1/moderations",
  },
  anthropic: {
    "v1/messages": "/v1/messages",
    "v1/count_tokens": "/v1/messages/count_tokens",
  },
  gemini: {
    "v1/generate": "/v1/models/{model}:generateContent",
    "v1/stream_generate_content": "/v1/models/{model}:streamGenerateContent",
    "v1/count_tokens": "/v1/models/{model}:countTokens",
    "v1/embed_content": "/v1/models/{model}:embedContent",
    "v1/batch_embed_contents": "/v1/models/{model}:batchEmbedContents",
    "v1beta/generate": "/v1beta/models/{model}:generateContent",
    "v1beta/stream_generate_content": "/v1beta/models/{model}:streamGenerateContent",
    "v1beta/count_tokens": "/v1beta/models/{model}:countTokens",
    "v1beta/embed_content": "/v1beta/models/{model}:embedContent",
    "v1beta/batch_embed_contents": "/v1beta/models/{model}:batchEmbedContents",
  },
};
export const operationNames: Record<string, string> = {
  responses: "Responses 生成",
  responses_compact: "Responses 压缩",
  responses_input_tokens: "Responses 输入计数",
  chat_completions: "Chat Completions 生成",
  embeddings: "向量嵌入",
  images_generations: "文本生图",
  audio_speech: "语音合成",
  moderations: "内容审核",
  messages: "Messages 生成",
  generate: "内容生成",
  stream_generate_content: "流式生成",
  count_tokens: "Token 计数",
  embed_content: "单条嵌入",
  batch_embed_contents: "批量嵌入",
};
export interface Item {
  id: string;
  display_name?: string | null;
}
type ConfigItem = Item & { labels?: string[]; enabled?: boolean };
type Authentication = UpstreamAuth;
export type ConcreteAuthentication = Omit<UpstreamAuth, "mode"> & { mode: Exclude<UpstreamAuthMode, "inherit"> };
export type EffectiveAuthenticationIssue =
  | "missing_upstream_connection"
  | "missing_upstream_default"
  | "invalid_bearer_material";
type Connection = Omit<UpstreamConnection, "base_url"> & {
  base_url: string | null;
};
export type Upstream = Omit<ApiUpstream, "connections" | "proxy_id"> & {
  proxy_id?: string | null;
  connections: Record<string, Connection>;
};
export type Credential = ApiCredential & {
  material?: string;
  catalog_previews?: Record<string, string>;
};

// Keep just the pending tokens in the form. Full model lists belong to the interface editor.
export function withCatalogPreview<T extends Item & Pick<Credential, "catalog_previews">>(
  value: T, family: Protocol, token?: string,
): T {
  if (value.catalog_previews?.[family] === token) return value;
  const catalog_previews = withKey(value.catalog_previews, family, token);
  return Object.keys(catalog_previews).length ? { ...value, catalog_previews } : clearCatalogPreviews(value);
}

export function clearCatalogPreviews<T extends Item & Pick<Credential, "catalog_previews">>(value: T): T {
  if (!value.catalog_previews) return value;
  const next = { ...value };
  delete next.catalog_previews;
  return next;
}

const standardDefaultAuthentication: Record<Protocol, ConcreteAuthentication> = {
  openai: { mode: "bearer" },
  anthropic: { mode: "header", header_name: "x-api-key", prefix: "" },
  gemini: { mode: "header", header_name: "x-goog-api-key", prefix: "" },
};

// Match the header rules in backend/internal/database/upstream_credential_config.go for draft status.
const reservedAuthenticationHeaders = new Set([
  "host", "connection", "keep-alive", "proxy-connection", "proxy-authenticate", "proxy-authorization",
  "transfer-encoding", "content-length", "trailer", "te", "upgrade", "expect", "http2-settings",
  "content-type", "content-encoding", "accept-encoding",
  "openai-organization", "openai-project", "openai-version", "openai-beta", "anthropic-version", "anthropic-beta",
  "x-goog-user-project",
]);

function normalizeConcreteAuthentication(auth?: Authentication | null): ConcreteAuthentication | null {
  if (!auth || auth.mode === "inherit") return null;
  if (auth.mode === "bearer") return { mode: "bearer" };
  return { mode: "header", header_name: auth.header_name ?? "", prefix: auth.prefix ?? "" };
}

function normalizeAuthentication(auth?: Authentication | null): Authentication | null {
  if (!auth) return null;
  if (auth.mode === "inherit") return { mode: "inherit" };
  return normalizeConcreteAuthentication(auth);
}

export function concreteAuthError(auth: Authentication): { field: "header_name" | "prefix"; message: string } | undefined {
  if (auth.mode === "header") {
    const name = auth.header_name ?? "";
    if (!name) return { field: "header_name", message: "自定义 Header 认证方式必须填写 Header 名称。" };
    if (/[^!#$%&'*+.^_`|~A-Za-z0-9-]/.test(name)) {
      return { field: "header_name", message: "Header 名称包含非法字符，仅允许标准 HTTP Header Token 字符。" };
    }
    if (reservedAuthenticationHeaders.has(name.toLowerCase())) {
      return { field: "header_name", message: `Header 名称「${name}」为系统保留或协议控制头，不能用于认证。` };
    }
    const prefix = auth.prefix ?? "";
    if (/^[ \t]|[\x00-\x08\x0a-\x1f\x7f]/.test(prefix)) {
      return { field: "prefix", message: "密钥前缀不能以空白字符开头，且不能包含控制字符。" };
    }
  }
  return undefined;
}

export function hasBearerMaterialWhitespace(material?: string): boolean {
  return !!material && /[ \t]/.test(material);
}

function concreteAuthShortLabel(auth?: Authentication | null): string {
  if (!auth || auth.mode === "inherit") return "未设默认认证";
  if (auth.mode === "bearer") return "Bearer";
  return auth.header_name?.trim() || "自定义 Header";
}

export function concreteAuthFullLabel(auth?: Authentication | null): string {
  if (!auth || auth.mode === "inherit") return "未设默认认证";
  if (auth.mode === "bearer") return "Authorization: Bearer";
  const name = auth.header_name?.trim() || "未填写 Header";
  const prefix = auth.prefix ? `，前缀 ${auth.prefix}` : "";
  return `Header: ${name}${prefix}`;
}

type ResolvedInterfaceAuth = {
  bound: boolean;
  inherited: boolean;
  resolved: boolean;
  concrete?: ConcreteAuthentication;
  issue?: EffectiveAuthenticationIssue | "incomplete_header";
  label: string;
  shortBadge: string;
  tone: "good" | "warn" | "danger" | "neutral";
};

export function effectiveAuthentication(
  upstream: Upstream | undefined,
  credential: Credential,
  family: Protocol,
): ResolvedInterfaceAuth {
  const auth = credential.authentication?.[family];
  const savedEff = credential.effective_authentication?.[family];

  if (!auth) {
    return {
      bound: false,
      inherited: false,
      resolved: false,
      label: "",
      shortBadge: "未绑定",
      tone: "neutral",
    };
  }

  if (auth.mode === "inherit") {
    if (upstream) {
      const conn = upstream.connections?.[family];
      if (!conn) {
        return {
          bound: true,
          inherited: true,
          resolved: false,
          issue: "missing_upstream_connection",
          label: "",
          shortBadge: "上游未配接口",
          tone: "warn",
        };
      }
      const def = conn.default_authentication;
      if (!def || def.mode === "inherit") {
        return {
          bound: true,
          inherited: true,
          resolved: false,
          issue: "missing_upstream_default",
          label: "",
          shortBadge: "缺默认认证",
          tone: "warn",
        };
      }
      const concreteDef: ConcreteAuthentication = def.mode === "bearer"
        ? { mode: "bearer" }
        : { mode: "header", header_name: def.header_name, prefix: def.prefix };
      if (concreteAuthError(concreteDef)) {
        return {
          bound: true,
          inherited: true,
          resolved: false,
          concrete: concreteDef,
          issue: "incomplete_header",
          label: concreteAuthShortLabel(concreteDef),
          shortBadge: "默认认证待补全",
          tone: "warn",
        };
      }
      const normDef = normalizeConcreteAuthentication(concreteDef)!;
      if (normDef.mode === "bearer") {
        const bearerConflict = credential.material
          ? hasBearerMaterialWhitespace(credential.material)
          : !!(savedEff?.inherited && savedEff.issue === "invalid_bearer_material");
        if (bearerConflict) {
          return {
            bound: true,
            inherited: true,
            resolved: false,
            concrete: normDef,
            issue: "invalid_bearer_material",
            label: "Bearer",
            shortBadge: "密钥不兼容",
            tone: "danger",
          };
        }
      }
      const label = concreteAuthShortLabel(normDef);
      return {
        bound: true,
        inherited: true,
        resolved: true,
        concrete: normDef,
        label,
        shortBadge: "继承 · " + label,
        tone: "good",
      };
    }

    if (savedEff) {
      if (savedEff.resolved && savedEff.mode) {
        const concrete: ConcreteAuthentication = savedEff.mode === "bearer"
          ? { mode: "bearer" }
          : { mode: "header", header_name: savedEff.header_name ?? "", prefix: savedEff.prefix ?? "" };
        if (concrete.mode === "bearer" && hasBearerMaterialWhitespace(credential.material)) {
          return {
            bound: true,
            inherited: true,
            resolved: false,
            concrete,
            issue: "invalid_bearer_material",
            label: "Bearer",
            shortBadge: "密钥不兼容",
            tone: "danger",
          };
        }
        const label = concreteAuthShortLabel(concrete);
        return {
          bound: true,
          inherited: true,
          resolved: true,
          concrete,
          label,
          shortBadge: "继承 · " + label,
          tone: "good",
        };
      }
      const issue = savedEff.issue ?? "missing_upstream_default";
      if (issue === "invalid_bearer_material") {
        return {
          bound: true,
          inherited: true,
          resolved: false,
          issue,
          label: "Bearer",
          shortBadge: "密钥不兼容",
          tone: "danger",
        };
      }
      if (issue === "missing_upstream_connection") {
        return {
          bound: true,
          inherited: true,
          resolved: false,
          issue,
          label: "",
          shortBadge: "上游未配接口",
          tone: "warn",
        };
      }
      return {
        bound: true,
        inherited: true,
        resolved: false,
        issue: "missing_upstream_default",
        label: "",
        shortBadge: "缺默认认证",
        tone: "warn",
      };
    }

    return {
      bound: true,
      inherited: true,
      resolved: false,
      label: "",
      shortBadge: "继承默认",
      tone: "neutral",
    };
  }

  const concreteAuth: ConcreteAuthentication = auth.mode === "bearer"
    ? { mode: "bearer" }
    : { mode: "header", header_name: auth.header_name, prefix: auth.prefix };
  if (concreteAuthError(concreteAuth)) {
    return {
      bound: true,
      inherited: false,
      resolved: false,
      concrete: concreteAuth,
      issue: "incomplete_header",
      label: concreteAuthShortLabel(concreteAuth),
      shortBadge: "认证待补全",
      tone: "warn",
    };
  }

  const normAuth = normalizeConcreteAuthentication(concreteAuth)!;
  if (normAuth.mode === "bearer") {
    const bearerConflict = credential.material
      ? hasBearerMaterialWhitespace(credential.material)
      : !!(savedEff && !savedEff.inherited && savedEff.issue === "invalid_bearer_material");
    if (bearerConflict) {
      return {
        bound: true,
        inherited: false,
        resolved: false,
        concrete: normAuth,
        issue: "invalid_bearer_material",
        label: "Bearer",
        shortBadge: "密钥不兼容",
        tone: "danger",
      };
    }
  }

  const label = concreteAuthShortLabel(normAuth);
  return {
    bound: true,
    inherited: false,
    resolved: true,
    concrete: normAuth,
    label,
    shortBadge: "覆盖 · " + label,
    tone: "good",
  };
}

type CredentialBindingSummary = {
  boundCount: number;
  resolvedCount: number;
  issueCount: number;
  missingDefaultCount: number;
  incompatibleMaterialCount: number;
  incompleteCount: number;
  missingConnectionCount: number;
  text: string;
};

export function credentialBindingSummary(credential: Credential, upstream?: Upstream): CredentialBindingSummary {
  let boundCount = 0;
  let resolvedCount = 0;
  let issueCount = 0;
  let missingDefaultCount = 0;
  let incompatibleMaterialCount = 0;
  let incompleteCount = 0;
  let missingConnectionCount = 0;

  for (const family of families) {
    const res = effectiveAuthentication(upstream, credential, family);
    if (!res.bound) continue;
    boundCount++;
    if (res.resolved) {
      resolvedCount++;
    } else if (res.issue) {
      issueCount++;
      if (res.issue === "missing_upstream_default") missingDefaultCount++;
      else if (res.issue === "invalid_bearer_material") incompatibleMaterialCount++;
      else if (res.issue === "incomplete_header") incompleteCount++;
      else if (res.issue === "missing_upstream_connection") missingConnectionCount++;
    }
  }

  let text: string;
  if (boundCount === 0) {
    text = "0 个接口已绑定";
  } else if (issueCount === 0) {
    text = `${boundCount} 个接口已绑定`;
  } else if (issueCount === missingDefaultCount) {
    text = `${boundCount} 个接口已绑定（${missingDefaultCount} 项待补默认认证）`;
  } else if (issueCount === incompatibleMaterialCount) {
    text = `${boundCount} 个接口已绑定（${incompatibleMaterialCount} 项密钥不兼容）`;
  } else if (issueCount === incompleteCount) {
    text = `${boundCount} 个接口已绑定（${incompleteCount} 项认证待补全）`;
  } else {
    text = `${boundCount} 个接口已绑定（${issueCount} 项认证待处理）`;
  }

  return {
    boundCount,
    resolvedCount,
    issueCount,
    missingDefaultCount,
    incompatibleMaterialCount,
    incompleteCount,
    missingConnectionCount,
    text,
  };
}

type Labels = TargetLabels;
type Condition = TargetConditionView;
type Selection = TargetRangeView;
type Dimension = TargetDimension;
type Effect = TargetEffect;
const transportFailures: Record<TransportError, string> = {
  connect: "连接建立失败",
  timeout: "连接或响应超时",
  write: "请求发送失败",
  response: "读取响应失败",
  other: "其他传输错误",
};
type TransportFailure = TransportError;
const allTransportFailures: TransportFailure[] = ["connect", "timeout", "write", "response", "other"];
const duplicateEligibleTransportFailures: TransportFailure[] = ["timeout", "write", "response", "other"];
const transportFailureDetails: Record<TransportFailure, { label: string; description: string; duplicateNote: string }> = {
  connect: {
    label: transportFailures.connect,
    description: "DNS、拨号、代理建连或认证失败",
    duplicateNote: "确认未发出，天然允许",
  },
  timeout: {
    label: transportFailures.timeout,
    description: "建连超时，或首包/非流式等待超时",
    duplicateNote: "发出后等待响应超时，勾选后才允许重发",
  },
  write: {
    label: transportFailures.write,
    description: "写入请求体过程中断连",
    duplicateNote: "发送请求体时断连，勾选后才允许重发",
  },
  response: {
    label: transportFailures.response,
    description: "等待响应头或首包前断连 / EOF",
    duplicateNote: "等待响应阶段断连，勾选后才允许重发",
  },
  other: {
    label: transportFailures.other,
    description: "TLS 握手失败等未归类异常",
    duplicateNote: "无法确认是否已发出，勾选后才允许重发",
  },
};
function isTransportFailure(value: string): value is TransportFailure {
  return Object.hasOwn(transportFailures, value);
}
function isRetryRuleMode(value: string | undefined): value is RetryRuleMode {
  return value === "failover_only" || value === "same_target_only" || value === "failover_first" || value === "same_target_first";
}
function isCapacityWaitMode(value: string | undefined): value is CapacityWaitMode {
  return value === "reject" || value === "wait_when_exhausted" || value === "wait_highest_priority";
}
const MAX_RETRY_RULES = 16;
const streamRetryDelayHint = "间隔为 0 时，流错误不会触发同上游重试。";
const retryModeOptions: { value: RetryRuleMode; label: string }[] = [
  { value: "failover_only", label: "仅切换其他候选" },
  { value: "failover_first", label: "优先切换其他候选，无候选时再同上游重试" },
  { value: "same_target_first", label: "优先同上游重试，达上限再切换其他候选" },
  { value: "same_target_only", label: "仅同上游重试（不切换其他候选）" },
];

function effectiveRetryMode(routing?: Routing): RetryRuleMode {
  return isRetryRuleMode(routing?.retry_mode) ? routing.retry_mode : "failover_only";
}

export const dimensions = { upstream: "上游接入", credential: "上游凭据" } as const;
const effects = { allow: "允许条件", exclude: "排除条件" } as const;
const dimensionKeys = Object.keys(dimensions) as Dimension[];
const effectKeys = Object.keys(effects) as Effect[];

export function nameOf(item: Item) {
  return item.display_name?.trim() || "#" + item.id;
}

export const newUpstream: Upstream = {
  id: "",
  display_name: "",
  default_base_url: null,
  enabled: true,
  labels: [],
  policy_bindings: [],
  proxy_id: null,
  connections: {},
  effective_connections: {},
  runtime_settings: {},
};
export const newCredential: Credential = {
  id: "",
  upstream_id: "",
  display_name: "",
  enabled: true,
  labels: [],
  policy_bindings: [],
  authentication: {},
  effective_authentication: {},
  model_access: {},
  material_set: false,
  material_fingerprint: "",
  concurrency_limit: 0,
  weight: 0,
  priority: 0,
};
export const newProfile: Profile = {
  id: "",
  display_name: "",
  policy_bindings: [],
  target_selection: {
    upstream: { allow_mode: "matching", allow: [], exclude: [] },
    credential: { allow_mode: "matching", allow: [], exclude: [] },
  },
  native_passthrough_mode: "disabled",
  routing: {},
};
export const newKey: GatewayKey = { id: "", display_name: "", enabled: true, request_profile_id: "" };

function property<T extends object, K extends keyof T>(object: T, key: K, value: T[K]): T {
  return { ...object, [key]: value };
}
function withKey<V>(record: Record<string, V> | undefined, key: string, value: V | undefined): Record<string, V> {
  const next = { ...record };
  if (value === undefined) delete next[key];
  else next[key] = value;
  return next;
}
function nested(marks: Marks, key: string): Marks {
  const value = marks[key];
  return typeof value === "object" && value !== null ? value : {};
}
function words(text: string) {
  return text.split(/[\s,，]+/u).filter(Boolean);
}

function normalizePolicyBindings(bindings?: PolicyBinding[]): PolicyBinding[] {
  return (bindings ?? []).map((item) => ({
    policy_id: item.policy_id,
    enabled: !!item.enabled,
    recovery_memory: !!item.recovery_memory,
  }));
}

export function upstreamPayload(value: Upstream): UpstreamConfig {
  const connections: Record<string, UpstreamConnectionInput> = {};
  for (const family of families) {
    const item = value.connections[family];
    if (!item) continue;
    const endpoints: Record<string, string> = {};
    for (const [operation, path] of Object.entries(item.endpoints ?? {})) {
      endpoints[operation] = path || endpointPaths[family]?.[operation] || "";
    }
    const defaultAuth = normalizeConcreteAuthentication(item.default_authentication);
    connections[family] = {
      ...(item.base_url !== null ? { base_url: item.base_url } : {}),
      ...(defaultAuth ? { default_authentication: defaultAuth } : {}),
      endpoints,
    };
  }
  return {
    display_name: value.display_name,
    labels: value.labels ?? [],
    policy_bindings: normalizePolicyBindings(value.policy_bindings),
    default_base_url: value.default_base_url || undefined,
    proxy_id: value.proxy_id || null,
    runtime_settings: value.runtime_settings,
    connections,
  };
}

export function patchUpstream(original: Upstream, edited: Upstream, marks: Marks): UpstreamEdit {
  const patch: UpstreamEdit = {};
  const displayName = change<string | null>(original.display_name, edited.display_name, marks.display_name);
  if (displayName) patch.display_name = displayName;
  const labels = change(original.labels, edited.labels, marks.labels);
  if (labels) patch.labels = labels;
  const runtimeSettings = change(original.runtime_settings, edited.runtime_settings, marks.runtime_settings);
  if (runtimeSettings) patch.runtime_settings = runtimeSettings;
  const policyBindings = change(
    normalizePolicyBindings(original.policy_bindings),
    normalizePolicyBindings(edited.policy_bindings),
    marks.policy_bindings,
  );
  if (policyBindings) patch.policy_bindings = policyBindings;
  const defaultAddress = change<string | null>(original.default_base_url || null, edited.default_base_url || null, marks.default_base_url);
  if (defaultAddress) patch.default_base_url = defaultAddress;
  const proxyId = change<string | null>(original.proxy_id ?? null, edited.proxy_id ?? null, marks.proxy_id);
  if (proxyId) patch.proxy_id = proxyId;

  const connections: Record<string, UpstreamConnectionEdit> = {};
  for (const family of families) {
    const earlier = original.connections?.[family];
    const later = edited.connections?.[family];
    const familyMarks = nested(nested(marks, "connections"), family);
    const base_url = change<string | null>(earlier?.base_url ?? null, later?.base_url ?? null, familyMarks.base_url);
    const default_authentication = change<UpstreamAuth | null>(
      normalizeConcreteAuthentication(earlier?.default_authentication),
      normalizeConcreteAuthentication(later?.default_authentication),
      familyMarks.default_authentication,
    );
    const endpoints: NonNullable<UpstreamConnectionEdit["endpoints"]> = {};
    for (const operation of Object.keys(endpointPaths[family])) {
      const endpointChange = change<string | null>(
        earlier?.endpoints?.[operation] ?? null,
        later?.endpoints && Object.hasOwn(later.endpoints, operation)
          ? later.endpoints[operation] || endpointPaths[family][operation]
          : null,
        nested(familyMarks, "endpoints")[operation],
      );
      if (endpointChange) endpoints[operation] = endpointChange;
    }
    const patchEntry: UpstreamConnectionEdit = {};
    if (base_url) patchEntry.base_url = base_url;
    if (default_authentication) patchEntry.default_authentication = default_authentication;
    if (Object.keys(endpoints).length) patchEntry.endpoints = endpoints;
    if (Object.keys(patchEntry).length) connections[family] = patchEntry;
  }
  if (Object.keys(connections).length) patch.connections = connections;
  return patch;
}

export function credentialPayload(value: Credential, includeUpstream = true): CredentialInput {
  const authentication: Record<string, UpstreamAuth> = {};
  for (const family of families) {
    const normalized = normalizeAuthentication(value.authentication?.[family]);
    if (normalized) authentication[family] = normalized;
  }
  return {
    ...(includeUpstream ? { upstream_id: value.upstream_id } : {}),
    display_name: value.display_name,
    labels: value.labels ?? [],
    policy_bindings: normalizePolicyBindings(value.policy_bindings),
    concurrency_limit: value.concurrency_limit,
    weight: value.weight,
    priority: value.priority,
    authentication,
    model_access: accessPayload(value.model_access),
    catalog_previews: value.catalog_previews,
    material: value.material ?? "",
  };
}

export function patchCredential(original: Credential, edited: Credential, marks: Marks): CredentialEditInput {
  const patch: CredentialEditInput = {};
  const displayName = change<string | null>(original.display_name, edited.display_name, marks.display_name);
  if (displayName) patch.display_name = displayName;
  const labels = change(original.labels, edited.labels, marks.labels);
  if (labels) patch.labels = labels;
  const concurrencyLimit = change(original.concurrency_limit, edited.concurrency_limit, marks.concurrency_limit);
  if (concurrencyLimit) patch.concurrency_limit = concurrencyLimit;
  const weight = change(original.weight, edited.weight, marks.weight);
  if (weight) patch.weight = weight;
  const priority = change(original.priority, edited.priority, marks.priority);
  if (priority) patch.priority = priority;
  const policyBindings = change(
    normalizePolicyBindings(original.policy_bindings),
    normalizePolicyBindings(edited.policy_bindings),
    marks.policy_bindings,
  );
  if (policyBindings) patch.policy_bindings = policyBindings;

  const authentication: NonNullable<CredentialEditInput["authentication"]> = {};
  for (const family of families) {
    const authChange = change<UpstreamAuth | null>(
      normalizeAuthentication(original.authentication?.[family]),
      normalizeAuthentication(edited.authentication?.[family]),
      nested(marks, "authentication")[family],
    );
    if (authChange) authentication[family] = authChange;
  }
  if (Object.keys(authentication).length) patch.authentication = authentication;

  const modelAccess = change(accessPayload(original.model_access), accessPayload(edited.model_access), marks.model_access);
  if (modelAccess) patch.model_access = modelAccess;
  if (edited.catalog_previews) patch.catalog_previews = edited.catalog_previews;

  if (edited.material) {
    const material = change<string>("", edited.material, marks.material);
    if (material) patch.material = material;
  }
  return patch;
}

export function modelAccessPayload({
  models, catalog_path, catalog_headers, catalog_query, catalog_filter, catalog_exclude, auto_update, response_scope,
}: ModelAccess): ModelAccessInput {
  return {
    models: models ?? [], catalog_path, catalog_headers, catalog_query, catalog_filter, response_scope,
    ...(catalog_filter ? { catalog_exclude, auto_update } : {}),
  };
}

function accessPayload(value: Record<string, ModelAccess> = {}): Record<string, ModelAccessInput> {
  const result: Record<string, ModelAccessInput> = {};
  for (const family of families) {
    const setting = value[family];
    if (setting) result[family] = modelAccessPayload(setting);
  }
  return result;
}

type StreamFailure = "rate_limit_exceeded" | "server_error";
const allStreamFailures: StreamFailure[] = ["rate_limit_exceeded", "server_error"];
function isStreamFailure(value: string): value is StreamFailure {
  return allStreamFailures.includes(value as StreamFailure);
}

function normalizeRetryRule(rule: RetryRule): RetryRule {
  const statuses = rule.statuses
    ? Array.from(new Set(rule.statuses.filter((code) => typeof code === "number" && !Number.isNaN(code))))
    : undefined;
  const transportErrors = rule.transport_errors
    ? Array.from(new Set(rule.transport_errors.map((item) => item.trim()).filter(isTransportFailure)))
    : undefined;
  const streamErrors = allStreamFailures.filter((code) => rule.stream_errors?.includes(code));
  const normalized: RetryRule = {
    ...(statuses && statuses.length > 0 ? { statuses } : {}),
    ...(transportErrors && transportErrors.length > 0 ? { transport_errors: transportErrors } : {}),
    ...(streamErrors.length > 0 ? { stream_errors: streamErrors } : {}),
    mode: rule.mode,
  };
  if (rule.mode !== "failover_only") {
    if (
      typeof rule.same_target_max_attempts === "number" &&
      !Number.isNaN(rule.same_target_max_attempts) &&
      rule.same_target_max_attempts > 0
    ) {
      normalized.same_target_max_attempts = rule.same_target_max_attempts;
    }
    if (
      typeof rule.same_target_retry_delay_ms === "number" &&
      !Number.isNaN(rule.same_target_retry_delay_ms)
    ) {
      normalized.same_target_retry_delay_ms = rule.same_target_retry_delay_ms;
    }
  }
  return normalized;
}

function routingPayload(routing?: Routing): Routing {
  if (!routing) return {};
  let next: Routing = routing;
  if (next.model_list_mode === "public_and_passthrough_models") {
    const { model_list_mode: _modelListMode, ...rest } = next;
    next = rest;
  }
  if (!next.capacity_wait_mode || next.capacity_wait_mode === "reject") {
    const {
      capacity_wait_mode: _capacityWaitMode,
      capacity_wait_timeout_ms: _capacityWaitTimeoutMs,
      capacity_wait_max_queue: _capacityWaitMaxQueue,
      ...rest
    } = next;
    next = rest;
  }
  const mode = effectiveRetryMode(next);
  if (mode === "failover_only") {
    const {
      retry_mode: _retryMode,
      same_target_max_attempts: _sameTargetMaxAttempts,
      same_target_retry_delay_ms: _sameTargetRetryDelayMs,
      ...rest
    } = next;
    next = rest;
  } else {
    next = { ...next, retry_mode: mode };
  }
  if (next.retry_rules !== undefined) {
    let normalizedRules = next.retry_rules.map(normalizeRetryRule);
    if (!next.allow_retries) {
      normalizedRules = normalizedRules.filter(
        (rule) => (rule.statuses?.length ?? 0) > 0 || (rule.transport_errors?.length ?? 0) > 0 || (rule.stream_errors?.length ?? 0) > 0,
      );
    }
    if (normalizedRules.length > 0) {
      next = { ...next, retry_rules: normalizedRules };
    } else {
      const { retry_rules: _retryRules, ...rest } = next;
      next = rest;
    }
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

function conditionInput(condition: Condition) {
  return {
    object_mode: condition.object_mode,
    object_ids: condition.object_ids ?? [],
    labels: condition.labels,
  };
}

export function profilePayload(value: Profile): ProfileCreateRequest {
  return {
    display_name: value.display_name,
    target_selection: {
      upstream: {
        allow_mode: value.target_selection.upstream.allow_mode,
        allow: (value.target_selection.upstream.allow ?? []).map(conditionInput),
        exclude: (value.target_selection.upstream.exclude ?? []).map(conditionInput),
      },
      credential: {
        allow_mode: value.target_selection.credential.allow_mode,
        allow: (value.target_selection.credential.allow ?? []).map(conditionInput),
        exclude: (value.target_selection.credential.exclude ?? []).map(conditionInput),
      },
    },
    native_passthrough_mode: value.native_passthrough_mode || "disabled",
    policy_bindings: normalizePolicyBindings(value.policy_bindings),
    routing: routingPayload(value.routing),
  };
}

export function profileConditions(profile: Profile) {
  return dimensionKeys.flatMap((dimension) => effectKeys.flatMap((effect) =>
    (profile.target_selection[dimension][effect] ?? []).map((input) => ({ dimension, effect, input }))));
}

export function patchProfile(original: Profile, edited: Profile, marks: Marks): ProfilePatchRequest {
  const earlier = profileConditions(original);
  const later = profileConditions(edited);
  const getObjects = (condition: Condition): TargetObjectEdit => ({ mode: condition.object_mode, ids: condition.object_ids ?? [] });
  const add: TargetConditionAdd[] = later
    .filter(({ input }) => !input.id)
    .map(({ dimension, effect, input }) => ({ dimension, effect, input: conditionInput(input) }));
  const deleted = earlier.flatMap(({ input }) =>
    input.id && !later.some((entry) => entry.input.id === input.id) ? [input.id] : []);
  const edit: NonNullable<ProfilePatchRequest["edit_conditions"]> = {};
  for (const { input } of later) {
    const old = earlier.find((entry) => entry.input.id && entry.input.id === input.id)?.input;
    if (!old || !input.id) continue;
    const conditionMarks = nested(nested(marks, "conditions"), input.id);
    const objects = change<TargetObjectEdit>(getObjects(old), getObjects(input), conditionMarks.objects);
    const labels = change<TargetLabelsInput | null>(old.labels, input.labels, conditionMarks.labels);
    if (objects || labels) {
      const conditionPatch: TargetConditionPatch = {};
      if (objects) conditionPatch.objects = objects;
      if (labels) conditionPatch.labels = labels;
      edit[input.id] = conditionPatch;
    }
  }
  const patch: ProfilePatchRequest = {};
  const displayName = change<string | null>(original.display_name, edited.display_name, marks.display_name);
  if (displayName) patch.display_name = displayName;
  const nativePassthroughMode = change(
    original.native_passthrough_mode,
    edited.native_passthrough_mode,
    marks.native_passthrough_mode,
  );
  if (nativePassthroughMode) patch.native_passthrough_mode = nativePassthroughMode;
  const policyBindings = change(
    normalizePolicyBindings(original.policy_bindings),
    normalizePolicyBindings(edited.policy_bindings),
    marks.policy_bindings,
  );
  if (policyBindings) patch.policy_bindings = policyBindings;
  const routingChange = change(routingPayload(original.routing), routingPayload(edited.routing), marks.routing);
  if (routingChange) patch.routing = routingChange;
  const upstreamAllowMode = change(
    original.target_selection.upstream.allow_mode,
    edited.target_selection.upstream.allow_mode,
    marks.upstream_allow_mode,
  );
  if (upstreamAllowMode) patch.upstream_allow_mode = upstreamAllowMode;
  const credentialAllowMode = change(
    original.target_selection.credential.allow_mode,
    edited.target_selection.credential.allow_mode,
    marks.credential_allow_mode,
  );
  if (credentialAllowMode) patch.credential_allow_mode = credentialAllowMode;
  if (add.length) patch.add_conditions = add;
  if (deleted.length) patch.delete_conditions = deleted;
  if (Object.keys(edit).length) patch.edit_conditions = edit;
  return patch;
}

export function keyPayload(value: GatewayKey): GatewayKeyCreateRequest {
  return { display_name: value.display_name, request_profile_id: value.request_profile_id };
}

export function patchKey(original: GatewayKey, edited: GatewayKey, marks: Marks): GatewayKeyPatchRequest {
  const patch: GatewayKeyPatchRequest = {};
  const displayName = change<string | null>(original.display_name, edited.display_name, marks.display_name);
  if (displayName) patch.display_name = displayName;
  const requestProfileId = change(original.request_profile_id, edited.request_profile_id, marks.request_profile_id);
  if (requestProfileId) patch.request_profile_id = requestProfileId;
  return patch;
}

type EditorProps<T> = { value: T; onChange: (value: T) => void };
export function Identity<T extends ConfigItem>({ value, onChange, showLabels = false }: EditorProps<T> & { showLabels?: boolean }) {
  return <div className={showLabels ? "form-grid" : undefined}>
    <Field label="显示名称">
      <input data-field="display_name" placeholder="可选，便于在列表与关联处识别" value={value.display_name ?? ""}
        onChange={(event) => onChange({ ...value, display_name: event.target.value } as T)} />
    </Field>
    {showLabels && (
      <LabelPillsInput
        label="标签"
        hint="输入标签按回车或逗号添加，标签内部可包含空格。"
        values={value.labels ?? []}
        onChange={(labels) => onChange({ ...value, labels } as T)}
      />
    )}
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
 * Structured HTTP status code tag pills input (400–599).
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
      setInputValidity(`「${invalidTokens[0]}」不是有效的 400–599 HTTP 错误状态码。`);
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
            className="badge-remove"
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

function effectiveBaseURL(value: Upstream, family: Protocol) {
  const connection = value.connections?.[family];
  if (!connection || connection.base_url === null) return "";
  return connection.base_url || value.default_base_url || "";
}

type FieldProblem = { field?: string; message?: string; line?: number; column?: number; code?: string; details?: ProblemDetails };

export function UpstreamFields({ value, onChange, interfaceCredentials, section, fieldPrefix = "", problem }: EditorProps<Upstream> & {
  interfaceCredentials?: (family: Protocol) => ReactNode;
  section?: "basics" | "connections";
  fieldPrefix?: string;
  problem?: FieldProblem;
}) {
  const [original] = useState(value);
  const [adding, setAdding] = useState(false);
  const [familyToAdd, setFamilyToAdd] = useState<Protocol>();
  const [open, setOpen] = useState<Protocol>();
  const [dismissedProblem, setDismissedProblem] = useState<FieldProblem>();
  const proxySelectId = useId();
  const proxySelectRef = useRef<HTMLSelectElement>(null);
  const connectionsRef = useRef<HTMLFieldSetElement>(null);
  const proxies = useQuery({
    ...proxiesQuery(),
    enabled: section !== "connections",
  });
  const normalizedPrefix = fieldPrefix && !fieldPrefix.endsWith(".") ? fieldPrefix + "." : fieldPrefix;
  const proxyFieldName = normalizedPrefix + "proxy_id";
  const activeProblem = problem && problem !== dismissedProblem ? problem : undefined;
  const proxyProblemMatch = activeProblem?.field === proxyFieldName;
  const proxyReason = activeProblem?.details?.reason;
  const proxyError = proxyProblemMatch
    ? (proxyReason === "proxy_not_found"
      ? "所选出站代理不存在或已被删除，请重新选择网络出口。"
      : proxyReason === "invalid_proxy_id"
        ? "所选出站代理编号格式无效。"
        : (translateErrorMessage(activeProblem?.message) || "网络出口配置无效，请重新选择出站代理。"))
    : undefined;
  const currentProxyId = value.proxy_id ?? "";
  const proxyList = proxies.data ?? [];

  useEffect(() => {
    const select = proxySelectRef.current;
    if (!proxyError || !select || select.closest("[hidden]")) return;
    select.focus();
  }, [proxyError, activeProblem]);

  useEffect(() => {
    const scope = connectionsRef.current;
    const requestedField = activeProblem?.field;
    if (!requestedField || !scope || scope.closest("[hidden]")) return;
    const connPrefix = normalizedPrefix + "connections.";
    if (!requestedField.startsWith(connPrefix)) return;
    const target = Array.from(scope.querySelectorAll<HTMLElement>("[data-field]"))
      .filter((element) => requestedField === element.dataset.field || requestedField.startsWith(element.dataset.field + "."))
      .sort((left, right) => (right.dataset.field?.length ?? 0) - (left.dataset.field?.length ?? 0))[0];
    if (!target) return;
    for (let detail = target.closest("details"); detail; detail = detail.parentElement?.closest("details") ?? null) {
      detail.open = true;
    }
    target.focus();
  }, [activeProblem, normalizedPrefix]);

  function update(family: Protocol, connection: Connection | undefined) {
    onChange({ ...value, connections: withKey(value.connections, family, connection) });
  }
  const inheriting = families.filter((family) => value.connections?.[family]?.base_url === "");
  const unused = families.filter((family) => !value.connections?.[family]);
  const choice = familyToAdd && unused.includes(familyToAdd) ? familyToAdd : unused[0];
  return <>
    {section !== "connections" && <>
    <Identity value={value} onChange={(next) => onChange({ ...value, ...next })} showLabels />
    <PolicyBindingsEditor
      value={value.policy_bindings ?? []}
      onChange={(policy_bindings) => onChange({ ...value, policy_bindings })}
      fieldPrefix={normalizedPrefix}
      problem={problem}
    />
    <div className="form-grid">
      <Field label="公共默认 Base URL" hint={inheriting.length
        ? "修改此地址会影响 " + inheriting.map((family) => protocols[family]).join("、") + "。"
        : "启用接口后，可选择继承此地址或填写接口自己的地址。"}>
        <input data-field={normalizedPrefix + "default_base_url"} type="url" placeholder="https://api.example.com" value={value.default_base_url ?? ""} onChange={(event) =>
          onChange({ ...value, default_base_url: event.target.value })} />
      </Field>
      <Field
        label="网络出口"
        labelExtra={
          <Link className="inline-flex items-center gap-0.5 text-xs font-normal text-muted-foreground hover:text-foreground" to="/$category" params={{ category: "proxies" }}>
            管理出站代理 <ArrowUpRight size={12} aria-hidden />
          </Link>
        }
        hint="默认直连并忽略进程环境代理；绑定出站代理后，代理故障不会回退直连。"
        error={proxyError || (proxies.error ? `代理列表读取失败：${translateErrorMessage(proxies.error.message)}` : undefined)}
      >
        <select
          id={proxySelectId}
          ref={proxySelectRef}
          data-field={proxyFieldName}
          aria-invalid={!!proxyError || undefined}
          value={currentProxyId}
          onChange={(event) => {
            if (problem) setDismissedProblem(problem);
            const nextId = event.target.value;
            if (nextId) {
              onChange({ ...value, proxy_id: nextId });
            } else if (Object.hasOwn(original, "proxy_id")) {
              onChange({ ...value, proxy_id: null });
            } else {
              const { proxy_id: _omitted, ...rest } = value;
              onChange(rest);
            }
          }}
        >
          <option value="">直连（忽略环境代理）</option>
          {currentProxyId && !proxyList.some((item) => item.id === currentProxyId) && (
            <option value={currentProxyId}>
              #{currentProxyId}{proxies.isPending ? "（读取中…）" : "（当前已选代理）"}
            </option>
          )}
          {proxyList.map((proxy) => (
            <option key={proxy.id} value={proxy.id}>
              {proxy.display_name?.trim()
                ? `#${proxy.id} ${proxy.display_name.trim()}（${proxy.url}）`
                : `#${proxy.id} ${proxy.url}`}
            </option>
          ))}
        </select>
      </Field>
    </div>
    <UpstreamRuntimeFields value={value.runtime_settings ?? {}}
      onChange={(runtime_settings) => onChange({ ...value, runtime_settings })} />
    </>}
    {section !== "basics" &&
    <fieldset ref={connectionsRef} className="form-fieldset"><legend>原生协议接口</legend>
      {unused.length > 0 && <div className="form-actions">
        {adding ? <>
          <select aria-label="选择要添加的原生接口" className="max-w-60" value={choice} onChange={(event) => setFamilyToAdd(event.target.value as Protocol)}>
            {unused.map((family) => <option key={family} value={family}>{protocols[family]}</option>)}
          </select>
          <Button onClick={() => {
            update(choice, {
              base_url: value.default_base_url ? "" : null,
              default_authentication: { ...standardDefaultAuthentication[choice] },
              endpoints: {},
            });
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
        const allEndpoints = Object.entries(endpointPaths[family]);
        const versionGroups: { version: string; entries: [string, string][] }[] = [];
        for (const entry of allEndpoints) {
          const [version] = entry[0].split("/");
          let group = versionGroups.find((candidate) => candidate.version === version);
          if (!group) {
            group = { version, entries: [] };
            versionGroups.push(group);
          }
          group.entries.push(entry);
        }
        const endpointCount = Object.keys(item.endpoints ?? {}).length;
        const baseURL = effectiveBaseURL(value, family);
        const defaultAuth = item.default_authentication ?? undefined;
        const defaultAuthField = normalizedPrefix + "connections." + family + ".default_authentication";
        const defaultAuthErr = defaultAuth ? concreteAuthError(defaultAuth) : undefined;
        const headerNameProblem = activeProblem?.field === defaultAuthField + ".header_name" || activeProblem?.field === defaultAuthField;
        const prefixProblem = activeProblem?.field === defaultAuthField + ".prefix";
        const headerNameError = defaultAuth?.mode === "header"
          ? ((defaultAuth.header_name ?? "") !== "" && defaultAuthErr?.field === "header_name"
            ? defaultAuthErr.message
            : headerNameProblem && defaultAuthErr?.field === "header_name"
              ? defaultAuthErr.message
              : undefined)
          : undefined;
        const prefixError = defaultAuth?.mode === "header" && defaultAuthErr?.field === "prefix"
          ? defaultAuthErr.message
          : (prefixProblem ? translateErrorMessage(activeProblem?.message) || "密钥前缀格式无效。" : undefined);
        const authSummary = defaultAuth ? "默认 " + concreteAuthShortLabel(defaultAuth) : "未设默认认证";
        const hasConfiguredDetails = endpointCount > 0 || !!item.base_url || !!defaultAuth;
        return <ProtocolDetails key={family} name={protocols[family]} summary={`已启 ${endpointCount} / ${allEndpoints.length} 个操作端点 · ${authSummary}`} initialOpen={open === family}>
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
          {mode === "override" && <Field label="接口覆盖 Base URL"><input data-field={normalizedPrefix + "connections." + family + ".base_url"} type="url" placeholder="https://"
            value={item.base_url ?? ""} onChange={(event) => update(family, { ...item, base_url: event.target.value || null })} /></Field>}
          <div className="upstream-default-auth">
            <Field
              label="接口默认认证"
              hint="绑定此接口且选择「继承」的所属凭据将自动采用此认证方式；留空则由各凭据单独配置。"
            >
              <select
                className="max-w-sm"
                data-field={defaultAuthField}
                value={defaultAuth?.mode ?? ""}
                onChange={(event) => {
                  if (problem) setDismissedProblem(problem);
                  const nextMode = event.target.value as ConcreteAuthentication["mode"] | "";
                  if (!nextMode) {
                    const { default_authentication: _omitted, ...rest } = item;
                    update(family, rest);
                  } else if (nextMode === "bearer") {
                    update(family, { ...item, default_authentication: { mode: "bearer" } });
                  } else {
                    const std = standardDefaultAuthentication[family];
                    const seeded: ConcreteAuthentication = std.mode === "header"
                      ? { mode: "header", header_name: std.header_name ?? "", prefix: std.prefix ?? "" }
                      : { mode: "header", header_name: "", prefix: "" };
                    update(family, { ...item, default_authentication: seeded });
                  }
                }}
              >
                <option value="">未设默认认证（由凭据单独配置）</option>
                <option value="bearer">Authorization: Bearer</option>
                <option value="header">自定义 HTTP Header</option>
              </select>
            </Field>
            {defaultAuth?.mode === "header" && (
              <div className="form-grid">
                <Field label="Header 名称" error={headerNameError}>
                  <input
                    data-field={defaultAuthField + ".header_name"}
                    aria-invalid={!!headerNameError || undefined}
                    placeholder={family === "gemini" ? "例如 x-goog-api-key" : "例如 x-api-key"}
                    value={defaultAuth.header_name ?? ""}
                    onChange={(event) => {
                      if (problem) setDismissedProblem(problem);
                      update(family, {
                        ...item,
                        default_authentication: { mode: "header", header_name: event.target.value, prefix: defaultAuth.prefix ?? "" },
                      });
                    }}
                  />
                </Field>
                <Field label="密钥前缀（可选）" error={prefixError}>
                  <input
                    data-field={defaultAuthField + ".prefix"}
                    aria-invalid={!!prefixError || undefined}
                    placeholder="留空直接发送 API 密钥原文"
                    value={defaultAuth.prefix ?? ""}
                    onChange={(event) => {
                      if (problem) setDismissedProblem(problem);
                      update(family, {
                        ...item,
                        default_authentication: { mode: "header", header_name: defaultAuth.header_name ?? "", prefix: event.target.value },
                      });
                    }}
                  />
                </Field>
              </div>
            )}
          </div>
          <div className="operation-fields">
            {versionGroups.map((group) => {
              const groupEnabledCount = group.entries.filter(([operation]) => item.endpoints && Object.hasOwn(item.endpoints, operation)).length;
              return (
                <div key={group.version} className="operation-group">
                  <div className="operation-group-head">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-semibold text-foreground">操作端点</span>
                      <span className="id-pill">{group.version}</span>
                      <span className="mono-num text-muted-foreground">已启 {groupEnabledCount} / {group.entries.length}</span>
                    </div>
                    <div className="flex flex-wrap items-center gap-1">
                      {groupEnabledCount < group.entries.length && (
                        <Button
                          variant="quiet"
                          size="xs"
                          onClick={() => {
                            const endpoints = { ...item.endpoints };
                            for (const [operation] of group.entries) {
                              if (!Object.hasOwn(endpoints, operation)) endpoints[operation] = "";
                            }
                            update(family, { ...item, endpoints });
                          }}
                        >
                          全选 {group.version}
                        </Button>
                      )}
                      {groupEnabledCount > 0 && (
                        <Button
                          variant="quiet"
                          size="xs"
                          onClick={() => {
                            const endpoints = { ...item.endpoints };
                            for (const [operation] of group.entries) delete endpoints[operation];
                            update(family, { ...item, endpoints });
                          }}
                        >
                          清空
                        </Button>
                      )}
                    </div>
                  </div>
                  <div className="grid gap-2.5">
                    {group.entries.map(([operation, standardPath]) => {
                      const [version, name] = operation.split("/");
                      const opLabel = operationNames[name] ?? name;
                      const path = item.endpoints?.[operation];
                      const saved = original.effective_connections?.[family];
                      const savedURL = saved?.base_url === baseURL && original.connections?.[family]?.endpoints?.[operation] === path
                        ? saved?.urls[operation] : undefined;
                      return <EndpointPathField key={operation} label={opLabel} version={version} value={path}
                        field={normalizedPrefix + "connections." + family + ".endpoints." + operation} baseURL={baseURL} standardPath={standardPath}
                        savedURL={savedURL} onChange={(next) => {
                          const endpoints = { ...item.endpoints };
                          if (next === undefined) delete endpoints[operation];
                          else endpoints[operation] = next;
                          update(family, { ...item, endpoints });
                        }} />;
                    })}
                  </div>
                </div>
              );
            })}
          </div>
          {interfaceCredentials?.(family)}
          <div>
            {hasConfiguredDetails ? (
              <Confirm
                dangerous={false}
                label="移除此接口"
                title={"移除 " + protocols[family] + " 接口配置"}
                confirmLabel="确认移除"
                description="将从当前上游草稿中移除该接口的地址、默认认证与已选操作端点（保存上游后正式生效）。"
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

function EndpointPathField({ label, version, field, value, onChange, baseURL, standardPath, savedURL }: EditorProps<string | undefined> & {
  label: string; version: string; field: string; baseURL: string; standardPath: string; savedURL?: string;
}) {
  const enabled = value !== undefined;
  const [previousPath, setPreviousPath] = useState(value ?? "");
  const resolved = value || standardPath;
  return <div className="operation-field">
    <Checkbox label={<span className="min-w-0 leading-snug">{label}</span>} checked={enabled} onChange={(checked) => {
      if (!checked) setPreviousPath(value ?? "");
      onChange(checked ? previousPath : undefined);
    }} />
    <div className="grid min-w-0 gap-1">
      <input data-field={field} aria-label={`${label} (${version}) 端点路径`} className="font-mono" value={value ?? previousPath} disabled={!enabled}
        placeholder={standardPath} onChange={(event) => onChange(event.target.value)} />
      {enabled && baseURL && <p className="text-xs text-muted-foreground">
        出站地址 <code className="break-all">{savedURL ?? baseURL.replace(/\/$/, "") + "/" + resolved.replace(/^\//, "")}</code>
      </p>}
    </div>
  </div>;
}

function LimitInput({ label, value, onChange, max = 100000, hint = "留空或填 0 表示不限。", placeholder }: EditorProps<number | undefined> & { label: string; max?: number; hint?: string; placeholder?: string }) {
  return <Field label={label} hint={hint}>
    <input type="number" min="0" max={max} step="1" placeholder={placeholder} className="mono-num" value={value ?? ""} onChange={(event) =>
      onChange(event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber)} />
  </Field>;
}

function UpstreamRuntimeFields({ value, onChange }: EditorProps<UpstreamRuntime>) {
  return <fieldset className="form-fieldset"><legend>调度权重、并发限制与故障冷却</legend>
    <div className="form-grid">
      <LimitInput label="默认权重" max={1_000_000} placeholder="1" hint="全局默认分流权重（1–1,000,000）；留空或填 0 按 1 处理，可在请求配置中按需覆盖。"
        value={value.weight} onChange={(weight) => onChange({ ...value, weight })} />
      <LimitInput label="默认优先级" max={1_000_000_000} placeholder="0" hint="整数优先级主备层级（非负整数，数值越大越优先）；留空默认 0，可在请求配置中按需覆盖。"
        value={value.priority} onChange={(priority) => onChange({ ...value, priority })} />
    </div>
    <div className="form-grid">
      <LimitInput label="并发请求上限" hint="限制同时进行中的请求数；留空或填 0 表示不限。" value={value.concurrency_limit} onChange={(concurrency_limit) => onChange({ ...value, concurrency_limit })} />
      <LimitInput label="冷却持续时长（毫秒）" max={86_400_000} hint="留空或填 0 表示不启用自动冷却。" value={value.cooldown_ms} onChange={(cooldown_ms) => onChange({ ...value, cooldown_ms })} />
    </div>
    <StatusCodeTagsInput
      label="触发冷却的 HTTP 状态码"
      hint="输入 400–599 状态码按回车添加；命中后在冷却期内暂停优先选用该上游。"
      value={value.cooldown_statuses}
      onChange={(cooldown_statuses) => onChange({ ...value, cooldown_statuses })}
    />
    <Checkbox label="网络传输失败时也触发冷却" checked={!!value.cooldown_transport_failure}
      onChange={(cooldown_transport_failure) => onChange({ ...value, cooldown_transport_failure })} />
  </fieldset>;
}

function ResourcePicker({ category, label, value, onChange }: EditorProps<string> & {
  category: "upstreams" | "request-profiles";
  label: string;
}) {
  const resource = useQuery(resourceListQuery(category));
  return <Field label={label} error={resource.error ? translateErrorMessage(resource.error.message) || "列表读取失败，请稍后重试" : undefined}>
    <select required value={value} onChange={(event) => onChange(event.target.value)} disabled={resource.isPending}>
      <option value="">{resource.isPending ? "正在读取…" : "请选择…"}</option>
      {value && !resource.data?.some((item) => item.id === value) && <option value={value}>#{value}</option>}
      {resource.data?.map((item) => <option key={item.id} value={item.id}>{nameOf(item)} · #{item.id}</option>)}
    </select>
  </Field>;
}

const MAX_POLICY_BINDINGS = 8;

function parsePolicyBindingError(field?: string, prefix = ""): { listError: boolean; itemIndex?: number } {
  if (!field) return { listError: false };
  let rel = field;
  if (prefix) {
    if (!rel.startsWith(prefix)) return { listError: false };
    rel = rel.slice(prefix.length);
  } else {
    rel = rel.replace(/^(upstream|credential)\./, "");
  }
  if (rel === "policy_bindings") return { listError: true };
  const match = /^policy_bindings\.(\d+)(?:\.(.+))?$/.exec(rel);
  if (match) return { listError: false, itemIndex: Number(match[1]) };
  return { listError: false };
}

function PolicyBindingsEditor({
  value,
  onChange,
  fieldPrefix = "",
  problem,
}: EditorProps<PolicyBinding[]> & {
  fieldPrefix?: string;
  problem?: FieldProblem;
}) {
  const headingId = useId();
  const policies = useQuery(policiesQuery());
  const [keyword, setKeyword] = useState("");
  const [selectedId, setSelectedId] = useState("");
  const [dismissedProblem, setDismissedProblem] = useState<FieldProblem>();
  const containerRef = useRef<HTMLElement>(null);

  const list = policies.data ?? [];
  const policyById = useMemo(() => new Map(list.map((item) => [item.id, item])), [list]);
  const boundIds = useMemo(() => new Set(value.map((item) => item.policy_id)), [value]);
  const needle = keyword.trim().toLowerCase();
  const matchesPolicy = (item: Item) =>
    item.id.toLowerCase().includes(needle) ||
    ("#" + item.id).toLowerCase().includes(needle) ||
    nameOf(item).toLowerCase().includes(needle);
  const candidates = useMemo(() => list.filter((item) => {
    if (boundIds.has(item.id)) return false;
    if (!needle) return true;
    return matchesPolicy(item);
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }), [list, boundIds, needle]);
  const hasMatchedBound = !!needle && list.some((item) => boundIds.has(item.id) && matchesPolicy(item));

  const atLimit = value.length >= MAX_POLICY_BINDINGS;
  const activeCandidateId = candidates.some((item) => item.id === selectedId) ? selectedId : (candidates[0]?.id ?? "");
  const activeProblem = problem && problem !== dismissedProblem ? problem : undefined;
  const { listError, itemIndex } = parsePolicyBindingError(activeProblem?.field, fieldPrefix);
  const listFieldName = fieldPrefix + "policy_bindings";

  useEffect(() => {
    const scope = containerRef.current;
    if (!scope || scope.closest("[hidden]") || (!listError && itemIndex === undefined)) return;
    for (let detail = scope.closest("details"); detail; detail = detail.parentElement?.closest("details") ?? null) {
      detail.open = true;
    }
    const targetField = itemIndex !== undefined ? `${listFieldName}.${itemIndex}.policy_id` : listFieldName;
    const target =
      scope.querySelector<HTMLElement>(`[data-field="${targetField}"]`) ??
      scope.querySelector<HTMLElement>(`[data-field="${listFieldName}"]`);
    target?.focus();
  }, [listError, itemIndex, listFieldName, activeProblem]);

  function updateBindings(next: PolicyBinding[]) {
    if (problem) setDismissedProblem(problem);
    onChange(next);
  }

  function addPolicy(policyId: string) {
    if (!policyId || atLimit || boundIds.has(policyId)) return;
    updateBindings([...value, { policy_id: policyId, enabled: true, recovery_memory: false }]);
    setKeyword("");
    setSelectedId("");
  }

  function updateAt(index: number, patch: Partial<PolicyBinding>) {
    updateBindings(value.map((item, idx) => (idx === index ? { ...item, ...patch } : item)));
  }

  function move(from: number, to: number) {
    if (to < 0 || to >= value.length || from === to) return;
    const ordered = [...value];
    [ordered[from], ordered[to]] = [ordered[to], ordered[from]];
    updateBindings(ordered);
  }

  function removeAt(index: number) {
    updateBindings(value.filter((_, idx) => idx !== index));
  }

  const translated = translateErrorMessage(activeProblem?.message);
  const errorDetail = activeProblem?.line
    ? `${translated || "策略校验失败"}（第 ${activeProblem.line} 行，第 ${activeProblem.column ?? 1} 列）`
    : (translated || "策略挂接配置无效");

  return (
    <section ref={containerRef} aria-labelledby={headingId} className="form-fieldset">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id={headingId} className="text-[13.5px] font-semibold">策略挂接</h3>
        <div className="flex flex-wrap items-center gap-1.5">
          <span className={"mono-num text-xs " + (atLimit ? "font-medium text-warn" : "text-muted-foreground")}>
            {value.length} / {MAX_POLICY_BINDINGS}
          </span>
          {atLimit && <Badge tone="warn" size="sm">已达上限</Badge>}
        </div>
      </div>

      <div
        data-field={listFieldName}
        tabIndex={-1}
        aria-invalid={listError || undefined}
        className={
          "grid gap-2.5 rounded-[8px] border p-3 " +
          (listError ? "border-[var(--danger-fg)] bg-[var(--danger-bg)]" : "border-border bg-muted/20")
        }
      >
        {value.length === 0 ? (
          <p className="text-xs text-muted-foreground">未挂接策略</p>
        ) : (
          <ol className="grid gap-2" aria-label="已挂接策略顺序列表">
            {value.map((binding, index) => {
              const info = policyById.get(binding.policy_id);
              const title = info?.display_name?.trim();
              const hasItemError = itemIndex === index;
              const itemFieldName = `${listFieldName}.${index}.policy_id`;
              return (
                <li
                  key={binding.policy_id}
                  data-field={itemFieldName}
                  tabIndex={-1}
                  aria-invalid={hasItemError || undefined}
                  className={
                    "grid gap-2 rounded-[7px] border px-3 py-2.5 text-xs transition-colors " +
                    (hasItemError
                      ? "border-[var(--danger-fg)] bg-[var(--danger-bg)]"
                      : binding.enabled
                        ? "border-border bg-card"
                        : "border-dashed border-border bg-muted/55")
                  }
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex min-w-0 flex-wrap items-center gap-1.5">
                      <span className="mono-num font-medium text-muted-foreground">第 {index + 1} 项</span>
                      {title ? (
                        <span className={"min-w-0 max-w-full font-medium break-words " + (binding.enabled ? "text-foreground" : "text-muted-foreground")}>
                          {title}
                        </span>
                      ) : (
                        <span className="text-muted-foreground">策略</span>
                      )}
                      <IdPill id={binding.policy_id} />
                      <Badge tone={binding.enabled ? "good" : "neutral"} dot={binding.enabled}>
                        {binding.enabled ? "已启用" : "已停用"}
                      </Badge>
                    </div>
                    <div className="flex flex-wrap items-center gap-1">
                      <Button
                        variant="quiet"
                        size="xs"
                        disabled={index === 0}
                        aria-label={`上移第 ${index + 1} 项`}
                        onClick={() => move(index, index - 1)}
                      >
                        <ArrowUp size={13} />上移
                      </Button>
                      <Button
                        variant="quiet"
                        size="xs"
                        disabled={index + 1 === value.length}
                        aria-label={`下移第 ${index + 1} 项`}
                        onClick={() => move(index, index + 1)}
                      >
                        <ArrowDown size={13} />下移
                      </Button>
                      <Button
                        variant="quiet-danger"
                        size="xs"
                        aria-label={`移除第 ${index + 1} 项`}
                        onClick={() => removeAt(index)}
                      >
                        <X size={13} />移除
                      </Button>
                    </div>
                  </div>

                  <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5">
                    <label className="inline-flex cursor-pointer items-center gap-1.5 text-xs text-foreground">
                      <input
                        type="checkbox"
                        checked={binding.enabled}
                        aria-label={`启用第 ${index + 1} 项策略`}
                        onChange={(event) => updateAt(index, { enabled: event.target.checked })}
                      />
                      <span>启用</span>
                    </label>
                    <div className="inline-flex items-center gap-1">
                      <label className="inline-flex cursor-pointer items-center gap-1.5 text-xs text-foreground">
                        <input
                          type="checkbox"
                          checked={binding.recovery_memory}
                          aria-label={`第 ${index + 1} 项启用恢复记忆`}
                          onChange={(event) => updateAt(index, { recovery_memory: event.target.checked })}
                        />
                        <span>恢复记忆</span>
                      </label>
                      <HelpTip text="开启后，策略可记住该上游的参数兼容情况，后续请求自动避开已知错误" />
                    </div>
                  </div>

                  {hasItemError && (
                    <p role="alert" className="field-error">
                      第 {index + 1} 项：{errorDetail}
                    </p>
                  )}
                </li>
              );
            })}
          </ol>
        )}

        <div className="flex flex-wrap items-center gap-2 pt-0.5">
          <label className="relative flex min-w-0 max-w-full flex-[1_1_9rem] items-center">
            <Search size={14} className="pointer-events-none absolute left-2.5 text-muted-foreground" aria-hidden />
            <input
              type="search"
              data-tag-input="true"
              aria-label="筛选策略名称或编号"
              disabled={atLimit || policies.isPending || policies.isError}
              className="pl-8 text-xs"
              placeholder={atLimit ? "已满 8 项" : "按名称或编号筛选…"}
              value={keyword}
              onChange={(event) => setKeyword(event.target.value)}
              onKeyDownCapture={(event) => {
                if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                  event.preventDefault();
                  event.stopPropagation();
                  if (activeCandidateId) addPolicy(activeCandidateId);
                }
              }}
            />
          </label>

          <select
            aria-label="选择要添加的策略"
            className="min-w-0 max-w-full flex-[1_1_11rem] text-xs"
            disabled={atLimit || policies.isPending || policies.isError || candidates.length === 0}
            value={activeCandidateId}
            onChange={(event) => setSelectedId(event.target.value)}
          >
            {policies.isPending && <option value="">读取策略中…</option>}
            {policies.isError && <option value="">策略读取失败</option>}
            {!policies.isPending && !policies.isError && candidates.length === 0 && (
              <option value="">
                {atLimit
                  ? "已达 8 项上限"
                  : list.length === 0
                    ? "暂无可用策略"
                    : needle
                      ? (hasMatchedBound ? "匹配策略已挂接" : "无匹配策略")
                      : "全部策略已挂接"}
              </option>
            )}
            {candidates.map((item) => (
              <option key={item.id} value={item.id}>
                {item.display_name?.trim() ? `${item.display_name.trim()} · #${item.id}` : `策略 #${item.id}`}
              </option>
            ))}
          </select>

          <Button
            variant="outline"
            disabled={atLimit || policies.isPending || policies.isError || !activeCandidateId}
            onClick={() => addPolicy(activeCandidateId)}
          >
            <Plus size={14} />添加
          </Button>
        </div>

        {policies.error && <p role="alert" className="field-error">{translateErrorMessage(policies.error.message)}</p>}
        {listError && <p role="alert" className="field-error">{errorDetail}</p>}
      </div>
    </section>
  );
}

export function hasNonEmptyModelConfig(access?: ModelAccess, savedAccess?: ModelAccess): boolean {
  const configured = (item?: ModelAccess) => !!(
    item && (
      (item.models && item.models.length > 0) ||
      item.catalog_filter ||
      (item.catalog_exclude && item.catalog_exclude.length > 0) ||
      item.auto_update ||
      item.catalog_path ||
      item.catalog_headers?.length ||
      item.catalog_query?.length ||
      item.response_scope
    )
  );
  return configured(access) || configured(savedAccess);
}

const emptyModelAccess: ModelAccess = { models: [] };

export function CredentialFields({
  value, saved, onChange, hideUpstream = false, upstream, fixedUpstream, problem, focusInterface,
  active = true, inputVersion, onCatalogPreview, dirty = true, busy,
}: EditorProps<Credential> & {
  hideUpstream?: boolean; upstream?: Upstream; fixedUpstream?: string; saved?: Credential; problem?: FieldProblem;
  focusInterface?: { family: Protocol; seq: number };
  active?: boolean;
  inputVersion?: number;
  onCatalogPreview: (family: Protocol, token?: string) => void;
  dirty?: boolean;
  busy?: boolean;
}) {
  const hash = useLocation({ select: (location) => location.hash });
  const upstreamQuery = useQuery({
    ...upstreamDetailQuery(value.upstream_id),
    enabled: !upstream && !!value.upstream_id,
  });
  const connectionSource = upstream ?? upstreamQuery.data?.item;
  const available = families.filter((family) => connectionSource?.connections?.[family] || value.authentication?.[family] || value.model_access?.[family]);
  const upstreamConfigured = families.filter((family) => !!connectionSource?.connections?.[family]);
  const unboundUpstreamConfigured = upstreamConfigured.filter((family) => !value.authentication?.[family]);
  const [chosen, setChosen] = useState<Protocol>();
  const [dismissedProblem, setDismissedProblem] = useState<typeof problem>();
  const [pendingUnbind, setPendingUnbind] = useState<Protocol>();

  useEffect(() => {
    if (!focusInterface) return;
    setChosen(focusInterface.family);
    setDismissedProblem(problem);
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [focusInterface?.seq]);

  const field = problem?.field;
  const requested = available.find((family) => field?.match(/^(authentication|model_access|catalog_previews)\./) && field.split(".")[1] === family);
  const linked = available.find((family) => "interface-" + family === hash.replace(/^#/, ""));
  const activeRequested = problem !== dismissedProblem ? requested : undefined;
  const panelFamilies = available.filter((family) =>
    !!value.authentication?.[family] ||
    hasNonEmptyModelConfig(value.model_access?.[family], saved?.model_access?.[family]) ||
    activeRequested === family ||
    chosen === family ||
    linked === family,
  );
  const selected = (activeRequested && panelFamilies.includes(activeRequested) ? activeRequested : undefined) ??
    (chosen && panelFamilies.includes(chosen) ? chosen : linked && panelFamilies.includes(linked) ? linked : panelFamilies[0]);
  const groupID = useId();
  const multiple = panelFamilies.length > 1;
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
    if (control) {
      for (let detail = control.closest("details"); detail; detail = detail.parentElement?.closest("details") ?? null) {
        detail.open = true;
      }
    }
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

  function bindFamily(family: Protocol) {
    const existingAccess = value.model_access?.[family];
    onChange({
      ...value,
      authentication: withKey(value.authentication, family, { mode: "inherit" }),
      model_access: existingAccess
        ? value.model_access
        : withKey(value.model_access, family, { models: [] }),
    });
    selectInterface(family);
  }

  function bindAllUpstreamConfigured() {
    if (!unboundUpstreamConfigured.length) return;
    const nextAuth = { ...(value.authentication ?? {}) };
    const nextAccess = { ...(value.model_access ?? {}) };
    for (const family of unboundUpstreamConfigured) {
      nextAuth[family] = { mode: "inherit" };
      if (!nextAccess[family]) nextAccess[family] = { models: [] };
    }
    onChange({ ...value, authentication: nextAuth, model_access: nextAccess });
    if (!selected || !value.authentication?.[selected]) {
      selectInterface(unboundUpstreamConfigured[0]);
    }
  }

  function performUnbind(family: Protocol) {
    const keepModelAccess = hasNonEmptyModelConfig(value.model_access?.[family], saved?.model_access?.[family]) ||
      !!saved?.model_access?.[family];
    if (!keepModelAccess) {
      focusAfterRemoval.current = true;
      if (chosen === family) setChosen(undefined);
    }
    onChange({
      ...withCatalogPreview(value, family, undefined),
      authentication: withKey(value.authentication, family, undefined),
      model_access: keepModelAccess ? value.model_access : withKey(value.model_access, family, undefined),
    });
    setPendingUnbind((current) => (current === family ? undefined : current));
  }

  function requestUnbind(family: Protocol) {
    if (hasNonEmptyModelConfig(value.model_access?.[family], saved?.model_access?.[family])) {
      setPendingUnbind(family);
    } else {
      performUnbind(family);
    }
  }

  function handleTabKey(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    const first = 0;
    const last = panelFamilies.length - 1;
    const next = event.key === "Home" ? first
      : event.key === "End" ? last
      : event.key === "ArrowRight" || event.key === "ArrowDown" ? (index + 1) % panelFamilies.length
      : event.key === "ArrowLeft" || event.key === "ArrowUp" ? (index + last) % panelFamilies.length
      : undefined;
    if (next === undefined) return;
    event.preventDefault();
    selectInterface(panelFamilies[next]);
    tabList.current?.querySelectorAll<HTMLButtonElement>("[role=tab]")[next]?.focus();
  }

  return <div ref={editor} className="credential-fields">
    {!hideUpstream && !value.id && !fixedUpstream && <ResourcePicker category="upstreams" label="所属上游接入"
      value={value.upstream_id} onChange={(upstream_id) => onChange({ ...clearCatalogPreviews(value), upstream_id })} />}
    <div className="form-grid">
      <Field label="显示名称">
        <input data-field="display_name" placeholder="例如 openai-主密钥" value={value.display_name ?? ""} onChange={(event) => onChange({ ...value, display_name: event.target.value })} />
      </Field>
      {value.id ? (
        <div className="field">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>API 密钥</span>
            {value.material ? <Badge tone="warn" dot={false}>待保存更换</Badge> : null}
          </div>
          <InlineSecretField
            key={inputVersion}
            subjectKey={`credential:${value.id}:${saved?.material_fingerprint ?? ""}:${saved?.material_hint ?? ""}`}
            active={active}
            hint={saved?.material_hint ?? value.material_hint}
            emptyHintBadge="已保存"
            subjectLabel="API 密钥"
            fetchSecret={() => getCredentialSecret(value.id).then((data) => data.material)}
            draftValue={value.material}
            requireReplacement
            onChangeDraft={(material) => {
              if (problem) setDismissedProblem(problem);
              if (material !== undefined) {
                onChange({ ...value, material });
              } else {
                const { material: _removed, ...rest } = value;
                onChange(rest);
              }
            }}
            replacePlaceholder="输入新的上游 API Key / Token"
            dataField="material"
            invalid={problem !== dismissedProblem && problem?.field === "material"}
          />
          <small>各原生接口共用此 API 密钥；按需原位查看，点击「更换」输入新值并在保存后生效。</small>
        </div>
      ) : (
        <Field label="API 密钥" hint="必填；当前凭据下各原生接口共用此 API 密钥。">
          <SecretInput
            data-field="material"
            placeholder="输入上游 API Key / Token"
            aria-invalid={(problem !== dismissedProblem && problem?.field === "material") || undefined}
            value={value.material ?? ""}
            onChange={(event) => {
              if (problem) setDismissedProblem(problem);
              const next = event.target.value;
              if (next) {
                onChange({ ...value, material: next });
              } else {
                const { material: _removed, ...rest } = value;
                onChange(rest);
              }
            }}
          />
        </Field>
      )}
    </div>
    <details className="credential-advanced">
      <summary>标签、权重、并发与策略</summary>
      <div className="credential-fields">
        <div className="form-grid">
          <LimitInput label="默认权重" max={1_000_000} placeholder="1" hint="全局默认分流权重（1–1,000,000）；留空或填 0 按 1 处理，可在请求配置中按需覆盖。"
            value={value.weight} onChange={(weight) => onChange({ ...value, weight: weight ?? 0 })} />
          <LimitInput label="默认优先级" max={1_000_000_000} placeholder="0" hint="同上游内凭据优先级（非负整数，数值越大越优先）；留空默认 0，可在请求配置中按需覆盖。"
            value={value.priority} onChange={(priority) => onChange({ ...value, priority: priority ?? 0 })} />
        </div>
        <LabelPillsInput
          label="标签"
          hint="输入标签按回车或逗号添加，标签内部可包含空格。"
          values={value.labels ?? []}
          onChange={(labels) => onChange({ ...value, labels })}
        />
        <PolicyBindingsEditor
          value={value.policy_bindings ?? []}
          onChange={(policy_bindings) => onChange({ ...value, policy_bindings })}
          problem={problem}
        />
        <LimitInput label="单凭据并发上限" hint="限制此凭据同时进行中的请求数；留空或填 0 表示不限。" value={value.concurrency_limit} onChange={(concurrency_limit) =>
          onChange({ ...value, concurrency_limit: concurrency_limit ?? 0 })} />
      </div>
    </details>

    <section className="credential-interfaces" aria-labelledby={groupID + "-heading"}>
      <h2 id={groupID + "-heading"} ref={interfacesHeading} tabIndex={-1} className="text-[14px] font-semibold">适用接口与模型目录</h2>

      {connectionSource && !available.length && (
        <p className="text-xs text-muted-foreground">请先在所属上游启用至少一个原生协议接口，再勾选此凭据的适用接口并配置模型目录。</p>
      )}

      {available.length > 0 && (
        <div className="credential-bind-bar">
          <div className="credential-bind-head">
            <div>
              <strong className="text-xs font-semibold text-foreground">适用原生接口</strong>
              <p className="text-xs text-muted-foreground">勾选要启用的原生接口，默认沿用上游认证方式。</p>
            </div>
            {available.length > 1 && unboundUpstreamConfigured.length > 0 && (
              <Button
                variant="outline"
                size="sm"
                onClick={bindAllUpstreamConfigured}
              >
                <Check size={13} />启用全部已配接口
              </Button>
            )}
          </div>
          <div className="credential-bind-pills" role="group" aria-label="勾选此凭据适用的原生接口">
            {available.map((family) => {
              const bound = !!value.authentication?.[family];
              const resolved = effectiveAuthentication(connectionSource, value, family);
              const dormant = !bound && hasNonEmptyModelConfig(value.model_access?.[family], saved?.model_access?.[family]);
              const issueTone = bound && !resolved.resolved && resolved.issue
                ? (resolved.tone === "danger" ? "danger" : "warn")
                : undefined;
              return (
                <label
                  key={family}
                  className="credential-bind-pill"
                  data-bound={bound || undefined}
                  data-issue={issueTone}
                >
                  <input
                    type="checkbox"
                    checked={bound}
                    onChange={(event) => {
                      if (event.target.checked) bindFamily(family);
                      else requestUnbind(family);
                    }}
                  />
                  <span className="font-medium text-foreground">{protocols[family]}</span>
                  {bound ? (
                    <span className="text-xs text-muted-foreground">· {resolved.shortBadge}</span>
                  ) : dormant ? (
                    <span className="text-xs text-muted-foreground">· 保留已配模型</span>
                  ) : !connectionSource?.connections?.[family] ? (
                    <span className="text-xs text-muted-foreground">· 上游未配</span>
                  ) : null}
                </label>
              );
            })}
          </div>
        </div>
      )}

      {available.length > 0 && panelFamilies.length === 0 && (
        <div className="rounded-[8px] border border-dashed border-border px-3.5 py-4 text-xs text-muted-foreground">
          尚未绑定任何接口，请在上方勾选开始配置。
        </div>
      )}

      {multiple && <div ref={tabList} className="credential-interface-tabs" role="tablist" aria-label="选择要编辑的接口">
        {panelFamilies.map((family, index) => {
          const resolved = effectiveAuthentication(connectionSource, value, family);
          const dormant = !resolved.bound && hasNonEmptyModelConfig(value.model_access?.[family], saved?.model_access?.[family]);
          return <button key={family} className="credential-interface-tab" type="button" role="tab"
            id={groupID + "-tab-" + family} aria-controls={groupID + "-panel-" + family}
            aria-selected={family === selected} tabIndex={family === selected ? 0 : -1}
            onClick={() => selectInterface(family)} onKeyDown={(event) => handleTabKey(event, index)}>
            <strong>{protocols[family]}</strong>
            <CredentialAuthenticationStatus resolved={resolved} dormant={dormant} />
            {value.catalog_previews?.[family] && <span className="text-xs text-warn">目录待保存</span>}
          </button>;
        })}
      </div>}

      {panelFamilies.map((family) => {
        const auth = value.authentication?.[family];
        const savedAuth = saved?.authentication?.[family];
        const access = value.model_access?.[family];
        const connected = !!connectionSource?.connections?.[family];
        const resolved = effectiveAuthentication(connectionSource, value, family);
        const dormant = !auth && hasNonEmptyModelConfig(access, saved?.model_access?.[family]);
        const previewAuth: ConcreteAuthentication | undefined = resolved.resolved ? resolved.concrete : undefined;

        function updateAuth(nextAuth: Authentication) {
          onChange({
            ...value,
            authentication: withKey(value.authentication, family, nextAuth),
            model_access: access ? value.model_access : withKey(value.model_access, family, { models: [] }),
          });
        }
        function updateAccess(modelAccess: ModelAccess | undefined) {
          if (activeRequested === family && problem?.field?.startsWith("model_access." + family + ".catalog_")) {
            setChosen(family);
            setDismissedProblem(problem);
          }
          onChange({ ...value, model_access: withKey(value.model_access, family, modelAccess) });
        }

        return <div key={family} className="credential-interface" data-interface={family} hidden={family !== selected}
          role={multiple ? "tabpanel" : undefined} id={groupID + "-panel-" + family}
          aria-labelledby={multiple ? groupID + "-tab-" + family : undefined}>
          <div className="credential-interface-heading justify-between">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <h3 tabIndex={-1}>{protocols[family]}</h3>
              <CredentialAuthenticationStatus resolved={resolved} dormant={dormant} />
            </div>
            {auth && (
              <Button variant="quiet" size="sm" onClick={() => requestUnbind(family)}>
                取消绑定此接口
              </Button>
            )}
          </div>

          {!connected && connectionSource && (
            <div className="notice notice-warn">
              <CircleAlert size={16} />
              <div>
                <strong>所属上游尚未配置 {protocols[family]} 接口连接</strong>
                <p className="text-xs">可保留此凭据配置，但需在所属上游启用该原生接口及操作端点后方可实际参与转发。</p>
              </div>
            </div>
          )}

          {!auth ? (
            <div className="credential-auth-empty">
              <p className="text-xs text-muted-foreground">
                {dormant
                  ? `此接口已解绑，但保留了已配模型（手动 ${access?.models?.length ?? 0} 项${access?.catalog_filter ? " · 已设模型范围" : ""}）；重新绑定后自动恢复。`
                  : "此接口尚未绑定，点击下方按钮即可启用并配置模型。"}
              </p>
              <Button variant="outline" onClick={() => bindFamily(family)}>
                绑定此接口
              </Button>
            </div>
          ) : (
            <CredentialInterfaceAuthentication
              family={family}
              authentication={auth}
              resolved={resolved}
              upstream={connectionSource}
              upstreamLoading={!connectionSource && upstreamQuery.isLoading}
              problem={problem !== dismissedProblem ? problem : undefined}
              onChange={(nextAuth) => {
                if (problem) setDismissedProblem(problem);
                updateAuth(nextAuth);
              }}
            />
          )}

          {auth && (
            <CredentialCatalogFields
              key={value.upstream_id}
              id={value.id}
              family={family}
              access={access ?? emptyModelAccess}
              active={active && family === selected}
              busy={busy}
              dirty={dirty}
              inputVersion={inputVersion}
              binding={auth.mode}
              pendingToken={value.catalog_previews?.[family]}
              onPendingToken={(token) => onCatalogPreview(family, token)}
              savedSource={JSON.stringify([
                saved?.enabled, saved?.material_fingerprint, savedAuth, connectionSource?.enabled,
                savedAuth?.mode === "inherit" ? connectionSource?.connections?.[family]?.default_authentication : undefined,
              ])}
              onChange={updateAccess}
              savedAccess={saved?.model_access?.[family]}
              problem={problem !== dismissedProblem ? problem : undefined}
              authentication={previewAuth}
              authIssue={resolved.issue}
              material={value.material}
              baseURL={connectionSource ? effectiveBaseURL(connectionSource, family) : ""}
              proxyId={connectionSource?.proxy_id ?? null}
            />
          )}

          {family === "openai" && auth && access && (
            <Field
              label={
                <span className="inline-flex items-center gap-1">
                  Responses 续接共享组
                  <HelpTip text="仅对 OpenAI Responses 接口生效。同一上游下填写相同名称的多个凭据可互相接续同一对话；留空则仅限当前凭据自身续接。" />
                </span>
              }
              hint="可选，同上游下填写相同名称的凭据可共享续接状态。"
            >
              <input data-field={"model_access." + family + ".response_scope"} value={access.response_scope ?? ""} placeholder="例如 team-a（留空按单凭据隔离）"
                onChange={(event) => updateAccess({ ...access, response_scope: event.target.value || undefined })} />
            </Field>
          )}
        </div>;
      })}
    </section>

    <AlertDialog.Root open={!!pendingUnbind} onOpenChange={(open) => { if (!open) setPendingUnbind(undefined); }}>
      <AlertDialog.Portal>
        <AlertDialog.Overlay className="dialog-overlay" />
        <AlertDialog.Content className="dialog-content">
          <AlertDialog.Title className="text-base font-semibold">
            {pendingUnbind ? `取消绑定 ${protocols[pendingUnbind]} 接口` : "取消绑定接口"}
          </AlertDialog.Title>
          <AlertDialog.Description className="mt-2 text-[13px] leading-relaxed text-muted-foreground">
            取消绑定后，此凭据将不再用于该接口，已配置的模型名单仍会保留；保存凭据后生效。
          </AlertDialog.Description>
          <div className="dialog-actions">
            <AlertDialog.Cancel asChild>
              <Button variant="outline">取消</Button>
            </AlertDialog.Cancel>
            <AlertDialog.Action asChild>
              <Button variant="default" onClick={() => { if (pendingUnbind) performUnbind(pendingUnbind); }}>
                确认取消绑定
              </Button>
            </AlertDialog.Action>
          </div>
        </AlertDialog.Content>
      </AlertDialog.Portal>
    </AlertDialog.Root>
  </div>;
}

function CredentialAuthenticationStatus({ resolved, dormant = false }: { resolved: ResolvedInterfaceAuth; dormant?: boolean }) {
  if (!resolved.bound) {
    return (
      <span className="credential-auth-status" data-auth-state="missing">
        {dormant ? "已解绑（保留模型配置）" : "未绑定"}
      </span>
    );
  }
  const state = resolved.resolved
    ? (resolved.inherited ? "configured" : "override")
    : resolved.tone === "danger"
      ? "danger"
      : resolved.tone === "warn"
        ? "incomplete"
        : "missing";
  return <span className="credential-auth-status" data-auth-state={state}>{resolved.shortBadge}</span>;
}

function CredentialInterfaceAuthentication({
  family,
  authentication,
  resolved,
  upstream,
  upstreamLoading,
  problem,
  onChange,
}: {
  family: Protocol;
  authentication: Authentication;
  resolved: ResolvedInterfaceAuth;
  upstream?: Upstream;
  upstreamLoading?: boolean;
  problem?: FieldProblem;
  onChange: (authentication: Authentication) => void;
}) {
  const field = "authentication." + family;
  const headerErr = authentication.mode === "header" ? concreteAuthError(authentication) : undefined;
  const headerNameProblem = problem?.field === field + ".header_name" || problem?.field === field;
  const prefixProblem = problem?.field === field + ".prefix";
  const headerNameError = authentication.mode === "header"
    ? ((authentication.header_name ?? "") !== "" && headerErr?.field === "header_name"
      ? headerErr.message
      : headerNameProblem && headerErr?.field === "header_name"
        ? headerErr.message
        : undefined)
    : undefined;
  const prefixError = authentication.mode === "header" && headerErr?.field === "prefix"
    ? headerErr.message
    : (prefixProblem ? translateErrorMessage(problem?.message) || "密钥前缀格式无效。" : undefined);

  return <div className="credential-auth-fields">
    <div className="credential-auth-row">
      <Field label="认证来源">
        <select
          data-field={field}
          value={authentication.mode}
          onChange={(event) => {
            const nextMode = event.target.value as Authentication["mode"];
            if (nextMode === "inherit") {
              onChange({ mode: "inherit" });
            } else if (nextMode === "bearer") {
              onChange({ mode: "bearer" });
            } else {
              const upDef = upstream?.connections?.[family]?.default_authentication;
              const std = standardDefaultAuthentication[family];
              const seeded = upDef?.mode === "header"
                ? { mode: "header" as const, header_name: upDef.header_name ?? "", prefix: upDef.prefix ?? "" }
                : std.mode === "header"
                  ? { mode: "header" as const, header_name: std.header_name ?? "", prefix: std.prefix ?? "" }
                  : { mode: "header" as const, header_name: "", prefix: "" };
              onChange(seeded);
            }
          }}
        >
          <option value="inherit">继承上游接口默认认证</option>
          <option value="bearer">单独覆盖：Authorization: Bearer</option>
          <option value="header">单独覆盖：自定义 HTTP Header</option>
        </select>
      </Field>
    </div>

    {authentication.mode === "inherit" && (
      resolved.resolved && resolved.concrete ? (
        <p className="text-xs text-muted-foreground">
          当前继承上游默认认证，出站将使用 <code className="text-foreground">{concreteAuthFullLabel(resolved.concrete)}</code>。
        </p>
      ) : resolved.issue === "invalid_bearer_material" ? (
        <div role="alert" className="notice notice-error">
          <AlertCircle size={16} />
          <div>
            <strong>API 密钥与继承的 Authorization: Bearer 认证不兼容</strong>
            <p className="text-xs">Bearer 认证要求 API 密钥不含空白字符。请修改上方 API 密钥，或切换为「单独覆盖：自定义 HTTP Header」。</p>
          </div>
        </div>
      ) : resolved.issue === "missing_upstream_default" ? (
        <div className="notice notice-warn">
          <CircleAlert size={16} />
          <div>
            <strong>所属上游的 {protocols[family]} 接口尚未设置默认认证</strong>
            <p className="text-xs">此凭据仍可保存，但运行时会排除该接口且绝不会无认证发请求。请前往所属上游设置接口默认认证，或将上方认证来源切换为「单独覆盖」。</p>
          </div>
        </div>
      ) : resolved.issue === "incomplete_header" ? (
        <div className="notice notice-warn">
          <CircleAlert size={16} />
          <div>
            <strong>所属上游的 {protocols[family]} 接口默认认证尚未填写完整</strong>
            <p className="text-xs">请先在所属上游补全默认 Header 认证，或将上方认证来源切换为「单独覆盖」。</p>
          </div>
        </div>
      ) : resolved.issue === "missing_upstream_connection" ? (
        <div className="notice notice-warn">
          <CircleAlert size={16} />
          <div>
            <strong>所属上游尚未配置 {protocols[family]} 接口连接，暂时无法解析继承认证</strong>
            <p className="text-xs">请先在所属上游添加该接口并设置默认认证，或将上方认证来源切换为「单独覆盖」。</p>
          </div>
        </div>
      ) : upstreamLoading ? (
        <p className="text-xs text-muted-foreground">正在读取所属上游该接口的默认认证…</p>
      ) : null
    )}

    {authentication.mode === "bearer" && (
      resolved.issue === "invalid_bearer_material" ? (
        <div role="alert" className="notice notice-error">
          <AlertCircle size={16} />
          <div>
            <strong>API 密钥与 Authorization: Bearer 认证不兼容</strong>
            <p className="text-xs">Bearer 认证要求 API 密钥不含空白字符。请修改上方 API 密钥或改用「自定义 HTTP Header」。</p>
          </div>
        </div>
      ) : (
        <p className="text-xs text-muted-foreground">当前单独覆盖上游默认认证，出站将发送 <code>Authorization: Bearer &lt;API 密钥&gt;</code>。</p>
      )
    )}

    {authentication.mode === "header" && <div className="form-grid">
      <Field label="Header 名称" error={headerNameError}>
        <input
          data-field={field + ".header_name"}
          aria-invalid={!!headerNameError || undefined}
          placeholder={family === "gemini" ? "例如 x-goog-api-key" : "例如 x-api-key"}
          value={authentication.header_name ?? ""}
          onChange={(event) => onChange({ mode: "header", header_name: event.target.value, prefix: authentication.prefix ?? "" })}
        />
      </Field>
      <Field label="密钥前缀（可选）" error={prefixError}>
        <input
          data-field={field + ".prefix"}
          aria-invalid={!!prefixError || undefined}
          placeholder="留空直接发送 API 密钥原文"
          value={authentication.prefix ?? ""}
          onChange={(event) => onChange({ mode: "header", header_name: authentication.header_name ?? "", prefix: event.target.value })}
        />
      </Field>
    </div>}
  </div>;
}

export function CredentialCoverageMatrix({
  upstream,
  rows,
  activeKey,
  onSelect,
}: {
  upstream?: Upstream;
  rows: {
    key: string;
    id?: string;
    title: string;
    enabled?: boolean;
    dirty?: boolean;
    credential: Credential;
  }[];
  activeKey?: string;
  onSelect: (key: string, family?: Protocol) => void;
}) {
  const columns = families.filter((family) =>
    !!upstream?.connections?.[family] ||
    rows.some((row) => !!row.credential.authentication?.[family] || !!row.credential.model_access?.[family]),
  );

  if (rows.length <= 1) return null;

  if (!columns.length) {
    return (
      <div className="surface mb-4 px-4 py-3 text-xs text-muted-foreground">
        <strong className="font-semibold text-foreground">凭据 × 接口覆盖总览：</strong>
        所属上游尚未配置原生协议接口；启用上游接口后，可在此总览各凭据的绑定与有效认证状态。
      </div>
    );
  }

  return (
    <section className="surface mb-4" aria-label="凭据与接口覆盖总览">
      <div className="surface-heading">
        <div>
          <h2>凭据 × 接口覆盖总览</h2>
          <p>共 {rows.length} 份凭据 · {columns.length} 个原生接口；点击任意行或单元格可快速定位编辑。</p>
        </div>
      </div>
      <div className="table-scroll">
        <table className="data-table coverage-matrix-table">
          <thead>
            <tr>
              <th scope="col" className="min-w-36">凭据</th>
              {columns.map((family) => {
                const conn = upstream?.connections?.[family];
                const defaultSummary = upstream
                  ? (!conn ? "上游未配" : conn.default_authentication ? "默认 " + concreteAuthShortLabel(conn.default_authentication) : "未设默认认证")
                  : undefined;
                return (
                  <th key={family} scope="col" className="min-w-32">
                    <div className="font-semibold text-foreground">{protocols[family]}</div>
                    {defaultSummary && <div className="text-[11px] font-normal text-muted-foreground">{defaultSummary}</div>}
                  </th>
                );
              })}
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr key={row.key} data-active={row.key === activeKey || undefined}>
                <td className="whitespace-nowrap">
                  <button
                    type="button"
                    className="coverage-row-btn"
                    onClick={() => onSelect(row.key)}
                  >
                    <span className="font-medium text-foreground">{row.title}</span>
                    {row.id && <IdPill id={row.id} />}
                    {row.enabled === false && <Badge tone="neutral" dot={false}>停用</Badge>}
                    {row.dirty && <Badge tone="warn" dot={false}>未保存</Badge>}
                  </button>
                </td>
                {columns.map((family) => {
                  const res = effectiveAuthentication(upstream, row.credential, family);
                  const dormant = !res.bound && hasNonEmptyModelConfig(row.credential.model_access?.[family]);
                  const cellTitle = res.bound
                    ? `${row.title} · ${protocols[family]}：${res.shortBadge}`
                    : dormant
                      ? `${row.title} · ${protocols[family]}：已解绑（保留模型配置）`
                      : `${row.title} · ${protocols[family]}：未绑定`;
                  return (
                    <td key={family} className="whitespace-nowrap">
                      <button
                        type="button"
                        className="coverage-cell-btn"
                        title={cellTitle}
                        onClick={() => onSelect(row.key, family)}
                      >
                        {!res.bound ? (
                          dormant
                            ? <span className="text-xs text-muted-foreground">已解绑（保留模型）</span>
                            : <span className="text-xs text-muted-foreground">—</span>
                        ) : res.resolved ? (
                          res.inherited
                            ? <span className="inline-flex items-center gap-1.5 text-xs text-good"><span className="badge-dot" aria-hidden />{res.shortBadge}</span>
                            : <span className="inline-flex items-center gap-1.5 text-xs font-medium text-foreground"><span className="badge-dot" aria-hidden />{res.shortBadge}</span>
                        ) : (
                          <span className={"inline-flex items-center gap-1.5 text-xs font-medium " + (res.tone === "danger" ? "text-danger" : res.tone === "warn" ? "text-warn" : "text-muted-foreground")}>
                            <span className="badge-dot" aria-hidden />
                            {res.shortBadge}
                          </span>
                        )}
                      </button>
                    </td>
                  );
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}

/**
 * Visual multi-object selector for request profile conditions.
 */
function ResourceMultiPicker({ target, label, value, onChange }: {
  target: "upstreams" | "credentials";
  label: string;
  value: string[];
  onChange: (ids: string[]) => void;
}) {
  const upstreams = useQuery(upstreamsQuery());
  const credentials = useQuery({
    ...credentialsQuery(),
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
      const protos = Object.keys(item.connections ?? {}).map((k) =>
        Object.hasOwn(protocols, k) ? protocols[k as Protocol] : k);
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
                className="badge-remove"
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
 * Visual Label Capsules Picker with optional live suggestions from existing Upstreams / Credentials.
 */
function LabelPillsInput({
  dimension,
  label = "要求的标签集合",
  hint = "输入标签按回车或逗号添加（支持空格），或点击下方已有标签。",
  values,
  onChange,
}: {
  dimension?: Dimension;
  label?: string;
  hint?: string;
  values: string[];
  onChange: (values: string[]) => void;
}) {
  const upstreams = useQuery({
    ...upstreamsQuery(),
    enabled: dimension === "upstream",
  });
  const credentials = useQuery({
    ...credentialsQuery(),
    enabled: dimension === "credential",
  });
  const [draft, setDraft] = useState("");
  const inputRef = useRef<HTMLInputElement>(null);

  const knownLabels = useMemo(() => {
    if (!dimension) return [];
    const source = dimension === "upstream" ? (upstreams.data ?? []) : (credentials.data ?? []);
    return [...new Set(source.flatMap((item) => item.labels ?? []))].filter((lbl) => !values.includes(lbl));
  }, [dimension, upstreams.data, credentials.data, values]);

  function addLabel(raw: string) {
    const parts = raw.split(/[,，]+/u).map((item) => item.trim()).filter(Boolean);
    if (!parts.length) {
      setDraft("");
      return;
    }
    const next = [...values];
    for (const part of parts) {
      if (!next.includes(part)) next.push(part);
    }
    if (next.length !== values.length) onChange(next);
    setDraft("");
  }

  return <Field label={label} hint={hint}>
    <div
      className="tag-pills-box"
      onClick={(event) => {
        if (event.target === event.currentTarget) inputRef.current?.focus();
      }}
    >
      {values.map((lbl) => (
        <span key={lbl} className="tag-chip gap-1">
          <span>{lbl}</span>
          <button
            type="button"
            aria-label={"移除标签 " + lbl}
            className="badge-remove"
            onClick={() => onChange(values.filter((v) => v !== lbl))}
          >
            <X size={11} />
          </button>
        </span>
      ))}
      <input
        ref={inputRef}
        type="text"
        data-tag-input="true"
        className="tag-pills-input font-mono"
        placeholder={values.length === 0 ? "输入标签按回车或逗号添加…" : "继续添加…"}
        value={draft}
        onChange={(event) => {
          const raw = event.target.value;
          if (/[,，]/u.test(raw)) {
            addLabel(raw);
          } else {
            setDraft(raw);
          }
        }}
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
          <option value="ids">按指定{dimensions[dimension]}</option>
          {dimension === "credential" && <option value="by_upstream">按凭据所属的上游接入</option>}
        </select>
      </Field>
      <Field label="标签匹配要求">
        <select value={value.labels?.mode ?? ""} onChange={(event) => {
          const mode = event.target.value as Labels["mode"] | "";
          onChange({ ...value, labels: mode ? { mode, values: value.labels?.values ?? [] } : null });
        }}>
          <option value="">不限标签</option>
          <option value="any">包含任一指定标签（OR）</option>
          <option value="all">同时包含全部指定标签（AND）</option>
        </select>
      </Field>
    </div>

    {value.object_mode !== "none" && (
      <ResourceMultiPicker
        key={value.object_mode}
        target={pickerTarget}
        label={value.object_mode === "by_upstream" ? "凭据所属的上游接入" : "指定的" + dimensions[dimension]}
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
 * Structured object weight/priority override row editor.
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
  const upstreams = useQuery(upstreamsQuery());
  const credentials = useQuery({
    ...credentialsQuery(),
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
                  <span className="mono-num text-xs text-muted-foreground">{pct}% 占比</span>
                )}
                <Button variant="quiet" size="xs" aria-label={`移除 #${id} ${kindLabel}`} onClick={() => removeEntry(id)}>
                  <X size={13} />
                </Button>
              </div>
            </div>
          );
        })}
      </div>
    ) : (
      <div className="rounded-[8px] border border-dashed border-border px-3 py-2.5 text-xs text-muted-foreground">
        暂未单独覆盖，将按各{noun}自身的默认{kindLabel}参与调度。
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

export function ProfileFields({ value, saved, onChange, problem }: EditorProps<Profile> & { saved?: Profile; problem?: FieldProblem }) {
  const routing = value.routing ?? {};
  const containerRef = useRef<HTMLDivElement>(null);
  const [dismissedProblem, setDismissedProblem] = useState<FieldProblem>();
  const activeProblem = problem && problem !== dismissedProblem ? problem : undefined;
  const passthroughMode: NativePassthroughMode = value.native_passthrough_mode || "disabled";
  const passthroughError = activeProblem?.field === "native_passthrough_mode"
    ? (translateErrorMessage(activeProblem.message) || "未登记模型原生直通模式无效，请重新选择。")
    : undefined;
  const modelListError = activeProblem?.field === "routing.model_list_mode"
    ? (translateErrorMessage(activeProblem.message) || "模型列表端点模式无效，请重新选择。")
    : undefined;

  useEffect(() => {
    const scope = containerRef.current;
    const requestedField = activeProblem?.field;
    if (!requestedField || !scope || scope.closest("[hidden]")) return;
    if (requestedField === "policy_bindings" || requestedField.startsWith("policy_bindings.")) return;
    const target = Array.from(scope.querySelectorAll<HTMLElement>("[data-field]"))
      .find((element) => element.dataset.field === requestedField);
    if (!target) return;
    for (let detail = target.closest("details"); detail; detail = detail.parentElement?.closest("details") ?? null) {
      detail.open = true;
    }
    target.focus();
  }, [activeProblem]);

  function updateSelection(dimension: Dimension, selection: Selection) {
    onChange({ ...value, target_selection: property(value.target_selection, dimension, selection) });
  }
  function updateRouting(nextRouting: Routing) {
    onChange({ ...value, routing: nextRouting });
  }

  return <div ref={containerRef} className="grid gap-4">
    {/* Base Identity & Policy Bindings */}
    <Field label="显示名称">
      <input data-field="display_name" placeholder="例如 默认生产配置" value={value.display_name ?? ""}
        onChange={(event) => onChange({ ...value, display_name: event.target.value })} />
    </Field>

    <PolicyBindingsEditor
      value={value.policy_bindings ?? []}
      onChange={(policy_bindings) => onChange({ ...value, policy_bindings })}
      problem={problem}
    />

    <div className="form-grid">
      <div className="grid content-start gap-2">
        <Field
          label={
            <span className="inline-flex items-center gap-1">
              未登记模型直通
              <HelpTip text="已登记的公开模型始终优先匹配，匹配失败时不会回退到直通。" />
            </span>
          }
          hint={passthroughMode === "disabled"
            ? "仅放行「公开模型」中已登记的模型名称。"
            : passthroughMode === "credential_models"
              ? "未登记的模型按各凭据的模型名单精准路由，适合多上游场景。"
              : undefined}
          error={passthroughError}
        >
          <select
            data-field="native_passthrough_mode"
            aria-invalid={!!passthroughError || undefined}
            value={passthroughMode}
            onChange={(event) => {
              if (problem) setDismissedProblem(problem);
              onChange({ ...value, native_passthrough_mode: event.target.value as NativePassthroughMode });
            }}
          >
            <option value="disabled">关闭（仅允许公开模型）</option>
            <option value="credential_models">仅凭据名单直通（推荐）</option>
            <option value="any">任意模型直通</option>
          </select>
        </Field>
        {passthroughMode === "any" && (
          <div className="notice notice-warn notice-compact">
            <CircleAlert size={14} />
            <div>
              不检查凭据模型名单，直接发往全部合法候选；多上游场景可能路由到不支持该模型的上游，建议仅在单上游或所有上游支持相同模型时使用。
            </div>
          </div>
        )}
      </div>

      <Field
        label="模型列表接口（/v1/models、/v1beta/models）"
        hint="仅返回当前配置有权访问的模型。"
        error={modelListError}
      >
        <select
          data-field="routing.model_list_mode"
          aria-invalid={!!modelListError || undefined}
          value={routing.model_list_mode || "public_and_passthrough_models"}
          onChange={(event) => {
            if (problem) setDismissedProblem(problem);
            const nextMode = event.target.value as ModelListMode;
            const savedMode = saved?.routing?.model_list_mode;
            if (nextMode === "public_and_passthrough_models" && !savedMode) {
              const { model_list_mode: _modelListMode, ...rest } = routing;
              updateRouting(rest);
            } else {
              updateRouting({ ...routing, model_list_mode: nextMode });
            }
          }}
        >
          <option value="public_and_passthrough_models">公开模型 + 直通凭据名单（默认）</option>
          <option value="public_only">仅公开模型</option>
          <option value="disabled">关闭（返回 404）</option>
        </select>
      </Field>
    </div>

    <label className="toggle-card cursor-pointer">
      <div>
        <strong className="text-[13px]">允许不依赖模型的请求</strong>
        <p className="text-xs text-muted-foreground">允许无需 model 字段的原生协议操作在此配置下转发。</p>
      </div>
      <input
        type="checkbox"
        aria-label="允许不依赖模型的请求"
        checked={!!routing.allow_model_independent}
        onChange={(event) => updateRouting({ ...routing, allow_model_independent: event.target.checked })}
      />
    </label>

    {/* Section: Candidate Scope */}
    <section className="profile-section">
      <div className="profile-section-head">
        <div>
          <h3>候选范围</h3>
          <p>上游接入与凭据两维同时满足允许条件且未被排除时，方可参与转发。</p>
        </div>
      </div>
      <div className="grid grid-cols-1 gap-6 lg:grid-cols-2">
        {dimensionKeys.map((dimension) => {
          const selection = value.target_selection[dimension];
          const allowCount = selection.allow?.length ?? 0;
          const excludeCount = selection.exclude?.length ?? 0;
          const statusText = selection.allow_mode === "all"
            ? `允许全部${excludeCount ? ` · 排除 ${excludeCount} 条` : ""}`
            : allowCount > 0
              ? `${allowCount} 条允许${excludeCount ? ` · ${excludeCount} 条排除` : ""}`
              : "未添加允许条件（零候选）";
          return (
            <div key={dimension} className="grid content-start gap-3">
              <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/70 pb-2">
                <strong className="text-[13px] font-semibold text-foreground">{dimensions[dimension]}维度</strong>
                <span className={"text-xs " + (selection.allow_mode === "all" || allowCount > 0 ? "text-muted-foreground" : "font-medium text-warn")}>
                  {statusText}
                </span>
              </div>

              <Field label="基础准入模式">
                <select value={selection.allow_mode} onChange={(event) => updateSelection(dimension, {
                  ...selection, allow_mode: event.target.value as Selection["allow_mode"],
                })}>
                  <option value="matching">仅允许匹配下方「允许条件」的{dimensions[dimension]}</option>
                  <option value="all">允许全部已启用的{dimensions[dimension]}（可配合排除条件剔除）</option>
                </select>
              </Field>

              {selection.allow_mode === "matching" && allowCount === 0 && (
                <p className="text-xs text-muted-foreground">
                  若希望放行全部对象，可将上方切换为「允许全部」；否则请添加允许条件。
                </p>
              )}

              {effectKeys.map((effect) => {
                if (effect === "allow" && selection.allow_mode === "all" && !(selection.allow?.length)) return null;
                const list = selection[effect] ?? [];
                return (
                  <div key={effect} className="condition-list">
                    <div className="flex w-full items-center justify-between">
                      <h4 className="text-xs font-semibold text-muted-foreground">
                        {effects[effect]}{effect === "allow" && selection.allow_mode === "all" ? "（当前为全部允许，无需配置）" : ""}
                      </h4>
                      <Button variant="outline" size="xs" onClick={() => updateSelection(dimension, property(selection, effect, [
                        ...list, { id: "", object_mode: "ids", object_ids: [], labels: null },
                      ]))}>
                        <Plus size={12} />添加{effects[effect]}
                      </Button>
                    </div>
                    {list.map((condition, index, conditions) => (
                      <div className="condition" key={condition.id || index}>
                        <div className="flex items-center justify-between text-xs">
                          <span className="font-semibold">
                            {effects[effect]} {condition.id ? <IdPill id={condition.id} /> : `（新条件 #${index + 1}）`}
                          </span>
                          <Button variant="quiet-danger" size="xs" onClick={() => updateSelection(dimension, property(selection, effect,
                            conditions.filter((_, position) => position !== index)))}>
                            <X size={12} />移除此条件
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

    <RoutingFields
      value={routing}
      onChange={updateRouting}
      problem={activeProblem}
      onDismissProblem={problem ? () => setDismissedProblem(problem) : undefined}
    />
  </div>;
}

function RoutingFields({
  value,
  onChange,
  problem,
  onDismissProblem,
}: EditorProps<Routing> & { problem?: FieldProblem; onDismissProblem?: () => void }) {
  const defaultRetryMode = effectiveRetryMode(value);
  const capacityWaitMode: CapacityWaitMode = isCapacityWaitMode(value.capacity_wait_mode) ? value.capacity_wait_mode : "reject";
  const capacityWaitModeError = problem?.field === "routing.capacity_wait_mode"
    ? (translateErrorMessage(problem.message) || "并发满额等待模式无效，请重新选择。")
    : undefined;
  const capacityWaitTimeoutError = problem?.field === "routing.capacity_wait_timeout_ms"
    ? (translateErrorMessage(problem.message) || "最长等待时长须为 1–300,000 毫秒。")
    : undefined;
  const capacityWaitMaxQueueError = problem?.field === "routing.capacity_wait_max_queue"
    ? (translateErrorMessage(problem.message) || "单配置最大排队数须为 1–1,000。")
    : undefined;
  const totalAttemptLimit =
    typeof value.max_attempts === "number" && !Number.isNaN(value.max_attempts) && value.max_attempts > 0
      ? value.max_attempts
      : 3;
  const defaultTriggerErrors: TransportFailure[] = (value.failover_transport_errors ?? []).filter(isTransportFailure);
  const duplicateErrors: TransportFailure[] = (value.failover_duplicate_transport_errors ?? []).filter(isTransportFailure);

  function updateCapacityWaitMode(nextMode: CapacityWaitMode) {
    if (nextMode === "reject") {
      const {
        capacity_wait_mode: _capacityWaitMode,
        capacity_wait_timeout_ms: _capacityWaitTimeoutMs,
        capacity_wait_max_queue: _capacityWaitMaxQueue,
        ...rest
      } = value;
      onChange(rest);
      return;
    }
    onChange({
      ...value,
      capacity_wait_mode: nextMode,
      capacity_wait_timeout_ms:
        typeof value.capacity_wait_timeout_ms === "number" && !Number.isNaN(value.capacity_wait_timeout_ms)
          ? value.capacity_wait_timeout_ms
          : 15000,
      capacity_wait_max_queue:
        typeof value.capacity_wait_max_queue === "number" && !Number.isNaN(value.capacity_wait_max_queue)
          ? value.capacity_wait_max_queue
          : 32,
    });
  }

  function updateDefaultRetryMode(nextMode: RetryRuleMode) {
    if (nextMode === "failover_only") {
      const {
        retry_mode: _retryMode,
        same_target_max_attempts: _sameTargetMaxAttempts,
        same_target_retry_delay_ms: _sameTargetRetryDelayMs,
        ...rest
      } = value;
      onChange(rest);
    } else {
      onChange({ ...value, retry_mode: nextMode });
    }
  }

  function updateDefaultTransportErrors(nextErrors: TransportFailure[]) {
    const ordered = allTransportFailures.filter((kind) => nextErrors.includes(kind));
    const {
      failover_transport_errors: _failoverTransportErrors,
      ...rest
    } = value;
    onChange(ordered.length > 0 ? { ...rest, failover_transport_errors: ordered } : rest);
  }

  function updateDuplicateTransportErrors(nextErrors: TransportFailure[]) {
    const ordered = duplicateEligibleTransportFailures.filter((kind) => nextErrors.includes(kind));
    const {
      failover_duplicate_transport_errors: _duplicateErrors,
      ...rest
    } = value;
    onChange(ordered.length > 0 ? { ...rest, failover_duplicate_transport_errors: ordered } : rest);
  }

  function grantDuplicateTransportErrors(kinds: TransportFailure[]) {
    updateDuplicateTransportErrors([...duplicateErrors, ...kinds]);
  }

  return <>
    {/* Section: Scheduling & Weights */}
    <section className="profile-section">
      <div className="profile-section-head">
        <div>
          <h3>调度与权重</h3>
          <p>多候选时按此策略分流，未覆盖项继承对象默认值。</p>
        </div>
        <div className="w-full sm:w-56">
          <select aria-label="多候选选择策略" value={value.selection ?? ""} onChange={(event) =>
            onChange({ ...value, selection: (event.target.value || undefined) as Routing["selection"] })}>
            <option value="">未设置（仅单候选可用）</option>
            <option value="weighted">按权重随机分流</option>
            <option value="priority">按优先级主备切换</option>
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

      <div className="grid gap-3 border-t border-border/80 pt-3.5">
        <div>
          <div className="flex items-center gap-1.5">
            <strong className="text-[13px] font-semibold">并发满额等待</strong>
            <HelpTip text="仅在请求首次准入时生效，故障转移后的后续尝试不再排队。若所有候选均处于冷却、隔离或停用状态，直接返回 503；排队超时或队满返回 429。流式提前保活在拿到并发槽位后才开始计时。单配置排队上限另受进程全局总上限 4,096 保护。" />
          </div>
          <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
            并发达到上限时，决定直接拒绝还是短暂排队。
          </p>
        </div>

        <Field label="满额等待模式" error={capacityWaitModeError}>
          <select
            data-field="routing.capacity_wait_mode"
            className="max-w-lg"
            aria-invalid={!!capacityWaitModeError || undefined}
            value={capacityWaitMode}
            onChange={(event) => {
              onDismissProblem?.();
              updateCapacityWaitMode(event.target.value as CapacityWaitMode);
            }}
          >
            <option value="reject">立即改派备用，全满则拒绝（默认）</option>
            <option value="wait_when_exhausted">全满时排队（优先改派备用候选，全满后排队）</option>
            <option value="wait_highest_priority">高优先级满额先等待（超时后改派备用）</option>
          </select>
        </Field>

        {capacityWaitMode === "wait_highest_priority" && value.selection !== "priority" && (
          <div className="notice notice-warn notice-compact">
            <CircleAlert size={14} />
            <div>
              当前未启用「按优先级主备切换」，所有候选视为同一优先级，实际效果等同于「全满时排队」。
            </div>
          </div>
        )}

        {capacityWaitMode !== "reject" && (
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Field
              label="最长等待时长（毫秒）"
              hint="范围 1–300,000 毫秒"
              error={capacityWaitTimeoutError}
            >
              <input
                data-field="routing.capacity_wait_timeout_ms"
                type="number"
                min={1}
                max={300000}
                step={1}
                placeholder="15000"
                className="mono-num"
                aria-invalid={!!capacityWaitTimeoutError || undefined}
                value={value.capacity_wait_timeout_ms ?? ""}
                onChange={(event) => {
                  onDismissProblem?.();
                  onChange({
                    ...value,
                    capacity_wait_timeout_ms:
                      event.target.value === "" || Number.isNaN(event.target.valueAsNumber)
                        ? undefined
                        : event.target.valueAsNumber,
                  });
                }}
              />
            </Field>
            <Field
              label="单配置最大排队数"
              hint="范围 1–1,000"
              error={capacityWaitMaxQueueError}
            >
              <input
                data-field="routing.capacity_wait_max_queue"
                type="number"
                min={1}
                max={1000}
                step={1}
                placeholder="32"
                className="mono-num"
                aria-invalid={!!capacityWaitMaxQueueError || undefined}
                value={value.capacity_wait_max_queue ?? ""}
                onChange={(event) => {
                  onDismissProblem?.();
                  onChange({
                    ...value,
                    capacity_wait_max_queue:
                      event.target.value === "" || Number.isNaN(event.target.valueAsNumber)
                        ? undefined
                        : event.target.valueAsNumber,
                  });
                }}
              />
            </Field>
          </div>
        )}
      </div>
    </section>

    {/* Section: Failover & Retry */}
    <section className="profile-section">
      <div className="profile-section-head">
        <div>
          <h3>故障转移与重试</h3>
          <p>失败时按分流规则或默认兜底执行同上游重试与候选切换。</p>
        </div>
        <Checkbox label="开启失败重试与故障转移" checked={!!value.allow_retries}
          onChange={(allow_retries) => onChange({ ...value, allow_retries })} />
      </div>

      {value.allow_retries && (
        <div className="grid gap-5">
          {/* Partition 1: Global Limits & Duplicate Send Permissions */}
          <div className="grid gap-3.5">
            <div>
              <strong className="text-[13px] font-semibold">全局上限与重发许可</strong>
              <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
                对分流规则、默认兜底与策略均生效。
              </p>
            </div>
            <div className="form-grid">
              <Field label="单次请求总尝试次数上限（含首次）" hint="范围 1–32 次，留空默认 3 次。">
                <input
                  data-field="routing.max_attempts"
                  type="number"
                  min={1}
                  max={32}
                  step={1}
                  placeholder="3"
                  className="mono-num max-w-40"
                  value={value.max_attempts ?? ""}
                  onChange={(event) => onChange({ ...value, max_attempts: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber })}
                />
              </Field>
              <div className="grid content-center gap-1.5">
                <div className="inline-flex items-center gap-1">
                  <Checkbox label="允许策略在请求可能已发出时申请重发" checked={!!value.allow_possible_duplicate}
                    onChange={(allow_possible_duplicate) => onChange({ ...value, allow_possible_duplicate })} />
                  <HelpTip text="开启后，Starlark 策略即使在上游可能已收到请求的情况下也可触发重发；请注意上游可能已开始计费。" />
                </div>
              </div>
            </div>

            <div className="space-y-2 border-t border-border/80 pt-3">
              <div className="flex flex-wrap items-start justify-between gap-2">
                <div>
                  <div className="flex items-center gap-1.5">
                    <strong className="text-xs font-semibold">连接中断后允许重发</strong>
                    <HelpTip text="仅勾选后，对应阶段的传输失败才会重发；「连接建立失败（connect）」确认未发出，天然允许重发，无需勾选。" />
                  </div>
                  <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
                    注意：上游可能已收到请求并开始计费，重发可能导致重复扣费。
                  </p>
                </div>
                <div className="inline-flex shrink-0 items-center gap-1">
                  <Button
                    variant="quiet"
                    size="xs"
                    onClick={() => updateDuplicateTransportErrors([...duplicateEligibleTransportFailures])}
                  >
                    全选
                  </Button>
                  <Button
                    variant="quiet"
                    size="xs"
                    onClick={() => updateDuplicateTransportErrors([])}
                  >
                    清空
                  </Button>
                </div>
              </div>
              <div className="setting-list">
                {duplicateEligibleTransportFailures.map((kind) => {
                  const detail = transportFailureDetails[kind];
                  const checked = duplicateErrors.includes(kind);
                  return (
                    <label
                      key={kind}
                      className="setting-list-row cursor-pointer transition-colors hover:bg-muted/35"
                    >
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-baseline gap-1.5">
                          <span className="text-xs font-medium text-foreground">{detail.label}</span>
                          <code className="text-[11px] text-muted-foreground">{kind}</code>
                        </div>
                        <p className="mt-0.5 text-[11.5px] leading-snug text-muted-foreground">{detail.duplicateNote}</p>
                      </div>
                      <input
                        type="checkbox"
                        aria-label={`${detail.label} 可能已发出时允许重发`}
                        checked={checked}
                        onChange={(event) => {
                          const nextChecked = event.target.checked;
                          const next = duplicateEligibleTransportFailures.filter((item) =>
                            item === kind ? nextChecked : duplicateErrors.includes(item),
                          );
                          updateDuplicateTransportErrors(next);
                        }}
                      />
                    </label>
                  );
                })}
              </div>
            </div>
          </div>

          {/* Partition 2: Error-Based Retry Rules (Priority Match) */}
          <RetryRulesEditor
            value={value.retry_rules ?? []}
            duplicateTransportErrors={duplicateErrors}
            onGrantDuplicateErrors={grantDuplicateTransportErrors}
            defaultMode={defaultRetryMode}
            totalLimit={totalAttemptLimit}
            defaultMaxAttempts={value.same_target_max_attempts}
            defaultDelayMs={value.same_target_retry_delay_ms}
            onChange={(retry_rules) => {
              if (retry_rules.length > 0) {
                onChange({ ...value, retry_rules });
              } else {
                const { retry_rules: _retryRules, ...rest } = value;
                onChange(rest);
              }
            }}
          />

          {/* Partition 3: Default Fallback Strategy */}
          <div className="grid gap-3.5 border-t border-border/80 pt-4">
            <div>
              <strong className="text-[13px] font-semibold">默认兜底策略</strong>
              <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
                未命中上方分流规则时，按此模式和触发条件重试或切换候选。
              </p>
            </div>

            <Field label="默认调度模式">
              <select
                data-field="routing.retry_mode"
                className="max-w-lg"
                value={defaultRetryMode}
                onChange={(event) => updateDefaultRetryMode(event.target.value as RetryRuleMode)}
              >
                {retryModeOptions.map((option) => (
                  <option key={option.value} value={option.value}>
                    {option.label}
                  </option>
                ))}
              </select>
            </Field>

            {defaultRetryMode !== "failover_only" && (
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <Field label="单候选尝试次数上限（含首次）" hint={`范围 1–32；留空跟随总尝试上限（${totalAttemptLimit} 次）。`}>
                  <input
                    data-field="routing.same_target_max_attempts"
                    type="number"
                    min={1}
                    max={32}
                    step={1}
                    placeholder={String(totalAttemptLimit)}
                    className="mono-num"
                    value={value.same_target_max_attempts ?? ""}
                    onChange={(event) => onChange({
                      ...value,
                      same_target_max_attempts: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber,
                    })}
                  />
                </Field>
                <Field
                  label={
                    <span className="inline-flex items-center gap-1">
                      同上游重试间隔（毫秒）
                      <HelpTip text="同上游重试使用固定等待间隔，单请求累计等待上限 60 秒；若目标正处于自动隔离或冷却且剩余时长大于此间隔，将跳过同上游重试。切换其他候选始终无等待。" />
                    </span>
                  }
                  hint={<>范围 0–30,000，默认 0 毫秒。{value.failover_stream_errors?.length ? streamRetryDelayHint : null}</>}
                >
                  <input
                    data-field="routing.same_target_retry_delay_ms"
                    type="number"
                    min={0}
                    max={30000}
                    step={50}
                    placeholder="0"
                    className="mono-num"
                    value={value.same_target_retry_delay_ms ?? ""}
                    onChange={(event) => onChange({
                      ...value,
                      same_target_retry_delay_ms: event.target.value === "" || Number.isNaN(event.target.valueAsNumber) ? undefined : event.target.valueAsNumber,
                    })}
                  />
                </Field>
              </div>
            )}

            <StatusCodeTagsInput
              label="触发重试的 HTTP 状态码"
              hint="收到这些 400–599 状态码且响应尚未输出时触发。"
              value={value.failover_statuses}
              onChange={(failover_statuses) => onChange({ ...value, failover_statuses })}
            />

            <StreamFailureFields
              label="触发重试的 Responses 流错误"
              value={(value.failover_stream_errors ?? []).filter(isStreamFailure)}
              onChange={(failover_stream_errors) => {
                const { failover_stream_errors: _streamErrors, ...rest } = value;
                onChange(failover_stream_errors.length > 0 ? { ...rest, failover_stream_errors } : rest);
              }}
            />

            <div className="space-y-2">
              <TransportFailureFields
                label="触发重试的传输失败类别"
                value={defaultTriggerErrors}
                showQuickActions
                onChange={updateDefaultTransportErrors}
              />
              <TransportDuplicatePermissionHint
                selectedTransportErrors={defaultTriggerErrors}
                duplicateTransportErrors={duplicateErrors}
                onGrantDuplicateErrors={grantDuplicateTransportErrors}
              />
            </div>
          </div>
        </div>
      )}
    </section>

    {/* Section: Upstream Per-Attempt Timeouts */}
    <section className="profile-section">
      <div className="profile-section-head">
        <div>
          <div className="flex items-center gap-1.5">
            <h3>上游单次尝试超时</h3>
            <HelpTip text="如需首包超时或非流式超时后自动重试，请在上方开启失败重试，并勾选「连接或响应超时」的触发与重发许可。" />
          </div>
          <p>留空或填 0 表示不限（单位：秒，上限 3,600）。</p>
        </div>
      </div>
      <div className="grid grid-cols-1 gap-3 md:grid-cols-3">
        <Field
          label={
            <span className="inline-flex items-center gap-1">
              流式首包超时（秒）
              <HelpTip text="等待流式响应头及首个非空 SSE 数据块的时间上限；超时归类为「连接或响应超时（timeout）」，可参与冷却及获准重试或故障转移。" />
            </span>
          }
          hint="等待流式返回首个内容的最长时间"
        >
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
        <Field
          label={
            <span className="inline-flex items-center gap-1">
              流式空闲超时（秒）
              <HelpTip text="读取 SSE 流式响应期间等待上游下次数据的最长静默间隔，不受保活注释和慢客户端背压影响；超时将中断连接并触发冷却，不会重试。" />
            </span>
          }
          hint="流式输出中途卡顿的最长等待时间"
        >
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
        <Field
          label={
            <span className="inline-flex items-center gap-1">
              非流式请求超时（秒）
              <HelpTip text="适用于非流式生成及压缩、计数、向量嵌入、生图、审核、非 SSE 语音合成等请求；收到响应头前超时按「连接或响应超时（timeout）」处理。" />
            </span>
          }
          hint="非流式请求从发起到完成的总超时"
        >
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
    </section>

    {/* Section: Session Affinity, Responses Continuation & Diagnostic Text */}
    <section className="profile-section">
      <div className="profile-section-head">
        <div>
          <h3>会话粘性与诊断</h3>
          <p>配置多轮会话粘性、Responses 续接、流式保活与错误日志保留。</p>
        </div>
      </div>

      <div className="setting-list">
        <label className="setting-list-row cursor-pointer">
          <div>
            <strong className="text-[13px]">客户会话软粘性</strong>
            <p className="text-xs text-muted-foreground">识别到同一会话后，优先路由到上次命中的上游与凭据，提升缓存命中率。</p>
          </div>
          <input type="checkbox" checked={!!value.soft_affinity} onChange={(e) => onChange({ ...value, soft_affinity: e.target.checked })} />
        </label>

        <label className="setting-list-row cursor-pointer">
          <div>
            <strong className="text-[13px]">Responses 引用严格续接</strong>
            <p className="text-xs text-muted-foreground">记住前序响应 ID，确保后续引用同一响应的请求继续路由到兼容凭据。</p>
          </div>
          <input type="checkbox" checked={!!value.track_responses} onChange={(e) => onChange({ ...value, track_responses: e.target.checked })} />
        </label>

        <label className="setting-list-row cursor-pointer">
          <div>
            <strong className="text-[13px]">动态档位分层</strong>
            <p className="text-xs text-muted-foreground">自动避开近期异常或降级的候选，同优先层内结合健康状态与权重分流。</p>
          </div>
          <input type="checkbox" checked={!!value.dynamic_tiering} onChange={(e) => onChange({ ...value, dynamic_tiering: e.target.checked })} />
        </label>

        <label className="setting-list-row cursor-pointer">
          <div>
            <strong className="text-[13px]">保存策略错误文本</strong>
            <p className="text-xs text-muted-foreground">排障时开启，在观测明细中额外记录策略报错内容。</p>
          </div>
          <input type="checkbox" checked={!!value.save_policy_error_text} onChange={(e) => onChange({ ...value, save_policy_error_text: e.target.checked })} />
        </label>

        <label className="setting-list-row cursor-pointer">
          <div>
            <strong className="text-[13px]">保存上游错误文本</strong>
            <p className="text-xs text-muted-foreground">排障时开启，记录上游失败与故障切换时的脱敏错误片段，支持进行中查看。</p>
          </div>
          <input type="checkbox" checked={!!value.save_upstream_error_text} onChange={(e) => onChange({ ...value, save_upstream_error_text: e.target.checked })} />
        </label>
      </div>

      <div className="grid gap-3.5 pt-1">
        <div className="grid gap-3">
          <Field
            label={
              <span className="inline-flex items-center gap-1">
                SSE 流式保活间隔（秒）
                <HelpTip text="仅在上游返回未压缩的 text/event-stream 流式响应时生效；在事件帧边界空闲达到间隔后发送 : keep-alive 注释，防止反向代理或客户端断连。" />
              </span>
            }
            hint="留空或填 0 关闭；范围 1–300（建议 15）。"
          >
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
              <div className="toggle-card">
                <div>
                  <div className="flex items-center gap-1.5">
                    <strong className="text-[13px]">首包过慢时提前发送保活</strong>
                    <HelpTip text="仅流式请求生效：等待上游响应头达阈值时提前返回 200 SSE 保活，不再透传上游原始响应头；未输出正文前仍可故障转移或重试，全部失败时返回 SSE 错误帧。" />
                  </div>
                  <p className="text-xs text-muted-foreground">上游思考耗时较长时，提前保持连接不断开。</p>
                </div>
                <input type="checkbox" aria-label="首包过慢时提前发送保活" className="cursor-pointer" checked={!!value.sse_keepalive_precommit}
                  onChange={(event) => onChange({
                    ...value,
                    sse_keepalive_precommit: event.target.checked,
                    ...(event.target.checked ? {} : { sse_keepalive_precommit_delay_sec: undefined }),
                  })} />
              </div>
              {!!value.sse_keepalive_precommit && (
                <Field
                  label={
                    <span className="inline-flex items-center gap-1">
                      提前保活等待阈值（秒）
                      <HelpTip text="按整次请求累计等待耗时计算，跨故障转移或重试不重置。常见 60 秒超时的反向代理/客户端建议填 45，Cloudflare（100 秒）建议填 80。" />
                    </span>
                  }
                  hint="留空或填 0 沿用保活间隔；范围 0–600。"
                >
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
      </div>
    </section>
  </>;
}

function RetryRulesEditor({
  value,
  duplicateTransportErrors,
  onGrantDuplicateErrors,
  defaultMode,
  totalLimit,
  defaultMaxAttempts,
  defaultDelayMs,
  onChange,
}: {
  value: RetryRule[];
  duplicateTransportErrors: TransportFailure[];
  onGrantDuplicateErrors: (kinds: TransportFailure[]) => void;
  defaultMode: RetryRuleMode;
  totalLimit: number;
  defaultMaxAttempts?: number;
  defaultDelayMs?: number;
  onChange: (rules: RetryRule[]) => void;
}) {
  const keySeqRef = useRef(1);
  const keysRef = useRef<number[]>([]);
  if (keysRef.current.length < value.length) {
    while (keysRef.current.length < value.length) {
      keysRef.current.push(keySeqRef.current++);
    }
  } else if (keysRef.current.length > value.length) {
    keysRef.current = keysRef.current.slice(0, value.length);
  }

  const defaultUsesSameTarget = defaultMode !== "failover_only";
  const effectiveDefaultMax =
    defaultUsesSameTarget &&
    typeof defaultMaxAttempts === "number" &&
    !Number.isNaN(defaultMaxAttempts) &&
    defaultMaxAttempts > 0
      ? Math.min(defaultMaxAttempts, totalLimit)
      : totalLimit;
  const effectiveDefaultDelay =
    defaultUsesSameTarget &&
    typeof defaultDelayMs === "number" &&
    !Number.isNaN(defaultDelayMs)
      ? defaultDelayMs
      : 0;

  function addRule() {
    if (value.length >= MAX_RETRY_RULES) return;
    const has429Rule = value.some((rule) => rule.statuses?.includes(429));
    const nextRule: RetryRule =
      value.length === 0 && !has429Rule
        ? { statuses: [429], mode: "same_target_only" }
        : { mode: "same_target_only" };
    keysRef.current = [...keysRef.current, keySeqRef.current++];
    onChange([...value, nextRule]);
  }

  function updateRule(index: number, nextRule: RetryRule) {
    onChange(value.map((rule, position) => (position === index ? nextRule : rule)));
  }

  function moveRule(index: number, target: number) {
    if (target < 0 || target >= value.length) return;
    const nextKeys = [...keysRef.current];
    [nextKeys[index], nextKeys[target]] = [nextKeys[target], nextKeys[index]];
    keysRef.current = nextKeys;
    const ordered = [...value];
    [ordered[index], ordered[target]] = [ordered[target], ordered[index]];
    onChange(ordered);
  }

  function removeRule(index: number) {
    keysRef.current = keysRef.current.filter((_, position) => position !== index);
    onChange(value.filter((_, position) => position !== index));
  }

  return (
    <div className="grid gap-3 border-t border-border/80 pt-4">
      <div className="flex flex-wrap items-start justify-between gap-2.5">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <strong className="text-[13px] font-semibold">按错误分流规则（可选）</strong>
            <HelpTip text="命中 HTTP 状态码或流错误即允许重发。传输失败按「连接中断后允许重发」设置处理。分流规则与默认策略共用总尝试次数和 60 秒等待上限。" />
            <span className="mono-num text-xs text-muted-foreground">
              {value.length} / {MAX_RETRY_RULES}
            </span>
          </div>
          <p className="mt-0.5 text-xs leading-relaxed text-muted-foreground">
            按顺序命中首条规则，优先于下方默认兜底策略。
          </p>
        </div>
        <Button
          variant="outline"
          size="sm"
          className="shrink-0"
          disabled={value.length >= MAX_RETRY_RULES}
          onClick={addRule}
        >
          <Plus size={13} />添加规则
        </Button>
      </div>

      {value.length > 0 && (
        <div className="grid gap-3">
          {value.map((rule, index) => {
            const ruleKey = keysRef.current[index] ?? index;
            const hasNoMatcher = !(rule.statuses?.length) && !(rule.transport_errors?.length) && !(rule.stream_errors?.length);
            const ruleTransportErrors: TransportFailure[] = (rule.transport_errors ?? []).filter(isTransportFailure);
            return (
              <div
                key={ruleKey}
                className="grid min-w-0 gap-3 rounded-[var(--radius-md)] border border-border bg-subtle p-3"
              >
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border/70 pb-2">
                  <span className="mono-num text-xs font-medium text-muted-foreground">
                    规则 #{index + 1}
                  </span>
                  <div className="flex flex-wrap items-center gap-1">
                    <Button
                      variant="quiet"
                      size="xs"
                      aria-label={`上移规则 #${index + 1}`}
                      disabled={index === 0}
                      onClick={() => moveRule(index, index - 1)}
                    >
                      <ArrowUp size={13} />上移
                    </Button>
                    <Button
                      variant="quiet"
                      size="xs"
                      aria-label={`下移规则 #${index + 1}`}
                      disabled={index + 1 === value.length}
                      onClick={() => moveRule(index, index + 1)}
                    >
                      <ArrowDown size={13} />下移
                    </Button>
                    <Button
                      variant="quiet-danger"
                      size="xs"
                      aria-label={`删除规则 #${index + 1}`}
                      onClick={() => removeRule(index)}
                    >
                      <Trash2 size={13} />删除
                    </Button>
                  </div>
                </div>

                <Field label="分流模式">
                  <select
                    value={rule.mode}
                    onChange={(event) => {
                      const nextMode = event.target.value as RetryRuleMode;
                      if (nextMode === "failover_only") {
                        const {
                          same_target_max_attempts: _maxAttempts,
                          same_target_retry_delay_ms: _delayMs,
                          ...rest
                        } = rule;
                        updateRule(index, { ...rest, mode: nextMode });
                      } else {
                        updateRule(index, { ...rule, mode: nextMode });
                      }
                    }}
                  >
                    {retryModeOptions.map((option) => (
                      <option key={option.value} value={option.value}>
                        {option.label}
                      </option>
                    ))}
                  </select>
                </Field>

                <StatusCodeTagsInput
                  label="匹配 HTTP 状态码"
                  hint="400–599，命中即触发并视为允许重发。"
                  value={rule.statuses}
                  onChange={(statuses) => updateRule(index, { ...rule, statuses })}
                />

                <TransportFailureFields
                  label="匹配传输失败类别"
                  value={ruleTransportErrors}
                  onChange={(transport_errors) =>
                    updateRule(index, {
                      ...rule,
                      transport_errors: transport_errors.length > 0 ? transport_errors : undefined,
                    })
                  }
                />

                <StreamFailureFields
                  label="匹配 Responses 流错误"
                  value={(rule.stream_errors ?? []).filter(isStreamFailure)}
                  onChange={(stream_errors) => updateRule(index, {
                    ...rule,
                    stream_errors: stream_errors.length > 0 ? stream_errors : undefined,
                  })}
                />

                {hasNoMatcher && (
                  <p
                    role="alert"
                    className="flex items-start gap-1.5 text-xs font-medium text-warn"
                  >
                    <CircleAlert size={14} className="mt-0.5 shrink-0" />
                    <span>请至少选择一种重试条件。</span>
                  </p>
                )}

                <TransportDuplicatePermissionHint
                  selectedTransportErrors={ruleTransportErrors}
                  duplicateTransportErrors={duplicateTransportErrors}
                  onGrantDuplicateErrors={onGrantDuplicateErrors}
                />

                {rule.mode !== "failover_only" && (
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <Field
                      label="单候选尝试次数上限（含首次）"
                      hint={
                        defaultUsesSameTarget
                          ? `范围 1–32；留空继承默认（${effectiveDefaultMax} 次）。`
                          : `范围 1–32；留空跟随总尝试上限（${totalLimit} 次）。`
                      }
                    >
                      <input
                        type="number"
                        min={1}
                        max={32}
                        step={1}
                        placeholder={String(defaultUsesSameTarget ? effectiveDefaultMax : totalLimit)}
                        className="mono-num"
                        value={rule.same_target_max_attempts ?? ""}
                        onChange={(event) => {
                          const raw = event.target.value;
                          const nextVal =
                            raw === "" || Number.isNaN(event.target.valueAsNumber)
                              ? undefined
                              : event.target.valueAsNumber;
                          updateRule(index, { ...rule, same_target_max_attempts: nextVal });
                        }}
                      />
                    </Field>
                    <Field
                      label="同上游重试间隔（毫秒）"
                      hint={<>
                        {defaultUsesSameTarget
                          ? `范围 0–30,000，留空继承默认值（${effectiveDefaultDelay} 毫秒）。`
                          : "范围 0–30,000，留空按 0 毫秒处理。"}
                        {rule.stream_errors?.length ? streamRetryDelayHint : "间隔为 0 时立即重试。"}
                      </>}
                    >
                      <input
                        type="number"
                        min={0}
                        max={30000}
                        step={50}
                        placeholder={String(defaultUsesSameTarget ? effectiveDefaultDelay : 0)}
                        className="mono-num"
                        value={rule.same_target_retry_delay_ms ?? ""}
                        onChange={(event) => {
                          const raw = event.target.value;
                          const nextVal =
                            raw === "" || Number.isNaN(event.target.valueAsNumber)
                              ? undefined
                              : event.target.valueAsNumber;
                          updateRule(index, { ...rule, same_target_retry_delay_ms: nextVal });
                        }}
                      />
                    </Field>
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}

function TransportDuplicatePermissionHint({
  selectedTransportErrors,
  duplicateTransportErrors,
  onGrantDuplicateErrors,
}: {
  selectedTransportErrors: TransportFailure[];
  duplicateTransportErrors: TransportFailure[];
  onGrantDuplicateErrors: (kinds: TransportFailure[]) => void;
}) {
  const missingRequired = selectedTransportErrors.filter(
    (kind) =>
      (kind === "write" || kind === "response" || kind === "other") &&
      !duplicateTransportErrors.includes(kind),
  );
  const missingTimeout =
    selectedTransportErrors.includes("timeout") &&
    !duplicateTransportErrors.includes("timeout");
  if (missingRequired.length === 0 && !missingTimeout) return null;

  const missingAll: TransportFailure[] = [
    ...(missingTimeout ? (["timeout"] as TransportFailure[]) : []),
    ...missingRequired,
  ];
  const formatKind = (kind: TransportFailure) => `${transportFailures[kind]}（${kind}）`;

  if (missingRequired.length > 0) {
    return (
      <div
        role="alert"
        className="notice notice-warn notice-compact items-center justify-between"
      >
        <CircleAlert size={14} />
        <div className="min-w-0 flex-1">
          {missingRequired.map(formatKind).join("、")} 需在上方「连接中断后允许重发」中勾选后才会触发重试
          {missingTimeout
            ? `；${formatKind("timeout")} 发出后的等待超时同样需勾选允许重发。`
            : "。"}
        </div>
        <Button
          variant="outline"
          size="xs"
          className="shrink-0"
          onClick={() => onGrantDuplicateErrors(missingAll)}
        >
          一键允许重发
        </Button>
      </div>
    );
  }

  return (
    <div
      className="flex flex-wrap items-center justify-between gap-2 rounded-[var(--radius-md)] border border-border bg-subtle px-2.5 py-2 text-xs leading-relaxed text-muted-foreground"
    >
      <div className="flex min-w-0 flex-1 items-start gap-1.5">
        <AlertCircle size={14} className="mt-0.5 shrink-0" />
        <span>
          「连接或响应超时（timeout）」当前仅建连阶段超时会重试；如需等待响应超时也重试，请在上方勾选允许重发。
        </span>
      </div>
      <Button
        variant="outline"
        size="xs"
        className="shrink-0"
        onClick={() => onGrantDuplicateErrors(["timeout"])}
      >
        允许超时重发
      </Button>
    </div>
  );
}

function StreamFailureFields({ label, value, onChange }: EditorProps<StreamFailure[]> & { label: string }) {
  return <div role="group" aria-label={label} className="form-fieldset">
    <span className="inline-flex items-center gap-1 text-xs font-semibold text-muted-foreground">
      {label}
      <HelpTip text="仅适用于 OpenAI Responses 的未压缩 SSE。网关在提交业务响应前最多预读 256 KiB，最长等待 5 秒。" />
    </span>
    <div className="flex flex-wrap gap-x-5 gap-y-1.5">
      {allStreamFailures.map((code) => <Checkbox
        key={code}
        label={code === "rate_limit_exceeded" ? "限流（rate_limit_exceeded）" : "服务错误（server_error）"}
        checked={value.includes(code)}
        onChange={(checked) => onChange(allStreamFailures.filter((item) => item === code ? checked : value.includes(item)))}
      />)}
    </div>
    {value.length > 0 && (
      <p className="text-xs leading-relaxed text-muted-foreground">命中所选错误码时允许重发，可能产生额外费用。</p>
    )}
  </div>;
}

function TransportFailureFields({
  label,
  value,
  onChange,
  showQuickActions = false,
}: EditorProps<TransportFailure[]> & { label: string; showQuickActions?: boolean }) {
  return <div role="group" aria-label={label} className="form-fieldset">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <span className="text-xs font-semibold text-muted-foreground">{label}</span>
      {showQuickActions && (
        <div className="inline-flex items-center gap-1">
          <Button
            variant="quiet"
            size="xs"
            onClick={() => onChange([...allTransportFailures])}
          >
            全选
          </Button>
          <Button
            variant="quiet"
            size="xs"
            onClick={() => onChange([])}
          >
            清空
          </Button>
        </div>
      )}
    </div>
    <div className="flex flex-wrap gap-x-5 gap-y-1.5">
      {allTransportFailures.map((kind) => (
        <span key={kind} title={`${transportFailureDetails[kind].description}（${kind}）`}>
          <Checkbox
            label={transportFailures[kind]}
            checked={value.includes(kind)}
            onChange={(checked) =>
              onChange(checked ? allTransportFailures.filter((item) => item === kind || value.includes(item)) : value.filter((item) => item !== kind))
            }
          />
        </span>
      ))}
    </div>
  </div>;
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
  return <ProtocolDetails name="会话标识提取规则" summary={value.length ? `已配置 ${value.length} 条规则` : "未配置"}>
    <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
      <span>按顺序从请求中提取会话标识，用于驱动多轮对话粘性。</span>
      <HelpTip text="按从上到下的顺序读取：某项缺失时继续检查下一项；若已读到值但格式无效，则停止回退。填写相同「共享组」的规则共用同一会话命名空间。" />
    </div>
    {value.map((source, index) => <div className="condition bg-card" key={index}>
      <div className="form-grid">
        <Field label="规则标识"><input required className="font-mono" placeholder="例如 client-header" value={source.id} pattern="[A-Za-z0-9_.-]+" maxLength={100}
          onChange={(event) => edit(index, { ...source, id: event.target.value })} /></Field>
        <Field label="提取位置"><select value={source.kind} onChange={(event) => edit(index, { ...source, kind: event.target.value as SessionSource["kind"] })}>
          <option value="header">HTTP Header</option><option value="query">URL Query 参数</option><option value="json">请求体 JSON 字段</option>
        </select></Field>
        <Field label={source.kind === "json" ? "JSON 字段路径" : "参数名称"}>
          <input required className="font-mono" value={source.name} placeholder={source.kind === "json" ? "metadata.session_id" : "X-Session-Id"}
            onChange={(event) => edit(index, { ...source, name: event.target.value })} /></Field>
        <Field
          label={
            <span className="inline-flex items-center gap-1">
              共享组（可选）
              <HelpTip text="不同提取规则填写相同共享组名称时，会视为同一会话空间；留空则各自独立。" />
            </span>
          }
        ><input className="font-mono" value={source.group ?? ""} placeholder="留空表示独立空间" pattern="[A-Za-z0-9_.-]+" maxLength={100}
          onChange={(event) => edit(index, { ...source, group: event.target.value || undefined })} /></Field>
      </div>
      <div className="form-actions">
        <Button variant="quiet" size="xs" disabled={index === 0} onClick={() => move(index, index - 1)}><ArrowUp size={13} />上移</Button>
        <Button variant="quiet" size="xs" disabled={index + 1 === value.length} onClick={() => move(index, index + 1)}><ArrowDown size={13} />下移</Button>
        <Button variant="quiet-danger" size="xs" onClick={() => onChange(value.filter((_, position) => position !== index))}><Trash2 size={13} />移除规则</Button>
      </div>
    </div>)}
    <div>
      <Button variant="outline" disabled={value.length >= 16} onClick={() => onChange([...value, { id: "", kind: "header", name: "" }])}>
        <Plus size={14} />添加提取规则
      </Button>
    </div>
  </ProtocolDetails>;
}

export function GatewayKeyFields({ value, saved, onChange, active = true }: EditorProps<GatewayKey> & { saved?: GatewayKey; active?: boolean }) {
  return <>
    <Identity value={value} onChange={(item) => onChange({ ...value, ...item })} />
    <ResourcePicker category="request-profiles" label="绑定请求配置" value={value.request_profile_id} onChange={(request_profile_id) => onChange({ ...value, request_profile_id })} />
    {value.id && (
      <div className="field">
        <span>网关访问 Key</span>
        <InlineSecretField
          subjectKey={`gateway-key:${value.id}:${saved?.material_hint ?? ""}`}
          active={active}
          hint={saved?.material_hint ?? value.material_hint}
          emptyHintBadge="已生成"
          subjectLabel="网关访问 Key"
          fetchSecret={() => getGatewayKeySecret(value.id).then((data) => data.material)}
        />
        <small>客户端调用数据面接口时通过此 Key 认证；完整明文按需临时读取，隐藏或离开页面后立即清除。</small>
      </div>
    )}
  </>;
}
