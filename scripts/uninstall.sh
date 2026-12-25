#!/usr/bin/env bash
set -euo pipefail

# Uninstaller for client-backup.
# Stops and disables systemd timers/services, and removes installed binaries,
# unit templates, and (unless --keep-env is set) /etc/client-backup files.

BIN_PATH="/usr/local/bin/client-backup"
ENV_DIR="/etc/client-backup"
SYSTEMD_DIR="/etc/systemd/system"
RUN_DIR="/run/client-backup"

INSTANCE=""
REMOVE_ALL=0
KEEP_ENV=0

usage() {
  cat <<'EOF'
Usage: sudo ./scripts/uninstall.sh [options]

Options:
  --instance NAME   Stop, disable, and remove a single instance (keeps binary & other instances)
  --all             Stop and disable all client-backup units, remove binary, systemd templates, and /etc/client-backup
  --keep-env        Keep .env files under /etc/client-backup/
  -h, --help        Show this help

Examples:
  sudo ./scripts/uninstall.sh --instance puge
  sudo ./scripts/uninstall.sh --all
  sudo ./scripts/uninstall.sh --all --keep-env
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --instance) INSTANCE="$2"; shift 2 ;;
    --all) REMOVE_ALL=1; shift ;;
    --keep-env) KEEP_ENV=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *)
      printf 'Unknown option: %s\n\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

die() { printf '✖ %s\n' "$*" >&2; exit 1; }
info() { printf '➜ %s\n' "$*"; }
ok() { printf '✔ %s\n' "$*"; }

[[ "$(id -u)" -eq 0 ]] || die "Run with sudo (e.g. sudo ./scripts/uninstall.sh --all)."

if [[ -z "$INSTANCE" && "$REMOVE_ALL" -eq 0 ]]; then
  usage >&2
  exit 2
fi

has_systemd() {
  command -v systemctl >/dev/null 2>&1 && [[ -d /run/systemd/system ]]
}

stop_instance() {
  local name="$1"
  if has_systemd; then
    systemctl disable --now "client-backup@${name}.timer" 2>/dev/null || true
    systemctl stop "client-backup@${name}.service" 2>/dev/null || true
    systemctl disable --now "client-backup-daemon@${name}.service" 2>/dev/null || true
  fi
  if (( ! KEEP_ENV )) && [[ -f "${ENV_DIR}/${name}.env" ]]; then
    rm -f "${ENV_DIR}/${name}.env"
    ok "Removed ${ENV_DIR}/${name}.env"
  fi
  ok "Stopped and disabled instance '${name}'"
}

if [[ -n "$INSTANCE" ]]; then
  [[ "$INSTANCE" =~ ^[a-zA-Z0-9._-]+$ ]] || die "Invalid instance name: ${INSTANCE}"
  stop_instance "$INSTANCE"
  if has_systemd; then
    systemctl daemon-reload
    systemctl reset-failed 2>/dev/null || true
  fi
  exit 0
fi

# --all: stop every active/enabled instance discovered in systemd or /etc/client-backup
if has_systemd; then
  info "Stopping all client-backup systemd timers and services..."
  mapfile -t units < <(
    systemctl list-unit-files 'client-backup*' --no-legend --no-pager 2>/dev/null | awk '{print $1}'
    systemctl list-units --all 'client-backup*' --no-legend --no-pager 2>/dev/null | awk '{print $1}'
  )
  for u in "${units[@]}"; do
    [[ -n "$u" && "$u" != *"@."* ]] || continue
    systemctl disable --now "$u" 2>/dev/null || true
  done
fi

if [[ -d "$ENV_DIR" ]]; then
  for f in "${ENV_DIR}"/*.env; do
    [[ -e "$f" ]] || continue
    name="$(basename "$f" .env)"
    stop_instance "$name"
  done
fi

rm -f \
  "${SYSTEMD_DIR}/client-backup@.service" \
  "${SYSTEMD_DIR}/client-backup@.timer" \
  "${SYSTEMD_DIR}/client-backup-daemon@.service"
ok "Removed systemd templates from ${SYSTEMD_DIR}"

if has_systemd; then
  systemctl daemon-reload
  systemctl reset-failed 2>/dev/null || true
  ok "systemd daemon-reload complete"
fi

if [[ -f "$BIN_PATH" ]]; then
  rm -f "$BIN_PATH"
  ok "Removed ${BIN_PATH}"
fi

if [[ -d "$RUN_DIR" ]]; then
  rm -rf "$RUN_DIR"
  ok "Removed ${RUN_DIR}"
fi

if (( ! KEEP_ENV )) && [[ -d "$ENV_DIR" ]]; then
  rm -rf "$ENV_DIR"
  ok "Removed ${ENV_DIR}"
elif [[ -d "$ENV_DIR" ]]; then
  info "Kept ${ENV_DIR} (--keep-env)"
fi

ok "client-backup fully uninstalled."
