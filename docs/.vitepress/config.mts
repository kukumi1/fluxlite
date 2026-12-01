import { defineConfig } from "vitepress";

export default defineConfig({
  lang: "zh-CN",
  title: "fluxlite",
  description: "轻量级多跳端口转发、sing-box 节点与探针监控面板",
  base: "/fluxlite/",
  cleanUrls: true,
  lastUpdated: true,
  themeConfig: {
    nav: [
      { text: "首页", link: "/" },
      { text: "架构说明", link: "/ARCHITECTURE" },
      { text: "运维手册", link: "/OPERATIONS" },
      { text: "节点与订阅", link: "/SINGBOX" },
      { text: "下载发布", link: "https://github.com/kukumi1/fluxlite/releases" },
    ],
    sidebar: [
      {
        text: "架构与规划",
        items: [
          { text: "架构说明", link: "/ARCHITECTURE" },
          { text: "路线图与限制", link: "/ROADMAP" },
        ],
      },
      {
        text: "运维与排障",
        items: [
          { text: "运维手册", link: "/OPERATIONS" },
        ],
      },
      {
        text: "节点、订阅与通知",
        items: [
          { text: "sing-box 用户节点", link: "/SINGBOX" },
          { text: "节点订阅", link: "/SUBSCRIPTIONS" },
          { text: "Telegram 管理入口", link: "/TELEGRAM" },
        ],
      },
    ],
    socialLinks: [
      { icon: "github", link: "https://github.com/kukumi1/fluxlite" },
    ],
    search: { provider: "local" },
    outline: { level: [2, 3], label: "本页目录" },
    docFooter: { prev: "上一页", next: "下一页" },
    lastUpdated: { text: "最后更新" },
    returnToTopLabel: "回到顶部",
    sidebarMenuLabel: "菜单",
    darkModeSwitchLabel: "外观",
  },
});
