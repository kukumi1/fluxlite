#!/usr/bin/env sh
# fluxlite 一键安装 / 升级 / 卸载脚本 (Linux amd64 / arm64, systemd & OpenRC)
set -eu

REPO="kukumi1/fluxlite"
BIN_PATH="/usr/local/bin/fluxlited"
CONF_DIR="/etc/fluxlite"
KEY_FILE="${CONF_DIR}/master.key"
ENV_FILE="${CONF_DIR}/fluxlite.env"
DEFAULT_DATA_DIR="/var/lib/fluxlite"
DEFAULT_LISTEN="127.0.0.1:7800"

ACTION="install"
TARGET_VERSION="latest"
ARG_LISTEN=""
ARG_PORT=""
ARG_PUBLIC=0
ARG_DOMAIN=""
ARG_DATA_DIR=""
ARG_INSECURE=0
ARG_PURGE=0

info()  { printf '\033[1;32m[INFO]\033[0m %s\n' "$*"; }
warn()  { printf '\033[1;33m[WARN]\033[0m %s\n' "$*" >&2; }
error() { printf '\033[1;31m[ERROR]\033[0m %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
用法:
  curl -fsSL https://raw.githubusercontent.com/kukumi1/fluxlite/main/install.sh | sudo sh
  curl -fsSL https://raw.githubusercontent.com/kukumi1/fluxlite/main/install.sh | sudo sh -s -- [选项]

动作:
  install / upgrade       安装或无损升级至最新版本（默认）
  --status / status       查看当前运行状态与配置摘要
  --uninstall / uninstall 停止并卸载服务与二进制（默认保留密钥与数据库）

选项:
  --domain <域名>         自动安装/配置 Caddy 为域名开启 HTTPS 反代（推荐）
  --listen <地址:端口>    指定监听地址（首次默认 127.0.0.1:7800；升级默认保留原配置）
  --port <端口>           指定监听端口（默认仅本机，配合 --public 开放全网卡）
  --public                监听 0.0.0.0:<端口> 以允许外部直接访问该端口
  --insecure-cookies      允许明文 HTTP 会话 Cookie（仅在未配 HTTPS 且用 http://IP:端口 直连时启用）
  --data <目录>           指定 SQLite 数据目录（默认 /var/lib/fluxlite）
  --version <vX.Y.Z>      安装指定版本（默认 latest）
  --purge                 配合 --uninstall 使用，同时删除密钥、数据库与 Caddy 站点配置
  -h, --help              显示此帮助
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    install|upgrade) ACTION="install" ;;
    uninstall|--uninstall) ACTION="uninstall" ;;
    status|--status) ACTION="status" ;;
    --domain)
      [ $# -ge 2 ] || error "--domain 需要提供域名参数"
      ARG_DOMAIN="$2"; shift ;;
    --domain=*) ARG_DOMAIN="${1#*=}" ;;
    --listen)
      [ $# -ge 2 ] || error "--listen 需要提供监听地址（如 127.0.0.1:7800）"
      ARG_LISTEN="$2"; shift ;;
    --listen=*) ARG_LISTEN="${1#*=}" ;;
    --port)
      [ $# -ge 2 ] || error "--port 需要提供端口号"
      ARG_PORT="$2"; shift ;;
    --port=*) ARG_PORT="${1#*=}" ;;
    --public) ARG_PUBLIC=1 ;;
    --insecure-cookies) ARG_INSECURE=1 ;;
    --data)
      [ $# -ge 2 ] || error "--data 需要提供目录路径"
      ARG_DATA_DIR="$2"; shift ;;
    --data=*) ARG_DATA_DIR="${1#*=}" ;;
    --version)
      [ $# -ge 2 ] || error "--version 需要提供版本号（如 v0.32.0）"
      TARGET_VERSION="$2"; shift ;;
    --version=*) TARGET_VERSION="${1#*=}" ;;
    --purge) ARG_PURGE=1 ;;
    -h|--help) usage; exit 0 ;;
    *) error "未知参数: $1（使用 --help 查看支持的参数）" ;;
  esac
  shift
done

require_root() {
  if [ "$(id -u)" -ne 0 ]; then
    error "请使用 root 权限执行（例如在命令中的 sh / bash 前加上 sudo）"
  fi
}

detect_init() {
  if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    echo "systemd"
  elif command -v rc-service >/dev/null 2>&1 && [ -d /etc/init.d ]; then
    echo "openrc"
  else
    error "未检测到受支持的服务管理器（需要 systemd 或 Alpine OpenRC）"
  fi
}

detect_arch() {
  [ "$(uname -s)" = "Linux" ] || error "此脚本仅支持 Linux 系统"
  case "$(uname -m)" in
    x86_64|amd64) echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *) error "不支持的 CPU 架构: $(uname -m)（目前仅支持 amd64 / arm64）" ;;
  esac
}

fetch_file() {
  url="$1"
  out="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 --connect-timeout 15 -o "$out" "$url"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$out" "$url"
  else
    error "系统缺少 curl 或 wget，请先安装其中之一"
  fi
}

verify_sha256() {
  dir="$1"
  asset="$2"
  sums="$3"
  expected="$(awk -v f="$asset" '$2 == f || $2 == ("*" f) { print $1; exit }' "$sums")"
  [ -n "$expected" ] || error "未能在 checksums.txt 中找到 ${asset} 的校验值"
  if command -v sha256sum >/dev/null 2>&1; then
    actual="$(sha256sum "${dir}/${asset}" | awk '{print $1}')"
  elif command -v shasum >/dev/null 2>&1; then
    actual="$(shasum -a 256 "${dir}/${asset}" | awk '{print $1}')"
  else
    error "系统缺少 sha256sum 或 shasum，无法校验二进制完整性"
  fi
  [ "$actual" = "$expected" ] || error "SHA-256 校验失败（期望 ${expected}，实际 ${actual}）"
}

show_status() {
  if [ -x "$BIN_PATH" ]; then
    info "已安装版本: $("$BIN_PATH" --version 2>/dev/null || echo unknown)"
  else
    warn "尚未安装 ${BIN_PATH}"
  fi
  [ -f "$ENV_FILE" ] && info "运行配置文件: ${ENV_FILE}"
  [ -f "$KEY_FILE" ] && info "主密钥文件:   ${KEY_FILE}"
  if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    systemctl status fluxlite --no-pager || true
  elif command -v rc-service >/dev/null 2>&1; then
    rc-service fluxlite status || true
  fi
}

do_uninstall() {
  require_root
  info "正在停止并移除 fluxlite 服务…"
  if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    systemctl disable --now fluxlite >/dev/null 2>&1 || true
    rm -f /etc/systemd/system/fluxlite.service
    systemctl daemon-reload >/dev/null 2>&1 || true
  elif command -v rc-service >/dev/null 2>&1; then
    rc-service fluxlite stop >/dev/null 2>&1 || true
    rc-update del fluxlite default >/dev/null 2>&1 || true
    rm -f /etc/init.d/fluxlite
  fi
  rm -f "$BIN_PATH"

  if [ "$ARG_PURGE" -eq 1 ]; then
    DATA_TO_PURGE="$DEFAULT_DATA_DIR"
    if [ -f "$ENV_FILE" ]; then
      # shellcheck disable=SC1090
      . "$ENV_FILE" || true
      DATA_TO_PURGE="${FLUXLITE_DATA_DIR:-$DEFAULT_DATA_DIR}"
    fi
    rm -rf "$CONF_DIR" "$DATA_TO_PURGE" /etc/caddy/conf.d/fluxlite.caddy
    if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet caddy 2>/dev/null; then
      systemctl reload caddy >/dev/null 2>&1 || true
    fi
    info "已彻底卸载 fluxlite 并清除主密钥与本地数据目录。"
  else
    info "已卸载 fluxlite 服务与二进制文件。"
    warn "为防止误删凭据，已保留密钥与数据目录：${CONF_DIR} 与 ${DEFAULT_DATA_DIR}"
    warn "如需连同密钥与数据库彻底清除，可附加 --purge 重新执行卸载。"
  fi
}

install_caddy_if_needed() {
  if command -v caddy >/dev/null 2>&1; then
    return 0
  fi
  info "正在自动安装 Caddy 用于申请并续期 HTTPS 证书…"
  if command -v apt-get >/dev/null 2>&1; then
    DEBIAN_FRONTEND=noninteractive apt-get update -y
    DEBIAN_FRONTEND=noninteractive apt-get install -y caddy
  elif command -v dnf >/dev/null 2>&1; then
    dnf install -y caddy
  elif command -v yum >/dev/null 2>&1; then
    yum install -y caddy
  elif command -v apk >/dev/null 2>&1; then
    apk add --no-cache caddy
  elif command -v pacman >/dev/null 2>&1; then
    pacman -Sy --noconfirm caddy
  else
    error "无法自动安装 Caddy，请先手动安装 Caddy 后重试，或去掉 --domain 参数自行配置反向代理"
  fi
}

configure_caddy() {
  domain="$1"
  upstream_port="$2"
  init_sys="$3"
  case "$domain" in
    *[!A-Za-z0-9.-]*|-*|'') error "无效的域名格式: ${domain}" ;;
  esac

  install_caddy_if_needed
  mkdir -p /etc/caddy/conf.d
  cat > /etc/caddy/conf.d/fluxlite.caddy <<EOF
${domain} {
    encode zstd gzip
    reverse_proxy 127.0.0.1:${upstream_port}
}
EOF

  if [ ! -f /etc/caddy/Caddyfile ]; then
    printf 'import /etc/caddy/conf.d/*.caddy\n' > /etc/caddy/Caddyfile
  elif ! grep -Fq '/etc/caddy/conf.d/*.caddy' /etc/caddy/Caddyfile; then
    printf '\nimport /etc/caddy/conf.d/*.caddy\n' >> /etc/caddy/Caddyfile
  fi

  caddy validate --config /etc/caddy/Caddyfile >/dev/null
  if [ "$init_sys" = "systemd" ]; then
    systemctl enable caddy >/dev/null 2>&1 || true
    systemctl reload-or-restart caddy
  else
    rc-update add caddy default >/dev/null 2>&1 || true
    rc-service caddy restart
  fi
  info "已配置 Caddy 自动 HTTPS 反代：https://${domain} -> 127.0.0.1:${upstream_port}"
}

write_systemd_unit() {
  cat > /etc/systemd/system/fluxlite.service <<'EOF'
[Unit]
Description=fluxlite multi-hop relay & sing-box control plane
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
EnvironmentFile=/etc/fluxlite/fluxlite.env
ExecStart=/bin/sh -c 'exec /usr/local/bin/fluxlited --listen "${FLUXLITE_LISTEN}" --data "${FLUXLITE_DATA_DIR}" ${FLUXLITE_EXTRA_ARGS:-}'
Restart=on-failure
RestartSec=3s
LimitNOFILE=65535
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable fluxlite >/dev/null 2>&1 || true
  systemctl restart fluxlite
}

write_openrc_unit() {
  cat > /etc/init.d/fluxlite <<'EOF'
#!/sbin/openrc-run
name="fluxlite"
description="fluxlite multi-hop relay & sing-box control plane"
command="/bin/sh"
pidfile="/run/fluxlite.pid"
command_background="yes"
output_log="/var/log/fluxlite.log"
error_log="/var/log/fluxlite.log"

depend() {
    need net
    after firewall
}

start_pre() {
    [ -f /etc/fluxlite/fluxlite.env ] || return 1
    set -a
    . /etc/fluxlite/fluxlite.env
    set +a
    export FLUXLITE_MASTER_KEY_FILE FLUXLITE_PUBLIC_URL
    command_args="-c 'exec /usr/local/bin/fluxlited --listen \"${FLUXLITE_LISTEN}\" --data \"${FLUXLITE_DATA_DIR}\" ${FLUXLITE_EXTRA_ARGS:-}'"
}
EOF
  chmod 755 /etc/init.d/fluxlite
  rc-update add fluxlite default >/dev/null 2>&1 || true
  rc-service fluxlite restart
}

do_install() {
  require_root
  INIT_SYS="$(detect_init)"
  ARCH="$(detect_arch)"
  ASSET="fluxlited-linux-${ARCH}"

  if [ "$TARGET_VERSION" = "latest" ]; then
    BASE_URL="https://github.com/${REPO}/releases/latest/download"
  else
    case "$TARGET_VERSION" in
      v*) TAG="$TARGET_VERSION" ;;
      *)  TAG="v${TARGET_VERSION}" ;;
    esac
    BASE_URL="https://github.com/${REPO}/releases/download/${TAG}"
  fi

  # 优先保留升级前已存在的运行参数
  FLUXLITE_LISTEN="$DEFAULT_LISTEN"
  FLUXLITE_DATA_DIR="$DEFAULT_DATA_DIR"
  FLUXLITE_PUBLIC_URL=""
  FLUXLITE_EXTRA_ARGS=""
  IS_UPGRADE=0
  if [ -x "$BIN_PATH" ]; then
    IS_UPGRADE=1
  fi
  if [ -f "$ENV_FILE" ]; then
    # shellcheck disable=SC1090
    . "$ENV_FILE" || true
  fi

  if [ -n "$ARG_DATA_DIR" ]; then
    FLUXLITE_DATA_DIR="$ARG_DATA_DIR"
  fi

  if [ -n "$ARG_LISTEN" ]; then
    FLUXLITE_LISTEN="$ARG_LISTEN"
  elif [ -n "$ARG_PORT" ]; then
    case "$ARG_PORT" in
      *[!0-9]*|'') error "无效端口号: ${ARG_PORT}" ;;
    esac
    if [ "$ARG_PUBLIC" -eq 1 ] && [ -z "$ARG_DOMAIN" ]; then
      FLUXLITE_LISTEN="0.0.0.0:${ARG_PORT}"
    else
      FLUXLITE_LISTEN="127.0.0.1:${ARG_PORT}"
    fi
  elif [ "$ARG_PUBLIC" -eq 1 ] && [ -z "$ARG_DOMAIN" ]; then
    CUR_PORT="${FLUXLITE_LISTEN##*:}"
    FLUXLITE_LISTEN="0.0.0.0:${CUR_PORT:-7800}"
  elif [ -n "$ARG_DOMAIN" ]; then
    CUR_PORT="${FLUXLITE_LISTEN##*:}"
    FLUXLITE_LISTEN="127.0.0.1:${CUR_PORT:-7800}"
  fi

  if [ -n "$ARG_DOMAIN" ]; then
    FLUXLITE_PUBLIC_URL="https://${ARG_DOMAIN}"
  fi
  if [ "$ARG_INSECURE" -eq 1 ]; then
    case " ${FLUXLITE_EXTRA_ARGS} " in
      *" --insecure-cookies "*) ;;
      *) FLUXLITE_EXTRA_ARGS="$(printf '%s --insecure-cookies' "$FLUXLITE_EXTRA_ARGS" | sed 's/^ *//')" ;;
    esac
  fi

  TMP_DIR="$(mktemp -d)"
  trap 'rm -rf "$TMP_DIR"' EXIT INT TERM

  info "正在下载 ${ASSET} (${TARGET_VERSION}) 并校验 SHA-256…"
  fetch_file "${BASE_URL}/${ASSET}" "${TMP_DIR}/${ASSET}"
  fetch_file "${BASE_URL}/checksums.txt" "${TMP_DIR}/checksums.txt"
  verify_sha256 "$TMP_DIR" "$ASSET" "${TMP_DIR}/checksums.txt"

  chmod 755 "${TMP_DIR}/${ASSET}"
  NEW_VER="$("${TMP_DIR}/${ASSET}" --version)"
  info "校验通过：${NEW_VER}"

  mkdir -p "$CONF_DIR" "$FLUXLITE_DATA_DIR" /usr/local/bin
  chmod 700 "$CONF_DIR" "$FLUXLITE_DATA_DIR"

  # 升级前自动为已有 SQLite 数据库留一份当日快速备份
  if [ -f "${FLUXLITE_DATA_DIR}/fluxlite.db" ]; then
    BAK_PATH="${FLUXLITE_DATA_DIR}/fluxlite.db.bak-$(date +%Y%m%d)"
    if [ ! -f "$BAK_PATH" ]; then
      cp -p "${FLUXLITE_DATA_DIR}/fluxlite.db" "$BAK_PATH" 2>/dev/null || true
    fi
  fi

  install -m 755 "${TMP_DIR}/${ASSET}" "${BIN_PATH}.new"
  mv -f "${BIN_PATH}.new" "$BIN_PATH"

  NEW_KEY_CREATED=0
  if [ ! -s "$KEY_FILE" ]; then
    (
      umask 077
      "$BIN_PATH" --genkey > "${KEY_FILE}.tmp"
      mv -f "${KEY_FILE}.tmp" "$KEY_FILE"
    )
    NEW_KEY_CREATED=1
  else
    chmod 600 "$KEY_FILE" 2>/dev/null || true
  fi

  (
    umask 077
    cat > "$ENV_FILE" <<EOF
FLUXLITE_MASTER_KEY_FILE=${KEY_FILE}
FLUXLITE_LISTEN=${FLUXLITE_LISTEN}
FLUXLITE_DATA_DIR=${FLUXLITE_DATA_DIR}
FLUXLITE_PUBLIC_URL=${FLUXLITE_PUBLIC_URL}
FLUXLITE_EXTRA_ARGS=${FLUXLITE_EXTRA_ARGS}
EOF
  )

  info "正在配置并启动 ${INIT_SYS} 守护服务…"
  if [ "$INIT_SYS" = "systemd" ]; then
    write_systemd_unit
  else
    write_openrc_unit
  fi

  LISTEN_PORT="${FLUXLITE_LISTEN##*:}"
  READY=0
  i=0
  while [ "$i" -lt 20 ]; do
    if fetch_file "http://127.0.0.1:${LISTEN_PORT}/api/setup/status" "${TMP_DIR}/health.json" 2>/dev/null; then
      READY=1
      break
    fi
    i=$((i + 1))
    sleep 0.5 2>/dev/null || sleep 1
  done
  [ "$READY" -eq 1 ] || warn "服务已启动，但本地端口 ${LISTEN_PORT} 尚未响应，请通过日志排查。"

  if [ -n "$ARG_DOMAIN" ]; then
    configure_caddy "$ARG_DOMAIN" "$LISTEN_PORT" "$INIT_SYS"
  fi

  printf '\n\033[1;32m============================================================\033[0m\n'
  if [ "$IS_UPGRADE" -eq 1 ]; then
    printf '\033[1;32m  fluxlite 升级完成 (%s)\033[0m\n' "$NEW_VER"
  else
    printf '\033[1;32m  fluxlite 安装完成 (%s)\033[0m\n' "$NEW_VER"
  fi
  printf '\033[1;32m============================================================\033[0m\n'
  printf '  监听地址 : %s\n' "$FLUXLITE_LISTEN"
  printf '  数据目录 : %s\n' "$FLUXLITE_DATA_DIR"
  printf '  配置文件 : %s\n' "$ENV_FILE"
  printf '  主密钥   : %s\n' "$KEY_FILE"
  if [ -n "$ARG_DOMAIN" ]; then
    printf '  面板地址 : https://%s\n' "$ARG_DOMAIN"
  elif [ "${FLUXLITE_LISTEN#127.0.0.1:}" != "$FLUXLITE_LISTEN" ]; then
    printf '  访问方式 : 请将 Nginx / Caddy 反代至 http://%s\n' "$FLUXLITE_LISTEN"
    printf '             或本地执行 SSH 隧道: ssh -L %s:%s root@服务器IP\n' "$LISTEN_PORT" "$FLUXLITE_LISTEN"
  else
    printf '  访问端口 : %s（生产环境强烈建议配合 HTTPS 反向代理使用）\n' "$FLUXLITE_LISTEN"
  fi
  if [ "$NEW_KEY_CREATED" -eq 1 ]; then
    printf '\n  \033[1;33m[重要] 首次安装已生成主密钥 %s，请务必离线另存备份！\033[0m\n' "$KEY_FILE"
  fi
  printf '  日常升级 : 重新执行同一条一键安装命令即可无损升级\n'
  printf '============================================================\n'
}

case "$ACTION" in
  install)   do_install ;;
  status)    show_status ;;
  uninstall) do_uninstall ;;
esac
