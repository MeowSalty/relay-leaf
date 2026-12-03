import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Activity, ArrowUpRight, Boxes, Clock3, Database, KeyRound, Settings2 } from "lucide-react";
import { listQuery, statusQuery, type Application } from "./api";
import type { Item } from "./configuration";
import { ApplicationBadge, Badge, Empty, ErrorNotice, Loading, PageHeader, Panel, RefreshButton } from "./ui";

interface Publication {
  request_profile_id: string;
  application: Application;
  active: boolean;
  message?: string;
}

export function PublicationPage() {
  const status = useQuery(statusQuery);
  const publication = useQuery({
    ...listQuery<Publication>("/publication"),
    queryKey: ["publication"],
    refetchInterval: (query) => query.state.data?.items.some((entry) => entry.application === "pending") ? 5000 : false,
  });
  const upstreams = useQuery(listQuery<Item>("/upstreams"));
  const credentials = useQuery(listQuery<Item>("/credentials"));
  const profiles = useQuery(listQuery<Item>("/request-profiles"));
  const keys = useQuery(listQuery<Item>("/gateway-keys"));
  const inventory = [
    { path: "upstreams", title: "上游接入", query: upstreams, icon: Boxes },
    { path: "credentials", title: "上游凭据", query: credentials, icon: Database },
    { path: "request-profiles", title: "请求配置", query: profiles, icon: Settings2 },
    { path: "gateway-keys", title: "网关 Key", query: keys, icon: KeyRound },
  ];
  const state = status.data?.publication;
  const stateTitle = { ready: "可提供服务", pending: "等待发布", unavailable: "当前不可用" };
  function refresh() {
    void status.refetch();
    void publication.refetch();
    inventory.forEach(({ query }) => { void query.refetch(); });
  }
  return <>
    <PageHeader title="运行与发布" description="查看网关的运行状态和各请求配置的当前生效结果。" actions={<>
      <RefreshButton busy={status.isFetching || publication.isFetching} onClick={refresh} />
      <Link className="button button-default" to="/$category" params={{ category: "minimal-access" }}>新建接入 <ArrowUpRight size={15} /></Link>
    </>} />
    <div className="section-stack">
      <div className="status-board">
        <Panel title="数据面">
          {status.error ? <div className="p-4"><ErrorNotice error={status.error} reload={() => void status.refetch()} /></div>
            : <div className="state-intro">
              <span className="state-icon"><Activity size={24} /></span>
              <div>
                <Badge tone={state === "ready" ? "good" : state === "unavailable" ? "danger" : "warn"}>{state ? "状态已核实" : "状态待核实"}</Badge>
                <h2>{state ? stateTitle[state] : "正在读取"}</h2>
              </div>
            </div>}
        </Panel>
        <Panel title="配置对象">
          <div className="inventory">{inventory.map(({ path, title, query, icon: Icon }) =>
            <Link key={path} to="/$category" params={{ category: path }}>
              <div className="flex items-center gap-2"><Icon size={14} />{title}</div>
              <strong>{query.data?.length ?? "—"}</strong>
            </Link>)}</div>
        </Panel>
      </div>
      <Panel title="请求配置发布" description="保存态和活动态分别显示。">
        {publication.isLoading && <Loading />}
        {publication.error && <div className="p-4"><ErrorNotice error={publication.error} reload={() => void publication.refetch()} /></div>}
        {publication.data?.length === 0 && <Empty><Clock3 size={17} />暂无可核实的发布记录</Empty>}
        {!!publication.data?.length && <div className="table-scroll"><table className="data-table">
          <thead><tr><th scope="col">请求配置</th><th scope="col">应用结果</th><th scope="col">活动输入</th><th scope="col">说明</th></tr></thead>
          <tbody>{publication.data.map((item) => <tr key={item.request_profile_id}>
            <td><Link to="/$category/$id" params={{ category: "request-profiles", id: item.request_profile_id }}>#{item.request_profile_id}</Link></td>
            <td><ApplicationBadge application={item.application} /></td>
            <td><Badge tone={item.active ? "good" : "neutral"}>{item.active ? "可用" : "无活动输入"}</Badge></td>
            <td>{item.message || "—"}</td>
          </tr>)}</tbody>
        </table></div>}
      </Panel>
    </div>
  </>;
}
