---
layout: home

hero:
  name: fluxlite
  text: 多跳端口转发 + sing-box 节点面板
  tagline: Go 单二进制内嵌前端，集 Realm 多跳中转、sing-box 独立用户节点、实时流量审计、三网质量检测与 Komari 探针公开页于一体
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
  - title: SSH 运维与探针融合
    details: 纯 SSH 即可完成全部下发运维；按需安装 Komari Agent 获取实时监控与公开状态页，同机自动按地址合并展示，支持到期提醒与自动续费顺延。
    link: /OPERATIONS#探针机器、回程检测与到期顺延
  - title: 三网回程、测速与实时审计
    details: 每 6 小时自动检测 IP 封锁与三网回程路由（NextTrace），支持 taier 多机测速；每 3 秒采集 sing-box 连接日志汇总访问目标，不记录源 IP。
    link: /OPERATIONS#界面操作
  - title: 客户端订阅与 Telegram 管理
    details: 支持 Clash/Mihomo、v2rayN、Shadowrocket、Loon、QX 订阅并附带用量信息头；提供中文 Telegram Bot、内嵌面板与异常/到期推送。
    link: /SUBSCRIPTIONS
  - title: 单二进制与安全持久化
    details: Go 1.25 单二进制内嵌 React 19 前端，SQLite + AES-256-GCM 加密存储凭据，支持 TOTP 两步验证与安全问题＋恢复码找回。
    link: /OPERATIONS#账号
---
