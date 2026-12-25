# Google Drive Setup Guide (OAuth 2.0)

This guide walks through setting up credentials for `BACKUP_STORAGE_MODE=gdrive`.

> **Security note for multi-client VPS setups:**
> With the default `GDRIVE_SCOPE=drive`, a Google Drive OAuth refresh token can read and delete every file in the Google account used to sign in. `GDRIVE_FOLDER_ID` is only a client-side filter. Do not use your personal Gmail account, and do not share OAuth tokens from one Google account across untrusted client VPSes.
>
> If you stick with Google Drive, turn on client-side encryption (`client-backup keygen` -> set `BACKUP_AGE_RECIPIENT`) so database dumps stay unreadable without your offline private key. For strict isolation between client servers, use [Cloudflare R2](SETUP_R2.md) with one bucket and one API token per client. Keep your target Google Drive folder set to **Restricted** (not "Anyone with the link").

## 1. Create the backup folder in Google Drive

1. Sign in to Google Drive with a dedicated backup Google account.
2. Create a root folder (for example, `Client-Backups`), then create a subfolder for the project (for example, `mtc-prod`).
3. Open that subfolder and copy the last segment of the URL from the address bar:
   ```text
   https://drive.google.com/drive/folders/1AbCdEfGhIjKlMnOpQrStUvWxYz
   ```
   Here, `1AbCdEfGhIjKlMnOpQrStUvWxYz` is your `GDRIVE_FOLDER_ID`.

## 2. Create an OAuth client in Google Cloud Console

1. Open [Google Cloud Console](https://console.cloud.google.com/) and create a new project (for example, `client-backup-tools`).
2. Go to **APIs & Services -> Library**, search for **Google Drive API**, and click **Enable**.
3. Go to **Google Auth Platform -> Branding / OAuth consent screen**:
   - Choose **External** (or **Internal** if you use Google Workspace).
   - Enter an app name and your email, then save.
4. **Required step so the token does not expire every 7 days:**
   - Under **Audience / OAuth consent screen**, change the publishing status from **Testing** to **In Production** (click **Publish App**).
   - While an app stays in *Testing* mode, Google revokes every `refresh_token` after 7 days and day-8 backups fail with `invalid_grant`.
   - Because this app is only for your own use, you do not need to submit it for public Google verification. During login, click **Advanced -> Go to ... (unsafe)** once.
5. Go to **Clients / Credentials -> Create Credentials -> OAuth client ID**:
   - Application type: **Desktop app** (or **Web application** with Authorized Redirect URI `http://127.0.0.1:8085/callback`).
   - Save the **Client ID** and **Client Secret**.

## 3. Fetch `GDRIVE_REFRESH_TOKEN`

Copy the Google Drive config template:

```bash
cp configs/.env.gdrive.example .env
chmod 600 .env
```

Fill in `GDRIVE_CLIENT_ID`, `GDRIVE_CLIENT_SECRET`, and `GDRIVE_FOLDER_ID` in `.env`, then run the auth helper.

### On a laptop or machine with a browser

```bash
./bin/client-backup auth gdrive -env-file .env
```

The interactive TUI wizard opens with PKCE enabled. Press `o` to open your browser, `c` to copy the URL, or `m` to switch to manual paste mode. After signing in and clicking **Allow**, press `s` on the success screen to write `GDRIVE_REFRESH_TOKEN` directly into `.env` with `chmod 600` (press `v` if you want to reveal the masked token).

### Directly on a headless VPS (no browser)

Use the `-manual` flag (add `-plain` if you prefer plain text prompts):

```bash
client-backup auth gdrive -env-file /etc/client-backup/client-a.env -manual
```

1. Copy the printed URL and open it in your laptop's browser.
2. Sign in and click **Allow**.
3. The browser redirects to `http://127.0.0.1:8085/callback?state=...&code=...` and shows a "site can't be reached" page. That is expected in manual mode.
4. Copy the full URL from your browser's address bar, paste it into the terminal prompt on the VPS, and press Enter.
5. Press `s` in the TUI to write `GDRIVE_REFRESH_TOKEN` straight into `.env`, or copy the value manually.

## 4. Verify the setup

```bash
client-backup check -env-file /etc/client-backup/client-a.env
```

When the `storage` row reports `[OK]` with your folder name, Google Drive is ready.

## Troubleshooting

- **`invalid_grant: Token has been expired or revoked`**: Your Google Cloud OAuth app is still in *Testing* mode (7-day expiry), or the Google account password changed. Switch the app to **In Production** and re-run `client-backup auth gdrive`.
- **Google did not return a `refresh_token`**: Revoke the app at [myaccount.google.com/permissions](https://myaccount.google.com/permissions) and run `client-backup auth gdrive` again.
- **Folder not found (`404`)**: Make sure the Google account you signed in with owns `GDRIVE_FOLDER_ID` or has Editor permission on it. If you used `GDRIVE_SCOPE=drive.file`, remember that scope can only see files and folders created by the app itself.
