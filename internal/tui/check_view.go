package tui

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"tools-client-backup/internal/config"
	"tools-client-backup/internal/scheduler"
	"tools-client-backup/internal/source"
	"tools-client-backup/internal/storage"
)

type checkItem struct {
	key    string
	label  string
	state  string // "pending", "running", "ok", "fail"
	detail string
}

type checkUpdateMsg struct {
	key    string
	state  string
	detail string
}

type checkDoneMsg struct {
	failed int
}

type checkModel struct {
	envFile  string
	embedded bool
	items    []checkItem
	spinner  spinner.Model
	width    int

	ctx      context.Context
	cancel   context.CancelFunc
	eventCh  chan tea.Msg
	done     bool
	failed   int
	exitBack bool
}

func newCheckModel(envFile string, embedded bool) *checkModel {
	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = subBannerStyle
	ctx, cancel := context.WithCancel(context.Background())

	return &checkModel{
		envFile:  envFile,
		embedded: embedded,
		spinner:  sp,
		width:    84,
		ctx:      ctx,
		cancel:   cancel,
		eventCh:  make(chan tea.Msg, 32),
		items: []checkItem{
			{key: "config", label: "Konfigurasi .env", state: "pending"},
			{key: "schedule", label: "Jadwal Cron", state: "pending"},
			{key: "work-dir", label: "Workspace Temp", state: "pending"},
			{key: "database", label: "Koneksi Database", state: "pending"},
			{key: "storage", label: "Akses Storage", state: "pending"},
			{key: "encryption", label: "Enkripsi Backup", state: "pending"},
			{key: "retention", label: "Retention", state: "pending"},
			{key: "discord", label: "Discord Webhook", state: "pending"},
		},
	}
}

func (m *checkModel) sendEvent(msg tea.Msg) {
	select {
	case m.eventCh <- msg:
	case <-m.ctx.Done():
	}
}

func (m *checkModel) runChecks() {
	go func() {
		emit := func(key, state, detail string) {
			m.sendEvent(checkUpdateMsg{key: key, state: state, detail: detail})
		}

		emit("config", "running", "Membaca & memvalidasi .env...")
		getenv, loadedPath, err := config.LookupWithFile(m.envFile)
		if err != nil {
			emit("config", "fail", err.Error())
			m.sendEvent(checkDoneMsg{failed: 1})
			return
		}
		cfg, err := config.LoadFromEnv(getenv)
		if err != nil {
			emit("config", "fail", err.Error())
			m.sendEvent(checkDoneMsg{failed: 1})
			return
		}
		cfgInfo := fmt.Sprintf("app=%q env=%s mode=%s db=%s", cfg.AppName, cfg.Environment, cfg.StorageMode, cfg.DB.Driver)
		if loadedPath != "" {
			cfgInfo += " (" + loadedPath + ")"
		}
		emit("config", "ok", cfgInfo)

		failed := 0

		emit("schedule", "running", "Memvalidasi ekspresi cron...")
		if sched, err := scheduler.ValidateSchedule(cfg.Schedule); err != nil {
			emit("schedule", "fail", err.Error())
			failed++
		} else {
			nextRun := sched.Next(time.Now().In(cfg.Location))
			emit("schedule", "ok", fmt.Sprintf("%q -> berikutnya %s", cfg.Schedule, nextRun.Format("2006-01-02 15:04 MST")))
		}

		emit("work-dir", "running", "Mengecek izin tulis temp...")
		probeDir, err := os.MkdirTemp(cfg.WorkDir, "client-backup-check-*")
		if err != nil {
			emit("work-dir", "fail", err.Error())
			failed++
		} else {
			_ = os.RemoveAll(probeDir)
			dirLabel := cfg.WorkDir
			if dirLabel == "" {
				dirLabel = os.TempDir()
			}
			emit("work-dir", "ok", dirLabel+" (writable)")
		}

		if m.ctx.Err() != nil {
			return
		}

		ctx, cancel := context.WithTimeout(m.ctx, 20*time.Second)
		defer cancel()

		emit("database", "running", fmt.Sprintf("Mengecek binary & koneksi %s (%s)...", cfg.DB.Driver, cfg.DB.DisplayTarget()))
		src, err := source.NewFromConfig(cfg.DB, cfg.AgeRecipient)
		if err != nil {
			emit("database", "fail", err.Error())
			failed++
		} else if err := src.Check(ctx); err != nil {
			emit("database", "fail", err.Error())
			failed++
		} else {
			emit("database", "ok", fmt.Sprintf("%s reachable · %s (ext=%s)", src.Engine(), src.Name(), src.Extension()))
		}

		if m.ctx.Err() != nil {
			return
		}

		emit("storage", "running", fmt.Sprintf("Menguji koneksi mode %s...", cfg.StorageMode))
		dest, err := storage.NewFromConfig(ctx, cfg)
		if err != nil {
			emit("storage", "fail", err.Error())
			failed++
		} else if err := dest.Check(ctx); err != nil {
			emit("storage", "fail", err.Error())
			failed++
		} else {
			emit("storage", "ok", dest.TargetSummary())
		}

		if cfg.AgeRecipient != "" {
			emit("encryption", "ok", "Aktif (age X25519 client-side)")
		} else {
			emit("encryption", "ok", "Nonaktif (plaintext — jalankan 'client-backup keygen')")
		}

		if cfg.RetentionDays > 0 {
			emit("retention", "ok", fmt.Sprintf("Simpan %d hari terakhir (min_keep=%d)", cfg.RetentionDays, cfg.RetentionMinKeep))
		} else {
			emit("retention", "ok", "Nonaktif (simpan selamanya)")
		}

		if cfg.Discord.WebhookURL != "" {
			emit("discord", "ok", fmt.Sprintf("Aktif (notify_success=%v, cooldown=%s)", cfg.Discord.NotifySuccess, cfg.Discord.AlertCooldown))
		} else {
			emit("discord", "ok", "Nonaktif (DISCORD_WEBHOOK_URL kosong)")
		}

		m.sendEvent(checkDoneMsg{failed: failed})
	}()
}

func (m *checkModel) nextMsgCmd() tea.Cmd {
	return func() tea.Msg {
		select {
		case msg := <-m.eventCh:
			return msg
		case <-m.ctx.Done():
			return nil
		}
	}
}

func (m *checkModel) Init() tea.Cmd {
	m.runChecks()
	return tea.Batch(m.spinner.Tick, m.nextMsgCmd())
}

func (m *checkModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		return m, nil
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	case checkUpdateMsg:
		for i := range m.items {
			if m.items[i].key == msg.key {
				m.items[i].state = msg.state
				m.items[i].detail = msg.detail
				break
			}
		}
		return m, m.nextMsgCmd()
	case checkDoneMsg:
		m.done = true
		m.failed = msg.failed
		return m, nil
	case tea.KeyMsg:
		switch strings.ToLower(msg.String()) {
		case "ctrl+c":
			m.cancel()
			return m, tea.Quit
		case "q", "esc":
			m.cancel()
			if m.embedded {
				m.exitBack = true
				return m, nil
			}
			return m, tea.Quit
		case "enter":
			if m.done {
				m.cancel()
				if m.embedded {
					m.exitBack = true
					return m, nil
				}
				return m, tea.Quit
			}
		}
	}
	return m, nil
}

func (m *checkModel) View() string {
	boxWidth := clampWidth(m.width)
	var b strings.Builder

	b.WriteString(renderHeader("Preflight Health Check", "Pastikan DB, storage, jadwal, dan Discord sehat sebelum jam 00:00"))
	b.WriteString("\n\n")

	var rows []string
	for _, it := range m.items {
		var badge string
		switch it.state {
		case "running":
			badge = m.spinner.View() + " " + badgeRun
		case "ok":
			badge = "  " + badgeOK
		case "fail":
			badge = "  " + badgeFail
		default:
			badge = badgeWait
		}
		detail := mutedStyle.Render("menunggu...")
		if it.detail != "" {
			detail = it.detail
		}
		rows = append(rows, fmt.Sprintf("%s  %s %s", badge, valueStyle.Width(18).Render(it.label), detail))
	}

	b.WriteString(cardStyle.Width(boxWidth).Render(strings.Join(rows, "\n")))
	b.WriteString("\n\n")

	if !m.done {
		b.WriteString(mutedStyle.Render("Memeriksa seluruh komponen...") + "\n\n")
		if m.embedded {
			b.WriteString(renderKeyHints("q / esc", "batalkan & kembali", "ctrl+c", "keluar"))
		} else {
			b.WriteString(renderKeyHints("q / ctrl+c", "batalkan"))
		}
		b.WriteString("\n")
		return b.String()
	}

	if m.failed == 0 {
		b.WriteString(successCardStyle.Width(boxWidth).Render(
			badgeOK + "  " + valueStyle.Render("Semua pengecekan lulus — siap tempur jam 00:00!"),
		))
	} else {
		b.WriteString(errorCardStyle.Width(boxWidth).Render(
			badgeFail + "  " + valueStyle.Render(fmt.Sprintf("%d pengecekan gagal — perbaiki item [FAIL] di atas dulu ya.", m.failed)),
		))
	}

	b.WriteString("\n\n")
	if m.embedded {
		b.WriteString(renderKeyHints("enter / esc", "kembali ke menu", "ctrl+c", "keluar"))
	} else {
		b.WriteString(renderKeyHints("enter / q", "selesai"))
	}
	b.WriteString("\n")
	return b.String()
}

// RunCheck launches the interactive preflight check TUI.
func RunCheck(envFile string) (int, error) {
	m := newCheckModel(envFile, false)
	p := tea.NewProgram(m)
	finalModel, err := p.Run()
	if err != nil {
		return 1, err
	}
	res := finalModel.(*checkModel)
	if res.failed > 0 {
		return 1, nil
	}
	return 0, nil
}
