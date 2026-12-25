package source

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"tools-client-backup/internal/config"
)

// Postgres dumps a PostgreSQL database using pg_dump.
// Supports "plain_gzip" (.sql.gz, maximum cross-version portability) and "custom" (.dump),
// with optional streaming age public-key encryption (.age).
type Postgres struct {
	cfg          config.DatabaseConfig
	ageRecipient string
}

func NewPostgres(cfg config.DatabaseConfig) *Postgres {
	return &Postgres{cfg: cfg}
}

func NewPostgresWithAge(cfg config.DatabaseConfig, ageRecipient string) *Postgres {
	return &Postgres{
		cfg:          cfg,
		ageRecipient: strings.TrimSpace(ageRecipient),
	}
}

func (p *Postgres) Name() string {
	return p.cfg.DisplayTarget()
}

func (p *Postgres) Engine() string {
	return config.DBDriverPostgres
}

func (p *Postgres) Extension() string {
	ext := ".sql.gz"
	if p.cfg.PGDumpFormat == config.PGFormatCustom {
		ext = ".dump"
	}
	if p.ageRecipient != "" {
		ext += ".age"
	}
	return ext
}

func (p *Postgres) binaryName() string {
	if p.cfg.PGDumpBin != "" {
		return p.cfg.PGDumpBin
	}
	return "pg_dump"
}

// sanitizePostgresURL strips any embedded password from a postgres:// URI so credentials
// never appear in OS process command-line arguments (/proc/<pid>/cmdline).
func sanitizePostgresURL(rawURL string) (safeURL string, password string, err error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "", "", fmt.Errorf("invalid postgres DB_URL: %w", err)
	}
	if parsed.User != nil {
		if pw, hasPW := parsed.User.Password(); hasPW {
			password = pw
			if username := parsed.User.Username(); username != "" {
				parsed.User = url.User(username)
			} else {
				parsed.User = nil
			}
		}
	}
	return parsed.String(), password, nil
}

func (p *Postgres) Check(ctx context.Context) error {
	bin, err := exec.LookPath(p.binaryName())
	if err != nil {
		return fmt.Errorf("pg_dump binary %q not found in PATH: %w", p.binaryName(), err)
	}
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = minimalChildEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to run %s --version: %v (%s)", bin, err, strings.TrimSpace(string(out)))
	}

	// Verify live database connectivity & credentials using psql when available,
	// falling back to a TCP reachability check if only pg_dump is installed.
	if psqlBin, err := exec.LookPath("psql"); err == nil {
		args := []string{"-X", "-v", "ON_ERROR_STOP=1", "-c", "SELECT 1"}
		extractedPW := ""
		if p.cfg.URL != "" {
			safeURL, pw, parseErr := sanitizePostgresURL(p.cfg.URL)
			if parseErr != nil {
				return parseErr
			}
			extractedPW = pw
			args = append(args, "--dbname", safeURL)
		} else {
			args = append(args,
				"--host", p.cfg.Host,
				"--port", strconv.Itoa(p.cfg.Port),
				"--username", p.cfg.User,
				"--dbname", p.cfg.Name,
			)
		}
		probe := exec.CommandContext(ctx, psqlBin, args...)
		probe.Env = p.buildEnv(extractedPW)
		probeOut, probeErr := probe.CombinedOutput()
		if probeErr != nil {
			return fmt.Errorf("cannot connect to postgres %s: %v (%s)", p.Name(), probeErr, strings.TrimSpace(string(probeOut)))
		}
		return nil
	}

	addr := p.tcpAddress()
	if addr != "" {
		var d net.Dialer
		d.Timeout = 5 * time.Second
		conn, dialErr := d.DialContext(ctx, "tcp", addr)
		if dialErr != nil {
			return fmt.Errorf("cannot reach postgres at %s: %w", addr, dialErr)
		}
		_ = conn.Close()
	}
	return nil
}

func (p *Postgres) tcpAddress() string {
	if p.cfg.URL != "" {
		if parsed, err := url.Parse(p.cfg.URL); err == nil && parsed.Host != "" {
			if _, _, err := net.SplitHostPort(parsed.Host); err == nil {
				return parsed.Host
			}
			return net.JoinHostPort(parsed.Host, "5432")
		}
		return ""
	}
	if p.cfg.Host == "" || strings.HasPrefix(p.cfg.Host, "/") {
		return ""
	}
	return net.JoinHostPort(p.cfg.Host, strconv.Itoa(p.cfg.Port))
}

func (p *Postgres) buildArgs(outPath, safeURL string, streamCustom bool) []string {
	args := []string{
		"--no-owner",
		"--no-acl",
	}

	if p.cfg.PGDumpFormat == config.PGFormatCustom {
		args = append(args, "--format=custom")
		if !streamCustom {
			args = append(args, "--file", outPath)
		}
	} else {
		args = append(args, "--format=plain")
	}

	if safeURL != "" {
		args = append(args, "--dbname", safeURL)
		return args
	}

	args = append(args,
		"--host", p.cfg.Host,
		"--port", strconv.Itoa(p.cfg.Port),
		"--username", p.cfg.User,
		"--dbname", p.cfg.Name,
	)
	return args
}

func (p *Postgres) buildEnv(extractedPassword string) []string {
	var extra []string
	password := p.cfg.Password
	if password == "" {
		password = extractedPassword
	}
	if password != "" {
		extra = append(extra, "PGPASSWORD="+password)
	}
	if p.cfg.SSLMode != "" && p.cfg.URL == "" {
		extra = append(extra, "PGSSLMODE="+p.cfg.SSLMode)
	}
	return minimalChildEnv(extra...)
}

func (p *Postgres) Dump(ctx context.Context, outPath string) (DumpResult, error) {
	bin, err := exec.LookPath(p.binaryName())
	if err != nil {
		return DumpResult{}, fmt.Errorf("pg_dump binary %q not found: %w", p.binaryName(), err)
	}

	safeURL := ""
	extractedPW := ""
	if p.cfg.URL != "" {
		safeURL, extractedPW, err = sanitizePostgresURL(p.cfg.URL)
		if err != nil {
			return DumpResult{}, err
		}
	}

	if p.cfg.PGDumpFormat == config.PGFormatCustom {
		return p.dumpCustom(ctx, bin, outPath, safeURL, extractedPW)
	}
	return p.dumpPlainGzip(ctx, bin, outPath, safeURL, extractedPW)
}

func (p *Postgres) dumpCustom(ctx context.Context, bin, outPath, safeURL, extractedPW string) (DumpResult, error) {
	if p.ageRecipient != "" {
		// Stream custom format through stdout into age encryption so no unencrypted
		// dump file ever touches disk.
		cmd := exec.CommandContext(ctx, bin, p.buildArgs(outPath, safeURL, true)...)
		cmd.Env = p.buildEnv(extractedPW)
		return streamCmdToFile(cmd, "pg_dump", outPath, false, p.ageRecipient)
	}

	cmd := exec.CommandContext(ctx, bin, p.buildArgs(outPath, safeURL, false)...)
	cmd.Env = p.buildEnv(extractedPW)
	stderr := newCappedTailBuffer(maxStderrBytes)
	cmd.Stderr = stderr

	if err := cmd.Run(); err != nil {
		_ = os.Remove(outPath)
		return DumpResult{}, formatCmdError("pg_dump", err, stderr.String())
	}
	_ = os.Chmod(outPath, 0o600)

	return statAndHashFile(outPath)
}

func (p *Postgres) dumpPlainGzip(ctx context.Context, bin, outPath, safeURL, extractedPW string) (DumpResult, error) {
	cmd := exec.CommandContext(ctx, bin, p.buildArgs(outPath, safeURL, false)...)
	cmd.Env = p.buildEnv(extractedPW)
	return streamCmdToFile(cmd, "pg_dump", outPath, true, p.ageRecipient)
}
