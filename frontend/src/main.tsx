import { QueryClient, QueryClientProvider, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createRootRoute, createRoute, createRouter, Link, Outlet, RouterProvider, useRouterState,
} from "@tanstack/react-router";
import {
  Activity, ArrowUpRight, Cable, CircleUserRound, CodeXml, Database, GitFork,
  Layers3, Leaf, LogOut, Menu, Moon, ScanLine, Settings2, Shuffle, Sun, Users, Zap,
} from "lucide-react";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { createRoot } from "react-dom/client";
import { api, clearPrivateQueries, clearSession, sessionQuery, statusQuery, type Session } from "./api";
import { AccountsPage, PasswordPage } from "./accounts";
import { LabelRenamePage, MinimalAccessPage, ReplaceCredentialPage, UpstreamAccessPage } from "./operations";
import { PublicationPage } from "./publication";
import { ObservationsPage } from "./observations";
import { NewUpstreamCredentialPage, ResourcePage, resourceNames, useOperation, type ResourceCategory } from "./resources";
import { Button, Confirm, Empty, ErrorNotice, Field, Loading, PageHeader, Panel } from "./ui";
import "./styles.css";

const groups = [
  { label: "工作区", links: [
    { path: "publication", title: "运行与发布", icon: Activity },
    { path: "minimal-access", title: "最小接入", icon: Zap },
    { path: "observations", title: "用量与观测", icon: Database },
  ] },
  { label: "网关配置", links: [
    { path: "upstreams", title: "上游接入", icon: Cable },
    { path: "request-profiles", title: "请求配置", icon: Settings2 },
    { path: "gateway-keys", title: "网关 Key", icon: ScanLine },
    { path: "models", title: "模型映射", icon: GitFork },
    { path: "policies", title: "策略源码", icon: CodeXml },
    { path: "label-rename", title: "标签改名", icon: Shuffle },
  ] },
  { label: "管理", links: [
    { path: "accounts", title: "管理账号", icon: Users },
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
    case "minimal-access": return <MinimalAccessPage />;
    case "label-rename": return <LabelRenamePage />;
    case "accounts": return <AccountsPage />;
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
  return <><PageHeader title="页面不存在" /><Panel><Empty><Link to="/">返回运行与发布</Link></Empty></Panel></>;
}

function Brand() {
  return <Link className="brand" to="/">
    <span className="brand-mark"><Leaf size={20} aria-hidden /></span>
    <span><span className="brand-name">relay-leaf</span><span className="brand-label">网关管理</span></span>
  </Link>;
}

function ThemeButton() {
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
  return <Button variant="quiet" title={dark ? "切换浅色" : "切换深色"} aria-label={dark ? "切换浅色" : "切换深色"} onClick={toggle}>
    {dark ? <Sun size={17} /> : <Moon size={17} />}
  </Button>;
}

function Navigation({ credentialPage, onNavigate }: { credentialPage: boolean; onNavigate?: () => void }) {
  return <nav className="rail-links" aria-label="管理导航">{groups.map((group) => <div className="rail-group" key={group.label}>
    <h2>{group.label}</h2>
    {group.links.map(({ path, title, icon: Icon }) => <Link key={path} className="rail-link" to="/$category"
      params={{ category: path }} onClick={onNavigate}
      inactiveProps={credentialPage && path === "upstreams" ? { "data-status": "active", "aria-current": "location" } : undefined}>
      <Icon size={16} aria-hidden />{title}
    </Link>)}
  </div>)}</nav>;
}

function Root() {
  const session = useQuery({ ...sessionQuery, refetchInterval: 60_000 });
  if (session.data) return <Workspace session={session.data} />;
  if (session.isLoading) return <Loading />;
  if (session.error) return <div className="login-screen"><div className="login">
    <Brand /><ErrorNotice error={session.error} reload={() => void session.refetch()} />
  </div></div>;
  return <Login />;
}

function Workspace({ session }: { session: Session }) {
  const client = useQueryClient();
  const logout = useOperation<void>();
  const menu = useRef<HTMLDetailsElement>(null);
  const location = useRouterState({ select: (state) => state.location.pathname });
  const category = location.replace(/^\/admin(?=\/|$)/, "").split("/").filter(Boolean)[0];
  const credentialPage = category === "credentials" || category === "replace-credential";
  const title = credentialPage ? resourceNames.credentials.title
    : groups.flatMap((group) => group.links).find((link) => link.path === category)?.title ?? "运行与发布";
  return <>
    <a href="#main" className="skip-link">跳到管理内容</a>
    <div className="app">
      <aside className="rail">
        <div className="rail-brand"><Brand /></div>
        <Navigation credentialPage={credentialPage} />
        <div className="rail-footer"><span className="rail-link"><Database size={16} />单实例 · 数据库模式</span></div>
      </aside>
      <div className="workspace">
        <header className="topbar">
          <div className="top-title">
            <details className="mobile-menu" ref={menu}>
              <summary className="button button-quiet" aria-label="管理导航"><Menu size={19} /></summary>
              <Navigation credentialPage={credentialPage} onNavigate={() => { if (menu.current) menu.current.open = false; }} />
            </details>
            <Layers3 size={16} aria-hidden /><span>{title}</span>
          </div>
          <div className="top-actions">
            <div className="top-user" title={session.account.username}><CircleUserRound size={17} /><span>{session.account.username}</span></div>
            <ThemeButton />
            <Confirm label={<><LogOut size={15} />退出</>} title="退出管理台" description="将结束当前登录会话。"
              disabled={logout.busy} dangerous={false} onConfirm={() => void logout.run(() => api("/session", { method: "DELETE" }), () => clearSession(client))} />
          </div>
        </header>
        <main id="main" tabIndex={-1} className="content">
          {logout.error && <div className="mb-4"><ErrorNotice error={logout.error} reload={() => void client.invalidateQueries({ queryKey: ["session"] })} /></div>}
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
  function submit(event: FormEvent) {
    event.preventDefault();
    if (operation.busy) return;
    void operation.run(() => api("/session", { method: "POST", body: { username, password } }), async (session) => {
      clearPrivateQueries(client);
      client.setQueryData(["session"], session);
      await client.invalidateQueries({ queryKey: ["status"] });
    });
    setPassword("");
  }
  return <main className="login-screen"><div className="login">
    <div className="flex items-start justify-between"><Brand /><ThemeButton /></div>
    <Panel>
      <form className="form" onSubmit={submit}>
        <h1>登录管理台</h1>
        {status.data?.initialization === "uninitialized" && <div className="notice notice-warn"><GitFork size={17} /><div>
          尚未初始化管理账号。请在部署主机执行 <code>admin init</code>，再刷新此页面。
        </div></div>}
        {status.error && <ErrorNotice error={status.error} reload={() => void status.refetch()} />}
        {operation.error && <ErrorNotice error={operation.error} reload={operation.blocked ? () => void client.invalidateQueries({ queryKey: ["session"] }) : undefined} />}
        <Field label="用户名"><input required name="username" autoComplete="username" value={username} onChange={(event) => setUsername(event.target.value)} /></Field>
        <Field label="密码"><input required name="password" type="password" autoComplete="current-password" value={password} onChange={(event) => setPassword(event.target.value)} /></Field>
        <Button type="submit" disabled={operation.busy || status.data?.initialization === "uninitialized"}>登录 <ArrowUpRight size={15} /></Button>
      </form>
    </Panel>
  </div></main>;
}

const client = new QueryClient({
  defaultOptions: {
    queries: { retry: false, staleTime: 0 },
    mutations: { retry: false },
  },
});
const container = document.getElementById("root");
if (!container) throw new Error("Missing root element");
createRoot(container).render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>);
