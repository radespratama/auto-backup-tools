package config

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
)

const (
	StorageModeGDrive = "gdrive"
	StorageModeS3     = "s3"

	GDriveScopeFull = "drive"
	GDriveScopeFile = "drive.file"

	DBDriverPostgres = "postgres"
	DBDriverMySQL    = "mysql"

	PGFormatPlainGzip = "plain_gzip"
	PGFormatCustom    = "custom"

	DefaultSchedule          = "0 0 * * *"
	DefaultSeqDigits         = 3
	DefaultRetentionMinKeep  = 3
	DefaultTimeout           = 30 * time.Minute
	DefaultUploadRetries     = 3
	DefaultRetryBaseDelay    = 5 * time.Second
	DefaultAlertCooldown     = 2 * time.Minute
	DefaultDiscordSuccessGIF = "https://media.giphy.com/media/UxBrDCprihOSTfAIZM/giphy.gif"
	DefaultDiscordFailureGIF = "https://media.giphy.com/media/FKsrUaxsi3NHRUXSif/giphy.gif"
)

// Config holds all runtime settings loaded from environment variables or a .env file.
// Only the storage block matching StorageMode is populated and validated.
type Config struct {
	AppName          string
	Environment      string
	Hostname         string
	StorageMode      string
	Schedule         string
	Timezone         string
	Location         *time.Location
	FilenamePrefix   string
	SeqDigits        int
	RetentionDays    int
	RetentionMinKeep int
	WorkDir          string
	LockDir          string
	AgeRecipient     string
	Timeout          time.Duration
	UploadRetries    int
	RetryBaseDelay   time.Duration

	DB      DatabaseConfig
	GDrive  GDriveConfig
	S3      S3Config
	Discord DiscordConfig
}

type DatabaseConfig struct {
	Driver       string
	URL          string
	Host         string
	Port         int
	Name         string
	User         string
	Password     string
	SSLMode      string
	PGDumpFormat string
	PGDumpBin    string
	MySQLDumpBin string
}

type GDriveConfig struct {
	ClientID          string
	ClientSecret      string
	RefreshToken      string
	FolderID          string
	Scope             string
	DeletePermanently bool
}

type S3Config struct {
	Endpoint          string
	Region            string
	Bucket            string
	AccessKeyID       string
	SecretAccessKey   string
	Prefix            string
	ForcePathStyle    bool
	AllowInsecureHTTP bool
}

type DiscordConfig struct {
	WebhookURL    string
	NotifySuccess bool
	AlertCooldown time.Duration
	SuccessGIF    string
	FailureGIF    string
}

// SecretValues returns all configured non-empty secret strings so logs and alert messages
// can scrub them before emitting outside the process.
func (c Config) SecretValues() []string {
	var secrets []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) >= 4 {
			secrets = append(secrets, v)
		}
	}

	add(c.DB.Password)
	if c.DB.URL != "" {
		add(c.DB.URL)
		if parsed, err := url.Parse(c.DB.URL); err == nil && parsed.User != nil {
			if pw, ok := parsed.User.Password(); ok {
				add(pw)
			}
		}
	}
	add(c.GDrive.ClientSecret)
	add(c.GDrive.RefreshToken)
	add(c.S3.SecretAccessKey)
	add(c.Discord.WebhookURL)
	return secrets
}

var urlCredsPattern = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^:@/\s]+):([^@/\s]+)@`)

// RedactSecrets replaces any configured secret literals and URI embedded credentials
// with "[REDACTED]" before text is logged or sent to Discord.
func RedactSecrets(text string, secrets []string) string {
	if text == "" {
		return ""
	}
	out := urlCredsPattern.ReplaceAllString(text, "${1}[REDACTED]@")
	for _, s := range secrets {
		if len(s) < 4 {
			continue
		}
		out = strings.ReplaceAll(out, s, "[REDACTED]")
		if escaped := url.QueryEscape(s); escaped != s && len(escaped) >= 4 {
			out = strings.ReplaceAll(out, escaped, "[REDACTED]")
		}
	}
	return out
}

// DisplayTarget returns a credential-safe summary such as "127.0.0.1:5432/mydb".
func (d DatabaseConfig) DisplayTarget() string {
	if d.URL != "" {
		if parsed, err := url.Parse(d.URL); err == nil {
			dbName := strings.TrimPrefix(parsed.Path, "/")
			if dbName == "" {
				dbName = d.Name
			}
			host := parsed.Host
			if host != "" && dbName != "" {
				return host + "/" + dbName
			}
			if dbName != "" {
				return dbName
			}
		}
		if d.Name != "" {
			return d.Name
		}
		return d.Driver
	}
	return fmt.Sprintf("%s:%d/%s", d.Host, d.Port, d.Name)
}

// EffectiveDBName returns the database name for display and default app naming.
func (d DatabaseConfig) EffectiveDBName() string {
	if d.Name != "" {
		return d.Name
	}
	if d.URL != "" {
		if parsed, err := url.Parse(d.URL); err == nil {
			if name := strings.TrimPrefix(parsed.Path, "/"); name != "" {
				return name
			}
		}
	}
	return d.Driver
}

func resolveGIF(raw, fallback string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return fallback
	}
	if strings.EqualFold(v, "none") || strings.EqualFold(v, "off") {
		return ""
	}
	return v
}

// Load reads configuration from process environment variables and an optional local .env file.
func Load() (Config, error) {
	getenv, _, err := LookupWithFile("")
	if err != nil {
		return Config{}, err
	}
	return LoadFromEnv(getenv)
}

// LoadFromEnv parses and validates configuration using the supplied lookup function.
func LoadFromEnv(getenv func(string) string) (Config, error) {
	hostName, _ := os.Hostname()
	if strings.TrimSpace(hostName) == "" {
		hostName = "unknown-host"
	}

	c := Config{
		AppName:          strings.TrimSpace(getenv("BACKUP_APP_NAME")),
		Environment:      strings.TrimSpace(getenv("BACKUP_ENVIRONMENT")),
		Hostname:         strings.TrimSpace(getenv("BACKUP_HOSTNAME")),
		StorageMode:      strings.ToLower(strings.TrimSpace(getenv("BACKUP_STORAGE_MODE"))),
		Schedule:         strings.TrimSpace(getenv("BACKUP_SCHEDULE")),
		Timezone:         strings.TrimSpace(getenv("BACKUP_TIMEZONE")),
		Location:         time.Local,
		FilenamePrefix:   strings.TrimSpace(getenv("BACKUP_FILENAME_PREFIX")),
		SeqDigits:        DefaultSeqDigits,
		RetentionDays:    0,
		RetentionMinKeep: DefaultRetentionMinKeep,
		WorkDir:          strings.TrimSpace(getenv("BACKUP_WORK_DIR")),
		LockDir:          strings.TrimSpace(getenv("BACKUP_LOCK_DIR")),
		AgeRecipient:     strings.TrimSpace(getenv("BACKUP_AGE_RECIPIENT")),
		Timeout:          DefaultTimeout,
		UploadRetries:    DefaultUploadRetries,
		RetryBaseDelay:   DefaultRetryBaseDelay,
		Discord: DiscordConfig{
			WebhookURL:    strings.TrimSpace(getenv("DISCORD_WEBHOOK_URL")),
			NotifySuccess: true,
			AlertCooldown: DefaultAlertCooldown,
			SuccessGIF:    resolveGIF(getenv("DISCORD_SUCCESS_GIF"), DefaultDiscordSuccessGIF),
			FailureGIF:    resolveGIF(getenv("DISCORD_FAILURE_GIF"), DefaultDiscordFailureGIF),
		},
	}

	if c.Environment == "" {
		c.Environment = "production"
	}
	if c.Hostname == "" {
		c.Hostname = hostName
	}
	if c.Schedule == "" {
		c.Schedule = DefaultSchedule
	}
	if c.Timezone != "" {
		loc, err := time.LoadLocation(c.Timezone)
		if err != nil {
			return c, fmt.Errorf("invalid BACKUP_TIMEZONE %q: %w", c.Timezone, err)
		}
		c.Location = loc
	}
	if c.FilenamePrefix != "" && strings.ContainsAny(c.FilenamePrefix, "/\\ \t\r\n") {
		return c, errors.New("BACKUP_FILENAME_PREFIX must not contain slashes or whitespace")
	}

	if c.AgeRecipient != "" {
		if _, err := age.ParseX25519Recipient(c.AgeRecipient); err != nil {
			return c, fmt.Errorf("invalid BACKUP_AGE_RECIPIENT (expected age1... public key): %w", err)
		}
	}

	if raw := strings.TrimSpace(getenv("BACKUP_SEQ_DIGITS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 6 {
			return c, errors.New("BACKUP_SEQ_DIGITS must be an integer between 1 and 6")
		}
		c.SeqDigits = n
	}

	if raw := strings.TrimSpace(getenv("BACKUP_RETENTION_DAYS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return c, errors.New("BACKUP_RETENTION_DAYS must be a non-negative integer")
		}
		c.RetentionDays = n
	}

	if raw := strings.TrimSpace(getenv("BACKUP_RETENTION_MIN_KEEP")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return c, errors.New("BACKUP_RETENTION_MIN_KEEP must be a non-negative integer")
		}
		c.RetentionMinKeep = n
	}

	if raw := strings.TrimSpace(getenv("BACKUP_TIMEOUT")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return c, errors.New("BACKUP_TIMEOUT must be a positive Go duration (e.g. 30m)")
		}
		c.Timeout = d
	}

	if raw := strings.TrimSpace(getenv("BACKUP_UPLOAD_RETRIES")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 10 {
			return c, errors.New("BACKUP_UPLOAD_RETRIES must be an integer between 1 and 10")
		}
		c.UploadRetries = n
	}

	if raw := strings.TrimSpace(getenv("BACKUP_RETRY_BASE_DELAY")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return c, errors.New("BACKUP_RETRY_BASE_DELAY must be a positive Go duration (e.g. 5s)")
		}
		c.RetryBaseDelay = d
	}

	if raw := strings.TrimSpace(getenv("DISCORD_NOTIFY_SUCCESS")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return c, errors.New("DISCORD_NOTIFY_SUCCESS must be a boolean (true/false)")
		}
		c.Discord.NotifySuccess = b
	}

	if raw := strings.TrimSpace(getenv("DISCORD_ALERT_COOLDOWN")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return c, errors.New("DISCORD_ALERT_COOLDOWN must be a positive Go duration (e.g. 2m)")
		}
		c.Discord.AlertCooldown = d
	}

	dbCfg, err := loadDatabaseConfig(getenv)
	if err != nil {
		return c, err
	}
	c.DB = dbCfg

	if c.AppName == "" {
		c.AppName = c.DB.EffectiveDBName()
	}

	switch c.StorageMode {
	case StorageModeGDrive:
		gdCfg, err := loadGDriveConfig(getenv, true)
		if err != nil {
			return c, err
		}
		c.GDrive = gdCfg
	case StorageModeS3:
		s3Cfg, err := loadS3Config(getenv)
		if err != nil {
			return c, err
		}
		c.S3 = s3Cfg
	case "":
		return c, errors.New("BACKUP_STORAGE_MODE is required (supported: gdrive, s3)")
	default:
		return c, fmt.Errorf("unsupported BACKUP_STORAGE_MODE %q (supported: gdrive, s3)", c.StorageMode)
	}

	return c, nil
}

// LoadGDriveAuthConfig loads only the OAuth client credentials needed by "auth gdrive".
func LoadGDriveAuthConfig(getenv func(string) string) (GDriveConfig, error) {
	return loadGDriveConfig(getenv, false)
}

func loadDatabaseConfig(getenv func(string) string) (DatabaseConfig, error) {
	driver := strings.ToLower(strings.TrimSpace(getenv("DB_DRIVER")))
	d := DatabaseConfig{
		Driver:       driver,
		URL:          strings.TrimSpace(getenv("DB_URL")),
		Host:         strings.TrimSpace(getenv("DB_HOST")),
		Name:         strings.TrimSpace(getenv("DB_NAME")),
		User:         strings.TrimSpace(getenv("DB_USER")),
		Password:     getenv("DB_PASSWORD"),
		SSLMode:      strings.TrimSpace(getenv("DB_SSL_MODE")),
		PGDumpFormat: strings.ToLower(strings.TrimSpace(getenv("PG_DUMP_FORMAT"))),
		PGDumpBin:    strings.TrimSpace(getenv("PG_DUMP_BIN")),
		MySQLDumpBin: strings.TrimSpace(getenv("MYSQL_DUMP_BIN")),
	}

	switch driver {
	case DBDriverPostgres:
		if d.PGDumpFormat == "" {
			d.PGDumpFormat = PGFormatPlainGzip
		}
		if d.PGDumpFormat != PGFormatPlainGzip && d.PGDumpFormat != PGFormatCustom {
			return d, fmt.Errorf("unsupported PG_DUMP_FORMAT %q (supported: plain_gzip, custom)", d.PGDumpFormat)
		}
		if d.URL != "" {
			parsed, err := url.Parse(d.URL)
			if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || (parsed.Host == "" && parsed.Query().Get("host") == "") {
				return d, errors.New("DB_URL must be a valid postgres:// or postgresql:// URI")
			}
		} else {
			if d.Host == "" {
				d.Host = "127.0.0.1"
			}
			d.Port = 5432
			if rawPort := strings.TrimSpace(getenv("DB_PORT")); rawPort != "" {
				p, err := strconv.Atoi(rawPort)
				if err != nil || p <= 0 || p > 65535 {
					return d, errors.New("DB_PORT must be a valid TCP port (1-65535)")
				}
				d.Port = p
			}
			if d.Name == "" || d.User == "" {
				return d, errors.New("DB_NAME and DB_USER are required for postgres when DB_URL is empty")
			}
		}
		if err := validateDBIdentifier("DB_NAME", d.Name); err != nil {
			return d, err
		}
		if err := validateDBIdentifier("DB_USER", d.User); err != nil {
			return d, err
		}
		if err := validateDBIdentifier("DB_HOST", d.Host); err != nil {
			return d, err
		}
	case DBDriverMySQL:
		if d.URL != "" {
			return d, errors.New("DB_URL is only supported for postgres; use DB_HOST, DB_PORT, DB_NAME, DB_USER, DB_PASSWORD for mysql")
		}
		if d.Host == "" {
			d.Host = "127.0.0.1"
		}
		d.Port = 3306
		if rawPort := strings.TrimSpace(getenv("DB_PORT")); rawPort != "" {
			p, err := strconv.Atoi(rawPort)
			if err != nil || p <= 0 || p > 65535 {
				return d, errors.New("DB_PORT must be a valid TCP port (1-65535)")
			}
			d.Port = p
		}
		if d.Name == "" || d.User == "" {
			return d, errors.New("DB_NAME and DB_USER are required for mysql")
		}
		if err := validateDBIdentifier("DB_NAME", d.Name); err != nil {
			return d, err
		}
		if err := validateDBIdentifier("DB_USER", d.User); err != nil {
			return d, err
		}
		if err := validateDBIdentifier("DB_HOST", d.Host); err != nil {
			return d, err
		}
	case "":
		return d, errors.New("DB_DRIVER is required (supported: postgres, mysql)")
	default:
		return d, fmt.Errorf("unsupported DB_DRIVER %q (supported: postgres, mysql)", driver)
	}

	return d, nil
}

func validateDBIdentifier(field, val string) error {
	if val == "" {
		return nil
	}
	if strings.HasPrefix(val, "-") {
		return fmt.Errorf("%s must not start with '-'", field)
	}
	if strings.ContainsAny(val, "\x00\r\n") {
		return fmt.Errorf("%s must not contain control characters", field)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	h := host
	if parsedHost, _, err := net.SplitHostPort(host); err == nil {
		h = parsedHost
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func loadGDriveConfig(getenv func(string) string, requireRuntimeFields bool) (GDriveConfig, error) {
	scope := strings.ToLower(strings.TrimSpace(getenv("GDRIVE_SCOPE")))
	if scope == "" {
		scope = GDriveScopeFull
	}
	if scope != GDriveScopeFull && scope != GDriveScopeFile {
		return GDriveConfig{}, fmt.Errorf("unsupported GDRIVE_SCOPE %q (supported: drive.file, drive)", scope)
	}

	g := GDriveConfig{
		ClientID:     strings.TrimSpace(getenv("GDRIVE_CLIENT_ID")),
		ClientSecret: strings.TrimSpace(getenv("GDRIVE_CLIENT_SECRET")),
		RefreshToken: strings.TrimSpace(getenv("GDRIVE_REFRESH_TOKEN")),
		FolderID:     strings.TrimSpace(getenv("GDRIVE_FOLDER_ID")),
		Scope:        scope,
	}

	if raw := strings.TrimSpace(getenv("GDRIVE_DELETE_PERMANENTLY")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return g, errors.New("GDRIVE_DELETE_PERMANENTLY must be a boolean (true/false)")
		}
		g.DeletePermanently = b
	}

	if g.ClientID == "" || g.ClientSecret == "" {
		return g, errors.New("GDRIVE_CLIENT_ID and GDRIVE_CLIENT_SECRET are required when BACKUP_STORAGE_MODE=gdrive")
	}
	if requireRuntimeFields {
		if g.RefreshToken == "" {
			return g, errors.New("GDRIVE_REFRESH_TOKEN is required when BACKUP_STORAGE_MODE=gdrive (run 'client-backup auth gdrive' to generate one)")
		}
		if g.FolderID == "" {
			return g, errors.New("GDRIVE_FOLDER_ID is required when BACKUP_STORAGE_MODE=gdrive")
		}
	}
	return g, nil
}

func loadS3Config(getenv func(string) string) (S3Config, error) {
	s := S3Config{
		Endpoint:        strings.TrimSpace(getenv("S3_ENDPOINT")),
		Region:          strings.TrimSpace(getenv("S3_REGION")),
		Bucket:          strings.TrimSpace(getenv("S3_BUCKET")),
		AccessKeyID:     strings.TrimSpace(getenv("S3_ACCESS_KEY_ID")),
		SecretAccessKey: strings.TrimSpace(getenv("S3_SECRET_ACCESS_KEY")),
		Prefix:          strings.Trim(strings.TrimSpace(getenv("S3_PREFIX")), "/"),
		ForcePathStyle:  true,
	}

	if s.Region == "" {
		s.Region = "auto"
	}
	if raw := strings.TrimSpace(getenv("S3_FORCE_PATH_STYLE")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return s, errors.New("S3_FORCE_PATH_STYLE must be a boolean (true/false)")
		}
		s.ForcePathStyle = b
	}
	if raw := strings.TrimSpace(getenv("S3_ALLOW_INSECURE_HTTP")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return s, errors.New("S3_ALLOW_INSECURE_HTTP must be a boolean (true/false)")
		}
		s.AllowInsecureHTTP = b
	}

	if s.Bucket == "" || s.AccessKeyID == "" || s.SecretAccessKey == "" {
		return s, errors.New("S3_BUCKET, S3_ACCESS_KEY_ID, and S3_SECRET_ACCESS_KEY are required when BACKUP_STORAGE_MODE=s3")
	}
	if s.Endpoint != "" {
		parsed, err := url.Parse(s.Endpoint)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return s, fmt.Errorf("S3_ENDPOINT must be a valid http/https URL, got %q", s.Endpoint)
		}
		if parsed.Scheme == "http" && !isLoopbackHost(parsed.Host) && !s.AllowInsecureHTTP {
			return s, fmt.Errorf("S3_ENDPOINT %q uses plaintext http for a non-loopback host (use https:// or set S3_ALLOW_INSECURE_HTTP=true)", s.Endpoint)
		}
	}
	return s, nil
}

// ParseEnvFile parses a KEY=VALUE env file (systemd EnvironmentFile / dotenv style)
// without mutating process environment variables.
func ParseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	values := make(map[string]string)
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		key, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: invalid entry (missing '=')", path, lineNo)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("%s:%d: empty variable name", path, lineNo)
		}
		val := strings.TrimSpace(rawVal)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		} else if idx := strings.Index(val, " #"); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		} else if idx := strings.Index(val, "\t#"); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
		values[key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return values, nil
}

// UpsertEnvKey atomically updates or appends KEY=VALUE in an existing .env file while
// preserving comments, unrelated lines, and enforcing strict 0600 file permissions even
// when the target file already existed with broader permissions.
func UpsertEnvKey(path, key, value string) error {
	if strings.TrimSpace(key) == "" || strings.ContainsAny(key, "=\r\n\x00") {
		return fmt.Errorf("invalid env key %q", key)
	}
	if strings.ContainsAny(value, "\r\n\x00") {
		return errors.New("env value must not contain newlines or NUL bytes")
	}

	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	formatted := key + "=" + value
	if strings.ContainsAny(value, " \t#\"'") {
		escaped := strings.ReplaceAll(value, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		formatted = fmt.Sprintf("%s=\"%s\"", key, escaped)
	}

	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	if len(raw) == 0 {
		lines = nil
	}

	replaced := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		candidate := trimmed
		if strings.HasPrefix(candidate, "#") {
			// Also match commented placeholder like "# GDRIVE_REFRESH_TOKEN="
			candidate = strings.TrimSpace(strings.TrimPrefix(candidate, "#"))
		}
		if strings.HasPrefix(candidate, "export ") {
			candidate = strings.TrimSpace(strings.TrimPrefix(candidate, "export "))
		}
		k, _, ok := strings.Cut(candidate, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		// Prefer replacing an active key over a commented placeholder; replace first match.
		if !strings.HasPrefix(trimmed, "#") || !replaced {
			lines[i] = formatted
			replaced = true
			if !strings.HasPrefix(trimmed, "#") {
				break
			}
		}
	}

	if !replaced {
		if len(lines) > 0 && lines[len(lines)-1] == "" {
			lines[len(lines)-1] = formatted
			lines = append(lines, "")
		} else {
			lines = append(lines, formatted, "")
		}
	}

	content := strings.Join(lines, "\n")
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}

	dir := filepath.Dir(path)
	if dir == "" {
		dir = "."
	}
	tmp, err := os.CreateTemp(dir, ".client-backup-env-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanupTmp = false
	return os.Chmod(path, 0o600)
}

// LookupWithFile builds an env lookup function.
// When envFile is explicitly provided, keys in envFile take precedence over process env.
// When envFile is empty and a ".env" file exists in the working directory, process env
// takes precedence and ".env" supplies unset defaults.
func LookupWithFile(envFile string) (func(string) string, string, error) {
	if strings.TrimSpace(envFile) != "" {
		fileValues, err := ParseEnvFile(envFile)
		if err != nil {
			return nil, "", err
		}
		return func(key string) string {
			if v, ok := fileValues[key]; ok {
				return v
			}
			return os.Getenv(key)
		}, envFile, nil
	}

	if info, err := os.Stat(".env"); err == nil && !info.IsDir() {
		fileValues, err := ParseEnvFile(".env")
		if err != nil {
			return nil, "", err
		}
		return func(key string) string {
			if v, ok := os.LookupEnv(key); ok {
				return v
			}
			return fileValues[key]
		}, ".env", nil
	}

	return os.Getenv, "", nil
}
