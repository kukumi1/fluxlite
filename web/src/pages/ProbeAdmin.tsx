import { useEffect, useState } from "react";
import { Copy, KeyRound } from "lucide-react";
import { api, ApiError, type ProbeEnroll, type ProbeMachine, type ProbeTask } from "../api";
import { DateField } from "../components/DateField";
import { Banner, Modal } from "../components/Modal";

const GB = 1024 ** 3;

// Komari keeps a machine's region as a flag emoji, which Windows shows as
// two letters; the letters are read back out so the panel draws its own flag.
export function flagCode(emoji: string | undefined): string | null {
  const points = [...(emoji ?? "")].map((c) => c.codePointAt(0) ?? 0);
  if (points.length !== 2 || points.some((p) => p < 0x1f1e6 || p > 0x1f1ff)) return null;
  return String.fromCharCode(...points.map((p) => p - 0x1f1e6 + 65));
}

function flagEmoji(code: string): string {
  const letters = code.trim().toUpperCase();
  if (!/^[A-Z]{2}$/.test(letters)) return "";
  return String.fromCodePoint(...[...letters].map((c) => 0x1f1e6 + c.charCodeAt(0) - 65));
}

// Komari wrote "2027-09-24 00:00:00+00:00", which not every browser reads;
// with a T it is plain ISO 8601. The day is the UTC one it was saved as.
function expiryDay(value: string | null | undefined): string {
  if (!value) return "";
  const date = new Date(value.trim().replace(" ", "T"));
  return Number.isNaN(date.getTime()) || date.getUTCFullYear() < 2000 ? "" : date.toISOString().slice(0, 10);
}

const message = (err: unknown, fallback: string) => (err instanceof ApiError ? err.message : fallback);

const TRAFFIC_TYPES: ReadonlyArray<readonly [string, string]> = [
  ["max", "上下行取大"], ["sum", "上下行相加"], ["up", "只算上行"], ["down", "只算下行"], ["min", "上下行取小"],
];

/** The currencies the public page can convert, stored as their symbol. */
const CURRENCIES: ReadonlyArray<readonly [string, string]> = [
  ["¥", "人民币 CNY"], ["$", "美元 USD"], ["€", "欧元 EUR"], ["£", "英镑 GBP"], ["HK$", "港币 HKD"],
  ["NT$", "新台币 TWD"], ["JP¥", "日元 JPY"], ["S$", "新加坡元 SGD"], ["A$", "澳元 AUD"], ["C$", "加元 CAD"],
];

/** Billing periods in days, as Komari stored them; a value near one (92 for
 *  a quarter) reads as that period and is kept until another is chosen. */
const CYCLES: ReadonlyArray<{ days: number; label: string; from: number; to: number }> = [
  { days: 30, label: "月付", from: 28, to: 31 },
  { days: 92, label: "季付", from: 89, to: 93 },
  { days: 184, label: "半年付", from: 180, to: 186 },
  { days: 365, label: "年付", from: 365, to: 366 },
  { days: 730, label: "两年付", from: 730, to: 731 },
  { days: -1, label: "一次性", from: -1, to: -1 },
];

function cycleChoice(raw: string): string {
  const days = Number(raw);
  if (!raw || days === 0) return "0";
  return String(CYCLES.find((c) => days >= c.from && days <= c.to)?.days ?? days);
}

/** A panel machine a probe machine can be paired with. */
export interface PairableNode {
  id: number;
  name: string;
}

export function MachineDialog({ machine, nodes, onClose, onSaved }: { machine: ProbeMachine; nodes: PairableNode[]; onClose: () => void; onSaved: () => void }) {
  const d = machine.display;
  const [form, setForm] = useState({
    name: machine.name,
    hidden: machine.hidden,
    notify: machine.notify,
    node: machine.node_id === null ? "" : String(machine.node_id),
    region: flagCode(d.region) ?? "",
    group: d.group ?? "",
    tags: d.tags ?? "",
    public_remark: d.public_remark ?? "",
    price: d.price && d.price > 0 ? String(d.price) : "",
    free: d.price === -1,
    currency: d.currency || "¥",
    billing_cycle: d.billing_cycle ? String(d.billing_cycle) : "",
    auto_renewal: d.auto_renewal ?? false,
    expired_at: expiryDay(d.expired_at),
    traffic_limit: d.traffic_limit ? String(Math.round((d.traffic_limit / GB) * 100) / 100) : "",
    traffic_limit_type: d.traffic_limit_type || "max",
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const set = (key: keyof typeof form) => (e: { target: { value: string } }) => setForm({ ...form, [key]: e.target.value });

  async function save() {
    setBusy(true);
    setError("");
    try {
      await api.updateProbeMachine(machine.uuid, {
        name: form.name,
        hidden: form.hidden,
        node_id: form.node === "" ? null : Number(form.node),
        display: {
          ...d,
          region: flagEmoji(form.region),
          group: form.group.trim(),
          tags: form.tags.trim(),
          public_remark: form.public_remark,
          price: form.free ? -1 : Number(form.price) || 0,
          currency: form.currency,
          billing_cycle: Number(form.billing_cycle) || 0,
          auto_renewal: form.auto_renewal,
          expired_at: form.expired_at ? new Date(form.expired_at + "T00:00:00Z").toISOString() : null,
          traffic_limit: Math.round((Number(form.traffic_limit) || 0) * GB),
          traffic_limit_type: form.traffic_limit_type,
        },
      });
      if (form.notify !== machine.notify) await api.setProbeNotify(machine.uuid, form.notify);
      onSaved();
    } catch (err) {
      setError(message(err, "保存失败"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Modal title={`探针与公开页 · ${machine.name}`} subtitle="价格、到期这些只显示在公开页上；agent 上报的硬件信息不在这里改。" onClose={onClose}>
      {error && <Banner kind="err">{error}</Banner>}
      <form className="dialog-form" onSubmit={(e) => { e.preventDefault(); void save(); }}>
        <div className="grid2">
          <label>名称<input value={form.name} onChange={set("name")} maxLength={100} required /></label>
          <label>地区<input value={form.region} onChange={set("region")} placeholder="两位国家代码，如 JP、SG" maxLength={2} /></label>
          <label>分组<input value={form.group} onChange={set("group")} /></label>
          <label>标签<input value={form.tags} onChange={set("tags")} placeholder="多个用 ; 分开" /></label>
          <label>价格
            <span className="price-field">
              <input inputMode="decimal" value={form.free ? "" : form.price} onChange={set("price")} disabled={form.free} placeholder={form.free ? "免费" : "不填不显示"} />
              <button type="button" className={form.free ? "active" : ""} aria-pressed={form.free} title="公开页显示为「免费」"
                onClick={() => setForm({ ...form, free: !form.free })}>免费</button>
            </span>
          </label>
          <label>币种
            <select value={form.currency} onChange={set("currency")} disabled={form.free}>
              {!CURRENCIES.some(([symbol]) => symbol === form.currency) && <option value={form.currency}>原值：{form.currency}</option>}
              {CURRENCIES.map(([symbol, name]) => <option key={symbol} value={symbol}>{symbol}　{name}</option>)}
            </select>
          </label>
          <label>计费周期
            <select value={cycleChoice(form.billing_cycle)} onChange={(e) => setForm({ ...form, billing_cycle: e.target.value })}>
              <option value="0">不设</option>
              {CYCLES.map((c) => <option key={c.days} value={c.days}>{c.label}</option>)}
              {!["0", ...CYCLES.map((c) => String(c.days))].includes(cycleChoice(form.billing_cycle)) && (
                <option value={cycleChoice(form.billing_cycle)}>自定义：{form.billing_cycle} 天</option>
              )}
            </select>
          </label>
          <label>到期日
            <DateField value={form.expired_at} onChange={(expired_at) => setForm({ ...form, expired_at })}
              placeholder={Number(form.billing_cycle) === -1 ? "一次性，可不填" : "选择日期"} aria-label="到期日"
              presets={[{ label: "+1 月", months: 1 }, { label: "+1 年", months: 12 }]} />
          </label>
          <label>流量上限（GB）<input inputMode="decimal" value={form.traffic_limit} onChange={set("traffic_limit")} placeholder="0 表示不限" /></label>
          <label>流量计算
            <select value={form.traffic_limit_type} onChange={set("traffic_limit_type")}>
              {TRAFFIC_TYPES.map(([v, label]) => <option key={v} value={v}>{label}</option>)}
            </select>
          </label>
        </div>
        <label>对应的面板机器
          <select value={form.node} onChange={set("node")}>
            <option value="">无（只有 agent，没有 SSH）</option>
            {nodes.map((n) => <option key={n.id} value={n.id}>{n.name}</option>)}
          </select>
        </label>
        <p className="field-hint flush">同一台机器的 agent 和 SSH 关联后，机器页显示 agent 的实时数据，转发、终端、测速照常走 SSH；掉线只由机器页的告警通知一次。</p>
        <label>公开备注<input value={form.public_remark} onChange={set("public_remark")} /></label>
        <div className="switch-row">
          <div><strong>自动续费</strong></div>
          <button type="button" role="switch" aria-checked={form.auto_renewal} aria-label="自动续费" className={`toggle-switch${form.auto_renewal ? " on" : ""}`}
            onClick={() => setForm({ ...form, auto_renewal: !form.auto_renewal })}><span /></button>
        </div>
        <div className="switch-row">
          <div><strong>在公开页隐藏</strong><span>访客看不到这台机器；面板里照常显示</span></div>
          <button type="button" role="switch" aria-checked={form.hidden} aria-label="在公开页隐藏" className={`toggle-switch${form.hidden ? " on" : ""}`}
            onClick={() => setForm({ ...form, hidden: !form.hidden })}><span /></button>
        </div>
        {form.node === "" && (
          <div className="switch-row">
            <div><strong>掉线通知</strong><span>超过 3 分钟没上报、恢复时各发一条 Telegram；总开关在「通知」页</span></div>
            <button type="button" role="switch" aria-checked={form.notify} aria-label="掉线通知" className={`toggle-switch${form.notify ? " on" : ""}`}
              onClick={() => setForm({ ...form, notify: !form.notify })}><span /></button>
          </div>
        )}
        <div className="setting-actions">
          <button className="btn primary" disabled={busy}>{busy ? "保存中…" : "保存"}</button>
          <button type="button" className="btn" onClick={onClose}>取消</button>
        </div>
      </form>
    </Modal>
  );
}

const TASK_TYPES: ReadonlyArray<readonly [ProbeTask["type"], string, string]> = [
  ["tcp", "TCP", "IP 或域名加端口，如 192.0.2.1:443；不写端口按 80"],
  ["icmp", "ICMP", "IP 或域名"],
  ["http", "HTTP", "网址，如 https://example.com"],
];

export function TaskDialog({ task, machines, onClose, onSaved }: { task: ProbeTask | null; machines: ProbeMachine[]; onClose: () => void; onSaved: () => void }) {
  const [form, setForm] = useState({
    name: task?.name ?? "",
    type: task?.type ?? ("tcp" as ProbeTask["type"]),
    target: task?.target ?? "",
    interval: String(task?.interval ?? 60),
    weight: String(task?.weight ?? 0),
  });
  const [chosen, setChosen] = useState<Set<string>>(() => {
    const exists = new Set(machines.map((m) => m.uuid));
    return new Set(task ? task.clients.filter((c) => exists.has(c)) : exists);
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const hint = TASK_TYPES.find(([t]) => t === form.type)?.[2];

  async function save() {
    setBusy(true);
    setError("");
    try {
      await api.saveProbeTask({
        id: task?.id, name: form.name, type: form.type, target: form.target,
        interval: Number(form.interval) || 0, weight: Number(form.weight) || 0, clients: [...chosen],
      });
      onSaved();
    } catch (err) {
      setError(message(err, "保存失败"));
    } finally {
      setBusy(false);
    }
  }

  const toggle = (uuid: string) => setChosen((cur) => {
    const next = new Set(cur);
    if (next.has(uuid)) next.delete(uuid);
    else next.add(uuid);
    return next;
  });

  return (
    <Modal title={task ? `编辑延迟任务 · ${task.name}` : "新增延迟任务"} subtitle="面板按间隔把检测发给选中的机器，结果画在公开页的延迟图里。" size="wide" onClose={onClose}>
      {error && <Banner kind="err">{error}</Banner>}
      <form className="dialog-form" onSubmit={(e) => { e.preventDefault(); void save(); }}>
        <div className="grid2">
          <label>名称<input value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} maxLength={100} required /></label>
          <label>方式
            <select value={form.type} onChange={(e) => setForm({ ...form, type: e.target.value as ProbeTask["type"] })}>
              {TASK_TYPES.map(([v, label]) => <option key={v} value={v}>{label}</option>)}
            </select>
          </label>
          <label>目标<input className="mono" value={form.target} onChange={(e) => setForm({ ...form, target: e.target.value })} required /></label>
          <label>间隔（秒）<input inputMode="numeric" value={form.interval} onChange={(e) => setForm({ ...form, interval: e.target.value })} /></label>
          <label>排序<input inputMode="numeric" value={form.weight} onChange={(e) => setForm({ ...form, weight: e.target.value })} /></label>
        </div>
        {hint && <p className="field-hint flush">{hint}</p>}
        <div className="probe-task-machines">
          <div className="probe-task-machines-head">
            <strong>机器（已选 {chosen.size} / {machines.length}）</strong>
            <span>
              <button type="button" className="btn sm ghost" onClick={() => setChosen(new Set(machines.map((m) => m.uuid)))}>全选</button>
              <button type="button" className="btn sm ghost" onClick={() => setChosen(new Set())}>清空</button>
            </span>
          </div>
          <div className="mute-chips">
            {machines.map((m) => (
              <button key={m.uuid} type="button" aria-pressed={chosen.has(m.uuid)} className={`mute-chip${chosen.has(m.uuid) ? " muted" : ""}`} onClick={() => toggle(m.uuid)}>
                {m.name}
              </button>
            ))}
          </div>
        </div>
        <div className="setting-actions">
          <button className="btn primary" disabled={busy}>{busy ? "保存中…" : "保存"}</button>
          <button type="button" className="btn" onClick={onClose}>取消</button>
        </div>
      </form>
    </Modal>
  );
}

const TASK_KIND: Record<string, string> = { icmp: "ICMP", tcp: "TCP", http: "HTTP" };

// MachineTasks is the latency checks seen from one machine: pick it, then
// switch on the checks it should run. Same table as the by-task view, so the
// two read as one list turned around.
export function MachineTasks({ machines, tasks, onSaved, onError }: {
  machines: ProbeMachine[];
  tasks: ProbeTask[];
  onSaved: (name: string) => void;
  onError: (message: string) => void;
}) {
  const [uuid, setUUID] = useState(machines[0]?.uuid ?? "");
  const runs = (id: string) => new Set(tasks.filter((t) => t.clients.includes(id)).map((t) => t.id));
  const [chosen, setChosen] = useState<Set<number>>(() => runs(uuid));
  const [busy, setBusy] = useState(false);
  const machine = machines.find((m) => m.uuid === uuid);
  const saved = runs(uuid);
  const dirty = chosen.size !== saved.size || [...chosen].some((id) => !saved.has(id));

  function pick(next: string) {
    setUUID(next);
    setChosen(runs(next));
  }

  const toggle = (id: number) => setChosen((cur) => {
    const next = new Set(cur);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    return next;
  });

  async function save() {
    if (!machine) return;
    setBusy(true);
    try {
      await api.setProbeMachineTasks(machine.uuid, [...chosen]);
      onSaved(machine.name);
    } catch (err) {
      onError(message(err, "保存失败"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <div className="mute-chips probe-machine-chips" role="radiogroup" aria-label="机器">
        {machines.map((m) => (
          <button key={m.uuid} type="button" role="radio" aria-checked={m.uuid === uuid}
            className={`mute-chip${m.uuid === uuid ? " muted" : ""}`} onClick={() => pick(m.uuid)}>
            {m.name}<small>{runs(m.uuid).size}</small>
          </button>
        ))}
      </div>
      {machine && (
        <>
          <table>
            <thead>
              <tr>
                <th>名称</th>
                <th>方式</th>
                <th>目标</th>
                <th className="num">间隔</th>
                <th className="probe-run-col">{machine.name} 测</th>
              </tr>
            </thead>
            <tbody>
              {tasks.map((t) => (
                <tr key={t.id}>
                  <td><strong>{t.name}</strong></td>
                  <td>{TASK_KIND[t.type] ?? t.type}</td>
                  <td className="mono">{t.target}</td>
                  <td className="num">{t.interval} 秒</td>
                  <td className="probe-run-col">
                    <button type="button" role="switch" aria-checked={chosen.has(t.id)} aria-label={`${machine.name} 测 ${t.name}`}
                      className={`toggle-switch${chosen.has(t.id) ? " on" : ""}`} onClick={() => toggle(t.id)}><span /></button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="probe-machine-save">
            <span className="muted">已选 {chosen.size} / {tasks.length}</span>
            {dirty && <button type="button" className="btn" onClick={() => setChosen(saved)}>还原</button>}
            <button type="button" className="btn primary" disabled={busy || !dirty} onClick={() => void save()}>{busy ? "保存中…" : "保存"}</button>
          </div>
        </>
      )}
    </>
  );
}

// AgentEnrollDialog gives the command that installs Komari's agent on a
// new machine and registers it here.
export function AgentEnrollDialog({ onClose }: { onClose: () => void }) {
  const [enroll, setEnroll] = useState<ProbeEnroll | null>(null);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  useEffect(() => {
    api.probeEnroll().then(setEnroll, (err) => setError(message(err, "读取接入设置失败")));
  }, []);

  async function newKey() {
    setError("");
    try {
      setEnroll(await api.newProbeEnrollKey());
      setNotice("已生成新的注册密钥；已经接入的机器不受影响");
    } catch (err) {
      setError(message(err, "生成注册密钥失败"));
    }
  }

  return (
    <Modal title="接入 agent" subtitle="在机器上用 root 运行下面的命令，它会装上 Komari 官方 agent 并自动注册到面板。已经在机器页的机器会按 IP 自动关联。" size="wide" onClose={onClose}>
      {error && <Banner kind="err">{error}</Banner>}
      {notice && <Banner kind="ok">{notice}</Banner>}
      {enroll && !enroll.host && <Banner kind="warn">先在「探针」页的「公开页」里填好域名，agent 要连这个域名上报。</Banner>}
      {enroll?.command ? (
        <div className="probe-command">
          <code className="mono">{enroll.command}</code>
          <button type="button" className="btn sm" onClick={() => void navigator.clipboard.writeText(enroll.command).then(() => setNotice("已复制"), () => setError("复制失败，请手动选中复制"))}>
            <Copy size={14} />复制
          </button>
        </div>
      ) : (
        enroll && enroll.host && <p className="muted">还没有注册密钥。</p>
      )}
      <div className="setting-actions">
        <button type="button" className="btn" onClick={() => void newKey()}><KeyRound size={14} />{enroll?.key ? "换一个注册密钥" : "生成注册密钥"}</button>
      </div>
      <p className="field-hint flush">注册密钥只用于新机器第一次注册；泄露了就换一个，已接入的机器各自有独立的 token。</p>
    </Modal>
  );
}

// ThemeUpload installs a new version of the public page's theme.
export function ThemeUpload({ theme }: { theme: string }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  async function upload(file: File | undefined) {
    if (!file) return;
    setBusy(true);
    setError("");
    setNotice("");
    try {
      const { version } = await api.uploadProbeTheme(file);
      setNotice(`${theme} 已更新${version ? `到 ${version}` : ""}，刷新公开页即可看到`);
    } catch (err) {
      setError(message(err, "上传失败"));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="probe-theme-upload">
      {error && <Banner kind="err">{error}</Banner>}
      {notice && <Banner kind="ok">{notice}</Banner>}
      <label className="btn">
        {busy ? "上传中…" : `更新 ${theme}`}
        <input type="file" accept=".zip,application/zip" hidden disabled={busy} onChange={(e) => { void upload(e.target.files?.[0]); e.target.value = ""; }} />
      </label>
      <span className="field-hint flush">上传主题发布页的 zip 包（里面有 komari-theme.json 和 dist/），会整个替换现在的版本。</span>
    </div>
  );
}
