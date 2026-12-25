package source

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"tools-client-backup/internal/config"
)

func writeFakeDumpScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/usr/bin/env sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPostgresDumpPlainGzipAndHash(t *testing.T) {
	dir := t.TempDir()
	fakeBin := writeFakeDumpScript(t, dir, "fake-pg-dump", `echo "-- fake postgres dump for $PGPASSWORD"`)

	src := NewPostgres(config.DatabaseConfig{
		Driver:       config.DBDriverPostgres,
		Host:         "127.0.0.1",
		Port:         5432,
		Name:         "app_db",
		User:         "postgres",
		Password:     "secret-pass",
		PGDumpFormat: config.PGFormatPlainGzip,
		PGDumpBin:    fakeBin,
	})

	if src.Extension() != ".sql.gz" {
		t.Fatalf("expected .sql.gz, got %q", src.Extension())
	}

	outPath := filepath.Join(dir, "out.sql.gz")
	res, err := src.Dump(context.Background(), outPath)
	if err != nil {
		t.Fatalf("Dump failed: %v", err)
	}
	if res.SizeBytes == 0 || len(res.SHA256) != 64 {
		t.Fatalf("unexpected DumpResult: %+v", res)
	}

	f, err := os.Open(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("output is not valid gzip: %v", err)
	}
	defer gr.Close()
	raw, err := io.ReadAll(gr)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "secret-pass") {
		t.Fatalf("expected PGPASSWORD to be passed to pg_dump, got %q", string(raw))
	}
}

func TestPostgresDumpCustomFormat(t *testing.T) {
	dir := t.TempDir()
	// Fake pg_dump that writes to the path after "--file".
	fakeBin := writeFakeDumpScript(t, dir, "fake-pg-custom", `
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--file" ]; then out="$2"; shift 2; continue; fi
  shift
done
printf "PGDMP-CUSTOM-DATA" > "$out"
`)

	src := NewPostgres(config.DatabaseConfig{
		Driver:       config.DBDriverPostgres,
		Host:         "127.0.0.1",
		Port:         5432,
		Name:         "app_db",
		User:         "postgres",
		PGDumpFormat: config.PGFormatCustom,
		PGDumpBin:    fakeBin,
	})

	if src.Extension() != ".dump" {
		t.Fatalf("expected .dump, got %q", src.Extension())
	}

	outPath := filepath.Join(dir, "out.dump")
	res, err := src.Dump(context.Background(), outPath)
	if err != nil {
		t.Fatalf("Dump custom failed: %v", err)
	}
	if res.SizeBytes != int64(len("PGDMP-CUSTOM-DATA")) {
		t.Fatalf("unexpected custom size: %d", res.SizeBytes)
	}
}

func TestMySQLDumpFailureCleansUpFile(t *testing.T) {
	dir := t.TempDir()
	fakeBin := writeFakeDumpScript(t, dir, "fake-mysqldump", `echo "access denied" >&2; exit 2`)

	src := NewMySQL(config.DatabaseConfig{
		Driver:       config.DBDriverMySQL,
		Host:         "127.0.0.1",
		Port:         3306,
		Name:         "shop_db",
		User:         "root",
		Password:     "wrong",
		MySQLDumpBin: fakeBin,
	})

	outPath := filepath.Join(dir, "mysql.sql.gz")
	_, err := src.Dump(context.Background(), outPath)
	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("expected stderr error, got: %v", err)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected failed dump file to be removed")
	}
}

func TestBuildMySQLSSLArgsMariaDBVsOracle(t *testing.T) {
	if got := strings.Join(buildMySQLSSLArgs("disable", true), " "); got != "--skip-ssl" {
		t.Fatalf("mariadb disable: got %q", got)
	}
	if got := strings.Join(buildMySQLSSLArgs("REQUIRED", true), " "); got != "--ssl" {
		t.Fatalf("mariadb required: got %q", got)
	}
	if got := strings.Join(buildMySQLSSLArgs("VERIFY_IDENTITY", true), " "); got != "--ssl --ssl-verify-server-cert" {
		t.Fatalf("mariadb verify: got %q", got)
	}
	if got := strings.Join(buildMySQLSSLArgs("disable", false), " "); got != "--ssl-mode=DISABLED" {
		t.Fatalf("oracle disable: got %q", got)
	}
	if got := strings.Join(buildMySQLSSLArgs("required", false), " "); got != "--ssl-mode=REQUIRED" {
		t.Fatalf("oracle required: got %q", got)
	}
}

func TestPostgresDBURLPasswordStrippedFromArgvAndChildEnvIsolated(t *testing.T) {
	dir := t.TempDir()
	// Verify: 1) argv does NOT contain DB password; 2) PGPASSWORD has the extracted password;
	// 3) unrelated parent secrets (e.g. GDRIVE_REFRESH_TOKEN) are NOT inherited.
	t.Setenv("GDRIVE_REFRESH_TOKEN", "leaked-gdrive-token-should-not-inherit")
	fakeBin := writeFakeDumpScript(t, dir, "fake-pg-url", `
printf "ARGS=%s\nPGPW=%s\nGDRIVE=%s\n" "$*" "$PGPASSWORD" "$GDRIVE_REFRESH_TOKEN"
`)

	src := NewPostgres(config.DatabaseConfig{
		Driver:       config.DBDriverPostgres,
		URL:          "postgresql://dbuser:TopSecretDBPass@127.0.0.1:5432/mtc_prod?sslmode=disable",
		PGDumpFormat: config.PGFormatPlainGzip,
		PGDumpBin:    fakeBin,
	})

	outPath := filepath.Join(dir, "out.sql.gz")
	if _, err := src.Dump(context.Background(), outPath); err != nil {
		t.Fatalf("Dump failed: %v", err)
	}

	f, err := os.Open(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gr.Close()
	raw, err := io.ReadAll(gr)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)

	var argsLine, pgpwLine, gdriveLine string
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, "ARGS="):
			argsLine = line
		case strings.HasPrefix(line, "PGPW="):
			pgpwLine = line
		case strings.HasPrefix(line, "GDRIVE="):
			gdriveLine = line
		}
	}
	if strings.Contains(argsLine, "TopSecretDBPass") {
		t.Fatalf("DB_URL password leaked into pg_dump CLI arguments: %s", argsLine)
	}
	if pgpwLine != "PGPW=TopSecretDBPass" {
		t.Fatalf("expected extracted password in PGPASSWORD, got %q", pgpwLine)
	}
	if gdriveLine != "GDRIVE=" {
		t.Fatalf("unrelated parent secret leaked into pg_dump child env: %q", gdriveLine)
	}
}

func TestEmptyGzipDumpRejected(t *testing.T) {
	dir := t.TempDir()
	fakeBin := writeFakeDumpScript(t, dir, "empty-dump", `exit 0`)

	src := NewPostgres(config.DatabaseConfig{
		Driver:       config.DBDriverPostgres,
		Host:         "127.0.0.1",
		Port:         5432,
		Name:         "app_db",
		User:         "postgres",
		PGDumpFormat: config.PGFormatPlainGzip,
		PGDumpBin:    fakeBin,
	})

	outPath := filepath.Join(dir, "empty.sql.gz")
	_, err := src.Dump(context.Background(), outPath)
	if err == nil || !strings.Contains(err.Error(), "empty backup stream") {
		t.Fatalf("expected empty backup stream error, got: %v", err)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected empty output file to be cleaned up")
	}
}

func TestCappedTailBufferLimitsMemory(t *testing.T) {
	b := newCappedTailBuffer(32)
	_, _ = b.Write([]byte(strings.Repeat("A", 100)))
	_, _ = b.Write([]byte("TAIL_END"))
	out := b.String()
	if !strings.HasPrefix(out, "[stderr truncated] ") || !strings.HasSuffix(out, "TAIL_END") {
		t.Fatalf("unexpected capped buffer output: %q", out)
	}
	if len(b.buf) != 32 {
		t.Fatalf("expected internal buffer capped at 32 bytes, got %d", len(b.buf))
	}
}

func TestAgeEncryptionRoundTripPostgresAndMySQL(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fakePG := writeFakeDumpScript(t, dir, "fake-pg", `printf "CREATE TABLE users (id int);\n"`)
	fakeMy := writeFakeDumpScript(t, dir, "fake-my", `printf "CREATE TABLE orders (id int);\n"`)

	// 1. PostgreSQL plain_gzip + age
	pgSrc := NewPostgresWithAge(config.DatabaseConfig{
		Driver:       config.DBDriverPostgres,
		Host:         "127.0.0.1",
		Port:         5432,
		Name:         "app_db",
		User:         "postgres",
		PGDumpFormat: config.PGFormatPlainGzip,
		PGDumpBin:    fakePG,
	}, id.Recipient().String())
	if pgSrc.Extension() != ".sql.gz.age" {
		t.Fatalf("expected .sql.gz.age, got %q", pgSrc.Extension())
	}
	pgOut := filepath.Join(dir, "pg.sql.gz.age")
	if _, err := pgSrc.Dump(context.Background(), pgOut); err != nil {
		t.Fatalf("pg encrypted dump failed: %v", err)
	}
	encBytes, err := os.ReadFile(pgOut)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encBytes, []byte("CREATE TABLE")) {
		t.Fatalf("encrypted output contains plaintext SQL")
	}
	decReader, err := age.Decrypt(bytes.NewReader(encBytes), id)
	if err != nil {
		t.Fatalf("age.Decrypt failed: %v", err)
	}
	gr, err := gzip.NewReader(decReader)
	if err != nil {
		t.Fatalf("gzip.NewReader after decrypt failed: %v", err)
	}
	plainPG, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(plainPG) != "CREATE TABLE users (id int);\n" {
		t.Fatalf("unexpected decrypted pg dump: %q (err=%v)", string(plainPG), err)
	}

	// 2. PostgreSQL custom format + age (streams via stdout, never writes plaintext)
	pgCustom := NewPostgresWithAge(config.DatabaseConfig{
		Driver:       config.DBDriverPostgres,
		Host:         "127.0.0.1",
		Port:         5432,
		Name:         "app_db",
		User:         "postgres",
		PGDumpFormat: config.PGFormatCustom,
		PGDumpBin:    fakePG,
	}, id.Recipient().String())
	if pgCustom.Extension() != ".dump.age" {
		t.Fatalf("expected .dump.age, got %q", pgCustom.Extension())
	}
	customOut := filepath.Join(dir, "pg.dump.age")
	if _, err := pgCustom.Dump(context.Background(), customOut); err != nil {
		t.Fatalf("pg custom encrypted dump failed: %v", err)
	}
	customEnc, err := os.ReadFile(customOut)
	if err != nil {
		t.Fatal(err)
	}
	decCustom, err := age.Decrypt(bytes.NewReader(customEnc), id)
	if err != nil {
		t.Fatalf("age.Decrypt custom failed: %v", err)
	}
	plainCustom, err := io.ReadAll(decCustom)
	if err != nil || string(plainCustom) != "CREATE TABLE users (id int);\n" {
		t.Fatalf("unexpected decrypted custom dump: %q (err=%v)", string(plainCustom), err)
	}

	// 3. MySQL + age
	mySrc := NewMySQLWithAge(config.DatabaseConfig{
		Driver:       config.DBDriverMySQL,
		Host:         "127.0.0.1",
		Port:         3306,
		Name:         "shop_db",
		User:         "root",
		MySQLDumpBin: fakeMy,
	}, id.Recipient().String())
	if mySrc.Extension() != ".sql.gz.age" {
		t.Fatalf("expected .sql.gz.age for mysql, got %q", mySrc.Extension())
	}
	myOut := filepath.Join(dir, "my.sql.gz.age")
	if _, err := mySrc.Dump(context.Background(), myOut); err != nil {
		t.Fatalf("mysql encrypted dump failed: %v", err)
	}
	myEnc, err := os.ReadFile(myOut)
	if err != nil {
		t.Fatal(err)
	}
	decMy, err := age.Decrypt(bytes.NewReader(myEnc), id)
	if err != nil {
		t.Fatalf("age.Decrypt mysql failed: %v", err)
	}
	grMy, err := gzip.NewReader(decMy)
	if err != nil {
		t.Fatalf("gzip mysql failed: %v", err)
	}
	plainMy, err := io.ReadAll(grMy)
	_ = grMy.Close()
	if err != nil || string(plainMy) != "CREATE TABLE orders (id int);\n" {
		t.Fatalf("unexpected decrypted mysql dump: %q (err=%v)", string(plainMy), err)
	}
}
