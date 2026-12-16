<div align="center">

# fluxlite

**轻量级多跳端口转发与 sing-box 节点管理面板**

Go 单二进制内嵌前端，专注 SSH 纳管（可选轻量 Agent 实时监控）的 Realm 多跳中转、sing-box 用户节点管理、客户端订阅与实时流量审计。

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
- **SSH 纳管，Agent 可选**：支持直连与 ProxyJump 跳板纳管，一键注册命令自动完成 SSH 公钥授权、Realm 转发内核与辅助工具配置，面板后台每 10 秒通过 SSH 连接池采集机器在线状态、CPU、内存、磁盘与网速，并提供浏览器 Web 终端。需要秒级数据的机器可在机器页一键装上 fluxlite agent：它主动与面板保持长连接，每 3 秒推送资源读数，并代替 SSH 完成连接审计的日志读取和链路延迟探测，在链路入口机上列出谁在连，跟随面板版本自动升级；agent 只读不写配置，不参与转发，停掉或卸载都不影响 Realm 与 sing-box。
- **实时流量审计与客户端订阅**：每 3 秒读取各在线机器全部 sing-box（含自建与接管）的 info 级连接日志和 xray（如 3x-ui）的访问日志，按时间倒序列出谁（用户名、来源 IP 及城市运营商）通过哪个节点访问了什么，xray 路由拦下的标「已拦截」，支持筛选、搜索与暂停排查（只在内存里，不落库）；链路页、节点页和流量审计页的「在线 IP」栏显示最近 2 分钟内连过来的客户端 IP（审计页按 IP 汇总成一张表，写明各自在用哪些节点、经哪条链路），附 ip2region 离线库查出的城市与运营商：直连节点（面板建的、机器上另装的、x-ui 的都算）的 IP 来自它的 sing-box 或 xray 日志，走中转的从链路入口机的 agent 读 TCP 连接，再按落地端口挂回对应节点；支持生成五种客户端订阅格式（带用量信息头，支持原地增删订阅包含的节点）。
- **Telegram 管理与通知告警**：提供中文 Bot 菜单与 Telegram 内嵌管理面板（共用业务逻辑与 SQLite 数据库，屏蔽终端与账户安全设置）；支持机器离线、链路失效、流量配额、sing-box 节点到期与每日汇总推送。
- **单二进制部署与安全设计**：Go 单二进制内嵌 React 前端静态资源，SQLite 持久化存储，节点凭据与配置经 `AES-256-GCM` 加密；支持 TOTP 两步验证、安全问题 + 一次性恢复码找回密码，界面支持深浅双色、立体/毛玻璃强度调节与移动端适配。

---

## 🧩 能力与协议支持

| 维度 | 支持范围 |
| --- | --- |
| **转发引擎** | Realm（TCP / TCP+UDP · 任意跳数 · IPv6 入口 · NAT 避让 · 抓包验证 · 漂移自愈） |
| **节点协议** | SS2022 (`AES-128` / `AES-256` / `ChaCha20`) · AnyTLS · VLESS (`Reality` / `TLS`) · Hysteria2 · TUIC · Trojan · VMess |
| **订阅格式** | Clash / Mihomo · Base64 (v2rayN) · Shadowrocket · Loon · Quantumult X |
| **运维与采集** | SSH / ProxyJump 纳管 · 10s 资源采样（可选 agent 3s 实时推送）· 3s 连接审计 · Web 终端 |
| **系统与存储** | Debian / Ubuntu (`systemd`) · Alpine (`OpenRC`) · `amd64` / `arm64` · SQLite |

---

## 🚀 快速部署

面板控制端仅负责 Web 界面、SQLite 存储与纯 Go SSH 远程编排，**不在面板本机改动防火墙或内核**，因此既可一键安装为系统服务，也可以零特权运行在普通 Docker 容器中。

### 方式一：单行脚本一键部署（Linux `amd64` / `arm64`）

自动识别系统架构（`systemd` / Alpine `OpenRC`）、下载最新 Release 并校验 `SHA-256`、生成 `/etc/fluxlite/master.key` 主密钥并启动开机自启服务：

```bash
# 默认监听本机 127.0.0.1:7800（适合已有 Nginx / Caddy 反代，或通过 SSH 隧道访问）
curl -fsSL https://raw.githubusercontent.com/kukumi1/fluxlite/main/install.sh | sudo sh

# 或：传入已解析到本机的域名，自动安装/配置 Caddy 并开启 HTTPS 证书
curl -fsSL https://raw.githubusercontent.com/kukumi1/fluxlite/main/install.sh | sudo sh -s -- --domain panel.example.com
```

- **一键无损升级**：重新执行上面同一条安装命令即可自动备份当日数据库、保留原配置与密钥并升级重启。
- **状态与卸载**：查看状态附加 `--status`；卸载服务附加 `--uninstall`（默认保留密钥与数据库，连同数据彻底清除附加 `--uninstall --purge`）。
- **首次登录**：浏览器打开面板创建管理员账号，并**务必离线备份 `/etc/fluxlite/master.key`**。

### 方式二：Docker / Docker Compose 一键部署（零特权容器）

无需 `--privileged`、`NET_ADMIN` 或 `host` 网络模式，首次启动会自动生成并持久化主密钥：

```bash
# 单行 Docker 启动（默认绑定本机 127.0.0.1:7800，主密钥自动保存在挂载卷内）
docker run -d --name fluxlite --restart unless-stopped \
  -p 127.0.0.1:7800:7800 \
  -v "$(pwd)/fluxlite-config:/etc/fluxlite" \
  -v "$(pwd)/fluxlite-data:/var/lib/fluxlite" \
  ghcr.io/kukumi1/fluxlite:latest
```

或使用 [`docker-compose.yml`](docker-compose.yml) 一键启动：

```bash
curl -fsSLO https://raw.githubusercontent.com/kukumi1/fluxlite/main/docker-compose.yml
docker compose up -d
```

- 不配 HTTPS 反代时，可在本地通过 SSH 隧道安全打开：`ssh -L 7800:127.0.0.1:7800 root@PANEL_HOST`，随后访问 `http://127.0.0.1:7800`。
- 若仅在内网通过明文 `http://IP:7800` 直连测试，可将端口映射改为 `7800:7800` 并添加环境变量 `-e FLUXLITE_INSECURE_COOKIES=true`（公网生产环境请务必配置 HTTPS 反代）。

<details>
<summary>📦 手动二进制安装与命令行参数说明</summary>

<br />

从 [Releases](https://github.com/kukumi1/fluxlite/releases) 下载对应架构（`amd64` / `arm64`）的静态二进制文件并启动：

```bash
install -m 755 fluxlited-linux-arm64 /usr/local/bin/fluxlited
export FLUXLITE_MASTER_KEY="$(/usr/local/bin/fluxlited --genkey)"
mkdir -p /var/lib/fluxlite
/usr/local/bin/fluxlited --listen 127.0.0.1:7800 --data /var/lib/fluxlite
```

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--listen` | `127.0.0.1:7800` | HTTP 监听地址 |
| `--data` | `/var/lib/fluxlite` | SQLite 数据库与运行数据目录 |
| `--reconcile-interval` | `5m` | 节点探测与配置漂移巡检间隔 |
| `--sample-interval` | `10s` | 节点指标与存活状态采样间隔 |
| `--traffic-interval` | `20s` | 流量计数采集间隔 |
| `--insecure-cookies` | `false` | 仅本地或内网测试允许明文 HTTP Cookie |
| `--genkey` | — | 生成 32 字节 hex 主密钥并退出 |
| `--version` | — | 输出版本号并退出 |

主密钥需通过环境变量提供（二选一，使用一键脚本或官方 Docker 镜像时会自动生成并持久化）：

```text
FLUXLITE_MASTER_KEY       # 32 字节 hex
FLUXLITE_MASTER_KEY_FILE  # 推荐，指向包含 32 字节 hex 密钥的文件
```

</details>

### 方式三：从源码构建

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

- **转发不依赖面板与 agent**：管理全部经 SSH 完成，agent 只是可选的监控与审计读取组件；面板离线、agent 停止或卸载，都不影响已下发的 Realm 与 sing-box 服务正常运行。
- **外部配置只读优先**：不覆盖外部 `/etc/sing-box/conf.d/*.json` 配置，仅在显式「接管」后迁移为面板独立服务；流量审计对外部 sing-box 仅将低于 `info` 的日志级别调至 `info`。
- **隐私与订阅边界**：流量审计只保存近 1000 条内存记录（含用户名和来源 IP），不落库；在线 IP 只在面板内存里保留最近 2 分钟，不落库，归属地在面板服务器本地查询，不向外发送任何地址；订阅仅打包面板托管节点，不接入外部订阅源。

---

## 📄 许可与免责声明

- 本项目基于 **Apache-2.0** 协议开源，详见 [LICENSE](LICENSE)。
- 本项目仅供个人学习、服务器运维与网络技术研究使用，仅限合法合规场景；使用者应自行遵守所在地法律法规并承担使用风险，作者不对任何使用后果承担责任或提供担保。
