import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useRouterState } from "@tanstack/react-router";
import {
  Activity, ArrowUpRight, CircleAlert, Database, HardDrive, Lock, RotateCcw,
  Server, ShieldAlert, SlidersHorizontal, Sparkles, Terminal, Trash2,
} from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState } from "react";
import {
  APIError, clearObservations, formatBytes, formatSecondsLabel,
  patchSystemSettings, runMaintenanceCleanup, setRuntimeLogLevel,
  systemOverviewQuery, systemSettingsQuery,
  type ClearObservationsResult, type ClearObservationsScope,
  type LogLevel, type MaintenanceCleanupAction, type MaintenanceCleanupResult,
  type RuntimeLogging, type SetRuntimeLogLevelResponse, type SystemSettings,
  type SystemSettingsGroupKey, type SystemSettingsPatch,
  type SystemSettingsPatchResponse, type SystemSettingsResponse,
} from "./api";
import {
  FloatingSaveBar, ProblemModal, classifyBlockingProblem, notifyError, notifyMutation,
  toast, useProblemModal,
} from "./feedback";
import { isCategoryPathname, parseLocalToISO, readQueryParam, toLocalDateTimeInput } from "./observability-shared";
import { useOperation } from "./resources";
import {
  Badge, Button, Checkbox, Confirm, DateTime, Empty, ErrorNotice, Field, HelpTip, Loading, PageHeader,
  Panel, RefreshButton, UnsavedChangesGuard, parseConflictDetails, translateErrorMessage,
} from "./ui";

type SettingsTab = "runtime" | "retention" | "routing";

const settingsTabs: { key: SettingsTab; label: string }[] = [
  { key: "runtime", label: "运行与日志" },
  { key: "retention", label: "留存与清理" },
  { key: "routing", label: "目录与路由" },
];

function parseSettingsTab(searchStr: string): SettingsTab | undefined {
  const params = new URLSearchParams(searchStr.startsWith("?") ? searchStr.slice(1) : searchStr);
  const raw = readQueryParam(params, "tab").toLowerCase();
  if (raw === "runtime" || raw === "retention" || raw === "routing") {
    return raw;
  }
  return undefined;
}

const TAB_GROUPS: Record<SettingsTab, SystemSettingsGroupKey[]> = {
  runtime: [],
  retention: ["observation", "cleanup"],
  routing: ["catalog", "health", "lifetimes"],
};

const ALL_GROUPS: SystemSettingsGroupKey[] = ["observation", "cleanup", "catalog", "health", "lifetimes"];

type DurationUnit = "day" | "hour" | "min" | "sec";

const DURATION_UNITS: Record<DurationUnit, { label: string; seconds: number }> = {
  day: { label: "天", seconds: 86_400 },
  hour: { label: "小时", seconds: 3_600 },
  min: { label: "分钟", seconds: 60 },
  sec: { label: "秒", seconds: 1 },
};

const LOG_LEVEL_OPTIONS: { value: LogLevel; label: string; tone: "neutral" | "good" | "warn" | "danger" }[] = [
  { value: "debug", label: "DEBUG（调试）", tone: "warn" },
  { value: "info", label: "INFO（常规）", tone: "good" },
  { value: "warn", label: "WARN（警告）", tone: "warn" },
  { value: "error", label: "ERROR（错误）", tone: "danger" },
];

const LOG_DURATION_PRESETS: { label: string; sec: number }[] = [
  { label: "15 分钟", sec: 900 },
  { label: "30 分钟", sec: 1800 },
  { label: "1 小时", sec: 3600 },
  { label: "重启前保持", sec: 0 },
];

function normalizeLogLevel(level?: string): LogLevel {
  const normalized = (level ?? "").toLowerCase();
  if (normalized === "debug" || normalized === "info" || normalized === "warn" || normalized === "error") {
    return normalized;
  }
  return "info";
}

function logLevelBadgeMeta(level?: string): { label: string; tone: "neutral" | "good" | "warn" | "danger" } {
  const normalized = (level ?? "").toLowerCase();
  const matched = LOG_LEVEL_OPTIONS.find((opt) => opt.value === normalized);
  if (matched) return { label: matched.value.toUpperCase(), tone: matched.tone };
  return { label: level ? level.toUpperCase() : "—", tone: "neutral" };
}

function formatEngineLabel(engine?: string): string {
  const lower = (engine ?? "").toLowerCase();
  if (lower === "sqlite" || lower === "sqlite3") return "SQLite";
  if (lower === "postgres" || lower === "postgresql") return "PostgreSQL";
  return engine || "—";
}

function formatCompactDuration(seconds?: number): string {
  if (seconds == null || !Number.isFinite(seconds) || seconds < 0) return "—";
  const total = Math.floor(seconds);
  if (total < 60) return `${total} 秒`;
  const days = Math.floor(total / 86_400);
  const hours = Math.floor((total % 86_400) / 3_600);
  const mins = Math.floor((total % 3_600) / 60);
  const secs = total % 60;
  const parts: string[] = [];
  if (days > 0) parts.push(`${days} 天`);
  if (hours > 0) parts.push(`${hours} 小时`);
  if (mins > 0 && parts.length < 2) parts.push(`${mins} 分钟`);
  if (secs > 0 && parts.length < 2 && days === 0 && hours === 0) parts.push(`${secs} 秒`);
  return parts.join(" ");
}

function formatMsLabel(ms?: number): string | undefined {
  if (ms == null || !Number.isFinite(ms) || ms < 1000) return undefined;
  if (ms % 1000 === 0) return `折合 ${formatSecondsLabel(ms / 1000)}`;
  if (ms < 60_000) {
    const sec = (ms / 1000).toFixed(2).replace(/\.?0+$/, "");
    return `折合 ${sec} 秒`;
  }
  const mins = Math.floor(ms / 60_000);
  const remSec = ((ms % 60_000) / 1000).toFixed(1).replace(/\.0$/, "");
  return `折合 ${mins} 分钟 ${remSec} 秒`;
}

function bestUnitForSeconds(sec: number, allowed: DurationUnit[]): DurationUnit {
  if (sec > 0) {
    for (const unit of allowed) {
      const factor = DURATION_UNITS[unit].seconds;
      if (sec >= factor && sec % factor === 0) return unit;
    }
    for (const unit of allowed) {
      const factor = DURATION_UNITS[unit].seconds;
      if (sec >= factor) return unit;
    }
  }
  return allowed[allowed.length - 1] ?? "sec";
}

function formatAmountForUnit(sec: number, unit: DurationUnit): string {
  if (!Number.isFinite(sec)) return "";
  const raw = sec / DURATION_UNITS[unit].seconds;
  return Number.isInteger(raw) ? String(raw) : Number(raw.toFixed(3)).toString();
}

function cloneSettings(s: SystemSettings): SystemSettings {
  return {
    observation: { ...s.observation },
    cleanup: { ...s.cleanup },
    catalog: { ...s.catalog },
    health: { ...s.health },
    lifetimes: { ...s.lifetimes },
  };
}

function tabForFieldPath(field?: string): SettingsTab | undefined {
  if (!field) return undefined;
  const group = field.split(".")[0];
  if (group === "observation" || group === "cleanup") return "retention";
  if (group === "catalog" || group === "health" || group === "lifetimes") return "routing";
  return undefined;
}

function rateToPercent(rate: number): number {
  return Math.round(rate * 10_000) / 100;
}

function percentToRate(pct: number): number {
  return Math.round(pct * 100) / 10_000;
}

function validateSettingsDraft(
  draft: SystemSettings,
  dirtyGroups: SystemSettingsGroupKey[],
): { field: string; message: string } | undefined {
  const checks: { group: SystemSettingsGroupKey; field: string; value: number; min: number; max: number; label: string }[] = [
    { group: "observation", field: "observation.main_ttl_sec", value: draft.observation.main_ttl_sec, min: 1, max: 31_536_000, label: "主记录保留时长（1 秒 – 365 天）" },
    { group: "observation", field: "observation.diagnostic_ttl_sec", value: draft.observation.diagnostic_ttl_sec, min: 1, max: 31_536_000, label: "诊断文本保留时长（1 秒 – 365 天）" },
    { group: "observation", field: "observation.rollup_5m_ttl_sec", value: draft.observation.rollup_5m_ttl_sec, min: 3_600, max: 2_592_000, label: "5 分钟趋势统计保留时长（1 小时 – 30 天）" },
    { group: "observation", field: "observation.rollup_1h_ttl_sec", value: draft.observation.rollup_1h_ttl_sec, min: 86_400, max: 31_536_000, label: "1 小时趋势统计保留时长（1 天 – 365 天）" },
    { group: "observation", field: "observation.max_groups", value: draft.observation.max_groups, min: 1, max: 1_000_000, label: "最大主记录条数（1 – 1,000,000）" },
    { group: "cleanup", field: "cleanup.observation_reclaim_interval_sec", value: draft.cleanup.observation_reclaim_interval_sec, min: 10, max: 86_400, label: "过期观测清理间隔（10 秒 – 24 小时）" },
    { group: "cleanup", field: "cleanup.responses_cleanup_interval_sec", value: draft.cleanup.responses_cleanup_interval_sec, min: 60, max: 86_400, label: "Responses 续接绑定清理间隔（1 分钟 – 24 小时）" },
    { group: "cleanup", field: "cleanup.expired_admin_token_retention_days", value: draft.cleanup.expired_admin_token_retention_days, min: 0, max: 3650, label: "已失效管理令牌保留天数（0 – 3650 天）" },
    { group: "catalog", field: "catalog.models_dev_refresh_interval_sec", value: draft.catalog.models_dev_refresh_interval_sec, min: 300, max: 604_800, label: "Models.dev 刷新间隔（5 分钟 – 7 天）" },
    { group: "catalog", field: "catalog.upstream_refresh_interval_sec", value: draft.catalog.upstream_refresh_interval_sec, min: 300, max: 604_800, label: "上游凭据目录刷新间隔（5 分钟 – 7 天）" },
    { group: "health", field: "health.short_window_sec", value: draft.health.short_window_sec, min: 10, max: 600, label: "短窗口时长（10 – 600 秒）" },
    { group: "health", field: "health.degraded_min_samples", value: draft.health.degraded_min_samples, min: 1, max: 100, label: "降级最小样本数（1 – 100）" },
    { group: "health", field: "health.degraded_error_rate", value: draft.health.degraded_error_rate, min: 0.05, max: 1, label: "异常错误率红线（5% – 100%）" },
    { group: "health", field: "health.degraded_ttfb_ms", value: draft.health.degraded_ttfb_ms, min: 500, max: 300_000, label: "慢首包 TTFB 红线（500 – 300,000 毫秒）" },
    { group: "health", field: "health.cooldown_max_escalation_sec", value: draft.health.cooldown_max_escalation_sec, min: 10, max: 86_400, label: "冷却阶梯上限（10 秒 – 24 小时）" },
    { group: "lifetimes", field: "lifetimes.admin_session_ttl_sec", value: draft.lifetimes.admin_session_ttl_sec, min: 300, max: 2_592_000, label: "管理账号登录会话有效期（5 分钟 – 30 天）" },
    { group: "lifetimes", field: "lifetimes.soft_affinity_ttl_sec", value: draft.lifetimes.soft_affinity_ttl_sec, min: 60, max: 86_400, label: "客户会话软粘性时长（1 分钟 – 24 小时）" },
    { group: "lifetimes", field: "lifetimes.response_binding_ttl_sec", value: draft.lifetimes.response_binding_ttl_sec, min: 60, max: 604_800, label: "Responses 续接绑定保留时长（1 分钟 – 7 天）" },
    { group: "lifetimes", field: "lifetimes.response_binding_max_entries", value: draft.lifetimes.response_binding_max_entries, min: 1000, max: 1_000_000, label: "Responses 续接绑定最大条数（1,000 – 1,000,000）" },
    { group: "lifetimes", field: "lifetimes.recovery_memory_ttl_sec", value: draft.lifetimes.recovery_memory_ttl_sec, min: 60, max: 86_400, label: "策略恢复记忆时长（1 分钟 – 24 小时）" },
  ];

  const dirtySet = new Set(dirtyGroups);
  for (const check of checks) {
    if (!dirtySet.has(check.group)) continue;
    if (!Number.isFinite(check.value) || check.value < check.min || check.value > check.max) {
      return { field: check.field, message: `${check.label}超出有效范围。` };
    }
  }
  return undefined;
}

function EnvLockBadge({ env }: { env?: string }) {
  if (!env) return null;
  return (
    <Badge tone="warn" dot={false} className="font-mono text-[11px]" title={`由环境变量 ${env} 锁定，修改环境变量并重启服务后生效`}>
      <Lock size={11} aria-hidden />环境变量锁定：{env}
    </Badge>
  );
}

function DurationSecField({
  label,
  helpTip,
  fieldPath,
  value,
  minSec,
  maxSec,
  units = ["day", "hour", "min", "sec"],
  presets,
  envLock,
  hint,
  error,
  disabled = false,
  onChange,
}: {
  label: string;
  helpTip?: string;
  fieldPath: string;
  value: number;
  minSec: number;
  maxSec: number;
  units?: DurationUnit[];
  presets?: { label: string; sec: number }[];
  envLock?: string;
  hint?: string;
  error?: string;
  disabled?: boolean;
  onChange: (sec: number) => void;
}) {
  const inputId = useId();
  const [unit, setUnit] = useState<DurationUnit>(() => bestUnitForSeconds(value, units));
  const [rawText, setRawText] = useState<string>(() => formatAmountForUnit(value, bestUnitForSeconds(value, units)));
  const lastCommittedRef = useRef<number>(value);

  useEffect(() => {
    if (value !== lastCommittedRef.current) {
      lastCommittedRef.current = value;
      const preferred = bestUnitForSeconds(value, units);
      setUnit(preferred);
      setRawText(formatAmountForUnit(value, preferred));
    }
  }, [value, units]);

  const locked = Boolean(envLock);
  const isDisabled = disabled || locked;
  const outOfRange = Number.isFinite(value) && (value < minSec || value > maxSec);
  const rangeError = outOfRange
    ? `有效范围：${formatSecondsLabel(minSec)} – ${formatSecondsLabel(maxSec)}。`
    : undefined;
  const effectiveError = error ?? rangeError;
  const formattedLabel = formatSecondsLabel(value);
  const currentInputLabel = `${rawText.trim()} ${DURATION_UNITS[unit].label}`;
  const showConversion = Number.isFinite(value) && formattedLabel !== currentInputLabel;

  return (
    <div className="field">
      <div className="flex flex-wrap items-center justify-between gap-1.5">
        <span className="inline-flex items-center gap-1">
          <label htmlFor={inputId}>{label}</label>
          {helpTip && <HelpTip text={helpTip} />}
        </span>
        <EnvLockBadge env={envLock} />
      </div>
      <div className="flex min-w-0 items-center gap-2">
        <input
          id={inputId}
          type="number"
          step="any"
          min={0}
          data-field={fieldPath}
          className="mono-num min-w-0 flex-1"
          disabled={isDisabled}
          aria-invalid={!!effectiveError || undefined}
          value={rawText}
          onChange={(event) => {
            const nextRaw = event.target.value;
            setRawText(nextRaw);
            const parsed = Number(nextRaw);
            if (nextRaw.trim() !== "" && Number.isFinite(parsed) && parsed >= 0) {
              const sec = Math.round(parsed * DURATION_UNITS[unit].seconds);
              lastCommittedRef.current = sec;
              onChange(sec);
            }
          }}
          onBlur={() => {
            if (rawText.trim() === "" || !Number.isFinite(Number(rawText))) {
              setRawText(formatAmountForUnit(value, unit));
            }
          }}
        />
        <select
          aria-label={`${label}单位`}
          className="w-24 shrink-0"
          disabled={isDisabled}
          value={unit}
          onChange={(event) => {
            const nextUnit = event.target.value as DurationUnit;
            setUnit(nextUnit);
            setRawText(formatAmountForUnit(value, nextUnit));
          }}
        >
          {units.map((u) => (
            <option key={u} value={u}>{DURATION_UNITS[u].label}</option>
          ))}
        </select>
      </div>
      {(showConversion || (presets && presets.length > 0)) && (
        <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-xs text-muted-foreground">
          {showConversion ? <span className="mono-num">折合 {formattedLabel}</span> : <span />}
          {presets && presets.length > 0 && (
            <div className="flex flex-wrap items-center gap-1">
              {presets.map((preset) => {
                const active = value === preset.sec;
                return (
                  <button
                    key={preset.sec}
                    type="button"
                    disabled={isDisabled}
                    className={
                      "mono-num rounded-md border px-1.5 py-0.5 text-[11px] transition-colors " +
                      (active
                        ? "border-[var(--good-border)] bg-[var(--brand-soft)] font-semibold text-[var(--good-fg)]"
                        : "border-border bg-card text-muted-foreground hover:bg-muted hover:text-foreground")
                    }
                    onClick={() => {
                      const nextUnit = bestUnitForSeconds(preset.sec, units);
                      setUnit(nextUnit);
                      setRawText(formatAmountForUnit(preset.sec, nextUnit));
                      lastCommittedRef.current = preset.sec;
                      onChange(preset.sec);
                    }}
                  >
                    {preset.label}
                  </button>
                );
              })}
            </div>
          )}
        </div>
      )}
      {effectiveError ? (
        <span role="alert" className="field-error">{effectiveError}</span>
      ) : hint ? (
        <small>{hint}</small>
      ) : null}
    </div>
  );
}

function IntegerSettingField({
  label,
  helpTip,
  fieldPath,
  value,
  min,
  max,
  step = 1,
  unitSuffix,
  preview,
  presets,
  envLock,
  hint,
  error,
  disabled = false,
  onChange,
}: {
  label: string;
  helpTip?: string;
  fieldPath: string;
  value: number;
  min: number;
  max: number;
  step?: number;
  unitSuffix?: string;
  preview?: string;
  presets?: { label: string; value: number }[];
  envLock?: string;
  hint?: string;
  error?: string;
  disabled?: boolean;
  onChange: (val: number) => void;
}) {
  const inputId = useId();
  const [rawText, setRawText] = useState<string>(() => String(value));
  const lastCommittedRef = useRef<number>(value);

  useEffect(() => {
    if (value !== lastCommittedRef.current) {
      lastCommittedRef.current = value;
      setRawText(String(value));
    }
  }, [value]);

  const locked = Boolean(envLock);
  const isDisabled = disabled || locked;
  const outOfRange = Number.isFinite(value) && (value < min || value > max);
  const rangeError = outOfRange
    ? `有效范围：${min.toLocaleString("en-US")} – ${max.toLocaleString("en-US")}${unitSuffix ? ` ${unitSuffix}` : ""}。`
    : undefined;
  const effectiveError = error ?? rangeError;

  return (
    <div className="field">
      <div className="flex flex-wrap items-center justify-between gap-1.5">
        <span className="inline-flex items-center gap-1">
          <label htmlFor={inputId}>{label}</label>
          {helpTip && <HelpTip text={helpTip} />}
        </span>
        <EnvLockBadge env={envLock} />
      </div>
      <div className="flex min-w-0 items-center gap-2">
        <input
          id={inputId}
          type="number"
          min={min}
          max={max}
          step={step}
          data-field={fieldPath}
          className="mono-num min-w-0 flex-1"
          disabled={isDisabled}
          aria-invalid={!!effectiveError || undefined}
          value={rawText}
          onChange={(event) => {
            const nextRaw = event.target.value;
            setRawText(nextRaw);
            const parsed = Number(nextRaw);
            if (nextRaw.trim() !== "" && Number.isFinite(parsed)) {
              const rounded = Math.trunc(parsed);
              lastCommittedRef.current = rounded;
              onChange(rounded);
            }
          }}
          onBlur={() => {
            if (rawText.trim() === "" || !Number.isFinite(Number(rawText))) {
              setRawText(String(value));
            }
          }}
        />
        {unitSuffix && <span className="shrink-0 text-xs text-muted-foreground">{unitSuffix}</span>}
      </div>
      {(preview || (presets && presets.length > 0)) && (
        <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-xs text-muted-foreground">
          {preview ? <span className="mono-num">{preview}</span> : <span />}
          {presets && presets.length > 0 && (
            <div className="flex flex-wrap items-center gap-1">
              {presets.map((preset) => {
                const active = value === preset.value;
                return (
                  <button
                    key={preset.value}
                    type="button"
                    disabled={isDisabled}
                    className={
                      "mono-num rounded-md border px-1.5 py-0.5 text-[11px] transition-colors " +
                      (active
                        ? "border-[var(--good-border)] bg-[var(--brand-soft)] font-semibold text-[var(--good-fg)]"
                        : "border-border bg-card text-muted-foreground hover:bg-muted hover:text-foreground")
                    }
                    onClick={() => {
                      setRawText(String(preset.value));
                      lastCommittedRef.current = preset.value;
                      onChange(preset.value);
                    }}
                  >
                    {preset.label}
                  </button>
                );
              })}
            </div>
          )}
        </div>
      )}
      {effectiveError ? (
        <span role="alert" className="field-error">{effectiveError}</span>
      ) : hint ? (
        <small>{hint}</small>
      ) : null}
    </div>
  );
}

function ErrorRatePercentField({
  value,
  envLock,
  error,
  disabled = false,
  onChange,
}: {
  value: number;
  envLock?: string;
  error?: string;
  disabled?: boolean;
  onChange: (rate: number) => void;
}) {
  const inputId = useId();
  const [rawText, setRawText] = useState<string>(() => String(rateToPercent(value)));
  const lastCommittedRef = useRef<number>(value);

  useEffect(() => {
    if (value !== lastCommittedRef.current) {
      lastCommittedRef.current = value;
      setRawText(String(rateToPercent(value)));
    }
  }, [value]);

  const locked = Boolean(envLock);
  const isDisabled = disabled || locked;
  const outOfRange = !Number.isFinite(value) || value < 0.05 || value > 1;
  const effectiveError = error ?? (outOfRange ? "有效范围：5% – 100%。" : undefined);
  const presets = [
    { label: "25%", rate: 0.25 },
    { label: "50%", rate: 0.5 },
    { label: "75%", rate: 0.75 },
  ];

  return (
    <div className="field">
      <div className="flex flex-wrap items-center justify-between gap-1.5">
        <label htmlFor={inputId}>异常错误率红线</label>
        <EnvLockBadge env={envLock} />
      </div>
      <div className="flex min-w-0 items-center gap-2">
        <input
          id={inputId}
          type="number"
          min={5}
          max={100}
          step={1}
          data-field="health.degraded_error_rate"
          className="mono-num min-w-0 flex-1"
          disabled={isDisabled}
          aria-invalid={!!effectiveError || undefined}
          value={rawText}
          onChange={(event) => {
            const nextRaw = event.target.value;
            setRawText(nextRaw);
            const parsed = Number(nextRaw);
            if (nextRaw.trim() !== "" && Number.isFinite(parsed)) {
              const rate = percentToRate(parsed);
              lastCommittedRef.current = rate;
              onChange(rate);
            }
          }}
          onBlur={() => {
            if (rawText.trim() === "" || !Number.isFinite(Number(rawText))) {
              setRawText(String(rateToPercent(value)));
            }
          }}
        />
        <span className="shrink-0 font-mono text-xs text-muted-foreground">%</span>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 text-xs text-muted-foreground">
        <span>短窗口错误率达到该比例时标记为降级</span>
        <div className="flex flex-wrap items-center gap-1">
          {presets.map((preset) => {
            const active = Math.abs(value - preset.rate) < 0.0001;
            return (
              <button
                key={preset.rate}
                type="button"
                disabled={isDisabled}
                className={
                  "mono-num rounded-md border px-1.5 py-0.5 text-[11px] transition-colors " +
                  (active
                    ? "border-[var(--good-border)] bg-[var(--brand-soft)] font-semibold text-[var(--good-fg)]"
                    : "border-border bg-card text-muted-foreground hover:bg-muted hover:text-foreground")
                }
                onClick={() => {
                  setRawText(String(rateToPercent(preset.rate)));
                  lastCommittedRef.current = preset.rate;
                  onChange(preset.rate);
                }}
              >
                {preset.label}
              </button>
            );
          })}
        </div>
      </div>
      {effectiveError && <span role="alert" className="field-error">{effectiveError}</span>}
    </div>
  );
}

function MetricTile({
  label,
  value,
  sub,
  tone,
}: {
  label: string;
  value: string;
  sub?: string;
  tone?: "good" | "warn" | "danger";
}) {
  const valueStyle = tone === "danger"
    ? { color: "var(--danger-fg)" }
    : tone === "warn"
      ? { color: "var(--warn-fg)" }
      : tone === "good"
        ? { color: "var(--good-fg)" }
        : undefined;
  return (
    <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2.5">
      <div className="text-[11.5px] text-muted-foreground">{label}</div>
      <div className="mono-num mt-1 text-sm font-semibold text-foreground" style={valueStyle}>
        {value}
      </div>
      {sub && <div className="mono-num mt-0.5 text-[11px] text-muted-foreground">{sub}</div>}
    </div>
  );
}

function RuntimeLoggingPanel({
  logging,
  onUpdated,
}: {
  logging: RuntimeLogging;
  onUpdated: (next: RuntimeLogging) => void;
}) {
  const logOp = useOperation<SetRuntimeLogLevelResponse>();
  const problemModal = useProblemModal(logOp.error);
  const [level, setLevel] = useState<LogLevel>(() => normalizeLogLevel(logging.current_level));
  const [durationSec, setDurationSec] = useState<number>(1800);
  const [nowMs, setNowMs] = useState<number>(() => Date.now());
  const revertTriggeredRef = useRef<string | undefined>(undefined);
  const queryClient = useQueryClient();

  useEffect(() => {
    setLevel(normalizeLogLevel(logging.current_level));
  }, [logging.current_level]);

  const revertMs = logging.revert_at ? Date.parse(logging.revert_at) : Number.NaN;
  const hasActiveRevert = Number.isFinite(revertMs) && revertMs > nowMs;
  const remainingSec = hasActiveRevert ? Math.max(0, Math.ceil((revertMs - nowMs) / 1000)) : 0;

  useEffect(() => {
    if (!logging.revert_at || !Number.isFinite(revertMs)) return;
    if (revertMs <= Date.now()) {
      if (revertTriggeredRef.current !== logging.revert_at) {
        revertTriggeredRef.current = logging.revert_at;
        void queryClient.invalidateQueries({ queryKey: ["system-overview"] });
      }
      return;
    }
    const timer = window.setInterval(() => {
      const current = Date.now();
      setNowMs(current);
      if (current >= revertMs && revertTriggeredRef.current !== logging.revert_at) {
        revertTriggeredRef.current = logging.revert_at;
        void queryClient.invalidateQueries({ queryKey: ["system-overview"] });
      }
    }, 1000);
    return () => window.clearInterval(timer);
  }, [logging.revert_at, revertMs, queryClient]);

  const isDefault = logging.current_level === logging.startup_level && !hasActiveRevert;
  const currentMeta = logLevelBadgeMeta(logging.current_level);
  const startupMeta = logLevelBadgeMeta(logging.startup_level);
  const selectingStartup = level === logging.startup_level;

  function applyLevel(targetLevel: LogLevel, targetDuration: number, isReset = false) {
    void logOp.run(
      () => setRuntimeLogLevel({ level: targetLevel, duration_sec: targetLevel === logging.startup_level ? 0 : targetDuration }),
      async (res) => {
        onUpdated(res.logging);
        setLevel(normalizeLogLevel(res.logging.current_level));
        toast.success(
          isReset
            ? `已恢复启动默认日志级别（${res.logging.current_level.toUpperCase()}）`
            : `日志级别已切换为 ${res.logging.current_level.toUpperCase()}`,
          {
            description: res.logging.revert_at
              ? `将在 ${formatSecondsLabel(targetDuration)} 后自动恢复为 ${res.logging.startup_level.toUpperCase()}。`
              : "仅当前进程生效，重启后恢复启动默认。",
            dedupeKey: "runtime-log-level",
          },
        );
        await queryClient.invalidateQueries({ queryKey: ["system-overview"] });
      },
      (err) => {
        if (!classifyBlockingProblem(err)) {
          notifyError(err, { title: isReset ? "恢复默认日志级别失败" : "切换日志级别失败", dedupeKey: "runtime-log-level-err" });
        }
      },
    );
  }

  return (
    <Panel
      title="临时日志级别"
      description="仅当前进程生效，重启后恢复启动默认级别。"
      actions={
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge tone={logging.current_level !== logging.startup_level ? "warn" : currentMeta.tone}>
            当前：{currentMeta.label}
          </Badge>
          <Badge tone="neutral" dot={false}>
            启动默认：{startupMeta.label}
          </Badge>
          <Badge tone="neutral" dot={false} className="font-mono">
            {logging.format || "text"}{logging.add_source ? " · 含源码位置" : ""}
          </Badge>
        </div>
      }
    >
      <ProblemModal
        error={logOp.error}
        open={problemModal.open}
        onDismiss={problemModal.dismiss}
        onReload={() => void queryClient.invalidateQueries({ queryKey: ["system-overview"] })}
      />
      <div className="form">
        {hasActiveRevert && logging.revert_at && (
          <div role="status" className="notice notice-warn">
            <Terminal size={16} />
            <div>
              <strong>临时级别生效中，剩余 {formatCompactDuration(remainingSec)} 后自动恢复</strong>
              <p className="text-xs">
                将于 <DateTime value={logging.revert_at} /> 恢复为启动默认级别 <code>{logging.startup_level.toUpperCase()}</code>。
              </p>
            </div>
          </div>
        )}

        <div className="form-grid">
          <Field label="目标日志级别">
            <select
              aria-label="目标日志级别"
              disabled={logOp.busy}
              value={level}
              onChange={(event) => setLevel(normalizeLogLevel(event.target.value))}
            >
              {LOG_LEVEL_OPTIONS.map((opt) => (
                <option key={opt.value} value={opt.value}>
                  {opt.label}{opt.value === logging.startup_level ? " · 启动默认" : ""}
                </option>
              ))}
            </select>
          </Field>

          <div className="field">
            <span>生效时长</span>
            <div className="flex flex-wrap gap-1.5" role="radiogroup" aria-label="日志级别生效时长">
              {LOG_DURATION_PRESETS.map((preset) => {
                const active = !selectingStartup && durationSec === preset.sec;
                return (
                  <button
                    key={preset.sec}
                    type="button"
                    role="radio"
                    aria-checked={active}
                    disabled={logOp.busy || selectingStartup}
                    className="catalog-picker-chip"
                    data-active={active || undefined}
                    onClick={() => setDurationSec(preset.sec)}
                  >
                    {preset.label}
                  </button>
                );
              })}
            </div>
            <small>
              {selectingStartup
                ? "与启动默认级别一致，应用后立即清除自动恢复计时。"
                : durationSec > 0
                  ? `到期后自动恢复为 ${logging.startup_level.toUpperCase()}，避免排障后遗留高频调试日志。`
                  : "持续生效直至下次手动调整或服务重启。"}
            </small>
          </div>
        </div>

        <div className="form-actions">
          <Button
            variant="default"
            disabled={logOp.busy || (selectingStartup && isDefault)}
            onClick={() => applyLevel(level, durationSec, false)}
          >
            {logOp.busy ? "正在应用…" : "应用级别"}
          </Button>
          <Button
            variant="outline"
            disabled={logOp.busy || isDefault}
            onClick={() => applyLevel(normalizeLogLevel(logging.startup_level), 0, true)}
          >
            <RotateCcw size={13} />恢复默认
          </Button>
        </div>
      </div>
    </Panel>
  );
}

export function SystemSettingsPage() {
  const queryClient = useQueryClient();
  const settingsQuery = useQuery(systemSettingsQuery);
  const overviewQuery = useQuery(systemOverviewQuery);
  const pathname = useRouterState({ select: (state) => state.location.pathname });
  const searchStr = useRouterState({ select: (state) => state.location.searchStr });
  const isCurrentPage = isCategoryPathname(pathname, "settings");
  const lastSearchRef = useRef(searchStr);

  const [tab, setTab] = useState<SettingsTab>(() => parseSettingsTab(searchStr) ?? "runtime");
  const [baseline, setBaseline] = useState<SystemSettingsResponse>();
  const [draft, setDraft] = useState<SystemSettings>();
  const [observed, setObserved] = useState<SystemSettingsResponse>();
  const [readingSettings, setReadingSettings] = useState(false);
  const [clientError, setClientError] = useState<{ field: string; message: string }>();
  const [dismissedError, setDismissedError] = useState<Error>();
  const [runningCleanup, setRunningCleanup] = useState<MaintenanceCleanupAction>();

  const [clearScope, setClearScope] = useState<ClearObservationsScope>("text");
  const [clearUntil, setClearUntil] = useState("");
  const [includeRollups, setIncludeRollups] = useState(false);

  const saveOp = useOperation<SystemSettingsPatchResponse>();
  const cleanupOp = useOperation<MaintenanceCleanupResult>();
  const clearOp = useOperation<ClearObservationsResult>();

  const saveProblemModal = useProblemModal(saveOp.error);
  const cleanupProblemModal = useProblemModal(cleanupOp.error);
  const clearProblemModal = useProblemModal(clearOp.error);
  const formRef = useRef<HTMLFormElement>(null);
  const formId = "system-settings-form";

  useEffect(() => {
    if (!isCurrentPage) return;
    if (searchStr === lastSearchRef.current) return;
    lastSearchRef.current = searchStr;
    const nextTab = parseSettingsTab(searchStr);
    if (nextTab) setTab(nextTab);
  }, [isCurrentPage, searchStr]);

  const envLocks = useMemo(() => baseline?.env_locks ?? {}, [baseline]);
  const hasEnvLocks = useMemo(() => Object.values(envLocks).some(Boolean), [envLocks]);
  const retentionState = baseline?.retention_state ?? {};

  const dirtyGroups = useMemo<SystemSettingsGroupKey[]>(() => {
    if (!baseline || !draft) return [];
    return ALL_GROUPS.filter((group) => JSON.stringify(draft[group]) !== JSON.stringify(baseline.item[group]));
  }, [baseline, draft]);

  const dirtyGroupSet = useMemo(() => new Set(dirtyGroups), [dirtyGroups]);
  const anyDirty = dirtyGroups.length > 0;
  const anyDirtyRef = useRef(false);
  anyDirtyRef.current = anyDirty;

  // Sync baseline & draft from server on initial load or when clean; only refresh retention_state if user has unsaved edits.
  useEffect(() => {
    if (!settingsQuery.data) return;
    setBaseline((prev) => {
      if (!prev) {
        setDraft(cloneSettings(settingsQuery.data.item));
        return settingsQuery.data;
      }
      if (!anyDirtyRef.current && !observed) {
        setDraft(cloneSettings(settingsQuery.data.item));
        return settingsQuery.data;
      }
      return { ...prev, retention_state: settingsQuery.data.retention_state };
    });
  }, [settingsQuery.data, observed]);

  const isTabDirty = (target: SettingsTab) =>
    TAB_GROUPS[target].some((group) => dirtyGroupSet.has(group));

  const isCurrentTabAtDefaults = useMemo(() => {
    if (!baseline || !draft) return true;
    const groups = TAB_GROUPS[tab];
    if (!groups.length) return true;
    for (const group of groups) {
      const defGroup = baseline.defaults[group] as unknown as Record<string, unknown>;
      const draftGroup = draft[group] as unknown as Record<string, unknown>;
      for (const key of Object.keys(defGroup)) {
        if (envLocks[`${group}.${key}`]) continue;
        if (JSON.stringify(draftGroup[key]) !== JSON.stringify(defGroup[key])) {
          return false;
        }
      }
    }
    return true;
  }, [baseline, draft, tab, envLocks]);

  const activeServerError = saveOp.error && saveOp.error !== dismissedError ? saveOp.error : undefined;
  const serverProblem = activeServerError instanceof APIError ? activeServerError.problem : undefined;
  const isFieldError = !!(serverProblem?.field || serverProblem?.code === "invalid_input");
  const showSaveInlineError = !!saveOp.error && (isFieldError || (!!saveProblemModal.kind && !saveProblemModal.open));

  // Focus & jump to tab on server or client field error
  useEffect(() => {
    const targetField = clientError?.field ?? serverProblem?.field;
    if (!targetField) return;
    const targetTab = tabForFieldPath(targetField);
    if (targetTab && targetTab !== tab) {
      setTab(targetTab);
    }
    const timer = window.setTimeout(() => {
      const el = formRef.current?.querySelector<HTMLElement>(`[data-field="${targetField}"]`);
      el?.focus();
    }, 30);
    return () => window.clearTimeout(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [clientError, serverProblem]);

  function fieldError(path: string): string | undefined {
    if (clientError?.field === path) return clientError.message;
    if (serverProblem?.field === path) {
      const parsed = parseConflictDetails(serverProblem.details);
      if (parsed?.reason === "env_locked") {
        return parsed.env
          ? `该项已由环境变量 ${parsed.env} 锁定，不可在线修改。`
          : "该项已由环境变量锁定，不可在线修改。";
      }
      return translateErrorMessage(serverProblem.message) || "该项取值无效，请检查后重试。";
    }
    return undefined;
  }

  function updateGroup<K extends SystemSettingsGroupKey>(
    group: K,
    patch: Partial<SystemSettings[K]>,
  ) {
    setClientError(undefined);
    if (saveOp.error) setDismissedError(saveOp.error);
    setDraft((prev) => (prev ? { ...prev, [group]: { ...prev[group], ...patch } } : prev));
  }

  function installServerSettings(data: SystemSettingsResponse) {
    setBaseline(data);
    setDraft(cloneSettings(data.item));
    setObserved(undefined);
    setClientError(undefined);
    saveOp.clearError();
  }

  async function refreshSettings(discardDraft = false) {
    setReadingSettings(true);
    try {
      const res = await settingsQuery.refetch();
      if (res.isError) throw res.error;
      const latest = res.data;
      if (!latest) return;
      if (discardDraft || !anyDirty || !draft || JSON.stringify(draft) === JSON.stringify(latest.item)) {
        installServerSettings(latest);
      } else {
        setObserved(latest);
      }
    } catch (err) {
      notifyError(err instanceof Error ? err : new Error(String(err)), {
        title: "读取系统设置失败",
        dedupeKey: "system-settings-read-err",
      });
    } finally {
      setReadingSettings(false);
    }
  }

  async function refreshAll() {
    const [overviewRes] = await Promise.all([
      overviewQuery.refetch(),
      refreshSettings(false),
    ]);
    if (overviewRes.isSuccess) clearOp.clearError();
  }

  function restoreTabDefaults() {
    if (!baseline || !draft) return;
    const groups = TAB_GROUPS[tab];
    if (!groups.length) return;
    const next = cloneSettings(draft);
    let changed = false;
    let skippedLocked = 0;

    for (const group of groups) {
      const defGroup = baseline.defaults[group] as unknown as Record<string, unknown>;
      const curGroup = next[group] as unknown as Record<string, unknown>;
      for (const key of Object.keys(defGroup)) {
        const path = `${group}.${key}`;
        if (envLocks[path]) {
          skippedLocked++;
          continue;
        }
        if (JSON.stringify(curGroup[key]) !== JSON.stringify(defGroup[key])) {
          curGroup[key] = defGroup[key];
          changed = true;
        }
      }
    }

    setClientError(undefined);
    if (saveOp.error) setDismissedError(saveOp.error);
    if (changed) {
      setDraft(next);
      toast.info("已将当前页未锁定项填入默认值", {
        description: skippedLocked > 0
          ? `已自动跳过 ${skippedLocked} 个环境变量锁定项；点击「保存」生效。`
          : "点击底部「保存」后生效。",
        dedupeKey: "settings-restore-defaults",
      });
    } else {
      toast.info("当前页未锁定项已是默认值", { dedupeKey: "settings-restore-defaults" });
    }
  }

  function handleSave() {
    if (!baseline || !draft || !anyDirty || saveOp.busy || saveOp.blocked) return;

    const validation = validateSettingsDraft(draft, dirtyGroups);
    if (validation) {
      setClientError(validation);
      return;
    }

    const patch: SystemSettingsPatch = {};
    for (const group of dirtyGroups) {
      if (group === "observation") {
        patch.observation = { baseline: baseline.marks.observation, value: draft.observation };
      } else if (group === "cleanup") {
        patch.cleanup = { baseline: baseline.marks.cleanup, value: draft.cleanup };
      } else if (group === "catalog") {
        patch.catalog = { baseline: baseline.marks.catalog, value: draft.catalog };
      } else if (group === "health") {
        patch.health = { baseline: baseline.marks.health, value: draft.health };
      } else if (group === "lifetimes") {
        patch.lifetimes = { baseline: baseline.marks.lifetimes, value: draft.lifetimes };
      }
    }

    setClientError(undefined);
    setDismissedError(undefined);
    void saveOp.run(
      () => patchSystemSettings(patch),
      async (res) => {
        const nextBaseline: SystemSettingsResponse = {
          item: res.item,
          defaults: res.defaults,
          marks: res.marks,
          env_locks: res.env_locks,
          retention_state: res.retention_state,
        };
        installServerSettings(nextBaseline);
        queryClient.setQueryData(["system-settings"], nextBaseline);
        notifyMutation({ result: res.result }, { title: "已保存系统设置", dedupeKey: "system-settings-save" });
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ["system-overview"] }),
          queryClient.invalidateQueries({ queryKey: ["runtime-health"] }),
        ]);
      },
      (err) => {
        if (classifyBlockingProblem(err)) return;
        if (err instanceof APIError && (err.problem.field || err.problem.code === "invalid_input")) return;
        notifyError(err, { title: "保存系统设置失败", dedupeKey: "system-settings-save-err" });
      },
    );
  }

  const clearUntilISO = parseLocalToISO(clearUntil);
  const clearUntilDisplay = useMemo(() => {
    if (!clearUntilISO) return "";
    const date = new Date(clearUntilISO);
    return Number.isNaN(date.getTime())
      ? clearUntil.replace("T", " ")
      : date.toLocaleString("zh-CN", { hour12: false });
  }, [clearUntilISO, clearUntil]);
  const clearScopeSummary =
    clearScope === "text"
      ? "仅诊断文本（保留请求与用量主记录）"
      : clearScope === "rollup"
        ? "仅趋势汇总统计（保留请求与尝试明细）"
        : includeRollups
          ? "主记录、关联诊断数据及趋势汇总统计"
          : "主记录及关联诊断数据（仅明细，保留趋势汇总统计）";

  function handleClearObservations() {
    if (!clearUntilISO || clearOp.busy || clearOp.blocked) return;
    void clearOp.run(
      () =>
        clearObservations({
          scope: clearScope,
          until: clearUntilISO,
          ...(clearScope === "main" && includeRollups ? { include_rollups: true } : {}),
        }),
      async (result) => {
        if (result.logical_complete && result.physical_complete) {
          toast.success("历史观测清理完成", {
            description: "记录已在查询中隐藏，存储空间已释放。",
            dedupeKey: "observations-clear",
          });
        } else if (result.logical_complete) {
          toast.success("历史观测清理已生效", {
            description: "记录已在查询中隐藏，后台将继续释放存储空间。",
            dedupeKey: "observations-clear",
          });
        } else {
          toast.warn("历史观测清理已提交", {
            description: "清理进度待核实，请稍后刷新查看。",
            dedupeKey: "observations-clear",
          });
        }
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ["system-overview"] }),
          queryClient.invalidateQueries({ queryKey: ["system-settings"] }),
          queryClient.invalidateQueries({ queryKey: ["observations"] }),
          queryClient.invalidateQueries({ queryKey: ["observation-attempts"] }),
          queryClient.invalidateQueries({ queryKey: ["observation-stats"] }),
          queryClient.invalidateQueries({ queryKey: ["observation-analytics"] }),
        ]);
      },
      (err) => {
        const blocking = classifyBlockingProblem(err);
        const isValidation = err instanceof APIError && err.problem.code === "invalid_input";
        if (!blocking && !isValidation) {
          notifyError(err, { title: "清理历史观测失败", dedupeKey: "observations-clear-err" });
        }
      },
    );
  }

  function handleRunCleanup(action: MaintenanceCleanupAction) {
    setRunningCleanup(action);
    void cleanupOp.run(
      () => runMaintenanceCleanup(action),
      async (res) => {
        setRunningCleanup(undefined);
        switch (res.action) {
          case "observations_trim":
            toast.success(
              res.completed ? "已完成过期观测清理" : "已触发过期观测清理",
              {
                description: res.completed ? "超出保留策略的记录已完成清理并释放空间。" : "部分清理将在后台继续执行。",
                dedupeKey: "maint-cleanup",
              },
            );
            break;
          case "response_bindings":
            toast.success(`已清理 ${res.deleted} 条过期 Responses 续接绑定`, { dedupeKey: "maint-cleanup" });
            break;
          case "admin_tokens":
            toast.success(`已清理 ${res.deleted} 个已失效管理令牌`, { dedupeKey: "maint-cleanup" });
            break;
          case "catalog_orphans":
            toast.success(
              `已清理 ${res.deleted_files} 个孤立缓存文件`,
              {
                description: res.freed_bytes > 0 ? `释放空间 ${formatBytes(res.freed_bytes)}` : undefined,
                dedupeKey: "maint-cleanup",
              },
            );
            break;
          case "sqlite_compact":
            toast.success("SQLite 数据库空间整理完成", {
              description: `${formatBytes(res.before_bytes)} → ${formatBytes(res.after_bytes)}（释放 ${formatBytes(res.freed_bytes)}）`,
              dedupeKey: "maint-cleanup",
            });
            break;
        }
        await Promise.all([
          queryClient.invalidateQueries({ queryKey: ["system-overview"] }),
          queryClient.invalidateQueries({ queryKey: ["system-settings"] }),
        ]);
      },
      (err) => {
        setRunningCleanup(undefined);
        if (!classifyBlockingProblem(err)) {
          notifyError(err, { title: "执行维护操作失败", dedupeKey: "maint-cleanup-err" });
        }
      },
    );
  }

  const overview = overviewQuery.data;
  const runtime = overview?.runtime;
  const storage = overview?.storage;
  const maintenance = overview?.maintenance;
  const totalBlocked = (runtime?.memory.active_cooldowns ?? 0) + (runtime?.memory.active_suspensions ?? 0);
  const isSQLite = (storage?.db_engine ?? runtime?.db_engine ?? "").toLowerCase().startsWith("sqlite");

  const hasRetentionState = Boolean(
    retentionState.main_until ||
    retentionState.text_until ||
    retentionState.text_formed_until ||
    retentionState.rollup_5m_until ||
    retentionState.rollup_1h_until,
  );

  return (
    <>
      <UnsavedChangesGuard dirty={anyDirty} />
      <PageHeader
        title="系统设置"
        description="管理实例运行状态、日志级别、数据留存清理及目录与路由参数。"
        actions={
          <>
            {anyDirty && <Badge tone="warn">有 {dirtyGroups.length} 组未保存修改</Badge>}
            <RefreshButton
              busy={overviewQuery.isFetching || settingsQuery.isFetching || readingSettings}
              onClick={() => void refreshAll()}
              label="刷新"
            />
          </>
        }
      />

      <ProblemModal
        error={saveOp.error}
        open={saveProblemModal.open}
        onDismiss={saveProblemModal.dismiss}
        onReload={
          saveProblemModal.kind === "commit_unknown"
            ? () => void refreshSettings(false)
            : saveProblemModal.kind === "edit_baseline" && !anyDirty
              ? () => void refreshSettings(true)
              : undefined
        }
        onReloadKeepDraft={saveProblemModal.kind === "edit_baseline" && anyDirty ? () => void refreshSettings(false) : undefined}
        onReloadDiscardDraft={saveProblemModal.kind === "edit_baseline" && anyDirty ? () => void refreshSettings(true) : undefined}
      />

      <ProblemModal
        error={cleanupOp.error}
        open={cleanupProblemModal.open}
        onDismiss={cleanupProblemModal.dismiss}
        onReload={() => void overviewQuery.refetch()}
      />

      <ProblemModal
        error={clearOp.error}
        open={clearProblemModal.open}
        onDismiss={clearProblemModal.dismiss}
        onReload={() => void refreshAll()}
      />

      <div className="mb-5 flex flex-wrap items-center justify-between gap-2 border-b border-border">
        <div className="setup-tabs border-b-0" role="tablist" aria-label="系统设置分区">
          {settingsTabs.map((item, index) => {
            const active = tab === item.key;
            const tabDirty = isTabDirty(item.key);
            return (
              <button
                key={item.key}
                type="button"
                role="tab"
                id={`settings-tab-${item.key}`}
                aria-selected={active}
                aria-controls={`settings-panel-${item.key}`}
                tabIndex={active ? 0 : -1}
                className="inline-flex items-center gap-1.5"
                onClick={() => setTab(item.key)}
                onKeyDown={(event) => {
                  if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return;
                  event.preventDefault();
                  const nextIdx = event.key === "Home" ? 0
                    : event.key === "End" ? settingsTabs.length - 1
                    : (index + (event.key === "ArrowRight" ? 1 : -1) + settingsTabs.length) % settingsTabs.length;
                  const nextKey = settingsTabs[nextIdx].key;
                  setTab(nextKey);
                  document.getElementById(`settings-tab-${nextKey}`)?.focus();
                }}
              >
                <span>{item.label}</span>
                {tabDirty && (
                  <span
                    className="inline-block size-1.5 rounded-full"
                    style={{ background: "var(--warn-fg)" }}
                    aria-label="有未保存修改"
                  />
                )}
              </button>
            );
          })}
        </div>

        {tab !== "runtime" && baseline && draft && !isCurrentTabAtDefaults && !anyDirty && (
          <Button
            variant="quiet"
            className="mb-1 !min-h-7.5 !px-2 !py-1 !text-xs"
            disabled={saveOp.busy || readingSettings}
            onClick={restoreTabDefaults}
          >
            <RotateCcw size={12} />恢复当前页默认
          </Button>
        )}
      </div>

      <div className="section-stack">
        {observed && (
          <div className="notice notice-warn">
            <CircleAlert size={16} />
            <div>
              <strong>已读取服务端最新设置，当前页面仍保留您的未保存草稿</strong>
              <p>如需采用服务端最新设置，请确认放弃本地未保存草稿。</p>
              <div className="mt-2.5">
                <Confirm
                  label="放弃草稿并载入最新设置"
                  title="放弃当前未保存草稿"
                  description="当前页面的未保存设置将被丢弃，并替换为服务端最新配置。"
                  confirmLabel="放弃并载入"
                  dangerous={false}
                  onConfirm={() => installServerSettings(observed)}
                />
              </div>
            </div>
          </div>
        )}

        {showSaveInlineError && saveOp.error && (
          <ErrorNotice
            error={saveOp.error}
            reload={saveOp.blocked ? () => void refreshSettings(false) : undefined}
          />
        )}

        {/* TAB 1: 运行与日志 */}
        <div
          role="tabpanel"
          id="settings-panel-runtime"
          aria-labelledby="settings-tab-runtime"
          hidden={tab !== "runtime"}
          className="section-stack"
        >
          <Panel
            title="实例运行概览"
            description="当前进程实时指标与内存占用，重启后运行态计数重置。"
            actions={
              <>
                {runtime && (
                  <Badge tone="neutral" dot={false} className="font-mono">
                    {formatEngineLabel(runtime.db_engine)}
                  </Badge>
                )}
                <RefreshButton
                  busy={overviewQuery.isFetching}
                  onClick={() => void overviewQuery.refetch()}
                  label="刷新"
                />
              </>
            }
          >
            {overviewQuery.isLoading && <Loading />}
            {overviewQuery.error && (
              <div className="p-4">
                <ErrorNotice error={overviewQuery.error} reload={() => void overviewQuery.refetch()} />
              </div>
            )}
            {runtime && (
              <div className="grid gap-4 p-4">
                <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 rounded-[8px] border border-border bg-muted/20 px-3.5 py-2.5 text-xs text-muted-foreground">
                  <span className="inline-flex items-center gap-1.5 text-foreground">
                    <Server size={13} className="text-muted-foreground" aria-hidden />
                    <strong className="font-mono">{runtime.version || "dev"}</strong>
                    {runtime.commit && (
                      <code className="rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">
                        {runtime.commit.slice(0, 8)}
                      </code>
                    )}
                  </span>
                  {runtime.build_date && <span>构建：{runtime.build_date}</span>}
                  {runtime.go_version && <span className="font-mono">{runtime.go_version}</span>}
                  {runtime.started_at && (
                    <span className="inline-flex items-center gap-1">
                      <span>启动于</span>
                      <DateTime value={runtime.started_at} />
                    </span>
                  )}
                </div>

                <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-3 lg:grid-cols-4">
                  <MetricTile
                    label="已运行时长"
                    value={formatCompactDuration(runtime.uptime_sec)}
                    sub={`引擎：${formatEngineLabel(runtime.db_engine)}`}
                  />
                  <MetricTile
                    label="进行中请求"
                    value={runtime.memory.in_flight_requests.toLocaleString("en-US")}
                    tone={runtime.memory.in_flight_requests > 0 ? "good" : undefined}
                    sub={`冷却 ${runtime.memory.active_cooldowns} · 隔离 ${runtime.memory.active_suspensions}`}
                  />
                  <MetricTile
                    label="观测写入队列"
                    value={`${runtime.observation_queue.queued} / ${runtime.observation_queue.capacity}`}
                    tone={runtime.observation_queue.recent_gap_count > 0 ? "warn" : undefined}
                    sub={runtime.observation_queue.recent_gap_count > 0
                      ? `近期写入缺失 ${runtime.observation_queue.recent_gap_count} 段`
                      : "近期无写入缺失"}
                  />
                  <MetricTile
                    label="活跃管理会话"
                    value={`${runtime.memory.active_sessions} / ${runtime.memory.max_sessions}`}
                    sub={`Responses 续接绑定 ${runtime.memory.response_cache_entries.toLocaleString("en-US")} 条`}
                  />
                  <MetricTile
                    label="客户会话软粘性"
                    value={`${runtime.memory.soft_affinity_entries.toLocaleString("en-US")} / ${runtime.memory.soft_affinity_capacity.toLocaleString("en-US")}`}
                    sub="内存中的会话路由偏好"
                  />
                  <MetricTile
                    label="策略恢复记忆"
                    value={`${runtime.memory.recovery_memory_entries.toLocaleString("en-US")} / ${runtime.memory.recovery_memory_max_entries.toLocaleString("en-US")} 条`}
                    sub={`${formatBytes(runtime.memory.recovery_memory_bytes)} / ${formatBytes(runtime.memory.recovery_memory_max_bytes)}`}
                  />
                  <MetricTile
                    label="活跃冷却"
                    value={String(runtime.memory.active_cooldowns)}
                    tone={runtime.memory.active_cooldowns > 0 ? "warn" : undefined}
                    sub="到期自动恢复"
                  />
                  <MetricTile
                    label="运行态隔离"
                    value={String(runtime.memory.active_suspensions)}
                    tone={runtime.memory.active_suspensions > 0 ? "danger" : undefined}
                    sub="需人工确认解除"
                  />
                </div>
              </div>
            )}
          </Panel>

          {runtime && (
            <RuntimeLoggingPanel
              logging={runtime.logging}
              onUpdated={(nextLogging) => {
                queryClient.setQueryData(systemOverviewQuery.queryKey, (prev) =>
                  prev ? { ...prev, runtime: { ...prev.runtime, logging: nextLogging } } : prev,
                );
              }}
            />
          )}

          <Panel
            title="通道冷却与隔离状态"
            description="前往「运行概览」查看详情或手动解除。"
            actions={
              <Link className="button button-quiet !min-h-7.5 !px-2 !py-1 !text-xs" to="/$category" params={{ category: "publication" }}>
                前往运行概览 <ArrowUpRight size={13} />
              </Link>
            }
          >
            <div className="flex flex-wrap items-center justify-between gap-3 p-4">
              <div className="flex flex-wrap items-center gap-2 text-xs">
                <Activity size={15} className="text-muted-foreground" aria-hidden />
                {totalBlocked > 0 ? (
                  <>
                    <span className="text-foreground">当前存在受限通道：</span>
                    {(runtime?.memory.active_cooldowns ?? 0) > 0 && (
                      <Badge tone="warn" className="mono-num">{runtime?.memory.active_cooldowns} 项冷却</Badge>
                    )}
                    {(runtime?.memory.active_suspensions ?? 0) > 0 && (
                      <Badge tone="danger" className="mono-num">{runtime?.memory.active_suspensions} 项隔离</Badge>
                    )}
                  </>
                ) : (
                  <span className="text-muted-foreground">当前无冷却或隔离中的通道。</span>
                )}
              </div>
            </div>
          </Panel>
        </div>

        {/* Editable Settings Form (Tab 2 & Tab 3) */}
        {settingsQuery.isLoading && tab !== "runtime" && <Loading />}
        {settingsQuery.error && tab !== "runtime" && !baseline && (
          <ErrorNotice error={settingsQuery.error} reload={() => void settingsQuery.refetch()} />
        )}

        <form
          ref={formRef}
          id={formId}
          noValidate
          className="section-stack"
          hidden={tab === "runtime"}
          onSubmit={(event) => {
            event.preventDefault();
            handleSave();
          }}
        >
          {hasEnvLocks && (
            <div className="flex items-center gap-2 rounded-[8px] border border-border bg-muted/25 px-3.5 py-2 text-xs text-muted-foreground">
              <Lock size={13} className="shrink-0" aria-hidden />
              <span>带有环境变量锁定的配置项由启动参数固定，需修改环境变量并重启服务后生效。</span>
            </div>
          )}

          {/* TAB 2: 留存与清理 */}
          <div
            role="tabpanel"
            id="settings-panel-retention"
            aria-labelledby="settings-tab-retention"
            hidden={tab !== "retention"}
            className="section-stack"
          >
            {baseline && draft && (
              <>
                <Panel
                  title="观测记录留存"
                  description="控制已保存的观测记录与诊断文本的保留时长和条数上限。"
                  actions={dirtyGroupSet.has("observation") ? <Badge tone="warn" dot={false}>已修改</Badge> : undefined}
                >
                  <div className="form">
                    <div className="notice notice-warn">
                      <ShieldAlert size={16} />
                      <div>
                        <p className="!mt-0 text-xs">
                          调短保留时长或条数上限后，超出部分将立即在查询中隐藏且不可恢复；调长不会恢复已清理记录。
                        </p>
                      </div>
                    </div>

                    <div className="form-grid">
                      <DurationSecField
                        label="主记录保留时长"
                        fieldPath="observation.main_ttl_sec"
                        value={draft.observation.main_ttl_sec}
                        minSec={1}
                        maxSec={31_536_000}
                        presets={[
                          { label: "24 小时", sec: 86_400 },
                          { label: "7 天", sec: 604_800 },
                          { label: "30 天", sec: 2_592_000 },
                          { label: "90 天", sec: 7_776_000 },
                        ]}
                        envLock={envLocks["observation.main_ttl_sec"]}
                        error={fieldError("observation.main_ttl_sec")}
                        disabled={saveOp.busy}
                        onChange={(main_ttl_sec) => updateGroup("observation", { main_ttl_sec })}
                      />

                      <DurationSecField
                        label="诊断文本保留时长"
                        fieldPath="observation.diagnostic_ttl_sec"
                        value={draft.observation.diagnostic_ttl_sec}
                        minSec={1}
                        maxSec={31_536_000}
                        presets={[
                          { label: "6 小时", sec: 21_600 },
                          { label: "24 小时", sec: 86_400 },
                          { label: "3 天", sec: 259_200 },
                          { label: "7 天", sec: 604_800 },
                        ]}
                        envLock={envLocks["observation.diagnostic_ttl_sec"]}
                        error={fieldError("observation.diagnostic_ttl_sec")}
                        disabled={saveOp.busy}
                        onChange={(diagnostic_ttl_sec) => updateGroup("observation", { diagnostic_ttl_sec })}
                      />
                    </div>

                    <div className="form-grid">
                      <DurationSecField
                        label="5 分钟趋势统计保留时长"
                        helpTip="底层按 5 分钟时间桶预聚合，用于统计分析页短周期细粒度趋势曲线。"
                        fieldPath="observation.rollup_5m_ttl_sec"
                        value={draft.observation.rollup_5m_ttl_sec}
                        minSec={3_600}
                        maxSec={2_592_000}
                        units={["day", "hour"]}
                        presets={[
                          { label: "12 小时", sec: 43_200 },
                          { label: "24 小时", sec: 86_400 },
                          { label: "48 小时", sec: 172_800 },
                          { label: "7 天", sec: 604_800 },
                        ]}
                        envLock={envLocks["observation.rollup_5m_ttl_sec"]}
                        error={fieldError("observation.rollup_5m_ttl_sec")}
                        disabled={saveOp.busy}
                        hint="用于统计分析短周期细粒度曲线。"
                        onChange={(rollup_5m_ttl_sec) => updateGroup("observation", { rollup_5m_ttl_sec })}
                      />

                      <DurationSecField
                        label="1 小时趋势统计保留时长"
                        helpTip="底层按 1 小时时间桶预聚合，用于统计分析页长周期趋势与按天汇总。"
                        fieldPath="observation.rollup_1h_ttl_sec"
                        value={draft.observation.rollup_1h_ttl_sec}
                        minSec={86_400}
                        maxSec={31_536_000}
                        units={["day"]}
                        presets={[
                          { label: "30 天", sec: 2_592_000 },
                          { label: "90 天", sec: 7_776_000 },
                          { label: "180 天", sec: 15_552_000 },
                          { label: "365 天", sec: 31_536_000 },
                        ]}
                        envLock={envLocks["observation.rollup_1h_ttl_sec"]}
                        error={fieldError("observation.rollup_1h_ttl_sec")}
                        disabled={saveOp.busy}
                        hint="用于统计分析长周期趋势与按天汇总。"
                        onChange={(rollup_1h_ttl_sec) => updateGroup("observation", { rollup_1h_ttl_sec })}
                      />
                    </div>

                    <div className="max-w-md">
                      <IntegerSettingField
                        label="最大主记录条数"
                        fieldPath="observation.max_groups"
                        value={draft.observation.max_groups}
                        min={1}
                        max={1_000_000}
                        unitSuffix="条"
                        presets={[
                          { label: "1 万", value: 10_000 },
                          { label: "10 万", value: 100_000 },
                          { label: "50 万", value: 500_000 },
                        ]}
                        envLock={envLocks["observation.max_groups"]}
                        error={fieldError("observation.max_groups")}
                        disabled={saveOp.busy}
                        hint="超出条数上限时按时间优先清理最早记录。"
                        onChange={(max_groups) => updateGroup("observation", { max_groups })}
                      />
                    </div>

                    <div className="rounded-[8px] border border-border bg-muted/25 px-3.5 py-2.5 text-xs text-muted-foreground">
                      <div className="inline-flex items-center gap-1 font-medium text-foreground">
                        <span>历史清理生效截止时间</span>
                        <HelpTip text="执行按时间点清理或调短保留时长后记录的只读截断水位线；早于对应时刻的数据已在查询中隐藏，由后台逐步释放存储空间。" />
                      </div>
                      {hasRetentionState ? (
                        <div className="mt-1.5 flex flex-wrap gap-x-4 gap-y-1">
                          {retentionState.main_until && (
                            <span className="inline-flex items-center gap-1">
                              <span>主记录截止：</span>
                              <DateTime value={retentionState.main_until} />
                            </span>
                          )}
                          {retentionState.text_until && (
                            <span className="inline-flex items-center gap-1">
                              <span>诊断文本截止：</span>
                              <DateTime value={retentionState.text_until} />
                            </span>
                          )}
                          {retentionState.text_formed_until && (
                            <span className="inline-flex items-center gap-1">
                              <span>诊断文本写入截止</span>
                              <HelpTip text="表示历史诊断文本的截断水位线，早于该时刻已生成的诊断文本不再展示。" />
                              <span>：</span>
                              <DateTime value={retentionState.text_formed_until} />
                            </span>
                          )}
                          {retentionState.rollup_5m_until && (
                            <span className="inline-flex items-center gap-1">
                              <span>5 分钟趋势统计截止：</span>
                              <DateTime value={retentionState.rollup_5m_until} />
                            </span>
                          )}
                          {retentionState.rollup_1h_until && (
                            <span className="inline-flex items-center gap-1">
                              <span>1 小时趋势统计截止：</span>
                              <DateTime value={retentionState.rollup_1h_until} />
                            </span>
                          )}
                        </div>
                      ) : (
                        <p className="mt-0.5">当前尚无历史清理截止时间点，查询按保留时长展示全部有效记录。</p>
                      )}
                    </div>
                  </div>
                </Panel>

                <Panel
                  title="自动清理策略"
                  description="控制后台定时清理任务的开关、周期与过期保留天数。"
                  actions={dirtyGroupSet.has("cleanup") ? <Badge tone="warn" dot={false}>已修改</Badge> : undefined}
                >
                  <div className="form">
                    <div className="form-grid">
                      <DurationSecField
                        label="过期观测清理间隔"
                        fieldPath="cleanup.observation_reclaim_interval_sec"
                        value={draft.cleanup.observation_reclaim_interval_sec}
                        minSec={10}
                        maxSec={86_400}
                        units={["hour", "min", "sec"]}
                        presets={[
                          { label: "30 秒", sec: 30 },
                          { label: "1 分钟", sec: 60 },
                          { label: "5 分钟", sec: 300 },
                          { label: "1 小时", sec: 3_600 },
                        ]}
                        envLock={envLocks["cleanup.observation_reclaim_interval_sec"]}
                        error={fieldError("cleanup.observation_reclaim_interval_sec")}
                        disabled={saveOp.busy}
                        onChange={(observation_reclaim_interval_sec) => updateGroup("cleanup", { observation_reclaim_interval_sec })}
                      />

                      <IntegerSettingField
                        label="已失效管理令牌保留天数"
                        fieldPath="cleanup.expired_admin_token_retention_days"
                        value={draft.cleanup.expired_admin_token_retention_days}
                        min={0}
                        max={3650}
                        unitSuffix="天"
                        presets={[
                          { label: "关闭（0）", value: 0 },
                          { label: "7 天", value: 7 },
                          { label: "30 天", value: 30 },
                          { label: "90 天", value: 90 },
                        ]}
                        envLock={envLocks["cleanup.expired_admin_token_retention_days"]}
                        error={fieldError("cleanup.expired_admin_token_retention_days")}
                        disabled={saveOp.busy}
                        hint="填 0 表示不自动清理；仅清理已过期或已吊销的令牌记录。"
                        onChange={(expired_admin_token_retention_days) => updateGroup("cleanup", { expired_admin_token_retention_days })}
                      />
                    </div>

                    <div className="grid gap-2.5">
                      <label className="profile-toggle-row cursor-pointer">
                        <div className="min-w-0">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <strong className="text-[13px]">自动清理过期 Responses 续接绑定</strong>
                            <EnvLockBadge env={envLocks["cleanup.responses_auto_cleanup"]} />
                          </div>
                          <p className="text-xs text-muted-foreground">按下方间隔定期清理已过期的 Responses 续接绑定记录。</p>
                        </div>
                        <input
                          type="checkbox"
                          data-field="cleanup.responses_auto_cleanup"
                          disabled={saveOp.busy || Boolean(envLocks["cleanup.responses_auto_cleanup"])}
                          checked={draft.cleanup.responses_auto_cleanup}
                          onChange={(event) => updateGroup("cleanup", { responses_auto_cleanup: event.target.checked })}
                        />
                      </label>

                      {draft.cleanup.responses_auto_cleanup && (
                        <div className="max-w-md pl-1">
                          <DurationSecField
                            label="Responses 续接绑定清理间隔"
                            fieldPath="cleanup.responses_cleanup_interval_sec"
                            value={draft.cleanup.responses_cleanup_interval_sec}
                            minSec={60}
                            maxSec={86_400}
                            units={["hour", "min", "sec"]}
                            presets={[
                              { label: "15 分钟", sec: 900 },
                              { label: "1 小时", sec: 3_600 },
                              { label: "6 小时", sec: 21_600 },
                            ]}
                            envLock={envLocks["cleanup.responses_cleanup_interval_sec"]}
                            error={fieldError("cleanup.responses_cleanup_interval_sec")}
                            disabled={saveOp.busy}
                            onChange={(responses_cleanup_interval_sec) => updateGroup("cleanup", { responses_cleanup_interval_sec })}
                          />
                        </div>
                      )}

                      <label className="profile-toggle-row cursor-pointer">
                        <div className="min-w-0">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <strong className="text-[13px]">自动清理 Models.dev 孤立缓存</strong>
                            <EnvLockBadge env={envLocks["cleanup.catalog_orphan_cleanup"]} />
                          </div>
                          <p className="text-xs text-muted-foreground">自动删除目录缓存中不再使用的旧快照和孤立临时文件。</p>
                        </div>
                        <input
                          type="checkbox"
                          data-field="cleanup.catalog_orphan_cleanup"
                          disabled={saveOp.busy || Boolean(envLocks["cleanup.catalog_orphan_cleanup"])}
                          checked={draft.cleanup.catalog_orphan_cleanup}
                          onChange={(event) => updateGroup("cleanup", { catalog_orphan_cleanup: event.target.checked })}
                        />
                      </label>
                    </div>
                  </div>
                </Panel>
              </>
            )}

            {/* Storage Overview & Manual Maintenance */}
            <Panel
              title="存储概览与手动维护"
              description="查看数据表与本地缓存占用，并按需执行单项维护操作。"
              actions={
                <>
                  <Link className="button button-quiet !min-h-7.5 !px-2 !py-1 !text-xs" to="/$category" params={{ category: "observations" }}>
                    查看明细 <ArrowUpRight size={13} />
                  </Link>
                  <RefreshButton
                    busy={overviewQuery.isFetching}
                    onClick={() => void overviewQuery.refetch()}
                    label="刷新"
                  />
                </>
              }
            >
              {overviewQuery.isLoading && <Loading />}
              {overviewQuery.error && (
                <div className="p-4">
                  <ErrorNotice error={overviewQuery.error} reload={() => void overviewQuery.refetch()} />
                </div>
              )}
              {storage && (
                <div className="grid gap-4 p-4">
                  <div className="grid grid-cols-2 gap-2.5 sm:grid-cols-3 lg:grid-cols-4">
                    <MetricTile
                      label="观测主记录"
                      value={`${storage.tables.observations_total.toLocaleString("en-US")} 条`}
                      sub={`含诊断文本 ${storage.tables.observations_with_text.toLocaleString("en-US")} 条`}
                    />
                    <MetricTile
                      label="尝试明细条数"
                      value={`${(storage.tables.attempt_observations_total ?? 0).toLocaleString("en-US")} 条`}
                      sub="单次上游尝试记录"
                    />
                    <MetricTile
                      label="汇总统计条数"
                      value={`${((storage.tables.rollup_request_rows ?? 0) + (storage.tables.rollup_attempt_rows ?? 0) + (storage.tables.rollup_error_rows ?? 0)).toLocaleString("en-US")} 条`}
                      sub={`请求 ${(storage.tables.rollup_request_rows ?? 0).toLocaleString("en-US")} · 尝试 ${(storage.tables.rollup_attempt_rows ?? 0).toLocaleString("en-US")} · 错误 ${(storage.tables.rollup_error_rows ?? 0).toLocaleString("en-US")}`}
                    />
                    <MetricTile
                      label="Responses 续接绑定"
                      value={`${storage.tables.response_bindings_total.toLocaleString("en-US")} 条`}
                      tone={storage.tables.response_bindings_expired > 0 ? "warn" : undefined}
                      sub={`已过期 ${storage.tables.response_bindings_expired.toLocaleString("en-US")} 条`}
                    />
                    <MetricTile
                      label="管理令牌"
                      value={`${storage.tables.admin_tokens_total.toLocaleString("en-US")} 个`}
                      tone={storage.tables.admin_tokens_inactive > 0 ? "warn" : undefined}
                      sub={`已失效 ${storage.tables.admin_tokens_inactive.toLocaleString("en-US")} 个`}
                    />
                    <MetricTile
                      label="目录缓存文件"
                      value={`${storage.catalog_cache.file_count} 个 · ${formatBytes(storage.catalog_cache.total_bytes)}`}
                      tone={storage.catalog_cache.orphan_file_count > 0 ? "warn" : undefined}
                      sub={storage.catalog_cache.orphan_file_count > 0
                        ? `孤立 ${storage.catalog_cache.orphan_file_count} 个（${formatBytes(storage.catalog_cache.orphan_bytes)}）`
                        : "无孤立文件"}
                    />
                    {storage.sqlite ? (
                      <MetricTile
                        label="SQLite 数据库体积"
                        value={formatBytes(storage.sqlite.file_bytes)}
                        tone={storage.sqlite.reclaimable_bytes > 1024 * 1024 ? "warn" : undefined}
                        sub={`可释放 ${formatBytes(storage.sqlite.reclaimable_bytes)} · ${storage.sqlite.journal_mode.toUpperCase()}`}
                      />
                    ) : storage.postgres ? (
                      <MetricTile
                        label="PostgreSQL 数据库体积"
                        value={formatBytes(storage.postgres.database_bytes)}
                        sub="PostgreSQL"
                      />
                    ) : (
                      <MetricTile
                        label="数据库引擎"
                        value={formatEngineLabel(storage.db_engine)}
                      />
                    )}
                  </div>

                  {/* Secondary Storage & Maintenance Timestamps */}
                  <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 rounded-[8px] border border-border bg-muted/20 px-3.5 py-2.5 text-xs text-muted-foreground">
                    <span className="inline-flex items-center gap-1.5">
                      <Database size={13} aria-hidden />
                      <span>最早观测记录：</span>
                      {storage.tables.observations_oldest_at ? (
                        <DateTime value={storage.tables.observations_oldest_at} />
                      ) : (
                        <span>暂无记录</span>
                      )}
                    </span>
                    {storage.catalog_cache.models_dev_fetched_at && (
                      <span className="inline-flex items-center gap-1">
                        <span>Models.dev 更新：</span>
                        <DateTime value={storage.catalog_cache.models_dev_fetched_at} />
                      </span>
                    )}
                    {maintenance?.last_observation_trim_at && (
                      <span className="inline-flex items-center gap-1">
                        <span>最近观测清理：</span>
                        <DateTime value={maintenance.last_observation_trim_at} />
                      </span>
                    )}
                    {maintenance?.last_responses_cleanup_at && (
                      <span className="inline-flex items-center gap-1">
                        <span>最近续接绑定清理：</span>
                        <DateTime value={maintenance.last_responses_cleanup_at} />
                        <span>（{maintenance.last_responses_cleanup_deleted} 条）</span>
                      </span>
                    )}
                    {maintenance?.last_admin_token_cleanup_at && (
                      <span className="inline-flex items-center gap-1">
                        <span>最近令牌清理：</span>
                        <DateTime value={maintenance.last_admin_token_cleanup_at} />
                        <span>（{maintenance.last_admin_token_cleanup_deleted} 个）</span>
                      </span>
                    )}
                    {maintenance?.last_catalog_orphan_cleanup_at && (
                      <span className="inline-flex items-center gap-1">
                        <span>最近缓存清理：</span>
                        <DateTime value={maintenance.last_catalog_orphan_cleanup_at} />
                        <span>（{maintenance.last_catalog_orphan_cleanup_deleted} 个）</span>
                      </span>
                    )}
                    {maintenance?.last_vacuum_at && (
                      <span className="inline-flex items-center gap-1">
                        <span>最近空间整理：</span>
                        <DateTime value={maintenance.last_vacuum_at} />
                      </span>
                    )}
                  </div>

                  {maintenance?.last_observation_trim_error && (
                    <div role="alert" className="notice notice-warn">
                      <CircleAlert size={16} />
                      <div>
                        <strong>最近一次过期观测自动清理出现异常</strong>
                        <p className="text-xs">
                          {translateErrorMessage(maintenance.last_observation_trim_error) || maintenance.last_observation_trim_error}
                        </p>
                      </div>
                    </div>
                  )}

                  {/* Targeted Manual Maintenance Actions */}
                  <div className="divide-y divide-border overflow-hidden rounded-[8px] border border-border bg-card">
                    <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3">
                      <div className="min-w-0 flex-1">
                        <div className="text-[13px] font-medium text-foreground">清理过期观测</div>
                        <p className="text-xs text-muted-foreground">按当前保留时长与条数上限，立即清理过期观测记录。</p>
                      </div>
                      <Confirm
                        dangerous
                        label={runningCleanup === "observations_trim" ? "正在清理…" : "清理过期观测"}
                        title="清理过期观测"
                        description="将永久删除已过期或超出条数上限的观测记录，操作不可恢复。"
                        confirmLabel="确认清理"
                        disabled={cleanupOp.busy}
                        onConfirm={() => handleRunCleanup("observations_trim")}
                      />
                    </div>

                    <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3">
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-[13px] font-medium text-foreground">清理过期 Responses 续接绑定</span>
                          {storage.tables.response_bindings_expired > 0 && (
                            <Badge tone="warn" dot={false} className="mono-num">
                              可清理 {storage.tables.response_bindings_expired.toLocaleString("en-US")} 条
                            </Badge>
                          )}
                        </div>
                        <p className="text-xs text-muted-foreground">删除已过期的多轮会话续接绑定，不影响有效会话。</p>
                      </div>
                      <Confirm
                        dangerous={false}
                        label={runningCleanup === "response_bindings" ? "正在清理…" : "清理过期绑定"}
                        title="清理过期 Responses 续接绑定"
                        description={`将永久删除所有已过期的续接绑定记录（当前可清理 ${storage.tables.response_bindings_expired.toLocaleString("en-US")} 条），有效绑定不受影响。`}
                        confirmLabel="确认清理"
                        disabled={cleanupOp.busy}
                        onConfirm={() => handleRunCleanup("response_bindings")}
                      />
                    </div>

                    <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3">
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-[13px] font-medium text-foreground">清理已失效管理令牌</span>
                          {storage.tables.admin_tokens_inactive > 0 && (
                            <Badge tone="warn" dot={false} className="mono-num">
                              可清理 {storage.tables.admin_tokens_inactive.toLocaleString("en-US")} 个
                            </Badge>
                          )}
                        </div>
                        <p className="text-xs text-muted-foreground">删除已过期或已吊销的管理令牌历史记录，不影响有效令牌。</p>
                      </div>
                      <Confirm
                        dangerous
                        label={runningCleanup === "admin_tokens" ? "正在清理…" : <><Trash2 size={13} />清理失效令牌</>}
                        title="清理已失效管理令牌"
                        description={`将永久删除所有已过期或已吊销的管理令牌历史记录（当前可清理 ${storage.tables.admin_tokens_inactive.toLocaleString("en-US")} 个），操作不可撤销。`}
                        confirmLabel="确认清理"
                        disabled={cleanupOp.busy}
                        onConfirm={() => handleRunCleanup("admin_tokens")}
                      />
                    </div>

                    <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3">
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-[13px] font-medium text-foreground">清理孤立目录缓存</span>
                          {storage.catalog_cache.orphan_file_count > 0 && (
                            <Badge tone="warn" dot={false} className="mono-num">
                              {storage.catalog_cache.orphan_file_count} 个 · {formatBytes(storage.catalog_cache.orphan_bytes)}
                            </Badge>
                          )}
                        </div>
                        <p className="text-xs text-muted-foreground">删除本地不再使用的旧目录快照与临时文件。</p>
                      </div>
                      <Confirm
                        dangerous={false}
                        label={runningCleanup === "catalog_orphans" ? "正在清理…" : <><Sparkles size={13} />清理孤立缓存</>}
                        title="清理孤立目录缓存"
                        description={`将删除本地目录缓存中的孤立文件（当前 ${storage.catalog_cache.orphan_file_count} 个，约 ${formatBytes(storage.catalog_cache.orphan_bytes)}），不影响现有公开模型与凭据目录。`}
                        confirmLabel="确认清理"
                        disabled={cleanupOp.busy}
                        onConfirm={() => handleRunCleanup("catalog_orphans")}
                      />
                    </div>

                    {isSQLite && (
                      <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-3">
                        <div className="min-w-0 flex-1">
                          <div className="flex flex-wrap items-center gap-2">
                            <span className="text-[13px] font-medium text-foreground">整理 SQLite 数据库空间</span>
                            {storage.sqlite && storage.sqlite.reclaimable_bytes > 0 && (
                              <Badge tone="neutral" dot={false} className="mono-num">
                                预计可释放 {formatBytes(storage.sqlite.reclaimable_bytes)}
                              </Badge>
                            )}
                          </div>
                          <p className="text-xs text-muted-foreground">整理并压缩 SQLite 数据库以释放磁盘空间（期间会短暂暂停写入）。</p>
                        </div>
                        <Confirm
                          dangerous={false}
                          label={runningCleanup === "sqlite_compact" ? "正在整理…" : <><HardDrive size={13} />整理空间</>}
                          title="整理 SQLite 数据库空间"
                          description="执行期间会短暂暂停写入，不删除数据。建议在低峰期操作。"
                          confirmLabel="开始整理"
                          disabled={cleanupOp.busy}
                          onConfirm={() => handleRunCleanup("sqlite_compact")}
                        />
                      </div>
                    )}
                  </div>
                </div>
              )}
              {!overviewQuery.isLoading && !overviewQuery.error && !storage && (
                <Empty>暂无存储概览数据</Empty>
              )}
            </Panel>

            {/* Clear Observations by Cutoff Timestamp */}
            <Panel
              title="按时间点清理观测"
              description="按截止时间清理历史观测记录或趋势汇总统计，立即在查询中隐藏并由后台释放存储空间。"
            >
              <div className="form">
                {!!clearOp.error &&
                  ((!!clearProblemModal.kind && !clearProblemModal.open) ||
                    (clearOp.blocked && !clearProblemModal.kind) ||
                    (clearOp.error instanceof APIError && clearOp.error.problem.code === "invalid_input")) && (
                    <ErrorNotice error={clearOp.error} reload={clearOp.blocked ? () => void refreshAll() : undefined} />
                  )}
                <div className="form-grid">
                  <Field
                    label={
                      <span className="inline-flex items-center gap-1">
                        <span>清理范围</span>
                        <HelpTip text="趋势汇总统计按 5 分钟与 1 小时时间桶预聚合，清理趋势汇总统计时会按对应时间桶边界对齐生效。" />
                      </span>
                    }
                  >
                    <select
                      aria-label="清理范围"
                      disabled={clearOp.busy}
                      value={clearScope}
                      onChange={(event) => {
                        const nextScope = event.target.value as ClearObservationsScope;
                        setClearScope(nextScope);
                        if (nextScope !== "main") setIncludeRollups(false);
                        if (clearOp.error && !clearOp.blocked) clearOp.clearError();
                      }}
                    >
                      <option value="text">仅诊断文本（保留请求与用量主记录）</option>
                      <option value="main">主记录及关联诊断数据</option>
                      <option value="rollup">仅趋势汇总统计（保留请求与尝试明细）</option>
                    </select>
                  </Field>
                  <Field
                    label={
                      <span className="flex flex-wrap items-center justify-between gap-2">
                        <span>截止时间（本地）</span>
                        <button
                          type="button"
                          className="text-xs font-normal text-primary hover:underline"
                          disabled={clearOp.busy}
                          onClick={() => {
                            setClearUntil(toLocalDateTimeInput(new Date(), true));
                            if (clearOp.error && !clearOp.blocked) clearOp.clearError();
                          }}
                        >
                          填入当前时刻
                        </button>
                      </span>
                    }
                    hint={
                      clearScope === "rollup"
                        ? "清理早于或等于该时刻的趋势汇总统计（不可晚于当前系统时间）。"
                        : "按请求开始时间清理早于或等于该时刻的记录（不可晚于当前系统时间，精确到秒）。"
                    }
                  >
                    <input
                      type="datetime-local"
                      step="1"
                      disabled={clearOp.busy}
                      value={clearUntil}
                      onChange={(event) => {
                        setClearUntil(event.target.value);
                        if (clearOp.error && !clearOp.blocked) clearOp.clearError();
                      }}
                      onKeyDown={(event) => {
                        if (event.key === "Enter") event.preventDefault();
                      }}
                    />
                  </Field>
                </div>
                {clearScope === "main" && (
                  <div className="rounded-[8px] border border-border bg-muted/25 px-3 py-2">
                    <Checkbox
                      label={
                        <span className="inline-flex items-center gap-1">
                          <span>同时清理趋势汇总统计</span>
                          <HelpTip text="趋势汇总统计按 5 分钟与 1 小时时间桶预聚合，勾选后将按对应时间桶边界对齐清理同时段的汇总数据。" />
                        </span>
                      }
                      checked={includeRollups}
                      onChange={(checked) => {
                        setIncludeRollups(checked);
                        if (clearOp.error && !clearOp.blocked) clearOp.clearError();
                      }}
                    />
                    <p className="mt-1 pl-6 text-xs text-muted-foreground">
                      默认仅清理请求与尝试明细，保留「统计分析」页的历史趋势数据；勾选后将一并清理对应时段的趋势汇总统计。
                    </p>
                  </div>
                )}
                <div className="form-actions">
                  <Confirm
                    dangerous
                    label={clearOp.busy ? "正在清理…" : "按时间点清理"}
                    title="确认清理历史观测"
                    description={
                      <div className="grid gap-1.5">
                        <p>以下数据将被永久清理且不可恢复，请核对后继续：</p>
                        <ul className="list-disc space-y-1 pl-4 text-foreground">
                          <li>
                            截止时间：<span className="mono-num font-medium">{clearUntilDisplay || "未选择"}</span>（含该时刻及更早记录）
                          </li>
                          <li>
                            清理范围：<span className="font-medium">{clearScopeSummary}</span>
                          </li>
                        </ul>
                      </div>
                    }
                    confirmLabel="确认清理"
                    disabled={!clearUntilISO || clearOp.busy || clearOp.blocked}
                    onConfirm={handleClearObservations}
                  />
                </div>
              </div>
            </Panel>
          </div>

          {/* TAB 3: 目录与路由 */}
          <div
            role="tabpanel"
            id="settings-panel-routing"
            aria-labelledby="settings-tab-routing"
            hidden={tab !== "routing"}
            className="section-stack"
          >
            {baseline && draft && (
              <>
                <Panel
                  title="模型目录自动同步"
                  description="控制 Models.dev 基准目录与上游凭据模型目录的后台刷新策略。"
                  actions={dirtyGroupSet.has("catalog") ? <Badge tone="warn" dot={false}>已修改</Badge> : undefined}
                >
                  <div className="form">
                    <label className="profile-toggle-row cursor-pointer">
                      <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <strong className="text-[13px]">Models.dev 自动更新</strong>
                          <EnvLockBadge env={envLocks["catalog.models_dev_auto_update"]} />
                        </div>
                        <p className="text-xs text-muted-foreground">关闭后进入离线静默模式，后台不自动联网拉取目录（仍可在「公开模型」页手动更新）。</p>
                      </div>
                      <input
                        type="checkbox"
                        data-field="catalog.models_dev_auto_update"
                        disabled={saveOp.busy || Boolean(envLocks["catalog.models_dev_auto_update"])}
                        checked={draft.catalog.models_dev_auto_update}
                        onChange={(event) => updateGroup("catalog", { models_dev_auto_update: event.target.checked })}
                      />
                    </label>

                    <div className="form-grid">
                      <DurationSecField
                        label="Models.dev 刷新间隔"
                        fieldPath="catalog.models_dev_refresh_interval_sec"
                        value={draft.catalog.models_dev_refresh_interval_sec}
                        minSec={300}
                        maxSec={604_800}
                        presets={[
                          { label: "1 小时", sec: 3_600 },
                          { label: "6 小时", sec: 21_600 },
                          { label: "24 小时", sec: 86_400 },
                        ]}
                        envLock={envLocks["catalog.models_dev_refresh_interval_sec"]}
                        error={fieldError("catalog.models_dev_refresh_interval_sec")}
                        disabled={saveOp.busy}
                        hint={draft.catalog.models_dev_auto_update ? "后台定时检查并更新本地基准目录的周期。" : "当前已关闭自动更新，重新开启后按此间隔执行。"}
                        onChange={(models_dev_refresh_interval_sec) => updateGroup("catalog", { models_dev_refresh_interval_sec })}
                      />

                      <DurationSecField
                        label="上游凭据目录刷新间隔"
                        fieldPath="catalog.upstream_refresh_interval_sec"
                        value={draft.catalog.upstream_refresh_interval_sec}
                        minSec={300}
                        maxSec={604_800}
                        presets={[
                          { label: "30 分钟", sec: 1_800 },
                          { label: "1 小时", sec: 3_600 },
                          { label: "6 小时", sec: 21_600 },
                          { label: "24 小时", sec: 86_400 },
                        ]}
                        envLock={envLocks["catalog.upstream_refresh_interval_sec"]}
                        error={fieldError("catalog.upstream_refresh_interval_sec")}
                        disabled={saveOp.busy}
                        hint="作用于已开启「自动更新」的上游凭据模型目录。"
                        onChange={(upstream_refresh_interval_sec) => updateGroup("catalog", { upstream_refresh_interval_sec })}
                      />
                    </div>
                  </div>
                </Panel>

                <Panel
                  title="动态健康与自动隔离"
                  description="定义短窗口健康降级门槛、连续失败冷却上限与异常状态自动隔离策略。"
                  actions={dirtyGroupSet.has("health") ? <Badge tone="warn" dot={false}>已修改</Badge> : undefined}
                >
                  <div className="form">
                    <div className="form-grid">
                      <DurationSecField
                        label="短窗口时长"
                        fieldPath="health.short_window_sec"
                        value={draft.health.short_window_sec}
                        minSec={10}
                        maxSec={600}
                        units={["min", "sec"]}
                        presets={[
                          { label: "30 秒", sec: 30 },
                          { label: "1 分钟", sec: 60 },
                          { label: "3 分钟", sec: 180 },
                          { label: "5 分钟", sec: 300 },
                        ]}
                        envLock={envLocks["health.short_window_sec"]}
                        error={fieldError("health.short_window_sec")}
                        disabled={saveOp.busy}
                        hint="用于统计目标近期错误率与首包耗时的观察窗口。"
                        onChange={(short_window_sec) => updateGroup("health", { short_window_sec })}
                      />

                      <IntegerSettingField
                        label="降级最小样本数"
                        fieldPath="health.degraded_min_samples"
                        value={draft.health.degraded_min_samples}
                        min={1}
                        max={100}
                        unitSuffix="次"
                        presets={[
                          { label: "3 次", value: 3 },
                          { label: "5 次", value: 5 },
                          { label: "10 次", value: 10 },
                        ]}
                        envLock={envLocks["health.degraded_min_samples"]}
                        error={fieldError("health.degraded_min_samples")}
                        disabled={saveOp.busy}
                        hint="短窗口内达到该调用次数后才触发错误率降级判定。"
                        onChange={(degraded_min_samples) => updateGroup("health", { degraded_min_samples })}
                      />
                    </div>

                    <div className="form-grid">
                      <ErrorRatePercentField
                        value={draft.health.degraded_error_rate}
                        envLock={envLocks["health.degraded_error_rate"]}
                        error={fieldError("health.degraded_error_rate")}
                        disabled={saveOp.busy}
                        onChange={(degraded_error_rate) => updateGroup("health", { degraded_error_rate })}
                      />

                      <IntegerSettingField
                        label="慢首包 TTFB 红线"
                        helpTip="TTFB（首字节耗时）反映上游返回首个响应字节的速度；平滑后的首包耗时超过该红线时将目标判为降级。"
                        fieldPath="health.degraded_ttfb_ms"
                        value={draft.health.degraded_ttfb_ms}
                        min={500}
                        max={300_000}
                        step={500}
                        unitSuffix="毫秒"
                        preview={formatMsLabel(draft.health.degraded_ttfb_ms)}
                        presets={[
                          { label: "5 秒", value: 5_000 },
                          { label: "15 秒", value: 15_000 },
                          { label: "30 秒", value: 30_000 },
                        ]}
                        envLock={envLocks["health.degraded_ttfb_ms"]}
                        error={fieldError("health.degraded_ttfb_ms")}
                        disabled={saveOp.busy}
                        hint="平滑首包耗时超过该阈值时将目标判为降级。"
                        onChange={(degraded_ttfb_ms) => updateGroup("health", { degraded_ttfb_ms })}
                      />
                    </div>

                    <div className="max-w-md">
                      <DurationSecField
                        label="冷却阶梯上限"
                        helpTip="连续失败时冷却时长按指数退避逐步拉长，该值为单次冷却的封顶时长。"
                        fieldPath="health.cooldown_max_escalation_sec"
                        value={draft.health.cooldown_max_escalation_sec}
                        minSec={10}
                        maxSec={86_400}
                        units={["hour", "min", "sec"]}
                        presets={[
                          { label: "5 分钟", sec: 300 },
                          { label: "10 分钟", sec: 600 },
                          { label: "30 分钟", sec: 1_800 },
                          { label: "1 小时", sec: 3_600 },
                        ]}
                        envLock={envLocks["health.cooldown_max_escalation_sec"]}
                        error={fieldError("health.cooldown_max_escalation_sec")}
                        disabled={saveOp.busy}
                        hint="连续失败时冷却时长逐步拉长，单次最长不超过该上限。"
                        onChange={(cooldown_max_escalation_sec) => updateGroup("health", { cooldown_max_escalation_sec })}
                      />
                    </div>

                    <fieldset className="form-fieldset">
                      <legend>异常响应自动隔离</legend>
                      <div className="grid grid-cols-1 gap-2.5 lg:grid-cols-3">
                        <label className="profile-toggle-row cursor-pointer">
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <strong className="text-[13px]">401 / 403 认证失败自动隔离</strong>
                              <EnvLockBadge env={envLocks["health.auto_suspend_auth_failure"]} />
                            </div>
                            <p className="text-xs text-muted-foreground">上游返回认证失效时自动隔离对应凭据。</p>
                          </div>
                          <input
                            type="checkbox"
                            data-field="health.auto_suspend_auth_failure"
                            disabled={saveOp.busy || Boolean(envLocks["health.auto_suspend_auth_failure"])}
                            checked={draft.health.auto_suspend_auth_failure}
                            onChange={(event) => updateGroup("health", { auto_suspend_auth_failure: event.target.checked })}
                          />
                        </label>

                        <label className="profile-toggle-row cursor-pointer">
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <strong className="text-[13px]">402 / 额度不足自动隔离</strong>
                              <EnvLockBadge env={envLocks["health.auto_suspend_insufficient_balance"]} />
                            </div>
                            <p className="text-xs text-muted-foreground">上游返回余额或额度耗尽时自动隔离对应凭据。</p>
                          </div>
                          <input
                            type="checkbox"
                            data-field="health.auto_suspend_insufficient_balance"
                            disabled={saveOp.busy || Boolean(envLocks["health.auto_suspend_insufficient_balance"])}
                            checked={draft.health.auto_suspend_insufficient_balance}
                            onChange={(event) => updateGroup("health", { auto_suspend_insufficient_balance: event.target.checked })}
                          />
                        </label>

                        <label className="profile-toggle-row cursor-pointer">
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <strong className="text-[13px]">404 模型不存在自动隔离</strong>
                              <EnvLockBadge env={envLocks["health.auto_suspend_model_not_found"]} />
                            </div>
                            <p className="text-xs text-muted-foreground">上游报告模型不存在时自动隔离该具体目标。</p>
                          </div>
                          <input
                            type="checkbox"
                            data-field="health.auto_suspend_model_not_found"
                            disabled={saveOp.busy || Boolean(envLocks["health.auto_suspend_model_not_found"])}
                            checked={draft.health.auto_suspend_model_not_found}
                            onChange={(event) => updateGroup("health", { auto_suspend_model_not_found: event.target.checked })}
                          />
                        </label>
                      </div>
                    </fieldset>
                  </div>
                </Panel>

                <Panel
                  title="会话与缓存时限"
                  description="仅作用于新建立或续期的记录，不回溯修改已有记录的截止时刻。"
                  actions={dirtyGroupSet.has("lifetimes") ? <Badge tone="warn" dot={false}>已修改</Badge> : undefined}
                >
                  <div className="form">
                    <div className="form-grid">
                      <DurationSecField
                        label="管理账号登录会话有效期"
                        fieldPath="lifetimes.admin_session_ttl_sec"
                        value={draft.lifetimes.admin_session_ttl_sec}
                        minSec={300}
                        maxSec={2_592_000}
                        presets={[
                          { label: "2 小时", sec: 7_200 },
                          { label: "12 小时", sec: 43_200 },
                          { label: "24 小时", sec: 86_400 },
                          { label: "7 天", sec: 604_800 },
                        ]}
                        envLock={envLocks["lifetimes.admin_session_ttl_sec"]}
                        error={fieldError("lifetimes.admin_session_ttl_sec")}
                        disabled={saveOp.busy}
                        hint="新登录生效；服务重启后仍需重新登录。"
                        onChange={(admin_session_ttl_sec) => updateGroup("lifetimes", { admin_session_ttl_sec })}
                      />

                      <DurationSecField
                        label="客户会话软粘性时长"
                        fieldPath="lifetimes.soft_affinity_ttl_sec"
                        value={draft.lifetimes.soft_affinity_ttl_sec}
                        minSec={60}
                        maxSec={86_400}
                        units={["hour", "min", "sec"]}
                        presets={[
                          { label: "15 分钟", sec: 900 },
                          { label: "30 分钟", sec: 1_800 },
                          { label: "1 小时", sec: 3_600 },
                          { label: "2 小时", sec: 7_200 },
                        ]}
                        envLock={envLocks["lifetimes.soft_affinity_ttl_sec"]}
                        error={fieldError("lifetimes.soft_affinity_ttl_sec")}
                        disabled={saveOp.busy}
                        hint="同一会话在空闲该时长内优先路由到相同目标。"
                        onChange={(soft_affinity_ttl_sec) => updateGroup("lifetimes", { soft_affinity_ttl_sec })}
                      />
                    </div>

                    <div className="form-grid">
                      <DurationSecField
                        label="Responses 续接绑定保留时长"
                        fieldPath="lifetimes.response_binding_ttl_sec"
                        value={draft.lifetimes.response_binding_ttl_sec}
                        minSec={60}
                        maxSec={604_800}
                        presets={[
                          { label: "6 小时", sec: 21_600 },
                          { label: "24 小时", sec: 86_400 },
                          { label: "3 天", sec: 259_200 },
                          { label: "7 天", sec: 604_800 },
                        ]}
                        envLock={envLocks["lifetimes.response_binding_ttl_sec"]}
                        error={fieldError("lifetimes.response_binding_ttl_sec")}
                        disabled={saveOp.busy}
                        hint="用于 OpenAI Responses API 多轮会话延续；超出该时长后不再绑定到原上游。"
                        onChange={(response_binding_ttl_sec) => updateGroup("lifetimes", { response_binding_ttl_sec })}
                      />

                      <IntegerSettingField
                        label="Responses 续接绑定最大条数"
                        fieldPath="lifetimes.response_binding_max_entries"
                        value={draft.lifetimes.response_binding_max_entries}
                        min={1_000}
                        max={1_000_000}
                        unitSuffix="条"
                        presets={[
                          { label: "1 万", value: 10_000 },
                          { label: "10 万", value: 100_000 },
                          { label: "50 万", value: 500_000 },
                        ]}
                        envLock={envLocks["lifetimes.response_binding_max_entries"]}
                        error={fieldError("lifetimes.response_binding_max_entries")}
                        disabled={saveOp.busy}
                        hint="超出条数上限时按时间优先清理最早的续接绑定。"
                        onChange={(response_binding_max_entries) => updateGroup("lifetimes", { response_binding_max_entries })}
                      />
                    </div>

                    <div className="max-w-md">
                      <DurationSecField
                        label="策略恢复记忆时长"
                        fieldPath="lifetimes.recovery_memory_ttl_sec"
                        value={draft.lifetimes.recovery_memory_ttl_sec}
                        minSec={60}
                        maxSec={86_400}
                        units={["hour", "min", "sec"]}
                        presets={[
                          { label: "15 分钟", sec: 900 },
                          { label: "30 分钟", sec: 1_800 },
                          { label: "1 小时", sec: 3_600 },
                        ]}
                        envLock={envLocks["lifetimes.recovery_memory_ttl_sec"]}
                        error={fieldError("lifetimes.recovery_memory_ttl_sec")}
                        disabled={saveOp.busy}
                        hint="用于记住上游参数兼容情况，避免短时间内重复触发相同的参数兼容错误。"
                        onChange={(recovery_memory_ttl_sec) => updateGroup("lifetimes", { recovery_memory_ttl_sec })}
                      />
                    </div>
                  </div>
                </Panel>
              </>
            )}
          </div>
        </form>
      </div>

      <FloatingSaveBar
        visible={anyDirty || saveOp.busy}
        busy={saveOp.busy}
        blocked={saveOp.blocked}
        disabled={!anyDirty || readingSettings}
        formId={formId}
        statusText={`已修改 ${dirtyGroups.length} 组设置`}
        submitLabel="保存"
        resetDisabled={readingSettings}
        onReset={() => {
          if (!baseline) return;
          setDraft(cloneSettings(baseline.item));
          setClientError(undefined);
          setDismissedError(undefined);
          saveOp.clearError();
        }}
        extraActions={
          tab !== "runtime" && baseline && draft ? (
            <Button
              variant="outline"
              disabled={saveOp.busy || readingSettings || isCurrentTabAtDefaults}
              onClick={restoreTabDefaults}
              title="将当前页签下未锁定的字段恢复为系统默认值"
            >
              <SlidersHorizontal size={13} />恢复当前页默认
            </Button>
          ) : undefined
        }
      />
    </>
  );
}
