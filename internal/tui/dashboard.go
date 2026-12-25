package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"tools-client-backup/internal/config"
)

type menuItem struct {
	id    string
	icon  string
	title string
	desc  string
}

type dashboardScreen int

const (
	screenMenu dashboardScreen = iota
	screenRun
	screenCheck
	screenAuth
	screenNotify
)

type dashboardModel struct {
	envFile    string
	loadedPath string
	cfg        *config.Config
	cfgErr     string
	cursor     int
	items      []menuItem
	screen     dashboardScreen
	width      int
	toast      string

	runM    *runModel
	checkM  *checkModel
	authM   *authModel
	notifyM *notifyModel
}

func newDashboardModel(envFile string) *dashboardModel {
	m := &dashboardModel{
		envFile: envFile,
		width:   86,
		items: []menuItem{
			{id: "run", icon: "⚡", title: "Jalankan Backup Sekarang", desc: "Dump DB, hitung urutan YYYY-MM-DD-NNN, upload, dan kirim laporan Discord"},
			{id: "check", icon: "🩺", title: "Cek Kesehatan & Koneksi", desc: "Validasi .env, koneksi DB (SELECT 1), akses Google Drive / R2, & cron"},
			{id: "auth", icon: "🔐", title: "Setup OAuth Google Drive", desc: "Wizard interaktif untuk ambil & simpan GDRIVE_REFRESH_TOKEN ke .env"},
			{id: "notify", icon: "🔔", title: "Tes Notifikasi Discord", desc: "Kirim contoh embed sukses/gagal + GIF ke channel Discord"},
			{id: "quit", icon: "👋", title: "Keluar", desc: "Tutup panel interaktif client-backup"},
		},
	}
	m.reloadConfig()
	return m
}

func (m *dashboardModel) reloadConfig() {
	getenv, loaded, err := config.LookupWithFile(m.envFile)
	m.loadedPath = loaded
	if err != nil {
		m.cfg = nil
		m.cfgErr = err.Error()
		return
	}
	cfg, err := config.LoadFromEnv(getenv)
	if err != nil {
		m.cfg = nil
		m.cfgErr = err.Error()
		return
	}
	m.cfg = &cfg
	m.cfgErr = ""
}

func (m *dashboardModel) Init() tea.Cmd {
	return nil
}

func (m *dashboardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		m.width = ws.Width
	}

	switch m.screen {
	case screenRun:
		updated, cmd := m.runM.Update(msg)
		m.runM = updated.(*runModel)
		if m.runM.exitBack {
			m.runM.waitCleanup(3 * time.Second)
			m.screen = screenMenu
			m.runM = nil
			return m, nil
		}
		return m, cmd

	case screenCheck:
		updated, cmd := m.checkM.Update(msg)
		m.checkM = updated.(*checkModel)
		if m.checkM.exitBack {
			m.screen = screenMenu
			m.checkM = nil
			m.reloadConfig()
			return m, nil
		}
		return m, cmd

	case screenAuth:
		updated, cmd := m.authM.Update(msg)
		m.authM = updated.(*authModel)
		if m.authM.exitBack {
			m.authM.stopCallbackServer()
			m.screen = screenMenu
			m.authM = nil
			m.reloadConfig()
			return m, nil
		}
		return m, cmd

	case screenNotify:
		updated, cmd := m.notifyM.Update(msg)
		m.notifyM = updated.(*notifyModel)
		if m.notifyM.exitBack {
			m.screen = screenMenu
			m.notifyM = nil
			return m, nil
		}
		return m, cmd
	}

	// Main menu handling.
	switch msg := msg.(type) {
	case tea.KeyMsg:
		m.toast = ""
		switch strings.ToLower(msg.String()) {
		case "ctrl+c", "q":
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			} else {
				m.cursor = len(m.items) - 1
			}
		case "down", "j":
			m.cursor = (m.cursor + 1) % len(m.items)
		case "r":
			m.reloadConfig()
			m.toast = "✔ Konfigurasi .env dimuat ulang."
		case "enter", " ":
			return m.activateSelection()
		}
	}
	return m, nil
}

func (m *dashboardModel) activateSelection() (tea.Model, tea.Cmd) {
	item := m.items[m.cursor]
	switch item.id {
	case "quit":
		return m, tea.Quit

	case "run":
		m.reloadConfig()
		if m.cfg == nil {
			m.toast = "⚠ Konfigurasi belum lengkap: " + m.cfgErr
			return m, nil
		}
		m.runM = newRunModel(*m.cfg, m.envFile, true)
		m.runM.width = m.width
		m.screen = screenRun
		return m, m.runM.Init()

	case "check":
		m.checkM = newCheckModel(m.envFile, true)
		m.checkM.width = m.width
		m.screen = screenCheck
		return m, m.checkM.Init()

	case "auth":
		getenv, loaded, err := config.LookupWithFile(m.envFile)
		if err != nil {
			m.toast = "⚠ Gagal baca env file: " + err.Error()
			return m, nil
		}
		gdCfg, err := config.LoadGDriveAuthConfig(getenv)
		if err != nil {
			m.toast = "⚠ " + err.Error()
			return m, nil
		}
		targetEnv := m.envFile
		if targetEnv == "" {
			targetEnv = loaded
		}
		m.authM = newAuthModel(AuthGDriveOptions{
			ClientID:     gdCfg.ClientID,
			ClientSecret: gdCfg.ClientSecret,
			Scope:        gdCfg.Scope,
			EnvFilePath:  targetEnv,
			Port:         8085,
			Embedded:     true,
		})
		m.authM.width = m.width
		m.screen = screenAuth
		return m, m.authM.Init()

	case "notify":
		m.reloadConfig()
		if m.cfg == nil {
			m.toast = "⚠ Konfigurasi belum lengkap: " + m.cfgErr
			return m, nil
		}
		m.notifyM = newNotifyModel(*m.cfg, false, true)
		m.notifyM.width = m.width
		m.screen = screenNotify
		return m, m.notifyM.Init()
	}
	return m, nil
}

func (m *dashboardModel) View() string {
	switch m.screen {
	case screenRun:
		return m.runM.View()
	case screenCheck:
		return m.checkM.View()
	case screenAuth:
		return m.authM.View()
	case screenNotify:
		return m.notifyM.View()
	}

	boxWidth := clampWidth(m.width)
	var b strings.Builder

	b.WriteString(renderHeader("client-backup", "Auto Database Backup · PostgreSQL & MySQL · Google Drive & Cloudflare R2"))
	b.WriteString("\n\n")

	// Status card
	if m.cfg != nil {
		envLabel := m.loadedPath
		if envLabel == "" {
			envLabel = "process env"
		}
		statusLines := []string{
			kvLine("Proyek", fmt.Sprintf("%s (%s)", m.cfg.AppName, m.cfg.Environment)),
			kvLine("Database", fmt.Sprintf("%s · %s", m.cfg.DB.Driver, m.cfg.DB.DisplayTarget())),
			kvLine("Storage", strings.ToUpper(m.cfg.StorageMode)+" · jadwal "+m.cfg.Schedule),
			kvLine("Config", envLabel),
		}
		b.WriteString(cardStyle.Width(boxWidth).Render(strings.Join(statusLines, "\n")))
	} else {
		warnLines := []string{
			badgeWarn + "  " + valueStyle.Render("Konfigurasi .env belum lengkap"),
			mutedStyle.Render(m.cfgErr),
			mutedStyle.Render("Tip: jika sedang setup Google Drive pertama kali, langsung pilih menu Setup OAuth di bawah."),
		}
		b.WriteString(warnCardStyle.Width(boxWidth).Render(strings.Join(warnLines, "\n")))
	}
	b.WriteString("\n\n")

	// Interactive menu
	selectedStyle := lipgloss.NewStyle().
		Foreground(colorCyan).
		Bold(true)

	var menuRows []string
	for i, it := range m.items {
		cursor := "  "
		title := valueStyle.Render(it.icon + " " + it.title)
		if i == m.cursor {
			cursor = selectedStyle.Render("▸ ")
			title = selectedStyle.Render(it.icon + " " + it.title)
		}
		menuRows = append(menuRows, fmt.Sprintf("%s%s\n    %s", cursor, title, mutedStyle.Render(it.desc)))
	}

	b.WriteString(activeCardStyle.Width(boxWidth).Render(strings.Join(menuRows, "\n\n")))
	if m.toast != "" {
		b.WriteString("\n\n" + valueStyle.Render(m.toast))
	}
	b.WriteString("\n\n")
	b.WriteString(renderKeyHints("↑/↓", "pilih", "enter", "jalankan", "r", "muat ulang .env", "q", "keluar"))
	b.WriteString("\n")
	return b.String()
}

// RunDashboard launches the main interactive TUI control panel.
func RunDashboard(envFile string) (int, error) {
	m := newDashboardModel(envFile)
	p := tea.NewProgram(m)
	finalModel, err := p.Run()
	if dm, ok := finalModel.(*dashboardModel); ok && dm != nil {
		if dm.runM != nil {
			dm.runM.waitCleanup(5 * time.Second)
		}
		if dm.authM != nil {
			dm.authM.stopCallbackServer()
		}
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}
