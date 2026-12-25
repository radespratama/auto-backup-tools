#!/usr/bin/env bash
set -euo pipefail

# Installer untuk client-backup.
# Membangun binary /usr/local/bin/client-backup, memasang template systemd timer/service,
# dan menyiapkan direktori /etc/client-backup untuk file .env per proyek.

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/.." && pwd)"
BIN_PATH="/usr/local/bin/client-backup"
ENV_DIR="/etc/client-backup"
SYSTEMD_DIR="/etc/systemd/system"

RUN_USER="${SUDO_USER:-$(id -un)}"
INSTANCE=""
MODE="s3"
NO_ENABLE=0
BINARY_ONLY=0

usage() {
  cat <<'EOF'
Usage: sudo ./scripts/install.sh [options]

Opsi:
  --binary-only         Hanya build & pasang binary + template systemd
  --user USER           User Linux untuk menjalankan service backup (default: $SUDO_USER)
  --instance NAME       Nama instance, mis. mtc-prod (membuat /etc/client-backup/NAME.env jika belum ada)
  --mode gdrive|s3      Template env awal saat membuat instance baru (default: s3)
  --no-enable           Jangan langsung enable systemd timer
  -h, --help            Tampilkan bantuan ini

Contoh:
  sudo ./scripts/install.sh --binary-only
  sudo ./scripts/install.sh --instance mtc-prod --mode s3 --no-enable
  sudo ./scripts/install.sh --instance client-a --mode gdrive --no-enable
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --binary-only) BINARY_ONLY=1; shift ;;
    --no-enable) NO_ENABLE=1; shift ;;
    --user) RUN_USER="$2"; shift 2 ;;
    --instance) INSTANCE="$2"; shift 2 ;;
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

[[ "$(id -u)" -eq 0 ]] || die "Jalankan dengan sudo (mis. sudo ./scripts/install.sh)."

id "$RUN_USER" >/dev/null 2>&1 || die "Linux user '${RUN_USER}' tidak ditemukan."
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

info "Membangun binary client-backup dari ${REPO_ROOT}..."
if [[ -n "${SUDO_USER:-}" && "$SUDO_USER" != "root" ]] && id "$SUDO_USER" >/dev/null 2>&1; then
  # Build sebagai SUDO_USER (non-root) agar toolchain/cache milik user tidak pernah dieksekusi sebagai root.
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
    [[ -n "$go_bin" ]] || { printf "Go tidak ditemukan di PATH user %s\n" "$(id -un)" >&2; exit 1; }
    cd "$repo"
    "$go_bin" build -trimpath -o "$out" ./cmd/client-backup
  ' -- "$REPO_ROOT" "$TMP_BIN"
else
  GO_BIN="$(find_trusted_root_go || true)"
  [[ -n "$GO_BIN" ]] || die "Go tidak ditemukan di PATH. Install Go terlebih dahulu."
  (
    cd "$REPO_ROOT"
    "$GO_BIN" build -trimpath -o "$TMP_BIN" ./cmd/client-backup
  )
fi

[[ -f "$TMP_BIN" && ! -L "$TMP_BIN" ]] || die "Output build tidak valid: ${TMP_BIN}"
install -m 0755 -o root -g root "$TMP_BIN" "$BIN_PATH"
ok "Binary terpasang di ${BIN_PATH}"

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
ok "Template systemd terpasang di ${SYSTEMD_DIR} (User=${RUN_USER}, Group=${RUN_GROUP})"

if command -v systemctl >/dev/null 2>&1 && [[ -d /run/systemd/system ]]; then
  systemctl daemon-reload
  ok "systemd daemon-reload selesai"
fi

if (( BINARY_ONLY )) || [[ -z "$INSTANCE" ]]; then
  cat <<EOF

Selesai! Langkah selanjutnya:
  1. Salin template env:
       sudo cp ${REPO_ROOT}/configs/s3-r2.env.example ${ENV_DIR}/mtc-prod.env
     (atau configs/gdrive.env.example untuk mode Google Drive)
  2. Edit kredensial dan kunci izin file:
       sudo chmod 600 ${ENV_DIR}/mtc-prod.env
       sudo chown ${RUN_USER}:${RUN_GROUP} ${ENV_DIR}/mtc-prod.env
  3. (Disarankan) Aktifkan enkripsi client-side age:
       client-backup keygen  # jalankan di laptop kamu, taruh public key ke BACKUP_AGE_RECIPIENT
  4. Validasi & tes notifikasi:
       sudo -u ${RUN_USER} ${BIN_PATH} check -env-file ${ENV_DIR}/mtc-prod.env
       sudo -u ${RUN_USER} ${BIN_PATH} test-notify -env-file ${ENV_DIR}/mtc-prod.env
  5. Aktifkan jadwal 00:00 tiap hari:
       sudo systemctl enable --now client-backup@mtc-prod.timer
EOF
  exit 0
fi

[[ "$INSTANCE" =~ ^[a-zA-Z0-9._-]+$ ]] || die "Nama instance hanya boleh huruf, angka, titik, dash, atau underscore."
case "$MODE" in
  gdrive) TEMPLATE="${REPO_ROOT}/configs/gdrive.env.example" ;;
  s3)     TEMPLATE="${REPO_ROOT}/configs/s3-r2.env.example" ;;
  *)      die "--mode harus 'gdrive' atau 's3'." ;;
esac

ENV_FILE="${ENV_DIR}/${INSTANCE}.env"
if [[ ! -f "$ENV_FILE" ]]; then
  install -m 0600 -o "$RUN_USER" -g "$RUN_GROUP" "$TEMPLATE" "$ENV_FILE"
  ok "File env dibuat di ${ENV_FILE} (chmod 600). Silakan isi kredensial DB & storage."
else
  info "File env sudah ada di ${ENV_FILE}; tidak ditimpa."
fi

if (( ! NO_ENABLE )) && command -v systemctl >/dev/null 2>&1 && [[ -d /run/systemd/system ]]; then
  if runuser -u "$RUN_USER" -- "$BIN_PATH" check -plain -env-file "$ENV_FILE"; then
    systemctl enable --now "client-backup@${INSTANCE}.timer"
    ok "Timer client-backup@${INSTANCE}.timer aktif (jalan tiap 00:00 waktu server)."
  else
    printf '\n⚠ Lengkapi %s terlebih dahulu, lalu jalankan:\n' "$ENV_FILE"
    printf '  sudo -u %s %s check -env-file %s\n' "$RUN_USER" "$BIN_PATH" "$ENV_FILE"
    printf '  sudo systemctl enable --now client-backup@%s.timer\n' "$INSTANCE"
  fi
fi
