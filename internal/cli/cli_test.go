package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

func TestExtractOAuthCode(t *testing.T) {
	code, err := extractOAuthCode("http://127.0.0.1:8085/callback?state=abc&code=4/0AX-test", "abc")
	if err != nil || code != "4/0AX-test" {
		t.Fatalf("unexpected code=%q err=%v", code, err)
	}

	code, err = extractOAuthCode("raw-code-123", "abc")
	if err != nil || code != "raw-code-123" {
		t.Fatalf("unexpected raw code=%q err=%v", code, err)
	}

	if _, err := extractOAuthCode("http://127.0.0.1:8085/callback?state=wrong&code=x", "abc"); err == nil {
		t.Fatalf("expected state mismatch error")
	}
}

func TestPrintUsageIncludesCoreCommands(t *testing.T) {
	var buf bytes.Buffer
	PrintUsage(&buf)
	out := buf.String()
	for _, cmd := range []string{"run", "daemon", "check", "auth gdrive", "keygen", "test-notify"} {
		if !strings.Contains(out, cmd) {
			t.Fatalf("usage missing command %q", cmd)
		}
	}
}

func TestRunKeygenCreatesValidKeypairWith0600File(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "backup.key")
	var stdout, stderr bytes.Buffer
	code := RunKeygen([]string{"-out", keyFile}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("RunKeygen failed (code=%d): %s", code, stderr.String())
	}

	info, err := os.Stat(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 key file, got %04o", info.Mode().Perm())
	}

	f, err := os.Open(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ids, err := age.ParseIdentities(f)
	if err != nil || len(ids) != 1 {
		t.Fatalf("key file does not contain valid age identity: err=%v count=%d", err, len(ids))
	}

	if !strings.Contains(stdout.String(), "BACKUP_AGE_RECIPIENT=age1") {
		t.Fatalf("expected public key in stdout, got:\n%s", stdout.String())
	}
}
