import { useEffect, useState } from "react";
import type { EntryState, OnlinePeer } from "../api";
import { describeAge } from "../lib/format";
import { clientCount } from "../lib/online-ips";
import { Banner, Modal } from "./Modal";
import "./online-peers.css";

const BLIND_REASON: Record<Exclude<EntryState, "ok" | "pending">, string> = {
  no_agent: "入口机没有连上的 agent，看不到是谁在连这条链路。",
  outdated: "入口机的 agent 版本太旧，面板会自动给它升级，升级完就能看到。",
  failed: "入口机的 agent 这一轮没答上来，稍后会再问。",
};

/** 入口状态说明不了「谁在连」时的原因；能看到时为 null。 */
function blindReason(state: EntryState | undefined): string | null {
  return state && state !== "ok" && state !== "pending" ? BLIND_REASON[state] : null;
}

interface ChipProps {
  peers: OnlinePeer[];
  /** 链路才有：入口机能不能看到。节点不传。 */
  state?: EntryState;
  /** 旁边已经写着「在线」时只显示人数。 */
  bare?: boolean;
  onOpen: () => void;
}

/** 卡片上的「在线 N」。点开看具体是哪些 IP。 */
export function OnlineChip({ peers, state, bare = false, onOpen }: ChipProps) {
  const count = clientCount(peers);
  const reason = blindReason(state);
  const blind = reason !== null && count === 0;
  const pending = state === "pending" && count === 0;
  const title = blind ? reason : count > 0 ? `最近有 ${count} 个 IP 在连，点开查看` : "最近没有客户端在连";
  return (
    <button
      type="button"
      className={`online-chip${count > 0 ? " is-live" : ""}${blind ? " is-blind" : ""}`}
      title={title}
      onClick={onOpen}
    >
      <i aria-hidden />
      {blind ? "看不到" : pending ? (bare ? "…" : "在线 …") : bare ? <><b>{count}</b> 个</> : <>在线 <b>{count}</b></>}
    </button>
  );
}

/** 每隔几秒刷新一次「几秒前」。 */
function useNow(everyMs: number): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), everyMs);
    return () => window.clearInterval(timer);
  }, [everyMs]);
  return now;
}

interface DialogProps {
  title: string;
  peers: OnlinePeer[];
  state?: EntryState;
  windowSec: number;
  /** 底部一行：这些地址是从哪里看到的。 */
  source: string;
  onClose: () => void;
}

export function OnlinePeersDialog({ title, peers, state, windowSec, source, onClose }: DialogProps) {
  const now = useNow(5000);
  const clients = peers.filter((p) => !p.machine);
  const machines = peers.filter((p) => p.machine);
  const reason = blindReason(state);
  const minutes = Math.max(1, Math.round(windowSec / 60));

  return (
    <Modal
      title={title}
      subtitle={`最近 ${minutes} 分钟内连过来的 IP，有人上线或离开会自动更新`}
      onClose={onClose}
    >
      {reason && <Banner kind="warn">{reason}</Banner>}
      {clients.length === 0 ? (
        <p className="online-empty">{state === "pending" ? "正在向入口机询问…" : "现在没有客户端在连。"}</p>
      ) : (
        <ul className="online-list" aria-label="客户端">
          {clients.map((p) => (
            <PeerRow key={`${p.ip}-${p.via ?? ""}`} peer={p} now={now} />
          ))}
        </ul>
      )}
      {machines.length > 0 && (
        <section className="online-relays">
          <h3>
            自己的机器<small>链路中转过来的连接，不是客户端</small>
          </h3>
          <ul className="online-list" aria-label="自己的机器">
            {machines.map((p) => (
              <PeerRow key={p.ip} peer={p} now={now} />
            ))}
          </ul>
        </section>
      )}
      <p className="online-foot">
        {source}归属地来自 ip2region 离线库，只在面板服务器上查，仅供参考。这些地址只在面板内存里保留，不落库。
      </p>
    </Modal>
  );
}

function PeerRow({ peer: p, now }: { peer: OnlinePeer; now: number }) {
  const age = Math.max(0, now - new Date(p.last_seen).getTime());
  return (
    <li className={`online-row${age < 15000 ? " is-fresh" : ""}`}>
      <span className="online-ip">{p.ip}</span>
      <span className="online-where">
        {p.machine ? (
          <strong>{p.machine}</strong>
        ) : (
          <>
            <span>{p.region || "未知位置"}</span>
            {p.isp && <em>{p.isp}</em>}
          </>
        )}
      </span>
      {p.via && (
        <span className="online-via" title={`在链路「${p.via}」的入口机上看到`}>
          经 {p.via}
        </span>
      )}
      <time className="online-age" dateTime={p.last_seen} title={new Date(p.last_seen).toLocaleString("zh-CN")}>
        {age < 15000 ? "刚刚" : describeAge(age)}
      </time>
    </li>
  );
}
