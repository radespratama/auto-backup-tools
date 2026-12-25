package cli

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"filippo.io/age"
	"golang.org/x/oauth2"

	"tools-client-backup/internal/backup"
	"tools-client-backup/internal/config"
	"tools-client-backup/internal/notify"
	"tools-client-backup/internal/scheduler"
	"tools-client-backup/internal/source"
	"tools-client-backup/internal/storage"
	"tools-client-backup/internal/tui"
)

// Version is set at build time via -ldflags "-X tools-client-backup/internal/cli.Version=..."
var Version = "dev"

func isInteractiveTTY() bool {
	return isCharDevice(os.Stdin) && isCharDevice(os.Stdout)
}

func isCharDevice(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func Execute(args []string) int {
	if len(args) == 0 {
		if isInteractiveTTY() {
			return RunTUI(nil, os.Stderr)
		}
		PrintUsage(os.Stdout)
		return 0
	}

	switch args[0] {
	case "tui":
		return RunTUI(args[1:], os.Stderr)
	case "run":
		return RunOnce(args[1:], os.Stdout, os.Stderr)
	case "daemon":
		return RunDaemon(args[1:], os.Stderr)
	case "check":
		return RunCheck(args[1:], os.Stdout, os.Stderr)
	case "auth":
		return RunAuth(args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "keygen":
		return RunKeygen(args[1:], os.Stdout, os.Stderr)
	case "test-notify":
		return RunTestNotify(args[1:], os.Stdout, os.Stderr)
	case "version", "-v", "--version":
		fmt.Fprintf(os.Stdout, "client-backup %s\n", Version)
		return 0
	case "help", "-h", "--help":
		PrintUsage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", args[0])
		PrintUsage(os.Stderr)
		return 2
	}
}

func PrintUsage(w io.Writer) {
	fmt.Fprint(w, `client-backup - Auto database backup ke Google Drive atau S3/Cloudflare R2

Usage:
  client-backup [tui] [-env-file PATH]                Buka panel interaktif TUI (default di terminal)
  client-backup run [-env-file PATH] [-plain]         Jalankan backup satu kali (TUI di terminal, plain di systemd/cron)
  client-backup daemon [-env-file PATH]               Jalankan scheduler cron bawaan (default 00:00 waktu server)
  client-backup check [-env-file PATH] [-plain]       Validasi .env, koneksi DB, akses storage, dan Discord
  client-backup auth gdrive [-env-file PATH] [-plain] Wizard interaktif ambil & simpan GDRIVE_REFRESH_TOKEN
  client-backup keygen [-out PATH]                    Buat pasangan kunci age (public key ke .env, private key simpan offline)
  client-backup test-notify [-env-file PATH] [-plain] Kirim contoh notifikasi sukses & gagal ke Discord webhook
  client-backup version                               Tampilkan versi binary
  client-backup help                                  Tampilkan bantuan ini

Catatan:
  - Di terminal interaktif (TTY), subcommand run/check/auth/test-notify otomatis
    menampilkan TUI yang interaktif. Tambahkan -plain untuk output teks biasa.
  - Di systemd timer, cron, atau Docker (non-TTY), output otomatis plain tanpa kode ANSI.
  - Jika -env-file tidak diisi dan file ".env" ada di direktori kerja saat ini,
    file ".env" akan dimuat otomatis (environment proses tetap menang jika terisi).
`)
}

// RunTUI opens the main interactive dashboard.
func RunTUI(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", "", "Path file .env opsional")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	code, err := tui.RunDashboard(*envFile)
	if err != nil {
		fmt.Fprintf(stderr, "error TUI: %v\n", err)
		return 1
	}
	return code
}

func loadConfig(envFile string) (config.Config, string, error) {
	getenv, loadedPath, err := config.LookupWithFile(envFile)
	if err != nil {
		return config.Config{}, "", err
	}
	cfg, err := config.LoadFromEnv(getenv)
	if err != nil {
		return config.Config{}, loadedPath, err
	}
	return cfg, loadedPath, nil
}

func buildDependencies(ctx context.Context, cfg config.Config) (source.Source, storage.Destination, *notify.Discord, error) {
	src, err := source.NewFromConfig(cfg.DB, cfg.AgeRecipient)
	if err != nil {
		return nil, nil, nil, err
	}
	dest, err := storage.NewFromConfig(ctx, cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	notif := notify.NewDiscord(
		cfg.Discord.WebhookURL,
		cfg.Discord.SuccessGIF,
		cfg.Discord.FailureGIF,
		cfg.Discord.NotifySuccess,
		cfg.Discord.AlertCooldown,
	)
	return src, dest, notif, nil
}

// RunOnce executes a single backup cycle and exits with code 0 on success or 1 on failure.
func RunOnce(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", "", "Path file .env opsional")
	plain := fs.Bool("plain", false, "Nonaktifkan TUI dan gunakan output log teks biasa")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	cfg, loadedPath, err := loadConfig(*envFile)
	if err != nil {
		fmt.Fprintf(stderr, "error konfigurasi: %v\n", err)
		return 1
	}

	if !*plain && isInteractiveTTY() {
		code, tuiErr := tui.RunBackup(cfg, loadedPath)
		if tuiErr != nil && code == 0 {
			code = 1
		}
		return code
	}

	if loadedPath != "" {
		log.Printf("loaded env file=%s mode=%s db=%s", loadedPath, cfg.StorageMode, cfg.DB.Driver)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	src, dest, notif, err := buildDependencies(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "error inisialisasi: %v\n", err)
		return 1
	}

	runner := backup.NewRunner(cfg, src, dest, notif)
	res, err := runner.Run(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "backup gagal: %v\n", err)
		return 1
	}

	fmt.Fprintf(stdout, "✔ Backup selesai: %s (%s) -> %s\n",
		res.Filename, notify.FormatBytes(res.SizeBytes), res.RemoteLocation)
	if res.PrunedCount > 0 {
		fmt.Fprintf(stdout, "  Retention: %d file lama dibersihkan\n", res.PrunedCount)
	}
	if res.RetentionWarning != "" {
		fmt.Fprintf(stderr, "⚠ Peringatan retention: %s\n", res.RetentionWarning)
	}
	return 0
}

// RunDaemon starts the built-in cron scheduler (default 00:00 server time).
func RunDaemon(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", "", "Path file .env opsional")
	runOnStart := fs.Bool("run-on-start", false, "Langsung jalankan 1x backup saat daemon mulai")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	cfg, loadedPath, err := loadConfig(*envFile)
	if err != nil {
		fmt.Fprintf(stderr, "error konfigurasi: %v\n", err)
		return 1
	}
	if loadedPath != "" {
		log.Printf("loaded env file=%s mode=%s db=%s", loadedPath, cfg.StorageMode, cfg.DB.Driver)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	src, dest, notif, err := buildDependencies(ctx, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "error inisialisasi: %v\n", err)
		return 1
	}

	runner := backup.NewRunner(cfg, src, dest, notif)

	if *runOnStart {
		log.Printf("running initial backup on daemon start")
		if _, err := runner.Run(ctx); err != nil {
			log.Printf("initial backup failed: %v", err)
		}
	}

	err = scheduler.Run(ctx, cfg.Schedule, cfg.Location, func(jobCtx context.Context) {
		if _, runErr := runner.Run(jobCtx); runErr != nil {
			log.Printf("scheduled backup failed: %v", runErr)
		}
	})
	if err != nil {
		fmt.Fprintf(stderr, "error scheduler: %v\n", err)
		return 1
	}
	return 0
}

// RunCheck validates configuration, database dump CLI tools, remote storage connectivity,
// cron schedule, and Discord configuration before going live.
func RunCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", "", "Path file .env opsional")
	plain := fs.Bool("plain", false, "Nonaktifkan TUI dan tampilkan output teks biasa")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	if !*plain && isInteractiveTTY() {
		code, err := tui.RunCheck(*envFile)
		if err != nil {
			fmt.Fprintf(stderr, "error TUI: %v\n", err)
			return 1
		}
		return code
	}

	pass := func(label, detail string) {
		fmt.Fprintf(stdout, "  [OK]   %-20s %s\n", label, detail)
	}
	fail := func(label, detail string) {
		fmt.Fprintf(stdout, "  [FAIL] %-20s %s\n", label, detail)
	}

	cfg, loadedPath, err := loadConfig(*envFile)
	if err != nil {
		fail("config", err.Error())
		return 1
	}
	if loadedPath != "" {
		pass("env-file", loadedPath)
	}
	pass("config", fmt.Sprintf("app=%q env=%s mode=%s db=%s (%s)",
		cfg.AppName, cfg.Environment, cfg.StorageMode, cfg.DB.Driver, cfg.DB.DisplayTarget()))

	failed := 0

	if sched, err := scheduler.ValidateSchedule(cfg.Schedule); err != nil {
		fail("schedule", err.Error())
		failed++
	} else {
		nextRun := sched.Next(time.Now().In(cfg.Location))
		pass("schedule", fmt.Sprintf("%q (%s) -> next: %s",
			cfg.Schedule, cfg.Location.String(), nextRun.Format("2006-01-02 15:04:05 MST")))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	src, dest, _, err := buildDependencies(ctx, cfg)
	if err != nil {
		fail("init", err.Error())
		return 1
	}

	if cfg.WorkDir != "" {
		probeDir, err := os.MkdirTemp(cfg.WorkDir, "client-backup-check-*")
		if err != nil {
			fail("work-dir", fmt.Sprintf("tidak bisa menulis di %s: %v", cfg.WorkDir, err))
			failed++
		} else {
			_ = os.RemoveAll(probeDir)
			pass("work-dir", cfg.WorkDir+" (writable)")
		}
	}

	if err := src.Check(ctx); err != nil {
		fail("database", err.Error())
		failed++
	} else {
		pass("database", fmt.Sprintf("%s reachable (ext=%s)", src.Engine(), src.Extension()))
	}

	if err := dest.Check(ctx); err != nil {
		fail("storage", err.Error())
		failed++
	} else {
		pass("storage", fmt.Sprintf("%s reachable -> %s", dest.Mode(), dest.TargetSummary()))
	}

	if cfg.RetentionDays > 0 {
		pass("retention", fmt.Sprintf("simpan %d hari terakhir (min_keep=%d)", cfg.RetentionDays, cfg.RetentionMinKeep))
	} else {
		pass("retention", "nonaktif (simpan selamanya)")
	}

	if cfg.AgeRecipient != "" {
		pass("encryption", "aktif (age X25519 client-side)")
	} else {
		pass("encryption", "nonaktif (plaintext — jalankan 'client-backup keygen' untuk mengaktifkan)")
	}

	if cfg.StorageMode == config.StorageModeGDrive && cfg.GDrive.Scope == config.GDriveScopeFull && cfg.AgeRecipient == "" {
		fmt.Fprintf(stdout, "  [WARN] %-20s %s\n", "security",
			"mode gdrive memakai full scope tanpa enkripsi age; jangan share 1 akun Google antar VPS client yang tidak saling percaya")
	}

	if cfg.Discord.WebhookURL != "" {
		pass("discord", fmt.Sprintf("aktif (notify_success=%v, cooldown=%s)", cfg.Discord.NotifySuccess, cfg.Discord.AlertCooldown))
	} else {
		pass("discord", "nonaktif (DISCORD_WEBHOOK_URL kosong)")
	}

	if failed > 0 {
		fmt.Fprintf(stdout, "\n✖ %d pengecekan gagal.\n", failed)
		return 1
	}
	fmt.Fprintf(stdout, "\n✔ Semua pengecekan lulus; siap jalan!\n")
	return 0
}

// RunTestNotify sends sample Discord notifications so operators can verify webhook and GIF rendering.
func RunTestNotify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("test-notify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", "", "Path file .env opsional")
	sendFailure := fs.Bool("failure", false, "Kirim juga contoh notifikasi gagal")
	plain := fs.Bool("plain", false, "Nonaktifkan TUI dan tampilkan output teks biasa")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	cfg, _, err := loadConfig(*envFile)
	if err != nil {
		fmt.Fprintf(stderr, "error konfigurasi: %v\n", err)
		return 1
	}
	if cfg.Discord.WebhookURL == "" {
		fmt.Fprintln(stderr, "error: DISCORD_WEBHOOK_URL belum diisi.")
		return 1
	}

	if !*plain && isInteractiveTTY() {
		code, tuiErr := tui.RunTestNotify(cfg, *sendFailure)
		if tuiErr != nil {
			fmt.Fprintf(stderr, "error TUI: %v\n", tuiErr)
			return 1
		}
		return code
	}

	d := notify.NewDiscord(
		cfg.Discord.WebhookURL,
		cfg.Discord.SuccessGIF,
		cfg.Discord.FailureGIF,
		true,
		cfg.Discord.AlertCooldown,
	)

	now := time.Now().In(cfg.Location)
	storageTarget := cfg.S3.Bucket
	if cfg.StorageMode == config.StorageModeGDrive {
		storageTarget = "gdrive://" + cfg.GDrive.FolderID
	} else if cfg.S3.Prefix != "" {
		storageTarget = fmt.Sprintf("s3://%s/%s", cfg.S3.Bucket, cfg.S3.Prefix)
	} else {
		storageTarget = "s3://" + cfg.S3.Bucket
	}

	sampleExt := ".sql.gz"
	if cfg.DB.Driver == config.DBDriverPostgres && cfg.DB.PGDumpFormat == config.PGFormatCustom {
		sampleExt = ".dump"
	}
	if cfg.AgeRecipient != "" {
		sampleExt += ".age"
	}

	ok := d.NotifySuccess(notify.SuccessReport{
		AppName:       cfg.AppName,
		Environment:   cfg.Environment,
		Hostname:      cfg.Hostname,
		DBEngine:      cfg.DB.Driver,
		DBTarget:      cfg.DB.DisplayTarget(),
		StorageMode:   cfg.StorageMode,
		StorageTarget: storageTarget,
		Filename:      storage.FormatBackupFilename(cfg.FilenamePrefix, now, 1, cfg.SeqDigits, sampleExt),
		SizeBytes:     24_576_000,
		SHA256:        "e3b0c44298fc1c149afbf4c8996fb924",
		Duration:      9 * time.Second,
		Sequence:      1,
		RetentionDays: cfg.RetentionDays,
		PrunedCount:   1,
		RunTime:       now,
	})
	if !ok {
		fmt.Fprintln(stderr, "✖ Gagal mengirim notifikasi sukses ke Discord (cek log di atas).")
		return 1
	}
	fmt.Fprintln(stdout, "✔ Contoh notifikasi sukses terkirim ke Discord.")

	if *sendFailure {
		okFail := d.NotifyFailure(notify.FailureAlert{
			AppName:       cfg.AppName,
			Environment:   cfg.Environment,
			Hostname:      cfg.Hostname,
			DBEngine:      cfg.DB.Driver,
			DBTarget:      cfg.DB.DisplayTarget(),
			StorageMode:   cfg.StorageMode,
			StorageTarget: storageTarget,
			Stage:         "upload",
			Attempts:      3,
			MaxAttempts:   3,
			Duration:      14 * time.Second,
			Detail:        "simulasi error: dial tcp: i/o timeout (ini cuma tes notifikasi, santai aja!)",
		})
		if !okFail {
			fmt.Fprintln(stderr, "✖ Gagal mengirim contoh notifikasi error ke Discord.")
			return 1
		}
		fmt.Fprintln(stdout, "✔ Contoh notifikasi error terkirim ke Discord.")
	}
	return 0
}

// RunKeygen generates an X25519 age keypair for client-side backup encryption.
// Only the public key (age1...) goes into BACKUP_AGE_RECIPIENT on client VPSes;
// the private key stays strictly offline with the operator for disaster recovery.
func RunKeygen(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outFile := fs.String("out", "", "Opsional: simpan private key ke file (chmod 0600, gagal jika file sudah ada)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	id, err := age.GenerateX25519Identity()
	if err != nil {
		fmt.Fprintf(stderr, "gagal membuat kunci age: %v\n", err)
		return 1
	}

	pub := id.Recipient().String()
	priv := id.String()

	if *outFile != "" {
		f, err := os.OpenFile(*outFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintf(stderr, "gagal menyimpan private key ke %s: %v\n", *outFile, err)
			return 1
		}
		keyContent := fmt.Sprintf("# created by client-backup keygen\n# public key: %s\n%s\n", pub, priv)
		if _, err := io.WriteString(f, keyContent); err != nil {
			_ = f.Close()
			_ = os.Remove(*outFile)
			fmt.Fprintf(stderr, "gagal menulis private key: %v\n", err)
			return 1
		}
		if err := f.Close(); err != nil {
			fmt.Fprintf(stderr, "gagal menutup file private key: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "✔ Private key tersimpan di %s (chmod 600). Simpan file ini OFFLINE, jangan taruh di VPS client!\n\n", *outFile)
	} else {
		fmt.Fprintln(stdout, "# SIMPAN PRIVATE KEY INI DI LAPTOP / PASSWORD MANAGER (JANGAN TARUH DI VPS CLIENT!):")
		fmt.Fprintf(stdout, "%s\n\n", priv)
	}

	fmt.Fprintln(stdout, "# Taruh PUBLIC KEY ini di file .env VPS client untuk mengaktifkan enkripsi otomatis:")
	fmt.Fprintf(stdout, "BACKUP_AGE_RECIPIENT=%s\n\n", pub)
	fmt.Fprintln(stdout, "# Contoh restore arsip terenkripsi:")
	fmt.Fprintln(stdout, "#   age -d -i backup.key 2026-12-25-001.sql.gz.age | gunzip | psql -h 127.0.0.1 -U postgres -d target_db")
	return 0
}

// RunAuth handles interactive OAuth token bootstrap (currently "auth gdrive").
func RunAuth(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "gdrive" {
		fmt.Fprintln(stderr, "Usage: client-backup auth gdrive [-env-file PATH] [-port 8085] [-scope drive|drive.file] [-manual] [-plain]")
		return 2
	}

	fs := flag.NewFlagSet("auth gdrive", flag.ContinueOnError)
	fs.SetOutput(stderr)
	envFile := fs.String("env-file", "", "Path file .env yang berisi GDRIVE_CLIENT_ID dan GDRIVE_CLIENT_SECRET")
	port := fs.Int("port", 8085, "Port localhost callback OAuth (untuk mode lokal / SSH port forwarding)")
	scopeFlag := fs.String("scope", "", "Scope OAuth Google Drive: drive.file (minimal) atau drive (folder manual)")
	manual := fs.Bool("manual", false, "Mode manual copy-paste URL redirect (cocok untuk VPS headless tanpa browser)")
	plain := fs.Bool("plain", false, "Nonaktifkan TUI dan gunakan prompt teks biasa")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	getenv, loadedPath, err := config.LookupWithFile(*envFile)
	if err != nil {
		fmt.Fprintf(stderr, "error memuat env file: %v\n", err)
		return 1
	}
	gdCfg, err := config.LoadGDriveAuthConfig(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "error konfigurasi Google Drive OAuth: %v\n", err)
		return 1
	}

	scope := gdCfg.Scope
	if strings.TrimSpace(*scopeFlag) != "" {
		scope = strings.ToLower(strings.TrimSpace(*scopeFlag))
		if scope != config.GDriveScopeFull && scope != config.GDriveScopeFile {
			fmt.Fprintf(stderr, "error: -scope harus 'drive.file' atau 'drive'\n")
			return 2
		}
	}

	if !*plain && isInteractiveTTY() {
		targetEnv := *envFile
		if targetEnv == "" {
			targetEnv = loadedPath
		}
		code, tuiErr := tui.RunAuthGDrive(tui.AuthGDriveOptions{
			ClientID:     gdCfg.ClientID,
			ClientSecret: gdCfg.ClientSecret,
			Scope:        scope,
			EnvFilePath:  targetEnv,
			Port:         *port,
			ManualMode:   *manual,
		})
		if tuiErr != nil && code == 0 {
			code = 1
		}
		return code
	}

	stateBytes := make([]byte, 16)
	_, _ = rand.Read(stateBytes)
	state := hex.EncodeToString(stateBytes)
	verifier := oauth2.GenerateVerifier()

	redirectURL := fmt.Sprintf("http://127.0.0.1:%d/callback", *port)
	oauthCfg := storage.BuildGDriveOAuthConfigWithScope(gdCfg.ClientID, gdCfg.ClientSecret, redirectURL, scope)
	authURL := oauthCfg.AuthCodeURL(
		state,
		oauth2.AccessTypeOffline,
		oauth2.ApprovalForce,
		oauth2.S256ChallengeOption(verifier),
	)

	fmt.Fprintln(stdout, "1. Buka URL berikut di browser lalu login dengan akun Google khusus backup:")
	fmt.Fprintf(stdout, "\n   %s\n\n", authURL)

	var code string
	if *manual {
		fmt.Fprintln(stdout, "2. Setelah klik Allow, browser akan diarahkan ke http://127.0.0.1:.../callback?code=...")
		fmt.Fprintln(stdout, "   (Halaman gagal dibuka di browser itu normal pada mode manual).")
		fmt.Fprint(stdout, "3. Copy-paste seluruh URL redirect (atau nilai parameter code-nya saja) lalu tekan Enter: ")
		reader := bufio.NewReader(stdin)
		line, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			fmt.Fprintf(stderr, "gagal membaca input: %v\n", readErr)
			return 1
		}
		code, err = extractOAuthCode(strings.TrimSpace(line), state)
		if err != nil {
			fmt.Fprintf(stderr, "input tidak valid: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprintf(stdout, "2. Menunggu callback di %s (atau tekan Ctrl+C lalu gunakan flag -manual untuk VPS headless)...\n", redirectURL)
		code, err = waitForOAuthCallback(fmt.Sprintf("127.0.0.1:%d", *port), state)
		if err != nil {
			fmt.Fprintf(stderr, "gagal menerima callback OAuth: %v\n", err)
			return 1
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	token, err := oauthCfg.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		fmt.Fprintf(stderr, "gagal menukar authorization code: %v\n", err)
		return 1
	}
	if token.RefreshToken == "" {
		fmt.Fprintln(stderr, "✖ Google tidak mengembalikan refresh_token. Cabut akses app di myaccount.google.com/permissions lalu ulangi.")
		return 1
	}

	fmt.Fprintln(stdout, "\n✔ OAuth berhasil! Simpan baris berikut ke file .env kamu:")
	fmt.Fprintf(stdout, "\nGDRIVE_REFRESH_TOKEN=%s\n\n", token.RefreshToken)
	return 0
}

func extractOAuthCode(raw, expectedState string) (string, error) {
	if raw == "" {
		return "", errors.New("kode kosong")
	}
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		parsed, err := url.Parse(raw)
		if err != nil {
			return "", err
		}
		if errMsg := parsed.Query().Get("error"); errMsg != "" {
			return "", fmt.Errorf("google mengembalikan error: %s", errMsg)
		}
		if gotState := parsed.Query().Get("state"); gotState != "" && gotState != expectedState {
			return "", errors.New("state mismatch")
		}
		code := strings.TrimSpace(parsed.Query().Get("code"))
		if code == "" {
			return "", errors.New("parameter 'code' tidak ditemukan di URL")
		}
		return code, nil
	}
	return raw, nil
}

func waitForOAuthCallback(addr, expectedState string) (string, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}

	type result struct {
		code string
		err  error
	}
	ch := make(chan result, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		// Reject stray or cross-origin hits with invalid state without aborting the live session.
		if r.URL.Query().Get("state") != expectedState {
			http.Error(w, "State tidak cocok", http.StatusBadRequest)
			return
		}
		if errMsg := r.URL.Query().Get("error"); errMsg != "" {
			http.Error(w, "OAuth dibatalkan: "+errMsg, http.StatusBadRequest)
			select {
			case ch <- result{err: fmt.Errorf("google returned error: %s", errMsg)}:
			default:
			}
			return
		}
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		if code == "" {
			http.Error(w, "Parameter code kosong", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<h2>OAuth selesai!</h2><p>Kamu bisa tutup tab ini dan kembali ke terminal.</p>")
		select {
		case ch <- result{code: code}:
		default:
		}
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			ch <- result{err: err}
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	select {
	case res := <-ch:
		return res.code, res.err
	case <-ctx.Done():
		return "", errors.New("dibatalkan oleh user")
	case <-time.After(5 * time.Minute):
		return "", errors.New("timeout menunggu callback browser (5 menit)")
	}
}
