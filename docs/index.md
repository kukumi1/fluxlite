---
layout: home

hero:
  name: fluxlite
  text: 多跳端口转发 + sing-box 节点面板
  tagline: Go 单二进制内嵌前端，专注 SSH 纳管的 Realm 多跳中转、sing-box 独立用户节点、客户端订阅与实时流量审计
  actions:
    - theme: brand
      text: 运维手册
      link: /OPERATIONS
    - theme: alt
      text: 架构说明
      link: /ARCHITECTURE
    - theme: alt
      text: sing-box 节点
      link: /SINGBOX
    - theme: alt
      text: GitHub
      link: https://github.com/kukumi1/fluxlite

features:
  - title: Realm 多跳端口转发
    details: 支持 TCP / TCP+UDP 任意跳数转发、IPv6 单栈入口与 NAT 端口避让；从末跳往前幂等下发，支持逐跳探测、末跳抓包验证与配置漂移自愈。
    link: /ARCHITECTURE#一条链路的生命周期
  - title: sing-box 用户节点与接管
    details: 支持 SS2022、AnyTLS、VLESS Reality/TLS、Hysteria2、TUIC、Trojan、VMess；独立系统用户隔离与 tc 限速，并支持扫描接管已有 conf.d 配置。
    link: /SINGBOX
  - title: 纯 SSH 零入侵运维
    details: SSH / ProxyJump 完成全部下发与 10 秒资源采样，需要秒级数据的机器可一键装上只读的 agent（秒级监控、审计读取不再占用 SSH）；内置一键注册与浏览器 Web 终端。
    link: /OPERATIONS#端口池
  - title: 实时流量审计
    details: 每 3 秒采集各在线机器 sing-box 连接日志和 xray（3x-ui）访问日志，列出谁通过哪个节点访问了什么，支持按机器筛选、关键词搜索与暂停排查，只在内存里、不落库；链路和节点上另显示最近 2 分钟的在线 IP 及城市、运营商，只在内存里。
    link: /OPERATIONS#界面操作
  - title: 客户端订阅与 Telegram 管理
    details: 支持 Clash/Mihomo、v2rayN、Shadowrocket、Loon、QX 订阅并附带用量信息头；提供中文 Telegram Bot、内嵌面板与异常推送。
    link: /SUBSCRIPTIONS
  - title: 单二进制与安全持久化
    details: Go 1.25 单二进制内嵌 React 19 前端，SQLite + AES-256-GCM 加密存储凭据，支持 TOTP 两步验证与安全问题＋恢复码找回。
    link: /OPERATIONS#账号
---
