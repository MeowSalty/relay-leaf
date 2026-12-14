import { AlertCircle, Check, CircleAlert, Info, X } from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";

export type ToastTone = "good" | "warn" | "danger" | "neutral";

export interface ToastAction {
  label: string;
  onClick: () => void;
}

export interface ToastInput {
  tone?: ToastTone;
  title: string;
  description?: ReactNode;
  duration?: number;
  dedupeKey?: string;
  action?: ToastAction;
}

interface ToastItem {
  id: number;
  version: number;
  tone: ToastTone;
  title: string;
  description?: ReactNode;
  duration: number;
  dedupeKey?: string;
  action?: ToastAction;
}

const MAX_TOASTS = 3;
const DEFAULT_AUTO_DISMISS_MS = 4000;

let nextToastId = 1;
let items: ToastItem[] = [];
const listeners = new Set<() => void>();

function emit() {
  for (const listener of listeners) listener();
}

function defaultDuration(tone: ToastTone): number {
  return tone === "warn" || tone === "danger" ? Number.POSITIVE_INFINITY : DEFAULT_AUTO_DISMISS_MS;
}

function pushToast(input: ToastInput): number {
  const tone = input.tone ?? "neutral";
  const duration = input.duration ?? defaultDuration(tone);

  if (input.dedupeKey) {
    const existing = items.find((entry) => entry.dedupeKey === input.dedupeKey);
    if (existing) {
      const updated: ToastItem = {
        ...existing,
        version: existing.version + 1,
        tone,
        title: input.title,
        description: input.description,
        duration,
        action: input.action,
      };
      items = [...items.filter((entry) => entry.id !== existing.id), updated];
      emit();
      return existing.id;
    }
  }

  const created: ToastItem = {
    id: nextToastId++,
    version: 1,
    tone,
    title: input.title,
    description: input.description,
    duration,
    dedupeKey: input.dedupeKey,
    action: input.action,
  };

  let next = [...items, created];
  while (next.length > MAX_TOASTS) {
    const ephemeralIndex = next.findIndex((entry) => entry.id !== created.id && Number.isFinite(entry.duration));
    const dropIndex = ephemeralIndex >= 0 ? ephemeralIndex : 0;
    next = next.filter((_, index) => index !== dropIndex);
  }
  items = next;
  emit();
  return created.id;
}

function dismissToast(id: number) {
  const filtered = items.filter((entry) => entry.id !== id);
  if (filtered.length === items.length) return;
  items = filtered;
  emit();
}

function clearToasts() {
  if (!items.length) return;
  items = [];
  emit();
}

export const toast = {
  show: pushToast,
  success: (title: string, options?: Omit<ToastInput, "tone" | "title">) =>
    pushToast({ ...options, tone: "good", title }),
  info: (title: string, options?: Omit<ToastInput, "tone" | "title">) =>
    pushToast({ ...options, tone: "neutral", title }),
  warn: (title: string, options?: Omit<ToastInput, "tone" | "title">) =>
    pushToast({ ...options, tone: "warn", title }),
  error: (title: string, options?: Omit<ToastInput, "tone" | "title">) =>
    pushToast({ ...options, tone: "danger", title }),
  dismiss: dismissToast,
  clear: clearToasts,
};

function ToastIcon({ tone }: { tone: ToastTone }) {
  if (tone === "good") return <Check size={16} aria-hidden />;
  if (tone === "warn") return <CircleAlert size={16} aria-hidden />;
  if (tone === "danger") return <AlertCircle size={16} aria-hidden />;
  return <Info size={16} aria-hidden />;
}

function ToastCard({ item }: { item: ToastItem }) {
  const [paused, setPaused] = useState(false);
  const remainingRef = useRef(item.duration);
  const startedAtRef = useRef(0);
  const persistent = !Number.isFinite(item.duration);

  useEffect(() => {
    remainingRef.current = item.duration;
  }, [item.duration, item.version]);

  useEffect(() => {
    if (persistent || paused) return;
    const wait = Math.max(600, remainingRef.current);
    startedAtRef.current = Date.now();
    const timer = window.setTimeout(() => dismissToast(item.id), wait);
    return () => {
      window.clearTimeout(timer);
      const elapsed = Date.now() - startedAtRef.current;
      remainingRef.current = Math.max(0, remainingRef.current - elapsed);
    };
  }, [item.id, item.version, paused, persistent]);

  const isAlert = item.tone === "warn" || item.tone === "danger";

  return (
    <div
      role={isAlert ? "alert" : "status"}
      aria-live={isAlert ? "assertive" : "polite"}
      className={"toast-card toast-" + item.tone}
      data-persistent={persistent ? "true" : undefined}
      onMouseEnter={() => setPaused(true)}
      onMouseLeave={() => setPaused(false)}
      onFocus={() => setPaused(true)}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setPaused(false);
      }}
    >
      <span className="toast-icon"><ToastIcon tone={item.tone} /></span>
      <div className="toast-body">
        <div className="toast-title">{item.title}</div>
        {item.description && <div className="toast-desc">{item.description}</div>}
        {item.action && (
          <div className="toast-actions">
            <button
              type="button"
              className="button button-outline !min-h-7 !px-2.5 !py-1 !text-xs"
              onClick={() => {
                item.action?.onClick();
                dismissToast(item.id);
              }}
            >
              {item.action.label}
            </button>
          </div>
        )}
      </div>
      <button
        type="button"
        className="toast-close"
        aria-label="关闭提示"
        title="关闭提示"
        onClick={() => dismissToast(item.id)}
      >
        <X size={14} />
      </button>
    </div>
  );
}

export function ToastViewport() {
  const [list, setList] = useState<ToastItem[]>(() => items);

  useEffect(() => {
    const sync = () => setList(items);
    listeners.add(sync);
    sync();
    return () => {
      listeners.delete(sync);
    };
  }, []);

  if (!list.length) return null;
  return (
    <div className="toast-viewport" aria-label="系统提示通知">
      {list.map((item) => (
        <ToastCard key={item.id} item={item} />
      ))}
    </div>
  );
}
