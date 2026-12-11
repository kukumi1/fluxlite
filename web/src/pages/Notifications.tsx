import { useEffect, useState } from "react";
import { ChevronDown, ChevronRight, Clock, Gauge, Send, Server, Waypoints, type LucideIcon } from "lucide-react";
import { api, ApiError, type AlertSettings, type Node } from "../api";
import { Banner } from "../components/Modal";
import { FormBlock, SwitchField } from "../components/DrawerForm";
import { PageHeader } from "../components/PageHeader";
import { Flag } from "../components/Flag";
import { regionOf } from "../lib/region";
import "./notifications.css";

type EventKey = keyof AlertSettings["events"];

interface EventDef {
  key: EventKey;
  label: string;
  note: string;
  /** About one machine each, so each can leave machines out. */
  perMachine?: boolean;
}

interface EventGroup {
  title: string;
  icon: LucideIcon;
  events: EventDef[];
}

// The events in four groups, laid out in two columns whose heights come out
// close: machines with traffic under it, lines with the summary under it.
const COLUMNS: EventGroup[][] = [
  [
    {
      title: "机器", icon: Server, events: [
        { key: "node_offline", label: "机器掉线 / 恢复", note: "面板连续约 30 秒连不上才算掉线，重新连上再发一条恢复", perMachine: true },
      ],
    },
    {
      title: "流量与节点", icon: Gauge, events: [
        { key: "quota", label: "流量快用完 / 用完", note: "节点和链路的流量用到 90%、用完各提醒一次，下个周期重新计" },
        { key: "expiry", label: "sing-box 节点用户即将到期 / 已到期", note: "节点页里给用户设的到期时间，到期前 3 天内提醒一次，到期后再提醒一次" },
      ],
    },
  ],
  [
    {
      title: "链路", icon: Waypoints, events: [
        { key: "route_down", label: "链路失效 / 恢复", note: "转发进程没在运行，或某一跳连不上下一跳或落地，持续 30 秒" },
      ],
    },
    {
      title: "汇总", icon: Clock, events: [
        { key: "daily", label: "每日汇总", note: "每天在设定时间发一条：机器、链路、昨日转发流量、需要处理的流量与节点到期事项" },
      ],
    },
  ],
];

export function Notifications() {
  const [settings, setSettings] = useState<AlertSettings | null>(null);
  const [bound, setBound] = useState(true);
  const [nodes, setNodes] = useState<Node[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [picking, setPicking] = useState<EventKey | null>(null);

  useEffect(() => {
    Promise.all([api.alertSettings(), api.listNodes()])
      .then(([a, n]) => {
        setSettings(a.settings);
        setBound(a.telegram_bound);
        setNodes(n ?? []);
      })
      .catch((err) => setError(err instanceof ApiError ? err.message : "读取通知设置失败"));
  }, []);

  if (!settings) {
    return (
      <div className="management-page notifications-page">
        <PageHeader title="通知" />
        {error ? <Banner kind="err">{error}</Banner> : <p className="muted">读取中…</p>}
      </div>
    );
  }

  const update = (patch: Partial<AlertSettings>) => setSettings({ ...settings, ...patch });
  const setEvent = (key: EventKey, on: boolean) => update({ events: { ...settings.events, [key]: on } });
  const excludedFor = (key: EventKey) => settings.excluded_nodes[key] ?? [];
  const toggleMachine = (key: EventKey, id: number) => {
    const list = excludedFor(key);
    update({ excluded_nodes: { ...settings.excluded_nodes, [key]: list.includes(id) ? list.filter((n) => n !== id) : [...list, id] } });
  };
  const setAll = (key: EventKey, on: boolean) =>
    update({ excluded_nodes: { ...settings.excluded_nodes, [key]: on ? [] : nodes.map((n) => n.id) } });

  async function run(fn: () => Promise<void>) {
    setBusy(true);
    setError("");
    setNotice("");
    try {
      await fn();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "操作失败");
    } finally {
      setBusy(false);
    }
  }

  const save = () =>
    run(async () => {
      setSettings(await api.saveAlertSettings(settings));
      setNotice("通知设置已保存");
    });
  const test = () =>
    run(async () => {
      await api.testAlert();
      setNotice("测试消息已发出，去 Telegram 看看");
    });

  return (
    <div className="management-page notifications-page">
      <PageHeader
        title="通知"
        desc="机器、链路、流量配额与节点到期异常时推送到个人中心里绑定的 Telegram 账号，恢复时再推一条。同一个问题只提醒一次。"
        actions={
          <>
            <button className="btn" disabled={busy || !bound} onClick={() => void test()}><Send size={15} />发送测试</button>
            <button className="btn primary" disabled={busy} onClick={() => void save()}>{busy ? "保存中…" : "保存"}</button>
          </>
        }
      />
      {!bound && <Banner kind="warn">还没有启用 Telegram 机器人或绑定账号，提醒发不出去。到「个人中心 → Telegram」完成绑定。</Banner>}
      {error && <Banner kind="err">{error}</Banner>}
      {notice && <Banner kind="ok">{notice}</Banner>}

      <div className="notify-settings">
        <FormBlock title="每日汇总" icon={Clock} note="北京时间，每天一条">
          <label>
            发送时间
            <select value={settings.daily_hour} onChange={(e) => update({ daily_hour: Number(e.target.value) })} disabled={!settings.events.daily}>
              {Array.from({ length: 24 }, (_, h) => <option key={h} value={h}>{String(h).padStart(2, "0")}:00</option>)}
            </select>
          </label>
        </FormBlock>
      </div>

      <p className="notify-hint muted">关掉的只是不推送，状态照常跟踪，重新打开不会补发之前的事。</p>

      <div className="notify-columns">
        {COLUMNS.map((column, c) => (
          <div key={c} className="notify-column">
            {column.map((group) => (
              <FormBlock key={group.title} title={group.title} icon={group.icon}>
                {group.events.map((e) => {
                  const excluded = excludedFor(e.key);
                  const included = nodes.filter((n) => !excluded.includes(n.id));
                  const open = picking === e.key;
                  return (
                    <div key={e.key} className="notify-event">
                      <SwitchField label={e.label} note={e.note} checked={settings.events[e.key]} onChange={(on) => setEvent(e.key, on)} />
                      {e.perMachine && nodes.length > 0 && (
                        <div className={`notify-machines${settings.events[e.key] ? "" : " is-off"}`}>
                          <button type="button" className="notify-machines-toggle" aria-expanded={open} onClick={() => setPicking(open ? null : e.key)}>
                            {open ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                            {excluded.length === 0
                              ? `通知全部 ${nodes.length} 台机器`
                              : `通知 ${included.length} 台，不通知：${nodes.filter((n) => excluded.includes(n.id)).map((n) => n.name).join("、")}`}
                          </button>
                          {open && (
                            <div className="notify-machines-pick">
                              <div className="mute-chips">
                                {nodes.map((n) => {
                                  const on = !excluded.includes(n.id);
                                  const code = regionOf(n.name);
                                  return (
                                    <button key={n.id} type="button" aria-pressed={on} className={`mute-chip${on ? " muted" : ""}`} onClick={() => toggleMachine(e.key, n.id)}>
                                      {code && <Flag code={code} />}
                                      {n.name}
                                    </button>
                                  );
                                })}
                              </div>
                              <div className="notify-machines-actions">
                                <button type="button" className="btn sm ghost" onClick={() => setAll(e.key, true)}>全选</button>
                                <button type="button" className="btn sm ghost" onClick={() => setAll(e.key, false)}>全不选</button>
                                <span className="muted">选中的机器会收到这一项提醒，之后新加的机器默认通知</span>
                              </div>
                            </div>
                          )}
                        </div>
                      )}
                    </div>
                  );
                })}
              </FormBlock>
            ))}
          </div>
        ))}
      </div>
    </div>
  );
}
