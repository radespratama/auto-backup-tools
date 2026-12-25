# Architecture

This document covers the package layout, the six-stage backup pipeline, security boundaries, and how to add new sources (such as Silo/object storage) or storage destinations later.

## Backup lifecycle

Every backup execution (`client-backup run` or a scheduled tick in `client-backup daemon`) runs six stages in order inside [internal/backup/runner.go](../internal/backup/runner.go):

1. **Preflight**: Acquires a non-blocking cross-process `flock` in a private `0700` lock directory, removes orphaned temp directories left behind by any earlier hard crash, and creates a fresh `0700` temp workspace (`client-backup-*`) that is cleaned up via `defer` even on error.
2. **Dump**: Calls `source.Source.Dump()`.
   - For `postgres` (`plain_gzip`) and `mysql`, `pg_dump` or `mysqldump` stdout streams straight through `compress/gzip`, optional `age` encryption, and `crypto/sha256` in a single pass without writing raw SQL to disk.
   - For `postgres` (`custom`), `pg_dump --format=custom` writes directly to a `0600` file (or streams through stdout into `age` when encryption is enabled) and computes its SHA-256 hash.
   - If the database tool emits 0 bytes of raw output, the run fails immediately instead of uploading an empty archive.
3. **Stateless sequence numbering**: Calls `storage.Destination.List()` with today's date prefix (`YYYY-MM-DD-`), finds the highest existing sequence number, and increments it by 1.
4. **Upload with retries**: Uploads the artifact through `storage.Destination.Upload()` and verifies the remote file size against the local dump size.
   - `gdrive` uses Google Drive v3 resumable chunked uploads.
   - `s3` uses AWS SDK v2 `transfermanager.UploadObject` for automatic multipart uploads.
   - Transient network failures retry up to `BACKUP_UPLOAD_RETRIES` times with exponential backoff (`baseDelay * 2^(attempt-1)`).
5. **Retention**: When `BACKUP_RETENTION_DAYS > 0`, the runner lists managed files matching `YYYY-MM-DD-sequence` and removes those older than the cutoff while always protecting the newly uploaded file and at least `BACKUP_RETENTION_MIN_KEEP` newest backups. Unrelated files in the same folder or bucket are ignored. If retention fails, the backup still counts as a success and Discord gets an amber warning embed.
6. **Notification**: Sends a Discord embed with host context, file size, duration, SHA-256 hash, and (on failure) scrubbed error details.

## Directory layout

```text
cmd/client-backup/          CLI entrypoint
internal/
  config/                   .env parser, mode-specific validation, secret redaction, atomic 0600 writer
  source/                   Source interface + PostgreSQL and MySQL implementations + optional age streaming
  storage/                  Destination interface + sequence/retention logic + Google Drive and S3 backends
  backup/                   Main runner coordinating locks, dump, upload, retention, and alerts
  scheduler/                robfig/cron/v3 wrapper with overlap protection (SkipIfStillRunning)
  notify/                   Discord webhook client (TCP4-first dialer, 429 backoff, alert cooldown)
  tui/                      Bubble Tea interactive views for dashboard, run, check, auth, and test-notify
  cli/                      Subcommands: tui, run, daemon, check, auth, keygen, test-notify
configs/                    .env.gdrive.example and .env.s3.example configuration templates
systemd/                    Hardened oneshot + 00:00 timer units and daemon unit
scripts/                    install.sh and uninstall.sh scripts for /usr/local/bin and /etc/client-backup
```

## Adding a new backup source (for example, Silo or object storage)

Version 1 focuses on databases, but [internal/backup/runner.go](../internal/backup/runner.go) does not depend on PostgreSQL or MySQL directly. It only talks to the `source.Source` interface in [internal/source/source.go](../internal/source/source.go):

```go
type Source interface {
    Name() string
    Engine() string
    Extension() string
    Check(ctx context.Context) error
    Dump(ctx context.Context, outPath string) (DumpResult, error)
}
```

When you are ready to back up a Silo bucket or a local uploads directory:

1. Create a new file, such as `internal/source/silo.go`.
2. Implement `Source`:
   - `Engine()` returns `"silo"`.
   - `Extension()` returns `".tar.gz"` (or `".tar.gz.age"` when `BACKUP_AGE_RECIPIENT` is set).
   - `Check(ctx)` verifies access to the source bucket or directory.
   - `Dump(ctx, outPath)` reads objects from the source, archives them to `outPath`, and returns the final size and SHA-256 digest.
3. Add the config fields in `internal/config/config.go` and register the driver in `source.NewFromConfig()`.

Everything else (daily `YYYY-MM-DD-sequence` naming, upload retries, retention, scheduling, and Discord notifications) works without changes.

## Adding a new storage destination

The `storage.Destination` interface in [internal/storage/storage.go](../internal/storage/storage.go) defines six methods: `Mode`, `TargetSummary`, `Check`, `List`, `Upload`, and `Delete`. To add another target like SFTP or WebDAV, add its mode in `internal/config/config.go`, implement `Destination` under `internal/storage/`, and wire it up in `storage.NewFromConfig()`.

## Security design

- **No database passwords in `ps aux`**: Both `DB_PASSWORD` and any password embedded inside `DB_URL` are moved into `PGPASSWORD` or `MYSQL_PWD`, and the URI passed to `pg_dump` and `psql` is stripped of credentials. Database child processes receive a minimal allowlisted environment so Google Drive, R2, and Discord secrets are never inherited.
- **Optional client-side encryption (`age`)**: When `BACKUP_AGE_RECIPIENT` contains an `age1...` public key, backup streams are encrypted in memory before hitting disk (`0600`) or leaving the VPS. The private key stays offline on your own machine.
- **Secret scrubbing**: Configured secret values and URI credentials (`://user:pass@`) are replaced with `[REDACTED]` before anything is written to logs or sent in a Discord failure embed.
- **Private locking and safe cleanup**: `flock` files live in a user-owned `0700` directory (`/run/client-backup` under systemd) opened with `O_NOFOLLOW` and verified with `fstat`, avoiding shared `/tmp` DoS risks and `PrivateTmp=true` lock bypasses. Temporary dump directories use `0700` permissions, files use `0600`, TUI cancellations wait for cleanup before exiting, and stale directories from hard crashes are swept during preflight.
- **Locked-down `.env` handling**: The `systemd` units pass `-env-file /etc/client-backup/%i.env` instead of `EnvironmentFile=` and set `UMask=0077`, keeping secrets inside Go process memory rather than `/proc/<pid>/environ`. The `auth gdrive` wizard saves tokens atomically and enforces `chmod 0600` even on existing `.env` files.
- **Multi-client isolation**: When multiple client VPSes upload to centralized storage, use Cloudflare R2 with one bucket and one bucket-scoped API token per client (plus one Discord webhook per client), rather than sharing a single Google Drive OAuth token across clients.
