package source

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"tools-client-backup/internal/config"
)

// MySQL dumps a MySQL or MariaDB database using mysqldump (or mariadb-dump)
// with --single-transaction for consistent non-blocking InnoDB snapshots.
type MySQL struct {
	cfg          config.DatabaseConfig
	ageRecipient string
}

func NewMySQL(cfg config.DatabaseConfig) *MySQL {
	return &MySQL{cfg: cfg}
}

func NewMySQLWithAge(cfg config.DatabaseConfig, ageRecipient string) *MySQL {
	return &MySQL{
		cfg:          cfg,
		ageRecipient: strings.TrimSpace(ageRecipient),
	}
}

func (m *MySQL) Name() string {
	return m.cfg.DisplayTarget()
}

func (m *MySQL) Engine() string {
	return config.DBDriverMySQL
}

func (m *MySQL) Extension() string {
	if m.ageRecipient != "" {
		return ".sql.gz.age"
	}
	return ".sql.gz"
}

func (m *MySQL) resolveBinary() (string, error) {
	if m.cfg.MySQLDumpBin != "" {
		return exec.LookPath(m.cfg.MySQLDumpBin)
	}
	if bin, err := exec.LookPath("mysqldump"); err == nil {
		return bin, nil
	}
	if bin, err := exec.LookPath("mariadb-dump"); err == nil {
		return bin, nil
	}
	return "", fmt.Errorf("neither mysqldump nor mariadb-dump found in PATH")
}

func (m *MySQL) resolveClientBinary() (string, bool) {
	if bin, err := exec.LookPath("mysql"); err == nil {
		return bin, true
	}
	if bin, err := exec.LookPath("mariadb"); err == nil {
		return bin, true
	}
	return "", false
}

// isMariaDBBinary inspects "<bin> --version" to determine whether the CLI uses
// MariaDB flags (--skip-ssl / --ssl) or Oracle MySQL flags (--ssl-mode=...).
func isMariaDBBinary(ctx context.Context, bin string) bool {
	if strings.Contains(strings.ToLower(bin), "mariadb") {
		return true
	}
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = minimalChildEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(out)), "mariadb")
}

func buildMySQLSSLArgs(sslMode string, isMariaDB bool) []string {
	ssl := strings.TrimSpace(sslMode)
	if ssl == "" {
		return nil
	}
	lower := strings.ToLower(ssl)
	if isMariaDB {
		switch lower {
		case "disable", "disabled", "false", "0", "skip":
			return []string{"--skip-ssl"}
		case "verify_ca", "verify_identity", "verify-full":
			return []string{"--ssl", "--ssl-verify-server-cert"}
		default:
			return []string{"--ssl"}
		}
	}

	switch lower {
	case "disable", "disabled", "false", "0", "skip":
		return []string{"--ssl-mode=DISABLED"}
	default:
		return []string{"--ssl-mode=" + strings.ToUpper(ssl)}
	}
}

func (m *MySQL) Check(ctx context.Context) error {
	bin, err := m.resolveBinary()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = minimalChildEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to run %s --version: %v (%s)", bin, err, strings.TrimSpace(string(out)))
	}

	// Verify live database connectivity & credentials using mysql/mariadb client when available.
	if clientBin, ok := m.resolveClientBinary(); ok {
		args := []string{
			"--host=" + m.cfg.Host,
			"--port=" + strconv.Itoa(m.cfg.Port),
			"--user=" + m.cfg.User,
		}
		args = append(args, buildMySQLSSLArgs(m.cfg.SSLMode, isMariaDBBinary(ctx, clientBin))...)
		args = append(args, "-e", "SELECT 1", "--", m.cfg.Name)

		probe := exec.CommandContext(ctx, clientBin, args...)
		probe.Env = m.buildEnv()
		probeOut, probeErr := probe.CombinedOutput()
		if probeErr != nil {
			return fmt.Errorf("cannot connect to mysql %s: %v (%s)", m.Name(), probeErr, strings.TrimSpace(string(probeOut)))
		}
		return nil
	}

	if m.cfg.Host != "" && !strings.HasPrefix(m.cfg.Host, "/") {
		addr := net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port))
		var d net.Dialer
		d.Timeout = 5 * time.Second
		conn, dialErr := d.DialContext(ctx, "tcp", addr)
		if dialErr != nil {
			return fmt.Errorf("cannot reach mysql at %s: %w", addr, dialErr)
		}
		_ = conn.Close()
	}
	return nil
}

func (m *MySQL) buildArgs(isMariaDB bool) []string {
	args := []string{
		"--host=" + m.cfg.Host,
		"--port=" + strconv.Itoa(m.cfg.Port),
		"--user=" + m.cfg.User,
		"--single-transaction",
		"--quick",
		"--routines",
		"--triggers",
		"--hex-blob",
		"--no-tablespaces",
	}

	args = append(args, buildMySQLSSLArgs(m.cfg.SSLMode, isMariaDB)...)
	args = append(args, "--", m.cfg.Name)
	return args
}

func (m *MySQL) buildEnv() []string {
	var extra []string
	if m.cfg.Password != "" {
		// MYSQL_PWD avoids exposing credentials in process argument listings (ps aux).
		extra = append(extra, "MYSQL_PWD="+m.cfg.Password)
	}
	return minimalChildEnv(extra...)
}

func (m *MySQL) Dump(ctx context.Context, outPath string) (DumpResult, error) {
	bin, err := m.resolveBinary()
	if err != nil {
		return DumpResult{}, err
	}

	maria := isMariaDBBinary(ctx, bin)
	cmd := exec.CommandContext(ctx, bin, m.buildArgs(maria)...)
	cmd.Env = m.buildEnv()
	return streamCmdToFile(cmd, "mysqldump", outPath, true, m.ageRecipient)
}
