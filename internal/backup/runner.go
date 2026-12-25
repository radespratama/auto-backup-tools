package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"tools-client-backup/internal/config"
	"tools-client-backup/internal/notify"
	"tools-client-backup/internal/source"
	"tools-client-backup/internal/storage"
)

const defaultSystemdRuntimeDir = "/run/client-backup"

// StageStatus describes the state of a backup pipeline step.
type StageStatus string

const (
	StageRunning StageStatus = "running"
	StageDone    StageStatus = "done"
	StageWarn    StageStatus = "warn"
	StageFailed  StageStatus = "failed"
	StageSkipped StageStatus = "skipped"
)

// StageEvent is emitted as the runner moves through each phase of a backup.
type StageEvent struct {
	Stage  string
	Status StageStatus
	Detail string
}

// RunResult summarizes a completed backup execution.
type RunResult struct {
	Filename         string
	Sequence         int
	SizeBytes        int64
	SHA256           string
	RemoteID         string
	RemoteLocation   string
	Duration         time.Duration
	PrunedCount      int
	RetentionWarning string
}

// Runner coordinates dump -> sequence calculation -> upload with retry -> retention -> notification.
type Runner struct {
	cfg        config.Config
	src        source.Source
	dest       storage.Destination
	notifier   notify.Notifier
	now        func() time.Time
	sleep      func(ctx context.Context, d time.Duration) error
	onProgress func(StageEvent)
	quietLogs  bool
}

func NewRunner(cfg config.Config, src source.Source, dest storage.Destination, notifier notify.Notifier) *Runner {
	return &Runner{
		cfg:      cfg,
		src:      src,
		dest:     dest,
		notifier: notifier,
		now: func() time.Time {
			loc := cfg.Location
			if loc == nil {
				loc = time.Local
			}
			return time.Now().In(loc)
		},
		sleep: sleepWithContext,
	}
}

// SetProgressFunc registers an optional callback for live UI/TUI stage updates.
func (r *Runner) SetProgressFunc(fn func(StageEvent)) {
	r.onProgress = fn
}

// SetQuietLogs suppresses standard logger output when a TUI owns the terminal.
func (r *Runner) SetQuietLogs(quiet bool) {
	r.quietLogs = quiet
}

func (r *Runner) emit(stage string, status StageStatus, detail string) {
	if r.onProgress != nil {
		r.onProgress(StageEvent{Stage: stage, Status: status, Detail: detail})
	}
}

func (r *Runner) logf(format string, args ...any) {
	if !r.quietLogs {
		msg := fmt.Sprintf(format, args...)
		log.Print(config.RedactSecrets(msg, r.cfg.SecretValues()))
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	if s == "" {
		return "-"
	}
	return s
}

func isOwnedPrivateDir(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	return st.Uid == uint32(os.Getuid()) && info.Mode().Perm()&0o022 == 0
}

// resolveLockDir selects a user-owned private directory for cross-process flock files.
// Avoiding shared /tmp prevents both local pre-creation DoS and systemd PrivateTmp=true lock bypasses.
func resolveLockDir(cfgLockDir, workDir string) (string, error) {
	var dir string
	switch {
	case strings.TrimSpace(cfgLockDir) != "":
		dir = strings.TrimSpace(cfgLockDir)
	case strings.TrimSpace(os.Getenv("RUNTIME_DIRECTORY")) != "":
		dir = strings.Split(strings.TrimSpace(os.Getenv("RUNTIME_DIRECTORY")), ":")[0]
	case isOwnedPrivateDir(defaultSystemdRuntimeDir):
		dir = defaultSystemdRuntimeDir
	case strings.TrimSpace(workDir) != "":
		dir = strings.TrimSpace(workDir)
	case strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")) != "":
		dir = filepath.Join(strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")), "client-backup")
	default:
		if cacheDir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(cacheDir) != "" {
			dir = filepath.Join(cacheDir, "client-backup")
		} else {
			dir = filepath.Join(os.TempDir(), fmt.Sprintf("client-backup-locks-%d", os.Getuid()))
		}
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("prepare lock directory %s: %w", dir, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("stat lock directory %s: %w", dir, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("lock directory %s must be a real directory, not a symlink", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if st.Uid != uint32(os.Getuid()) {
			return "", fmt.Errorf("lock directory %s is owned by uid %d, expected %d", dir, st.Uid, os.Getuid())
		}
		if info.Mode().Perm()&0o022 != 0 {
			if chmodErr := os.Chmod(dir, 0o700); chmodErr != nil {
				return "", fmt.Errorf("lock directory %s is writable by group/other and chmod 0700 failed: %w", dir, chmodErr)
			}
		}
	}
	return dir, nil
}

func acquireRunLock(lockDir, key string) (*os.File, error) {
	dir, err := resolveLockDir(lockDir, "")
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(key))
	lockPath := filepath.Join(dir, "client-backup-"+hex.EncodeToString(sum[:8])+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file %s: %w", lockPath, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat lock file %s: %w", lockPath, err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("lock file %s is not a regular file", lockPath)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		if st.Uid != uint32(os.Getuid()) || st.Nlink != 1 {
			_ = f.Close()
			return nil, fmt.Errorf("lock file %s has unexpected ownership or link count", lockPath)
		}
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("backup lain untuk target yang sama sedang berjalan (%s)", lockPath)
	}
	return f, nil
}

func releaseRunLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

// sweepStaleTempDirs removes orphaned client-backup-* temp directories owned by the
// current UID that were left behind by a previous SIGKILL/OOM crash.
func sweepStaleTempDirs(baseDir string, maxAge time.Duration) {
	dir := strings.TrimSpace(baseDir)
	if dir == "" {
		dir = os.TempDir()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	myUID := uint32(os.Getuid())
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "client-backup-") || strings.HasSuffix(name, ".lock") || strings.HasPrefix(name, "client-backup-locks-") {
			continue
		}
		fullPath := filepath.Join(dir, name)
		info, lerr := os.Lstat(fullPath)
		if lerr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != myUID {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.RemoveAll(fullPath)
		}
	}
}

// Run executes a full single backup cycle and notifies Discord on success or failure.
func (r *Runner) Run(ctx context.Context) (RunResult, error) {
	runTime := r.now()
	startedAt := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()

	secrets := r.cfg.SecretValues()
	scrub := func(s string) string {
		return config.RedactSecrets(s, secrets)
	}

	reportFail := func(stage string, attempts, maxAttempts int, err error) error {
		safeDetail := scrub(err.Error())
		r.emit(stage, StageFailed, safeDetail)
		if r.notifier != nil {
			r.notifier.NotifyFailure(notify.FailureAlert{
				AppName:       r.cfg.AppName,
				Environment:   r.cfg.Environment,
				Hostname:      r.cfg.Hostname,
				DBEngine:      r.src.Engine(),
				DBTarget:      r.src.Name(),
				StorageMode:   r.dest.Mode(),
				StorageTarget: r.dest.TargetSummary(),
				Stage:         stage,
				Attempts:      attempts,
				MaxAttempts:   maxAttempts,
				Duration:      time.Since(startedAt),
				Detail:        safeDetail,
			})
		}
		return fmt.Errorf("%s: %s", stage, safeDetail)
	}

	// 0. Acquire non-blocking cross-process lock in a private user-owned directory.
	r.emit("preflight", StageRunning, "Mengunci proses & menyiapkan direktori sementara")
	lockDir, err := resolveLockDir(r.cfg.LockDir, r.cfg.WorkDir)
	if err != nil {
		return RunResult{}, reportFail("preflight", 1, 1, err)
	}
	lockKey := strings.Join([]string{r.cfg.AppName, r.cfg.Environment, r.src.Engine(), r.src.Name(), r.dest.Mode(), r.dest.TargetSummary()}, "|")
	lockFile, err := acquireRunLock(lockDir, lockKey)
	if err != nil {
		return RunResult{}, reportFail("preflight", 1, 1, err)
	}
	defer releaseRunLock(lockFile)

	// Sweep stale temp directories left over from any previous hard crash (SIGKILL/OOM).
	staleAge := max(r.cfg.Timeout*2, 2*time.Hour)
	sweepStaleTempDirs(r.cfg.WorkDir, staleAge)

	// 1. Prepare temporary workspace for the local dump file.
	workDir, err := os.MkdirTemp(r.cfg.WorkDir, "client-backup-*")
	if err != nil {
		return RunResult{}, reportFail("preflight", 1, 1, fmt.Errorf("create temp dir: %w", err))
	}
	defer func() {
		_ = os.RemoveAll(workDir)
	}()
	r.emit("preflight", StageDone, "Workspace sementara siap")

	// 2. Dump database locally (compressed + optional age encryption + SHA-256 in a single pass).
	tmpDumpPath := filepath.Join(workDir, "backup"+r.src.Extension())
	r.emit("dump", StageRunning, fmt.Sprintf("Dumping %s (%s)...", r.src.Engine(), r.src.Name()))
	r.logf("starting database dump app=%q engine=%s target=%s", r.cfg.AppName, r.src.Engine(), r.src.Name())
	dumpRes, err := r.src.Dump(runCtx, tmpDumpPath)
	if err != nil {
		return RunResult{}, reportFail("dump", 1, 1, err)
	}
	r.logf("dump complete size=%s sha256=%s", notify.FormatBytes(dumpRes.SizeBytes), shortSHA(dumpRes.SHA256))
	r.emit("dump", StageDone, fmt.Sprintf("%s · sha256:%s", notify.FormatBytes(dumpRes.SizeBytes), shortSHA(dumpRes.SHA256)))

	// 3. Determine stateless YYYY-MM-DD-urutan by inspecting remote files for today.
	dayPrefix := storage.DatePrefix(r.cfg.FilenamePrefix, runTime)
	r.emit("sequence", StageRunning, fmt.Sprintf("Mengecek urutan file %s* di %s...", dayPrefix, r.dest.Mode()))
	existingToday, err := r.dest.List(runCtx, dayPrefix)
	if err != nil {
		return RunResult{}, reportFail("sequence", 1, 1, err)
	}
	seq := storage.NextSequence(r.cfg.FilenamePrefix, runTime, existingToday)
	remoteName := storage.FormatBackupFilename(r.cfg.FilenamePrefix, runTime, seq, r.cfg.SeqDigits, r.src.Extension())
	r.emit("sequence", StageDone, fmt.Sprintf("Nama file: %s (urutan #%d hari ini)", remoteName, seq))

	// 4. Upload to destination with exponential backoff retries.
	contentType := "application/gzip"
	if strings.HasSuffix(r.src.Extension(), ".dump") || strings.HasSuffix(r.src.Extension(), ".age") {
		contentType = "application/octet-stream"
	}

	uploadReq := storage.UploadRequest{
		LocalPath:    dumpRes.Path,
		RemoteName:   remoteName,
		ContentType:  contentType,
		SHA256:       dumpRes.SHA256,
		ExpectedSize: dumpRes.SizeBytes,
	}

	maxAttempts := r.cfg.UploadRetries
	if maxAttempts < 1 {
		maxAttempts = 1
	}

	var uploadRes storage.UploadResult
	var lastUploadErr error
	attemptsUsed := 0
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attemptsUsed = attempt
		r.emit("upload", StageRunning, fmt.Sprintf("Mengunggah %s ke %s (percobaan %d/%d)...", remoteName, r.dest.Mode(), attempt, maxAttempts))
		r.logf("uploading backup file=%s mode=%s attempt=%d/%d", remoteName, r.dest.Mode(), attempt, maxAttempts)
		uploadRes, lastUploadErr = r.dest.Upload(runCtx, uploadReq)
		if lastUploadErr == nil {
			break
		}
		if attempt < maxAttempts {
			delay := r.cfg.RetryBaseDelay * time.Duration(1<<(attempt-1))
			r.emit("upload", StageRunning, fmt.Sprintf("Percobaan %d gagal, ulangi dalam %s...", attempt, delay))
			r.logf("upload attempt %d/%d failed: %v; retrying in %s", attempt, maxAttempts, lastUploadErr, delay)
			if sleepErr := r.sleep(runCtx, delay); sleepErr != nil {
				lastUploadErr = errors.Join(lastUploadErr, sleepErr)
				break
			}
		}
	}
	if lastUploadErr != nil {
		return RunResult{}, reportFail("upload", attemptsUsed, maxAttempts, lastUploadErr)
	}
	r.emit("upload", StageDone, uploadRes.Location)

	// 5. Optional retention cleanup (failures here become a warning, never failing the backup itself).
	prunedCount := 0
	var retentionWarnings []string
	if r.cfg.RetentionDays > 0 {
		r.emit("retention", StageRunning, fmt.Sprintf("Memeriksa file lebih tua dari %d hari...", r.cfg.RetentionDays))
		listPrefix := ""
		if r.cfg.FilenamePrefix != "" {
			listPrefix = r.cfg.FilenamePrefix + "-"
		}
		allFiles, listErr := r.dest.List(runCtx, listPrefix)
		if listErr != nil {
			retentionWarnings = append(retentionWarnings, scrub(fmt.Sprintf("list for retention failed: %v", listErr)))
		} else {
			expired := storage.ExpiredFilesWithMinKeep(r.cfg.FilenamePrefix, allFiles, runTime, r.cfg.RetentionDays, uploadRes.ID, r.cfg.RetentionMinKeep)
			for _, oldFile := range expired {
				if delErr := r.dest.Delete(runCtx, oldFile.ID); delErr != nil {
					retentionWarnings = append(retentionWarnings, scrub(fmt.Sprintf("delete %s: %v", oldFile.Name, delErr)))
					continue
				}
				prunedCount++
				r.logf("pruned expired backup file=%s id=%s", oldFile.Name, oldFile.ID)
			}
		}
		if len(retentionWarnings) > 0 {
			r.emit("retention", StageWarn, strings.Join(retentionWarnings, "; "))
		} else {
			r.emit("retention", StageDone, fmt.Sprintf("%d file lama dibersihkan", prunedCount))
		}
	} else {
		r.emit("retention", StageSkipped, "Nonaktif (BACKUP_RETENTION_DAYS=0)")
	}

	duration := time.Since(startedAt)
	retWarn := strings.Join(retentionWarnings, "\n")

	res := RunResult{
		Filename:         remoteName,
		Sequence:         seq,
		SizeBytes:        dumpRes.SizeBytes,
		SHA256:           dumpRes.SHA256,
		RemoteID:         uploadRes.ID,
		RemoteLocation:   uploadRes.Location,
		Duration:         duration,
		PrunedCount:      prunedCount,
		RetentionWarning: retWarn,
	}

	if r.notifier != nil && r.cfg.Discord.WebhookURL != "" && r.cfg.Discord.NotifySuccess {
		r.emit("notify", StageRunning, "Mengirim laporan ke Discord...")
		sent := r.notifier.NotifySuccess(notify.SuccessReport{
			AppName:          r.cfg.AppName,
			Environment:      r.cfg.Environment,
			Hostname:         r.cfg.Hostname,
			DBEngine:         r.src.Engine(),
			DBTarget:         r.src.Name(),
			StorageMode:      r.dest.Mode(),
			StorageTarget:    r.dest.TargetSummary(),
			Filename:         res.Filename,
			RemoteLocation:   res.RemoteLocation,
			SizeBytes:        res.SizeBytes,
			SHA256:           res.SHA256,
			Duration:         res.Duration,
			Sequence:         res.Sequence,
			RetentionDays:    r.cfg.RetentionDays,
			PrunedCount:      res.PrunedCount,
			RetentionWarning: res.RetentionWarning,
			RunTime:          runTime,
		})
		if sent {
			r.emit("notify", StageDone, "Laporan Discord terkirim")
		} else {
			r.emit("notify", StageWarn, "Discord dilewati / gagal terkirim")
		}
	} else {
		if r.notifier != nil {
			r.notifier.NotifySuccess(notify.SuccessReport{
				AppName:          r.cfg.AppName,
				Environment:      r.cfg.Environment,
				Hostname:         r.cfg.Hostname,
				DBEngine:         r.src.Engine(),
				DBTarget:         r.src.Name(),
				StorageMode:      r.dest.Mode(),
				StorageTarget:    r.dest.TargetSummary(),
				Filename:         res.Filename,
				RemoteLocation:   res.RemoteLocation,
				SizeBytes:        res.SizeBytes,
				SHA256:           res.SHA256,
				Duration:         res.Duration,
				Sequence:         res.Sequence,
				RetentionDays:    r.cfg.RetentionDays,
				PrunedCount:      res.PrunedCount,
				RetentionWarning: res.RetentionWarning,
				RunTime:          runTime,
			})
		}
		r.emit("notify", StageSkipped, "Notifikasi sukses Discord nonaktif")
	}

	r.logf("backup complete file=%s size=%s location=%s duration=%s pruned=%d",
		res.Filename, notify.FormatBytes(res.SizeBytes), res.RemoteLocation, notify.FormatDuration(res.Duration), res.PrunedCount)
	return res, nil
}
