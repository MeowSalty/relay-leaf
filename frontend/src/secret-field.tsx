import { useQueryClient } from "@tanstack/react-query";
import { Check, Copy, Eye, EyeOff, Loader2, Lock, Pencil, RefreshCw, Trash2, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ComponentPropsWithRef } from "react";
import { APIError } from "./api";
import { toast } from "./toast";
import { Badge, Button, ErrorNotice } from "./ui";

export interface SecretInputProps extends Omit<ComponentPropsWithRef<"input">, "type"> {
  wrapperClassName?: string;
  defaultVisible?: boolean;
  revealLabel?: string;
  hideLabel?: string;
}

export function SecretInput({
  wrapperClassName = "",
  className = "",
  defaultVisible = false,
  autoComplete = "new-password",
  spellCheck = false,
  autoCapitalize = "off",
  autoCorrect = "off",
  disabled,
  revealLabel = "显示明文",
  hideLabel = "隐藏明文",
  ...props
}: SecretInputProps) {
  const [visible, setVisible] = useState(defaultVisible);

  return (
    <div className={"secret-input-wrap" + (wrapperClassName ? " " + wrapperClassName : "")}>
      <input
        {...props}
        type={visible ? "text" : "password"}
        autoComplete={autoComplete}
        spellCheck={spellCheck}
        autoCapitalize={autoCapitalize}
        autoCorrect={autoCorrect}
        disabled={disabled}
        className={"font-mono" + (className ? " " + className : "")}
      />
      <button
        type="button"
        className="secret-input-toggle"
        disabled={disabled}
        aria-label={visible ? hideLabel : revealLabel}
        aria-pressed={visible}
        title={visible ? hideLabel : revealLabel}
        onClick={(event) => {
          event.stopPropagation();
          setVisible((prev) => !prev);
        }}
      >
        {visible ? <EyeOff size={15} aria-hidden /> : <Eye size={15} aria-hidden />}
      </button>
    </div>
  );
}

function makeFakeSecretNoise(seed: string): string {
  let h = 2166136261;
  for (let i = 0; i < seed.length; i++) {
    h ^= seed.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  const alphabet = "abcdefghjkmnpqrstuvwxyz23456789";
  let out = "";
  for (let i = 0; i < 18; i++) {
    h ^= h << 13;
    h ^= h >>> 17;
    h ^= h << 5;
    out += alphabet[(h >>> 0) % alphabet.length];
    if (i === 3 || i === 8 || i === 13) out += "-";
  }
  return out;
}

export interface InlineSecretFieldProps {
  /** 唯一主体键（如 resource:id:fingerprint），变化时立即清空内存明文并取消进行中的请求 */
  subjectKey: string;
  /** 面板是否处于可见激活态；变为 false（如切换并列凭据或标签页）时立即清空内存明文 */
  active?: boolean;
  /** 后端返回的只读首尾掩码；为空时展示柔和模糊占位条（零额外请求） */
  hint?: string;
  /** hint 为空时在模糊占位条上显示的简洁状态文字 */
  emptyHintBadge?: string;
  /** 秘密主体中文名称，用于无障碍与复制反馈 */
  subjectLabel: string;
  /** 按需获取完整明文；明文仅暂存组件内部状态，绝不写入表单 draft */
  fetchSecret: () => Promise<string>;
  disabled?: boolean;

  /** 可编辑更换模式（不传 onChangeDraft 时为纯只读模式） */
  draftValue?: string;
  onChangeDraft?: (next: string | undefined) => void;
  /** 区分更换中留空与取消更换，避免预览回退到已保存的密钥。 */
  requireReplacement?: boolean;
  replacePlaceholder?: string;
  dataField?: string;
  inputId?: string;
  invalid?: boolean;

  /** 可清除模式（如出站代理密码） */
  canClear?: boolean;
  markedForClear?: boolean;
  onChangeMarkedForClear?: (clear: boolean) => void;
  clearNoticeText?: string;
}

export function InlineSecretField({
  subjectKey,
  active = true,
  hint,
  emptyHintBadge = "已设置",
  subjectLabel,
  fetchSecret,
  disabled = false,
  draftValue,
  onChangeDraft,
  requireReplacement = false,
  replacePlaceholder,
  dataField,
  inputId,
  invalid = false,
  canClear = false,
  markedForClear = false,
  onChangeMarkedForClear,
  clearNoticeText,
}: InlineSecretFieldProps) {
  const client = useQueryClient();
  const [stage, setStage] = useState<"idle" | "loading" | "revealed" | "error">("idle");
  const [revealedText, setRevealedText] = useState<string>();
  const [fetchError, setFetchError] = useState<Error>();
  const [replacing, setReplacing] = useState(false);
  const [copyStatus, setCopyStatus] = useState<"idle" | "copied" | "failed">("idle");

  const tokenRef = useRef(0);
  const copyTimerRef = useRef<number | undefined>(undefined);
  const replaceInputRef = useRef<HTMLInputElement>(null);
  const shouldFocusReplaceRef = useRef(false);

  const canReplace = !!onChangeDraft;
  const isReplacing = canReplace && !markedForClear && (replacing || (requireReplacement ? draftValue !== undefined : !!draftValue));
  const trimmedHint = hint?.trim() || "";
  const fakeNoise = useMemo(() => makeFakeSecretNoise(subjectKey), [subjectKey]);

  function clearMemorySecret() {
    tokenRef.current += 1;
    setRevealedText(undefined);
    setFetchError(undefined);
    setStage("idle");
    setCopyStatus("idle");
    if (copyTimerRef.current !== undefined) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = undefined;
    }
  }

  // 主体变化（切换资源/保存重载/指纹更新）时立即清空内存明文并复位更换态
  useEffect(() => {
    clearMemorySecret();
    setReplacing(false);
  }, [subjectKey]);

  // 面板失活（例如上游详情页并列编辑切换其他凭据、切换主分区）时立即清空内存明文
  useEffect(() => {
    if (!active) {
      clearMemorySecret();
      if (!draftValue) setReplacing(false);
    }
  }, [active, draftValue]);

  // 进入清除态或外部草稿写入新值时立即清空内存明文
  useEffect(() => {
    if (markedForClear || Boolean(draftValue)) {
      clearMemorySecret();
    }
  }, [markedForClear, draftValue]);

  // 组件卸载时取消进行中的请求与计时器，确保明文不回写、不残留
  useEffect(() => () => {
    tokenRef.current += 1;
    if (copyTimerRef.current !== undefined) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = undefined;
    }
  }, []);

  // 点击「更换」或「改为更换」进入输入态时聚焦输入框
  useEffect(() => {
    if (isReplacing && shouldFocusReplaceRef.current) {
      shouldFocusReplaceRef.current = false;
      replaceInputRef.current?.focus();
    }
  }, [isReplacing]);

  async function reveal() {
    if (disabled) return;
    const token = ++tokenRef.current;
    setStage("loading");
    setRevealedText(undefined);
    setFetchError(undefined);
    setCopyStatus("idle");
    try {
      const secret = await fetchSecret();
      if (tokenRef.current !== token) return;
      setRevealedText(secret);
      setStage("revealed");
    } catch (err) {
      if (tokenRef.current !== token) return;
      const nextErr = err instanceof Error ? err : new Error(String(err));
      setRevealedText(undefined);
      setFetchError(nextErr);
      setStage("error");
      if (nextErr instanceof APIError && nextErr.status === 401) {
        await client.invalidateQueries({ queryKey: ["session"] });
      }
    }
  }

  async function copyRevealed() {
    if (revealedText === undefined) return;
    if (copyTimerRef.current !== undefined) {
      window.clearTimeout(copyTimerRef.current);
      copyTimerRef.current = undefined;
    }
    if (typeof navigator === "undefined" || !navigator.clipboard) {
      setCopyStatus("failed");
      toast.warn("当前环境不支持一键复制，请手动选中复制", { duration: 4000, dedupeKey: "clipboard-copy" });
      copyTimerRef.current = window.setTimeout(() => setCopyStatus("idle"), 3000);
      return;
    }
    try {
      await navigator.clipboard.writeText(revealedText);
      setCopyStatus("copied");
      toast.success(`${subjectLabel}已复制到剪贴板`, { dedupeKey: "clipboard-copy" });
      copyTimerRef.current = window.setTimeout(() => setCopyStatus("idle"), 2000);
    } catch {
      setCopyStatus("failed");
      toast.warn("浏览器禁止自动复制，请手动选中复制", { duration: 4000, dedupeKey: "clipboard-copy" });
      copyTimerRef.current = window.setTimeout(() => setCopyStatus("idle"), 3000);
    }
  }

  function enterReplace() {
    clearMemorySecret();
    if (markedForClear) onChangeMarkedForClear?.(false);
    shouldFocusReplaceRef.current = true;
    if (requireReplacement) onChangeDraft?.("");
    setReplacing(true);
  }

  function cancelReplace() {
    onChangeDraft?.(undefined);
    setReplacing(false);
  }

  function markClear() {
    clearMemorySecret();
    setReplacing(false);
    onChangeDraft?.(undefined);
    onChangeMarkedForClear?.(true);
  }

  // 待保存清除态（如出站代理密码）
  if (canClear && markedForClear) {
    return (
      <div className="inline-secret-root">
        <div
          className="inline-secret"
          data-state="clear"
          data-field={dataField}
          data-invalid={invalid || undefined}
          tabIndex={-1}
        >
          <div className="inline-secret-body">
            <Badge tone="warn" dot={false}>待清除</Badge>
            <span className="truncate text-xs">{clearNoticeText ?? `点击保存后将清除当前${subjectLabel}`}</span>
          </div>
          <div className="inline-secret-actions">
            <button
              type="button"
              className="inline-secret-btn"
              data-tone="primary"
              disabled={disabled}
              onClick={() => onChangeMarkedForClear?.(false)}
            >
              取消清除
            </button>
            {canReplace && (
              <button
                type="button"
                className="inline-secret-btn"
                disabled={disabled}
                onClick={enterReplace}
              >
                <Pencil size={12} aria-hidden />改为更换
              </button>
            )}
          </div>
        </div>
      </div>
    );
  }

  // 更换输入态（仅可编辑模式）
  if (isReplacing) {
    return (
      <div className="inline-secret-root">
        <div className="inline-secret-replace">
          <SecretInput
            ref={replaceInputRef}
            id={inputId}
            data-field={dataField}
            wrapperClassName="min-w-0 flex-[1_1_12rem]"
            disabled={disabled}
            aria-invalid={invalid || undefined}
            placeholder={replacePlaceholder ?? `输入新的${subjectLabel}`}
            required={requireReplacement}
            value={draftValue ?? ""}
            onChange={(event) => onChangeDraft?.(requireReplacement ? event.target.value : event.target.value || undefined)}
          />
          <Button
            variant="outline"
            className="shrink-0"
            disabled={disabled}
            onClick={cancelReplace}
          >
            <X size={13} aria-hidden />取消更换
          </Button>
        </div>
      </div>
    );
  }

  // 默认浏览态（未展开 / 读取中 / 展开明文 / 读取失败）
  const isRevealed = stage === "revealed" && revealedText !== undefined;
  const isLoading = stage === "loading";

  return (
    <div className="inline-secret-root">
      <div
        className="inline-secret"
        data-state={isRevealed ? "revealed" : "masked"}
        data-field={dataField}
        data-invalid={invalid || undefined}
        tabIndex={-1}
      >
        <div className="inline-secret-body">
          {isLoading ? (
            <span role="status" className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
              <Loader2 size={13} className="shrink-0 animate-spin" aria-hidden />
              <span>正在读取…</span>
            </span>
          ) : isRevealed ? (
            <div className="inline-secret-plain-wrap" aria-label={`${subjectLabel}明文`}>
              <code className="inline-secret-plain">{revealedText}</code>
            </div>
          ) : trimmedHint ? (
            <>
              <Lock size={13} className="shrink-0 text-muted-foreground" aria-hidden />
              <code className="inline-secret-mask" title="仅显示部分字符，点击「查看」读取完整内容">
                {trimmedHint}
              </code>
            </>
          ) : (
            <span className="inline-secret-blur-pill" aria-label={`${subjectLabel}${emptyHintBadge}`}>
              <span aria-hidden="true" className="inline-secret-blur-noise">{fakeNoise}</span>
              <span className="inline-secret-blur-tag">
                <Lock size={11} className="shrink-0 text-muted-foreground" aria-hidden />
                <span>{emptyHintBadge}</span>
              </span>
            </span>
          )}
        </div>

        <div className="inline-secret-actions">
          {isLoading ? (
            <button
              type="button"
              className="inline-secret-btn"
              onClick={clearMemorySecret}
            >
              <X size={12} aria-hidden />取消
            </button>
          ) : isRevealed ? (
            <>
              <button
                type="button"
                className="inline-secret-btn"
                data-tone="primary"
                disabled={disabled}
                onClick={() => void copyRevealed()}
              >
                {copyStatus === "copied"
                  ? <Check size={12} className="text-good" aria-hidden />
                  : <Copy size={12} aria-hidden />}
                <span>{copyStatus === "copied" ? "已复制" : copyStatus === "failed" ? "请手动复制" : "复制"}</span>
              </button>
              <button
                type="button"
                className="inline-secret-btn"
                disabled={disabled}
                onClick={clearMemorySecret}
              >
                <EyeOff size={12} aria-hidden />
                <span>隐藏</span>
              </button>
              {canReplace && (
                <button
                  type="button"
                  className="inline-secret-btn"
                  disabled={disabled}
                  onClick={enterReplace}
                >
                  <Pencil size={12} aria-hidden />
                  <span>更换</span>
                </button>
              )}
              {canClear && onChangeMarkedForClear && (
                <button
                  type="button"
                  className="inline-secret-btn"
                  data-tone="danger"
                  disabled={disabled}
                  onClick={markClear}
                >
                  <Trash2 size={12} aria-hidden />
                  <span>清除</span>
                </button>
              )}
            </>
          ) : (
            <>
              <button
                type="button"
                className="inline-secret-btn"
                data-tone="primary"
                disabled={disabled}
                onClick={() => void reveal()}
              >
                <Eye size={12} aria-hidden />
                <span>查看</span>
              </button>
              {canReplace && (
                <button
                  type="button"
                  className="inline-secret-btn"
                  disabled={disabled}
                  onClick={enterReplace}
                >
                  <Pencil size={12} aria-hidden />
                  <span>更换</span>
                </button>
              )}
              {canClear && onChangeMarkedForClear && (
                <button
                  type="button"
                  className="inline-secret-btn"
                  data-tone="danger"
                  disabled={disabled}
                  onClick={markClear}
                >
                  <Trash2 size={12} aria-hidden />
                  <span>清除</span>
                </button>
              )}
            </>
          )}
        </div>
      </div>

      {stage === "error" && fetchError && (
        <div className="inline-secret-error">
          <ErrorNotice
            error={fetchError}
            showDetails={false}
            onDismiss={clearMemorySecret}
          />
          <div>
            <Button
              variant="outline"
              size="sm"
              disabled={disabled}
              onClick={() => void reveal()}
            >
              <RefreshCw size={12} aria-hidden />重试读取
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}
