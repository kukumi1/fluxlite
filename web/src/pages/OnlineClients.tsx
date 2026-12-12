import { useState, type ReactNode } from "react";
import { Network, Route as RouteIcon, Server, Users } from "lucide-react";
import type { EntryState, OnlineClient, OnlineIPs, OnlineUse } from "../api";
import { EmptyState } from "../components/EmptyState";
import { Flag } from "../components/Flag";
import { ListToolbar } from "../components/ListToolbar";
import { Banner } from "../components/Modal";
import { PageHeader } from "../components/PageHeader";
import { describeAge } from "../lib/format";
import { isStandIn, useNow } from "../lib/online-ips";
import { regionOf } from "../lib/region";
import "../components/online-peers.css";
import "./management-redesign.css";

const BLIND_SHORT: Record<EntryState, string> = {
  pending: "还没问过",
  ok: "",
  no_agent: "入口机 agent 不在线",
  outdated: "agent 待升级",
  failed: "agent 没答上来",
};

/** 经中转来的：从链路入口看到的客户端，或中转机、NAT 网关这类替身。 */
function viaRoute(c: OnlineClient): boolean {
  return isStandIn(c) || c.uses.some((u) => u.route);
}

function searchText(c: OnlineClient): string {
  return [c.ip, c.region, c.isp, c.machine, c.gateway, c.gateway && "NAT 网关", ...c.uses.flatMap((u) => [u.node, u.machine, u.route])].join(" ").toLowerCase();
}

/** 流量审计页的「在线 IP」：全面板此刻有谁在连、各自用着哪些节点，一张表看完。 */
export function OnlineClients({ online, switcher }: { online: OnlineIPs | null; switcher: ReactNode }) {
  const [search, setSearch] = useState("");
  const [filter, setFilter] = useState("all");
  const now = useNow(5000);

  const clients = online?.clients ?? [];
  const people = clients.filter((c) => !isStandIn(c));
  const blind = online?.blind ?? [];
  const minutes = Math.max(1, Math.round((online?.window_sec ?? 120) / 60));
  const searched = clients.filter((c) => searchText(c).includes(search.trim().toLowerCase()));
  const shown = searched.filter((c) => filter === "all" || (filter === "relay" ? viaRoute(c) : !viaRoute(c)));
  const nodes = new Set(clients.flatMap((c) => c.uses.filter((u) => u.node).map((u) => `${u.machine}/${u.node}`)));

  return (
    <div className="management-page audit-management online-management">
      <PageHeader
        title="流量审计"
        titleAside={switcher}
        desc={`最近 ${minutes} 分钟内连到各节点和链路的客户端 IP，有人上线或离开会自动更新。只在面板内存里，不落库。`}
      />

      {blind.length > 0 && (
        <Banner kind="warn">
          这几条链路的入口看不到谁在连，表里不包括它们的客户端：
          {blind.map((b) => `${b.name}（${BLIND_SHORT[b.state]}）`).join("、")}
        </Banner>
      )}

      <dl className="stat-strip">
        <div className="tone-lime"><i><Users size={16} /></i><dt>在线 IP</dt><dd>{people.length}</dd></div>
        <div className="tone-sky"><i><Server size={16} /></i><dt>有人在用的节点</dt><dd>{nodes.size}</dd></div>
        <div className="tone-lilac"><i><RouteIcon size={16} /></i><dt>经链路来的</dt><dd>{people.filter(viaRoute).length}</dd></div>
        <div className="tone-peach"><i><Network size={16} /></i><dt>看不到的链路</dt><dd>{blind.length}</dd></div>
      </dl>

      <ListToolbar
        search={search}
        onSearch={setSearch}
        searchLabel="搜索在线 IP"
        placeholder="搜索 IP、地区、运营商、节点或链路…"
        filterLabel="按来路筛选"
        filter={filter}
        onFilter={setFilter}
        filters={[
          { value: "all", label: "全部", count: searched.length },
          { value: "direct", label: "直连", count: searched.filter((c) => !viaRoute(c)).length },
          { value: "relay", label: "经链路", count: searched.filter(viaRoute).length },
        ]}
      />

      {online === null ? (
        <p className="online-empty">正在获取…</p>
      ) : shown.length === 0 ? (
        <EmptyState
          icon={<Users size={22} />}
          title={clients.length === 0 ? "现在没有客户端在连" : "没有符合条件的 IP"}
          desc={clients.length === 0 ? "有人连上节点或链路后，几秒内就会出现在这里。" : "换个关键词或筛选试试。"}
        />
      ) : (
        <div className="online-board" role="list" aria-label="在线客户端">
          {shown.map((c) => (
            <ClientRow key={`${c.gateway ?? ""}/${c.ip}`} client={c} now={now} />
          ))}
        </div>
      )}

      <p className="online-foot">
        直连节点的 IP 来自它的 sing-box 日志；经链路来的来自链路入口机的 agent，只看得到 TCP。同一个人经链路连到节点只算一次，记在节点上。面板里的机器转发了面板链路以外的连接时单独列出；NAT 机的机器商把来源改写成网关内网地址的，也单独列成「NAT 网关」。这两类都不算在线 IP。归属地来自 ip2region 离线库，只在面板服务器上查，仅供参考。
      </p>
    </div>
  );
}

function ClientRow({ client: c, now }: { client: OnlineClient; now: number }) {
  const age = Math.max(0, now - new Date(c.last_seen).getTime());
  return (
    <div role="listitem" className={`online-board-row${age < 15000 ? " is-fresh" : ""}${isStandIn(c) ? " is-hop" : ""}`}>
      <div className="online-board-who">
        <span className="online-ip">{c.ip}</span>
        {c.machine ? (
          <span className="online-where" title="这台机器在替别人转发，但面板里没有对应的链路，所以看不到它背后真正的客户端">
            <span>自己的机器 {c.machine}</span>
            <em>在中转，背后的人看不到</em>
          </span>
        ) : c.gateway ? (
          <span className="online-where" title="这台机器的机器商在网关上改写了来源地址，直连它的人都显示成这个内网地址，真实来源拿不到。走面板链路进来的人在入口那边看得到">
            <span>{c.gateway} 的 NAT 网关</span>
            <em>来源被机器商改写，直连的人看不到</em>
          </span>
        ) : (
          <span className="online-where">
            <span>{c.region || "未知位置"}</span>
            {c.isp && <em>{c.isp}</em>}
          </span>
        )}
      </div>
      <div className="online-board-uses">
        {c.uses.map((u) => (
          <UseChip key={`${u.machine}/${u.node}/${u.route}`} use={u} />
        ))}
      </div>
      <time className="online-age" dateTime={c.last_seen} title={new Date(c.last_seen).toLocaleString("zh-CN")}>
        {age < 15000 ? "刚刚" : describeAge(age)}
      </time>
    </div>
  );
}

function UseChip({ use: u }: { use: OnlineUse }) {
  if (!u.node) {
    return (
      <span className="online-use route-only" title="链路落地不是面板管理的节点">
        <RouteIcon size={12} />
        {u.route}
      </span>
    );
  }
  const code = u.machine ? regionOf(u.machine) : null;
  return (
    <span className="online-use" title={u.machine ? `${u.machine} 上的节点` : undefined}>
      {code && <Flag code={code} className="chip-flag" />}
      <b>{u.node}</b>
      {u.route && <small>经 {u.route}</small>}
    </span>
  );
}
