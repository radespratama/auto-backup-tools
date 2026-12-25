# Cloudflare R2 Setup Guide (`s3` Mode)

Cloudflare R2 is the safest option when you deploy `client-backup` across multiple client VPSes and want every backup centralized under one account. A single R2 account supports multiple buckets at no extra cost, and each API token can be locked down to a single client's bucket.

## Why one bucket per client works better

- Client A's VPS only holds an API token for `backup-client-a`. If Client A's server is compromised or accessed by someone else, they cannot read or delete `backup-client-b`.
- You can still inspect every client's backups from one Cloudflare dashboard.
- The free tier includes 10 GB/month of storage and zero egress fees when you download archives to restore.

## 1. Create a bucket in Cloudflare R2

1. Sign in to the [Cloudflare Dashboard](https://dash.cloudflare.com/) and open **R2 Object Storage**.
2. Copy your **Account ID** (shown in the R2 sidebar or in the dashboard URL). Your S3 endpoint is:
   ```text
   https://<ACCOUNT_ID>.r2.cloudflarestorage.com
   ```
3. Click **Create bucket** and give it a unique name per client, such as `backup-mtc-prod`. Leave public access disabled (private by default).

## 2. Create a bucket-scoped API token

1. On the R2 page, click **Manage R2 API Tokens -> Create API token**.
2. Name the token, for example `backup-mtc-prod-writer`.
3. Under **Permissions**, select **Object Read & Write** (needed to list daily sequence numbers, upload backups, verify uploaded size, and delete expired files).
4. Under **Specify bucket(s)**, select **Apply to specific buckets only** and check only `backup-mtc-prod`.
5. Set **TTL** to **Forever** (or match your own rotation schedule).
6. Click **Create API Token** and save the **Access Key ID** and **Secret Access Key**.

## 3. Configure `.env`

Copy the template to `.env` in the repo root (when you run `sudo ./scripts/install.sh --instance mtc-prod`, the installer duplicates `.env` into `/etc/client-backup/mtc-prod.env` automatically):

```bash
cp configs/.env.s3.example .env
chmod 600 .env
```

Fill in the S3 section:

```env
BACKUP_STORAGE_MODE=s3
S3_ENDPOINT=https://<ACCOUNT_ID>.r2.cloudflarestorage.com
S3_REGION=auto
S3_BUCKET=backup-mtc-prod
S3_ACCESS_KEY_ID=<access-key-id>
S3_SECRET_ACCESS_KEY=<secret-access-key>
S3_PREFIX=postgres
S3_FORCE_PATH_STYLE=true
```

## 4. Verify the setup

```bash
client-backup check -env-file /etc/client-backup/mtc-prod.env
```

Once `storage` shows `[OK] s3 reachable -> s3://backup-mtc-prod/postgres`, test a backup with `client-backup run`.

## Using other S3-compatible providers (MinIO, Silo, Backblaze B2, AWS S3)

`s3` mode works with any S3-compatible provider without code changes:

- **MinIO / Silo / NEO Object Storage**: Set `S3_ENDPOINT` to your gateway URL (for example, `https://nos.wjv-1.neo.id`), set `S3_REGION` per provider docs (such as `us-east-1`), and keep `S3_FORCE_PATH_STYLE=true`.
- **Backblaze B2**: Set `S3_ENDPOINT=https://s3.<region>.backblazeb2.com` and `S3_REGION=<region>`.
- **AWS S3**: Leave `S3_ENDPOINT` empty, set `S3_REGION` (for example, `ap-southeast-1`), and set `S3_FORCE_PATH_STYLE=false`.

## Security and retention tips

- **Separate Discord webhooks**: If multiple client VPSes post to the same Discord channel, create one webhook per client. That way, a compromised VPS cannot spoof another client's alerts or delete the shared webhook.
- **Client-side encryption**: Run `client-backup keygen` on your laptop, store the private key offline, and set `BACKUP_AGE_RECIPIENT=age1...` in each VPS `.env` so archives are encrypted before they leave the server.
- **Retention**: Either set `BACKUP_RETENTION_DAYS=30` (with `BACKUP_RETENTION_MIN_KEEP=3` as a guard against clock skew) so `client-backup` prunes old files and reports the count in Discord, or configure **Object Lifecycle Rules** directly in R2 and set `BACKUP_RETENTION_DAYS=0`.
