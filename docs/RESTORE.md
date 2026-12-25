# Database Restore Guide (Disaster Recovery)

A backup only counts after you have tested restoring it. This guide covers restoring archives produced by `client-backup` onto a fresh PostgreSQL or MySQL server.

## 1. Download the archive and verify SHA-256

Download the target file from Google Drive or Cloudflare R2 (for example, via `aws s3 cp --endpoint-url ...`), then compare its SHA-256 hash against the checksum recorded in your Discord report or file metadata:

```bash
sha256sum 2026-12-25-001.sql.gz
```

If the backup was encrypted with `BACKUP_AGE_RECIPIENT`, the filename ends with `.age` (such as `2026-12-25-001.sql.gz.age` or `2026-12-25-001.dump.age`). Decrypt it using the offline private key `backup.key` and the [`age`](https://github.com/FiloSottile/age) CLI:

```bash
# Verify the checksum of the encrypted file first
sha256sum 2026-12-25-001.sql.gz.age

# Decrypt and pipe directly into PostgreSQL
age -d -i backup.key 2026-12-25-001.sql.gz.age | gunzip | psql -h 127.0.0.1 -U postgres -d target_db -v ON_ERROR_STOP=1

# Or for PostgreSQL custom format (.dump.age)
age -d -i backup.key 2026-12-25-001.dump.age > 2026-12-25-001.dump
pg_restore -h 127.0.0.1 -U postgres -d target_db --no-owner --no-acl -j 4 2026-12-25-001.dump

# Or for MySQL / MariaDB
age -d -i backup.key 2026-12-25-001.sql.gz.age | gunzip | mysql -h 127.0.0.1 -u root -p target_db
```

## 2. Restore PostgreSQL

All PostgreSQL dumps from `client-backup` include `--no-owner --no-acl` so they import cleanly onto another PostgreSQL server even when usernames or roles differ.

### A. `plain_gzip` format (`.sql.gz`, default)

Create an empty destination database first, then restore:

```bash
createdb -h 127.0.0.1 -U postgres target_db
gunzip -c 2026-12-25-001.sql.gz | psql -h 127.0.0.1 -U postgres -d target_db -v ON_ERROR_STOP=1
```

### B. `custom` format (`.dump`)

Use `pg_restore` (pass `-j 4` for parallel restore on larger databases):

```bash
createdb -h 127.0.0.1 -U postgres target_db
pg_restore -h 127.0.0.1 -U postgres -d target_db --no-owner --no-acl -j 4 2026-12-25-001.dump
```

To restore a single table from a `.dump` archive:

```bash
pg_restore -h 127.0.0.1 -U postgres -d target_db --no-owner --no-acl -t public.users 2026-12-25-001.dump
```

To convert a `.dump` archive into plain SQL without connecting to a database:

```bash
pg_restore 2026-12-25-001.dump > backup.sql
```

### Cross-version PostgreSQL compatibility

- **Upgrades (older to newer)**: Restoring from PostgreSQL 15 into 16 or 17 works with both formats.
- **Downgrades (newer to older)**: Not guaranteed in either format. If you ever have to downgrade, `plain_gzip` (`.sql.gz`) is much easier to fix because you can `gunzip` the file and edit unsupported `SET ...` statements or DDL syntax before piping it into `psql`.
- For `.dump` files, make sure the `pg_restore` version on the machine running the restore is at least as new as the `pg_dump` version that created the file.

## 3. Restore MySQL / MariaDB

MySQL backups are always `.sql.gz` files created with `--single-transaction --quick --routines --triggers --hex-blob`.

Create the target database if it does not exist yet:

```bash
mysql -h 127.0.0.1 -u root -p -e "CREATE DATABASE IF NOT EXISTS target_db CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;"
```

Stream the compressed archive straight into `mysql`:

```bash
gunzip -c 2026-12-25-001.sql.gz | mysql -h 127.0.0.1 -u root -p target_db
```

## 4. Test your restores regularly

At least once a month, pull a recent archive and restore it into a staging database or disposable local container to confirm the file is intact and you know how long recovery takes.
