import * as AlertDialog from "@radix-ui/react-alert-dialog";
import { useQuery } from "@tanstack/react-query";
import { Link, useBlocker } from "@tanstack/react-router";
import {
  AlertCircle, ArrowLeft, ArrowUpRight, Check, ChevronRight, CircleAlert, Clock3, Copy, Plus, RefreshCw, RotateCcw, X,
} from "lucide-react";
import { useEffect, useRef, useState, type ComponentPropsWithRef, type ReactNode } from "react";
import { APIError, listQuery, type Application, type MutationResult, type Problem } from "./api";
import { toast } from "./toast";

export function Button({ variant = "default", className = "", type = "button", ...props }: ComponentPropsWithRef<"button"> & {
  variant?: "default" | "outline" | "quiet" | "danger";
}) {
  return <button type={type} className={"button button-" + variant + (className ? " " + className : "")} {...props} />;
}

export function CredentialLayout({ items, active, onSelect, actions, children }: {
  items: { key: string; title: string; detail?: ReactNode }[];
  active?: string;
  onSelect: (key: string) => void;
  actions?: ReactNode;
  children: ReactNode;
}) {
  return <div className="credential-layout">
    <div className="credential-index">
      <div className="credential-index-heading"><h2>所属凭据</h2>{actions}</div>
      {items.length > 0 && <ul aria-label="上游凭据">{items.map((item) => <li key={item.key}>
        <Button variant="quiet" aria-pressed={item.key === active} onClick={() => onSelect(item.key)}>
          <strong>{item.title}</strong>{item.detail && <small>{item.detail}</small>}
        </Button>
      </li>)}</ul>}
    </div>
    <div className="credential-work">{children}</div>
  </div>;
}

export function revealInvalid(form: HTMLFormElement): boolean {
  const control = Array.from(form.elements).find((element): element is HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement =>
    (element instanceof HTMLInputElement || element instanceof HTMLSelectElement || element instanceof HTMLTextAreaElement) &&
    element.willValidate && !element.validity.valid);
  if (!control) return false;
  for (let detail = control.closest("details"); detail; detail = detail.parentElement?.closest("details") ?? null) {
    detail.open = true;
  }
  control.focus();
  control.reportValidity();
  return true;
}

export function PageHeader({ title, description, actions, parent }: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  parent?: ReactNode;
}) {
  return <header className="page-heading">
    {parent && <div className="breadcrumb"><ArrowLeft size={13} /> {parent} <ChevronRight size={13} /></div>}
    <div className="heading-row">
      <div><h1>{title}</h1>{description && <p>{description}</p>}</div>
      {actions && <div className="heading-actions">{actions}</div>}
    </div>
  </header>;
}

export function Panel({ title, description, actions, children, className = "" }: {
  title?: string;
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  return <section className={"surface" + (className ? " " + className : "")}>
    {(title || actions) && <div className="surface-heading">
      <div>{title && <h2>{title}</h2>}{description && <p>{description}</p>}</div>
      {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
    </div>}
    {children}
  </section>;
}

export function Field({ label, hint, error, children }: {
  label: ReactNode; hint?: ReactNode; error?: ReactNode; children: ReactNode;
}) {
  return <label className="field">
    <span>{label}</span>
    {children}
    {error ? <span role="alert" className="field-error">{error}</span> : hint && <small>{hint}</small>}
  </label>;
}

export function Checkbox({ label, checked, onChange }: { label: ReactNode; checked: boolean; onChange: (checked: boolean) => void }) {
  return <label className="checkbox"><input type="checkbox" checked={checked} onChange={(event) => onChange(event.target.checked)} />{label}</label>;
}

export function lines(text: string) {
  return text.split("\n").filter((line) => line !== "");
}

export function StringRows({ value, onChange }: { value: string[]; onChange: (value: string[]) => void }) {
  const [text, setText] = useState(() => value.join("\n"));
  useEffect(() => {
    setText((previous) => JSON.stringify(lines(previous)) === JSON.stringify(value) ? previous : value.join("\n"));
  }, [value]);
  return <textarea rows={3} value={text} onChange={(event) => {
    setText(event.target.value);
    onChange(lines(event.target.value));
  }} />;
}

export function Badge({ children, tone = "neutral", dot = true, className = "", title }: {
  children: ReactNode; tone?: "neutral" | "good" | "warn" | "danger"; dot?: boolean; className?: string; title?: string;
}) {
  return <span className={"badge badge-" + tone + (className ? " " + className : "")} title={title}>
    {dot && <span aria-hidden className="badge-dot" />}{children}
  </span>;
}

export function IdPill({ id }: { id: string }) {
  return <span className="id-pill">#{id}</span>;
}

type RefCategory = "upstreams" | "proxies" | "credentials" | "request-profiles" | "gateway-keys" | "models" | "policies";
type NamedRecord = { id: string; display_name?: string | null; request_name?: string; url?: string };

export function ResourceReference({ category, id, prefix, fallbackName, chip = false, onClick }: {
  category: RefCategory; id: string; prefix?: string; fallbackName?: string; chip?: boolean; onClick?: () => void;
}) {
  const query = useQuery(listQuery<NamedRecord>("/" + category));
  const match = query.data?.find((entry) => entry.id === id);
  const name = match?.display_name?.trim() || match?.request_name?.trim() || match?.url?.trim() || fallbackName?.trim();
  return <Link className={chip ? "ref-chip" : "ref-link"} to="/$category/$id" params={{ category, id }} onClick={onClick}>
    {prefix && <span className="text-muted-foreground">{prefix}</span>}
    {name && <span>{name}</span>}
    <IdPill id={id} />
    {chip && <ArrowUpRight size={13} className="text-muted-foreground" />}
  </Link>;
}

export const applicationLabels: Record<Application, string> = {
  applied: "已生效",
  pending: "等待生效",
  failed: "生效失败",
  not_applicable: "无需生效",
};

export function ApplicationBadge({ application }: { application: Application }) {
  const tone = application === "applied" ? "good" : application === "pending" ? "warn" : application === "failed" ? "danger" : "neutral";
  return <Badge tone={tone}>{applicationLabels[application] ?? application}</Badge>;
}

export function MutationNotice({ data, onDismiss }: { data?: MutationResult; onDismiss?: () => void }) {
  if (!data) return null;
  const job = data.result;
  return <div role="status" className="notice notice-ok">
    <Check size={17} />
    <div>
      <div className="flex flex-wrap items-center gap-2">
        <strong>{job?.persistence === "saved" ? "已保存" : "操作已确认"}</strong>
        {job && <ApplicationBadge application={job.application} />}
      </div>
      {data.id && <div className="mt-1.5 flex items-center gap-1.5 text-xs">对象编号 <IdPill id={data.id} /></div>}
      {data.upstream_id && !data.gateway_key_id && <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-xs">
        <span>已创建上游</span> <IdPill id={data.upstream_id} />
        {!!data.credential_ids?.length && <>
          <span>· 所属凭据</span>
          {data.credential_ids.map((credId) => <IdPill key={credId} id={credId} />)}
        </>}
      </div>}
      {data.gateway_key_id && <div className="mt-1.5 flex flex-wrap items-center gap-1.5 text-xs">
        <span>上游</span> <IdPill id={data.upstream_id ?? ""} />
        <span>· 凭据</span> <IdPill id={data.credential_id ?? ""} />
        <span>· 请求配置</span> <IdPill id={data.request_profile_id ?? ""} />
        <span>· 网关 Key</span> <IdPill id={data.gateway_key_id} />
      </div>}
      {data.restriction && <ul className="mt-2 grid gap-1 text-xs">
        <li>{data.restriction.installed
          ? data.restriction.enabled ? "当前已允许按配置发起新调用" : "当前已禁止开始新的调用"
          : "当前使用限制待核实"}</li>
        {data.restriction.abort_issued !== undefined && <li>{data.restriction.abort_issued ? "已向在途请求发出中止指令" : "未发出强中止指令（不影响已在途请求）"}</li>}
        {data.restriction.local_stop_confirmed !== undefined && <li>{data.restriction.local_stop_confirmed ? "本进程停止已核实" : "本进程停止待核实"}</li>}
      </ul>}
      {data.material !== undefined && <div className="mt-2">
        <div className="text-xs font-medium">已生成密钥（请立即复制妥善保存）：</div>
        <SecretValue value={data.material} />
      </div>}
    </div>
    {onDismiss && <button type="button" className="notice-close" aria-label="关闭提示" onClick={onDismiss}><X size={14} /></button>}
  </div>;
}

export function CreationActions({ openCategory, openId, openLabel, onCreateAnother, createAnotherLabel, listCategory, listLabel, extra }: {
  openCategory: string;
  openId: string;
  openLabel: string;
  onCreateAnother: () => void;
  createAnotherLabel: string;
  listCategory: string;
  listLabel: string;
  extra?: ReactNode;
}) {
  return <div className="form-actions">
    <Link className="button button-default" to="/$category/$id" params={{ category: openCategory, id: openId }}>
      {openLabel} <ArrowUpRight size={14} />
    </Link>
    <Button variant="outline" onClick={onCreateAnother}><Plus size={14} />{createAnotherLabel}</Button>
    <Link className="button button-quiet" to="/$category" params={{ category: listCategory }}>
      <RotateCcw size={14} />{listLabel}
    </Link>
    {extra}
  </div>;
}

export function SecretValue({ value, label = "密钥", copiedMessage = "已复制到剪贴板" }: {
  value: string; label?: string; copiedMessage?: string;
}) {
  const [copyStatus, setCopyStatus] = useState<"idle" | "copied" | "failed">("idle");
  const timerRef = useRef<number | undefined>(undefined);
  useEffect(() => () => { if (timerRef.current !== undefined) window.clearTimeout(timerRef.current); }, []);
  return <div className="secret-value">
    <input aria-label={label} type="text" readOnly value={value} autoComplete="off" spellCheck={false} />
    {navigator.clipboard && <Button variant="outline" onClick={async () => {
      if (timerRef.current !== undefined) window.clearTimeout(timerRef.current);
      try {
        await navigator.clipboard.writeText(value);
        setCopyStatus("copied");
        toast.success(copiedMessage, { dedupeKey: "clipboard-copy" });
        timerRef.current = window.setTimeout(() => setCopyStatus("idle"), 2000);
      } catch {
        setCopyStatus("failed");
        toast.warn("浏览器禁止自动复制，请手动选中复制", { duration: 4000, dedupeKey: "clipboard-copy" });
        timerRef.current = window.setTimeout(() => setCopyStatus("idle"), 3000);
      }
    }}>
      {copyStatus === "copied" ? <Check size={13} /> : <Copy size={13} />}
      {copyStatus === "copied" ? "已复制" : copyStatus === "failed" ? "请手动复制" : "复制"}
    </Button>}
  </div>;
}

export type ConflictDetails = {
  gateway_key_ids?: string[];
  upstream_ids?: string[];
  credential_ids?: string[];
  request_profile_ids?: string[];
  reason?: string;
  env?: string;
  kind?: string;
  upstream_status?: number;
};

export function parseConflictDetails(details: unknown): ConflictDetails | undefined {
  if (!details || typeof details !== "object" || Array.isArray(details)) return undefined;
  return details as ConflictDetails;
}

export function hasConflictRefs(details?: ConflictDetails): boolean {
  return !!(
    details?.gateway_key_ids?.length ||
    details?.upstream_ids?.length ||
    details?.credential_ids?.length ||
    details?.request_profile_ids?.length
  );
}

const inputReasonLabels: Record<string, string> = {
  invalid_native_interface: "所选原生接口无效。",
  invalid_base_url: "Base URL 格式无效，请使用完整 http:// 或 https:// 地址且不含查询串与凭据信息。",
  invalid_catalog_path: "模型目录路径格式无效。",
  invalid_proxy_id: "所选出站代理编号格式无效。",
  proxy_not_found: "所选出站代理不存在或已被删除，请重新选择网络出口。",
  invalid_authentication: "接口认证（或所属上游默认认证）配置不完整或格式无效。",
  invalid_material: "API 密钥为空、含非法字符，或含空白字符与 Bearer 认证不兼容。",
  missing_connection: "该原生接口尚未在上游接入中配置连接地址。",
  missing_authentication: "该原生接口尚未获得有效认证（请确认凭据已绑定此接口，且上游已设默认认证或凭据已单独覆盖）。",
  upstream_disabled: "所属上游当前处于停用状态，无法发起在线目录获取。",
  credential_disabled: "当前凭据处于停用状态，无法发起在线目录获取。",
  missing_catalog_filter: "请先选择明确的目录采纳范围后再保存自动更新或采纳快照。",
  env_locked: "该项已由部署环境变量锁定，不可在线修改。",
};

const catalogFailureLabels: Record<string, (status?: number) => string> = {
  upstream_http_status: (status) => "上游模型目录接口返回异常 HTTP 状态码" + (status ? "（HTTP " + status + "）" : "") + "，请核对 Base URL、目录路径与认证密钥。",
  upstream_unreachable: () => "无法连接到上游模型目录地址，请核实上游网络可达性、出站代理与端口。",
  timeout: () => "请求上游模型目录超时，请稍后重试或检查上游响应速度。",
  invalid_response: () => "上游返回的模型目录响应格式不符合协议规范，或分页内容不完整。",
  response_too_large: () => "上游返回的模型目录体积或条目数量超出网关安全限制。",
  canceled: () => "模型目录获取请求已取消，可重新发起获取。",
};

const exactMessageTranslations: Record<string, string> = {
  "administrator authentication is not valid": "用户名或密码不正确，或当前管理会话已失效。",
  "administrator account does not exist": "指定的管理账号不存在。",
  "administrator username is already registered": "该管理用户名已被注册，请更换其他名称。",
  "at least one administrator account must remain enabled": "操作被拒绝：系统至少需要保留一个处于启用状态的管理账号。",
  "invalid administrator account input": "用户名（1–128 字节，无首尾空白与控制字符）或密码格式不符合要求。",
  "request origin is not permitted": "请求来源（Origin）未获准许，请从同源管理地址访问控制台。",
  "database commit outcome is unknown": "数据库提交结果未知。",
  "database commit outcome unknown": "数据库提交结果未知。",
  "current result cannot be verified": "暂时无法核实当前服务或数据库状态，请稍后重试。",
  "request profile is referenced by gateway keys": "无法删除此请求配置：当前仍有网关 Key 绑定到该配置。",
  "target label is already used in the selected dimensions": "目标新标签在所选范围内已被使用；标签纯改名不支持直接合并已有标签。",
  "model catalog source changed during refresh": "目录快照在浏览期间已发生变化，请重新读取最新目录。",
  "invalid JSON request": "请求数据格式无效，请检查输入内容后重试。",
  "invalid management input": "提交的配置字段取值无效，请检查表单输入。",
  "invalid upstream configuration": "上游连接配置无效，请检查默认地址、接口默认认证、出站代理、接口地址与操作路径。",
  "invalid upstream credential configuration": "凭据配置无效，请检查认证方式、Header 名称、API 密钥及模型名单规则。",
  "invalid request profile configuration": "请求配置无效，请检查准入条件、权重优先级、重试状态码（400–599）与超时/保活范围。",
  "invalid request profile configuration: too many retry rules": "按错误分流规则最多配置 16 条。",
  "invalid request profile configuration: retry rule must match at least one status or transport error": "每条按错误分流规则至少需选择一项 HTTP 状态码或传输失败类别。",
  "invalid request profile configuration: invalid retry rule status": "按错误分流规则中的 HTTP 状态码无效，仅支持 400–599。",
  "invalid request profile configuration: invalid retry rule transport error category": "按错误分流规则中的传输失败类别无效。",
  "invalid request profile configuration: invalid retry rule mode": "按错误分流规则的分流模式无效。",
  "invalid request profile configuration: invalid retry rule per-target attempt limit": "按错误分流规则中的单候选尝试次数上限无效，有效范围 1–32。",
  "invalid request profile configuration: invalid retry rule same-target retry delay": "按错误分流规则中的同渠道重试间隔无效，有效范围 0–30000 毫秒。",
  "invalid request profile configuration: failover_only retry rule cannot set same-target overrides": "「仅跨渠道切换」模式的分流规则不能设置同渠道重试覆写参数。",
  "invalid gateway key": "网关 Key 配置无效，请选择有效的请求配置。",
  "invalid target label rename": "标签名称无效：标签不能为空且不能包含控制字符。",
  "invalid security restriction": "启停限制参数无效或缺少状态基线标记，请刷新后重试。",
  "invalid policy configuration": "策略配置无效，请检查显示名称或 Starlark 源码。",
  "invalid policy configuration: at most 8 policy bindings are allowed": "最多挂接 8 项策略。",
  "invalid policy configuration: invalid policy_id": "策略编号格式无效。",
  "invalid policy configuration: duplicate policy_id": "同一列表不能重复挂接相同策略。",
  "invalid policy configuration: referenced policy does not exist": "引用的策略不存在或已被删除。",
  "invalid policy configuration: policy_bindings cannot be null": "策略挂接列表不能为空值。",
  "invalid outbound proxy configuration": "出站代理配置无效，请检查代理地址、协议与认证凭据。",
  "invalid proxy configuration": "出站代理配置无效，请检查代理地址、协议与认证凭据。",
  "invalid outbound proxy url": "代理地址格式无效：仅支持 http://、https://、socks5://，须含有效主机名与端口且禁止内嵌账号密码、路径或查询串。",
  "invalid proxy url": "代理地址格式无效：仅支持 http://、https://、socks5://，须含有效主机名与端口且禁止内嵌账号密码、路径或查询串。",
  "invalid outbound proxy authentication": "代理认证配置无效：清除字段请使用留空/清除；HTTP/HTTPS 用户名不可含冒号（:）；SOCKS5 设置密码时必须同时填写用户名且字节长度均不超过 255。",
  "invalid proxy authentication": "代理认证配置无效：清除字段请使用留空/清除；HTTP/HTTPS 用户名不可含冒号（:）；SOCKS5 设置密码时必须同时填写用户名且字节长度均不超过 255。",
  "invalid proxy_id": "出站代理编号格式无效。",
  "referenced outbound proxy does not exist": "所选出站代理不存在或已被删除。",
  "referenced proxy does not exist": "所选出站代理不存在或已被删除。",
  "outbound proxy does not exist": "所请求的出站代理不存在或已被删除。",
  "proxy does not exist": "所请求的出站代理不存在或已被删除。",
  "outbound proxy password is not set": "当前出站代理未设置密码。",
  "proxy password is not set": "当前出站代理未设置密码。",
  "outbound proxy is still referenced": "无法删除此出站代理：当前仍有上游接入引用该代理。",
  "proxy is still referenced": "无法删除此出站代理：当前仍有上游接入引用该代理。",
  "outbound proxy is referenced by upstreams": "无法删除此出站代理：当前仍有上游接入引用该代理。",
  "upstream does not exist": "所请求的上游接入不存在或已被删除。",
  "upstream credential does not exist": "所请求的上游凭据不存在或已被删除。",
  "request profile does not exist": "所请求的请求配置不存在或已被删除。",
  "gateway key does not exist": "所请求的网关 Key 不存在或已被删除。",
  "policy does not exist": "所请求的策略源码不存在或已被删除。",
  "policy is still referenced": "无法删除此策略源码：当前仍有配置对象挂接引用此策略。",
  "model does not exist": "所请求的公开模型不存在或已被删除。",
  "public model or rule does not exist": "所请求的公开模型或匹配规则不存在，或已被删除。",
  "public model request name is already registered": "该公开请求名已被其他公开模型占用，请更换名称。",
  "session capacity exceeded": "当前活动管理会话数已达上限，请稍后再试。",
  "admin token does not exist": "所请求的管理令牌不存在或已被删除。",
  "management token does not exist": "所请求的管理令牌不存在或已被删除。",
  "invalid admin token input": "管理令牌参数无效，请检查令牌名称、授权范围与有效期。",
  "invalid management token input": "管理令牌参数无效，请检查令牌名称、授权范围与有效期。",
};

export function translateErrorMessage(message?: string): string {
  if (!message) return "";
  const exact = exactMessageTranslations[message];
  if (exact) return exact;
  if (/proxy_id/i.test(message) && /not exist|not found/i.test(message)) {
    return "所选出站代理不存在或已被删除。";
  }
  if (/invalid.*proxy_id/i.test(message)) {
    return "出站代理编号格式无效。";
  }
  if (/referenced.*proxy.*(not exist|not found)|outbound proxy.*(not exist|not found)|^proxy.*(not exist|not found)/i.test(message)) {
    return "所选出站代理不存在或已被删除。";
  }
  if (/proxy.*(still referenced|in use|referenced by)/i.test(message)) {
    return "无法删除此出站代理：当前仍有上游接入引用该代理。";
  }
  if (/socks5.*(user|pass|auth|255)|password.*requires.*username|username.*required.*password/i.test(message)) {
    return "SOCKS5 认证配置无效：设置密码时必须同时填写用户名，且用户名和密码字节长度均不超过 255。";
  }
  if (/username.*colon|username.*:|http.*username/i.test(message)) {
    return "HTTP/HTTPS 代理用户名不能包含冒号（:）。";
  }
  if (/proxy.*(url|scheme|userinfo|host|port|path|query|fragment)|userinfo.*not allowed/i.test(message)) {
    return "代理地址格式无效：仅支持 http://、https://、socks5://，须含非空主机名与合法端口，禁止内嵌账号密码、路径、查询串与片段。";
  }
  if (/proxy.*(username|password|auth)/i.test(message)) {
    return "代理认证配置无效：用户名与密码不可为空字符串；HTTP/HTTPS 用户名不可含冒号（:）；SOCKS5 设置密码时须提供用户名且字节长度均不超过 255。";
  }
  if (/invalid.*(outbound )?proxy/i.test(message)) {
    return "出站代理配置无效，请检查代理地址、协议与认证凭据。";
  }
  if (/native[_ ]passthrough/i.test(message)) {
    return "未登记模型原生直通模式无效，仅支持关闭、仅凭据已采纳名单或任意模型直通。";
  }
  if (/sqlite_compact.*sqlite|vacuum.*sqlite|only supported.*sqlite/i.test(message)) {
    return "整理数据库空间仅适用于 SQLite 引擎。";
  }
  if (/vacuum.*in progress|compact.*in progress|already running/i.test(message)) {
    return "已有空间整理任务正在执行，请稍后再试。";
  }
  return message;
}

export function translateProblem(error: Error, problem?: Problem, overrideMessage?: string): { title: string; hint?: string } {
  if (overrideMessage) return { title: overrideMessage };
  if (!problem) return { title: exactMessageTranslations[error.message] ?? error.message };

  if (problem.code === "commit_unknown") {
    return {
      title: "提交结果未知",
      hint: "未收到可核实的持久保存回执。请先刷新核实当前列表或对象状态；创建类操作切勿盲目重复提交。",
    };
  }
  if (problem.code === "edit_baseline") {
    return {
      title: "编辑基线不匹配或已失效",
      hint: "该对象可能已被其他操作修改或服务曾重启，本次修改未保存。请重新读取最新配置后再提交。",
    };
  }
  if (problem.code === "incompatible_database") {
    return {
      title: "当前数据库结构与程序版本不兼容",
      hint: "程序已保留原数据库未做改动。开发环境下请另选空数据库并执行 admin init 初始化。",
    };
  }

  const parsed = parseConflictDetails(problem.details);
  if (problem.code === "catalog_fetch_failed" && parsed?.kind && catalogFailureLabels[parsed.kind]) {
    return { title: catalogFailureLabels[parsed.kind](parsed.upstream_status) };
  }
  if (problem.code === "invalid_input" && parsed?.reason === "env_locked") {
    return {
      title: parsed.env
        ? `该项已由环境变量 ${parsed.env} 锁定，不可在线修改。`
        : inputReasonLabels.env_locked,
    };
  }
  if (problem.code === "invalid_input" && parsed?.reason && inputReasonLabels[parsed.reason]) {
    return { title: inputReasonLabels[parsed.reason] };
  }
  const hasRefs = hasConflictRefs(parsed);
  if (problem.code === "conflict" && hasRefs) {
    return {
      title: "无法删除：当前对象仍被其他配置引用",
      hint: "请先点击下方关联对象前往解除绑定或改绑后，再回来执行删除：",
    };
  }
  if (problem.line) {
    return {
      title: "Starlark 策略源码校验未通过（本次未保存）",
      hint: problem.message,
    };
  }

  const mapped = translateErrorMessage(problem.message);
  if (mapped && mapped !== problem.message) return { title: mapped };
  if (/(policy|proxy).*in use|referenced by|still referenced/i.test(problem.message)) {
    return { title: "无法删除：当前对象仍被其他配置引用。" };
  }
  if (/request_name.*taken|already exists|already used/i.test(problem.message)) {
    return { title: "名称或标识已被现有对象占用，请更换后重试。" };
  }
  if (problem.code === "authentication_required") {
    return { title: "用户名或密码不正确，或当前登录会话已过期。" };
  }
  if (problem.code === "forbidden") {
    return { title: "当前请求未被授权（请检查同源访问地址或登录状态）。" };
  }
  if (problem.code === "not_found") {
    return { title: "目标对象不存在或已被移除。" };
  }
  return { title: problem.message || error.message };
}

export function ConflictReferenceLinks({ details, onNavigate }: { details: ConflictDetails; onNavigate?: () => void }) {
  const groups: { category: RefCategory; label: string; ids?: string[] }[] = [
    { category: "gateway-keys", label: "网关 Key：", ids: details.gateway_key_ids },
    { category: "request-profiles", label: "请求配置：", ids: details.request_profile_ids },
    { category: "upstreams", label: "上游接入：", ids: details.upstream_ids },
    { category: "credentials", label: "上游凭据：", ids: details.credential_ids },
  ];
  const active = groups.filter((group) => !!group.ids?.length);
  if (!active.length) return null;
  return <div className="mt-2.5 flex flex-wrap gap-2">
    {active.flatMap((group) => (group.ids ?? []).map((id) =>
      <ResourceReference key={group.category + "-" + id} category={group.category} id={id} prefix={group.label} chip onClick={onNavigate} />
    ))}
  </div>;
}

export function ErrorNotice({ error, reload, message, showDetails = true, onDismiss }: {
  error: Error; reload?: () => void; message?: string; showDetails?: boolean; onDismiss?: () => void;
}) {
  const problem = error instanceof APIError ? error.problem : undefined;
  const unknown = problem?.code === "commit_unknown";
  const parsed = parseConflictDetails(problem?.details);
  const hasStructuredRefs = hasConflictRefs(parsed);
  const hasKnownReason = !!(
    (parsed?.reason && inputReasonLabels[parsed.reason]) ||
    (parsed?.kind && catalogFailureLabels[parsed.kind])
  );
  const { title, hint } = translateProblem(error, problem, message);

  return <div role="alert" className={"notice " + (unknown || hasStructuredRefs ? "notice-warn" : "notice-error")}>
    {unknown || hasStructuredRefs ? <CircleAlert size={17} /> : <AlertCircle size={17} />}
    <div>
      <strong>{title}</strong>
      {hint && <p>{hint}</p>}
      {problem?.field && <p className="text-xs">定位字段：<code>{problem.field}</code></p>}
      {problem?.line && <p className="mono-num text-xs font-medium">源码位置：第 {problem.line} 行，第 {problem.column ?? 1} 列</p>}
      {parsed && hasStructuredRefs && <ConflictReferenceLinks details={parsed} />}
      {showDetails && problem?.details != null && !hasStructuredRefs && !hasKnownReason && (
        <pre className="json-view mt-2">{JSON.stringify(problem.details, null, 2)}</pre>
      )}
      {reload && <Button className="mt-2.5" variant="outline" onClick={reload}>
        <RefreshCw size={13} />{unknown ? "核实当前状态" : "重新读取最新状态"}
      </Button>}
    </div>
    {onDismiss && <button type="button" className="notice-close" aria-label="关闭提示" onClick={onDismiss}><X size={14} /></button>}
  </div>;
}

export function UnsavedChangesGuard({ dirty }: { dirty: boolean }) {
  const blocker = useBlocker({
    shouldBlockFn: ({ current, next }) => dirty && current.pathname !== next.pathname,
    withResolver: true,
    enableBeforeUnload: dirty,
  });

  if (blocker.status !== "blocked") return null;
  return <AlertDialog.Root open onOpenChange={(open) => { if (!open) blocker.reset(); }}>
    <AlertDialog.Portal>
      <AlertDialog.Overlay className="dialog-overlay" />
      <AlertDialog.Content className="dialog-content">
        <AlertDialog.Title className="text-base font-semibold">放弃未保存的修改？</AlertDialog.Title>
        <AlertDialog.Description className="mt-2 text-[13px] leading-relaxed text-muted-foreground">
          当前页面仍有尚未保存的配置草稿。如果现在离开此页面，未保存的修改将会丢失。
        </AlertDialog.Description>
        <div className="dialog-actions">
          <AlertDialog.Cancel asChild><Button variant="outline" onClick={() => blocker.reset()}>继续编辑</Button></AlertDialog.Cancel>
          <AlertDialog.Action asChild><Button variant="danger" onClick={() => blocker.proceed()}>放弃修改并离开</Button></AlertDialog.Action>
        </div>
      </AlertDialog.Content>
    </AlertDialog.Portal>
  </AlertDialog.Root>;
}

export function BrandMark({
  size = 32,
  busy = false,
  relayKey = 0,
}: {
  size?: number;
  busy?: boolean;
  relayKey?: number;
}) {
  const [relaying, setRelaying] = useState(false);
  const seenKey = useRef(relayKey);

  useEffect(() => {
    if (busy) setRelaying(false);
  }, [busy]);

  useEffect(() => {
    if (relayKey === seenKey.current) return;
    seenKey.current = relayKey;
    if (busy) return;
    setRelaying(false);
    const frame = requestAnimationFrame(() => setRelaying(true));
    const timer = window.setTimeout(() => setRelaying(false), 780);
    return () => {
      cancelAnimationFrame(frame);
      window.clearTimeout(timer);
    };
  }, [relayKey, busy]);

  const motion = busy ? "busy" : relaying ? "relay" : undefined;
  return <span className="brand-mark" data-motion={motion} style={size === 32 ? undefined : { width: size, height: size }} aria-hidden>
    <svg viewBox="0 0 32 32" width={size} height={size} focusable="false">
      <g className="brand-portal-ring" fill="none" strokeWidth="2.1" strokeLinecap="round">
        <path d="M8.1 18.9 A8.4 8.4 0 0 1 18.9 8.1" />
        <path d="M13.1 23.9 A8.4 8.4 0 0 0 23.9 13.1" />
      </g>
      <path className="brand-portal-leaf" d="M7.2 24.8 C9.4 16.0 16.0 9.4 24.8 7.2 C22.6 16.0 16.0 22.6 7.2 24.8 Z" />
    </svg>
  </span>;
}

export function Loading() {
  return <div role="status" className="empty"><RefreshCw className="animate-spin" size={16} />正在读取…</div>;
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="empty">{children}</div>;
}

export function RefreshButton({ busy, onClick, label = "刷新" }: { busy: boolean; onClick: () => void; label?: string }) {
  return <Button variant="outline" disabled={busy} onClick={onClick}><RefreshCw size={14} className={busy ? "animate-spin" : ""} />{label}</Button>;
}

export function Confirm({ label, title, description, onConfirm, dangerous = true, disabled }: {
  label: ReactNode;
  title: string;
  description: string;
  onConfirm: () => void;
  dangerous?: boolean;
  disabled?: boolean;
}) {
  return <AlertDialog.Root>
    <AlertDialog.Trigger asChild><Button variant={dangerous ? "danger" : "outline"} disabled={disabled}>{label}</Button></AlertDialog.Trigger>
    <AlertDialog.Portal>
      <AlertDialog.Overlay className="dialog-overlay" />
      <AlertDialog.Content className="dialog-content">
        <AlertDialog.Title className="text-base font-semibold">{title}</AlertDialog.Title>
        <AlertDialog.Description className="mt-2 text-[13px] leading-relaxed text-muted-foreground">{description}</AlertDialog.Description>
        <div className="dialog-actions">
          <AlertDialog.Cancel asChild><Button variant="outline">取消</Button></AlertDialog.Cancel>
          <AlertDialog.Action asChild><Button variant={dangerous ? "danger" : "default"} onClick={onConfirm}>确认</Button></AlertDialog.Action>
        </div>
      </AlertDialog.Content>
    </AlertDialog.Portal>
  </AlertDialog.Root>;
}

export function DateTime({ value }: { value: string }) {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return <>{value}</>;
  return <time dateTime={value} className="mono-num inline-flex items-center gap-1.5"><Clock3 size={13} />{date.toLocaleString("zh-CN", { hour12: false })}</time>;
}
