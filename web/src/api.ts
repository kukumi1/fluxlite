export type AuthType = "key" | "password";
export type Protocol = "tcp" | "tcp+udp";
export type NodeStatus = "unknown" | "online" | "offline";
export type InitSystem = "systemd" | "openrc" | "";
export type SingBoxProtocol = "ss2022" | "anytls" | "vless-reality" | "hysteria2" | "tuic" | "trojan" | "vmess" | "vless-tls";
export type SingBoxSource = "managed" | "external";
export type SubscriptionFormat = "clash" | "base64" | "shadowrocket" | "loon" | "qx";
export interface SubscriptionEntry { node_id: number; protocol: SingBoxProtocol; port?: number }
export interface Subscription {
  id: number;
  link_available?: boolean;
  mode: "collection" | "owned";
  name: string;
  enabled: boolean;
  status: string;
  quota_bytes: number;
  used_bytes: number;
  expires_at: string | null;
  created_at: string;
  members: Array<SubscriptionEntry & { user_id: number }>;
  /** 在节点列表里加「到期」「剩余流量」两个占位节点，给不显示订阅信息的客户端看。 */
  info_nodes: boolean;
}
export interface SubscriptionCandidate {
  user_id: number;
  node_id: number;
  name: string;
  node_name: string;
  protocol: SingBoxProtocol;
  port: number;
  subscription_id: number | null;
  subscription_name: string;
}
export interface SubscriptionInput {
  name: string;
  user_ids: number[];
}
export interface SubscriptionPreview {
  content: string;
  content_type: string;
  unsupported: string[] | null;
  included_count: number;
}
export type SingBoxStatus = "unknown" | "running" | "stopped" | "exhausted" | "expired" | "error";
export type SingBoxCipher = "2022-blake3-aes-128-gcm" | "2022-blake3-aes-256-gcm" | "2022-blake3-chacha20-poly1305";

export interface SingBoxUser {
  id: number;
  node_id: number;
  node_name?: string;
  name: string;
  protocol: SingBoxProtocol;
  port: number;
  enabled: boolean;
  source: SingBoxSource;
  status: SingBoxStatus;
  service_name: string;
  config_path: string;
  base_quota_bytes: number;
  top_up_bytes: number;
  used_in: number;
  used_out: number;
  period_started_at: string;
  period_ends_at: string;
  period_days: number;
  expires_at: string | null;
  quota_paused_at: string | null;
  upload_limit_bps: number;
  download_limit_bps: number;
  rate_limit_error?: string;
}

export interface SingBoxDiscovery {
  node_id: number;
  path: string;
  tag: string;
  protocol: SingBoxProtocol;
  port: number;
  running: boolean;
}

// Ports are allocated upward from the start of the pool, so starting at 1
// would hand the first route a privileged port that scanners flag and cloud
// security-group templates treat specially. 10000 keeps allocations in the
// range operators expect to see.
export const DEFAULT_PORT_START = 10000;
export const DEFAULT_PORT_END = 65535;

export interface Node {
  id: number;
  name: string;
  host: string;
  ssh_port: number;
  ssh_user: string;
  auth_type: AuthType;
  via_node_id: number | null;
  port_start: number;
  port_end: number;
  host_key: string;
  arch: string;
  os_id: string;
  init_system: InitSystem;
  udp_capable: boolean | null;
  skip_udp_probe: boolean;
  /** 探测得知：绑 [::] 能否同时服务 IPv4 和 IPv6。未探测时为 null。 */
  ipv6_capable: boolean | null;
  /** 探测到的全局 IPv6 地址，没有则为空串。host 永远是 v4，所以必须单独记。 */
  ipv6_address: string;
  /** 手填的 IPv6 入口：服务商把这个公网 v6 转进本机 IPv4 的那种 NAT 机才需要。 */
  ipv6_entry: string;
  realm_version: string;
  status: NodeStatus;
  last_seen: string | null;
}

/**
 * 一台机器的资源快照。
 *
 * 每个测量字段都可能是 null —— busybox 缺文件、容器藏计数器都会这样。
 * null 一律显示为「—」，绝不画成 0：闲置的 CPU 和没问到的 CPU 不是一回事。
 */
export interface NodeMetrics {
  node_id: number;
  cpu_percent: number | null;
  cores: number | null;
  cpu_model: string;
  mem_total: number | null;
  mem_used: number | null;
  swap_total: number | null;
  swap_used: number | null;
  disk_total: number | null;
  disk_used: number | null;
  load1: number | null;
  load5: number | null;
  load15: number | null;
  uptime_sec: number | null;
  kernel: string;
  net_rx_bytes: number | null;
  net_tx_bytes: number | null;
  net_rx_rate: number | null;
  net_tx_rate: number | null;
  /** host 表示读数来自宿主机 /proc，在容器里意味着它描述的不是这台容器。 */
  mem_source: "host" | "cgroup";
  /** 非空表示检测到容器化，值是检测到的类型。 */
  container: string;
  /** agent 是机器上的 agent 主动推上来的（几秒一次），ssh 是面板定时登录采的。 */
  source: "ssh" | "agent";
  collected_at: string;
}

/** 面板装在机器上的 agent。 */
export interface NodeAgent {
  node_id: number;
  installed_at: string;
  last_report_at: string | null;
  /** 此刻和面板之间有没有连接。 */
  online: boolean;
  /** 在线时 agent 报上来的版本。 */
  version: string;
  /** 自动升级到面板版本失败的原因，空表示没失败。 */
  upgrade_error: string;
}

/** 保存在服务端的快捷命令，换浏览器仍在，也会进面板备份。 */
export interface ConsoleCommand {
  id: number;
  name: string;
  command: string;
  created_at: string;
}

export interface RouteHop {
  route_id: number;
  hop_order: number;
  node_id: number;
  relay_port: number;
  // Latency of this hop's outgoing link, null until a verification measures it.
  latency_ms: number | null;
  latency_at: string | null;
  // Liveness as of the last background sample; null means never checked.
  running: boolean | null;
  checked_at: string | null;
  // Whether this hop could last connect to its next hop or landing; null
  // until tried, or when the hop could not be asked.
  reachable: boolean | null;
  reach_at: string | null;
}

export interface Route {
  id: number;
  name: string;
  slug: string;
  target: string;
  protocol: Protocol;
  entry_port: number;
  enabled: boolean;
  /** 首跳是否绑 [::]，即客户端能否用 IPv6 连进来。 */
  listen_ipv6: boolean;
  quota_bytes: number | null;
  quota_reset_day: number;
  /** 非空表示这条链路是被面板按额度停掉的，不是人停的。 */
  quota_paused_at: string | null;
  hops: RouteHop[];
}

export interface QuotaState {
  route_id: number;
  period_start: string;
  used_bytes: number;
  /** 本周期没有任何计数时为 false —— 用量数字无意义，额度也不会被执行。 */
  measured: boolean;
}

export interface HopOutcome {
  node_name: string;
  hop_order: number;
  listen: number;
  remote: string;
  changed: boolean;
  action: string;
  error?: string;
}

export interface ApplyResult {
  route_name: string;
  hops: HopOutcome[];
}

/** A node whose relay outlived the route's deletion. */
export interface RouteLeftover {
  node_id: number;
  node_name: string;
  reason: string;
}

export interface DeleteResult {
  ok: boolean;
  leftovers: RouteLeftover[] | null;
}

/** A route's cumulative byte counts, taken at the hop named by hop_order. */
export interface Traffic {
  bytes_in: number;
  bytes_out: number;
  updated_at: string;
  /** 计到这个数字的跳；from_entry 为假时它不是入口跳，数字会偏小。 */
  hop_order: number;
  from_entry: boolean;
}

/** 客户端该用的 IPv6 地址：手填的入口优先，其次是探测到的。 */
export function ipv6DialAddress(n: Node): string {
  return n.ipv6_entry || n.ipv6_address;
}

/** 能不能从 IPv6 连到这台机器：自己持有公网 v6，或服务商映射了一个进来。 */
export function ipv6Reachable(n: Node): boolean {
  return n.ipv6_entry !== "" || n.ipv6_capable === true;
}

/** 全部链路某一天的合计。 */
export interface DailyTotal {
  day: string;
  bytes_in: number;
  bytes_out: number;
  /** 为假表示那天没有任何链路记到数 —— 不是「流量为 0」，是没人量。 */
  counted: boolean;
}

export interface DailyTraffic {
  day: string;
  bytes_in: number;
  bytes_out: number;
}

export interface Check {
  name: string;
  verdict: "pass" | "fail" | "unknown";
  detail: string;
  latency_ms?: number;
}

export interface VerifyReport {
  route_name: string;
  checks: Check[];
  proven: boolean;
}

export interface ProbeResult {
  facts: {
    Arch: string;
    OSID: string;
    InitSystem: InitSystem;
    RealmVersion: string;
    Hostname: string;
  };
  udp: {
    Supported: boolean | null;
    Method: string;
    Detail: string;
  } | null;
}

export interface HopStatusEntry {
  node_id: number;
  node_name: string;
  hop_order: number;
  listen: number;
  // null until the background sampler has reached this hop. Not the same as
  // false: unchecked must not be drawn as down.
  running: boolean | null;
  checked_at: string | null;
  error?: string;
}

export interface RouteStatus {
  route_id: number;
  name: string;
  hops: HopStatusEntry[];
}

export interface AuditEntry {
  id: number;
  ts: string;
  actor: string;
  action: string;
  target: string;
  detail: string;
  ip: string;
}

/** 一次连接：哪台机器的哪个节点访问了什么。 */
export interface TrafficAuditRecord {
  id: number;
  at: string;
  /** 节点的唯一键。 */
  node: string;
  name: string;
  machine: string;
  port?: number;
  protocol?: string;
  target: string;
  /** 节点里的用户名（x-ui 的 email、sing-box 的用户名）；入站没分用户时为空。 */
  client?: string;
  /** 节点看到的来源地址。 */
  client_ip?: string;
  /** 来源在哪：城市，或「自己的机器 X」「NAT 网关」「本机转发」。 */
  client_where?: string;
  client_isp?: string;
  /** 被节点的路由规则拦下了。 */
  blocked?: boolean;
  count: number;
}

/** 最近几分钟连过来的一个地址。machine 有值说明是自己的中转机，不是客户端。 */
export interface OnlinePeer {
  ip: string;
  last_seen: string;
  region?: string;
  isp?: string;
  machine?: string;
  /** 经哪条链路来的；空表示直接连到这个节点。 */
  via?: string;
  /** 内网或运营商共享地址：机器商的 NAT 网关改写了来源，背后是谁看不到。 */
  gateway?: boolean;
}

/** 面板能不能看到链路入口上是谁在连。 */
export type EntryState = "pending" | "ok" | "no_agent" | "outdated" | "failed";

export interface RouteOnline {
  state: EntryState;
  peers: OnlinePeer[];
}

/** 客户端用着的一样东西：一个节点（直连或经某条链路），或落地不在面板里的一条链路。 */
export interface OnlineUse {
  node?: string;
  /** 节点所在的机器。 */
  machine?: string;
  route?: string;
  last_seen: string;
}

/** 一个客户端 IP 和它正在用的全部节点、链路。 */
export interface OnlineClient {
  ip: string;
  last_seen: string;
  region?: string;
  isp?: string;
  /** 这个地址是面板里的机器，在转发面板链路以外的连接；它背后的客户端看不到。 */
  machine?: string;
  /** 这个地址是哪台机器的 NAT 网关；直连那台机器的人都从它进来，看不到是谁。 */
  gateway?: string;
  uses: OnlineUse[];
}

export interface BlindRoute {
  name: string;
  state: EntryState;
}

export interface OnlineIPs {
  window_sec: number;
  routes: Record<string, RouteOnline>;
  /** 按 sing-box 节点 ID；没人在线的节点不出现。 */
  singbox: Record<string, OnlinePeer[]>;
  /** 同一份数据按客户端汇总，最近活跃的在前。 */
  clients: OnlineClient[];
  /** 入口看不到谁在连的链路。 */
  blind: BlindRoute[];
}

export interface TrafficAuditPage {
  items: TrafficAuditRecord[] | null;
  page: number;
  page_size: number;
  total: number;
  capacity: number;
  machines: string[] | null;
}

export interface Enrollment {
  secret: string;
  url: string;
}

export interface Account {
  username: string;
  public_url?: string;
  totp_enrolled: boolean;
  created_at: string;
  updated_at: string;
  sessions: number;
  /** PNG 的 data URL；空串表示没设头像，回落到首字母。 */
  avatar: string;
}

export interface RecoverySettings {
  enabled: boolean;
  question: string;
}

export interface RecoveryProof {
  username: string;
  recovery_code: string;
}

export interface EnrollRequest {
  name: string;
  host: string;
  ssh_port: number;
  ssh_user: string;
  port_start: number;
  port_end: number;
  via_node_id: number | null;
  skip_udp_probe: boolean;
}

export interface EnrollTicket {
  token: string;
  command: string;
  expires_at: string;
}

export class ApiError extends Error {
  readonly status: number;
  /** 页面要据此给出下一步的错误才带，例如 node_unreachable。 */
  readonly code?: string;
  constructor(status: number, message: string, code?: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

let telegramToken = "";

export function setTelegramToken(token: string) {
  telegramToken = token;
}

export function isTelegramMode(): boolean {
  return typeof window !== "undefined" && /^\/telegram\/?$/.test(window.location.pathname);
}

const embedded = typeof window !== "undefined" && !isTelegramMode() && new URLSearchParams(window.location.search).get("embed") === "1";
const embeddedBrand = typeof window !== "undefined" ? (new URLSearchParams(window.location.search).get("brand")?.trim() || "CONTROL PANEL") : "CONTROL PANEL";

export function isEmbedMode(): boolean {
  return embedded;
}

export function embedBrand(): string {
  return embeddedBrand;
}

export function openPulseNodes() {
  window.parent.postMessage({ type: "pulse:open-nodes" }, window.location.origin);
}

export function isSubpathMount(): boolean {
  return typeof window !== "undefined" && (window.location.pathname === "/fl" || window.location.pathname.startsWith("/fl/"));
}

export function apiPrefix(): string {
  return isSubpathMount() ? "/fl/api" : "/api";
}

// External clients and managed nodes need the public panel URL, even when
// the browser reaches its API through a same-origin proxy.
let cachedPublicOrigin = "";

export function getPublicOrigin(): string {
  return cachedPublicOrigin || window.location.origin;
}

export interface TelegramSettings {
  enabled: boolean;
  configured: boolean;
  bot_username: string;
  panel_url: string;
  bound_user_id: string;
  bound_username: string;
  status: string;
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const telegram = isTelegramMode();
  if (telegram && path !== "/telegram/auth" && !telegramToken) {
    throw new ApiError(401, "请从 Telegram Bot 重新打开面板");
  }
  const headers = new Headers(init?.headers);
  if (init?.body) headers.set("Content-Type", "application/json");
  if (telegram && telegramToken) headers.set("Authorization", `Bearer ${telegramToken}`);
  const res = await fetch(`${apiPrefix()}${path}`, {
    ...init,
    credentials: telegram ? "omit" : "same-origin",
    headers,
  });

  const text = await res.text();
  const body = text ? JSON.parse(text) : null;

  if (!res.ok) {
    const message =
      body && typeof body === "object" && "error" in body
        ? String(body.error)
        : `请求失败 (${res.status})`;
    const code = body && typeof body === "object" && "code" in body ? String(body.code) : undefined;
    throw new ApiError(res.status, message, code);
  }
  return body as T;
}

const post = <T,>(path: string, payload?: unknown) =>
  request<T>(path, {
    method: "POST",
    body: payload === undefined ? undefined : JSON.stringify(payload),
  });

export const api = {
  listSubscriptions: () => request<{ subscriptions: Subscription[] }>("/subscriptions"),
  listSubscriptionCandidates: () => request<{ nodes: SubscriptionCandidate[] }>("/subscriptions/candidates"),
  createSubscription: (input: SubscriptionInput) =>
    post<{ subscription: Subscription; token: string }>("/subscriptions", input),
  // Only the name and the nodes: a collection's policy lives on its nodes.
  updateSubscription: (id: number, input: Partial<SubscriptionInput>) =>
    request<Subscription>(`/subscriptions/${id}`, { method: "PATCH", body: JSON.stringify({ name: input.name, user_ids: input.user_ids }) }),
  setSubscriptionInfoNodes: (id: number, on: boolean) =>
    request<Subscription>(`/subscriptions/${id}`, { method: "PATCH", body: JSON.stringify({ info_nodes: on }) }),
  alertSettings: () => request<{ settings: AlertSettings; telegram_bound: boolean }>("/alerts/settings"),
  saveAlertSettings: (settings: AlertSettings) =>
    request<AlertSettings>("/alerts/settings", { method: "PUT", body: JSON.stringify(settings) }),
  testAlert: () => post<{ ok: boolean }>("/alerts/test"),
  deleteSubscription: (id: number) => request<{ ok: boolean }>(`/subscriptions/${id}`, { method: "DELETE" }),
  resetSubscriptionToken: (id: number) => post<{ token: string }>(`/subscriptions/${id}/reset-token`),
  getSubscriptionLink: (id: number) => request<{ token: string }>(`/subscriptions/${id}/link`, { method: "GET", cache: "no-store" }),
  previewSubscription: (id: number, format: SubscriptionFormat) =>
    request<SubscriptionPreview>(`/subscriptions/${id}/preview?format=${format}`),
  telegramSettings: () => request<TelegramSettings>("/account/telegram"),
  configureTelegram: (input: { enabled: boolean; token?: string; panel_url: string; password: string; code: string }) =>
    request<{ ok: boolean }>("/account/telegram", { method: "PUT", body: JSON.stringify(input) }),
  bindTelegram: (password: string, code: string) =>
    post<{ url: string; expires_at: string }>("/account/telegram/bind", { password, code }),
  unbindTelegram: (password: string, code: string) =>
    request<{ ok: boolean }>("/account/telegram/bind", { method: "DELETE", body: JSON.stringify({ password, code }) }),
  telegramMachineDraft: (draft: string) => request<{ input: Omit<NodeInput, "secret">; expires_at: string }>(`/telegram/machine-draft?draft=${encodeURIComponent(draft)}`),
  telegramAuth: (init_data: string) => post<{ token: string; expires_at: string }>("/telegram/auth", { init_data }),
  setupStatus: () => request<{ setup_needed: boolean }>("/setup/status"),
  setup: (username: string, password: string) =>
    post<Enrollment>("/setup", { username, password }),
  confirmSetup: (username: string, code: string) =>
    post<{ enrolled: boolean }>("/setup/confirm", { username, code }),
  login: (username: string, password: string, code: string) =>
    post<{ username: string }>("/login", { username, password, code }),
  logout: () => post<{ ok: boolean }>("/logout"),
  me: async () => {
    const account = await request<Account>("/me");
    const origin = account.public_url?.trim().replace(/\/+$/, "");
    if (origin) cachedPublicOrigin = origin;
    return account;
  },

  changePassword: (current: string, next: string) =>
    post<{ ok: boolean }>("/password", { current, next }),
  changeUsername: (password: string, next: string) =>
    post<{ ok: boolean }>("/account/username", { password, next }),
  beginTOTP: () => post<Enrollment>("/account/totp/begin"),
  enableTOTP: (code: string) => post<{ enrolled: boolean }>("/account/totp/enable", { code }),
  disableTOTP: (password: string, code: string) =>
    post<{ enrolled: boolean }>("/account/totp/disable", { password, code }),
  revokeSessions: () => post<{ ok: boolean }>("/account/sessions/revoke"),
  setAvatar: (data: string) => post<{ avatar: string }>("/account/avatar", { data }),
  clearAvatar: () => request<{ avatar: string }>("/account/avatar", { method: "DELETE" }),
  recoverySettings: () => request<RecoverySettings>("/account/recovery"),
  configureRecovery: (input: { password: string; code: string; question: string; answer: string }) =>
    post<{ recovery_code: string }>("/account/recovery", input),
  disableRecovery: (password: string, code: string) =>
    request<{ ok: boolean }>("/account/recovery", { method: "DELETE", body: JSON.stringify({ password, code }) }),
  recoveryQuestion: (proof: RecoveryProof) =>
    post<{ question: string; totp_required: boolean }>("/recovery/question", proof),
  resetForgottenPassword: (input: RecoveryProof & { answer: string; code: string; password: string }) =>
    post<{ ok: boolean }>("/recovery/reset", input),

  enrollTicket: (input: EnrollRequest) => post<EnrollTicket>("/enroll/ticket", input),
  // Reinstall reuses the node's own record, so nothing about the machine is
  // re-entered and the node id — and every route hanging off it — survives.
  reenrollTicket: (id: number) => post<EnrollTicket>(`/nodes/${id}/reenroll`),

  reorderNodes: (ids: number[]) => request<{ ok: boolean }>("/nodes/order", { method: "PUT", body: JSON.stringify({ ids }) }),
  listNodes: () => request<Node[] | null>("/nodes"),
  createNode: (input: NodeInput) => post<Node>("/nodes", input),
  updateNode: (id: number, input: NodeInput) =>
    request<Node>(`/nodes/${id}`, { method: "PUT", body: JSON.stringify(input) }),
  /** force 只删面板里的记录，不去机器上清理，给已经没了的机器用。 */
  deleteNode: (id: number, force = false) => request<{ ok: boolean }>(`/nodes/${id}${force ? "?force=1" : ""}`, { method: "DELETE" }),
  probeNode: (id: number) => post<ProbeResult>(`/nodes/${id}/probe`),
  installRealm: (id: number) => post<{ realm_version: string }>(`/nodes/${id}/realm`),
  installAgent: (id: number) => post<{ connected: boolean; panel_url: string; insecure: boolean }>(`/nodes/${id}/agent`),
  removeAgent: (id: number) => request<void>(`/nodes/${id}/agent`, { method: "DELETE" }),
  agents: () => request<Record<string, NodeAgent> | null>("/agents"),

  reorderRoutes: (ids: number[]) => request<{ ok: boolean }>("/routes/order", { method: "PUT", body: JSON.stringify({ ids }) }),
  listRoutes: () => request<Route[] | null>("/routes"),
  createRoute: (input: RouteInput) => post<Route>("/routes", input),
  updateRoute: (id: number, input: RouteInput) =>
    request<Route>(`/routes/${id}`, { method: "PUT", body: JSON.stringify(input) }),
  deleteRoute: (id: number) => request<DeleteResult>(`/routes/${id}`, { method: "DELETE" }),
  applyRoute: (id: number) => post<ApplyResult>(`/routes/${id}/apply`),
  verifyRoute: (id: number) => post<VerifyReport>(`/routes/${id}/verify`),
  stopRoute: (id: number) => post<{ ok: boolean }>(`/routes/${id}/stop`),
  startRoute: (id: number) => post<{ started: boolean; result: ApplyResult }>(`/routes/${id}/start`),
  routeTraffic: (id: number, days = 30) =>
    request<DailyTraffic[] | null>(`/routes/${id}/traffic?days=${days}`),

  status: () => request<RouteStatus[] | null>("/status"),
  traffic: () => request<Record<string, Traffic> | null>("/traffic"),
  dailyTotals: (days = 14) => request<DailyTotal[]>(`/traffic/daily?days=${days}`),
  metrics: () => request<Record<string, NodeMetrics> | null>("/metrics"),
  quotas: () => request<QuotaState[] | null>("/quotas"),
  listSingBoxUsers: () => request<SingBoxUser[] | null>("/singbox/users"),
  scanSingBox: (nodeID: number) => request<SingBoxDiscovery[] | null>(`/nodes/${nodeID}/singbox/scan`),
  createSingBoxUser: (input: SingBoxUserInput) => post<SingBoxUser>("/singbox/users", input),
    updateSingBoxUser: (id: number, input: SingBoxUserUpdate) => request<{ ok: boolean }>(`/singbox/users/${id}`, { method: "PUT", body: JSON.stringify(input) }),
  changeSingBoxPort: (id: number, port: number) => request<SingBoxPortMove>(`/singbox/users/${id}/port`, { method: "PUT", body: JSON.stringify({ port }) }),
  startSingBoxUser: (id: number) => post<{ enabled: boolean }>(`/singbox/users/${id}/start`),
  stopSingBoxUser: (id: number) => post<{ enabled: boolean }>(`/singbox/users/${id}/stop`),
  topUpSingBoxUser: (id: number, bytes: number) => post<{ ok: boolean }>(`/singbox/users/${id}/top-up`, { bytes }),
    reduceSingBoxQuota: (id: number, bytes: number) => post<{ ok: boolean }>(`/singbox/users/${id}/reduce`, { bytes }),
  resetSingBoxUser: (id: number) => post<{ ok: boolean }>(`/singbox/users/${id}/reset`),
  setSingBoxExpiry: (id: number, expiresAt: string | null) => post<{ ok: boolean }>(`/singbox/users/${id}/expiry`, { expires_at: expiresAt }),
  adoptSingBoxUser: (id: number, quotaBytes: number) =>
    post<{ ok: boolean }>(`/singbox/users/${id}/adopt`, { bytes: quotaBytes }),
  exportSingBoxUser: (id: number, family?: "ipv4" | "ipv6") => request<{ protocol: SingBoxProtocol; name: string; port: number; config: unknown; link: string; qr_data_url?: string; qr_error?: string; warnings?: string[]; address_family?: "ipv4" | "ipv6"; available_families?: string[] }>(`/singbox/users/${id}/export${family ? `?address_family=${family}` : ""}`),
  deleteSingBoxUser: (id: number) => request<{ ok: boolean }>(`/singbox/users/${id}`, { method: "DELETE" }),
  audit: (limit = 100) => request<AuditEntry[] | null>(`/audit?limit=${limit}`),
  onlineIPs: () => request<OnlineIPs>("/online-ips"),
  trafficAudit: (page: number, filter: { machine: string; q: string; until: number }) =>
    request<TrafficAuditPage>(
      `/traffic-audit?${new URLSearchParams({ page: String(page), machine: filter.machine, q: filter.q, until: String(filter.until) }).toString()}`,
    ),

  consoleStatus: () => request<{ unlocked: boolean }>("/console/status"),
  consoleUnlock: (password: string, code: string) =>
    post<{ unlocked: boolean }>("/console/unlock", { password, code }),
  consoleCommands: () => request<ConsoleCommand[] | null>("/console/commands"),
  createConsoleCommand: (name: string, command: string) =>
    post<ConsoleCommand>("/console/commands", { name, command }),
  deleteConsoleCommand: (id: number) =>
    request<{ ok: boolean }>(`/console/commands/${id}`, { method: "DELETE" }),
};

/**
 * 终端 WebSocket 的地址。
 *
 * 走当前页面的 origin，因为服务端会校验 Origin 必须与之相符 —— WebSocket 不受
 * 同源策略保护，那道校验是防止别的网站借你的 cookie 开 root shell 的唯一屏障。
 */
export function consoleSocketURL(nodeID: number): string {
  const scheme = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${scheme}//${window.location.host}${apiPrefix()}/nodes/${nodeID}/console`;
}

export interface NodeInput {
  name: string;
  host: string;
  ssh_port: number;
  ssh_user: string;
  auth_type: AuthType;
  secret: string;
  via_node_id: number | null;
  port_start: number;
  port_end: number;
  skip_udp_probe: boolean;
  ipv6_entry: string;
}

export interface RouteInput {
  name: string;
  target: string;
  protocol: Protocol;
  node_ids: number[];
  entry_port: number | null;
  enabled: boolean;
  listen_ipv6: boolean;
  /** null 表示不限额。0 不是同义词——那表示一个字节都不许跑。 */
  quota_bytes: number | null;
  quota_reset_day: number;
}

export interface SingBoxUserInput {
  node_id: number;
  name: string;
  protocol: SingBoxProtocol;
  port: number;
  quota_bytes: number;
  cipher: SingBoxCipher;
  access_days: number;
  expires_at: string | null;
  upload_limit_mbps: number;
  download_limit_mbps: number;
}

/** 换端口的结果。landing_routes 是落地地址还指着旧端口、需要手动改的链路。 */
export interface SingBoxPortMove {
  port: number;
  landing_routes: string[] | null;
}
export interface SingBoxUserUpdate {
  name: string;
  quota_bytes: number;
  period_days: number;
  expires_at: string | null;
  enabled: boolean;
  upload_limit_mbps: number;
  download_limit_mbps: number;
}

export interface AlertSettings {
  events: {
    node_offline: boolean;
    route_down: boolean;
    quota: boolean;
    expiry: boolean;
    daily: boolean;
  };
  /** 每日汇总在 UTC+8 的哪个小时发。 */
  daily_hour: number;
  /** 按事件排除的机器：只对与单台机器有关的事件生效，之后新加的机器默认都通知。 */
  excluded_nodes: Record<string, number[]>;
}
