import { Link } from "@tanstack/react-router";
import { ArrowUpRight, BarChart3, Check, ChevronDown, Search, X } from "lucide-react";
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type ReactNode, type RefObject } from "react";
import { createPortal } from "react-dom";
import {
  formatDurationMs, formatSuccessRate, formatTokensPerSec,
  type Credential, type Protocol, type RuntimeCredential, type RuntimeUpstream,
  type Upstream, type UsageCounter, type UsageGroup, type UsageSemantics,
} from "./api";
import {
  endpointPaths, nameOf, operationNames, protocols, type Item,
} from "./configuration";
import {
  HealthStateBadge, RuntimeStatusPills, resolveEffectiveHealthState,
} from "./runtime-visuals";
import { Badge, Button, Empty, ResourceReference } from "./ui";

export const usageSemanticsLabels: Partial<Record<string, string>> = {
  openai_generation: "OpenAI 生成",
  anthropic_generation: "Anthropic 生成",
  gemini_generation: "Gemini 生成",
  "openai/responses_compact": "Responses 压缩",
  "openai/responses_input_tokens": "Responses 输入计数",
  "openai/embeddings": "OpenAI 向量嵌入",
  "openai/images_generations": "OpenAI 文本生图",
  "openai/audio_speech": "OpenAI 语音合成",
  "openai/moderations": "OpenAI 内容审核",
  "anthropic/count_tokens": "Anthropic 计数",
  "gemini/count_tokens": "Gemini 计数",
  "gemini/embeddings": "Gemini 向量嵌入",
} satisfies Record<UsageSemantics, string>;

export const ALL_OPERATION_OPTIONS: { value: string; label: string }[] = (
  Object.keys(endpointPaths) as Protocol[]
).flatMap((proto) =>
  Object.keys(endpointPaths[proto]).map((verOp) => {
    const slash = verOp.indexOf("/");
    const version = slash >= 0 ? verOp.slice(0, slash) : "";
    const op = slash >= 0 ? verOp.slice(slash + 1) : verOp;
    const value = `${proto}/${verOp}`;
    const label = `${protocols[proto]} · ${operationNames[op] ?? op}（${version}）`;
    return { value, label };
  }),
);

export const REASONING_EFFORT_OPTIONS = [
  "none",
  "minimal",
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
] as const;

function parseCounter(counter?: UsageCounter): number {
  if (!counter?.value) return 0;
  const n = Number(counter.value);
  return Number.isFinite(n) && n > 0 ? n : 0;
}

export interface SemanticTokenMetrics {
  semantics: string;
  totalInput: number;
  freshInput: number;
  cacheRead: number;
  cacheCreate: number;
  cachePct: number;
  output: number;
  reasoning: number;
  total: number;
  hasSeparateCache: boolean;
  extraCounters: { key: string; label: string; value: number }[];
}

const extraCounterLabels: Record<string, string> = {
  tool_use_prompt: "工具输入",
  input_count: "预计输入",
  total_count: "预计总计",
  cached_input_count: "预计缓存",
};

export function parseSemanticGroup(group?: UsageGroup): SemanticTokenMetrics | undefined {
  if (!group?.counters) return undefined;
  const c = group.counters;
  const inputRaw = parseCounter(c.input) || parseCounter(c.input_count);
  const output = parseCounter(c.output);
  const cachedIncluded = parseCounter(c.cached_input) || parseCounter(c.cached_input_count);
  const cacheReadSeparate = parseCounter(c.cache_read_input);
  const cacheCreate = parseCounter(c.cache_creation_input);
  const reasoning = parseCounter(c.reasoning) || parseCounter(c.thinking_output) || parseCounter(c.thoughts);
  const explicitTotal = parseCounter(c.total) || parseCounter(c.total_count);

  const hasSeparateCache = c.cache_read_input !== undefined || c.cache_creation_input !== undefined;
  const cacheRead = hasSeparateCache ? cacheReadSeparate : cachedIncluded;
  const totalInput = hasSeparateCache ? inputRaw + cacheReadSeparate + cacheCreate : inputRaw;
  const freshInput = hasSeparateCache ? inputRaw + cacheCreate : Math.max(0, inputRaw - cachedIncluded);
  const total = explicitTotal > 0 ? explicitTotal : totalInput + output;

  const cachePct = cacheRead > 0 && totalInput > 0
    ? Math.min(100, (cacheRead / totalInput) * 100)
    : 0;

  const knownKeys = new Set([
    "input", "input_count", "output", "cached_input", "cached_input_count",
    "cache_read_input", "cache_creation_input", "reasoning", "thinking_output",
    "thoughts", "total", "total_count",
  ]);
  const extraCounters = Object.entries(c)
    .filter(([k]) => !knownKeys.has(k))
    .map(([k, v]) => ({ key: k, label: extraCounterLabels[k] ?? k, value: parseCounter(v) }))
    .filter((x) => x.value > 0);

  return {
    semantics: group.semantics,
    totalInput,
    freshInput,
    cacheRead,
    cacheCreate,
    cachePct,
    output,
    reasoning,
    total,
    hasSeparateCache,
    extraCounters,
  };
}

export function pad2(v: number): string {
  return String(v).padStart(2, "0");
}

export function formatCount(n: number): string {
  if (!Number.isFinite(n)) return "0";
  return Math.round(n).toLocaleString("en-US");
}

export function formatCompactNumber(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2).replace(/(\.\d*?[1-9])0+$|\.0+$/, "$1")}B`;
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1).replace(/\.0$/, "")}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1).replace(/\.0$/, "")}k`;
  return String(Math.round(n));
}

export function formatPct(num: number, denom: number): string {
  if (denom <= 0 || !Number.isFinite(num) || !Number.isFinite(denom)) return "—";
  const pct = Math.max(0, Math.min(100, (num / denom) * 100));
  return `${pct >= 99.95 ? "100" : pct.toFixed(1).replace(/\.0$/, "")}%`;
}

export function formatCacheRate(pct: number): string {
  if (!Number.isFinite(pct) || pct <= 0) return "0.0%";
  return `${Math.min(100, pct).toFixed(1)}%`;
}

const LATENCY_AXIS_BASE_STEPS_MS: readonly number[] = [
  1, 2, 5, 10, 20, 25, 50, 100, 200, 250, 500,
  1_000, 2_000, 2_500, 5_000, 10_000, 15_000, 20_000, 30_000,
  60_000, 120_000, 180_000, 300_000, 600_000, 900_000, 1_200_000, 1_800_000,
  3_600_000,
];

interface LatencyAxisResult {
  yMax: number;
  ticks: number[];
}

export function computeLatencyAxis(rawMaxMs: number, tickCount = 4): LatencyAxisResult {
  const targetSteps = Math.max(2, Math.round(Number.isFinite(tickCount) ? tickCount : 4));
  if (!Number.isFinite(rawMaxMs) || rawMaxMs <= 0) {
    const defaultStep = targetSteps === 2 ? 50 : targetSteps === 3 ? 50 : 25;
    const yMax = defaultStep * targetSteps;
    return {
      yMax,
      ticks: Array.from({ length: targetSteps + 1 }, (_, i) => i * defaultStep),
    };
  }

  const minSteps = targetSteps <= 2 ? 2 : Math.max(2, targetSteps - 1);
  const maxSteps = targetSteps <= 2 ? 3 : targetSteps + 1;

  const candidates: number[] = [...LATENCY_AXIS_BASE_STEPS_MS];
  const hourMs = 3_600_000;
  if (rawMaxMs > hourMs * maxSteps) {
    let mult = 1;
    while (true) {
      for (const factor of [1, 2, 5]) {
        const step = hourMs * mult * factor;
        if (step > hourMs) candidates.push(step);
      }
      if (hourMs * mult * 5 * maxSteps >= rawMaxMs) {
        candidates.push(hourMs * mult * 10);
        break;
      }
      mult *= 10;
      if (!Number.isFinite(mult) || mult > 1e9) break;
    }
  }

  let bestStep = 0;
  let bestSteps = targetSteps;
  let bestYMax = Number.POSITIVE_INFINITY;
  let bestStepDist = Number.POSITIVE_INFINITY;

  for (const step of candidates) {
    const needed = Math.ceil((rawMaxMs - 1e-9) / step);
    const steps = Math.max(minSteps, needed);
    if (steps > maxSteps) continue;
    const yMax = steps * step;
    const dist = Math.abs(steps - targetSteps);
    if (
      yMax < bestYMax ||
      (yMax === bestYMax && dist < bestStepDist) ||
      (yMax === bestYMax && dist === bestStepDist && steps > bestSteps)
    ) {
      bestStep = step;
      bestSteps = steps;
      bestYMax = yMax;
      bestStepDist = dist;
    }
  }

  if (bestStep <= 0) {
    const rough = rawMaxMs / targetSteps;
    const step = Math.max(1, Math.ceil(rough));
    const steps = Math.max(minSteps, Math.ceil(rawMaxMs / step));
    return {
      yMax: step * steps,
      ticks: Array.from({ length: steps + 1 }, (_, i) => i * step),
    };
  }

  return {
    yMax: bestYMax,
    ticks: Array.from({ length: bestSteps + 1 }, (_, i) => i * bestStep),
  };
}

export function parseOperationParts(operation?: string): { protocolLabel?: string; shortOp: string; fullLabel: string } {
  if (!operation) return { shortOp: "—", fullLabel: "—" };
  const parts = operation.split("/");
  if (parts.length >= 3) {
    const family = parts[0];
    const version = parts[1];
    const op = parts.slice(2).join("/");
    const protocolLabel = Object.hasOwn(protocols, family) ? protocols[family as Protocol] : family;
    const shortOp = operationNames[op] ?? op;
    return { protocolLabel, shortOp, fullLabel: `${protocolLabel} · ${shortOp}（${version}）` };
  }
  const shortOp = operationNames[operation] ?? operation;
  return { shortOp, fullLabel: shortOp };
}

export function formatOperationShort(operation?: string): string {
  return parseOperationParts(operation).fullLabel;
}

export function toLocalDateTimeInput(date: Date, withSeconds = false): string {
  const base = `${date.getFullYear()}-${pad2(date.getMonth() + 1)}-${pad2(date.getDate())}T${pad2(date.getHours())}:${pad2(date.getMinutes())}`;
  return withSeconds ? `${base}:${pad2(date.getSeconds())}` : base;
}

export function parseLocalToISO(localVal: string): string {
  if (!localVal) return "";
  const d = new Date(localVal);
  return Number.isNaN(d.getTime()) ? "" : d.toISOString();
}

export function readQueryParam(params: URLSearchParams, key: string): string {
  const raw = params.get(key);
  if (!raw) return "";
  const trimmed = raw.trim();
  if (trimmed.length >= 2 && trimmed.startsWith("\"") && trimmed.endsWith("\"")) {
    try {
      const parsed = JSON.parse(trimmed);
      if (typeof parsed === "string") return parsed.trim();
    } catch {
      // fall through to raw trimmed string
    }
  }
  return trimmed;
}

export function readNormalizedIdParam(params: URLSearchParams, key: string): string {
  let val = readQueryParam(params, key);
  while (val.length >= 2 && val.startsWith("\"") && val.endsWith("\"")) {
    val = val.slice(1, -1).trim();
  }
  return val;
}

export const DEFAULT_NUMERIC_ID_SEARCH_KEYS: ReadonlySet<string> = new Set([
  "caller_id",
  "request_profile_id",
  "upstream_id",
  "credential_id",
]);

const POSITIVE_INT_ID_RE = /^[1-9]\d*$/;

export function hasQuotedNumericSearchParam(
  params: URLSearchParams,
  numericIdKeys: ReadonlySet<string> = DEFAULT_NUMERIC_ID_SEARCH_KEYS,
): boolean {
  for (const key of numericIdKeys) {
    const raw = params.get(key);
    if (raw && raw.startsWith("\"") && raw.endsWith("\"") && POSITIVE_INT_ID_RE.test(raw.slice(1, -1))) {
      return true;
    }
  }
  return false;
}

export function isCategoryPathname(pathname: string, category: string): boolean {
  const segments = pathname.replace(/^\/admin(?=\/|$)/, "").split("/").filter(Boolean);
  return segments.length === 1 && segments[0] === category;
}

export function buildSearchParams(params: Record<string, string | undefined>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(params)) {
    const trimmed = v?.trim();
    if (trimmed) out[k] = trimmed;
  }
  return out;
}

export function buildRouterSearchParams(
  params: Record<string, string | undefined>,
  numericIdKeys: ReadonlySet<string> = DEFAULT_NUMERIC_ID_SEARCH_KEYS,
): Record<string, string | number> {
  const out: Record<string, string | number> = {};
  for (const [k, v] of Object.entries(params)) {
    const trimmed = v?.trim();
    if (!trimmed) continue;
    if (numericIdKeys.has(k) && POSITIVE_INT_ID_RE.test(trimmed)) {
      const parsed = Number(trimmed);
      out[k] = Number.isSafeInteger(parsed) ? parsed : trimmed;
    } else {
      out[k] = trimmed;
    }
  }
  return out;
}

type PopoverRect = {
  left: number;
  width: number;
  top?: number;
  bottom?: number;
  maxHeight: number;
};

function useAnchoredPopover(
  open: boolean,
  anchorRef: RefObject<HTMLElement | null>,
  minWidth = 0,
): PopoverRect | undefined {
  const [rect, setRect] = useState<PopoverRect>();

  useLayoutEffect(() => {
    if (!open) {
      setRect(undefined);
      return;
    }
    function updatePosition() {
      const box = anchorRef.current?.getBoundingClientRect();
      if (!box) return;
      const gap = 4;
      const margin = 12;
      const width = Math.max(box.width, minWidth);
      const maxLeft = Math.max(margin, window.innerWidth - width - margin);
      const left = Math.min(Math.max(margin, box.left), maxLeft);
      const spaceBelow = window.innerHeight - box.bottom - gap - margin;
      const spaceAbove = box.top - gap - margin;
      const flipUp = spaceBelow < 180 && spaceAbove > spaceBelow;
      const maxHeight = Math.max(120, Math.min(260, flipUp ? spaceAbove : spaceBelow));
      setRect(
        flipUp
          ? { left, width, bottom: window.innerHeight - box.top + gap, maxHeight }
          : { left, width, top: box.bottom + gap, maxHeight },
      );
    }
    updatePosition();
    window.addEventListener("scroll", updatePosition, true);
    window.addEventListener("resize", updatePosition);
    return () => {
      window.removeEventListener("scroll", updatePosition, true);
      window.removeEventListener("resize", updatePosition);
    };
  }, [open, anchorRef, minWidth]);

  return rect;
}

export interface FilterSelectOption {
  value: string;
  label: string;
  keywords?: string;
  dividerBefore?: boolean;
}

interface FilterSelectProps {
  ariaLabel: string;
  value: string;
  options: readonly FilterSelectOption[];
  placeholder?: string;
  searchable?: boolean;
  searchPlaceholder?: string;
  emptyText?: string;
  disabled?: boolean;
  compact?: boolean;
  minPopoverWidth?: number;
  className?: string;
  onChange: (next: string) => void;
}

export function FilterSelect({
  ariaLabel,
  value,
  options,
  placeholder = "请选择…",
  searchable,
  searchPlaceholder = "搜索选项…",
  emptyText = "无匹配选项",
  disabled = false,
  compact = false,
  minPopoverWidth = 0,
  className = "",
  onChange,
}: FilterSelectProps) {
  const listId = useId();
  const [open, setOpen] = useState(false);
  const [keyword, setKeyword] = useState("");
  const [activeIndex, setActiveIndex] = useState(-1);
  const anchorRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const popoverRef = useRef<HTMLDivElement>(null);
  const searchInputRef = useRef<HTMLInputElement>(null);
  const popoverStyle = useAnchoredPopover(open && !disabled, anchorRef, minPopoverWidth);

  const showSearch = searchable ?? options.length > 6;
  const selectedOption = options.find((opt) => opt.value === value);

  const filteredOptions = useMemo(() => {
    const q = keyword.trim().toLowerCase();
    if (!q) return options;
    return options.filter((opt) =>
      opt.label.toLowerCase().includes(q) ||
      opt.value.toLowerCase().includes(q) ||
      (opt.keywords && opt.keywords.toLowerCase().includes(q)),
    );
  }, [options, keyword]);

  useEffect(() => {
    if (!open) {
      setKeyword("");
      setActiveIndex(-1);
      return;
    }
    const idx = filteredOptions.findIndex((opt) => opt.value === value);
    setActiveIndex(idx >= 0 ? idx : (filteredOptions.length > 0 ? 0 : -1));
  }, [open, filteredOptions, value]);

  useEffect(() => {
    if (!open || !showSearch) return;
    const frame = requestAnimationFrame(() => searchInputRef.current?.focus());
    return () => cancelAnimationFrame(frame);
  }, [open, showSearch]);

  useEffect(() => {
    if (!open) return;
    function handlePointerDown(event: PointerEvent) {
      const target = event.target as Node | null;
      if (!target) return;
      if (anchorRef.current?.contains(target) || popoverRef.current?.contains(target)) return;
      setOpen(false);
    }
    function handleKeyDown(event: KeyboardEvent) {
      if (event.key === "Escape") {
        setOpen(false);
        triggerRef.current?.focus();
      }
    }
    document.addEventListener("pointerdown", handlePointerDown);
    document.addEventListener("keydown", handleKeyDown);
    return () => {
      document.removeEventListener("pointerdown", handlePointerDown);
      document.removeEventListener("keydown", handleKeyDown);
    };
  }, [open]);

  function selectValue(next: string) {
    onChange(next);
    setOpen(false);
    triggerRef.current?.focus();
  }

  function handleListNavigation(event: ReactKeyboardEvent) {
    if (event.nativeEvent.isComposing) return;
    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (!open) {
        setOpen(true);
        return;
      }
      if (filteredOptions.length > 0) {
        setActiveIndex((idx) => (idx + 1) % filteredOptions.length);
      }
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      if (!open) {
        setOpen(true);
        return;
      }
      if (filteredOptions.length > 0) {
        setActiveIndex((idx) => (idx <= 0 ? filteredOptions.length - 1 : idx - 1));
      }
    } else if (event.key === "Enter" && open) {
      event.preventDefault();
      if (activeIndex >= 0 && filteredOptions[activeIndex]) {
        selectValue(filteredOptions[activeIndex].value);
      }
    }
  }

  return (
    <div ref={anchorRef} className={"filter-control" + (className ? " " + className : "")}>
      <button
        ref={triggerRef}
        type="button"
        role="combobox"
        aria-label={ariaLabel}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? listId : undefined}
        data-open={open || undefined}
        disabled={disabled}
        className={
          "filter-select-trigger" +
          (compact ? " filter-select-trigger-compact" : "")
        }
        onClick={() => setOpen((prev) => !prev)}
        onKeyDown={handleListNavigation}
      >
        <span className={"min-w-0 truncate" + (!selectedOption ? " text-muted-foreground" : "")}>
          {selectedOption ? selectedOption.label : placeholder}
        </span>
        <ChevronDown size={compact ? 12 : 14} data-open={open || undefined} className="filter-chevron" />
      </button>

      {open && !disabled && popoverStyle && createPortal(
        <div
          ref={popoverRef}
          className="filter-popover"
          style={{
            left: popoverStyle.left,
            width: popoverStyle.width,
            top: popoverStyle.top,
            bottom: popoverStyle.bottom,
          }}
        >
          {showSearch && (
            <div className="filter-popover-search">
              <Search size={13} className="shrink-0 text-muted-foreground" />
              <input
                ref={searchInputRef}
                type="text"
                aria-label={searchPlaceholder}
                placeholder={searchPlaceholder}
                value={keyword}
                onChange={(event) => setKeyword(event.target.value)}
                onKeyDown={handleListNavigation}
              />
              {keyword && (
                <button
                  type="button"
                  className="filter-combobox-icon-btn"
                  aria-label="清空搜索"
                  onClick={() => {
                    setKeyword("");
                    searchInputRef.current?.focus();
                  }}
                >
                  <X size={12} />
                </button>
              )}
            </div>
          )}

          <div
            id={listId}
            role="listbox"
            aria-label={ariaLabel}
            className="filter-popover-list"
            style={{ maxHeight: Math.max(100, popoverStyle.maxHeight - (showSearch ? 40 : 0)) }}
          >
            {filteredOptions.length === 0 ? (
              <div className="filter-popover-empty">{emptyText}</div>
            ) : (
              filteredOptions.map((opt, index) => {
                const selected = opt.value === value;
                const active = index === activeIndex;
                return (
                  <div key={opt.value || "__empty__"}>
                    {opt.dividerBefore && index > 0 && <div className="filter-popover-divider" />}
                    <button
                      type="button"
                      role="option"
                      aria-selected={selected}
                      data-active={active || undefined}
                      data-selected={selected || undefined}
                      className="filter-popover-option"
                      onMouseEnter={() => setActiveIndex(index)}
                      onClick={(event) => {
                        event.stopPropagation();
                        selectValue(opt.value);
                      }}
                    >
                      <span className="min-w-0 truncate">{opt.label}</span>
                      {selected && (
                        <Check size={14} className="shrink-0" style={{ color: "var(--good-fg)" }} />
                      )}
                    </button>
                  </div>
                );
              })
            )}
          </div>
        </div>,
        document.body,
      )}
    </div>
  );
}

interface FilterComboboxProps {
  ariaLabel?: string;
  value: string;
  suggestions: readonly string[];
  placeholder?: string;
  emptyText?: string;
  noSuggestionsText?: string;
  mono?: boolean;
  disabled?: boolean;
  onChange: (next: string) => void;
}

export function FilterCombobox({
  ariaLabel,
  value,
  suggestions,
  placeholder,
  emptyText = "无匹配项，可直接按输入筛选",
  noSuggestionsText = "暂无候选项，可直接输入",
  mono = false,
  disabled = false,
  onChange,
}: FilterComboboxProps) {
  const listId = useId();
  const [open, setOpen] = useState(false);
  const [hasTypedSinceOpen, setHasTypedSinceOpen] = useState(false);
  const [activeIndex, setActiveIndex] = useState(-1);
  const anchorRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const popoverRef = useRef<HTMLDivElement>(null);
  const popoverStyle = useAnchoredPopover(open && !disabled, anchorRef);

  const trimmed = value.trim();
  const filteredSuggestions = useMemo(() => {
    if (!hasTypedSinceOpen || !trimmed) return suggestions;
    const q = trimmed.toLowerCase();
    return suggestions.filter((item) => item.toLowerCase().includes(q));
  }, [suggestions, hasTypedSinceOpen, trimmed]);

  useEffect(() => {
    setActiveIndex(-1);
  }, [filteredSuggestions, open]);

  useEffect(() => {
    if (!open) {
      setHasTypedSinceOpen(false);
      return;
    }
    function handlePointerDown(event: PointerEvent) {
      const target = event.target as Node | null;
      if (!target) return;
      if (anchorRef.current?.contains(target) || popoverRef.current?.contains(target)) return;
      setOpen(false);
    }
    document.addEventListener("pointerdown", handlePointerDown);
    return () => document.removeEventListener("pointerdown", handlePointerDown);
  }, [open]);

  function pickSuggestion(item: string) {
    onChange(item);
    setOpen(false);
    setActiveIndex(-1);
  }

  return (
    <div ref={anchorRef} className="filter-control">
      <div className="filter-combobox-wrap">
        <input
          ref={inputRef}
          type="text"
          role="combobox"
          aria-label={ariaLabel}
          aria-expanded={open}
          aria-controls={open ? listId : undefined}
          aria-autocomplete="list"
          autoComplete="off"
          disabled={disabled}
          className={
            "filter-combobox-input" +
            (value ? " filter-combobox-input-clearable" : "") +
            (mono ? " font-mono" : "")
          }
          placeholder={placeholder}
          value={value}
          onFocus={() => setOpen(true)}
          onChange={(event) => {
            onChange(event.target.value);
            setHasTypedSinceOpen(true);
            if (!open) setOpen(true);
          }}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if (event.key === "ArrowDown") {
              event.preventDefault();
              if (!open) {
                setOpen(true);
                return;
              }
              if (filteredSuggestions.length > 0) {
                setActiveIndex((idx) => (idx + 1) % filteredSuggestions.length);
              }
            } else if (event.key === "ArrowUp") {
              event.preventDefault();
              if (filteredSuggestions.length > 0) {
                setActiveIndex((idx) => (idx <= 0 ? filteredSuggestions.length - 1 : idx - 1));
              }
            } else if (event.key === "Enter" && open && activeIndex >= 0 && filteredSuggestions[activeIndex]) {
              event.preventDefault();
              pickSuggestion(filteredSuggestions[activeIndex]);
            } else if (event.key === "Escape" && open) {
              event.preventDefault();
              setOpen(false);
            }
          }}
        />
        <div className="filter-combobox-actions">
          {value && !disabled && (
            <button
              type="button"
              className="filter-combobox-icon-btn"
              aria-label="清空输入"
              title="清空"
              onMouseDown={(event) => event.preventDefault()}
              onClick={(event) => {
                event.stopPropagation();
                onChange("");
                setHasTypedSinceOpen(false);
                inputRef.current?.focus();
              }}
            >
              <X size={13} />
            </button>
          )}
          <button
            type="button"
            tabIndex={-1}
            className="filter-combobox-icon-btn"
            aria-label={open ? "收起候选列表" : "展开候选列表"}
            disabled={disabled}
            onMouseDown={(event) => event.preventDefault()}
            onClick={(event) => {
              event.stopPropagation();
              if (open) {
                setOpen(false);
              } else {
                setHasTypedSinceOpen(false);
                setOpen(true);
                inputRef.current?.focus();
              }
            }}
          >
            <ChevronDown size={14} data-open={open || undefined} className="filter-chevron" />
          </button>
        </div>
      </div>

      {open && !disabled && popoverStyle && createPortal(
        <div
          ref={popoverRef}
          id={listId}
          role="listbox"
          aria-label={ariaLabel}
          className="filter-popover"
          style={{
            left: popoverStyle.left,
            width: popoverStyle.width,
            top: popoverStyle.top,
            bottom: popoverStyle.bottom,
          }}
        >
          <div className="filter-popover-list" style={{ maxHeight: popoverStyle.maxHeight }}>
            {suggestions.length === 0 ? (
              <div className="filter-popover-empty">{noSuggestionsText}</div>
            ) : filteredSuggestions.length === 0 ? (
              <div className="filter-popover-empty">{emptyText}</div>
            ) : (
              filteredSuggestions.map((item, index) => {
                const selected = trimmed === item;
                const active = index === activeIndex;
                return (
                  <button
                    key={item}
                    type="button"
                    role="option"
                    aria-selected={selected}
                    data-active={active || undefined}
                    data-selected={selected || undefined}
                    className={"filter-popover-option" + (mono ? " font-mono text-[12.5px]" : "")}
                    onMouseDown={(event) => {
                      event.preventDefault();
                      pickSuggestion(item);
                    }}
                    onMouseEnter={() => setActiveIndex(index)}
                  >
                    <span className="min-w-0 truncate">{item}</span>
                    {selected && (
                      <Check size={14} className="shrink-0" style={{ color: "var(--good-fg)" }} />
                    )}
                  </button>
                );
              })
            )}
          </div>
        </div>,
        document.body,
      )}
    </div>
  );
}

interface ResourceIdFilterProps<T extends Item> {
  label: string;
  allLabel: string;
  manualOptionLabel: string;
  manualPlaceholder: string;
  items?: T[];
  isPending: boolean;
  formatOption: (item: T) => string;
  value: string;
  onChange: (next: string) => void;
}

export function ResourceIdFilter<T extends Item>({
  label,
  allLabel,
  manualOptionLabel,
  manualPlaceholder,
  items,
  isPending,
  formatOption,
  value,
  onChange,
}: ResourceIdFilterProps<T>) {
  const [manualChosen, setManualChosen] = useState(false);
  const manualInputRef = useRef<HTMLInputElement>(null);

  const list = items ?? [];
  const existsInList = !!value && list.some((entry) => entry.id === value);
  const isManual = manualChosen || (!!value && !isPending && !existsInList);

  const selectOptions = useMemo<FilterSelectOption[]>(() => {
    const opts: FilterSelectOption[] = [
      { value: "", label: isPending && !list.length ? `正在读取${label}…` : allLabel },
      ...list.map((entry) => ({
        value: entry.id,
        label: formatOption(entry),
        keywords: `${entry.id} #${entry.id} ${nameOf(entry)}`,
      })),
      { value: "__manual__", label: manualOptionLabel, dividerBefore: true },
    ];
    return opts;
  }, [isPending, list, label, allLabel, formatOption, manualOptionLabel]);

  return (
    <div className="field">
      <span>{label}</span>

      <FilterSelect
        ariaLabel={label}
        value={isManual ? "__manual__" : value}
        options={selectOptions}
        searchable={list.length > 5}
        searchPlaceholder={`搜索${label}名称或 #编号…`}
        emptyText={`无匹配的${label}`}
        onChange={(next) => {
          if (next === "__manual__") {
            setManualChosen(true);
            if (existsInList) onChange("");
            requestAnimationFrame(() => manualInputRef.current?.focus());
          } else {
            setManualChosen(false);
            onChange(next);
          }
        }}
      />

      {isManual && (
        <div className="flex items-center gap-1.5">
          <input
            ref={manualInputRef}
            type="text"
            inputMode="numeric"
            pattern="[0-9]*"
            aria-label={manualPlaceholder}
            placeholder={manualPlaceholder}
            value={value}
            onChange={(event) => onChange(event.target.value.trim())}
          />
          <Button
            variant="quiet"
            title="返回下拉列表选择"
            aria-label="返回下拉列表选择"
            onClick={() => {
              setManualChosen(false);
              onChange("");
            }}
          >
            <X size={14} />
          </Button>
        </div>
      )}
    </div>
  );
}

export type MetricTone = "neutral" | "good" | "warn" | "danger";

interface MetricCardProps {
  label: ReactNode;
  value: ReactNode;
  sub?: ReactNode;
  tone?: MetricTone;
  size?: "default" | "compact";
  variant?: "card" | "flat";
  title?: string;
  action?: ReactNode;
  className?: string;
}

const metricToneClass: Record<MetricTone, string> = {
  neutral: "text-foreground",
  good: "text-good",
  warn: "text-warn",
  danger: "text-danger",
};

export function MetricCard({
  label,
  value,
  sub,
  tone = "neutral",
  size = "default",
  variant = "card",
  title,
  action,
  className = "",
}: MetricCardProps) {
  const compact = size === "compact";
  const flat = variant === "flat";

  return (
    <div
      title={title}
      className={
        (flat
          ? compact
            ? "flex min-w-0 flex-col justify-between gap-1 px-4 py-3"
            : "flex min-w-0 flex-col justify-between gap-2 px-4.5 py-3.5"
          : compact
            ? "flex min-w-0 flex-col justify-between gap-1 rounded-[var(--radius-md)] border border-border bg-subtle px-3 py-2"
            : "flex min-w-0 flex-col justify-between gap-2 rounded-[var(--radius-md)] border border-border bg-card px-4 py-3.5") +
        (className ? " " + className : "")
      }
      style={!flat && !compact ? { boxShadow: "var(--card-shadow)" } : undefined}
    >
      <div className="flex min-w-0 items-center justify-between gap-2">
        <div
          className={
            compact
              ? "min-w-0 text-[11.5px] font-medium text-muted-foreground"
              : "min-w-0 text-xs font-medium text-muted-foreground"
          }
        >
          {label}
        </div>
        {action && <div className="shrink-0">{action}</div>}
      </div>
      <div
        className={
          (compact
            ? "mono-num text-[15px] leading-snug font-semibold "
            : "mono-num text-[21px] leading-tight font-semibold tracking-tight ") +
          metricToneClass[tone]
        }
      >
        {value}
      </div>
      {sub !== undefined && sub !== null && sub !== false && (
        <div
          className={
            compact
              ? "tabular-nums text-[11.5px] leading-4 text-muted-foreground"
              : "tabular-nums text-xs leading-relaxed text-muted-foreground"
          }
        >
          {sub}
        </div>
      )}
    </div>
  );
}

export type HealthViewMode = "upstream" | "credential";

interface RuntimeHealthComparisonTableProps {
  mode: HealthViewMode;
  upstreams: RuntimeUpstream[];
  credentials: RuntimeCredential[];
  upstreamMap: Map<string, Upstream>;
  credentialMap?: Map<string, Credential>;
  emptyContent?: ReactNode;
}

export function RuntimeHealthComparisonTable({
  mode,
  upstreams,
  credentials,
  upstreamMap,
  credentialMap,
  emptyContent,
}: RuntimeHealthComparisonTableProps) {
  const rows = mode === "upstream" ? upstreams : credentials;
  if (!rows.length) {
    return (
      <Empty>
        {emptyContent ?? "暂无活跃的上游或凭据运行记录"}
      </Empty>
    );
  }

  return (
    <div className="table-scroll">
      <table className="data-table">
        <thead>
          <tr>
            <th scope="col">{mode === "upstream" ? "上游接入" : "上游凭据"}</th>
            <th scope="col">健康状态</th>
            <th scope="col">近 1 小时趋势</th>
            <th scope="col" className="text-right">并发 / 上限</th>
            <th scope="col">短窗错误率 / TTFB / 速率</th>
            <th scope="col">近 1 小时成功率与耗时</th>
            <th scope="col" className="text-right">操作</th>
          </tr>
        </thead>
        <tbody>
          {mode === "upstream"
            ? upstreams.map((u) => {
                const sw = u.short_window;
                const rate = formatSuccessRate(u.window);
                const errPct = sw && sw.sample_count > 0 ? `${(sw.error_rate * 100).toFixed(1).replace(/\.0$/, "")}%` : "—";
                const effectiveState = resolveEffectiveHealthState(u);
                const waiting = u.waiting_capacity ?? 0;
                const isDisabled = upstreamMap.get(u.upstream_id)?.enabled === false;
                return (
                  <tr key={u.upstream_id}>
                    <td className="whitespace-nowrap">
                      <div className="inline-flex items-center gap-1.5">
                        <ResourceReference category="upstreams" id={u.upstream_id} />
                        {isDisabled && (
                          <Badge tone="neutral" size="sm">
                            已停用
                          </Badge>
                        )}
                      </div>
                    </td>
                    <td className="whitespace-nowrap">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <HealthStateBadge state={effectiveState} />
                        {u.active_cooldowns > 0 && (
                          <span className="mono-num text-warn text-[11.5px] font-medium">
                            冷却 {formatCount(u.active_cooldowns)}
                          </span>
                        )}
                        {(u.active_suspensions ?? 0) > 0 && (
                          <span className="mono-num text-danger text-[11.5px] font-medium">
                            隔离 {formatCount(u.active_suspensions ?? 0)}
                          </span>
                        )}
                      </div>
                    </td>
                    <td className="whitespace-nowrap">
                      <RuntimeStatusPills buckets={u.buckets} upstreamId={u.upstream_id} />
                    </td>
                    <td className="mono-num whitespace-nowrap text-right text-xs">
                      <strong className="text-foreground">{formatCount(u.in_flight)}</strong>
                      <span className="text-muted-foreground"> / {u.concurrency_limit > 0 ? formatCount(u.concurrency_limit) : "∞"}</span>
                      {waiting > 0 && (
                        <div className="text-warn text-[11px]" title="当前正在等待并发名额的请求数">
                          +{formatCount(waiting)} 排队
                        </div>
                      )}
                    </td>
                    <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                      <div>
                        错误率 <strong className={sw && sw.error_rate > 0 ? "text-foreground" : ""}>{errPct}</strong>
                        {" · "}TTFB {formatDurationMs(sw?.smoothed_ttfb_ms)}
                      </div>
                      <div className="text-[11px]">
                        {formatTokensPerSec(sw?.tokens_per_sec) ?? "速率 —"}
                        {sw ? `（${formatCount(sw.sample_count)} 样本）` : ""}
                      </div>
                    </td>
                    <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                      <div>
                        <strong className="text-foreground">{rate ?? "—"}</strong>
                        <span className="ml-1 text-[11px]">（{formatCount(u.window.total)} 次）</span>
                      </div>
                      <div className="text-[11px]" title="TTFB（P50 / P95）· 总耗时（P50）">
                        TTFB {formatDurationMs(u.window.ttfb_p50_ms)}/{formatDurationMs(u.window.ttfb_p95_ms)}
                        {" · "}总 {formatDurationMs(u.window.duration_p50_ms)}
                      </div>
                    </td>
                    <td className="whitespace-nowrap text-right">
                      <div className="inline-flex items-center justify-end gap-1">
                        <Link
                          className="button button-quiet button-xs whitespace-nowrap"
                          to="/$category"
                          params={{ category: "analytics" }}
                          search={buildRouterSearchParams({ upstream_id: u.upstream_id, range: "24h" }) as never}
                        >
                          <BarChart3 size={12} />查看统计
                        </Link>
                        <Link
                          className="button button-quiet button-xs whitespace-nowrap"
                          to="/$category"
                          params={{ category: "observations" }}
                          search={buildRouterSearchParams({ view: "attempt", upstream_id: u.upstream_id, outcome: "failed" }) as never}
                        >
                          查看失败 <ArrowUpRight size={12} />
                        </Link>
                      </div>
                    </td>
                  </tr>
                );
              })
            : credentials.map((c) => {
                const sw = c.short_window;
                const rate = formatSuccessRate(c.window);
                const errPct = sw && sw.sample_count > 0 ? `${(sw.error_rate * 100).toFixed(1).replace(/\.0$/, "")}%` : "—";
                const parentUpstream = upstreamMap.get(c.upstream_id);
                const credentialDisabled = credentialMap?.get(c.credential_id)?.enabled === false;
                const parentDisabled = parentUpstream?.enabled === false;
                const effectiveState = resolveEffectiveHealthState(c);
                const waiting = c.waiting_capacity ?? 0;
                return (
                  <tr key={c.credential_id}>
                    <td className="whitespace-nowrap">
                      <div className="grid gap-0.5">
                        <div className="inline-flex items-center gap-1.5">
                          <ResourceReference category="credentials" id={c.credential_id} />
                          {credentialDisabled ? (
                            <Badge tone="neutral" size="sm">
                              已停用
                            </Badge>
                          ) : parentDisabled ? (
                            <Badge tone="neutral" size="sm">
                              上游已停用
                            </Badge>
                          ) : null}
                        </div>
                        <span className="text-[11px] text-muted-foreground">
                          {parentUpstream ? nameOf(parentUpstream) : `上游 #${c.upstream_id}`}
                        </span>
                      </div>
                    </td>
                    <td className="whitespace-nowrap">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <HealthStateBadge state={effectiveState} />
                        {c.active_cooldowns > 0 && (
                          <span className="mono-num text-warn text-[11.5px] font-medium">
                            冷却 {formatCount(c.active_cooldowns)}
                          </span>
                        )}
                        {(c.active_suspensions ?? 0) > 0 && (
                          <span className="mono-num text-danger text-[11.5px] font-medium">
                            隔离 {formatCount(c.active_suspensions ?? 0)}
                          </span>
                        )}
                      </div>
                    </td>
                    <td className="whitespace-nowrap">
                      <RuntimeStatusPills
                        buckets={c.buckets}
                        upstreamId={c.upstream_id}
                        credentialId={c.credential_id}
                      />
                    </td>
                    <td className="mono-num whitespace-nowrap text-right text-xs">
                      <strong className="text-foreground">{formatCount(c.in_flight)}</strong>
                      <span className="text-muted-foreground"> / {c.concurrency_limit > 0 ? formatCount(c.concurrency_limit) : "∞"}</span>
                      {waiting > 0 && (
                        <div className="text-warn text-[11px]" title="当前正在等待并发名额的请求数">
                          +{formatCount(waiting)} 排队
                        </div>
                      )}
                    </td>
                    <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                      <div>
                        错误率 <strong className={sw && sw.error_rate > 0 ? "text-foreground" : ""}>{errPct}</strong>
                        {" · "}TTFB {formatDurationMs(sw?.smoothed_ttfb_ms)}
                      </div>
                      <div className="text-[11px]">
                        {formatTokensPerSec(sw?.tokens_per_sec) ?? "速率 —"}
                        {sw ? `（${formatCount(sw.sample_count)} 样本）` : ""}
                      </div>
                    </td>
                    <td className="mono-num whitespace-nowrap text-xs text-muted-foreground">
                      <div>
                        <strong className="text-foreground">{rate ?? "—"}</strong>
                        <span className="ml-1 text-[11px]">（{formatCount(c.window.total)} 次）</span>
                      </div>
                      <div className="text-[11px]" title="TTFB（P50 / P95）· 总耗时（P50）">
                        TTFB {formatDurationMs(c.window.ttfb_p50_ms)}/{formatDurationMs(c.window.ttfb_p95_ms)}
                        {" · "}总 {formatDurationMs(c.window.duration_p50_ms)}
                      </div>
                    </td>
                    <td className="whitespace-nowrap text-right">
                      <div className="inline-flex items-center justify-end gap-1">
                        <Link
                          className="button button-quiet button-xs whitespace-nowrap"
                          to="/$category"
                          params={{ category: "analytics" }}
                          search={buildRouterSearchParams({
                            upstream_id: c.upstream_id,
                            credential_id: c.credential_id,
                            range: "24h",
                          }) as never}
                        >
                          <BarChart3 size={12} />查看统计
                        </Link>
                        <Link
                          className="button button-quiet button-xs whitespace-nowrap"
                          to="/$category"
                          params={{ category: "observations" }}
                          search={buildRouterSearchParams({
                            view: "attempt",
                            upstream_id: c.upstream_id,
                            credential_id: c.credential_id,
                            outcome: "failed",
                          }) as never}
                        >
                          查看失败 <ArrowUpRight size={12} />
                        </Link>
                      </div>
                    </td>
                  </tr>
                );
              })}
        </tbody>
      </table>
    </div>
  );
}
