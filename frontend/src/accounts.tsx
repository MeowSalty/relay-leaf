import { useQuery, useQueryClient } from "@tanstack/react-query";
import { KeyRound, Plus, X } from "lucide-react";
import { useState } from "react";
import {
  APIError, accountsQuery, changeSessionPassword, clearSession, createAccount, sessionQuery, setAccountState,
  type MutationResult, type ResultBody,
} from "./api";
import { classifyBlockingProblem, notifyError, notifyMutation, ProblemModal, toast, useProblemModal } from "./feedback";
import { useOperation } from "./resources";
import { Badge, Button, Confirm, DateTime, Empty, ErrorNotice, Field, Loading, PageHeader, Panel, RefreshButton, UnsavedChangesGuard } from "./ui";

export function AccountsPage() {
  const client = useQueryClient();
  const query = useQuery(accountsQuery());
  const session = useQuery(sessionQuery);
  const operation = useOperation<MutationResult>();
  const problemModal = useProblemModal(operation.error);
  const [errorSource, setErrorSource] = useState<"create" | "toggle">();
  const [creating, setCreating] = useState(false);
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");

  const mismatch = confirmPassword.length > 0 && password !== confirmPassword;
  const draftDirty = creating && (username.trim().length > 0 || password.length > 0 || confirmPassword.length > 0);
  const enabledCount = query.data?.filter((acc) => acc.enabled).length ?? 0;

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

  async function refresh() {
    const result = await query.refetch();
    if (result.isSuccess) {
      operation.clearError();
      setErrorSource(undefined);
    }
  }

  return <>
    <UnsavedChangesGuard dirty={draftDirty} />
    <PageHeader title="管理账号" description="管理可登录管理台的账号（权限相同），至少保留一个启用账号。" actions={<>
      <RefreshButton busy={query.isFetching} onClick={() => void refresh()} />
      <Button variant={creating ? "outline" : "default"} onClick={() => {
        setCreating((previous) => !previous);
        if (!operation.blocked) {
          operation.clearError();
          setErrorSource(undefined);
        }
      }}>
        {creating ? <><X size={14} />收起创建表单</> : <><Plus size={15} />创建管理账号</>}
      </Button>
    </>} />
    <ProblemModal
      error={operation.error}
      open={problemModal.open}
      onDismiss={problemModal.dismiss}
      onReload={() => void refresh()}
    />
    <div className="section-stack">
      {showBlockingFallback && operation.error && <ErrorNotice error={operation.error} reload={() => void refresh()} />}
      {creating && <Panel title="创建新管理账号" description="设置初始密码并妥善保存，密码保存后无法再次查看。">
        <form className="form max-w-2xl" onSubmit={(event) => {
          event.preventDefault();
          const trimmed = username.trim();
          if (operation.busy || operation.blocked || !trimmed || !password || mismatch) return;
          setErrorSource("create");
          void operation.run(
            () => createAccount({ username: trimmed, password }),
            async (result) => {
              setUsername("");
              setPassword("");
              setConfirmPassword("");
              setCreating(false);
              setErrorSource(undefined);
              notifyMutation(result, { title: "已创建管理账号 " + trimmed });
              await query.refetch();
            },
            (err) => {
              const blocking = classifyBlockingProblem(err);
              const isFormError = err instanceof APIError && (err.problem.code === "invalid_input" || err.problem.code === "conflict");
              if (!blocking && !isFormError) {
                notifyError(err, { title: "创建管理账号失败" });
              }
            },
          );
        }}>
          {showCreateInlineError && operation.error && <ErrorNotice error={operation.error} />}
          <Field label="用户名" hint="1–128 字符，不含首尾空格或特殊控制符。">
            <input required autoComplete="off" placeholder="例如 ops-admin"
              value={username} onChange={(event) => setUsername(event.target.value)} />
          </Field>
          <div className="form-grid">
            <Field label="初始登录密码">
              <input required autoComplete="new-password" type="password" placeholder="设置初始密码"
                value={password} onChange={(event) => setPassword(event.target.value)} />
            </Field>
            <Field label="确认初始密码" error={mismatch ? "两次输入的初始密码不一致，请核对后重试。" : undefined}>
              <input required autoComplete="new-password" type="password" placeholder="再次输入初始密码"
                aria-invalid={mismatch || undefined}
                value={confirmPassword} onChange={(event) => setConfirmPassword(event.target.value)} />
            </Field>
          </div>
          <div className="form-actions">
            <Button type="submit" disabled={operation.busy || operation.blocked || !username.trim() || !password || !confirmPassword || mismatch}>
              {operation.busy ? "正在创建…" : "创建账号"}
            </Button>
            <Button variant="quiet" disabled={operation.busy} onClick={() => {
              setUsername("");
              setPassword("");
              setConfirmPassword("");
              setCreating(false);
              if (errorSource === "create" && !operation.blocked) {
                operation.clearError();
                setErrorSource(undefined);
              }
            }}>取消</Button>
          </div>
        </form>
      </Panel>}
      <Panel
        title="管理账号列表"
        actions={query.data && (
          <span className="mono-num text-xs text-muted-foreground">
            {enabledCount} 启用 / 共 {query.data.length} 个
          </span>
        )}
      >
        {query.isLoading && <Loading />}
        {query.error && <div className="p-4.5"><ErrorNotice error={query.error} reload={() => void refresh()} /></div>}
        {query.data?.length === 0 && <Empty>暂无管理账号</Empty>}
        {!!query.data?.length && <div className="table-scroll"><table className="data-table">
          <thead>
            <tr>
              <th scope="col">用户名</th>
              <th scope="col">编号</th>
              <th scope="col">状态</th>
              <th scope="col" className="text-right">操作</th>
            </tr>
          </thead>
          <tbody>{query.data.map((account) => {
            const isSelf = account.id === session.data?.account.id;
            const isLastEnabled = account.enabled && enabledCount <= 1;
            return <tr key={account.id}>
              <td>
                <div className="flex flex-wrap items-center gap-2 font-medium">
                  <span>{account.username}</span>
                  {isSelf && <Badge tone="neutral" size="sm">当前登录</Badge>}
                </div>
              </td>
              <td className="table-id"><code>{account.id}</code></td>
              <td><Badge tone={account.enabled ? "good" : "neutral"} dot={account.enabled}>{account.enabled ? "启用" : "停用"}</Badge></td>
              <td className="text-right">
                <Confirm
                  label={account.enabled ? "停用" : "启用"}
                  title={(account.enabled ? "停用管理账号「" : "启用管理账号「") + account.username + "」"}
                  confirmLabel={account.enabled ? (isSelf ? "停用并退出" : "确认停用") : "确认启用"}
                  triggerVariant="outline"
                  triggerSize="xs"
                  triggerTitle={isLastEnabled ? "至少需保留一个启用状态的管理账号" : undefined}
                  description={account.enabled
                    ? (isSelf
                      ? "停用后您将被立即退出登录，且名下全部有效管理令牌将立即失效。后续需通过其他启用账号或服务器命令行恢复。"
                      : "停用后该账号将无法登录，其现有登录会话与名下全部有效管理令牌将立即失效。")
                    : "启用后该账号可重新登录管理台（此前已吊销的管理令牌不会恢复）。"}
                  dangerous={account.enabled}
                  disabled={operation.busy || operation.blocked || isLastEnabled}
                  onConfirm={() => {
                    const disabling = account.enabled;
                    setErrorSource("toggle");
                    void operation.run(
                      () => setAccountState(account.id, { enabled: !disabling }),
                      async (result) => {
                        setErrorSource(undefined);
                        notifyMutation(result, {
                          title: (disabling ? "已停用管理账号 " : "已启用管理账号 ") + account.username,
                        });
                        if (disabling && isSelf) await clearSession(client);
                        else await query.refetch();
                      },
                      (err) => {
                        if (!classifyBlockingProblem(err)) {
                          notifyError(err, { title: (disabling ? "停用" : "启用") + "管理账号失败" });
                        }
                      },
                    );
                  }}
                />
              </td>
            </tr>;
          })}</tbody>
        </table></div>}
      </Panel>
    </div>
  </>;
}

export function PasswordPage() {
  const client = useQueryClient();
  const session = useQuery(sessionQuery);
  const operation = useOperation<ResultBody>();
  const problemModal = useProblemModal(operation.error);
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmation, setConfirmation] = useState("");
  const [revokeTokens, setRevokeTokens] = useState(false);

  const mismatch = confirmation.length > 0 && newPassword !== confirmation;
  const sameAsCurrent = currentPassword.length > 0 && newPassword.length > 0 && currentPassword === newPassword;
  const canSubmit = !operation.busy && !operation.blocked &&
    currentPassword.length > 0 && newPassword.length > 0 && confirmation.length > 0 && !mismatch;

  const isAuthMismatch = operation.error instanceof APIError && operation.error.status === 401;

  async function reloadSession() {
    const result = await session.refetch();
    if (result.isSuccess) operation.clearError();
  }

  return <>
    <PageHeader
      title="修改密码"
      description={session.data && <>当前登录账号为 <strong>{session.data.account.username}</strong>，本次会话将于 <DateTime value={session.data.expires_at} /> 到期。</>}
    />
    <ProblemModal
      error={operation.error}
      open={problemModal.open}
      onDismiss={problemModal.dismiss}
      onReload={() => void reloadSession()}
    />
    <Panel title="更新当前账号登录密码" description="修改成功后，当前账号在所有设备上的登录会话将立即失效，需重新登录。">
      <form className="form max-w-lg" onSubmit={(event) => {
        event.preventDefault();
        if (!canSubmit) return;
        void operation.run(() => changeSessionPassword({
          current_password: currentPassword, new_password: newPassword, revoke_tokens: revokeTokens,
        }), async () => {
          setCurrentPassword("");
          setNewPassword("");
          setConfirmation("");
          setRevokeTokens(false);
          toast.success(
            revokeTokens
              ? "密码已更新并吊销当前账号全部管理令牌，请使用新密码重新登录"
              : "密码已更新，请使用新密码重新登录",
            { duration: 5000 },
          );
          await clearSession(client);
        });
      }}>
        {operation.error && !problemModal.open && <ErrorNotice
          error={operation.error}
          message={isAuthMismatch ? "当前密码验证未通过，请核对当前密码后重试（新密码输入已为您保留）。" : undefined}
          reload={operation.blocked ? () => void reloadSession() : undefined}
        />}
        <Field label="当前密码">
          <input
            required
            type="password"
            autoComplete="current-password"
            placeholder="输入当前正在使用的密码"
            aria-invalid={isAuthMismatch || undefined}
            value={currentPassword}
            onChange={(event) => {
              setCurrentPassword(event.target.value);
              if (isAuthMismatch) operation.clearError();
            }}
          />
        </Field>
        <Field label="新密码" hint={sameAsCurrent ? "提示：新密码与当前密码相同，提交后仍会使所有旧登录会话失效。" : "支持 1–1024 字符单行密码。"}>
          <input
            required
            type="password"
            autoComplete="new-password"
            placeholder="输入新密码"
            value={newPassword}
            onChange={(event) => setNewPassword(event.target.value)}
          />
        </Field>
        <Field label="确认新密码" error={mismatch ? "两次输入的新密码不一致，请重新核对。" : undefined}>
          <input
            required
            type="password"
            autoComplete="new-password"
            placeholder="再次输入新密码以确认"
            aria-invalid={mismatch || undefined}
            value={confirmation}
            onChange={(event) => setConfirmation(event.target.value)}
          />
        </Field>
        <label className={operation.busy ? "toggle-card" : "toggle-card cursor-pointer"}>
          <div className="min-w-0">
            <strong className="text-[13px]">同时吊销当前账号名下全部管理令牌</strong>
            <p className="text-xs leading-relaxed text-muted-foreground">
              默认保留现有管理令牌，避免自动化脚本中断；怀疑账号泄露时再勾选。
            </p>
          </div>
          <input
            type="checkbox"
            disabled={operation.busy}
            checked={revokeTokens}
            onChange={(event) => setRevokeTokens(event.target.checked)}
          />
        </label>
        <div className="form-actions pt-1">
          <Button type="submit" disabled={!canSubmit}>
            <KeyRound size={14} />{operation.busy ? "正在验证并更新…" : "修改密码并重新登录"}
          </Button>
        </div>
      </form>
    </Panel>
  </>;
}
