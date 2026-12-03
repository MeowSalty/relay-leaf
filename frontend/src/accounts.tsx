import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { useState } from "react";
import { api, clearSession, listQuery, sessionQuery, type Account, type MutationResult } from "./api";
import { useOperation } from "./resources";
import { Badge, Button, Confirm, DateTime, Empty, ErrorNotice, Field, Loading, MutationNotice, PageHeader, Panel, RefreshButton } from "./ui";

export function AccountsPage() {
  const client = useQueryClient();
  const query = useQuery(listQuery<Account>("/accounts"));
  const session = useQuery(sessionQuery);
  const operation = useOperation<MutationResult>();
  const [creating, setCreating] = useState(false);
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");

  async function refresh() {
    const result = await query.refetch();
    if (result.isSuccess) operation.clearError();
  }

  return <>
    <PageHeader title="管理账号" description="管理获准登录此控制台的账号。" actions={<>
      <RefreshButton busy={query.isFetching} onClick={() => void refresh()} />
      <Button onClick={() => setCreating((previous) => !previous)}><Plus size={16} />{creating ? "收起创建表单" : "创建账号"}</Button>
    </>} />
    <div className="section-stack">
      <MutationNotice data={operation.data} />
      {operation.error && <ErrorNotice error={operation.error} reload={operation.blocked ? () => void refresh() : undefined} />}
      {creating && <Panel title="创建账号">
        <form className="form" onSubmit={(event) => {
          event.preventDefault();
          if (operation.busy || operation.blocked) return;
          void operation.run(() => api("/accounts", { method: "POST", body: { username, password } }), async () => {
            setUsername("");
            setCreating(false);
            await query.refetch();
          });
          setPassword("");
        }}>
          <div className="form-grid">
            <Field label="用户名"><input required autoComplete="off" value={username} onChange={(event) => setUsername(event.target.value)} /></Field>
            <Field label="初始密码"><input required autoComplete="new-password" type="password" value={password} onChange={(event) => setPassword(event.target.value)} /></Field>
          </div>
          <div className="form-actions"><Button type="submit" disabled={operation.busy || operation.blocked}>创建账号</Button></div>
        </form>
      </Panel>}
      <Panel>
        {query.isLoading && <Loading />}
        {query.error && <div className="p-4"><ErrorNotice error={query.error} reload={() => void refresh()} /></div>}
        {query.data?.length === 0 && <Empty>暂无管理账号</Empty>}
        {!!query.data?.length && <div className="table-scroll"><table className="data-table">
          <thead><tr><th scope="col">用户名</th><th scope="col">编号</th><th scope="col">状态</th><th scope="col">操作</th></tr></thead>
          <tbody>{query.data.map((account) => <tr key={account.id}>
            <td className="font-medium">{account.username} {account.id === session.data?.account.id && <span className="text-muted-foreground">（当前账号）</span>}</td>
            <td className="table-id">{account.id}</td>
            <td><Badge tone={account.enabled ? "good" : "neutral"}>{account.enabled ? "启用" : "停用"}</Badge></td>
            <td>
              <Confirm label={account.enabled ? "停用" : "启用"}
                title={(account.enabled ? "停用 " : "启用 ") + account.username}
                description={account.enabled ? "账号将失去管理权限，其原有会话将失效。" : "账号可重新使用登录凭据建立会话。"}
                dangerous={account.enabled} disabled={operation.busy || operation.blocked}
                onConfirm={() => void operation.run(() => api("/accounts/" + encodeURIComponent(account.id) + "/state", {
                  method: "POST", body: { enabled: !account.enabled },
                }), async () => {
                  if (account.enabled && account.id === session.data?.account.id) await clearSession(client);
                  else await query.refetch();
                })} />
            </td>
          </tr>)}</tbody>
        </table></div>}
      </Panel>
    </div>
  </>;
}

export function PasswordPage() {
  const client = useQueryClient();
  const session = useQuery(sessionQuery);
  const operation = useOperation<void>();
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmation, setConfirmation] = useState("");
  return <>
    <PageHeader title="修改密码" description={session.data && <>当前登录账号为 {session.data.account.username}，会话于 <DateTime value={session.data.expires_at} /> 到期。</>} />
    <Panel title="账号密码">
      <form className="form max-w-lg" onSubmit={(event) => {
        event.preventDefault();
        if (!newPassword || newPassword !== confirmation || operation.busy || operation.blocked) return;
        void operation.run(() => api("/session/password", { method: "POST", body: {
          current_password: currentPassword, new_password: newPassword,
        } }), () => clearSession(client));
        setCurrentPassword("");
        setNewPassword("");
        setConfirmation("");
      }}>
        {operation.error && <ErrorNotice error={operation.error} reload={operation.blocked ? () => void session.refetch() : undefined} />}
        <Field label="当前密码"><input required type="password" autoComplete="current-password" value={currentPassword} onChange={(event) => setCurrentPassword(event.target.value)} /></Field>
        <Field label="新密码"><input required type="password" autoComplete="new-password" value={newPassword} onChange={(event) => setNewPassword(event.target.value)} /></Field>
        <Field label="确认新密码"><input required type="password" autoComplete="new-password" value={confirmation} onChange={(event) => setConfirmation(event.target.value)} /></Field>
        {confirmation && newPassword !== confirmation && <p role="alert">两次输入的新密码不同。</p>}
        <p className="text-muted-foreground">修改成功后，当前及其他旧会话都会结束。</p>
        <div className="form-actions"><Button type="submit" disabled={operation.busy || operation.blocked}>修改密码并重新登录</Button></div>
      </form>
    </Panel>
  </>;
}
