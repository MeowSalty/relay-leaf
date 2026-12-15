import { useEffect, useId, useRef, useState } from "react";
import {
  api, change, type Change, type Marks, type OutboundProxy, type OutboundProxyReference, type Problem,
} from "./api";
import type { Resource } from "./resources";
import { Badge, Button, Empty, Field, Panel, ResourceReference, translateErrorMessage } from "./ui";

export type ProxyDraft = OutboundProxy & {
  upstream_count?: number;
  password?: string;
  clear_password?: boolean;
};

export const newProxy: ProxyDraft = {
  id: "",
  display_name: null,
  url: "",
  username: null,
  password_set: false,
};

export function parseProxyProtocol(url: string): "HTTP" | "HTTPS" | "SOCKS5" | null {
  const trimmed = url.trim().toLowerCase();
  if (trimmed.startsWith("https://")) return "HTTPS";
  if (trimmed.startsWith("http://")) return "HTTP";
  if (trimmed.startsWith("socks5://")) return "SOCKS5";
  return null;
}

function withOptionalText<K extends "display_name" | "username">(
  value: ProxyDraft,
  saved: ProxyDraft | undefined,
  key: K,
  raw: string,
): ProxyDraft {
  if (raw !== "") return { ...value, [key]: raw };
  if (saved && !Object.hasOwn(saved, key)) {
    const copy = { ...value };
    delete copy[key];
    return copy;
  }
  return { ...value, [key]: null };
}

function withPasswordState(
  value: ProxyDraft,
  nextPassword: string | undefined,
  clearPassword: boolean | undefined,
): ProxyDraft {
  const copy: ProxyDraft = { ...value };
  if (nextPassword) copy.password = nextPassword;
  else delete copy.password;
  if (clearPassword) copy.clear_password = true;
  else delete copy.clear_password;
  return copy;
}

export function proxyPayload(value: ProxyDraft) {
  return {
    display_name: value.display_name || null,
    url: value.url.trim(),
    username: value.username || null,
    password: value.password || null,
  };
}

export function patchProxy(before: ProxyDraft, after: ProxyDraft, marks: Marks) {
  const display_name = change(before.display_name || null, after.display_name || null, marks.display_name);
  const url = change(before.url, after.url.trim(), marks.url);
  const username = change(before.username || null, after.username || null, marks.username);
  let password: Change<string | null> | undefined;
  if (after.clear_password && before.password_set) {
    password = change<string | null>("__set__", null, marks.password);
  } else if (after.password) {
    password = change<string | null>(null, after.password, marks.password);
  }
  return Object.fromEntries(
    Object.entries({ display_name, url, username, password }).filter(([, value]) => value !== undefined),
  );
}

function ProxyFields({
  value,
  saved,
  onChange,
  problem,
}: {
  value: ProxyDraft;
  saved?: ProxyDraft;
  onChange: (value: ProxyDraft) => void;
  problem?: Problem;
}) {
  const urlId = useId();
  const passwordId = useId();
  const containerRef = useRef<HTMLDivElement>(null);
  const [dismissedProblem, setDismissedProblem] = useState<Problem>();

  const isEdit = !!value.id;
  const hasSavedPassword = !!(saved?.password_set ?? value.password_set);
  const protocol = parseProxyProtocol(value.url);
  const isSocks5 = protocol === "SOCKS5";
  const hasEmbeddedUserinfo = /^[a-z0-9+.-]+:\/\/[^/?#]*@/i.test(value.url.trim());
  const activeProblem = problem && problem !== dismissedProblem ? problem : undefined;

  function fieldError(name: "display_name" | "url" | "username" | "password"): string | undefined {
    if (activeProblem?.field !== name) return undefined;
    return translateErrorMessage(activeProblem.message) || "该字段取值无效，请检查后重试。";
  }

  function clearError() {
    if (problem) setDismissedProblem(problem);
  }

  useEffect(() => {
    const scope = containerRef.current;
    if (!activeProblem?.field || !scope) return;
    const target = scope.querySelector<HTMLElement>(`[data-field="${activeProblem.field}"]`);
    target?.focus();
  }, [activeProblem]);

  const displayNameError = fieldError("display_name");
  const urlError = fieldError("url");
  const usernameError = fieldError("username");
  const passwordError = fieldError("password");

  return (
    <div ref={containerRef} className="grid min-w-0 gap-4">
      <div className="form-grid">
        <Field
          label="管理显示名（可选）"
          hint="可选；便于在列表与上游网络出口选择框中辨识，留空时直接显示代理地址。"
          error={displayNameError}
        >
          <input
            data-field="display_name"
            type="text"
            aria-invalid={!!displayNameError || undefined}
            placeholder="例如 香港出口-01"
            value={value.display_name ?? ""}
            onChange={(event) => {
              clearError();
              onChange(withOptionalText(value, saved, "display_name", event.target.value));
            }}
          />
        </Field>

        <div className="field">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <label htmlFor={urlId}>代理地址</label>
            {protocol && <Badge tone="neutral" dot={false}>{protocol}</Badge>}
          </div>
          <input
            id={urlId}
            required
            data-field="url"
            type="text"
            inputMode="url"
            autoComplete="off"
            autoCapitalize="off"
            spellCheck={false}
            className="font-mono"
            aria-invalid={!!urlError || undefined}
            placeholder="http://127.0.0.1:7890 或 socks5://127.0.0.1:1080"
            value={value.url}
            onChange={(event) => {
              clearError();
              onChange({ ...value, url: event.target.value });
            }}
          />
          {urlError ? (
            <span role="alert" className="field-error">{urlError}</span>
          ) : hasEmbeddedUserinfo ? (
            <span role="alert" className="field-error">代理地址禁止内嵌账号密码，请改在下方独立的用户名与密码栏填写。</span>
          ) : (
            <small>仅支持 <code>http://</code>、<code>https://</code>、<code>socks5://</code>，禁止内嵌账号密码、路径或查询串。</small>
          )}
        </div>
      </div>

      <fieldset className="form-fieldset">
        <legend>可选认证凭据</legend>
        <div className="form-grid">
          <Field
            label="用户名（可选）"
            hint={isSocks5
              ? "SOCKS5 设置密码时须同时提供有效用户名，且字节长度均不超过 255。"
              : "可选；留空表示无用户名（HTTP/HTTPS 用户名不可含冒号 :）。"}
            error={usernameError}
          >
            <input
              data-field="username"
              type="text"
              autoComplete="off"
              autoCapitalize="off"
              spellCheck={false}
              className="font-mono"
              aria-invalid={!!usernameError || undefined}
              placeholder="留空表示无用户名"
              value={value.username ?? ""}
              onChange={(event) => {
                clearError();
                onChange(withOptionalText(value, saved, "username", event.target.value));
              }}
            />
          </Field>

          {!isEdit ? (
            <Field
              label="密码（可选）"
              hint="可选；留空表示不设置密码。密码仅提交至服务端保存，不会写入浏览器本地存储。"
              error={passwordError}
            >
              <input
                data-field="password"
                type="password"
                autoComplete="new-password"
                aria-invalid={!!passwordError || undefined}
                placeholder="留空表示不设置密码"
                value={value.password ?? ""}
                onChange={(event) => {
                  clearError();
                  onChange(withPasswordState(value, event.target.value || undefined, undefined));
                }}
              />
            </Field>
          ) : (
            <div className="field">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <label htmlFor={passwordId}>密码（可选）</label>
                {value.clear_password ? (
                  <Badge tone="warn" dot={false}>待保存清除</Badge>
                ) : value.password ? (
                  <Badge tone="warn" dot={false}>待保存替换</Badge>
                ) : hasSavedPassword ? (
                  <Badge tone="good" dot={false}>已设置密码</Badge>
                ) : (
                  <Badge tone="neutral" dot={false}>未设置密码</Badge>
                )}
              </div>

              {value.clear_password && hasSavedPassword ? (
                <div
                  data-field="password"
                  tabIndex={-1}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-[7px] border px-3 py-2 text-xs"
                  style={{
                    borderColor: "var(--warn-border)",
                    background: "var(--warn-bg)",
                    color: "var(--warn-fg)",
                  }}
                >
                  <span>保存修改后将清除已保存的代理密码。</span>
                  <Button
                    variant="outline"
                    className="!min-h-7 !px-2 !py-0.5 !text-xs"
                    onClick={() => {
                      clearError();
                      onChange(withPasswordState(value, undefined, undefined));
                    }}
                  >
                    取消清除
                  </Button>
                </div>
              ) : (
                <div className="flex flex-wrap items-center gap-2">
                  <input
                    id={passwordId}
                    data-field="password"
                    type="password"
                    autoComplete="new-password"
                    className="min-w-0 flex-[1_1_12rem]"
                    aria-invalid={!!passwordError || undefined}
                    placeholder={hasSavedPassword ? "留空保持现有密码，输入新值则替换" : "输入代理密码（可选）"}
                    value={value.password ?? ""}
                    onChange={(event) => {
                      clearError();
                      onChange(withPasswordState(value, event.target.value || undefined, undefined));
                    }}
                  />
                  {hasSavedPassword && (
                    <Button
                      variant="outline"
                      className="shrink-0"
                      onClick={() => {
                        clearError();
                        onChange(withPasswordState(value, undefined, true));
                      }}
                    >
                      清除已保存密码
                    </Button>
                  )}
                </div>
              )}

              {passwordError ? (
                <span role="alert" className="field-error">{passwordError}</span>
              ) : hasSavedPassword ? (
                <small>默认不回显已保存密码；留空保持不变，输入新值则替换，或点击「清除已保存密码」。如需核对原文可在下方临时查看。</small>
              ) : (
                <small>当前未设置密码；留空保持无密码状态，输入并保存后将启用密码认证。</small>
              )}
            </div>
          )}
        </div>
      </fieldset>
    </div>
  );
}

function ProxyReferencesPanel({ references }: { references?: OutboundProxyReference[] }) {
  const items = references ?? [];

  return (
    <Panel
      title="引用该代理的上游接入"
      description="列出所有引用此出站代理的上游接入（含停用项）；存在引用时不可删除该代理。"
      actions={
        items.length > 0 ? (
          <Badge tone="neutral" dot={false} className="mono-num">
            共 {items.length} 个上游
          </Badge>
        ) : undefined
      }
    >
      {items.length === 0 ? (
        <Empty>当前未被任何上游引用</Empty>
      ) : (
        <div className="table-scroll">
          <table className="data-table">
            <thead>
              <tr>
                <th scope="col">上游接入</th>
                <th scope="col">启停状态</th>
              </tr>
            </thead>
            <tbody>
              {items.map((ref) => (
                <tr key={ref.upstream_id}>
                  <td>
                    <ResourceReference
                      category="upstreams"
                      id={ref.upstream_id}
                      fallbackName={ref.display_name ?? undefined}
                    />
                  </td>
                  <td>
                    <Badge tone={ref.enabled ? "good" : "neutral"}>
                      {ref.enabled ? "启用" : "停用"}
                    </Badge>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Panel>
  );
}

export const proxyResource: Resource<ProxyDraft, OutboundProxyReference> = {
  category: "proxies",
  initial: newProxy,
  Editor: ProxyFields,
  Additional: ProxyReferencesPanel,
  create: proxyPayload,
  patch: patchProxy,
  canDelete: true,
  label: (item) => item.display_name?.trim() || item.url || "#" + item.id,
  searchText: (item) => [item.url, item.username ?? ""],
  secret: {
    canReveal: (item) => !!item.password_set,
    panelTitle: "代理密码查看",
    panelDescription: "默认不回显已保存的代理密码；确认安全环境后将在临时弹窗中展示，关闭弹窗即清除。",
    triggerLabel: "查看代理密码",
    subjectLabel: "代理密码",
    fetchSecret: (path) => api<{ password: string }>(path + "/secret").then((data) => ({ material: data.password })),
  },
  Columns: [
    {
      title: "代理地址",
      display: (item) => <code className="text-xs whitespace-nowrap text-foreground">{item.url}</code>,
    },
    {
      title: "协议与认证",
      display: (item) => {
        const proto = parseProxyProtocol(item.url);
        const hasAuth = !!(item.username || item.password_set);
        return (
          <div className="flex items-center gap-1.5 whitespace-nowrap">
            {proto && <Badge tone="neutral" dot={false}>{proto}</Badge>}
            <Badge tone={hasAuth ? "good" : "neutral"} dot={false}>
              {hasAuth ? "已设认证" : "无认证"}
            </Badge>
            {item.username && (
              <span className="font-mono text-xs text-muted-foreground" title="代理用户名">
                {item.username}
              </span>
            )}
          </div>
        );
      },
    },
    {
      title: "引用上游",
      display: (item) => {
        const count = item.upstream_count ?? 0;
        if (count === 0) return <span className="text-xs whitespace-nowrap text-muted-foreground">未引用</span>;
        return (
          <Badge tone="good" dot={false} className="mono-num">
            上游 ×{count}
          </Badge>
        );
      },
    },
  ],
};
