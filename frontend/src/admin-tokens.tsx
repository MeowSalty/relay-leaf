import { useQuery } from "@tanstack/react-query";
import { Ban, Check, KeyRound, Plus, ShieldAlert, Trash2, X } from "lucide-react";
import { useEffect, useState } from "react";
import {
  APIError, api, listQuery, type AdminToken, type AdminTokenCreateResult, type AdminTokenRevokeResult,
  type AdminTokenScope, type MutationResult,
} from "./api";
import { classifyBlockingProblem, notifyError, notifyMutation, ProblemModal, useProblemModal } from "./feedback";
import { useOperation } from "./resources";
import {
  Badge, Button, Confirm, DateTime, Empty, ErrorNotice, Field, Loading, PageHeader, Panel, RefreshButton,
  SecretValue, UnsavedChangesGuard,
} from "./ui";

type ExpiryOption = "7d" | "30d" | "90d" | "365d" | "never";

const expiryOptions: { value: ExpiryOption; label: string; days?: number }[] = [
  { value: "7d", label: "7 天", days: 7 },
  { value: "30d", label: "30 天", days: 30 },
  { value: "90d", label: "90 天", days: 90 },
  { value: "365d", label: "365 天", days: 365 },
  { value: "never", label: "永不过期" },
];

const scopeDefinitions: {
  value: AdminTokenScope;
  label: string;
  badge: string;
  description: string;
}[] = [
  {
    value: "read",
    label: "只读（read）",
    badge: "只读",
    description: "读取配置列表与详情、发布与运行态、用量与观测，以及只读无出网预览（永久不含密钥原文）。",
  },
  {
    value: "config:write",
    label: "业务配置写（config:write）",
    badge: "业务配置写",
    description: "维护上游接入、凭据、模型、出站代理、请求配置、网关 Key、标签改名与目录/冷却运维。",
  },
];

const scopeOrder: AdminTokenScope[] = ["read", "config:write"];

function computeExpiresAt(option: ExpiryOption): string | null {
  const matched = expiryOptions.find((entry) => entry.value === option);
  if (!matched?.days) return null;
  return new Date(Date.now() + matched.days * 24 * 60 * 60 * 1000).toISOString();
}

function getTokenStatus(item: AdminToken, nowMs: number): {
  kind: "active" | "expired" | "revoked";
  label: string;
  tone: "good" | "warn" | "neutral";
} {
  if (item.revoked_at) {
    return { kind: "revoked", label: "已吊销", tone: "neutral" };
  }
  if (item.expires_at) {
    const exp = Date.parse(item.expires_at);
    if (!Number.isNaN(exp) && exp <= nowMs) {
      return { kind: "expired", label: "已过期", tone: "warn" };
    }
  }
  return { kind: "active", label: "有效", tone: "good" };
}

function formatTokenPrefix(prefix: string): string {
  return prefix.endsWith("...") ? prefix : prefix + "...";
}

function scopeBadgeLabel(scope: AdminTokenScope): string {
  return scopeDefinitions.find((item) => item.value === scope)?.badge ?? scope;
}

export function AdminTokensPage() {
  const query = useQuery(listQuery<AdminToken>("/admin-tokens"));
  const operation = useOperation<MutationResult>();
  const problemModal = useProblemModal(operation.error);

  const [creating, setCreating] = useState(false);
  const [displayName, setDisplayName] = useState("");
  const [selectedScopes, setSelectedScopes] = useState<AdminTokenScope[]>(["read", "config:write"]);
  const [expiry, setExpiry] = useState<ExpiryOption>("90d");
  const [errorSource, setErrorSource] = useState<"create" | "mutate">();
  const [createdToken, setCreatedToken] = useState<{ item: AdminToken; token: string }>();

  // 离开页面或组件卸载时清除一次性明文令牌，避免内存残留
  useEffect(() => () => {
    setCreatedToken(undefined);
  }, []);

  const draftDirty = creating && displayName.trim().length > 0;
  const nowMs = Date.now();
  const items = query.data ?? [];
  const activeCount = items.filter((item) => getTokenStatus(item, nowMs).kind === "active").length;

  const showBlockingFallback =
    !!operation.error &&
    ((!!problemModal.kind && !problemModal.open) || (operation.blocked && !problemModal.kind));
  const showCreateInlineError =
    creating &&
    errorSource === "create" &&
    !!operation.error &&
    !problemModal.kind &&
    operation.error instanceof APIError &&
    (operation.error.problem.code === "invalid_input" || operation.error.problem.code === "conflict");

  function toggleScope(scope: AdminTokenScope, checked: boolean) {
    setSelectedScopes((prev) => {
      const next = checked
        ? [...new Set([...prev, scope])]
        : prev.filter((item) => item !== scope);
      return scopeOrder.filter((item) => next.includes(item));
    });
  }

  function resetCreateForm() {
    setDisplayName("");
    setSelectedScopes(["read", "config:write"]);
    setExpiry("90d");
    setCreating(false);
    if (errorSource === "create" && !operation.blocked) {
      operation.clearError();
      setErrorSource(undefined);
    }
  }

  async function refresh() {
    const result = await query.refetch();
    if (result.isSuccess) {
      operation.clearError();
      setErrorSource(undefined);
    }
  }

  const trimmedName = displayName.trim();
  const canSubmitCreate =
    !operation.busy &&
    !operation.blocked &&
    trimmedName.length > 0 &&
    selectedScopes.length > 0;

  return (
    <>
      <UnsavedChangesGuard dirty={draftDirty} />
      <PageHeader
        title="管理令牌"
        description="签发受控 Bearer 令牌（Authorization: Bearer rlm_...）供自动化脚本、同步器或外部插件调用 /api/admin/v1。安全红线：管理令牌永久禁止读取密钥原文、编辑 Starlark 策略源码、管理账号或令牌、以及清理观测数据。"
        actions={
          <>
            <RefreshButton busy={query.isFetching} onClick={() => void refresh()} />
            <Button
              variant={creating ? "outline" : "default"}
              onClick={() => {
                setCreating((previous) => !previous);
                if (!operation.blocked) {
                  operation.clearError();
                  setErrorSource(undefined);
                }
              }}
            >
              {creating ? <><X size={14} />收起创建表单</> : <><Plus size={15} />创建管理令牌</>}
            </Button>
          </>
        }
      />

      <ProblemModal
        error={operation.error}
        open={problemModal.open}
        onDismiss={problemModal.dismiss}
        onReload={() => void refresh()}
      />

      <div className="section-stack">
        {showBlockingFallback && operation.error && (
          <ErrorNotice error={operation.error} reload={() => void refresh()} />
        )}

        {createdToken && (
          <Panel
            className="token-created-card"
            title={`已创建管理令牌：${createdToken.item.display_name}`}
            description="完整令牌仅此一次显示，服务端仅保存其摘要；关闭此卡片或离开页面后将无法再次查看，请立即复制并妥善保管。"
            actions={
              <Badge tone="good" dot={false}>
                <Check size={12} />一次性展示
              </Badge>
            }
          >
            <div className="form">
              <div className="notice notice-warn">
                <ShieldAlert size={16} />
                <div>
                  <strong>请立即复制并安全保存此令牌</strong>
                  <p className="text-xs">
                    调用管理 API 时请在请求头传入 <code>Authorization: Bearer &lt;令牌&gt;</code>。若怀疑泄露，请立即在下方列表吊销或删除。
                  </p>
                </div>
              </div>

              <div>
                <div className="text-xs font-medium text-foreground">完整管理令牌</div>
                <SecretValue
                  value={createdToken.token}
                  label="新建管理令牌明文"
                  copiedMessage="管理令牌已复制到剪贴板"
                />
              </div>

              <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs text-muted-foreground">
                <span className="inline-flex items-center gap-1.5">
                  <span>前缀：</span>
                  <code className="text-foreground">{formatTokenPrefix(createdToken.item.token_prefix)}</code>
                </span>
                <span className="inline-flex flex-wrap items-center gap-1.5">
                  <span>作用域：</span>
                  {createdToken.item.scopes.map((scope) => (
                    <Badge key={scope} tone="neutral" dot={false}>{scopeBadgeLabel(scope)}</Badge>
                  ))}
                </span>
                <span className="inline-flex items-center gap-1.5">
                  <span>到期时间：</span>
                  {createdToken.item.expires_at ? <DateTime value={createdToken.item.expires_at} /> : <span>永不过期</span>}
                </span>
              </div>

              <div className="form-actions">
                <Button variant="default" onClick={() => setCreatedToken(undefined)}>
                  <Check size={14} />我已保存，关闭显示
                </Button>
              </div>
            </div>
          </Panel>
        )}

        {creating && (
          <Panel
            title="创建新管理令牌"
            description="令牌归属当前登录管理员账号；服务重启后保持有效，直至到期、手动吊销/删除或所属账号被停用。"
          >
            <form
              className="form"
              onSubmit={(event) => {
                event.preventDefault();
                if (!canSubmitCreate) return;
                setErrorSource("create");
                const expires_at = computeExpiresAt(expiry);
                void operation.run(
                  () =>
                    api<AdminTokenCreateResult>("/admin-tokens", {
                      method: "POST",
                      body: {
                        display_name: trimmedName,
                        scopes: selectedScopes,
                        expires_at,
                      },
                    }),
                  async (result) => {
                    const created = result as AdminTokenCreateResult;
                    setCreatedToken({ item: created.item, token: created.token });
                    setDisplayName("");
                    setSelectedScopes(["read", "config:write"]);
                    setExpiry("90d");
                    setCreating(false);
                    setErrorSource(undefined);
                    notifyMutation(created, { title: "已创建管理令牌 " + created.item.display_name });
                    await query.refetch();
                  },
                  (err) => {
                    const blocking = classifyBlockingProblem(err);
                    const isFormError =
                      err instanceof APIError &&
                      (err.problem.code === "invalid_input" || err.problem.code === "conflict");
                    if (!blocking && !isFormError) {
                      notifyError(err, { title: "创建管理令牌失败" });
                    }
                  },
                );
              }}
            >
              {showCreateInlineError && operation.error && <ErrorNotice error={operation.error} />}

              <div className="form-grid">
                <Field
                  label="令牌名称"
                  hint="必填，1–128 字节 UTF-8 字符；建议按使用场景或脚本用途命名。"
                >
                  <input
                    required
                    autoComplete="off"
                    placeholder="例如 all-api-hub-import"
                    value={displayName}
                    onChange={(event) => setDisplayName(event.target.value)}
                  />
                </Field>

                <div className="field">
                  <span>有效期</span>
                  <div className="flex flex-wrap gap-1.5" role="radiogroup" aria-label="选择令牌有效期">
                    {expiryOptions.map((option) => {
                      const active = expiry === option.value;
                      return (
                        <button
                          key={option.value}
                          type="button"
                          role="radio"
                          aria-checked={active}
                          className="catalog-picker-chip"
                          data-active={active || undefined}
                          onClick={() => setExpiry(option.value)}
                        >
                          {option.label}
                        </button>
                      );
                    })}
                  </div>
                  <small>到期后令牌将自动失效（返回 401）；如需长期集成可选择永不过期并定期轮换。</small>
                </div>
              </div>

              <fieldset className="form-fieldset">
                <legend>授权范围（至少选择一项）</legend>
                <div className="grid grid-cols-1 gap-2.5 md:grid-cols-2">
                  {scopeDefinitions.map((def) => {
                    const checked = selectedScopes.includes(def.value);
                    return (
                      <label key={def.value} className="profile-toggle-row cursor-pointer">
                        <div className="min-w-0">
                          <strong className="text-[13px]">{def.label}</strong>
                          <p className="text-xs leading-relaxed text-muted-foreground">{def.description}</p>
                        </div>
                        <input
                          type="checkbox"
                          checked={checked}
                          onChange={(event) => toggleScope(def.value, event.target.checked)}
                        />
                      </label>
                    );
                  })}
                </div>
                {selectedScopes.length === 0 && (
                  <span role="alert" className="field-error">请至少勾选一项授权范围。</span>
                )}
              </fieldset>

              <div className="form-actions">
                <Button type="submit" disabled={!canSubmitCreate}>
                  <KeyRound size={14} />{operation.busy ? "正在签发…" : "创建并生成令牌"}
                </Button>
                <Button variant="quiet" disabled={operation.busy} onClick={resetCreateForm}>
                  取消
                </Button>
              </div>
            </form>
          </Panel>
        )}

        <Panel
          title="管理令牌列表"
          description="令牌原文永不回读，列表仅展示非敏感前缀与使用状态；停用对应管理账号会同步吊销其名下全部有效令牌。"
          actions={
            query.data && (
              <Badge tone="neutral" dot={false} className="mono-num">
                {activeCount} 有效 / 共 {items.length} 个
              </Badge>
            )
          }
        >
          {query.isLoading && <Loading />}
          {query.error && (
            <div className="p-4">
              <ErrorNotice error={query.error} reload={() => void refresh()} />
            </div>
          )}
          {query.data && items.length === 0 && (
            <Empty>暂无管理令牌，点击右上角「创建管理令牌」为自动化脚本或同步器签发受控凭证。</Empty>
          )}
          {items.length > 0 && (
            <div className="table-scroll">
              <table className="data-table">
                <thead>
                  <tr>
                    <th scope="col">名称 / 前缀</th>
                    <th scope="col">归属账号</th>
                    <th scope="col">作用域</th>
                    <th scope="col">状态</th>
                    <th scope="col">创建时间</th>
                    <th scope="col">到期时间</th>
                    <th scope="col">最近使用</th>
                    <th scope="col" className="text-right">操作</th>
                  </tr>
                </thead>
                <tbody>
                  {items.map((item) => {
                    const status = getTokenStatus(item, nowMs);
                    const isActive = status.kind === "active";
                    return (
                      <tr key={item.id}>
                        <td>
                          <div className="grid gap-0.5">
                            <span className="font-medium text-foreground">{item.display_name}</span>
                            <code className="text-xs text-muted-foreground">{formatTokenPrefix(item.token_prefix)}</code>
                          </div>
                        </td>
                        <td className="whitespace-nowrap">
                          <span className="font-mono text-xs text-foreground">{item.account_username}</span>
                        </td>
                        <td>
                          <div className="flex flex-wrap gap-1">
                            {item.scopes.map((scope) => (
                              <Badge key={scope} tone="neutral" dot={false} title={scope}>
                                {scopeBadgeLabel(scope)}
                              </Badge>
                            ))}
                          </div>
                        </td>
                        <td className="whitespace-nowrap">
                          <Badge tone={status.tone}>{status.label}</Badge>
                        </td>
                        <td className="whitespace-nowrap text-xs text-muted-foreground">
                          <DateTime value={item.created_at} />
                        </td>
                        <td className="whitespace-nowrap text-xs text-muted-foreground">
                          {item.expires_at ? <DateTime value={item.expires_at} /> : <span>永不过期</span>}
                        </td>
                        <td className="whitespace-nowrap text-xs text-muted-foreground">
                          {item.last_used_at ? <DateTime value={item.last_used_at} /> : <span>尚未使用</span>}
                        </td>
                        <td className="text-right whitespace-nowrap">
                          <div className="inline-flex items-center justify-end gap-1.5">
                            {isActive && (
                              <Confirm
                                dangerous={false}
                                label={<><Ban size={13} />吊销</>}
                                title={`吊销管理令牌「${item.display_name}」`}
                                description="吊销后该令牌将立即永久失效且不可恢复，使用该令牌的脚本或集成将收到 401 未认证响应；记录仍保留在列表中以便审计。"
                                disabled={operation.busy || operation.blocked}
                                onConfirm={() => {
                                  setErrorSource("mutate");
                                  void operation.run(
                                    () =>
                                      api<AdminTokenRevokeResult>(
                                        "/admin-tokens/" + encodeURIComponent(item.id) + "/revoke",
                                        { method: "POST" },
                                      ),
                                    async (result) => {
                                      setErrorSource(undefined);
                                      if (createdToken?.item.id === item.id) {
                                        setCreatedToken(undefined);
                                      }
                                      notifyMutation(result, {
                                        title: "已吊销管理令牌 " + item.display_name,
                                        dedupeKey: `revoke-token-${item.id}`,
                                      });
                                      await query.refetch();
                                    },
                                    (err) => {
                                      if (!classifyBlockingProblem(err)) {
                                        notifyError(err, { title: "吊销管理令牌失败" });
                                      }
                                    },
                                  );
                                }}
                              />
                            )}
                            <Confirm
                              dangerous
                              label={<><Trash2 size={13} />删除</>}
                              title={`永久删除管理令牌「${item.display_name}」`}
                              description={
                                isActive
                                  ? "删除将从数据库永久移除此管理令牌记录；该令牌当前仍处于有效状态，删除后将立即失效且不可恢复。"
                                  : "删除将从数据库永久移除此管理令牌记录，操作不可撤销。"
                              }
                              disabled={operation.busy || operation.blocked}
                              onConfirm={() => {
                                setErrorSource("mutate");
                                void operation.run(
                                  () =>
                                    api<MutationResult>(
                                      "/admin-tokens/" + encodeURIComponent(item.id),
                                      { method: "DELETE" },
                                    ),
                                  async (result) => {
                                    setErrorSource(undefined);
                                    if (createdToken?.item.id === item.id) {
                                      setCreatedToken(undefined);
                                    }
                                    notifyMutation(result, {
                                      title: "已删除管理令牌 " + item.display_name,
                                      dedupeKey: `delete-token-${item.id}`,
                                    });
                                    await query.refetch();
                                  },
                                  (err) => {
                                    if (!classifyBlockingProblem(err)) {
                                      notifyError(err, { title: "删除管理令牌失败" });
                                    }
                                  },
                                );
                              }}
                            />
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </Panel>
      </div>
    </>
  );
}
