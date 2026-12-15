import * as AlertDialog from "@radix-ui/react-alert-dialog";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowUpRight, CircleAlert, Eye, KeyRound, RefreshCw, Save } from "lucide-react";
import { useRef, useState, type ReactNode } from "react";
import { APIError, type MutationResult } from "./api";
import { toast, ToastViewport, type ToastAction, type ToastInput, type ToastTone } from "./toast";
import {
  Button, ConflictReferenceLinks, Confirm, ErrorNotice, SecretValue, applicationLabels,
  hasConflictRefs, parseConflictDetails, translateProblem,
} from "./ui";

export { toast, ToastViewport, type ToastAction, type ToastInput, type ToastTone };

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
  const appLabel = app ? applicationLabels[app] : undefined;

  if (result.restriction) {
    const { enabled, installed, abort_issued, local_stop_confirmed } = result.restriction;
    const lines: string[] = [
      installed
        ? enabled ? "当前已允许按配置发起新调用" : "当前已禁止开始新的调用"
        : "当前使用限制待核实",
    ];
    if (abort_issued !== undefined) {
      lines.push(abort_issued ? "已向在途请求发出中止指令" : "未发出强中止指令（不影响已在途请求）");
    }
    if (local_stop_confirmed !== undefined) {
      lines.push(local_stop_confirmed ? "本进程停止已核实" : "本进程停止待核实");
    }

    const simpleEnable = enabled && installed && abort_issued === undefined && (app === "applied" || app === "not_applicable" || !app);
    const titleBase = options?.title ?? (enabled ? "已启用" : abort_issued ? "已停用并强中止" : "已停用");
    const title = appLabel ? `${titleBase} · ${appLabel}` : titleBase;
    if (simpleEnable) {
      toast.success(title, { description: lines[0], dedupeKey: options?.dedupeKey });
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
      description: <ul className="mt-1 grid gap-0.5 text-xs">{lines.map((line) => <li key={line}>{line}</li>)}</ul>,
    });
    return;
  }

  if (app === "pending" || app === "failed") {
    const titleBase = options?.title ?? (job?.persistence === "saved" ? "已保存" : "操作已确认");
    toast.show({
      tone: app === "failed" ? "danger" : "warn",
      title: `${titleBase} · ${appLabel}`,
      duration: Number.POSITIVE_INFINITY,
      dedupeKey: options?.dedupeKey,
      description: app === "pending"
        ? "配置已持久保存，正在等待运行资源准备；可在「运行与发布」核实进度。"
        : "配置已持久保存，但本进程未能采用为活动配置；请前往「运行与发布」核实原因。",
    });
    return;
  }

  const defaultTitle = job?.persistence === "saved"
    ? (appLabel ? `已保存 · ${appLabel}` : "已保存")
    : (appLabel ? `操作已确认 · ${appLabel}` : "操作已确认");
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

  let title = titleOverride ?? "";
  let description = descriptionOverride ?? "";
  if (kind === "commit_unknown") {
    title ||= "提交结果未知";
    description ||= "未收到可核实的持久保存回执。创建或修改类操作切勿盲目重复提交，请先核实当前列表或对象状态。";
  } else if (kind === "edit_baseline") {
    title ||= "编辑基线已失效";
    description ||= "该对象可能已被其他操作修改或服务曾重启，本次修改未保存。请选择如何处理当前页面内容：";
  } else {
    title ||= "无法删除：当前对象仍被其他配置引用";
    description ||= "请先点击下方关联对象前往解除绑定或改绑，再回来执行删除：";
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
                <Button variant="outline" onClick={onDismiss}>暂留本页查看草稿</Button>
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
                    <RefreshCw size={14} />{verifyLabel ?? "核实当前状态"}
                  </Button>
                )}
              </>
            )}

            {kind === "edit_baseline" && (
              <>
                <Button variant="quiet" onClick={onDismiss}>留在本页</Button>
                {onReloadKeepDraft && (
                  <Button variant="outline" onClick={() => { onDismiss(); onReloadKeepDraft(); }}>
                    <RefreshCw size={14} />读取最新并保留草稿
                  </Button>
                )}
                {onReloadDiscardDraft ? (
                  <Button variant="danger" onClick={() => { onDismiss(); onReloadDiscardDraft(); }}>
                    放弃草稿并加载最新
                  </Button>
                ) : onReload ? (
                  <Button variant="default" onClick={() => { onDismiss(); onReload(); }}>
                    <RefreshCw size={14} />重新读取最新状态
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

export function SecretRevealDialog({
  fetchSecret,
  disabled,
  triggerLabel = "查看密钥原文",
  subjectLabel = "密钥材料",
}: {
  fetchSecret: () => Promise<{ material: string }>;
  disabled?: boolean;
  triggerLabel?: string;
  subjectLabel?: string;
}) {
  const client = useQueryClient();
  const [open, setOpen] = useState(false);
  const [stage, setStage] = useState<"confirm" | "loading" | "revealed" | "error">("confirm");
  const [material, setMaterial] = useState<string>();
  const [error, setError] = useState<Error>();
  const tokenRef = useRef(0);

  function close() {
    tokenRef.current += 1;
    setOpen(false);
    setStage("confirm");
    setMaterial(undefined);
    setError(undefined);
  }

  async function reveal() {
    const token = ++tokenRef.current;
    setStage("loading");
    setError(undefined);
    try {
      const result = await fetchSecret();
      if (tokenRef.current !== token) return;
      setMaterial(result.material);
      setStage("revealed");
    } catch (err) {
      if (tokenRef.current !== token) return;
      const nextErr = err instanceof Error ? err : new Error(String(err));
      setError(nextErr);
      setStage("error");
      if (nextErr instanceof APIError && nextErr.status === 401) {
        await client.invalidateQueries({ queryKey: ["session"] });
      }
    }
  }

  return (
    <>
      <Button
        variant="outline"
        disabled={disabled}
        onClick={() => {
          setStage("confirm");
          setMaterial(undefined);
          setError(undefined);
          setOpen(true);
        }}
      >
        <Eye size={15} />{triggerLabel}
      </Button>
      <AlertDialog.Root open={open} onOpenChange={(next) => { if (!next) close(); }}>
        <AlertDialog.Portal>
          <AlertDialog.Overlay className="dialog-overlay" />
          <AlertDialog.Content className="dialog-content dialog-wide">
            <div className="flex items-start gap-3">
              <span className="dialog-tone-icon" data-tone={stage === "error" ? "danger" : "neutral"} aria-hidden>
                <KeyRound size={17} />
              </span>
              <div className="min-w-0 flex-1">
                <AlertDialog.Title className="text-base font-semibold text-foreground">
                  {stage === "confirm" ? `查看${subjectLabel}`
                    : stage === "loading" ? `正在读取${subjectLabel}`
                    : stage === "error" ? `未能读取${subjectLabel}`
                    : `${subjectLabel}原文`}
                </AlertDialog.Title>
                <AlertDialog.Description className="mt-1.5 text-[13px] leading-relaxed text-muted-foreground">
                  {stage === "confirm"
                    ? `完整${subjectLabel}将临时显示在当前弹窗中，请确认周围环境可安全查看。关闭弹窗后将立即从页面清除。`
                    : stage === "loading"
                    ? `正在向服务端请求当前已保存的${subjectLabel}原文…`
                    : stage === "error"
                    ? "本次读取未能完成，可重试或关闭弹窗。"
                    : `请及时复制妥善保存；关闭此弹窗后，${subjectLabel}将立即从当前页面清除。`}
                </AlertDialog.Description>
              </div>
            </div>

            {stage === "loading" && (
              <div role="status" className="mt-4 flex items-center gap-2 rounded-[8px] border border-border bg-muted/40 px-3.5 py-3 text-xs text-muted-foreground">
                <RefreshCw size={14} className="animate-spin" />正在读取{subjectLabel}…
              </div>
            )}

            {stage === "error" && error && (
              <div className="mt-4">
                <ErrorNotice error={error} />
              </div>
            )}

            {stage === "revealed" && material !== undefined && (
              <div className="mt-3">
                <SecretValue
                  value={material}
                  label={subjectLabel}
                  copiedMessage={`${subjectLabel}已复制到剪贴板`}
                />
              </div>
            )}

            <div className="dialog-actions">
              {stage === "confirm" && (
                <>
                  <Button variant="outline" onClick={close}>取消</Button>
                  <Button variant="default" onClick={() => void reveal()}>确认查看</Button>
                </>
              )}
              {stage === "loading" && (
                <Button variant="outline" onClick={close}>取消</Button>
              )}
              {stage === "error" && (
                <>
                  <Button variant="outline" onClick={close}>关闭</Button>
                  <Button variant="default" onClick={() => void reveal()}><RefreshCw size={13} />重试</Button>
                </>
              )}
              {stage === "revealed" && (
                <Button variant="default" onClick={close}>关闭并清除</Button>
              )}
            </div>
          </AlertDialog.Content>
        </AlertDialog.Portal>
      </AlertDialog.Root>
    </>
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
            title="还原未保存修改"
            description="将放弃当前表单中的未保存改动，恢复到上次读取的已保存内容。"
            dangerous={false}
            disabled={busy || resetDisabled}
            onConfirm={onReset}
          />
        )}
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
