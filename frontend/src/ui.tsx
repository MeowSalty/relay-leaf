import * as AlertDialog from "@radix-ui/react-alert-dialog";
import { useQuery } from "@tanstack/react-query";
import { Link, useBlocker } from "@tanstack/react-router";
import {
  AlertCircle, ArrowLeft, ArrowUpRight, Check, CircleAlert, CircleHelp, Clock3, Copy, Plus, RefreshCw, RotateCcw, X,
} from "lucide-react";
import { useEffect, useRef, useState, type ComponentPropsWithRef, type ReactNode } from "react";
import {
  APIError, resourceListQuery,
  type Application, type MutationResult, type Problem, type ProblemDetails, type ResourceCategory,
} from "./api";
import { toast } from "./toast";

export function Button({
  variant = "default",
  size = "default",
  className = "",
  type = "button",
  ...props
}: ComponentPropsWithRef<"button"> & {
  variant?: "default" | "outline" | "quiet" | "quiet-danger" | "danger";
  size?: "default" | "sm" | "xs";
}) {
  const sizeClass = size === "default" ? "" : " button-" + size;
  return <button type={type} className={"button button-" + variant + sizeClass + (className ? " " + className : "")} {...props} />;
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
    {parent && <div className="breadcrumb"><ArrowLeft size={13} /> {parent}</div>}
    <div className="heading-row">
      <div><h1>{title}</h1>{description && <p>{description}</p>}</div>
      {actions && <div className="heading-actions">{actions}</div>}
    </div>
  </header>;
}

export function HelpTip({ text, label = "查看说明" }: { text: string; label?: string }) {
  return (
    <span
      className="help-tip"
      role="img"
      tabIndex={0}
      aria-label={`${label}：${text}`}
      title={text}
    >
      <CircleHelp size={13} aria-hidden />
    </span>
  );
}

export function Panel({ title, description, actions, children, className = "" }: {
  title?: ReactNode;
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

export function Field({ label, labelExtra, hint, error, children }: {
  label: ReactNode; labelExtra?: ReactNode; hint?: ReactNode; error?: ReactNode; children: ReactNode;
}) {
  return <label className="field">
    {labelExtra ? (
      <span className="flex flex-wrap items-center justify-between gap-2">
        <span>{label}</span>
        {labelExtra}
      </span>
    ) : <span>{label}</span>}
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

export function Badge({ children, tone = "neutral", dot = false, size = "default", className = "", title }: {
  children: ReactNode;
  tone?: "neutral" | "good" | "warn" | "danger";
  dot?: boolean;
  size?: "default" | "sm";
  className?: string;
  title?: string;
}) {
  const sizeClass = size === "sm" ? " badge-sm" : "";
  return <span className={"badge badge-" + tone + sizeClass + (className ? " " + className : "")} title={title}>
    {dot && <span aria-hidden className="badge-dot" />}{children}
  </span>;
}

export function IdPill({ id }: { id: string }) {
  return <span className="id-pill">#{id}</span>;
}

export function ResourceReference({ category, id, prefix, fallbackName, chip = false, onClick }: {
  category: ResourceCategory; id: string; prefix?: string; fallbackName?: string; chip?: boolean; onClick?: () => void;
}) {
  const query = useQuery(resourceListQuery(category));
  const match = query.data?.find((entry) => entry.id === id);
  const requestName = match && "request_name" in match ? match.request_name : undefined;
  const url = match && "url" in match ? match.url : undefined;
  const name = match?.display_name?.trim() || requestName?.trim() || url?.trim() || fallbackName?.trim();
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
  not_applicable: "",
};

export function ApplicationBadge({ application }: { application: Application }) {
  const label = applicationLabels[application];
  if (!label) return null;
  const tone = application === "applied" ? "good" : application === "pending" ? "warn" : application === "failed" ? "danger" : "neutral";
  return <Badge tone={tone}>{label}</Badge>;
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
          ? data.restriction.enabled ? "已允许接收新请求" : "已停止接收新请求"
          : "启用状态待确认"}</li>
        {data.restriction.abort_issued !== undefined && <li>{data.restriction.abort_issued ? "已向进行中的请求发送中止指令" : "进行中的请求不受影响"}</li>}
        {data.restriction.local_stop_confirmed !== undefined && <li>{data.restriction.local_stop_confirmed ? "已确认停止" : "停止状态待确认"}</li>}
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

export function SecretValue({ value, label = "密钥", copiedMessage = "已复制到剪贴板", buttonVariant = "outline", copyLabel = "复制" }: {
  value: string;
  label?: string;
  copiedMessage?: string;
  buttonVariant?: "default" | "outline" | "quiet" | "danger";
  copyLabel?: string;
}) {
  const [copyStatus, setCopyStatus] = useState<"idle" | "copied" | "failed">("idle");
  const timerRef = useRef<number | undefined>(undefined);
  useEffect(() => () => { if (timerRef.current !== undefined) window.clearTimeout(timerRef.current); }, []);
  return <div className="secret-value">
    <input aria-label={label} type="text" readOnly value={value} autoComplete="off" spellCheck={false} />
    {navigator.clipboard && <Button variant={buttonVariant} onClick={async () => {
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
      {copyStatus === "copied" ? "已复制" : copyStatus === "failed" ? "请手动复制" : copyLabel}
    </Button>}
  </div>;
}

export type ConflictDetails = ProblemDetails;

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
  invalid_native_interface: "所选接口类型无效",
  invalid_base_url: "Base URL 格式无效，请填写 http:// 或 https:// 开头、不含参数和账号密码的地址",
  invalid_catalog_path: "模型目录路径格式无效",
  invalid_proxy_id: "所选出站代理编号格式无效",
  proxy_not_found: "所选出站代理不存在或已被删除，请重新选择",
  invalid_authentication: "接口认证（或所属上游默认认证）配置不完整或格式无效",
  invalid_material: "API 密钥为空、含非法字符，或包含空格与 Bearer 认证不兼容",
  missing_connection: "该接口尚未在上游接入中配置连接地址",
  missing_authentication: "该接口缺少有效认证，请确认凭据已绑定此接口并配置认证方式",
  upstream_disabled: "所属上游已停用，无法获取在线模型目录",
  credential_disabled: "当前凭据已停用，无法获取在线模型目录",
  missing_catalog_filter: "请先选择模型目录范围，再开启自动更新或保存目录",
  env_locked: "该项已由启动环境变量锁定，不可在线修改",
};

const catalogFailureLabels: Record<NonNullable<ProblemDetails["kind"]>, (status?: number) => string> = {
  upstream_http_status: (status) => "上游模型目录接口返回异常" + (status ? "（HTTP " + status + "）" : "") + "，请核对 Base URL、目录路径与 API 密钥",
  upstream_unreachable: () => "无法连接到上游模型目录地址，请检查网络、出站代理与端口",
  timeout: () => "获取上游模型目录超时，请稍后重试",
  invalid_response: () => "上游返回的模型目录格式无法识别，或内容不完整",
  response_too_large: () => "上游返回的模型目录体积或条数超出上限",
  canceled: () => "模型目录获取已取消，可重新尝试",
};

const exactMessageTranslations: Record<string, string> = {
  "administrator authentication is not valid": "用户名或密码不正确，或当前登录已过期",
  "administrator account does not exist": "指定的管理账号不存在",
  "administrator username is already registered": "该用户名已被使用，请更换其他名称",
  "at least one administrator account must remain enabled": "系统至少需要保留一个启用状态的管理账号",
  "invalid administrator account input": "用户名或密码格式不符合要求（用户名限 1–128 字符，不含首尾空格或特殊控制符）",
  "request origin is not permitted": "请求来源不受信任，请通过正确的管理台地址访问",
  "database commit outcome is unknown": "连接中断，无法确认是否保存成功",
  "database commit outcome unknown": "连接中断，无法确认是否保存成功",
  "current result cannot be verified": "暂时无法核实当前状态，请稍后重试",
  "request profile is referenced by gateway keys": "无法删除此请求配置：仍有网关 Key 正在使用",
  "target label is already used in the selected dimensions": "目标标签在所选范围内已被使用，标签改名不支持直接合并已有标签",
  "model catalog source changed during refresh": "模型目录内容在浏览期间已更新，请重新读取",
  "invalid JSON request": "提交的数据格式无效，请检查后重试",
  "invalid management input": "部分配置项格式有误，请检查表单提示",
  "invalid upstream configuration": "上游配置有误，请检查地址、认证、代理与端点路径",
  "invalid upstream credential configuration": "凭据配置有误，请检查认证方式、API 密钥与模型范围",
  "invalid request profile configuration": "请求配置有误，请检查准入条件、权重、重试状态码或超时设置",
  "invalid request profile configuration: too many retry rules": "按错误分流规则最多配置 16 条",
  "invalid request profile configuration: retry rule must match at least one status or transport error": "每条分流规则至少需选择一项 HTTP 状态码或网络传输错误",
  "invalid request profile configuration: invalid retry rule status": "分流规则中的 HTTP 状态码无效（仅支持 400–599）",
  "invalid request profile configuration: invalid retry rule transport error category": "分流规则中的传输错误类型无效",
  "invalid request profile configuration: invalid retry rule mode": "分流规则的调度模式无效",
  "invalid request profile configuration: invalid retry rule per-target attempt limit": "单候选尝试次数上限无效（范围 1–32）",
  "invalid request profile configuration: invalid retry rule same-target retry delay": "同上游重试间隔无效（范围 0–30,000 毫秒）",
  "invalid request profile configuration: failover_only retry rule cannot set same-target overrides": "「仅切换其他候选」模式下不能设置同上游重试参数",
  "invalid gateway key": "网关 Key 配置有误，请选择有效的请求配置",
  "invalid target label rename": "标签名称无效：不能为空，且不能包含特殊控制符",
  "invalid security restriction": "启停状态已变化或参数无效，请刷新后重试",
  "invalid policy configuration": "策略配置有误，请检查显示名称与 Starlark 源码",
  "invalid policy configuration: at most 8 policy bindings are allowed": "最多挂接 8 项策略",
  "invalid policy configuration: invalid policy_id": "策略编号格式无效",
  "invalid policy configuration: duplicate policy_id": "同一列表不能重复挂接相同策略",
  "invalid policy configuration: referenced policy does not exist": "引用的策略不存在或已被删除",
  "invalid policy configuration: policy_bindings cannot be null": "策略挂接列表格式无效",
  "invalid outbound proxy configuration": "出站代理配置有误，请检查代理地址与认证信息",
  "invalid proxy configuration": "出站代理配置有误，请检查代理地址与认证信息",
  "invalid outbound proxy url": "代理地址无效：仅支持 http://、https://、socks5://，须含主机名和端口，且不能内嵌账号密码或路径",
  "invalid proxy url": "代理地址无效：仅支持 http://、https://、socks5://，须含主机名和端口，且不能内嵌账号密码或路径",
  "invalid outbound proxy authentication": "代理认证配置有误：HTTP/HTTPS 用户名不能含冒号；SOCKS5 填密码时须同时填用户名（不超过 255 字节）",
  "invalid proxy authentication": "代理认证配置有误：HTTP/HTTPS 用户名不能含冒号；SOCKS5 填密码时须同时填用户名（不超过 255 字节）",
  "invalid proxy_id": "出站代理编号格式无效",
  "referenced outbound proxy does not exist": "所选出站代理不存在或已被删除",
  "referenced proxy does not exist": "所选出站代理不存在或已被删除",
  "outbound proxy does not exist": "该出站代理不存在或已被删除",
  "proxy does not exist": "该出站代理不存在或已被删除",
  "outbound proxy password is not set": "当前出站代理未设置密码",
  "proxy password is not set": "当前出站代理未设置密码",
  "outbound proxy is still referenced": "无法删除此出站代理：仍有上游接入正在使用",
  "proxy is still referenced": "无法删除此出站代理：仍有上游接入正在使用",
  "outbound proxy is referenced by upstreams": "无法删除此出站代理：仍有上游接入正在使用",
  "upstream does not exist": "该上游接入不存在或已被删除",
  "upstream credential does not exist": "该上游凭据不存在或已被删除",
  "request profile does not exist": "该请求配置不存在或已被删除",
  "gateway key does not exist": "该网关 Key 不存在或已被删除",
  "policy does not exist": "该策略不存在或已被删除",
  "policy is still referenced": "无法删除此策略：仍有配置正在挂接使用",
  "model does not exist": "该公开模型不存在或已被删除",
  "public model or rule does not exist": "该公开模型或匹配规则不存在，或已被删除",
  "public model request name is already registered": "该公开请求名已被其他公开模型占用，请更换名称",
  "session capacity exceeded": "当前登录会话数已达上限，请稍后再试",
  "admin token does not exist": "该管理令牌不存在或已被删除",
  "management token does not exist": "该管理令牌不存在或已被删除",
  "invalid admin token input": "管理令牌参数有误，请检查名称、权限范围与有效期",
  "invalid management token input": "管理令牌参数有误，请检查名称、权限范围与有效期",
};

export function translateErrorMessage(message?: string): string {
  if (!message) return "";
  const exact = exactMessageTranslations[message];
  if (exact) return exact;
  if (/proxy_id/i.test(message) && /not exist|not found/i.test(message)) {
    return "所选出站代理不存在或已被删除";
  }
  if (/invalid.*proxy_id/i.test(message)) {
    return "出站代理编号格式无效";
  }
  if (/referenced.*proxy.*(not exist|not found)|outbound proxy.*(not exist|not found)|^proxy.*(not exist|not found)/i.test(message)) {
    return "所选出站代理不存在或已被删除";
  }
  if (/proxy.*(still referenced|in use|referenced by)/i.test(message)) {
    return "无法删除此出站代理：仍有上游接入正在使用";
  }
  if (/socks5.*(user|pass|auth|255)|password.*requires.*username|username.*required.*password/i.test(message)) {
    return "SOCKS5 代理设置密码时须同时填写用户名，且长度均不超过 255 字节";
  }
  if (/username.*colon|username.*:|http.*username/i.test(message)) {
    return "HTTP/HTTPS 代理用户名不能包含冒号（:）";
  }
  if (/proxy.*(url|scheme|userinfo|host|port|path|query|fragment)|userinfo.*not allowed/i.test(message)) {
    return "代理地址无效：仅支持 http://、https://、socks5://，须含主机名和端口，且不能内嵌账号密码或路径";
  }
  if (/proxy.*(username|password|auth)/i.test(message)) {
    return "代理认证配置有误，请检查用户名与密码格式";
  }
  if (/invalid.*(outbound )?proxy/i.test(message)) {
    return "出站代理配置有误，请检查代理地址与认证信息";
  }
  if (/native[_ ]passthrough/i.test(message)) {
    return "未登记模型直通模式无效，请选择关闭、按凭据名单直通或任意模型直通";
  }
  if (/sqlite_compact.*sqlite|vacuum.*sqlite|only supported.*sqlite/i.test(message)) {
    return "整理空间仅适用于 SQLite 数据库";
  }
  if (/vacuum.*in progress|compact.*in progress|already running/i.test(message)) {
    return "已有空间整理任务正在执行，请稍后再试";
  }
  return message;
}

export function translateProblem(error: Error, problem?: Problem, overrideMessage?: string): { title: string; hint?: string } {
  if (overrideMessage) return { title: overrideMessage };
  if (!problem) return { title: exactMessageTranslations[error.message] ?? error.message };

  if (problem.code === "commit_unknown") {
    return {
      title: "无法确认是否保存成功",
      hint: "与服务端连接中断，未收到保存结果。请先刷新核实当前状态，创建类操作切勿直接重复提交。",
    };
  }
  if (problem.code === "edit_baseline") {
    return {
      title: "内容已被更新，本次未保存",
      hint: "该配置可能已被其他操作修改或服务曾重启。请刷新获取最新内容后再保存。",
    };
  }
  if (problem.code === "incompatible_database") {
    return {
      title: "数据库版本与当前程序不兼容",
      hint: "程序未改动现有数据库。请检查部署版本与迁移说明，或在全新空库执行 admin init 初始化。",
    };
  }

  const parsed = parseConflictDetails(problem.details);
  if (problem.code === "catalog_fetch_failed" && parsed?.kind && catalogFailureLabels[parsed.kind]) {
    return { title: catalogFailureLabels[parsed.kind](parsed.upstream_status) };
  }
  if (problem.code === "invalid_input" && parsed?.reason === "env_locked") {
    return {
      title: parsed.env
        ? `该项已由环境变量 ${parsed.env} 锁定，不可在线修改`
        : inputReasonLabels.env_locked,
    };
  }
  if (problem.code === "invalid_input" && parsed?.reason && inputReasonLabels[parsed.reason]) {
    return { title: inputReasonLabels[parsed.reason] };
  }
  const hasRefs = hasConflictRefs(parsed);
  if (problem.code === "conflict" && hasRefs) {
    return {
      title: "无法删除：仍有其他配置正在引用",
      hint: "请先点击下方关联项解除绑定或替换后，再回来删除：",
    };
  }
  if (problem.line) {
    return {
      title: "Starlark 策略校验未通过（本次未保存）",
      hint: problem.message,
    };
  }

  const mapped = translateErrorMessage(problem.message);
  if (mapped && mapped !== problem.message) return { title: mapped };
  if (/(policy|proxy).*in use|referenced by|still referenced/i.test(problem.message)) {
    return { title: "无法删除：仍有其他配置正在引用" };
  }
  if (/request_name.*taken|already exists|already used/i.test(problem.message)) {
    return { title: "该名称已被占用，请更换后重试" };
  }
  if (problem.code === "authentication_required") {
    return { title: problem.message === "登录状态已过期，请重新登录。" ? "登录状态已过期，请重新登录" : "用户名或密码不正确，或当前登录已过期" };
  }
  if (problem.code === "forbidden") {
    return { title: "当前请求无权访问，请检查登录状态或访问地址" };
  }
  if (problem.code === "not_found") {
    return { title: "目标不存在或已被删除" };
  }
  return { title: problem.message || error.message };
}

export function ConflictReferenceLinks({ details, onNavigate }: { details: ConflictDetails; onNavigate?: () => void }) {
  const groups: { category: ResourceCategory; label: string; ids?: string[] }[] = [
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
      {problem?.line && <p className="mono-num text-xs font-medium">源码位置：第 {problem.line} 行，第 {problem.column ?? 1} 列</p>}
      {parsed && hasStructuredRefs && <ConflictReferenceLinks details={parsed} />}
      {(problem?.field || (showDetails && problem?.details != null && !hasStructuredRefs && !hasKnownReason)) && (
        <details className="mt-2 text-xs">
          <summary className="cursor-pointer text-muted-foreground hover:text-foreground">查看技术详情</summary>
          <div className="mt-1.5 grid gap-1.5">
            {problem?.field && <p className="text-xs text-muted-foreground">字段：<code>{problem.field}</code></p>}
            {showDetails && problem?.details != null && !hasStructuredRefs && !hasKnownReason && (
              <pre className="json-view">{JSON.stringify(problem.details, null, 2)}</pre>
            )}
          </div>
        </details>
      )}
      {reload && <Button className="mt-2.5" variant="outline" onClick={reload}>
        <RefreshCw size={13} />{unknown ? "刷新核实" : "重新读取最新内容"}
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

export function Confirm({
  label,
  title,
  description,
  onConfirm,
  dangerous = true,
  triggerVariant,
  triggerSize = "default",
  triggerClassName = "",
  disabled,
  confirmLabel,
  cancelLabel = "取消",
  triggerTitle,
}: {
  label: ReactNode;
  title: string;
  description: ReactNode;
  onConfirm: () => void;
  dangerous?: boolean;
  triggerVariant?: "default" | "outline" | "quiet" | "quiet-danger" | "danger";
  triggerSize?: "default" | "sm" | "xs";
  triggerClassName?: string;
  disabled?: boolean;
  confirmLabel?: string;
  cancelLabel?: string;
  triggerTitle?: string;
}) {
  const resolvedTriggerVariant = triggerVariant ?? (dangerous ? "danger" : "outline");
  return <AlertDialog.Root>
    <AlertDialog.Trigger asChild>
      <Button variant={resolvedTriggerVariant} size={triggerSize} className={triggerClassName} disabled={disabled} title={triggerTitle}>{label}</Button>
    </AlertDialog.Trigger>
    <AlertDialog.Portal>
      <AlertDialog.Overlay className="dialog-overlay" />
      <AlertDialog.Content className="dialog-content">
        <AlertDialog.Title className="text-base font-semibold">{title}</AlertDialog.Title>
        <AlertDialog.Description className="mt-2 text-[13px] leading-relaxed text-muted-foreground">{description}</AlertDialog.Description>
        <div className="dialog-actions">
          <AlertDialog.Cancel asChild><Button variant="outline">{cancelLabel}</Button></AlertDialog.Cancel>
          <AlertDialog.Action asChild>
            <Button variant={dangerous ? "danger" : "default"} onClick={onConfirm}>{confirmLabel ?? (dangerous ? "确认执行" : "确认")}</Button>
          </AlertDialog.Action>
        </div>
      </AlertDialog.Content>
    </AlertDialog.Portal>
  </AlertDialog.Root>;
}

export function DateTime({ value, icon = false }: { value: string; icon?: boolean }) {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return <>{value}</>;
  const text = date.toLocaleString("zh-CN", { hour12: false });
  if (!icon) {
    return <time dateTime={value} className="mono-num">{text}</time>;
  }
  return <time dateTime={value} className="mono-num inline-flex items-center gap-1.5"><Clock3 size={13} />{text}</time>;
}
