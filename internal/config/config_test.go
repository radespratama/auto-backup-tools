package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func mapLookup(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadFromEnvGDriveModeIgnoresS3Keys(t *testing.T) {
	env := map[string]string{
		"BACKUP_APP_NAME":      "MTC Engine",
		"BACKUP_ENVIRONMENT":   "production",
		"BACKUP_STORAGE_MODE":  "gdrive",
		"BACKUP_RETENTION_DAYS": "14",
		"DB_DRIVER":            "postgres",
		"DB_NAME":              "mtc_prod",
		"DB_USER":              "postgres",
		"DB_PASSWORD":          "supersecret",
		"GDRIVE_CLIENT_ID":     "cid-123",
		"GDRIVE_CLIENT_SECRET": "csec-456",
		"GDRIVE_REFRESH_TOKEN": "rtok-789",
		"GDRIVE_FOLDER_ID":     "folder-abc",
		// S3 keys intentionally incomplete/invalid to prove gdrive mode does not load S3.
		"S3_ENDPOINT": "not-a-url",
	}

	cfg, err := LoadFromEnv(mapLookup(env))
	if err != nil {
		t.Fatalf("expected valid gdrive config, got error: %v", err)
	}
	if cfg.StorageMode != StorageModeGDrive {
		t.Fatalf("expected storage mode %q, got %q", StorageModeGDrive, cfg.StorageMode)
	}
	if cfg.DB.Port != 5432 || cfg.DB.Host != "127.0.0.1" {
		t.Fatalf("unexpected default postgres host/port: %s:%d", cfg.DB.Host, cfg.DB.Port)
	}
	if cfg.DB.PGDumpFormat != PGFormatPlainGzip {
		t.Fatalf("expected default pg format %q, got %q", PGFormatPlainGzip, cfg.DB.PGDumpFormat)
	}
	if cfg.S3.Bucket != "" || cfg.S3.Endpoint != "" {
		t.Fatalf("expected S3 config to remain empty in gdrive mode, got %+v", cfg.S3)
	}
	if cfg.GDrive.FolderID != "folder-abc" {
		t.Fatalf("unexpected folder id: %q", cfg.GDrive.FolderID)
	}
	if cfg.RetentionDays != 14 {
		t.Fatalf("expected retention 14, got %d", cfg.RetentionDays)
	}
}

func TestLoadFromEnvS3ModeIgnoresGDriveKeys(t *testing.T) {
	env := map[string]string{
		"BACKUP_STORAGE_MODE":  "s3",
		"DB_DRIVER":            "mysql",
		"DB_HOST":              "127.0.0.1",
		"DB_NAME":              "client_shop",
		"DB_USER":              "root",
		"S3_ENDPOINT":          "https://account123.r2.cloudflarestorage.com",
		"S3_BUCKET":            "backup-client-shop",
		"S3_ACCESS_KEY_ID":     "ak-123",
		"S3_SECRET_ACCESS_KEY": "sk-456",
		"S3_PREFIX":            "/db-prod/",
		"DISCORD_SUCCESS_GIF":  "off",
	}

	cfg, err := LoadFromEnv(mapLookup(env))
	if err != nil {
		t.Fatalf("expected valid s3 config, got error: %v", err)
	}
	if cfg.AppName != "client_shop" {
		t.Fatalf("expected default AppName from DB_NAME, got %q", cfg.AppName)
	}
	if cfg.DB.Port != 3306 {
		t.Fatalf("expected default mysql port 3306, got %d", cfg.DB.Port)
	}
	if cfg.S3.Region != "auto" {
		t.Fatalf("expected default S3 region auto, got %q", cfg.S3.Region)
	}
	if cfg.S3.Prefix != "db-prod" {
		t.Fatalf("expected trimmed S3 prefix db-prod, got %q", cfg.S3.Prefix)
	}
	if cfg.GDrive.ClientID != "" {
		t.Fatalf("expected GDrive config empty in s3 mode")
	}
	if cfg.Discord.SuccessGIF != "" {
		t.Fatalf("expected SuccessGIF disabled when 'off', got %q", cfg.Discord.SuccessGIF)
	}
	if cfg.Discord.FailureGIF != DefaultDiscordFailureGIF {
		t.Fatalf("expected default FailureGIF, got %q", cfg.Discord.FailureGIF)
	}
}

func TestLoadFromEnvValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantSub string
	}{
		{
			name:    "missing storage mode",
			env:     map[string]string{"DB_DRIVER": "postgres", "DB_NAME": "a", "DB_USER": "u"},
			wantSub: "BACKUP_STORAGE_MODE",
		},
		{
			name:    "invalid storage mode",
			env:     map[string]string{"BACKUP_STORAGE_MODE": "dropbox", "DB_DRIVER": "postgres", "DB_NAME": "a", "DB_USER": "u"},
			wantSub: "unsupported BACKUP_STORAGE_MODE",
		},
		{
			name:    "gdrive missing refresh token",
			env:     map[string]string{"BACKUP_STORAGE_MODE": "gdrive", "DB_DRIVER": "postgres", "DB_NAME": "a", "DB_USER": "u", "GDRIVE_CLIENT_ID": "id", "GDRIVE_CLIENT_SECRET": "sec", "GDRIVE_FOLDER_ID": "f"},
			wantSub: "GDRIVE_REFRESH_TOKEN",
		},
		{
			name:    "s3 missing credentials",
			env:     map[string]string{"BACKUP_STORAGE_MODE": "s3", "DB_DRIVER": "mysql", "DB_NAME": "a", "DB_USER": "u", "S3_BUCKET": "b"},
			wantSub: "S3_ACCESS_KEY_ID",
		},
		{
			name:    "mysql with DB_URL rejected",
			env:     map[string]string{"BACKUP_STORAGE_MODE": "s3", "DB_DRIVER": "mysql", "DB_URL": "mysql://u:p@localhost/db", "S3_BUCKET": "b", "S3_ACCESS_KEY_ID": "a", "S3_SECRET_ACCESS_KEY": "s"},
			wantSub: "only supported for postgres",
		},
		{
			name:    "invalid pg format",
			env:     map[string]string{"BACKUP_STORAGE_MODE": "s3", "DB_DRIVER": "postgres", "DB_NAME": "a", "DB_USER": "u", "PG_DUMP_FORMAT": "tar", "S3_BUCKET": "b", "S3_ACCESS_KEY_ID": "a", "S3_SECRET_ACCESS_KEY": "s"},
			wantSub: "PG_DUMP_FORMAT",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadFromEnv(mapLookup(tc.env))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %q", tc.wantSub, err.Error())
			}
		})
	}
}

func TestDisplayTargetMasksCredentials(t *testing.T) {
	d := DatabaseConfig{
		Driver: DBDriverPostgres,
		URL:    "postgresql://admin:top_secret_pw@db.internal:5432/mtc_prod?sslmode=require",
	}
	got := d.DisplayTarget()
	if strings.Contains(got, "top_secret_pw") || strings.Contains(got, "admin") {
		t.Fatalf("DisplayTarget leaked credentials: %q", got)
	}
	if got != "db.internal:5432/mtc_prod" {
		t.Fatalf("unexpected DisplayTarget: %q", got)
	}
}

func TestParseEnvFileAndLookup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.env")
	content := strings.Join([]string{
		"# comment",
		`BACKUP_APP_NAME="MTC Engine"`,
		"export BACKUP_TIMEOUT=45m # timeout 45 menit",
		"DB_PASSWORD='p@ss#word=1'",
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	lookup, loaded, err := LookupWithFile(path)
	if err != nil {
		t.Fatalf("LookupWithFile error: %v", err)
	}
	if loaded != path {
		t.Fatalf("expected loaded path %q, got %q", path, loaded)
	}
	if got := lookup("BACKUP_APP_NAME"); got != "MTC Engine" {
		t.Fatalf("unexpected BACKUP_APP_NAME: %q", got)
	}
	if got := lookup("DB_PASSWORD"); got != "p@ss#word=1" {
		t.Fatalf("unexpected DB_PASSWORD: %q", got)
	}
	d, err := time.ParseDuration(lookup("BACKUP_TIMEOUT"))
	if err != nil || d != 45*time.Minute {
		t.Fatalf("unexpected BACKUP_TIMEOUT: %q (%v)", lookup("BACKUP_TIMEOUT"), err)
	}
}

func TestUpsertEnvKeyPreservesCommentsAndUpdatesPlaceholder(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gdrive.env")
	initial := "# header\nGDRIVE_CLIENT_ID=abc\nGDRIVE_REFRESH_TOKEN=\nGDRIVE_FOLDER_ID=xyz\n"
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := UpsertEnvKey(path, "GDRIVE_REFRESH_TOKEN", "1//new-token"); err != nil {
		t.Fatalf("UpsertEnvKey failed: %v", err)
	}
	if err := UpsertEnvKey(path, "EXTRA_KEY", "hello world"); err != nil {
		t.Fatalf("UpsertEnvKey append failed: %v", err)
	}

	parsed, err := ParseEnvFile(path)
	if err != nil {
		t.Fatalf("ParseEnvFile after upsert failed: %v", err)
	}
	if parsed["GDRIVE_REFRESH_TOKEN"] != "1//new-token" {
		t.Fatalf("unexpected token: %q", parsed["GDRIVE_REFRESH_TOKEN"])
	}
	if parsed["GDRIVE_FOLDER_ID"] != "xyz" {
		t.Fatalf("unrelated key damaged: %q", parsed["GDRIVE_FOLDER_ID"])
	}
	if parsed["EXTRA_KEY"] != "hello world" {
		t.Fatalf("appended quoted key failed: %q", parsed["EXTRA_KEY"])
	}
}

func TestUpsertEnvKeyEnforces0600OnExistingPermissiveFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("GDRIVE_REFRESH_TOKEN=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := UpsertEnvKey(path, "GDRIVE_REFRESH_TOKEN", "1//secret-token"); err != nil {
		t.Fatalf("UpsertEnvKey failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected permissions 0600 on updated .env, got %04o", got)
	}
}

func TestLoadFromEnvSecurityValidation(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}

	baseS3 := func() map[string]string {
		return map[string]string{
			"BACKUP_STORAGE_MODE":  "s3",
			"DB_DRIVER":            "postgres",
			"DB_NAME":              "app_db",
			"DB_USER":              "postgres",
			"S3_ENDPOINT":          "https://acc.r2.cloudflarestorage.com",
			"S3_BUCKET":            "backup-app",
			"S3_ACCESS_KEY_ID":     "ak",
			"S3_SECRET_ACCESS_KEY": "sk",
		}
	}

	// Valid age recipient + custom min keep.
	okEnv := baseS3()
	okEnv["BACKUP_AGE_RECIPIENT"] = id.Recipient().String()
	okEnv["BACKUP_RETENTION_MIN_KEEP"] = "5"
	cfg, err := LoadFromEnv(mapLookup(okEnv))
	if err != nil {
		t.Fatalf("expected valid encrypted s3 config, got: %v", err)
	}
	if cfg.AgeRecipient != id.Recipient().String() || cfg.RetentionMinKeep != 5 {
		t.Fatalf("unexpected age/minkeep: %+v", cfg)
	}

	// Remote plaintext HTTP S3 endpoint rejected by default.
	badHTTP := baseS3()
	badHTTP["S3_ENDPOINT"] = "http://remote.example.com:9000"
	if _, err := LoadFromEnv(mapLookup(badHTTP)); err == nil || !strings.Contains(err.Error(), "plaintext http") {
		t.Fatalf("expected remote http S3_ENDPOINT error, got: %v", err)
	}

	// Loopback HTTP S3 endpoint allowed (e.g. local MinIO / test servers).
	localHTTP := baseS3()
	localHTTP["S3_ENDPOINT"] = "http://127.0.0.1:9000"
	if _, err := LoadFromEnv(mapLookup(localHTTP)); err != nil {
		t.Fatalf("expected loopback http S3_ENDPOINT allowed, got: %v", err)
	}

	// Invalid age key rejected.
	badAge := baseS3()
	badAge["BACKUP_AGE_RECIPIENT"] = "not-an-age-key"
	if _, err := LoadFromEnv(mapLookup(badAge)); err == nil || !strings.Contains(err.Error(), "BACKUP_AGE_RECIPIENT") {
		t.Fatalf("expected invalid age key error, got: %v", err)
	}

	// Flag-like DB_NAME rejected.
	badDB := baseS3()
	badDB["DB_NAME"] = "--file=/tmp/pwn"
	if _, err := LoadFromEnv(mapLookup(badDB)); err == nil || !strings.Contains(err.Error(), "DB_NAME") {
		t.Fatalf("expected flag-like DB_NAME error, got: %v", err)
	}

	// Malformed DB_URL rejected.
	badURL := baseS3()
	badURL["DB_URL"] = "host=127.0.0.1 password=secret"
	if _, err := LoadFromEnv(mapLookup(badURL)); err == nil || !strings.Contains(err.Error(), "DB_URL") {
		t.Fatalf("expected invalid DB_URL error, got: %v", err)
	}
}

func TestRedactSecrets(t *testing.T) {
	raw := "failed connecting to postgresql://admin:SuperPass123@db.local:5432/prod token=1//RefreshSecret999 key=MyS3SecretKey!"
	got := RedactSecrets(raw, []string{"SuperPass123", "1//RefreshSecret999", "MyS3SecretKey!"})
	for _, secret := range []string{"SuperPass123", "1//RefreshSecret999", "MyS3SecretKey!"} {
		if strings.Contains(got, secret) {
			t.Fatalf("RedactSecrets leaked %q in %q", secret, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] markers in %q", got)
	}
}
