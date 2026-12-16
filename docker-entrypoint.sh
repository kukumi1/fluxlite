#!/bin/sh
set -eu

BIN="/usr/local/bin/fluxlited"

case "${1:-}" in
  --version|-version|--genkey|-genkey|--help|-h)
    exec "$BIN" "$@"
    ;;
esac

has_listen=0
has_data=0
has_insecure=0
data_dir="${FLUXLITE_DATA_DIR:-/var/lib/fluxlite}"
prev=""
for arg in "$@"; do
  if [ "$prev" = "--data" ] || [ "$prev" = "-data" ]; then
    data_dir="$arg"
  fi
  prev=""
  case "$arg" in
    --listen|-listen|--listen=*|-listen=*) has_listen=1 ;;
    --data|-data) has_data=1; prev="$arg" ;;
    --data=*|-data=*) has_data=1; data_dir="${arg#*=}" ;;
    --insecure-cookies|-insecure-cookies|--insecure-cookies=*|-insecure-cookies=*) has_insecure=1 ;;
  esac
done

mkdir -p "$data_dir"
chmod 700 "$data_dir" 2>/dev/null || true

is_mountpoint() {
  target="$1"
  [ -r /proc/self/mountinfo ] || return 1
  awk -v mp="$target" '$5 == mp { found=1 } END { exit !found }' /proc/self/mountinfo
}

if [ -z "${FLUXLITE_MASTER_KEY:-}" ]; then
  if [ -z "${FLUXLITE_MASTER_KEY_FILE:-}" ]; then
    if [ -f /etc/fluxlite/master.key ] || is_mountpoint /etc/fluxlite; then
      FLUXLITE_MASTER_KEY_FILE="/etc/fluxlite/master.key"
    else
      FLUXLITE_MASTER_KEY_FILE="${data_dir%/}/master.key"
    fi
    export FLUXLITE_MASTER_KEY_FILE
  fi

  if [ ! -s "$FLUXLITE_MASTER_KEY_FILE" ]; then
    key_dir="$(dirname "$FLUXLITE_MASTER_KEY_FILE")"
    mkdir -p "$key_dir"
    chmod 700 "$key_dir" 2>/dev/null || true
    tmp_key="${FLUXLITE_MASTER_KEY_FILE}.tmp.$$"
    (
      umask 077
      "$BIN" --genkey > "$tmp_key"
      mv "$tmp_key" "$FLUXLITE_MASTER_KEY_FILE"
    )
    echo "fluxlite: generated new master key at $FLUXLITE_MASTER_KEY_FILE (please keep an offline backup!)"
  fi
fi

if [ "$has_data" -eq 0 ]; then
  set -- --data "$data_dir" "$@"
fi
if [ "$has_listen" -eq 0 ]; then
  set -- --listen "${FLUXLITE_LISTEN:-0.0.0.0:7800}" "$@"
fi
if [ "$has_insecure" -eq 0 ]; then
  case "${FLUXLITE_INSECURE_COOKIES:-}" in
    1|true|TRUE|yes|YES|on|ON) set -- --insecure-cookies "$@" ;;
  esac
fi

exec "$BIN" "$@"
