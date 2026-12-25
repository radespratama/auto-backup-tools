# client-backup

A Go CLI tool that backs up PostgreSQL and MySQL/MariaDB databases from each client VPS to a single centralized storage target: Google Drive or Cloudflare R2 / S3.

Backups run daily at 00:00 server time using the `YYYY-MM-DD-sequence` naming format (for example, `2026-12-25-001.sql.gz`). After each run, the tool posts a summary to a Discord webhook with the filename, size, duration, SHA-256 hash, and a status GIF.

## Why no Redis?

Daily backups run once a day (plus the occasional manual run). Adding Redis would only use extra RAM and introduce another service that can fail. Upload retries happen directly in Go with exponential backoff, and the `YYYY-MM-DD-sequence` counter is calculated by listing existing files in the remote folder or bucket. Even if you reinstall a server from scratch, sequence numbers stay accurate without any local database.

## Features

- **Database support**: PostgreSQL (`pg_dump` in `plain_gzip` `.sql.gz` or `custom` `.dump` format) and MySQL/MariaDB (`mysqldump` / `mariadb-dump` with `--single-transaction` so InnoDB tables stay unlocked).
- **Mode-based storage config**: Set `BACKUP_STORAGE_MODE=gdrive` or `BACKUP_STORAGE_MODE=s3` in `.env`. Only the keys for the active mode are loaded and validated.
- **Two run modes in one binary**: `client-backup run` for one-shot runs under a `systemd` timer or `cron` (0 MB idle RAM), and `client-backup daemon` with a built-in cron scheduler for Docker or Podman.
- **Optional client-side encryption**: Supports asymmetric `age` encryption (`BACKUP_AGE_RECIPIENT=age1...`). Each client VPS only holds the public key to encrypt the backup stream before upload, while you keep the private key offline on your own machine.
- **Automatic retention**: Optionally removes backups older than N days (`BACKUP_RETENTION_DAYS`) while keeping at least `BACKUP_RETENTION_MIN_KEEP` recent files (default `3`) so clock skew cannot wipe out your archive. On Google Drive, expired files move to Trash by default and stay recoverable for 30 days.
- **Discord alerts**: Green embeds on success, amber if the upload succeeded but retention cleanup hit an error, and red on failure with the failing stage and scrubbed error output.

## Prerequisites on the client server

- Go 1.26+ (only needed to compile; you can copy the built binary to any Linux VPS with the same CPU architecture).
- `pg_dump` and `psql` (`postgresql-client`) for PostgreSQL, or `mysqldump`/`mariadb-dump` and `mysql`/`mariadb` (`mariadb-client` / `mysql-client`) for MySQL.

## Quick start

1. Build the binary:

```bash
go build -trimpath -o bin/client-backup ./cmd/client-backup
```

2. Copy a template from `configs/` to `.env` for your storage mode:

```bash
# Cloudflare R2 / S3 (recommended for per-client VPS setups)
cp configs/.env.s3.example .env

# Or Google Drive (OAuth 2.0)
cp configs/.env.gdrive.example .env

chmod 600 .env
```

3. Fill in your database credentials, storage settings, and `DISCORD_WEBHOOK_URL` in `.env`.
   - For Google Drive, follow [docs/SETUP_GDRIVE.md](docs/SETUP_GDRIVE.md), then fetch a refresh token with `./bin/client-backup auth gdrive -manual`.
   - For Cloudflare R2, follow [docs/SETUP_R2.md](docs/SETUP_R2.md) to isolate each client in its own bucket with a scoped token.

4. Verify your configuration, remote access, and Discord embed layout:

```bash
./bin/client-backup check
./bin/client-backup test-notify -failure
```

5. Run your first backup manually:

```bash
./bin/client-backup run
```

## CLI commands

| Command | Description |
|---|---|
| `client-backup [tui] [-env-file PATH]` | Open the interactive TUI dashboard (default when run with no arguments in a terminal). |
| `client-backup run [-env-file PATH] [-plain]` | Run one backup cycle with live progress in a terminal (automatically plain text in systemd/cron). |
| `client-backup daemon [-env-file PATH] [-run-on-start]` | Run the built-in cron scheduler using `BACKUP_SCHEDULE` (default `0 0 * * *`). |
| `client-backup check [-env-file PATH] [-plain]` | Validate `.env`, cron expression, live database connection (`SELECT 1`), and storage access. |
| `client-backup auth gdrive [-env-file PATH] [-scope drive\|drive.file] [-manual] [-plain]` | Interactive PKCE wizard to fetch `GDRIVE_REFRESH_TOKEN` (open browser `[o]`, copy URL `[c]`, show/hide token `[v]`, or save directly to `.env` with `chmod 600` via `[s]`). |
| `client-backup keygen [-out PATH]` | Generate an `age` X25519 keypair (put the public key in the client VPS `.env`, keep the private key offline). |
| `client-backup test-notify [-env-file PATH] [-failure] [-plain]` | Send a sample success embed (and a simulated failure embed with `-failure`) to Discord. |
| `client-backup version` | Print the binary version. |

In an interactive terminal (TTY), `run`, `check`, `auth gdrive`, and `test-notify` automatically launch the TUI. Pass `-plain` if you prefer plain text output. Under `systemd`, `cron`, or Docker (non-TTY), output automatically switches to plain logs without ANSI escape codes.

When `-env-file` is omitted, the tool looks for `.env` in the current working directory and lets existing OS environment variables override it. When `-env-file` is passed explicitly, values in that file take precedence.

## Deployment options on a client VPS

### 1. Systemd timer (recommended, 0 MB idle RAM)

Fill in `.env` in the repo root first (from `configs/.env.s3.example` or `configs/.env.gdrive.example`), then run one command:

```bash
sudo ./scripts/install.sh --instance mtc-prod
```

The installer builds `/usr/local/bin/client-backup`, installs the systemd templates in `/etc/systemd/system/`, duplicates your local `.env` into `/etc/client-backup/mtc-prod.env` with `chmod 600`, runs `client-backup check`, and enables the daily 00:00 timer. If you update your local `.env` later and want to re-sync it, pass `--force-env`.

Check the next scheduled run and inspect logs:

```bash
systemctl list-timers 'client-backup*'
journalctl -u client-backup@mtc-prod.service -n 100 --no-pager
```

Trigger a manual backup at any time outside the 00:00 schedule:

```bash
sudo systemctl start client-backup@mtc-prod.service
```

To back up another project on the same VPS, prepare its env file and pass `--env-file`:

```bash
sudo ./scripts/install.sh --instance client-b --env-file /path/to/client-b.env
```

To remove a single instance or uninstall everything cleanly:

```bash
sudo ./scripts/uninstall.sh --instance mtc-prod
# Or remove the binary, systemd templates, and /etc/client-backup:
sudo ./scripts/uninstall.sh --all
```

### 2. Docker / Podman (daemon mode)

If the client project already runs on Docker or Podman and you want backups in a container:

```bash
cp configs/.env.s3.example .env
# Edit .env
docker compose up -d --build
```

The image bundles `postgresql17-client`, `mariadb-client`, and `tzdata`.

## Configuration reference

Every variable is documented with comments in [configs/.env.s3.example](configs/.env.s3.example) and [configs/.env.gdrive.example](configs/.env.gdrive.example). Here is the summary by section.

### General

| Variable | Default | Description |
|---|---|---|
| `BACKUP_APP_NAME` | DB name | Project name shown in logs and Discord titles. |
| `BACKUP_ENVIRONMENT` | `production` | Environment label (`production`, `staging`, etc.). |
| `BACKUP_STORAGE_MODE` | *(required)* | `gdrive` or `s3`. |
| `BACKUP_SCHEDULE` | `0 0 * * *` | 5-field cron expression used by `daemon` mode. |
| `BACKUP_TIMEZONE` | *(server local)* | Optional timezone override, e.g. `Asia/Jakarta`. |
| `BACKUP_FILENAME_PREFIX` | *(empty)* | Optional prefix before `YYYY-MM-DD-sequence`. |
| `BACKUP_SEQ_DIGITS` | `3` | Zero-padded sequence width (`3` produces `001`, `002`, etc.). |
| `BACKUP_RETENTION_DAYS` | `0` | Delete backups older than N days (`0` keeps all backups). |
| `BACKUP_RETENTION_MIN_KEEP` | `3` | Minimum number of recent backups protected during retention cleanup. |
| `BACKUP_AGE_RECIPIENT` | *(empty)* | `age1...` public key for client-side encryption before upload (created via `client-backup keygen`). |
| `BACKUP_LOCK_DIR` | *(auto private)* | Private `0700` directory for `flock` files (automatically uses `/run/client-backup` under systemd). |
| `BACKUP_TIMEOUT` | `30m` | Maximum duration for one backup run. |
| `BACKUP_UPLOAD_RETRIES` | `3` | Number of upload attempts before failing. |

### Database

| Variable | Default | Description |
|---|---|---|
| `DB_DRIVER` | *(required)* | `postgres` or `mysql`. |
| `DB_URL` | *(empty)* | PostgreSQL only. Connection URI alternative to host/port/user/password/name. |
| `DB_HOST` | `127.0.0.1` | Database host. |
| `DB_PORT` | `5432` / `3306` | Database port for the chosen driver. |
| `DB_NAME` | *(required)* | Database name. |
| `DB_USER` | *(required)* | Database username. |
| `DB_PASSWORD` | *(empty)* | Password (passed via `PGPASSWORD` / `MYSQL_PWD`, never in CLI arguments). |
| `DB_SSL_MODE` | *(empty)* | Database TLS mode when connecting over a network. |
| `PG_DUMP_FORMAT` | `plain_gzip` | PostgreSQL only: `plain_gzip` (`.sql.gz`) or `custom` (`.dump`). |

### Google Drive mode (loaded only when `BACKUP_STORAGE_MODE=gdrive`)

| Variable | Default | Description |
|---|---|---|
| `GDRIVE_CLIENT_ID` | *(required)* | OAuth Client ID from Google Cloud Console. |
| `GDRIVE_CLIENT_SECRET` | *(required)* | OAuth Client Secret. |
| `GDRIVE_REFRESH_TOKEN` | *(required)* | Generated via `client-backup auth gdrive`. |
| `GDRIVE_FOLDER_ID` | *(required)* | Target folder ID in Google Drive. |
| `GDRIVE_SCOPE` | `drive` | `drive` (existing manually created folders) or `drive.file` (least-privilege scope for app-created files). |
| `GDRIVE_DELETE_PERMANENTLY` | `false` | `false` moves expired files to Trash; `true` deletes them permanently. |

### S3 mode (loaded only when `BACKUP_STORAGE_MODE=s3`)

| Variable | Default | Description |
|---|---|---|
| `S3_ENDPOINT` | *(empty)* | Custom S3 endpoint (required for Cloudflare R2, MinIO, Silo). |
| `S3_REGION` | `auto` | Storage region (`auto` for Cloudflare R2). |
| `S3_BUCKET` | *(required)* | Target bucket name. |
| `S3_ACCESS_KEY_ID` | *(required)* | Access Key ID. |
| `S3_SECRET_ACCESS_KEY` | *(required)* | Secret Access Key. |
| `S3_PREFIX` | *(empty)* | Optional subfolder prefix inside the bucket. |
| `S3_FORCE_PATH_STYLE` | `true` | `true` for R2, MinIO, and S3-compatible gateways. |
| `S3_ALLOW_INSECURE_HTTP` | `false` | Remote endpoints require `https://` unless set to `true` (`127.0.0.1` and `localhost` still allow `http://`). |

### Discord

| Variable | Default | Description |
|---|---|---|
| `DISCORD_WEBHOOK_URL` | *(empty)* | Discord webhook URL. Leave empty to disable notifications. |
| `DISCORD_NOTIFY_SUCCESS` | `true` | Send embeds on successful runs too (`false` sends failure alerts only). |
| `DISCORD_ALERT_COOLDOWN` | `2m` | Deduplication window for identical failure alerts. |
| `DISCORD_SUCCESS_GIF` | Default Giphy | Custom success GIF URL, or `off` to disable. |
| `DISCORD_FAILURE_GIF` | Default Giphy | Custom failure GIF URL, or `off` to disable. |

## Further reading

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): Data flow, package layout, security design, and how to add new sources (including Silo/object storage).
- [docs/SETUP_GDRIVE.md](docs/SETUP_GDRIVE.md): Google Cloud OAuth 2.0 setup and how to avoid the 7-day refresh token expiration.
- [docs/SETUP_R2.md](docs/SETUP_R2.md): Cloudflare R2 setup with one isolated bucket per client.
- [docs/RESTORE.md](docs/RESTORE.md): Step-by-step PostgreSQL and MySQL disaster recovery, including decrypting `.age` archives.
