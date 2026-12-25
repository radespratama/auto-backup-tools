package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tools-client-backup/internal/config"
	"tools-client-backup/internal/notify"
	"tools-client-backup/internal/source"
	"tools-client-backup/internal/storage"
)

type fakeSource struct {
	ext     string
	dumpErr error
}

func (f *fakeSource) Name() string               { return "127.0.0.1:5432/mtc_prod" }
func (f *fakeSource) Engine() string             { return "postgres" }
func (f *fakeSource) Extension() string          { return f.ext }
func (f *fakeSource) Check(context.Context) error { return nil }
func (f *fakeSource) Dump(_ context.Context, outPath string) (source.DumpResult, error) {
	if f.dumpErr != nil {
		return source.DumpResult{}, f.dumpErr
	}
	if err := os.WriteFile(outPath, []byte("backup-bytes"), 0o600); err != nil {
		return source.DumpResult{}, err
	}
	return source.DumpResult{
		Path:      outPath,
		SizeBytes: 12,
		SHA256:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}, nil
}

type fakeDest struct {
	files        []storage.RemoteFile
	failUploads  int
	uploadCalls  int
	lastUploaded storage.UploadRequest
	deletedIDs   []string
}

func (d *fakeDest) Mode() string                      { return "s3" }
func (d *fakeDest) TargetSummary() string             { return "s3://backup-mtc/prod" }
func (d *fakeDest) Check(context.Context) error       { return nil }
func (d *fakeDest) List(context.Context, string) ([]storage.RemoteFile, error) {
	return d.files, nil
}
func (d *fakeDest) Upload(_ context.Context, req storage.UploadRequest) (storage.UploadResult, error) {
	d.uploadCalls++
	d.lastUploaded = req
	if d.uploadCalls <= d.failUploads {
		return storage.UploadResult{}, errors.New("temporary network glitch")
	}
	return storage.UploadResult{
		ID:       "prod/" + req.RemoteName,
		Location: "s3://backup-mtc/prod/" + req.RemoteName,
	}, nil
}
func (d *fakeDest) Delete(_ context.Context, id string) error {
	d.deletedIDs = append(d.deletedIDs, id)
	return nil
}

type fakeNotifier struct {
	successes []notify.SuccessReport
	failures  []notify.FailureAlert
}

func (n *fakeNotifier) NotifySuccess(r notify.SuccessReport) bool {
	n.successes = append(n.successes, r)
	return true
}
func (n *fakeNotifier) NotifyFailure(a notify.FailureAlert) bool {
	n.failures = append(n.failures, a)
	return true
}

func TestRunnerSuccessWithRetryAndRetention(t *testing.T) {
	cfg := config.Config{
		AppName:        "MTC Engine",
		Environment:    "production",
		Hostname:       "vps-01",
		StorageMode:    "s3",
		SeqDigits:      3,
		RetentionDays:  7,
		Timeout:        time.Minute,
		UploadRetries:  3,
		RetryBaseDelay: time.Millisecond,
		Location:       time.UTC,
	}

	dest := &fakeDest{
		failUploads: 1, // First attempt fails, second succeeds.
		files: []storage.RemoteFile{
			{ID: "prod/2026-12-10-001.sql.gz", Name: "2026-12-10-001.sql.gz"}, // older than 7 days -> pruned
			{ID: "prod/2026-12-25-001.sql.gz", Name: "2026-12-25-001.sql.gz"}, // today #1 -> next should be 002
		},
	}
	notif := &fakeNotifier{}
	runner := NewRunner(cfg, &fakeSource{ext: ".sql.gz"}, dest, notif)
	runner.now = func() time.Time { return time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC) }
	runner.sleep = func(context.Context, time.Duration) error { return nil }

	res, err := runner.Run(context.Background())
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Filename != "2026-12-25-002.sql.gz" || res.Sequence != 2 {
		t.Fatalf("unexpected filename/seq: %+v", res)
	}
	if dest.uploadCalls != 2 {
		t.Fatalf("expected 2 upload attempts, got %d", dest.uploadCalls)
	}
	if len(dest.deletedIDs) != 1 || dest.deletedIDs[0] != "prod/2026-12-10-001.sql.gz" {
		t.Fatalf("expected 1 pruned file, got %+v", dest.deletedIDs)
	}
	if len(notif.successes) != 1 || len(notif.failures) != 0 {
		t.Fatalf("expected 1 success notification, got successes=%d failures=%d", len(notif.successes), len(notif.failures))
	}
}

func TestRunnerDumpFailureNotifiesDiscord(t *testing.T) {
	cfg := config.Config{
		AppName:     "Client App",
		Environment: "production",
		Hostname:    "vps-02",
		Timeout:     time.Minute,
		Location:    time.UTC,
	}
	notif := &fakeNotifier{}
	runner := NewRunner(cfg, &fakeSource{ext: ".sql.gz", dumpErr: errors.New("FATAL: password auth failed")}, &fakeDest{}, notif)

	_, err := runner.Run(context.Background())
	if err == nil {
		t.Fatalf("expected error on dump failure")
	}
	if len(notif.failures) != 1 || notif.failures[0].Stage != "dump" {
		t.Fatalf("expected dump failure alert, got %+v", notif.failures)
	}
}

func TestRunnerPreventsOverlappingRunsWithFlock(t *testing.T) {
	workDir := t.TempDir()
	cfg := config.Config{
		AppName:     "Lock App",
		Environment: "production",
		Hostname:    "vps-03",
		WorkDir:     workDir,
		Timeout:     time.Minute,
		Location:    time.UTC,
	}
	src := &fakeSource{ext: ".sql.gz"}
	dest := &fakeDest{}
	lockKey := "Lock App|production|postgres|127.0.0.1:5432/mtc_prod|s3|s3://backup-mtc/prod"

	held, err := acquireRunLock(workDir, lockKey)
	if err != nil {
		t.Fatalf("failed to pre-acquire lock: %v", err)
	}
	defer releaseRunLock(held)

	notif := &fakeNotifier{}
	runner := NewRunner(cfg, src, dest, notif)
	_, err = runner.Run(context.Background())
	if err == nil {
		t.Fatalf("expected error when lock is already held")
	}
	if len(notif.failures) != 1 || notif.failures[0].Stage != "preflight" {
		t.Fatalf("expected preflight failure notification, got %+v", notif.failures)
	}
}

func TestRunnerScrubsSecretsFromFailureAlerts(t *testing.T) {
	workDir := t.TempDir()
	cfg := config.Config{
		AppName:     "Secret App",
		Environment: "production",
		Hostname:    "vps-04",
		WorkDir:     workDir,
		Timeout:     time.Minute,
		Location:    time.UTC,
		DB: config.DatabaseConfig{
			Driver:   config.DBDriverPostgres,
			Password: "UltraSecretDBPassword99",
		},
		S3: config.S3Config{
			SecretAccessKey: "SuperSecretR2Key88",
		},
	}
	leakErr := errors.New("connection failed: postgresql://u:UltraSecretDBPassword99@10.0.0.5:5432/db key=SuperSecretR2Key88")
	notif := &fakeNotifier{}
	runner := NewRunner(cfg, &fakeSource{ext: ".sql.gz", dumpErr: leakErr}, &fakeDest{}, notif)

	_, err := runner.Run(context.Background())
	if err == nil {
		t.Fatalf("expected dump error")
	}
	if strings.Contains(err.Error(), "UltraSecretDBPassword99") || strings.Contains(err.Error(), "SuperSecretR2Key88") {
		t.Fatalf("returned error leaked secrets: %v", err)
	}
	if len(notif.failures) != 1 {
		t.Fatalf("expected 1 failure alert")
	}
	detail := notif.failures[0].Detail
	if strings.Contains(detail, "UltraSecretDBPassword99") || strings.Contains(detail, "SuperSecretR2Key88") {
		t.Fatalf("Discord failure detail leaked secrets: %q", detail)
	}
}

func TestAcquireRunLockRejectsSymlinkAndSweepRemovesOnlyStaleDirs(t *testing.T) {
	lockDir := t.TempDir()
	victim := filepath.Join(lockDir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	key := "symlink-test-key"
	sum := sha256.Sum256([]byte(key))
	lockPath := filepath.Join(lockDir, "client-backup-"+hex.EncodeToString(sum[:8])+".lock")
	if err := os.Symlink(victim, lockPath); err != nil {
		t.Fatal(err)
	}
	if f, err := acquireRunLock(lockDir, key); err == nil {
		releaseRunLock(f)
		t.Fatalf("expected acquireRunLock to reject symlink lock file")
	}

	// Test sweepStaleTempDirs removes old owned dirs while keeping fresh dirs and symlinks.
	base := t.TempDir()
	staleDir := filepath.Join(base, "client-backup-stale1")
	freshDir := filepath.Join(base, "client-backup-fresh1")
	symDir := filepath.Join(base, "client-backup-symlink1")
	targetDir := filepath.Join(base, "keep-target")
	for _, d := range []string{staleDir, freshDir, targetDir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(targetDir, symDir); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-5 * time.Hour)
	if err := os.Chtimes(staleDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	sweepStaleTempDirs(base, 2*time.Hour)

	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale temp dir to be swept")
	}
	if _, err := os.Stat(freshDir); err != nil {
		t.Fatalf("expected fresh temp dir to remain: %v", err)
	}
	if _, err := os.Stat(targetDir); err != nil {
		t.Fatalf("expected symlink target dir untouched: %v", err)
	}
}
