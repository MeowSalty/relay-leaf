import * as AlertDialog from "@radix-ui/react-alert-dialog";
import { AlertCircle, ArrowLeft, Check, ChevronRight, CircleAlert, Clock3, RefreshCw } from "lucide-react";
import { useEffect, useState, type ComponentPropsWithRef, type ReactNode } from "react";
import { APIError, type Application, type MutationResult } from "./api";

export function Button({ variant = "default", className = "", type = "button", ...props }: ComponentPropsWithRef<"button"> & {
  variant?: "default" | "outline" | "quiet" | "danger";
}) {
  return <button type={type} className={"button button-" + variant + " " + className} {...props} />;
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
      <div className="credential-index-heading"><h2>上游凭据</h2>{actions}</div>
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
  title: string;
  description?: ReactNode;
  actions?: ReactNode;
  parent?: ReactNode;
}) {
  return <header className="page-heading">
    {parent && <div className="breadcrumb"><ArrowLeft size={14} /> {parent} <ChevronRight size={14} /></div>}
    <div className="heading-row">
      <div><h1>{title}</h1>{description && <p>{description}</p>}</div>
      {actions && <div className="heading-actions">{actions}</div>}
    </div>
  </header>;
}

export function Panel({ title, description, children, className = "" }: {
  title?: string;
  description?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  return <section className={"surface " + className}>
    {title && <div className="surface-heading"><h2>{title}</h2>{description && <p>{description}</p>}</div>}
    {children}
  </section>;
}

export function Field({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) {
  return <label className="field"><span>{label}</span>{children}{hint && <small>{hint}</small>}</label>;
}

export function Checkbox({ label, checked, onChange }: { label: string; checked: boolean; onChange: (checked: boolean) => void }) {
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

export function Badge({ children, tone = "neutral" }: { children: ReactNode; tone?: "neutral" | "good" | "warn" | "danger" }) {
  return <span className={"badge badge-" + tone}><span aria-hidden className="badge-dot" />{children}</span>;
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

export function MutationNotice({ data }: { data?: MutationResult }) {
  if (!data) return null;
  const job = data.result;
  return <div role="status" className="notice notice-ok">
    <Check size={17} />
    <div>
      <strong>{job?.persistence === "saved" ? "已保存" : "操作已确认"}</strong>
      {job && <> <ApplicationBadge application={job.application} /></>}
      {data.id && <div className="mt-2">编号 <code>{data.id}</code></div>}
      {data.gateway_key_id && <div className="mt-2">上游 #{data.upstream_id} · 凭据 #{data.credential_id} · 请求配置 #{data.request_profile_id} · 网关 Key #{data.gateway_key_id}</div>}
      {data.restriction && <ul className="mt-2 grid gap-1">
        <li>{data.restriction.installed
          ? data.restriction.enabled ? "当前已允许按配置发起调用" : "当前已禁止开始新的调用"
          : "当前使用限制待核实"}</li>
        {data.restriction.abort_issued !== undefined && <li>{data.restriction.abort_issued ? "已发出中止指令" : "未发出中止指令"}</li>}
        {data.restriction.local_stop_confirmed !== undefined && <li>{data.restriction.local_stop_confirmed ? "本地停止已核实" : "本地停止待核实"}</li>}
      </ul>}
      {data.material !== undefined && <SecretValue value={data.material} />}
    </div>
  </div>;
}

export function SecretValue({ value }: { value: string }) {
  const [copyStatus, setCopyStatus] = useState("复制");
  return <div className="secret-value">
    <input aria-label="秘密材料" type="text" readOnly value={value} autoComplete="off" spellCheck={false} />
    {navigator.clipboard && <Button variant="outline" onClick={async () => {
      try {
        await navigator.clipboard.writeText(value);
        setCopyStatus("已复制");
      } catch {
        setCopyStatus("请手动复制");
      }
    }}>{copyStatus}</Button>}
  </div>;
}

export function ErrorNotice({ error, reload, message, showDetails = true }: {
  error: Error; reload?: () => void; message?: string; showDetails?: boolean;
}) {
  const problem = error instanceof APIError ? error.problem : undefined;
  const unknown = problem?.code === "commit_unknown";
  const stale = problem?.code === "edit_baseline";
  return <div role="alert" className={"notice " + (unknown ? "notice-warn" : "notice-error")}>
    {unknown ? <CircleAlert size={18} /> : <AlertCircle size={18} />}
    <div>
      <strong>{unknown ? "提交结果未知" : stale ? "编辑基线不匹配或已失效" : (message ?? error.message)}</strong>
      {(unknown || stale) && <p>{unknown ? "先查看当前状态核实本次操作。创建操作需要人工确认后重试。" : "本次未保存。请重新获取当前内容后再提交。"}</p>}
      {problem?.field && <p>字段 <code>{problem.field}</code></p>}
      {problem?.line && <p>第 {problem.line} 行，第 {problem.column ?? 1} 列</p>}
      {showDetails && problem?.details != null && <pre className="json-view mt-2">{JSON.stringify(problem.details, null, 2)}</pre>}
      {reload && <Button className="mt-3" variant="outline" onClick={reload}><RefreshCw size={14} />{unknown ? "核实当前状态" : "重新读取"}</Button>}
    </div>
  </div>;
}

export function Loading() {
  return <div role="status" className="empty"><RefreshCw className="animate-spin" size={18} />正在读取</div>;
}

export function Empty({ children }: { children: ReactNode }) {
  return <div className="empty">{children}</div>;
}

export function RefreshButton({ busy, onClick }: { busy: boolean; onClick: () => void }) {
  return <Button variant="outline" disabled={busy} onClick={onClick}><RefreshCw size={15} className={busy ? "animate-spin" : ""} />刷新</Button>;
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
        <AlertDialog.Title className="text-lg font-semibold">{title}</AlertDialog.Title>
        <AlertDialog.Description className="mt-2 text-sm text-muted-foreground">{description}</AlertDialog.Description>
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
  return <time dateTime={value} className="inline-flex items-center gap-1.5"><Clock3 size={13} />{date.toLocaleString("zh-CN", { hour12: false })}</time>;
}
