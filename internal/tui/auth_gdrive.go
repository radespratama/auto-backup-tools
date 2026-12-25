package tui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/oauth2"

	"tools-client-backup/internal/config"
	"tools-client-backup/internal/storage"
)

// AuthGDriveOptions controls the interactive Google Drive OAuth wizard.
type AuthGDriveOptions struct {
	ClientID     string
	ClientSecret string
	Scope        string
	EnvFilePath  string
	Port         int
	ManualMode   bool
	Embedded     bool // True when launched from Dashboard (Esc returns to menu)
}

type authStage int

const (
	authStageWaiting authStage = iota
	authStageManual
	authStageExchanging
	authStageDone
	authStageError
)

type authCallbackMsg struct {
	code string
	err  error
}

type authExchangeMsg struct {
	refreshToken string
	err          error
}

type authToastMsg struct {
	text string
}

type authModel struct {
	opts         AuthGDriveOptions
	stage        authStage
	state        string
	verifier     string
	redirectURL  string
	authURL      string
	oauthCfg     *oauth2.Config
	spinner      spinner.Model
	input        textinput.Model
	startedAt    time.Time
	width        int
	toast        string
	refreshToken string
	revealToken  bool
	savedToEnv   bool
	errMsg       string

	ctx      context.Context
	cancel   context.CancelFunc
	server   *http.Server
	codeCh   chan authCallbackMsg
	exitBack bool
}

func maskSecret(s string) string {
	if len(s) <= 10 {
		return strings.Repeat("*", len(s))
	}
	return s[:6] + strings.Repeat("*", 12) + s[len(s)-4:]
}

func newAuthModel(opts AuthGDriveOptions) *authModel {
	if opts.Port <= 0 {
		opts.Port = 8085
	}
	stateBytes := make([]byte, 16)
	_, _ = rand.Read(stateBytes)
	state := hex.EncodeToString(stateBytes)
	verifier := oauth2.GenerateVerifier()

	redirectURL := fmt.Sprintf("http://127.0.0.1:%d/callback", opts.Port)
	oauthCfg := storage.BuildGDriveOAuthConfigWithScope(opts.ClientID, opts.ClientSecret, redirectURL, opts.Scope)
	authURL := oauthCfg.AuthCodeURL(
		state,
		oauth2.AccessTypeOffline,
		oauth2.ApprovalForce,
		oauth2.S256ChallengeOption(verifier),
	)

	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = subBannerStyle

	ti := textinput.New()
	ti.Placeholder = "Paste URL http://127.0.0.1:8085/callback?code=... atau kode OAuth di sini"
	ti.CharLimit = 2048
	ti.Width = 64

	stage := authStageWaiting
	if opts.ManualMode {
		stage = authStageManual
		ti.Focus()
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &authModel{
		opts:        opts,
		stage:       stage,
		state:       state,
		verifier:    verifier,
		redirectURL: redirectURL,
		authURL:     authURL,
		oauthCfg:    oauthCfg,
		spinner:     sp,
		input:       ti,
		startedAt:   time.Now(),
		width:       84,
		ctx:         ctx,
		cancel:      cancel,
		codeCh:      make(chan authCallbackMsg, 1),
	}
}

func (m *authModel) startCallbackServer() error {
	if m.server != nil {
		return nil
	}
	addr := fmt.Sprintf("127.0.0.1:%d", m.opts.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		// Ignore stray or cross-origin localhost hits with mismatched state so they
		// cannot abort an active OAuth session.
		if r.URL.Query().Get("state") != m.state {
			http.Error(w, "State OAuth tidak cocok", http.StatusBadRequest)
			return
		}
		if errMsg := r.URL.Query().Get("error"); errMsg != "" {
			http.Error(w, "OAuth dibatalkan: "+errMsg, http.StatusBadRequest)
			m.pushCode(authCallbackMsg{err: fmt.Errorf("google mengembalikan error: %s", errMsg)})
			return
		}
		code := strings.TrimSpace(r.URL.Query().Get("code"))
		if code == "" {
			http.Error(w, "Parameter code kosong", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><html><body style="font-family:sans-serif;text-align:center;padding:48px;background:#0f172a;color:#f8fafc"><h2>✅ OAuth Berhasil!</h2><p>Tab ini sudah boleh ditutup — kembali ke terminal <b>client-backup</b> kamu.</p></body></html>`)
		m.pushCode(authCallbackMsg{code: code})
	})

	m.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := m.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			m.pushCode(authCallbackMsg{err: err})
		}
	}()
	return nil
}

func (m *authModel) pushCode(msg authCallbackMsg) {
	select {
	case m.codeCh <- msg:
	default:
	}
}

func (m *authModel) stopCallbackServer() {
	if m.cancel != nil {
		m.cancel()
	}
	if m.server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = m.server.Shutdown(ctx)
	m.server = nil
}

func (m *authModel) waitForCodeCmd() tea.Cmd {
	return func() tea.Msg {
		select {
		case msg := <-m.codeCh:
			return msg
		case <-m.ctx.Done():
			return nil
		}
	}
}

func (m *authModel) exchangeCodeCmd(code string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, 30*time.Second)
		defer cancel()
		tok, err := m.oauthCfg.Exchange(ctx, code, oauth2.VerifierOption(m.verifier))
		if err != nil {
			return authExchangeMsg{err: err}
		}
		if tok.RefreshToken == "" {
			return authExchangeMsg{err: errors.New("Google tidak mengembalikan refresh_token. Cabut dulu akses app di myaccount.google.com/permissions lalu ulangi")}
		}
		return authExchangeMsg{refreshToken: tok.RefreshToken}
	}
}

func (m *authModel) Init() tea.Cmd {
	cmds := []tea.Cmd{m.spinner.Tick}
	if m.stage == authStageWaiting {
		if err := m.startCallbackServer(); err != nil {
			// Fall back smoothly to manual paste if port is busy.
			m.stage = authStageManual
			m.input.Focus()
			m.toast = fmt.Sprintf("Port %d sibuk (%v) — otomatis beralih ke mode manual", m.opts.Port, err)
			cmds = append(cmds, textinput.Blink)
		} else {
			cmds = append(cmds, m.waitForCodeCmd())
		}
	} else if m.stage == authStageManual {
		cmds = append(cmds, textinput.Blink)
	}
	return tea.Batch(cmds...)
}

func extractOAuthCodeInput(raw, expectedState string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("input kosong — paste URL redirect atau nilai parameter code")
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
			return "", errors.New("state OAuth tidak cocok — pastikan URL berasal dari sesi ini")
		}
		code := strings.TrimSpace(parsed.Query().Get("code"))
		if code == "" {
			return "", errors.New("parameter 'code' tidak ditemukan di URL")
		}
		return code, nil
	}
	return raw, nil
}

func (m *authModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		w := clampWidth(m.width) - 8
		if w > 30 {
			m.input.Width = w
		}
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case authToastMsg:
		m.toast = msg.text
		return m, nil

	case authCallbackMsg:
		if m.server != nil {
			shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = m.server.Shutdown(shutCtx)
			cancel()
			m.server = nil
		}
		if msg.err != nil {
			m.stage = authStageError
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.stage = authStageExchanging
		m.toast = "Callback diterima! Menukar kode OAuth dengan refresh token..."
		return m, m.exchangeCodeCmd(msg.code)

	case authExchangeMsg:
		if msg.err != nil {
			m.stage = authStageError
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.stage = authStageDone
		m.refreshToken = msg.refreshToken
		m.toast = ""
		return m, nil

	case tea.KeyMsg:
		switch m.stage {
		case authStageManual:
			switch msg.String() {
			case "ctrl+c":
				m.stopCallbackServer()
				return m, tea.Quit
			case "esc":
				if m.opts.Embedded {
					m.stopCallbackServer()
					m.exitBack = true
					return m, nil
				}
				m.stopCallbackServer()
				return m, tea.Quit
			case "enter":
				code, err := extractOAuthCodeInput(m.input.Value(), m.state)
				if err != nil {
					m.toast = "⚠ " + err.Error()
					return m, nil
				}
				if m.server != nil {
					shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					_ = m.server.Shutdown(shutCtx)
					cancel()
					m.server = nil
				}
				m.stage = authStageExchanging
				m.toast = "Menukar authorization code..."
				return m, m.exchangeCodeCmd(code)
			default:
				var cmd tea.Cmd
				m.input, cmd = m.input.Update(msg)
				return m, cmd
			}

		case authStageWaiting:
			switch strings.ToLower(msg.String()) {
			case "ctrl+c":
				m.stopCallbackServer()
				return m, tea.Quit
			case "q", "esc":
				m.stopCallbackServer()
				if m.opts.Embedded {
					m.exitBack = true
					return m, nil
				}
				return m, tea.Quit
			case "o":
				if err := openBrowser(m.authURL); err != nil {
					m.toast = "⚠ " + err.Error()
				} else {
					m.toast = "✔ Browser dibuka! Klik Allow di Google lalu kembali ke sini."
				}
				return m, nil
			case "v":
				m.revealToken = !m.revealToken
				return m, nil
			case "c":
				if err := copyClipboard(m.authURL); err != nil {
					m.toast = "⚠ " + err.Error()
				} else {
					m.toast = "✔ URL OAuth disalin ke clipboard!"
				}
				return m, nil
			case "m":
				m.stage = authStageManual
				m.input.Focus()
				m.toast = "Mode manual aktif — paste URL redirect atau kode OAuth lalu tekan Enter."
				return m, textinput.Blink
			}

		case authStageDone:
			switch strings.ToLower(msg.String()) {
			case "ctrl+c":
				return m, tea.Quit
			case "q", "enter", "esc":
				if m.opts.Embedded {
					m.exitBack = true
					return m, nil
				}
				return m, tea.Quit
			case "s":
				target := m.opts.EnvFilePath
				if target == "" {
					target = ".env"
				}
				if err := config.UpsertEnvKey(target, "GDRIVE_REFRESH_TOKEN", m.refreshToken); err != nil {
					m.toast = "⚠ Gagal menyimpan ke " + target + ": " + err.Error()
				} else {
					m.savedToEnv = true
					m.toast = fmt.Sprintf("✔ GDRIVE_REFRESH_TOKEN tersimpan ke %s (chmod 600)!", target)
				}
				return m, nil
			case "v":
				m.revealToken = !m.revealToken
				return m, nil
			case "c":
				if err := copyClipboard("GDRIVE_REFRESH_TOKEN=" + m.refreshToken); err != nil {
					m.toast = "⚠ " + err.Error()
				} else {
					m.toast = "✔ Baris GDRIVE_REFRESH_TOKEN=... disalin ke clipboard!"
				}
				return m, nil
			}

		case authStageExchanging:
			switch strings.ToLower(msg.String()) {
			case "ctrl+c":
				m.stopCallbackServer()
				return m, tea.Quit
			case "q", "esc":
				m.stopCallbackServer()
				if m.opts.Embedded {
					m.exitBack = true
					return m, nil
				}
				return m, tea.Quit
			}

		case authStageError:
			switch strings.ToLower(msg.String()) {
			case "ctrl+c":
				return m, tea.Quit
			case "q", "enter", "esc":
				if m.opts.Embedded {
					m.exitBack = true
					return m, nil
				}
				return m, tea.Quit
			}
		}
	}

	return m, nil
}

func (m *authModel) View() string {
	boxWidth := clampWidth(m.width)
	innerWidth := boxWidth - 8
	if innerWidth < 30 {
		innerWidth = 30
	}

	var b strings.Builder
	b.WriteString(renderHeader("Google Drive OAuth Wizard", "Ambil GDRIVE_REFRESH_TOKEN tanpa ribet copy-paste curl"))
	b.WriteString("\n\n")

	switch m.stage {
	case authStageWaiting, authStageManual:
		stepBody := strings.Join([]string{
			subBannerStyle.Render("Langkah 1 · Login dengan akun Google khusus backup"),
			mutedStyle.Render("Buka URL berikut di browser (atau tekan [o] untuk langsung membuka):"),
			"",
			urlBoxStyle.Width(innerWidth).Render(wrapHard(m.authURL, innerWidth-4)),
			"",
		}, "\n")

		if m.stage == authStageWaiting {
			elapsed := time.Since(m.startedAt).Round(time.Second)
			stepBody += fmt.Sprintf("%s Menunggu callback di %s  %s",
				m.spinner.View(),
				valueStyle.Render(m.redirectURL),
				mutedStyle.Render(fmt.Sprintf("(%s)", elapsed)),
			)
		} else {
			stepBody += subBannerStyle.Render("Langkah 2 · Paste URL redirect atau kode OAuth") + "\n" +
				mutedStyle.Render("Halaman 'can't be reached' di browser itu normal pada VPS headless.") + "\n\n" +
				m.input.View()
		}

		if m.toast != "" {
			stepBody += "\n\n" + valueStyle.Render(m.toast)
		}

		b.WriteString(activeCardStyle.Width(boxWidth).Render(stepBody))
		b.WriteString("\n\n")
		if m.stage == authStageWaiting {
			if m.opts.Embedded {
				b.WriteString(renderKeyHints("o", "buka browser", "c", "salin URL", "m", "mode manual paste", "q/esc", "kembali ke menu", "ctrl+c", "keluar"))
			} else {
				b.WriteString(renderKeyHints("o", "buka browser", "c", "salin URL", "m", "mode manual paste", "q/esc", "batal"))
			}
		} else {
			if m.opts.Embedded {
				b.WriteString(renderKeyHints("enter", "tukar kode", "esc", "kembali ke menu", "ctrl+c", "keluar"))
			} else {
				b.WriteString(renderKeyHints("enter", "tukar kode", "esc", "batal"))
			}
		}

	case authStageExchanging:
		body := fmt.Sprintf("%s %s", m.spinner.View(), valueStyle.Render("Menghubungi Google OAuth untuk mengambil refresh token..."))
		b.WriteString(activeCardStyle.Width(boxWidth).Render(body))

	case authStageDone:
		target := m.opts.EnvFilePath
		if target == "" {
			target = ".env"
		}
		displayToken := "GDRIVE_REFRESH_TOKEN=" + maskSecret(m.refreshToken) + "  (tekan [v] untuk tampilkan)"
		if m.revealToken {
			displayToken = "GDRIVE_REFRESH_TOKEN=" + m.refreshToken
		}
		lines := []string{
			badgeOK + "  " + valueStyle.Render("OAuth Google Drive berhasil!"),
			mutedStyle.Render("Refresh token siap dipakai buat shift ronda backup tiap jam 00:00."),
			"",
			urlBoxStyle.Width(innerWidth).Render(wrapHard(displayToken, innerWidth-4)),
		}
		if m.savedToEnv {
			lines = append(lines, "", badgeOK+"  "+valueStyle.Render("Sudah tersimpan otomatis ke "+target+" (chmod 600)"))
		} else if m.toast != "" {
			lines = append(lines, "", valueStyle.Render(m.toast))
		} else {
			lines = append(lines, "", mutedStyle.Render("Tekan [s] untuk langsung menulis baris di atas ke "+target+" (chmod 600)."))
		}

		b.WriteString(successCardStyle.Width(boxWidth).Render(strings.Join(lines, "\n")))
		b.WriteString("\n\n")
		hints := []string{"s", "simpan ke " + target, "v", "tampil/sembunyi", "c", "salin token", "enter", "selesai"}
		if m.opts.Embedded {
			hints = []string{"s", "simpan ke " + target, "v", "tampil/sembunyi", "c", "salin token", "esc", "kembali ke menu"}
		}
		b.WriteString(renderKeyHints(hints...))

	case authStageError:
		lines := []string{
			badgeFail + "  " + valueStyle.Render("OAuth Google Drive gagal"),
			"",
			m.errMsg,
		}
		b.WriteString(errorCardStyle.Width(boxWidth).Render(strings.Join(lines, "\n")))
		b.WriteString("\n\n")
		b.WriteString(renderKeyHints("enter", "tutup"))
	}

	b.WriteString("\n")
	return b.String()
}

// RunAuthGDrive launches the standalone interactive Google Drive OAuth wizard.
func RunAuthGDrive(opts AuthGDriveOptions) (int, error) {
	m := newAuthModel(opts)
	defer m.stopCallbackServer()

	p := tea.NewProgram(m)
	finalModel, err := p.Run()
	if err != nil {
		return 1, err
	}
	res := finalModel.(*authModel)
	if res.stage == authStageError {
		return 1, errors.New(res.errMsg)
	}
	if res.stage != authStageDone {
		return 1, nil
	}
	return 0, nil
}
