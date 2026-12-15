import { useEffect, useEffectEvent, useSyncExternalStore } from "react";
import { apiPrefix, isTelegramMode, type NodeMetrics } from "../api";

// 后台把 agent 的新读数、流量审计和在线 IP 的变化经 /api/events 推过来。整站共用一条
// 连接：有页面订阅就开着，最后一个订阅的页面离开就关掉。断线由 EventSource
// 自己重连；页面各自保留一个慢速轮询，推送暂时不通只是没那么及时。

export interface LiveHandlers {
  metrics?: (readings: Record<string, NodeMetrics>) => void;
  audit?: () => void;
  online?: () => void;
}

const subscribers = new Set<LiveHandlers>();
const connectionListeners = new Set<() => void>();
let source: EventSource | null = null;
let connected = false;

function setConnected(next: boolean) {
  if (connected === next) return;
  connected = next;
  connectionListeners.forEach((notify) => notify());
}

function open() {
  const es = new EventSource(`${apiPrefix()}/events`);
  source = es;
  es.onopen = () => setConnected(true);
  es.onerror = () => {
    // 网络断开时浏览器会自己重连（CONNECTING）；服务端拒绝（会话失效回 401）时
    // 连接就此关闭，不再重试。关掉的连接要丢弃，下一个打开的页面重新连。
    if (es.readyState === EventSource.CLOSED && source === es) source = null;
    setConnected(false);
  };
  es.addEventListener("metrics", (event) => {
    const readings = JSON.parse((event as MessageEvent<string>).data) as Record<string, NodeMetrics>;
    subscribers.forEach((s) => s.metrics?.(readings));
  });
  es.addEventListener("audit", () => subscribers.forEach((s) => s.audit?.()));
  es.addEventListener("online", () => subscribers.forEach((s) => s.online?.()));
  es.addEventListener("expired", () => {
    es.close();
    if (source === es) source = null;
    setConnected(false);
  });
}

function close() {
  source?.close();
  source = null;
  setConnected(false);
}

function subscribeConnection(notify: () => void) {
  connectionListeners.add(notify);
  return () => {
    connectionListeners.delete(notify);
  };
}

/** 订阅推送，返回推送连接当前是否在线，页面据此决定轮询快慢。 */
export function useLiveEvents(handlers: LiveHandlers): boolean {
  const onMetrics = useEffectEvent((readings: Record<string, NodeMetrics>) => handlers.metrics?.(readings));
  const onAudit = useEffectEvent(() => handlers.audit?.());
  const onOnline = useEffectEvent(() => handlers.online?.());

  useEffect(() => {
    // Telegram 小程序靠请求头鉴权，EventSource 带不了请求头，只能走轮询。
    if (typeof EventSource === "undefined" || isTelegramMode()) return;
    const entry: LiveHandlers = { metrics: onMetrics, audit: onAudit, online: onOnline };
    subscribers.add(entry);
    if (!source) open();
    return () => {
      subscribers.delete(entry);
      if (subscribers.size === 0) close();
    };
  }, []);

  return useSyncExternalStore(subscribeConnection, () => connected);
}
