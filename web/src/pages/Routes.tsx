import { SortHandle, useManualOrder } from "../components/ManualOrder";
import { useEffect, useState } from "react";
import {
  api,
  ApiError,
  type ApplyResult,
  type Node,
  type DailyTraffic,
  type Route,
  type RouteHop,
  type RouteInput,
  type QuotaState,
  type RouteStatus,
  type Traffic,
  type VerifyReport,
  ipv6DialAddress,
  ipv6Reachable,
  isEmbedMode,
} from "../api";
import { ArrowDown, ArrowUp, BarChart3, DoorOpen, Gauge, Globe, MapPin, Pencil, Play, Plus, ShieldCheck, Signpost, Square, Trash2, Waypoints, X } from "lucide-react";
import { Banner, Modal } from "../components/Modal";
import { useConfirm } from "../components/ConfirmDialog";
import { ActionButton } from "../components/ActionButton";
import { Card } from "../components/Card";
import { CopyIconButton } from "../components/CopyButton";
import { Flag } from "../components/Flag";
import { EmptyState, PulseNodesButton } from "../components/EmptyState";
import { ListToolbar } from "../components/ListToolbar";
import { PageHeader } from "../components/PageHeader";
import { Drawer } from "../components/Drawer";
import { ChoiceGroup, DrawerActions, FormBlock, SwitchField } from "../components/DrawerForm";
import { useLayoutView, ViewSwitch } from "../components/ViewSwitch";
import { OnlineChip, OnlinePeersDialog } from "../components/OnlinePeers";
import { useOnlineIPs } from "../lib/online-ips";
import "./management-redesign.css";
import { regionOf, toneOf } from "../lib/region";
import { ageOf, describeAge, formatBytes, staleAfterMs } from "../lib/format";

type Family = "v4" | "v6";

const FAMILY_KEY = "fluxlite-routes-family";

const FAMILY_OPTIONS = [
  { id: "v4", label: "IPv4 转发" },
  { id: "v6", label: "IPv6 转发" },
] as const;

function storedFamily(): Family {
  return localStorage.getItem(FAMILY_KEY) === "v6" ? "v6" : "v4";
}

// entryAddress is what a client actually points at: the entry node's reachable
// host paired with the route's entry port. For a NAT box the reachable host is
// the mapped address the provider gave out, not anything the machine knows
// about itself, which is why it comes from the node record rather than a probe.
function entryAddress(route: Route, nodes: Node[]): string {
  const entry = nodes.find((n) => n.id === route.hops[0]?.node_id);
  // 开了 IPv6 入口就必须显示 v6 地址：host 永远是面板拨号用的 v4，照搬它会让
  // 一个已经生效的 v6 入口看起来跟没开一样，用户照着填还是走 v4。
  if (route.listen_ipv6 && entry && ipv6DialAddress(entry)) {
    return `[${ipv6DialAddress(entry)}]:${route.entry_port}`;
  }
  return `${entry?.host ?? "?"}:${route.entry_port}`;
}

function hostOf(address: string): string {
  const cut = address.lastIndexOf(":");
  return (cut > 0 ? address.slice(0, cut) : address).replace(/^\[|\]$/g, "");
}

const HEALTH_LABEL: Record<"ok" | "down" | "unknown" | "off", string> = {
  ok: "运行中",
  down: "转发异常",
  unknown: "状态未知",
  off: "已停用",
};

function RegionBadge({ name, landing = false }: { name: string | undefined; landing?: boolean }) {
  const code = regionOf(name);
  return (
    <span className={`hop-region tone-${toneOf(code)}${landing ? " landing" : ""}`} title={code ?? undefined} aria-hidden>
      {code ?? <Globe size={15} />}
      {code && <Flag code={code} />}
    </span>
  );
}

// HostPort lets an address wrap before its port and nowhere else first, so a
// long landing host reads "host / :port" instead of breaking at a hyphen.
function HostPort({ address }: { address: string }) {
  const cut = address.lastIndexOf(":");
  if (cut <= 0) return <>{address}</>;
  return <>{address.slice(0, cut)}<wbr />{address.slice(cut)}</>;
}

// onNodeIdentity spells out what a route is called on the machines. A display
// name of "腾讯-IX-TW-SC" gives no hint that the unit to inspect is tw-b, and
// that is exactly what an operator needs at the moment they are logged in.
function onNodeIdentity(slug: string): string {
  return (
    `节点上的标识：${slug}\n` +
    `服务：fluxlite-relay@${slug}（OpenRC 为 fluxlite-${slug}）\n` +
    `配置：/etc/fluxlite/realm/${slug}.toml`
  );
}

// HopState separates "nobody has looked yet" from "looked, and it is down"
// from "the answer we have has stopped being refreshed". Collapsing any two of
// them would show an outage as healthy or a healthy relay as broken.
type HopState =
  | { kind: "unknown" }
  | { kind: "up" }
  | { kind: "down" }
  | { kind: "stale"; since: number; wasRunning: boolean };

// linkDead is a hop whose relay runs but whose latest dial of its next hop or
// landing failed. Only a recent verdict counts: an old one describes a link as
// it was, and the sampler has since stopped reaching that machine.
function linkDead(hop: RouteHop): boolean {
  const age = ageOf(hop.reach_at);
  return hop.reachable === false && age !== null && age <= staleAfterMs;
}

function hopStateHint(state: HopState): string | undefined {
  switch (state.kind) {
    case "unknown":
      return "尚未采样，运行状态未知";
    case "down":
      return "转发进程未在运行";
    case "stale":
      return `已 ${describeAge(state.since)}未能采样，最后一次为${
        state.wasRunning ? "运行中" : "已停止"
      }，当前状态未知`;
    default:
      return undefined;
  }
}

// Link is the arrow between a hop and whatever it forwards to, carrying that
// leg's measured latency. An unmeasured leg shows no number rather than a
// zero, which would read as "instant".
function Link({ ms, at, dead }: { ms: number | null; at: string | null; dead: boolean }) {
  if (dead) {
    return (
      <span className="arrow" title="最近一次检测连不上下一跳或落地">
        →<span className="lat dead">不通</span>
      </span>
    );
  }
  if (ms === null) return <span className="arrow">→</span>;
  const age = ageOf(at);
  const stale = age !== null && age > staleAfterMs;
  return (
    <span
      className="arrow"
      title={
        age === null
          ? undefined
          : stale
            ? `测于 ${describeAge(age)}，此后未能再测到，该数字已不代表现状`
            : `测于 ${describeAge(age)}`
      }
    >
      →
      <span className={`lat ${stale ? "stale" : ""}`}>
        {ms}ms{stale && " ⚠"}
      </span>
    </span>
  );
}

// QuotaBar shows how much of a route's allowance is gone.
//
// An unmeasured period is not drawn as 0% used. The panel does not enforce a
// quota it cannot measure, and a bar sitting reassuringly at zero would imply
// the opposite of that.
function QuotaBar({ route, state }: { route: Route; state: QuotaState | undefined }) {
  const quota = route.quota_bytes;
  if (!quota) return null;

  if (!state || !state.measured) {
    return (
      <div className="muted" style={{ marginTop: 4, fontSize: 13 }}>
        额度：{formatBytes(quota)} / 周期{" "}
        <span className="tag warn" title="本周期还没有任何计数，无法判断用了多少，额度暂不执行">
          未计量
        </span>
      </div>
    );
  }

  const ratio = state.used_bytes / quota;
  const pct = Math.min(100, Math.round(ratio * 100));
  const tone = ratio >= 1 ? "err" : ratio >= 0.8 ? "warn" : "ok";

  return (
    <div style={{ marginTop: 10 }}>
      <div className="spread muted" style={{ marginBottom: 0, fontSize: 13 }}>
        <span>
          额度 {formatBytes(state.used_bytes)} / {formatBytes(quota)}
        </span>
        <span
          className={ratio >= 0.8 ? `tag ${tone}` : undefined}
          title={`本周期自 ${state.period_start} 起，每月 ${route.quota_reset_day} 号重置`}
        >
          {pct}%
        </span>
      </div>
      <div className="progress">
        <div className={`progress-bar ${tone === "ok" ? "" : tone}`} style={{ width: `${pct}%` }} />
      </div>
      {route.quota_paused_at && (
        <div
          className="tag err"
          style={{ marginTop: 8 }}
          title="下个周期开始后会自动恢复；想立刻恢复就调高额度"
        >
          已达额度，面板已自动停止
        </div>
      )}
    </div>
  );
}

export function Routes() {
  const [search, setSearch] = useState("");
  const [enabledFilter, setEnabledFilter] = useState("all");
  const [routes, setRoutes] = useState<Route[]>([]);
  const [nodes, setNodes] = useState<Node[]>([]);
  const needsMachine = isEmbedMode() && nodes.length === 0;
  const [statuses, setStatuses] = useState<RouteStatus[]>([]);
  const [traffic, setTraffic] = useState<Record<string, Traffic>>({});
  const [quotas, setQuotas] = useState<QuotaState[]>([]);
  const [trafficFor, setTrafficFor] = useState<Route | null>(null);
  const [onlineFor, setOnlineFor] = useState<Route | null>(null);
  const online = useOnlineIPs();
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [warning, setWarning] = useState("");
  const [busyId, setBusyId] = useState<number | null>(null);
  const [editing, setEditing] = useState<Route | null>(null);
  const [creating, setCreating] = useState(false);
  const [applyResult, setApplyResult] = useState<ApplyResult | null>(null);
  const [verifyReport, setVerifyReport] = useState<VerifyReport | null>(null);
  const [view, chooseView] = useLayoutView("fluxlite-routes-view", "card");
  const [family, setFamily] = useState<Family>(storedFamily);
  const [confirm, confirmDialog] = useConfirm();

  const order = useManualOrder({
    items: routes, setItems: setRoutes, save: api.reorderRoutes, reload: api.listRoutes, onError: setError,
    disabled: busyId !== null || creating || !!editing,
  });

  function chooseFamily(next: Family) {
    setFamily(next);
    localStorage.setItem(FAMILY_KEY, next);
  }

  const fail = (err: unknown) => setError(err instanceof ApiError ? err.message : "请求失败");
  const nodeName = (id: number) => nodes.find((n) => n.id === id)?.name ?? `#${id}`;

  async function load() {
    const version = order.readVersion();
    try {
      const [r, n, s, t, q] = await Promise.all([
        api.listRoutes(),
        api.listNodes(),
        api.status(),
        api.traffic(),
        api.quotas(),
      ]);
      if (order.acceptsRead(version)) setRoutes(r ?? []);
      setNodes(n ?? []);
      setStatuses(s ?? []);
      setTraffic(t ?? {});
      setQuotas(q ?? []);
    } catch (err) {
      fail(err);
    }
  }

  useEffect(() => {
    void load();
  }, []);

  // Liveness and latency are both resampled in the background and served from
  // the database, so polling them costs two queries rather than an SSH session
  // per hop.
  useEffect(() => {
    const timer = setInterval(() => {
      const version = order.readVersion();
      // Pulse can add the first machine without remounting this iframe.
      Promise.all([api.listRoutes(), api.status(), api.traffic(), api.quotas(), needsMachine ? api.listNodes() : undefined])
        .then(([r, s, t, q, machines]) => {
          if (order.acceptsRead(version)) setRoutes(r ?? []);
          if (machines?.length) setNodes(machines);
          setStatuses(s ?? []);
          setTraffic(t ?? {});
          setQuotas(q ?? []);
        })
        .catch(() => {
          // A failed poll leaves the previous state on screen. Raising it as an
          // error banner would bury whatever the operator is actually doing.
        });
    }, 10000);
    return () => clearInterval(timer);
  }, [needsMachine]);

  function hopState(routeId: number, hopOrder: number): HopState {
    const entry = statuses
      .find((s) => s.route_id === routeId)
      ?.hops.find((h) => h.hop_order === hopOrder);
    if (!entry || entry.running === null) return { kind: "unknown" };

    const age = ageOf(entry.checked_at);
    // A sample that stopped refreshing describes a node that stopped
    // answering. Reporting its last "up" as current would hide an outage.
    if (age !== null && age > staleAfterMs) {
      return { kind: "stale", since: age, wasRunning: entry.running };
    }
    return { kind: entry.running ? "up" : "down" };
  }

  async function act(
    id: number,
    fn: () => Promise<void>,
  ) {
    setBusyId(id);
    setError("");
    setNotice("");
    setWarning("");
    try {
      await fn();
      await load();
    } catch (err) {
      fail(err);
    } finally {
      setBusyId(null);
    }
  }

  const quotaOf = (routeID: number) => quotas.find((q) => q.route_id === routeID);

  // A route is only as healthy as its worst hop: one stopped relay breaks it,
  // and one hop nobody could sample leaves the whole route unknown.
  function healthOf(route: Route): "ok" | "down" | "unknown" | "off" {
    if (!route.enabled) return "off";
    const states = route.hops.map((hop) => hopState(route.id, hop.hop_order).kind);
    if (states.includes("down") || route.hops.some(linkDead)) return "down";
    if (states.some((kind) => kind !== "up")) return "unknown";
    return "ok";
  }

  function chainOf(route: Route) {
    return (
      <div className="chain management-chain">
        {route.hops.map((hop, index) => {
          const state = hopState(route.id, hop.hop_order);
          return (
            <span key={hop.hop_order} className="chain management-chain-leg">
              <span
                className={`hop ${state.kind === "down" ? "down" : ""} ${
                  state.kind === "stale" ? "unsure" : ""
                }`}
                title={hopStateHint(state)}
              >
                <RegionBadge name={nodes.find((n) => n.id === hop.node_id)?.name} />
                <small className="management-hop-label">{index === 0 ? "入口机器" : `中继 ${index}`}</small>
                <strong>{nodeName(hop.node_id)}</strong>
                {index === 0 ? <span className="management-hop-address"><code><HostPort address={entryAddress(route, nodes)} /></code><CopyIconButton text={entryAddress(route, nodes)} title="复制入口地址" /></span> : <span className="muted">转发端口 {hop.relay_port}</span>}
                {state.kind === "down" && <span className="muted"> ✕</span>}
                {state.kind === "stale" && <span className="muted"> ⚠</span>}
              </span>
              <Link ms={hop.latency_ms} at={hop.latency_at} dead={linkDead(hop)} />
            </span>
          );
        })}
        <span className="hop mono management-hop-target"><RegionBadge landing name={nodes.find((n) => n.host === hostOf(route.target) || n.ipv6_address === hostOf(route.target))?.name} /><small className="management-hop-label">落地目标</small><span className="management-hop-address"><strong><HostPort address={route.target} /></strong><CopyIconButton text={route.target} title="复制落地地址" /></span></span>
      </div>
    );
  }

  function trafficOf(route: Route) {
    const t = traffic[route.id];
    if (!t) {
      // 没采到不等于没跑流量，画成 0 会让人以为链路没在用
      return <span className="tag warn">未知</span>;
    }
    return (
      <>
        <span
          title={`统计自内核计数器，更新于 ${new Date(t.updated_at).toLocaleString("zh-CN")}`}
        >
          ↑ {formatBytes(t.bytes_in)} ／ ↓ {formatBytes(t.bytes_out)}
        </span>
        {/* 中间跳看不到链路在它之前丢掉的流量，数字只会偏小，
            不说清楚就等于把一个偏小的数字当成总量 */}
        {!t.from_entry && (
          <span
            className="tag warn"
            style={{ marginLeft: 6 }}
            title={`入口节点没有装 iptables，无法计数，这里退而取第 ${
              t.hop_order + 1
            } 跳。该跳看不到链路在它之前丢掉的流量，数字只会偏小。`}
          >
            非入口跳
          </span>
        )}
      </>
    );
  }

  // stubOf is the tear-off end of a route's ticket: what the route has carried
  // and whether it is running, the two things read before anything else.
  function stubOf(route: Route) {
    const t = traffic[route.id];
    const health = healthOf(route);
    return (
      <aside className="ticket-stub" aria-label={`${route.name} 的流量与状态`}>
        <span className="ticket-stub-label">流量</span>
        {t ? (
          <dl className="ticket-traffic" title={`统计自内核计数器，更新于 ${new Date(t.updated_at).toLocaleString("zh-CN")}`}>
            <div><dt>↑ 上行</dt><dd>{formatBytes(t.bytes_in)}</dd></div>
            <div><dt>↓ 下行</dt><dd>{formatBytes(t.bytes_out)}</dd></div>
          </dl>
        ) : (
          // 没采到不等于没跑流量，画成 0 会让人以为链路没在用
          <span className="tag warn">未知</span>
        )}
        {t && !t.from_entry && (
          <span className="tag warn" title={`入口节点没有装 iptables，无法计数，这里退而取第 ${t.hop_order + 1} 跳。该跳看不到链路在它之前丢掉的流量，数字只会偏小。`}>
            非入口跳
          </span>
        )}
        <span className={`ticket-state ${health}`}>
          <span className={`route-dot ${health}`} aria-hidden />
          {HEALTH_LABEL[health]}
        </span>
      </aside>
    );
  }

  function actionsOf(route: Route, iconOnly = false) {
    const busy = busyId === route.id || order.pending;
    const apply = () =>
      void act(route.id, async () => {
        const result = await api.applyRoute(route.id);
        setApplyResult(result);
      });
    const verify = () =>
      void act(route.id, async () => {
        const report = await api.verifyRoute(route.id);
        setVerifyReport(report);
      });
    const stop = () =>
      void act(route.id, async () => {
        await api.stopRoute(route.id);
        setNotice(`链路 ${route.name} 已停止`);
      });
    const start = () =>
      void act(route.id, async () => {
        const { started, result } = await api.startRoute(route.id);
        if (started) {
          setNotice(`链路 ${route.name} 已启动`);
          return;
        }
        setWarning(`链路 ${route.name} 没有在所有机器上起来，仍保持停用`);
        setApplyResult(result);
      });
    const remove = async () => {
      const ok = await confirm({
        title: `删除链路 ${route.name}？`,
        body: "面板会尽量清理各节点上的转发配置。连不上的节点会在删除后单独列出，需要你到那台机器上收尾。",
        confirmLabel: "删除链路",
        danger: true,
      });
      if (!ok) return;
      await act(route.id, async () => {
        const res = await api.deleteRoute(route.id);
        const left = res.leftovers ?? [];
        if (left.length === 0) {
          setNotice(`链路 ${route.name} 已删除，各节点上的转发已清理`);
          return;
        }
        // 记录没了但转发还在，是需要人去机器上收尾的状态，不能只报成功
        setWarning(
          `链路 ${route.name} 已删除，但以下节点上的转发未能清理，` +
            `机器恢复后需在其上执行卸载脚本：` +
            left.map((l) => `${l.node_name}（${l.reason}）`).join("；"),
        );
      });
    };
    return (
      <div className="route-actions">
        <div className="route-actions-main">
          <button
            className="btn sm primary"
            disabled={busy || !route.enabled}
            title={route.enabled ? undefined : "链路已停用，点「启动」恢复"}
            onClick={apply}
          >
            {busyId === route.id ? "处理中…" : "下发"}
          </button>
          <ActionButton iconOnly={iconOnly} label="验证" icon={ShieldCheck} disabled={busy} onClick={verify} />
          <ActionButton iconOnly={iconOnly} label="流量" icon={BarChart3} onClick={() => setTrafficFor(route)} />
          <ActionButton iconOnly={iconOnly} label="编辑" icon={Pencil} disabled={order.pending} onClick={() => setEditing(route)} />
        </div>
        <div className="route-actions-side">
          {route.enabled ? (
            <ActionButton iconOnly={iconOnly} label="停止" icon={Square} className="ghost" title="停止各节点上的转发，保留链路配置" disabled={busy} onClick={stop} />
          ) : (
            <ActionButton iconOnly={iconOnly} label="启动" icon={Play} className="ghost start" title="在各节点上重新下发并恢复流量统计与额度" disabled={busy} onClick={start} />
          )}
          <ActionButton iconOnly={iconOnly} label="删除" icon={Trash2} className="ghost danger" disabled={busy} onClick={() => void remove()} />
        </div>
      </div>
    );
  }

  // 停用的链路没人能连，不显示在线。
  function onlineChipOf(route: Route) {
    const entry = online?.routes[route.id];
    if (!entry) return null;
    return <OnlineChip peers={entry.peers} state={entry.state} onOpen={() => setOnlineFor(route)} />;
  }

  // 汇总只统计当前这一族的链路。把两族加在一起，数字既不对应你正在看的列表，
  // 也不对应任何一条真实账单。
  const familyRoutes = routes.filter((r) => (family === "v6" ? r.listen_ipv6 : !r.listen_ipv6));
  const searched = familyRoutes.filter((route) => `${route.name} ${route.target} ${route.protocol} ${route.hops.map((hop) => nodeName(hop.node_id)).join(" ")}`.toLowerCase().includes(search.trim().toLowerCase()));
  const shown = searched.filter((route) => enabledFilter === "all" || route.enabled === (enabledFilter === "enabled"));
  const visibleIDs = shown.map(item => item.id);
  const counted = shown.map((r) => traffic[r.id]).filter((t): t is Traffic => !!t);
  const totalIn = counted.reduce((sum, t) => sum + t.bytes_in, 0);
  const totalOut = counted.reduce((sum, t) => sum + t.bytes_out, 0);

  function emptyDescription() {
    if (needsMachine) return "先在机器列表添加机器并开启转发，再来创建链路。";
    if (familyRoutes.length > 0) return "试试其他搜索关键词或状态。";
    if (routes.length === 0) return isEmbedMode() ? "创建第一条转发链路。" : "先在节点页添加并探测节点，再来建第一条转发链路。";
    return family === "v6"
      ? "新建链路时勾选「入口监听 IPv6」，或编辑已有链路打开它。首跳节点需要有全局 IPv6 地址。"
      : "现有链路都开了 IPv6 入口。";
  }

  return (
    <div className="management-page routes-management">
      <PageHeader
        title="链路"
        titleAside={
          <div className="segmented labels" role="group" aria-label="协议族">
            {FAMILY_OPTIONS.map((option) => (
              <button
                key={option.id}
                className={family === option.id ? "active" : ""}
                aria-pressed={family === option.id}
                onClick={() => chooseFamily(option.id)}
              >
                {option.label}
              </button>
            ))}
          </div>
        }
        actions={
          <>
            {shown.length > 0 && <ViewSwitch view={view} onChange={chooseView} />}
            <button className="btn primary" disabled={order.pending || needsMachine} onClick={() => setCreating(true)}>
              <Plus size={15} />
              新建链路
            </button>
          </>
        }
      />

      {error && <Banner kind="err">{error}</Banner>}
      {warning && <Banner kind="warn">{warning}</Banner>}
      {notice && <Banner kind="ok">{notice}</Banner>}

      <ListToolbar
        search={search}
        onSearch={setSearch}
        searchLabel="搜索链路"
        placeholder="搜索链路、机器或落地地址…"
        filterLabel="筛选链路"
        filter={enabledFilter}
        onFilter={setEnabledFilter}
        filters={[
          { value: "all", label: "全部", count: searched.length },
          { value: "enabled", label: "已启用", count: searched.filter((r) => r.enabled).length, tone: "ok" },
          { value: "disabled", label: "已停用", count: searched.filter((r) => !r.enabled).length, tone: "off" },
        ]}
      />
      {shown.length > 0 && (
        <dl className="stat-strip">
          <div className="tone-sky"><i><ArrowDown size={16} /></i><dt>累计入向</dt><dd>{counted.length === 0 ? "—" : formatBytes(totalIn)}</dd></div>
          <div className="lead"><i><ArrowUp size={16} /></i><dt>累计出向</dt><dd>{counted.length === 0 ? "—" : formatBytes(totalOut)}</dd></div>
          <div className="tone-lilac"><i><Waypoints size={16} /></i><dt>链路</dt><dd>{shown.length}<small>{shown.filter((r) => r.enabled).length} 条已启用</small></dd></div>
          <div className="tone-peach"><i><Gauge size={16} /></i><dt>计数来源</dt><dd>{counted.length}<small>条有计数</small></dd></div>
        </dl>
      )}

      {shown.length === 0 ? (
        <Card>
          <EmptyState
            icon={<Waypoints size={22} />}
            title={familyRoutes.length > 0 ? "没有符合筛选条件的链路" : routes.length === 0 ? "还没有链路" : family === "v6" ? "还没有 IPv6 链路" : "还没有 IPv4 链路"}
            desc={emptyDescription()}
            action={needsMachine ? <PulseNodesButton /> : (
              <button className="btn primary" disabled={order.pending} onClick={() => setCreating(true)}>
                <Plus size={15} />
                新建链路
              </button>
            )}
          />
        </Card>
      ) : (
        view === "list" ? (
          // One floating row per route instead of one table: each route reads
          // as its own object, the way the card view presents it.
          <div className="lane-list route-lanes" role="list" aria-label="链路列表">
            <div className="lane-head" aria-hidden="true">
              <span>链路与流量</span>
              <span>拓扑与延迟</span>
              <span>操作</span>
            </div>
            {shown.map((route) => {
              const target = order.targetProps(route.id, visibleIDs);
              return (
                <div
                  role="listitem"
                  key={route.id}
                  {...target}
                  className={`lane-row tone-${toneOf(regionOf(nodeName(route.hops[0]?.node_id ?? 0)))} ${target.className}`}
                >
                  <div className="lane-ident">
                    <SortHandle {...order.handleProps(route.id, route.name, visibleIDs)} />
                    <span className={`route-dot ${healthOf(route)}`} aria-hidden />
                    <div className="lane-title">
                      <strong className="has-detail" title={onNodeIdentity(route.slug)}>{route.name}</strong>
                      <span className="lane-sub">
                        {route.protocol}
                        {!route.enabled && <span className="tag">已停用</span>}
                        {onlineChipOf(route)}
                      </span>
                      <div className="lane-traffic">
                        {trafficOf(route)}
                        <QuotaBar route={route} state={quotaOf(route.id)} />
                      </div>
                    </div>
                  </div>
                  <div className="lane-track">{chainOf(route)}</div>
                  {actionsOf(route, true)}
                </div>
              );
            })}
          </div>
        ) : (
          <div className={`route-grid${view === "compact" ? " dense" : ""}`}>
            {shown.map((route, cardIndex) => {
              const target = order.targetProps(route.id, visibleIDs);
              return (
              <Card index={cardIndex} key={route.id} {...target} className={`route-card route-ticket health-${healthOf(route)} ${target.className}`}>
                <div className="ticket-body">
                <div className="ticket-main">
                  <div className="route-head">
                    <SortHandle {...order.handleProps(route.id, route.name, visibleIDs)} />
                    {/* The slug is only ever needed while logged into a node, so
                        it is one hover away rather than occupying the title. */}
                    <h2 className="route-name has-detail" title={onNodeIdentity(route.slug)}>
                      {route.name}
                    </h2>
                    <span className="tag">{route.protocol}</span>
                    {onlineChipOf(route)}
                  </div>

                  {chainOf(route)}

                  <QuotaBar route={route} state={quotaOf(route.id)} />

                  {actionsOf(route)}
                </div>
                {stubOf(route)}
                </div>
              </Card>
              );
            })}
          </div>
        )
      )}

      {(creating || editing) && (
        <RouteForm
          nodes={nodes}
          route={editing}
          family={family}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
          onSaved={async (msg) => {
            setCreating(false);
            setEditing(null);
            setNotice(msg);
            await load();
          }}
          onError={fail}
        />
      )}

      {applyResult && (
        <Modal title={`下发结果 · ${applyResult.route_name}`} onClose={() => setApplyResult(null)}>
          {applyResult.hops.some((h) => h.error) ? (
            <Banner kind="err">部分跳下发失败，链路可能不通。</Banner>
          ) : (
            <Banner kind="ok">全部跳下发成功。建议接着执行验证。</Banner>
          )}
          <table>
            <thead>
              <tr>
                <th>跳</th>
                <th>节点</th>
                <th>监听 → 转发</th>
                <th>结果</th>
              </tr>
            </thead>
            <tbody>
              {applyResult.hops.map((h) => (
                <tr key={h.hop_order}>
                  <td>{h.hop_order}</td>
                  <td>{h.node_name}</td>
                  <td className="mono">
                    :{h.listen} → {h.remote}
                  </td>
                  <td>
                    {h.error ? (
                      <span className="tag err">{h.error}</span>
                    ) : (
                      <span className={`tag ${h.changed ? "ok" : ""}`}>{h.action}</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </Modal>
      )}

      {trafficFor && (
        <TrafficDialog route={trafficFor} onClose={() => setTrafficFor(null)} />
      )}

      {onlineFor && online && (
        <OnlinePeersDialog
          title={`在线 IP · ${onlineFor.name}`}
          peers={online.routes[onlineFor.id]?.peers ?? []}
          state={online.routes[onlineFor.id]?.state}
          windowSec={online.window_sec}
          onClose={() => setOnlineFor(null)}
        />
      )}

      {verifyReport && (
        <Modal title={`验证结果 · ${verifyReport.route_name}`} onClose={() => setVerifyReport(null)}>
          {verifyReport.proven ? (
            <Banner kind="ok">
              抓包已确认数据抵达落地。
            </Banner>
          ) : (
            <Banner kind="warn">
              尚未确认端到端转发；逐跳建连成功不等于实际投递成功。
            </Banner>
          )}
          <ul className="checks">
            {verifyReport.checks.map((c, i) => (
              <li key={i}>
                <div className="row">
                  <span
                    className={`tag ${
                      c.verdict === "pass" ? "ok" : c.verdict === "fail" ? "err" : "warn"
                    }`}
                  >
                    {c.verdict === "pass" ? "通过" : c.verdict === "fail" ? "失败" : "未知"}
                  </span>
                  <strong>{c.name}</strong>
                  {c.latency_ms !== undefined && <span className="muted">{c.latency_ms}ms</span>}
                </div>
                <div className="muted" style={{ fontSize: 13 }}>
                  {c.detail}
                </div>
              </li>
            ))}
          </ul>
        </Modal>
      )}

      {confirmDialog}
    </div>
  );
}

// TrafficDialog shows a route's recent daily totals.
//
// Days with no traffic are absent from the response rather than present as
// zero, so the list is what actually moved bytes, not a padded calendar.
function TrafficDialog({ route, onClose }: { route: Route; onClose: () => void }) {
  const [days, setDays] = useState<DailyTraffic[] | null>(null);
  const [error, setError] = useState("");

  useEffect(() => {
    api
      .routeTraffic(route.id, 30)
      .then((d) => setDays(d ?? []))
      .catch((err) => setError(err instanceof ApiError ? err.message : "读取失败"));
  }, [route.id]);

  const total = (days ?? []).reduce(
    (acc, d) => ({ in: acc.in + d.bytes_in, out: acc.out + d.bytes_out }),
    { in: 0, out: 0 },
  );

  return (
    <Modal title={`流量 · ${route.name}`} onClose={onClose}>
      {error && <Banner kind="err">{error}</Banner>}

      {days === null ? (
        <p className="muted">读取中…</p>
      ) : days.length === 0 ? (
        <div className="card empty" style={{ marginBottom: 0 }}>
          还没有按天数据。计数规则在下一次下发时装到入口节点上，之后才开始累计。
        </div>
      ) : (
        <>
          <p className="hint" style={{ marginTop: 0 }}>
            近 {days.length} 天合计 ↑ {formatBytes(total.in)} ／ ↓ {formatBytes(total.out)}
            ，按 UTC+8 切分自然日。
          </p>
          <table>
            <thead>
              <tr>
                <th>日期</th>
                <th className="nowrap">上行</th>
                <th className="nowrap">下行</th>
              </tr>
            </thead>
            <tbody>
              {days.map((d) => (
                <tr key={d.day}>
                  <td className="mono">{d.day}</td>
                  <td className="mono nowrap">{formatBytes(d.bytes_in)}</td>
                  <td className="mono nowrap">{formatBytes(d.bytes_out)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </>
      )}

    </Modal>
  );
}

interface RouteFormProps {
  nodes: Node[];
  route: Route | null;
  /** 当前所在的标签页。它决定这张表单是在建 IPv4 还是 IPv6 链路 —— IPv4 页面下
   *  整块 IPv6 选项都不出现，免得为一个此刻用不上的选择分心。 */
  family: Family;
  onClose: () => void;
  onSaved: (message: string) => Promise<void>;
  onError: (err: unknown) => void;
}

function RouteForm({ nodes, route, family, onClose, onSaved, onError }: RouteFormProps) {
  const [name, setName] = useState(route?.name ?? "");
  const [target, setTarget] = useState(route?.target ?? "");
  const [protocol, setProtocol] = useState<RouteInput["protocol"]>(route?.protocol ?? "tcp");
  const [hops, setHops] = useState<number[]>(route?.hops.map((h) => h.node_id) ?? []);
  const [entryPort, setEntryPort] = useState<string>(route ? String(route.entry_port) : "");
  // 额度以 GB 输入。空串表示不限额 —— 和 0 不是一回事，0 表示一个字节都不许跑。
  const [quotaGB, setQuotaGB] = useState<string>(
    route?.quota_bytes ? String(route.quota_bytes / 1024 ** 3) : "",
  );
  const [resetDay, setResetDay] = useState<number>(route?.quota_reset_day ?? 1);
  // 新建时跟随标签页：在 IPv6 页面建的就是 IPv6 链路。编辑时以链路自己的值为准。
  const [listenIPv6, setListenIPv6] = useState(route?.listen_ipv6 ?? family === "v6");
  const [busy, setBusy] = useState(false);
  const [formError, setFormError] = useState("");

  const usable = nodes.filter((n) => n.arch !== "");
  // 只有首跳会绑 [::]：后面的跳点是被上一跳按节点的 v4 地址拨过去的。
  const entryNode = nodes.find((n) => n.id === hops[0]);
  // 只在 IPv6 页面露出这一整块。第二个条件是保险：若从别处打开一条已经是 IPv6 的
  // 链路，开关必须可见 —— 藏起来会让它在保存时被悄无声息地降级成 IPv4。
  const showIPv6 = family === "v6" || route?.listen_ipv6 === true;

  // 只有首跳会绑 IPv6，所以只有它需要筛。后续跳是被上一跳按节点的 IPv4 地址拨
  // 过去的，按 IPv6 去筛会把一批完全可用的机器无故排除掉。
  const hopOptions = (index: number) =>
    listenIPv6 && index === 0 ? usable.filter(ipv6Reachable) : usable;

  // 选了 IPv6 入口，列表里就该显示那条链路真正会用到的地址，而不是面板拨号用的
  // IPv4 —— 后者在这里只会让人照着填错。
  const hopAddress = (n: Node, index: number) =>
    listenIPv6 && index === 0 && ipv6DialAddress(n) ? ipv6DialAddress(n) : n.host;
  const udpBlockers =
    protocol === "tcp+udp"
      ? hops
          .map((id) => nodes.find((n) => n.id === id))
          .filter((n): n is Node => !!n && n.udp_capable === false)
      : [];

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setFormError("");
    setBusy(true);
    const input: RouteInput = {
      name,
      target,
      protocol,
      node_ids: hops,
      entry_port: entryPort ? Number(entryPort) : null,
      // Saving an edit must not quietly restart a stopped route: reconciliation
      // redeploys every enabled route within minutes.
      enabled: route ? route.enabled : true,
      listen_ipv6: listenIPv6,
      quota_bytes: quotaGB.trim() === "" ? null : Math.round(Number(quotaGB) * 1024 ** 3),
      quota_reset_day: resetDay,
    };
    try {
      if (route) {
        // Only forwarding behaviour reaches the nodes. Telling the operator to
        // redeploy after a rename would send them to restart relays, dropping
        // live connections, for a change the nodes never see.
        const deployable =
          target !== route.target ||
          protocol !== route.protocol ||
          hops.join() !== route.hops.map((h) => h.node_id).join() ||
          listenIPv6 !== route.listen_ipv6 ||
          (entryPort !== "" && Number(entryPort) !== route.entry_port);
        await api.updateRoute(route.id, input);
        await onSaved(
          deployable
            ? `链路 ${name} 已更新，记得重新下发`
            : `链路 ${name} 已更新（仅名称变更，节点上无需改动）`,
        );
      } else {
        await api.createRoute(input);
        await onSaved(`链路 ${name} 已创建，请执行下发`);
      }
    } catch (err) {
      setFormError(err instanceof Error ? err.message : "请求失败");
      onError(err);
      setBusy(false);
    }
  }

  const roleOf = (index: number) =>
    index === 0 ? "入口" : index === hops.length - 1 ? "末跳" : "中转";

  return (
    <Drawer
      title={route ? `编辑链路 · ${route.name}` : family === "v6" ? "新建 IPv6 链路" : "新建 IPv4 链路"}
      subtitle="流量从首跳进入，沿转发链逐跳传递，由末跳送到落地。"
      onClose={onClose}
    >
      {formError && <Banner kind="err">{formError}</Banner>}
      <form className="drawer-form" onSubmit={submit}>
        <FormBlock title="基本信息" icon={Signpost}>
          <label>
            名称
            <input
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder="随便起，支持中文"
              required
            />
          </label>
          <label>
            落地地址
            <input
              className="mono"
              value={target}
              onChange={(e) => setTarget(e.target.value)}
              placeholder="host:port"
              required
            />
          </label>
          <ChoiceGroup
            label="协议"
            value={protocol}
            options={[
              { value: "tcp", label: "仅 TCP" },
              { value: "tcp+udp", label: "TCP + UDP" },
            ]}
            onChange={setProtocol}
          />
          {udpBlockers.length > 0 && (
            <Banner kind="err">
              {udpBlockers.map((n) => n.name).join("、")} 探测确认不通 UDP，这条链路会被拒绝创建。
              改成仅 TCP，或把该节点换掉。
            </Banner>
          )}
        </FormBlock>

        <FormBlock title="转发链" icon={Waypoints} note="按顺序选择机器：首跳为入口，末跳连接落地。">
          <ol className="hop-steps">
            {hops.map((nodeId, i) => {
              const region = regionOf(nodes.find((n) => n.id === nodeId)?.name);
              return (
                <li key={i} className={`hop-step tone-${toneOf(region)}`}>
                  <span className="hop-step-mark">{i + 1}</span>
                  <div className="hop-step-body">
                    <span className="hop-step-role">{roleOf(i)}</span>
                    <div className="hop-step-pick">
                      {region && <Flag code={region} />}
                      <select
                        aria-label={`第 ${i + 1} 跳`}
                        value={nodeId}
                        onChange={(e) => {
                          const next = [...hops];
                          next[i] = Number(e.target.value);
                          setHops(next);
                        }}
                      >
                        {hopOptions(i).map((n) => (
                          <option key={n.id} value={n.id}>
                            {n.name} ({hopAddress(n, i)})
                          </option>
                        ))}
                      </select>
                      <button
                        type="button"
                        className="icon-btn"
                        aria-label={`移除第 ${i + 1} 跳`}
                        title="移除这一跳"
                        onClick={() => setHops(hops.filter((_, idx) => idx !== i))}
                      >
                        <X size={15} />
                      </button>
                    </div>
                  </div>
                </li>
              );
            })}
            <li className="hop-step landing">
              <span className="hop-step-mark"><MapPin size={14} /></span>
              <div className="hop-step-body">
                <span className="hop-step-role">落地</span>
                <code className="hop-step-target">{target || "先在上面填写落地地址"}</code>
              </div>
            </li>
          </ol>
          <button
            type="button"
            className="hop-add"
            disabled={hopOptions(hops.length).length === 0}
            onClick={() => setHops([...hops, hopOptions(hops.length)[0]?.id])}
          >
            <Plus size={15} /> 添加一跳
          </button>
          {usable.length === 0 ? (
            <p className="hint">没有已探测的节点可用，请先到节点页完成探测。</p>
          ) : (
            listenIPv6 &&
            hops.length === 0 &&
            hopOptions(0).length === 0 && (
              <p className="hint">
                没有节点探测到可用的 IPv6，无法作为 IPv6 入口。先在节点页「探测」一次，
                或改建 IPv4 链路。
              </p>
            )
          )}
        </FormBlock>

        <FormBlock title="入口" icon={DoorOpen}>
          <label>
            入口端口
            <input
              type="number"
              value={entryPort}
              onChange={(e) => setEntryPort(e.target.value)}
              placeholder="留空则自动从端口池分配"
            />
          </label>

          {showIPv6 && (
            <>
              <SwitchField
                label="入口监听 IPv6"
                checked={listenIPv6}
                disabled={!(entryNode && ipv6Reachable(entryNode)) && !listenIPv6}
                onChange={(on) => {
                  setListenIPv6(on);
                  // 开启后首跳若不支持 IPv6，它就不该再留在选择里：下拉会因为
                  // 值不在选项中而显示空白，直到保存时才被后端拒绝。
                  if (on && hops.length > 0) {
                    const entry = nodes.find((n) => n.id === hops[0]);
                    if (!(entry && ipv6Reachable(entry))) {
                      const first = usable.find(ipv6Reachable);
                      setHops([first ? first.id : 0, ...hops.slice(1)]);
                    }
                  }
                }}
              />
              {entryNode && entryNode.ipv6_entry ? (
                <p className="hint">
                  {entryNode.name} 的 IPv6 入口是服务商映射的{" "}
                  <code>[{entryNode.ipv6_entry}]:{entryPort || "入口端口"}</code>
                  ，首跳监听 IPv4；该端口也可经 IPv4 访问。
                </p>
              ) : entryNode && ipv6Reachable(entryNode) ? (
                <p className="hint">
                  首跳改为<strong>只</strong>接受 IPv6 客户端，入口地址变成{" "}
                  <code>[{ipv6DialAddress(entryNode) || "节点的 v6 地址"}]:{entryPort || "入口端口"}</code>
                  ，不再接受 IPv4 客户端；其他链路与落地协议族不变。
                </p>
              ) : (
                <p className="hint">
                  {hops.length === 0
                    ? "先选好首跳节点，才能判断它支不支持 IPv6。"
                    : `${entryNode?.name ?? "首跳节点"} 未探测到可用的 IPv6（需要全局 IPv6 地址，且 net.ipv6.bindv6only 为 0），先在节点页「探测」一次。`}
                </p>
              )}

              {listenIPv6 && (
                <Banner kind="warn">
                  这个端口在 IPv6 上必须没有别人占用。首跳绑 [::] 会取走该端口的整个 IPv6
                  通配空间，若机器上已有程序把它绑在某个具体 v6 地址上（比如另一个代理），
                  realm 会因端口冲突启动失败。面板分配端口时会避开已被占用的端口，手填时请自行确认。
                </Banner>
              )}
            </>
          )}
        </FormBlock>

        <FormBlock title="流量额度" icon={Gauge} note="按上行 + 下行合计。用尽后自动停用，下周期恢复。">
          <div className="grid2">
            <label>
              额度（GB）
              <input
                type="number"
                step="any"
                min="0"
                value={quotaGB}
                onChange={(e) => setQuotaGB(e.target.value)}
                placeholder="留空表示不限"
              />
            </label>
            <label>
              每月重置日
              <select value={resetDay} onChange={(e) => setResetDay(Number(e.target.value))}>
                {Array.from({ length: 28 }, (_, i) => i + 1).map((d) => (
                  <option key={d} value={d}>
                    {d} 号
                  </option>
                ))}
              </select>
            </label>
          </div>
        </FormBlock>

        <DrawerActions busy={busy} disabled={hops.length === 0} onCancel={onClose} />
      </form>
    </Drawer>
  );
}
