import * as AlertDialog from "@radix-ui/react-alert-dialog";
import { Link } from "@tanstack/react-router";
import { ArrowUpRight, CircleAlert, RefreshCw, Save } from "lucide-react";
import { useState, type ReactNode } from "react";
import { APIError, type MutationResult } from "./api";
import { InlineSecretField, SecretInput, type InlineSecretFieldProps, type SecretInputProps } from "./secret-field";
import { toast, ToastViewport, type ToastAction, type ToastInput, type ToastTone } from "./toast";
import {
  Button, ConflictReferenceLinks, Confirm, applicationLabels,
  hasConflictRefs, parseConflictDetails, translateProblem,
} from "./ui";

export {
  InlineSecretField, SecretInput, toast, ToastViewport,
  type InlineSecretFieldProps, type SecretInputProps, type ToastAction, type ToastInput, type ToastTone,
};

export type BlockingProblemKind = "commit_unknown" | "edit_baseline" | "conflict_refs";

export function classifyBlockingProblem(error?: Error): BlockingProblemKind | null {
  if (!(error instanceof APIError)) return null;
  if (error.problem.code === "commit_unknown") return "commit_unknown";
  if (error.problem.code === "edit_baseline") return "edit_baseline";
  if (error.problem.code === "conflict" && hasConflictRefs(parseConflictDetails(error.problem.details))) {
    return "conflict_refs";
  }
  return null;
}

export function useProblemModal(error?: Error) {
  const kind = classifyBlockingProblem(error);
  const [dismissedFor, setDismissedFor] = useState<Error>();
  const open = !!kind && error !== dismissedFor;
  return {
    kind,
    open,
    dismiss: () => setDismissedFor(error),
  };
}

export function notifyMutation(
  result: MutationResult,
  options?: { title?: string; dedupeKey?: string },
) {
  const job = result.result;
  const app = job?.application;
  const appLabel = app ? applicationLabels[app] || undefined : undefined;

  if (result.restriction) {
    const { enabled, installed, abort_issued, local_stop_confirmed } = result.restriction;
    const lines: string[] = [
      installed
        ? enabled ? "已允许接收新请求" : "已停止接收新请求"
        : "启用状态待确认",
    ];
    if (abort_issued !== undefined) {
      lines.push(abort_issued ? "已向进行中的请求发送中止指令" : "进行中的请求不受影响");
    }
    if (local_stop_confirmed !== undefined) {
      lines.push(local_stop_confirmed ? "已确认停止" : "停止状态待确认");
    }

    const simpleEnable = enabled && installed && abort_issued === undefined && (app === "applied" || app === "not_applicable" || !app);
    const titleBase = options?.title ?? (enabled ? "已启用" : abort_issued ? "已停用并强中止" : "已停用");
    const title = appLabel ? `${titleBase} · ${appLabel}` : titleBase;
    if (simpleEnable) {
      toast.success(title, { dedupeKey: options?.dedupeKey });
      return;
    }
    const tone: ToastTone = app === "failed"
      ? "danger"
      : (!installed || app === "pending" || (abort_issued && local_stop_confirmed === false))
        ? "warn"
        : "good";
    toast.show({
      tone,
      title,
      duration: Number.POSITIVE_INFINITY,
      dedupeKey: options?.dedupeKey,
      description: lines.join("；"),
    });
    return;
  }

  if (app === "pending" || app === "failed") {
    const titleBase = options?.title ?? (job?.persistence === "saved" ? "已保存" : "操作已完成");
    toast.show({
      tone: app === "failed" ? "danger" : "warn",
      title: `${titleBase} · ${appLabel}`,
      duration: Number.POSITIVE_INFINITY,
      dedupeKey: options?.dedupeKey,
      description: app === "pending"
        ? "配置已保存，正在生效中，可在「运行概览」查看进度。"
        : "配置已保存，但生效失败，请前往「运行概览」查看原因。",
      action: {
        label: "前往运行概览",
        onClick: () => {
          window.location.assign("/admin/publication");
        },
      },
    });
    return;
  }

  const defaultTitle = job?.persistence === "saved"
    ? (appLabel ? `已保存 · ${appLabel}` : "已保存")
    : (appLabel ? `操作已完成 · ${appLabel}` : "操作已完成");
  const title = options?.title ? (appLabel ? `${options.title} · ${appLabel}` : options.title) : defaultTitle;
  toast.success(title, { dedupeKey: options?.dedupeKey });
}

export function notifyError(
  error: Error,
  options?: { title?: string; message?: string; action?: ToastAction; dedupeKey?: string },
) {
  const problem = error instanceof APIError ? error.problem : undefined;
  const translated = translateProblem(error, problem, options?.message);
  const unknown = problem?.code === "commit_unknown";
  toast.show({
    tone: unknown ? "warn" : "danger",
    title: options?.title ?? translated.title,
    description: options?.title
      ? [translated.title, translated.hint].filter(Boolean).join(" ")
      : translated.hint,
    duration: Number.POSITIVE_INFINITY,
    action: options?.action,
    dedupeKey: options?.dedupeKey,
  });
}

export function ProblemModal({
  error,
  open,
  onDismiss,
  onReload,
  onReloadKeepDraft,
  onReloadDiscardDraft,
  verifyHref,
  verifyLabel,
  titleOverride,
  descriptionOverride,
  extraAction,
}: {
  error?: Error;
  open: boolean;
  onDismiss: () => void;
  onReload?: () => void;
  onReloadKeepDraft?: () => void;
  onReloadDiscardDraft?: () => void;
  verifyHref?: { category: string };
  verifyLabel?: string;
  titleOverride?: string;
  descriptionOverride?: string;
  extraAction?: ReactNode;
}) {
  const kind = classifyBlockingProblem(error);
  if (!open || !kind || !(error instanceof APIError)) return null;

  const parsed = parseConflictDetails(error.problem.details);

  const hasDraftChoice = Boolean(onReloadKeepDraft || onReloadDiscardDraft);
  let title = titleOverride ?? "";
  let description = descriptionOverride ?? "";
  if (kind === "commit_unknown") {
    title ||= "无法确认是否保存成功";
    description ||= "与服务端连接中断，未收到保存结果。请先刷新核实当前状态，切勿直接重复提交。";
  } else if (kind === "edit_baseline") {
    title ||= "内容已被更新，本次未保存";
    description ||= hasDraftChoice
      ? "该配置已被其他操作修改或服务曾重启。请选择如何处理当前修改："
      : "该配置已被其他操作修改或服务曾重启，请刷新获取最新内容后再操作。";
  } else {
    title ||= "无法删除：仍有其他配置正在引用";
    description ||= "请先前往下方关联项解除绑定或替换，再回来删除：";
  }

  return (
    <AlertDialog.Root open onOpenChange={(next) => { if (!next && kind !== "commit_unknown") onDismiss(); }}>
      <AlertDialog.Portal>
        <AlertDialog.Overlay className="dialog-overlay" />
        <AlertDialog.Content
          className={"dialog-content" + (kind === "conflict_refs" ? " dialog-wide" : "")}
          onEscapeKeyDown={(event) => {
            if (kind === "commit_unknown") event.preventDefault();
          }}
        >
          <div className="flex items-start gap-3">
            <span className="dialog-tone-icon" data-tone="warn" aria-hidden>
              <CircleAlert size={18} />
            </span>
            <div className="min-w-0 flex-1">
              <AlertDialog.Title className="text-base font-semibold text-foreground">{title}</AlertDialog.Title>
              <AlertDialog.Description className="mt-1.5 text-[13px] leading-relaxed text-muted-foreground">
                {description}
              </AlertDialog.Description>
            </div>
          </div>

          {kind === "conflict_refs" && parsed && (
            <div className="mt-3 max-h-60 overflow-y-auto rounded-[8px] border border-border bg-muted/40 p-3">
              <ConflictReferenceLinks details={parsed} onNavigate={onDismiss} />
            </div>
          )}

          <div className="dialog-actions flex-wrap">
            {kind === "commit_unknown" && (
              <>
                <Button variant="outline" onClick={onDismiss}>留在本页</Button>
                {extraAction}
                {verifyHref && (
                  <Link
                    className="button button-default"
                    to="/$category"
                    params={{ category: verifyHref.category }}
                    onClick={onDismiss}
                  >
                    {verifyLabel ?? "前往列表核实"} <ArrowUpRight size={14} />
                  </Link>
                )}
                {onReload && (
                  <Button variant="default" onClick={() => { onDismiss(); onReload(); }}>
                    <RefreshCw size={14} />{verifyLabel ?? "刷新核实"}
                  </Button>
                )}
              </>
            )}

            {kind === "edit_baseline" && (
              <>
                <Button variant="quiet" onClick={onDismiss}>留在本页</Button>
                {onReloadKeepDraft && (
                  <Button variant="outline" onClick={() => { onDismiss(); onReloadKeepDraft(); }}>
                    <RefreshCw size={14} />刷新并保留草稿
                  </Button>
                )}
                {onReloadDiscardDraft ? (
                  <Button variant="danger" onClick={() => { onDismiss(); onReloadDiscardDraft(); }}>
                    放弃修改并刷新
                  </Button>
                ) : onReload ? (
                  <Button variant="default" onClick={() => { onDismiss(); onReload(); }}>
                    <RefreshCw size={14} />刷新最新内容
                  </Button>
                ) : null}
              </>
            )}

            {kind === "conflict_refs" && (
              <Button variant="default" onClick={onDismiss}>知道了</Button>
            )}
          </div>
        </AlertDialog.Content>
      </AlertDialog.Portal>
    </AlertDialog.Root>
  );
}

export function FloatingSaveBar({
  visible,
  busy,
  blocked,
  disabled,
  formId,
  statusText,
  onReset,
  resetDisabled,
  extraActions,
  submitLabel = "保存修改",
  onSave,
}: {
  visible: boolean;
  busy: boolean;
  blocked?: boolean;
  disabled?: boolean;
  formId?: string;
  statusText?: string;
  onReset?: () => void;
  resetDisabled?: boolean;
  extraActions?: ReactNode;
  submitLabel?: string;
  onSave?: () => void;
}) {
  if (!visible) return null;
  const label = busy
    ? "正在保存修改…"
    : blocked
      ? "提交已暂停，请先核实当前状态"
      : (statusText ?? "有未保存的修改");

  return (
    <div role="region" aria-label="未保存修改操作栏" className="floating-savebar">
      <div className="floating-savebar-status">
        <span className="floating-savebar-dot" data-state={blocked ? "warn" : busy ? "busy" : "dirty"} aria-hidden />
        <span>{label}</span>
      </div>
      <div className="floating-savebar-actions">
        {onReset && (
          <Confirm
            label="还原"
            title="还原未保存的修改"
            description="将放弃当前表单中的未保存修改，恢复到上次已保存的内容。"
            confirmLabel="确认还原"
            dangerous={false}
            disabled={busy || resetDisabled}
            onConfirm={onReset}
          />
        )}
        {extraActions}
        {formId ? (
          <Button type="submit" form={formId} disabled={disabled || busy || blocked}>
            <Save size={14} />{busy ? "正在保存…" : submitLabel}
          </Button>
        ) : (
          <Button type="button" onClick={onSave} disabled={disabled || busy || blocked}>
            <Save size={14} />{busy ? "正在保存…" : submitLabel}
          </Button>
        )}
      </div>
    </div>
  );
}
