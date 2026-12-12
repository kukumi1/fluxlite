import { useEffect, useState } from "react";
import { api, type OnlineClient, type OnlineIPs, type OnlinePeer } from "../api";
import { useLiveEvents } from "./live-events";

// 推送在线时，有人上线或离开会立刻收到通知；轮询只是推送断开时的兜底。
const POLL_MS = 10000;
const LIVE_FALLBACK_MS = 30000;

/** 在线 IP 视图：打开页面拉一次，之后有变化再拉。null 表示还没拿到。 */
export function useOnlineIPs(): OnlineIPs | null {
  const [data, setData] = useState<OnlineIPs | null>(null);
  const [pushed, setPushed] = useState(0);
  const live = useLiveEvents({ online: () => setPushed((n) => n + 1) });

  useEffect(() => {
    let cancelled = false;
    const load = () =>
      api
        .onlineIPs()
        .then((next) => {
          if (!cancelled) setData(next);
        })
        .catch(() => {
          // 拉取失败就继续显示上一次的结果；在线 IP 是辅助信息，不值得为它弹错误横幅。
        });
    load();
    const timer = window.setInterval(load, live ? LIVE_FALLBACK_MS : POLL_MS);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [live, pushed]);

  return data;
}

/** 每隔几秒刷新一次，用来更新「几秒前」。 */
export function useNow(everyMs: number): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), everyMs);
    return () => window.clearInterval(timer);
  }, [everyMs]);
  return now;
}

/** 真正的客户端：不是自己的中转机，也不是机器商的 NAT 网关。 */
export function isClient(p: OnlinePeer): boolean {
  return !p.machine && !p.gateway;
}

/** 汇总表里不是客户端本人的一行：替别人中转的自家机器，或机器商的 NAT 网关。 */
export function isStandIn(c: OnlineClient): boolean {
  return Boolean(c.machine || c.gateway);
}

/** 客户端的不同 IP 数。同一个 IP 直连和经链路各出现一次，只算一个。 */
export function clientCount(peers: OnlinePeer[]): number {
  return new Set(peers.filter(isClient).map((p) => p.ip)).size;
}
