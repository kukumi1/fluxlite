import { lazy, Suspense, useEffect, useEffectEvent, useRef, useState } from "react";
import {
  BellRing,
  LayoutDashboard,
  Radar,
  Menu,
  X,
  ChevronRight,
  LogOut,
  Moon,
  ScrollText,
  Server,
  Sun,
  TerminalSquare,
  Network,
  Waypoints,
  Zap,
} from "lucide-react";
import { api, isEmbedMode, isTelegramMode, openPulseNodes } from "./api";
import { TelegramApp } from "./pages/TelegramApp";
import type { Tone } from "./lib/region";
import { SidebarPet } from "./components/SidebarPet";
import { readPreference, writePreference } from "./lib/preferences";
import { ThemeProvider, useTheme, useThemeState } from "./theme";
import { Login } from "./pages/Login";
import { Recovery } from "./pages/Recovery";
import { Dashboard } from "./pages/Dashboard";
import { Nodes } from "./pages/Nodes";
import { Routes } from "./pages/Routes";
import { Audit } from "./pages/Audit";
import { TrafficAudit } from "./pages/TrafficAudit";
import { Account } from "./pages/Account";
import { SingBox } from "./pages/SingBox";
import { Subscriptions } from "./pages/Subscriptions";
import { Notifications } from "./pages/Notifications";

// 终端页连同 xterm 一起单独打包：不开终端的人不该为它下载一份终端模拟器。
const Console = lazy(() => import("./pages/Console").then((m) => ({ default: m.Console })));

type Tab = "dashboard" | "routes" | "nodes" | "singbox" | "subscriptions" | "traffic-audit" | "console" | "notifications" | "audit" | "account";
type AuthState = "checking" | "in" | "out";

const EMBED_TABS = new Set<Tab>(["routes", "singbox", "subscriptions", "traffic-audit", "console"]);

// Each place keeps one tone, so its icon chip in the sidebar is how it is
// recognised at a glance (and still is when the sidebar is collapsed).
const MAIN_NAV = [
  { id: "dashboard", label: "仪表盘", icon: LayoutDashboard, tone: "lime" },
  { id: "routes", label: "链路", icon: Waypoints, tone: "lilac" },
  { id: "nodes", label: "机器", icon: Server, tone: "sky" },
  { id: "singbox", label: "节点", icon: Network, tone: "peach" },
  { id: "subscriptions", label: "订阅", icon: ScrollText, tone: "sun" },
  { id: "traffic-audit", label: "流量审计", icon: Radar, tone: "sky" },
  { id: "console", label: "终端", icon: TerminalSquare, tone: "lime" },
] as const;

const ADMIN_NAV = [
  { id: "notifications", label: "通知", icon: BellRing, tone: "peach" },
  { id: "audit", label: "审计日志", icon: ScrollText, tone: "lilac" },
] as const;

function isTab(value: unknown): value is Tab {
  return value === "account" || MAIN_NAV.some((item) => item.id === value) || ADMIN_NAV.some((item) => item.id === value);
}

function initialTab(): Tab {
  const wanted = new URLSearchParams(window.location.search).get("tab");
  if (isEmbedMode()) return isTab(wanted) && EMBED_TABS.has(wanted) ? wanted : "routes";
  return isTab(wanted) ? wanted : "dashboard";
}

function initialConsoleNode(): number | null {
  const node = Number(new URLSearchParams(window.location.search).get("node"));
  return Number.isSafeInteger(node) && node > 0 ? node : null;
}

export function App() {
  const theme = useThemeState();
  return (
    <ThemeProvider value={theme}>
      {isTelegramMode() ? <TelegramApp /> : <Shell />}
    </ThemeProvider>
  );
}

function Shell() {
  const [authState, setAuthState] = useState<AuthState>("checking");
  const [ssoState, setSSOState] = useState<"waiting" | "checking" | "fallback">("waiting");
  const sessionCheck = useRef(0);
  const [recovering, setRecovering] = useState(false);
  const [username, setUsername] = useState("");
  const [avatar, setAvatar] = useState("");
  const [tab, setTab] = useState<Tab>(initialTab);
  const [consoleNode, setConsoleNode] = useState(initialConsoleNode);
  const { theme, setTheme, toggle } = useTheme();
  const [collapsed, setCollapsed] = useState(() => readPreference("fluxlite-sidebar-collapsed") === "true");
  const [mobileOpen, setMobileOpen] = useState(false);
  const sidebarRef = useRef<HTMLElement>(null);

  function navigate(next: Tab) {
    if (isEmbedMode()) {
      if (next === "nodes") return openPulseNodes();
      if (!EMBED_TABS.has(next)) return;
    }
    setTab(next);
    setMobileOpen(false);
  }

  function toggleSidebar() {
    const next = !collapsed;
    writePreference("fluxlite-sidebar-collapsed", String(next));
    setCollapsed(next);
  }

  useEffect(() => {
    if (!mobileOpen) return;
    const previous = document.body.style.overflow;
    const previousFocus = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const controls = () => Array.from(sidebarRef.current?.querySelectorAll<HTMLButtonElement>("button:not(:disabled)") ?? []).filter((element) => element.getClientRects().length > 0);
    document.body.style.overflow = "hidden";
    controls()[0]?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") setMobileOpen(false);
      if (event.key !== "Tab") return;
      const buttons = controls();
      const first = buttons[0];
      const last = buttons[buttons.length - 1];
      if (event.shiftKey && document.activeElement === first) {
        event.preventDefault();
        last?.focus();
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault();
        first?.focus();
      }
    };
    const onResize = () => {
      if (window.innerWidth > 860) setMobileOpen(false);
    };
    window.addEventListener("keydown", onKey);
    window.addEventListener("resize", onResize);
    return () => {
      document.body.style.overflow = previous;
      previousFocus?.focus();
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("resize", onResize);
    };
  }, [mobileOpen]);

  function openConsole(nodeID: number) {
    setConsoleNode(nodeID);
    navigate("console");
  }

  async function checkSession() {
    const sequence = ++sessionCheck.current;
    try {
      const me = await api.me();
      if (sequence !== sessionCheck.current) return;
      setUsername(me.username);
      setAvatar(me.avatar);
      setSSOState("waiting");
      setAuthState("in");
    } catch {
      if (sequence !== sessionCheck.current) return;
      setSSOState((state) => state === "checking" ? "fallback" : state);
      setAuthState("out");
    }
  }

  useEffect(() => {
    // Consume the deep link only after both initializers have run. Keep the
    // mount, theme, other query parameters and hash intact on refresh.
    const url = new URL(window.location.href);
    if (url.searchParams.has("tab")) {
      url.searchParams.delete("tab");
      url.searchParams.delete("node");
      window.history.replaceState(window.history.state, "", url);
    }
    void checkSession();
    return () => { sessionCheck.current++; };
  }, []);

  const onParentMessage = useEffectEvent((event: MessageEvent) => {
    if (event.origin !== window.location.origin || event.source !== window.parent) return;
    const { data } = event;
    if (data?.type === "pulse:navigate") {
      if (data.tab === "console" && Number.isSafeInteger(data.nodeId) && data.nodeId > 0) openConsole(data.nodeId);
      else if (isTab(data.tab)) navigate(data.tab);
    } else if (data?.type === "pulse:theme" && (data.theme === "light" || data.theme === "dark")) {
      setTheme(data.theme);
    } else if (data?.type === "pulse:sso-ready") {
      if (authState === "out") setSSOState("checking");
      void checkSession();
    }
  });

  useEffect(() => {
    if (!isEmbedMode()) return;
    const receive = (event: MessageEvent) => onParentMessage(event);
    window.addEventListener("message", receive);
    return () => window.removeEventListener("message", receive);
  }, []);

  useEffect(() => {
    if (isEmbedMode()) window.parent.postMessage({ type: "pulse:flux-tab", tab }, window.location.origin);
  }, [tab]);

  useEffect(() => {
    if (!isEmbedMode() || authState !== "out" || ssoState !== "waiting") return;
    window.parent.postMessage({ type: "pulse:flux-need-sso" }, window.location.origin);
    const timer = window.setTimeout(() => setSSOState("fallback"), 2500);
    return () => window.clearTimeout(timer);
  }, [authState, ssoState]);

  if (isEmbedMode() && (authState === "checking" || (authState === "out" && ssoState !== "fallback"))) {
    return <div className="login-wrap muted" role="status">正在同步管理台会话…</div>;
  }
  if (authState === "checking") {
    return <div className="login-wrap muted">加载中…</div>;
  }
  if (authState === "out") {
    return recovering
      ? <Recovery onBack={() => setRecovering(false)} />
      : <Login onAuthenticated={() => void checkSession()} onForgotPassword={() => setRecovering(true)} />;
  }

  async function logout() {
    try {
      await api.logout();
    } finally {
      setMobileOpen(false);
      setAuthState("out");
    }
  }

  function navButton(item: { id: string; label: string; icon: typeof Server; tone: Tone }) {
    const Icon = item.icon;
    return (
      <button
        key={item.id}
        className={tab === item.id ? "active" : ""}
        onClick={() => navigate(item.id as Tab)}
        title={item.label}
        aria-current={tab === item.id ? "page" : undefined}
      >
        <span className={`nav-icon-chip tone-${item.tone}`}><Icon className="nav-icon" size={16} /></span>
        <span className="nav-label-text">{item.label}</span>
      </button>
    );
  }

  return (
    <div className={isEmbedMode() ? "app app-embedded" : `app${collapsed ? " sidebar-collapsed" : ""}${mobileOpen ? " mobile-open" : ""}`}>
      {mobileOpen && <button className="sidebar-scrim" aria-label="关闭导航" onClick={() => setMobileOpen(false)} />}
      {!isEmbedMode() && <aside ref={sidebarRef} className="sidebar" id="main-navigation" aria-label="主导航">
        <div className="sidebar-head">
          <button className="nav-toggle" onClick={toggleSidebar} aria-label={collapsed ? "展开侧边栏" : "收起侧边栏"} aria-expanded={!collapsed} aria-controls="main-navigation"><span /></button>
          <div className="brand">
            <span className="brand-mark">
              <Zap size={16} />
            </span>
            <span className="brand-name">fluxlite<span className="brand-dot">.</span></span>
          </div>
          <button className="icon-btn mobile-close" onClick={() => setMobileOpen(false)} aria-label="关闭导航"><X size={18} /></button>
        </div>

        <div className="sidebar-scroll">
          <div className="sidebar-group-label">工作空间</div>
          <nav className="nav">{MAIN_NAV.map(navButton)}</nav>

          <div className="sidebar-group-label">管理</div>
          <nav className="nav">{ADMIN_NAV.map(navButton)}</nav>
        </div>

        <SidebarPet />

        <div className="sidebar-footer">
          <div className="row" style={{ flexWrap: "nowrap", gap: 6 }}>
            <button
              className={`account-link ${tab === "account" ? "active" : ""}`}
              onClick={() => navigate("account")}
              title="个人中心"
            >
              {avatar ? (
                <img className="avatar" src={avatar} alt="" />
              ) : (
                <span className="avatar">{username.slice(0, 1).toUpperCase()}</span>
              )}
              <span className="account-meta">
                <span className="account-name">{username}</span>
                <span className="account-role">管理员</span>
              </span>
            </button>
            <button className="icon-btn logout-button" onClick={() => void logout()} title="退出登录" aria-label="退出登录">
              <LogOut size={16} />
            </button>
          </div>
        </div>
      </aside>}

      <main className="main">
        {!isEmbedMode() && <header className="topbar">
          <div className="breadcrumb">
            <button className="icon-btn mobile-menu" onClick={() => setMobileOpen(true)} aria-label="打开导航" aria-expanded={mobileOpen} aria-controls="main-navigation"><Menu size={18} /></button>
            <span className="breadcrumb-root">{MAIN_NAV.some((item) => item.id === tab) ? "工作空间" : ADMIN_NAV.some((item) => item.id === tab) ? "管理" : "账号"}</span><ChevronRight size={14} className="breadcrumb-root" />
            <strong>{[...MAIN_NAV, ...ADMIN_NAV].find((item) => item.id === tab)?.label ?? "个人中心"}</strong>
          </div>
          <div className="topbar-actions">
            <button className="icon-btn" onClick={toggle} title={theme === "dark" ? "切换到亮色" : "切换到暗色"} aria-label={theme === "dark" ? "切换到亮色" : "切换到暗色"}>{theme === "dark" ? <Sun size={18} /> : <Moon size={18} />}</button>
            <button className="topbar-profile" onClick={() => navigate("account")} title="个人中心">{avatar ? <img src={avatar} alt="" /> : <span>{username.slice(0, 1).toUpperCase()}</span>}<span className="topbar-username">{username}</span></button>
          </div>
        </header>}
        <div className="main-inner">
          {!isEmbedMode() && tab === "dashboard" && <Dashboard onNavigate={navigate} />}
          {tab === "routes" && <Routes />}
          {!isEmbedMode() && tab === "nodes" && <Nodes onOpenConsole={openConsole} />}
          {tab === "singbox" && <SingBox />}
          {tab === "subscriptions" && <Subscriptions />}
          {tab === "traffic-audit" && <TrafficAudit />}
          {tab === "console" && (
            <Suspense fallback={<p className="muted">正在载入终端…</p>}>
              <Console initialNode={consoleNode} />
            </Suspense>
          )}
          {!isEmbedMode() && tab === "notifications" && <Notifications />}
          {!isEmbedMode() && tab === "audit" && <Audit />}
          {!isEmbedMode() && tab === "account" && (
            <Account
              onUsernameChanged={setUsername}
              onAvatarChanged={setAvatar}
              onSignedOut={() => setAuthState("out")}
            />
          )}
        </div>
      </main>
    </div>
  );
}
