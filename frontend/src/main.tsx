import { QueryClient, QueryClientProvider, useIsFetching, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createRootRoute, createRoute, createRouter, Link, Outlet, RouterProvider, useRouterState,
} from "@tanstack/react-router";
import {
  Activity, ArrowUpRight, BarChart3, Cable, CircleUserRound, CodeXml, Database, GitFork, KeyRound,
  LogOut, Menu, Moon, ScanLine, Settings2, Shuffle, SlidersHorizontal, Sun, Users, Waypoints,
} from "lucide-react";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { createRoot } from "react-dom/client";
import { api, APIError, clearPrivateQueries, clearSession, sessionQuery, statusQuery, type Session } from "./api";
import { AccountsPage, PasswordPage } from "./accounts";
import { AdminTokensPage } from "./admin-tokens";
import { AnalyticsPage } from "./analytics";
import { notifyError, ToastViewport } from "./feedback";
import { LabelRenamePage, ReplaceCredentialPage, UpstreamAccessPage } from "./operations";
import { PublicationPage } from "./publication";
import { ObservationsPage } from "./observations";
import { NewUpstreamCredentialPage, ResourcePage, resourceNames, useActiveOperations, useOperation, type ResourceCategory } from "./resources";
import { SystemSettingsPage } from "./system-settings";
import { BrandMark, Button, Empty, ErrorNotice, Field, PageHeader, Panel } from "./ui";
import "./styles.css";

const groups = [
  { label: "工作区", links: [
    { path: "publication", title: "运行与发布", icon: Activity },
    { path: "analytics", title: "统计分析", icon: BarChart3 },
    { path: "observations", title: "用量与观测", icon: Database },
  ] },
  { label: "网关配置", links: [
    { path: "upstreams", title: "上游接入", icon: Cable },
    { path: "proxies", title: "出站代理", icon: Waypoints },
    { path: "request-profiles", title: "请求配置", icon: Settings2 },
    { path: "gateway-keys", title: "网关 Key", icon: ScanLine },
    { path: "models", title: "公开模型", icon: GitFork },
    { path: "policies", title: "策略源码", icon: CodeXml },
    { path: "label-rename", title: "标签改名", icon: Shuffle },
  ] },
  { label: "系统管理", links: [
    { path: "settings", title: "系统设置", icon: SlidersHorizontal },
    { path: "accounts", title: "管理账号", icon: Users },
    { path: "admin-tokens", title: "管理令牌", icon: KeyRound },
    { path: "password", title: "修改密码", icon: CircleUserRound },
  ] },
];

const rootRoute = createRootRoute({ component: Root });
const indexRoute = createRoute({ getParentRoute: () => rootRoute, path: "/", component: PublicationPage });
const categoryRoute = createRoute({ getParentRoute: () => rootRoute, path: "/$category", component: CategoryPage });
const recordRoute = createRoute({ getParentRoute: () => rootRoute, path: "/$category/$id", component: RecordPage });
const newCredentialRoute = createRoute({
  getParentRoute: () => rootRoute, path: "/upstreams/$upstreamId/credentials/new",
  component: () => <NewUpstreamCredentialPage upstreamId={newCredentialRoute.useParams().upstreamId} />,
});
const router = createRouter({
  routeTree: rootRoute.addChildren([indexRoute, categoryRoute, recordRoute, newCredentialRoute]),
  basepath: "/admin",
});
declare module "@tanstack/react-router" {
  interface Register { router: typeof router }
}

function isResource(category: string): category is ResourceCategory {
  return Object.hasOwn(resourceNames, category);
}

function CategoryPage() {
  const { category } = categoryRoute.useParams();
  if (isResource(category)) return <ResourcePage category={category} />;
  switch (category) {
    case "publication": return <PublicationPage />;
    case "analytics": return <AnalyticsPage />;
    case "label-rename": return <LabelRenamePage />;
    case "settings": return <SystemSettingsPage />;
    case "accounts": return <AccountsPage />;
    case "admin-tokens": return <AdminTokensPage />;
    case "observations": return <ObservationsPage />;
    case "password": return <PasswordPage />;
    default: return <NotFound />;
  }
}

function RecordPage() {
  const { category, id } = recordRoute.useParams();
  if (category === "upstreams" && id === "new") return <UpstreamAccessPage />;
  if (isResource(category)) return <ResourcePage category={category} id={id} />;
  if (category === "replace-credential") return <ReplaceCredentialPage id={id} />;
  return <NotFound />;
}

function NotFound() {
  return <><PageHeader title="页面不存在" description="所访问的管理路径不存在或已调整。" /><Panel><Empty><Link to="/">返回运行与发布</Link></Empty></Panel></>;
}

function Brand({ busy = false }: { busy?: boolean }) {
  const [relayKey, setRelayKey] = useState(0);
  const triggerRelay = () => {
    if (!busy) setRelayKey((count) => count + 1);
  };
  return <Link className="brand" to="/" onMouseEnter={triggerRelay} onClick={triggerRelay}>
    <BrandMark busy={busy} relayKey={relayKey} />
    <span><span className="brand-name">RelayLeaf</span><span className="brand-label">AI 网关控制台</span></span>
  </Link>;
}

function ThemeButton({ showLabel = false }: { showLabel?: boolean }) {
  const [dark, setDark] = useState(() => {
    try {
      const stored = localStorage.getItem("relay-leaf-theme");
      return stored ? stored === "dark" : matchMedia("(prefers-color-scheme: dark)").matches;
    } catch {
      return false;
    }
  });
  useEffect(() => {
    document.documentElement.dataset.theme = dark ? "dark" : "light";
  }, [dark]);
  function toggle() {
    const next = !dark;
    setDark(next);
    try { localStorage.setItem("relay-leaf-theme", next ? "dark" : "light"); } catch { /* theme still applies in memory */ }
  }
  const text = dark ? "浅色" : "深色";
  return <Button variant="outline" title={"切换为" + text + "模式"} aria-label={"切换为" + text + "模式"} onClick={toggle}>
    {dark ? <Sun size={14} /> : <Moon size={14} />}
    {showLabel && <span className="hidden sm:inline">{text}</span>}
  </Button>;
}

function Navigation({ credentialPage, indexActive, onNavigate }: {
  credentialPage: boolean; indexActive: boolean; onNavigate?: () => void;
}) {
  return <nav className="rail-links" aria-label="管理导航">{groups.map((group) => <div className="rail-group" key={group.label}>
    <h2>{group.label}</h2>
    {group.links.map(({ path, title, icon: Icon }) => {
      const forceActive = (credentialPage && path === "upstreams") || (indexActive && path === "publication");
      return <Link key={path} className="rail-link" to="/$category"
        params={{ category: path }} onClick={onNavigate}
        inactiveProps={forceActive ? { "data-status": "active", "aria-current": "location" } : undefined}>
        <Icon size={15} aria-hidden /><span>{title}</span>
      </Link>;
    })}
  </div>)}</nav>;
}

function Root() {
  const session = useQuery({ ...sessionQuery, refetchInterval: 60_000 });
  if (session.data) return <Workspace session={session.data} />;
  if (session.isLoading) return <div role="status" className="boot-screen">
    <div className="boot-status">
      <BrandMark size={40} busy />
      <span>正在读取…</span>
    </div>
  </div>;
  if (session.error) return <div className="login-screen"><div className="login">
    <div className="login-head"><Brand /><ThemeButton /></div>
    <ErrorNotice error={session.error} reload={() => void session.refetch()} />
  </div></div>;
  return <Login />;
}

function Workspace({ session }: { session: Session }) {
  const client = useQueryClient();
  const [loggingOut, setLoggingOut] = useState(false);
  const activeOps = useActiveOperations();
  const fetching = useIsFetching({ predicate: (query) => query.queryKey[0] !== "session" });
  const rawBusy = loggingOut || activeOps > 0 || fetching > 0;
  const [brandBusy, setBrandBusy] = useState(false);
  useEffect(() => {
    if (!rawBusy) {
      setBrandBusy(false);
      return;
    }
    const delay = loggingOut || activeOps > 0 ? 60 : 160;
    const timer = window.setTimeout(() => setBrandBusy(true), delay);
    return () => window.clearTimeout(timer);
  }, [rawBusy, loggingOut, activeOps]);
  const menu = useRef<HTMLDetailsElement>(null);
  const location = useRouterState({ select: (state) => state.location.pathname });
  const category = location.replace(/^\/admin(?=\/|$)/, "").split("/").filter(Boolean)[0];
  const indexActive = !category;
  const credentialPage = category === "credentials" || category === "replace-credential";
  const title = credentialPage ? resourceNames.credentials.title
    : groups.flatMap((group) => group.links).find((link) => link.path === category)?.title ?? "运行与发布";

  async function handleLogout() {
    if (loggingOut) return;
    setLoggingOut(true);
    try {
      await api("/session", { method: "DELETE" });
      await clearSession(client);
    } catch (error) {
      const err = error instanceof Error ? error : new Error(String(error));
      if (err instanceof APIError && err.status === 401) {
        await client.invalidateQueries({ queryKey: ["session"] });
      }
      notifyError(err, {
        title: "退出登录失败",
        dedupeKey: "logout-error",
        action: { label: "刷新会话状态", onClick: () => void client.invalidateQueries({ queryKey: ["session"] }) },
      });
    } finally {
      setLoggingOut(false);
    }
  }

  return <>
    <a href="#main" className="skip-link">跳到管理内容</a>
    <div className="app">
      <aside className="rail">
        <div className="rail-brand"><Brand busy={brandBusy} /></div>
        <Navigation credentialPage={credentialPage} indexActive={indexActive} />
        <div className="rail-footer">
          <span className="inline-flex items-center gap-1.5"><span className="rail-status-dot" aria-hidden />单实例 · 数据库模式</span>
        </div>
      </aside>
      <div className="workspace">
        <header className="topbar">
          <div className="top-title">
            <details className="mobile-menu" ref={menu}>
              <summary className="button button-quiet" aria-label="管理导航"><Menu size={18} /></summary>
              <Navigation credentialPage={credentialPage} indexActive={indexActive} onNavigate={() => { if (menu.current) menu.current.open = false; }} />
            </details>
            <span className="top-crumb-root">控制台</span>
            <span className="top-crumb-sep" aria-hidden>/</span>
            <span className="truncate font-semibold">{title}</span>
          </div>
          <div className="top-actions">
            <div className="top-user" title={"当前登录管理员：" + session.account.username}>
              <CircleUserRound size={14} aria-hidden /><span>{session.account.username}</span>
            </div>
            <ThemeButton showLabel />
            <Button variant="outline" disabled={loggingOut} title="直接注销当前登录会话"
              onClick={() => void handleLogout()}>
              <LogOut size={14} />退出
            </Button>
          </div>
        </header>
        <main id="main" tabIndex={-1} className="content">
          <Outlet />
        </main>
      </div>
    </div>
  </>;
}

function Login() {
  const client = useQueryClient();
  const status = useQuery(statusQuery);
  const operation = useOperation<Session>();
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const uninitialized = status.data?.initialization === "uninitialized";

  function submit(event: FormEvent) {
    event.preventDefault();
    if (operation.busy || uninitialized) return;
    void operation.run(() => api("/session", { method: "POST", body: { username, password } }), async (session) => {
      setPassword("");
      clearPrivateQueries(client);
      client.setQueryData(["session"], session);
      await client.invalidateQueries({ queryKey: ["status"] });
    });
  }

  return <main className="login-screen">
    <div className="login">
      <div className="login-head"><Brand busy={operation.busy} /><ThemeButton showLabel /></div>
      <Panel>
        <form className="form" onSubmit={submit}>
          <div>
            <h1>登录管理控制台</h1>
            <p className="mt-1 text-xs text-muted-foreground">使用部署授权的管理账号建立会话。</p>
          </div>
          {uninitialized && <div className="notice notice-warn"><GitFork size={16} /><div>
            <strong>尚未初始化管理账号</strong>
            <p>请先在部署主机执行 <code>relay-leaf admin init --username admin</code> 建立首个管理员账号，完成后刷新本页登录。</p>
          </div></div>}
          {status.error && <ErrorNotice error={status.error} reload={() => void status.refetch()} />}
          {operation.error && <ErrorNotice error={operation.error} reload={operation.blocked ? () => void client.invalidateQueries({ queryKey: ["session"] }) : undefined} />}
          <Field label="管理用户名">
            <input required name="username" autoComplete="username" placeholder="请输入用户名"
              value={username} onChange={(event) => setUsername(event.target.value)} />
          </Field>
          <Field label="登录密码">
            <input required name="password" type="password" autoComplete="current-password" placeholder="请输入密码"
              value={password} onChange={(event) => setPassword(event.target.value)} />
          </Field>
          <Button type="submit" className="w-full" disabled={operation.busy || uninitialized}>
            {operation.busy ? "正在验证身份…" : <>登录管理台 <ArrowUpRight size={14} /></>}
          </Button>
        </form>
      </Panel>
    </div>
  </main>;
}

const client = new QueryClient({
  defaultOptions: {
    queries: { retry: false, staleTime: 0 },
    mutations: { retry: false },
  },
});
const container = document.getElementById("root");
if (!container) throw new Error("Missing root element");
createRoot(container).render(<QueryClientProvider client={client}><RouterProvider router={router} /><ToastViewport /></QueryClientProvider>);
