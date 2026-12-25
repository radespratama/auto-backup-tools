package source

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"

	"filippo.io/age"

	"tools-client-backup/internal/config"
)

const maxStderrBytes = 64 * 1024

// DumpResult describes the local backup file produced by a Source.
type DumpResult struct {
	Path      string
	SizeBytes int64
	SHA256    string
}

// Source represents anything that can be dumped into a single backup archive file.
// New sources (for example S3/Silo object storage or SQLite) only need to implement
// this interface without changing the backup orchestrator, scheduler, or notifier.
type Source interface {
	// Name returns a human-readable identifier (e.g. "127.0.0.1:5432/mtc_prod").
	Name() string
	// Engine returns the source type label (e.g. "postgres", "mysql", "silo").
	Engine() string
	// Extension returns the output file extension including the leading dot (e.g. ".sql.gz", ".sql.gz.age", ".dump").
	Extension() string
	// Check verifies that required CLI binaries and basic settings are available.
	Check(ctx context.Context) error
	// Dump creates the backup artifact at outPath and returns its metadata.
	Dump(ctx context.Context, outPath string) (DumpResult, error)
}

// NewFromConfig constructs the configured backup source with optional age public-key encryption.
func NewFromConfig(cfg config.DatabaseConfig, ageRecipient ...string) (Source, error) {
	recipient := ""
	if len(ageRecipient) > 0 {
		recipient = strings.TrimSpace(ageRecipient[0])
	}
	switch cfg.Driver {
	case config.DBDriverPostgres:
		return NewPostgresWithAge(cfg, recipient), nil
	case config.DBDriverMySQL:
		return NewMySQLWithAge(cfg, recipient), nil
	default:
		return nil, fmt.Errorf("unsupported database driver: %s", cfg.Driver)
	}
}

var allowedChildEnvKeys = []string{
	"PATH",
	"HOME",
	"TMPDIR",
	"TEMP",
	"TMP",
	"LANG",
	"LC_ALL",
	"TZ",
	"SSL_CERT_FILE",
	"SSL_CERT_DIR",
	"PGPASSFILE",
	"PGSSLROOTCERT",
	"PGSSLCERT",
	"PGSSLKEY",
	"MYSQL_HOME",
}

// minimalChildEnv builds an allowlisted environment for database CLI child processes
// so unrelated cloud storage and webhook secrets are never inherited by pg_dump/mysqldump.
func minimalChildEnv(extra ...string) []string {
	env := make([]string, 0, len(allowedChildEnvKeys)+len(extra))
	for _, key := range allowedChildEnvKeys {
		if val, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+val)
		}
	}
	return append(env, extra...)
}

// cappedTailBuffer retains at most max bytes of trailing stderr output so verbose
// warnings from pg_dump/mysqldump cannot exhaust container memory.
type cappedTailBuffer struct {
	max       int
	buf       []byte
	truncated bool
}

func newCappedTailBuffer(max int) *cappedTailBuffer {
	if max <= 0 {
		max = maxStderrBytes
	}
	return &cappedTailBuffer{max: max}
}

func (b *cappedTailBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	if len(p) >= b.max {
		b.buf = append(b.buf[:0], p[len(p)-b.max:]...)
		b.truncated = true
		return origLen, nil
	}
	if len(b.buf)+len(p) > b.max {
		drop := len(b.buf) + len(p) - b.max
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:len(b.buf)-drop]
		b.truncated = true
	}
	b.buf = append(b.buf, p...)
	return origLen, nil
}

func (b *cappedTailBuffer) String() string {
	text := strings.TrimSpace(string(b.buf))
	if b.truncated && text != "" {
		return "[stderr truncated] " + text
	}
	return text
}

// streamCmdToFile executes cmd, optionally compresses stdout with gzip and/or encrypts it
// with an age X25519 public key, writes directly to a 0600 file, and computes SHA-256 in one pass.
func streamCmdToFile(cmd *exec.Cmd, label, outPath string, useGzip bool, ageRecipient string) (res DumpResult, retErr error) {
	var recipient age.Recipient
	if strings.TrimSpace(ageRecipient) != "" {
		r, err := age.ParseX25519Recipient(strings.TrimSpace(ageRecipient))
		if err != nil {
			return DumpResult{}, fmt.Errorf("invalid age recipient: %w", err)
		}
		recipient = r
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return DumpResult{}, fmt.Errorf("%s stdout pipe: %w", label, err)
	}
	stderr := newCappedTailBuffer(maxStderrBytes)
	cmd.Stderr = stderr

	outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return DumpResult{}, fmt.Errorf("create output file: %w", err)
	}
	defer func() {
		if retErr != nil {
			_ = os.Remove(outPath)
		}
	}()

	if err := cmd.Start(); err != nil {
		_ = outFile.Close()
		return DumpResult{}, fmt.Errorf("start %s: %w", label, err)
	}

	hasher := sha256.New()
	counter := &countingWriter{w: io.MultiWriter(outFile, hasher)}

	var topWriter io.Writer = counter
	var ageCloser io.WriteCloser
	if recipient != nil {
		aw, encErr := age.Encrypt(topWriter, recipient)
		if encErr != nil {
			_ = stdout.Close()
			_ = cmd.Wait()
			_ = outFile.Close()
			return DumpResult{}, fmt.Errorf("init age encryption: %w", encErr)
		}
		ageCloser = aw
		topWriter = aw
	}

	var gzWriter *gzip.Writer
	if useGzip {
		gzWriter = gzip.NewWriter(topWriter)
		topWriter = gzWriter
	}

	rawBytes, copyErr := io.Copy(topWriter, stdout)
	if copyErr != nil {
		_ = stdout.Close()
	}

	var gzCloseErr error
	if gzWriter != nil {
		gzCloseErr = gzWriter.Close()
	}
	var ageCloseErr error
	if ageCloser != nil {
		ageCloseErr = ageCloser.Close()
	}
	waitErr := cmd.Wait()
	fileCloseErr := outFile.Close()

	if waitErr != nil {
		return DumpResult{}, formatCmdError(label, waitErr, stderr.String())
	}
	if copyErr != nil {
		return DumpResult{}, fmt.Errorf("stream %s output: %w", label, copyErr)
	}
	if gzCloseErr != nil {
		return DumpResult{}, fmt.Errorf("finalize gzip stream: %w", gzCloseErr)
	}
	if ageCloseErr != nil {
		return DumpResult{}, fmt.Errorf("finalize age encryption stream: %w", ageCloseErr)
	}
	if fileCloseErr != nil {
		return DumpResult{}, fmt.Errorf("close output file: %w", fileCloseErr)
	}
	if rawBytes == 0 {
		return DumpResult{}, fmt.Errorf("%s produced an empty backup stream (0 bytes)", label)
	}
	if counter.n == 0 {
		return DumpResult{}, fmt.Errorf("%s produced an empty backup file", label)
	}

	return DumpResult{
		Path:      outPath,
		SizeBytes: counter.n,
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
	}, nil
}

func statAndHashFile(path string) (DumpResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return DumpResult{}, err
	}
	defer f.Close()

	hasher := sha256.New()
	n, err := io.Copy(hasher, f)
	if err != nil {
		return DumpResult{}, err
	}
	if n == 0 {
		return DumpResult{}, errors.New("dump produced an empty file")
	}
	return DumpResult{
		Path:      path,
		SizeBytes: n,
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
	}, nil
}

func formatCmdError(label string, err error, stderr string) error {
	detail := strings.TrimSpace(stderr)
	if detail != "" {
		return fmt.Errorf("%s failed: %w: %s", label, err, detail)
	}
	return fmt.Errorf("%s failed: %w", label, err)
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
