package tui

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"tools-client-backup/internal/backup"
	"tools-client-backup/internal/config"
)

func TestAuthModelManualPasteAndSaveToEnv(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("GDRIVE_CLIENT_ID=cid\nGDRIVE_REFRESH_TOKEN=\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := newAuthModel(AuthGDriveOptions{
		ClientID:     "cid",
		ClientSecret: "csec",
		EnvFilePath:  envPath,
		Port:         8085,
		ManualMode:   true,
	})

	view := m.View()
	if !strings.Contains(view, "Google Drive OAuth Wizard") || !strings.Contains(view, "accounts.google.com") {
		t.Fatalf("expected OAuth URL in initial view, got:\n%s", view)
	}

	// Simulate successful token exchange.
	updated, _ := m.Update(authExchangeMsg{refreshToken: "1//super-refresh-token"})
	m = updated.(*authModel)
	if m.stage != authStageDone {
		t.Fatalf("expected authStageDone, got %v", m.stage)
	}

	doneView := m.View()
	if strings.Contains(doneView, "1//super-refresh-token") {
		t.Fatalf("expected refresh token masked by default in done view, got:\n%s", doneView)
	}

	// Press 'v' to reveal full token.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'v'}})
	m = updated.(*authModel)
	if !strings.Contains(m.View(), "GDRIVE_REFRESH_TOKEN=1//super-refresh-token") {
		t.Fatalf("expected full token after pressing 'v', got:\n%s", m.View())
	}

	// Press 's' to save directly into .env.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	m = updated.(*authModel)
	if !m.savedToEnv {
		t.Fatalf("expected savedToEnv=true after pressing 's', toast=%q", m.toast)
	}

	parsed, err := config.ParseEnvFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if parsed["GDRIVE_REFRESH_TOKEN"] != "1//super-refresh-token" {
		t.Fatalf("expected saved refresh token in .env, got %q", parsed["GDRIVE_REFRESH_TOKEN"])
	}
}

func TestRunModelProgressAndCompletionView(t *testing.T) {
	cfg := config.Config{
		AppName:       "MTC Engine",
		Environment:   "production",
		StorageMode:   "gdrive",
		RetentionDays: 14,
		DB: config.DatabaseConfig{
			Driver: "postgres",
			Host:   "127.0.0.1",
			Port:   5432,
			Name:   "mtc_prod",
		},
	}

	m := newRunModel(cfg, ".env", false)
	m.Update(runProgressMsg{Stage: "dump", Status: backup.StageDone, Detail: "12.4 MB · sha256:abcdef123456"})
	m.Update(runDoneMsg{
		res: backup.RunResult{
			Filename:       "2026-12-25-001.sql.gz",
			SizeBytes:      12_400_000,
			SHA256:         "abcdef1234567890abcdef",
			RemoteLocation: "https://drive.google.com/file/d/xyz/view",
			Duration:       5 * time.Second,
			PrunedCount:    2,
		},
	})

	out := m.View()
	for _, want := range []string{"Backup Runner", "2026-12-25-001.sql.gz", "Backup aman sentosa!"} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in run view, got:\n%s", want, out)
		}
	}
}

func TestDashboardNavigation(t *testing.T) {
	m := newDashboardModel("")
	if m.cursor != 0 {
		t.Fatalf("expected initial cursor 0, got %d", m.cursor)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.cursor != 1 {
		t.Fatalf("expected cursor 1 after KeyDown, got %d", m.cursor)
	}
	view := m.View()
	if !strings.Contains(view, "client-backup") || !strings.Contains(view, "Setup OAuth Google Drive") {
		t.Fatalf("unexpected dashboard view:\n%s", view)
	}
}

func TestCheckAndRunCancelImmediatelyOnCtrlC(t *testing.T) {
	cm := newCheckModel("", true)
	cmd := cm.nextMsgCmd()

	done := make(chan struct{})
	go func() {
		_ = cmd()
		close(done)
	}()

	_, quitCmd := cm.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if quitCmd == nil {
		t.Fatalf("expected tea.Quit command on Ctrl+C")
	}

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("check nextMsgCmd stayed blocked after Ctrl+C")
	}

	rm := newRunModel(config.Config{}, "", true)
	rCmd := rm.nextEventCmd()
	rDone := make(chan struct{})
	go func() {
		_ = rCmd()
		close(rDone)
	}()

	_, rQuit := rm.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if rQuit == nil {
		t.Fatalf("expected tea.Quit command on Ctrl+C in runModel")
	}

	select {
	case <-rDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("run nextEventCmd stayed blocked after Ctrl+C")
	}
}

func TestEmbeddedAuthQReturnsToMenuInsteadOfQuit(t *testing.T) {
	am := newAuthModel(AuthGDriveOptions{
		ClientID:     "cid",
		ClientSecret: "csec",
		Port:         8085,
		Embedded:     true,
	})
	waitCmd := am.waitForCodeCmd()
	waitDone := make(chan struct{})
	go func() {
		_ = waitCmd()
		close(waitDone)
	}()

	_, cmd := am.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if cmd != nil {
		t.Fatalf("expected nil cmd (return to menu, not tea.Quit) when pressing q in embedded auth")
	}
	if !am.exitBack {
		t.Fatalf("expected exitBack=true when pressing q in embedded auth")
	}

	select {
	case <-waitDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("auth waitForCodeCmd stayed blocked after pressing q")
	}
}

func TestAuthCallbackIgnoresStrayInvalidStateRequest(t *testing.T) {
	// Pick a free loopback port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	am := newAuthModel(AuthGDriveOptions{
		ClientID:     "cid",
		ClientSecret: "csec",
		Port:         port,
	})
	defer am.stopCallbackServer()
	if err := am.startCallbackServer(); err != nil {
		t.Fatalf("startCallbackServer failed: %v", err)
	}

	// 1. Stray request with wrong state must get HTTP 400 and NOT abort the session.
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?state=wrong&code=bad", port))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on wrong state, got %d", resp.StatusCode)
	}
	select {
	case msg := <-am.codeCh:
		t.Fatalf("stray invalid-state request aborted OAuth session with: %+v", msg)
	default:
	}

	// 2. Valid state request still succeeds afterwards.
	resp2, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?state=%s&code=good-code", port, am.state))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid callback, got %d", resp2.StatusCode)
	}
	select {
	case msg := <-am.codeCh:
		if msg.err != nil || msg.code != "good-code" {
			t.Fatalf("unexpected callback msg: %+v", msg)
		}
	case <-time.After(time.Second):
		t.Fatalf("did not receive valid callback code")
	}
}

func TestRunModelWaitCleanupWaitsForGoroutineExit(t *testing.T) {
	rm := newRunModel(config.Config{}, "", false)
	rm.started = true
	cleaned := false
	go func() {
		defer close(rm.doneCh)
		<-rm.ctx.Done()
		time.Sleep(30 * time.Millisecond)
		cleaned = true
	}()

	rm.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if !rm.cancelled {
		t.Fatalf("expected cancelled=true after Ctrl+C")
	}
	rm.waitCleanup(time.Second)
	if !cleaned {
		t.Fatalf("waitCleanup returned before runner goroutine finished cleanup")
	}
}
