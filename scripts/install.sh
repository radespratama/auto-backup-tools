#!/usr/bin/env bash
set -euo pipefail

# Installer for client-backup.
# Builds /usr/local/bin/client-backup (as $SUDO_USER when invoked via sudo),
# installs systemd unit templates, and duplicates your local .env into
# /etc/client-backup/<instance>.env with chmod 600.

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/.." && pwd)"
BIN_PATH="/usr/local/bin/client-backup"
ENV_DIR="/etc/client-backup"
SYSTEMD_DIR="/etc/systemd/system"

RUN_USER="${SUDO_USER:-$(id -un)}"
INSTANCE=""
MODE="s3"
ENV_SOURCE=""
FORCE_ENV=0
NO_ENABLE=0
BINARY_ONLY=0

usage() {
  cat <<'EOF'
Usage: sudo ./scripts/install.sh [options]

Options:
  --instance NAME       Instance name, e.g. puge or mtc-prod (writes /etc/client-backup/NAME.env)
  --env-file PATH       Source .env file to duplicate (defaults to ./.env if present)
  --force-env           Overwrite /etc/client-backup/NAME.env if it already exists
  --mode gdrive|s3      Fallback template from configs/ when no .env exists (default: s3)
  --user USER           Linux user that runs the backup service (default: $SUDO_USER)
  --no-enable           Do not automatically enable the systemd timer
  --binary-only         Only build and install the binary + systemd templates
  -h, --help            Show this help

Examples:
  # Recommended: copy configs/.env.gdrive.example (or .env.s3.example) to .env,
  # edit .env, then run one command to install, duplicate .env, check, and enable:
  sudo ./scripts/install.sh --instance puge

  # Update an existing instance after editing local .env:
  sudo ./scripts/install.sh --instance puge --force-env

  # Create a fresh instance from template without local .env:
  sudo ./scripts/install.sh --instance mtc-prod --mode s3 --no-enable
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --binary-only) BINARY_ONLY=1; shift ;;
    --no-enable) NO_ENABLE=1; shift ;;
    --force-env) FORCE_ENV=1; shift ;;
    --user) RUN_USER="$2"; shift 2 ;;
    --instance) INSTANCE="$2"; shift 2 ;;
    --env-file) ENV_SOURCE="$2"; FORCE_ENV=1; shift 2 ;;
    --mode) MODE="$2"; shift 2 ;;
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

[[ "$(id -u)" -eq 0 ]] || die "Run with sudo (e.g. sudo ./scripts/install.sh --instance puge)."

id "$RUN_USER" >/dev/null 2>&1 || die "Linux user '${RUN_USER}' does not exist."
RUN_GROUP="$(id -gn "$RUN_USER")"

find_trusted_root_go() {
  local candidate
  for candidate in /usr/local/go/bin/go /usr/bin/go /snap/bin/go; do
    [[ -x "$candidate" ]] && printf '%s' "$candidate" && return 0
  done
  if command -v go >/dev/null 2>&1; then
    command -v go
    return 0
  fi
  return 1
}

BUILD_DIR="$(mktemp -d "${TMPDIR:-/tmp}/client-backup-build.XXXXXX")"
TMP_BIN="${BUILD_DIR}/client-backup"
trap 'rm -rf "$BUILD_DIR"' EXIT

info "Building client-backup binary from ${REPO_ROOT}..."
if [[ -n "${SUDO_USER:-}" && "$SUDO_USER" != "root" ]] && id "$SUDO_USER" >/dev/null 2>&1; then
  # Build as SUDO_USER (non-root) so user-owned Go toolchains/caches never run as root.
  chown "${SUDO_USER}:$(id -gn "$SUDO_USER")" "$BUILD_DIR"
  chmod 0700 "$BUILD_DIR"
  runuser -u "$SUDO_USER" -- bash -lc '
    set -euo pipefail
    repo="$1"
    out="$2"
    go_bin=""
    for c in "$(command -v go 2>/dev/null || true)" /usr/local/go/bin/go /usr/bin/go /snap/bin/go; do
      if [[ -n "$c" && -x "$c" ]]; then go_bin="$c"; break; fi
    done
    [[ -n "$go_bin" ]] || { printf "Go not found in PATH for user %s\n" "$(id -un)" >&2; exit 1; }
    cd "$repo"
    "$go_bin" build -trimpath -o "$out" ./cmd/client-backup
  ' -- "$REPO_ROOT" "$TMP_BIN"
else
  GO_BIN="$(find_trusted_root_go || true)"
  [[ -n "$GO_BIN" ]] || die "Go not found in PATH. Install Go 1.26+ first."
  (
    cd "$REPO_ROOT"
    "$GO_BIN" build -trimpath -o "$TMP_BIN" ./cmd/client-backup
  )
fi

[[ -f "$TMP_BIN" && ! -L "$TMP_BIN" ]] || die "Invalid build output: ${TMP_BIN}"
install -m 0755 -o root -g root "$TMP_BIN" "$BIN_PATH"
ok "Binary installed at ${BIN_PATH}"

mkdir -p "$ENV_DIR"
chmod 0750 "$ENV_DIR"
chown "root:${RUN_GROUP}" "$ENV_DIR"

for unit in client-backup@.service client-backup-daemon@.service; do
  sed \
    -e "s/^User=.*/User=${RUN_USER}/" \
    -e "s/^Group=.*/Group=${RUN_GROUP}/" \
    "${REPO_ROOT}/systemd/${unit}" > "${SYSTEMD_DIR}/${unit}"
  chmod 0644 "${SYSTEMD_DIR}/${unit}"
done
install -m 0644 "${REPO_ROOT}/systemd/client-backup@.timer" "${SYSTEMD_DIR}/client-backup@.timer"
ok "systemd templates installed in ${SYSTEMD_DIR} (User=${RUN_USER}, Group=${RUN_GROUP})"

if command -v systemctl >/dev/null 2>&1 && [[ -d /run/systemd/system ]]; then
  systemctl daemon-reload
  ok "systemd daemon-reload complete"
fi

if (( BINARY_ONLY )) || [[ -z "$INSTANCE" ]]; then
  cat <<EOF

Done! Next steps:
  1. Copy a config template to .env and fill in your credentials:
       cp ${REPO_ROOT}/configs/.env.s3.example ${REPO_ROOT}/.env
       # or: cp ${REPO_ROOT}/configs/.env.gdrive.example ${REPO_ROOT}/.env
       chmod 600 ${REPO_ROOT}/.env
  2. Duplicate .env into ${ENV_DIR}/ and enable the 00:00 timer in one step:
       sudo ./scripts/install.sh --instance mtc-prod
EOF
  exit 0
fi

[[ "$INSTANCE" =~ ^[a-zA-Z0-9._-]+$ ]] || die "Instance name may only contain letters, digits, dots, dashes, or underscores."

SOURCE_FILE=""
SOURCE_DESC=""
if [[ -n "$ENV_SOURCE" ]]; then
  [[ -f "$ENV_SOURCE" ]] || die "Specified --env-file not found: ${ENV_SOURCE}"
  SOURCE_FILE="$ENV_SOURCE"
  SOURCE_DESC="env file ${ENV_SOURCE}"
elif [[ -f "${REPO_ROOT}/.env" ]]; then
  SOURCE_FILE="${REPO_ROOT}/.env"
  SOURCE_DESC="local ${REPO_ROOT}/.env"
else
  case "$MODE" in
    gdrive) SOURCE_FILE="${REPO_ROOT}/configs/.env.gdrive.example" ;;
    s3)     SOURCE_FILE="${REPO_ROOT}/configs/.env.s3.example" ;;
    *)      die "--mode must be 'gdrive' or 's3'." ;;
  esac
  [[ -f "$SOURCE_FILE" ]] || die "Template not found: ${SOURCE_FILE}"
  SOURCE_DESC="template ${SOURCE_FILE}"
fi

ENV_FILE="${ENV_DIR}/${INSTANCE}.env"
if [[ ! -f "$ENV_FILE" ]] || (( FORCE_ENV )); then
  install -m 0600 -o "$RUN_USER" -g "$RUN_GROUP" "$SOURCE_FILE" "$ENV_FILE"
  ok "Duplicated ${SOURCE_DESC} -> ${ENV_FILE} (chmod 600)"
else
  info "${ENV_FILE} already exists; keeping existing file (pass --force-env to overwrite from ${SOURCE_DESC})."
fi

if (( ! NO_ENABLE )) && command -v systemctl >/dev/null 2>&1 && [[ -d /run/systemd/system ]]; then
  if runuser -u "$RUN_USER" -- "$BIN_PATH" check -plain -env-file "$ENV_FILE"; then
    systemctl enable --now "client-backup@${INSTANCE}.timer"
    ok "Timer client-backup@${INSTANCE}.timer enabled (runs daily at 00:00 server time)."
  else
    printf '\n⚠ Complete %s first, then run:\n' "$ENV_FILE"
    printf '  sudo -u %s %s check -env-file %s\n' "$RUN_USER" "$BIN_PATH" "$ENV_FILE"
    printf '  sudo systemctl enable --now client-backup@%s.timer\n' "$INSTANCE"
  fi
fi
