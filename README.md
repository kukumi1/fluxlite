<div align="center">

# fluxlite

**轻量级多跳端口转发、sing-box 节点与探针监控面板**

Go 单二进制内嵌前端，集 Realm 多跳中转、sing-box 用户节点管理、实时流量审计、三网质量检测与公开探针页于一体。

[![Release](https://img.shields.io/github/v/release/kukumi1/fluxlite?style=flat-square&color=111827)](https://github.com/kukumi1/fluxlite/releases)
[![License](https://img.shields.io/github/license/kukumi1/fluxlite?style=flat-square&color=2563eb)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![React](https://img.shields.io/badge/React-19%20%2B%20Vite-61DAFB?style=flat-square&logo=react&logoColor=111827)](web/package.json)
[![SQLite](https://img.shields.io/badge/Database-SQLite-003B57?style=flat-square&logo=sqlite&logoColor=white)](https://kukumi1.github.io/fluxlite/ARCHITECTURE#数据模型)

[📖 使用文档](https://kukumi1.github.io/fluxlite/) · [✨ 核心特性](#-核心特性) · [🧩 能力支持](#-能力与协议支持) · [🚀 快速部署](#-快速部署) · [📚 文档导航](#-文档导航) · [📦 下载发布](https://github.com/kukumi1/fluxlite/releases)

</div>

---

## ✨ 核心特性

- **Realm 多跳端口转发**：支持 TCP / TCP+UDP 任意跳数转发、IPv6 单栈入口与 NAT 端口避让；结合面板库、`ss` 监听与 `iptables` DNAT 占用的端口池自动分配端口，从末跳往前幂等下发，支持逐跳连通性检测、末跳抓包验证与配置漂移自愈。
- **sing-box 独立用户节点与接管**：支持 **SS2022、AnyTLS、VLESS Reality、VLESS TLS、Hysteria2、TUIC、Trojan、VMess**；每个用户节点以独立系统用户 `fluxlite-sb-<id>` 与独立 systemd / OpenRC 服务隔离运行，支持周期流量额度、独立到期时间、上下行 `tc` 限速与二维码导出；支持扫描并无损接管 `/etc/sing-box/conf.d/*.json` 已有配置。
- **SSH 运维与 Komari 探针融合**：支持纯 SSH / ProxyJump 纳管与 Komari Agent 实时监控共存——同一台机器自动按地址配对合并展示，既有毫秒级实时指标，也能直接执行转发、测速与 Web 终端运维；支持一键命令同时安装 SSH 与 Agent、在线补齐 SSH、重装 Agent，以及机器到期展示、自动续费周期顺延与即将到期提醒。
- **线路质量、测速与公开探针页**：支持每 6 小时自动检测三网回程路由（NextTrace）与 IP 封锁状态并记录检测时间；支持基于 `taier` 的多机器分组测速报告与探针延迟基线异常告警；内置可绑定独立域名的公开探针状态页（适配 LuminaPlus 主题，支持三网回程路由悬浮/点击详情）。
- **实时流量审计与客户端订阅**：每 3 秒读取各在线机器全部 sing-box（含自建与接管）的 info 级连接日志，按时间倒序列出节点访问目标，支持筛选、搜索与暂停排查（不记录客户端来源 IP，不落库）；支持生成五种客户端订阅格式（带用量信息头，单节点独占一个订阅）。
- **Telegram 管理与通知告警**：提供中文 Bot 菜单与 Telegram 内嵌管理面板（共用业务逻辑与 SQLite 数据库，屏蔽终端与账户安全设置）；支持机器离线、延迟波动、配额告警、机器到期与每日汇总推送。
- **单二进制部署与安全设计**：Go 单二进制内嵌 React 前端静态资源，SQLite 持久化存储，节点凭据与配置经 `AES-256-GCM` 加密；支持 TOTP 两步验证、安全问题 + 一次性恢复码找回密码，界面支持深浅双色、立体/毛玻璃强度调节与移动端适配。

---

## 🧩 能力与协议支持

| 维度 | 支持范围 |
| --- | --- |
| **转发引擎** | Realm（TCP / TCP+UDP · 任意跳数 · IPv6 入口 · NAT 避让 · 抓包验证 · 漂移自愈） |
| **节点协议** | SS2022 (`AES-128` / `AES-256` / `ChaCha20`) · AnyTLS · VLESS (`Reality` / `TLS`) · Hysteria2 · TUIC · Trojan · VMess |
| **订阅格式** | Clash / Mihomo · Base64 (v2rayN) · Shadowrocket · Loon · Quantumult X |
| **监控与检测** | SSH / ProxyJump · Komari Agent · 公开状态页 (LuminaPlus) · NextTrace 回程路由 · `taier` 测速 |
| **系统与存储** | Debian / Ubuntu (`systemd`) · Alpine (`OpenRC`) · `amd64` / `arm64` · SQLite |

---

## 🚀 快速部署

### 1. 安装并启动面板

从 [Releases](https://github.com/kukumi1/fluxlite/releases) 下载对应架构（`amd64` / `arm64`）的二进制文件并启动：

```bash
install -m 755 fluxlited-linux-arm64 /usr/local/bin/fluxlited
export FLUXLITE_MASTER_KEY="$(/usr/local/bin/fluxlited --genkey)"
mkdir -p /var/lib/fluxlite
/usr/local/bin/fluxlited --listen 127.0.0.1:7800 --data /var/lib/fluxlite
```

- 面板默认仅监听 `127.0.0.1:7800`，生产环境建议配置 `systemd` 并使用 Caddy / Nginx 反代 HTTPS。
- 不开放公网时，可通过 SSH 隧道在本地访问：`ssh -L 7800:127.0.0.1:7800 root@PANEL_HOST`。
- 首次打开面板创建管理员账号，之后在 **机器** 页面使用一键命令纳管节点（支持同时配置 SSH 与探针 Agent），或在 **链路 / 节点** 页面创建转发与用户节点。

<details>
<summary>⚙️ 命令行参数与环境变量说明</summary>

<br />

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--listen` | `127.0.0.1:7800` | HTTP 监听地址 |
| `--data` | `/var/lib/fluxlite` | SQLite 数据库与运行数据目录 |
| `--reconcile-interval` | `5m` | 节点探测与配置漂移巡检间隔 |
| `--sample-interval` | `10s` | 节点指标与存活状态采样间隔 |
| `--traffic-interval` | `20s` | 流量计数采集间隔 |
| `--insecure-cookies` | `false` | 仅本地开发允许明文 HTTP Cookie |
| `--genkey` | — | 生成 32 字节 hex 主密钥并退出 |
| `--version` | — | 输出版本号并退出 |

主密钥需通过环境变量提供（二选一）：

```text
FLUXLITE_MASTER_KEY       # 32 字节 hex
FLUXLITE_MASTER_KEY_FILE  # 推荐，指向包含 32 字节 hex 密钥的文件
```

</details>

### 2. 从源码构建

需要 Go `1.25+` 与 Node.js `22+`：

```bash
# 构建前端资源（产物内嵌至 Go 二进制）
cd web && npm ci && npm test && npm run build && cd ..

# 测试并构建后端
go test ./... && go vet ./... && go build ./...
```

交叉编译 Linux ARM64：

```bash
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -trimpath -ldflags="-s -w -X main.version=VERSION" \
  -o fluxlited-linux-arm64 ./cmd/fluxlited
```

---

## 📚 文档导航

完整文档见 **[fluxlite 使用文档](https://kukumi1.github.io/fluxlite/)**：

- **架构与规划**：[架构说明](https://kukumi1.github.io/fluxlite/ARCHITECTURE)（[全景与模块](https://kukumi1.github.io/fluxlite/ARCHITECTURE#全景) · [生命周期与幂等](https://kukumi1.github.io/fluxlite/ARCHITECTURE#一条链路的生命周期) · [设计决策](https://kukumi1.github.io/fluxlite/ARCHITECTURE#几个决策的由来) · [数据模型](https://kukumi1.github.io/fluxlite/ARCHITECTURE#数据模型)） · [路线图与限制](https://kukumi1.github.io/fluxlite/ROADMAP)（[已知限制](https://kukumi1.github.io/fluxlite/ROADMAP#已知限制) · [后续计划](https://kukumi1.github.io/fluxlite/ROADMAP#接下来)）
- **运维与排障**：[运维手册](https://kukumi1.github.io/fluxlite/OPERATIONS)（[端口池](https://kukumi1.github.io/fluxlite/OPERATIONS#端口池) · [IPv6 入口](https://kukumi1.github.io/fluxlite/OPERATIONS#ipv6-入口) · [升级面板](https://kukumi1.github.io/fluxlite/OPERATIONS#升级面板) · [备份与恢复](https://kukumi1.github.io/fluxlite/OPERATIONS#备份与恢复) · [账号与恢复](https://kukumi1.github.io/fluxlite/OPERATIONS#账号) · [流量统计与额度](https://kukumi1.github.io/fluxlite/OPERATIONS#流量统计) · [故障排查](https://kukumi1.github.io/fluxlite/OPERATIONS#故障排查)）
- **节点、订阅与通知**：[sing-box 用户节点](https://kukumi1.github.io/fluxlite/SINGBOX)（[隔离方式](https://kukumi1.github.io/fluxlite/SINGBOX#隔离方式) · [流量额度与限速](https://kukumi1.github.io/fluxlite/SINGBOX#流量额度) · [外部节点接管](https://kukumi1.github.io/fluxlite/SINGBOX#外部节点扫描)） · [节点订阅](https://kukumi1.github.io/fluxlite/SUBSCRIPTIONS)（[创建与独占](https://kukumi1.github.io/fluxlite/SUBSCRIPTIONS#创建与独占) · [格式兼容](https://kukumi1.github.io/fluxlite/SUBSCRIPTIONS#格式兼容)） · [Telegram 管理入口](https://kukumi1.github.io/fluxlite/TELEGRAM)（[配置与绑定](https://kukumi1.github.io/fluxlite/TELEGRAM#配置与绑定) · [功能对照](https://kukumi1.github.io/fluxlite/TELEGRAM#可以做什么) · [故障排查](https://kukumi1.github.io/fluxlite/TELEGRAM#停用、换绑和故障排查)）

---

## 🛡️ 设计边界

- **运维零入侵**：纯 SSH 机器不强制常驻 Agent（即使面板离线也不影响已下发的 Realm 与 sing-box 服务）；需要实时监控与公开探针页时再按需启用 Komari Agent。
- **外部配置只读优先**：不覆盖外部 `/etc/sing-box/conf.d/*.json` 配置，仅在显式「接管」后迁移为面板独立服务；流量审计对外部 sing-box 仅将低于 `info` 的日志级别调至 `info`。
- **隐私与订阅边界**：流量审计只保存近 1000 条内存记录，不记录客户端来源 IP、不追踪链路来源、不落库；订阅仅打包面板托管节点，不接入外部订阅源。

---

## 📄 许可与免责声明

- 本项目基于 **Apache-2.0** 协议开源，详见 [LICENSE](LICENSE)。
- 本项目仅供个人学习、服务器运维与网络技术研究使用，仅限合法合规场景；使用者应自行遵守所在地法律法规并承担使用风险，作者不对任何使用后果承担责任或提供担保。
