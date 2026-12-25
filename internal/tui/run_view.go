package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"tools-client-backup/internal/backup"
	"tools-client-backup/internal/config"
	"tools-client-backup/internal/notify"
	"tools-client-backup/internal/source"
	"tools-client-backup/internal/storage"
)

type runStep struct {
	key    string
	label  string
	status backup.StageStatus
	detail string
}

type runProgressMsg backup.StageEvent

type runDoneMsg struct {
	res backup.RunResult
	err error
}

type runTickMsg time.Time

type runModel struct {
	cfg       config.Config
	envFile   string
	embedded  bool
	steps     []runStep
	spinner   spinner.Model
	startedAt time.Time
	width     int

	ctx       context.Context
	cancel    context.CancelFunc
	eventCh   chan tea.Msg
	doneCh    chan struct{}
	started   bool
	done      bool
	cancelled bool
	result    backup.RunResult
	err       error
	exitBack  bool
}

func newRunModel(cfg config.Config, envFile string, embedded bool) *runModel {
	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = subBannerStyle
	ctx, cancel := context.WithCancel(context.Background())

	return &runModel{
		cfg:       cfg,
		envFile:   envFile,
		embedded:  embedded,
		spinner:   sp,
		startedAt: time.Now(),
		width:     84,
		ctx:       ctx,
		cancel:    cancel,
		eventCh:   make(chan tea.Msg, 32),
		doneCh:    make(chan struct{}),
		steps: []runStep{
			{key: "preflight", label: "Preflight & Lock"},
			{key: "dump", label: "Dump Database"},
			{key: "sequence", label: "Hitung Urutan"},
			{key: "upload", label: "Upload Storage"},
			{key: "retention", label: "Retention"},
			{key: "notify", label: "Laporan Discord"},
		},
	}
}

func (m *runModel) waitCleanup(timeout time.Duration) {
	if m == nil {
		return
	}
	if m.cancel != nil {
		m.cancel()
	}
	if !m.started || m.doneCh == nil {
		return
	}
	select {
	case <-m.doneCh:
	case <-time.After(timeout):
	}
}

func (m *runModel) sendEvent(msg tea.Msg) {
	select {
	case m.eventCh <- msg:
	case <-m.ctx.Done():
	}
}

func (m *runModel) startBackup() {
	m.started = true
	go func() {
		defer close(m.doneCh)
		src, err := source.NewFromConfig(m.cfg.DB, m.cfg.AgeRecipient)
		if err != nil {
			m.sendEvent(runDoneMsg{err: err})
			return
		}
		dest, err := storage.NewFromConfig(m.ctx, m.cfg)
		if err != nil {
			m.sendEvent(runDoneMsg{err: err})
			return
		}
		notif := notify.NewDiscord(
			m.cfg.Discord.WebhookURL,
			m.cfg.Discord.SuccessGIF,
			m.cfg.Discord.FailureGIF,
			m.cfg.Discord.NotifySuccess,
			m.cfg.Discord.AlertCooldown,
		)

		runner := backup.NewRunner(m.cfg, src, dest, notif)
		runner.SetQuietLogs(true)
		runner.SetProgressFunc(func(ev backup.StageEvent) {
			m.sendEvent(runProgressMsg(ev))
		})

		res, runErr := runner.Run(m.ctx)
		m.sendEvent(runDoneMsg{res: res, err: runErr})
	}()
}

func (m *runModel) nextEventCmd() tea.Cmd {
	return func() tea.Msg {
		select {
		case msg := <-m.eventCh:
			return msg
		case <-m.ctx.Done():
			return nil
		}
	}
}

func tickElapsedCmd() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(t time.Time) tea.Msg {
		return runTickMsg(t)
	})
}

func (m *runModel) Init() tea.Cmd {
	m.startBackup()
	return tea.Batch(m.spinner.Tick, m.nextEventCmd(), tickElapsedCmd())
}

func (m *runModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd

	case runTickMsg:
		if m.done {
			return m, nil
		}
		return m, tickElapsedCmd()

	case runProgressMsg:
		for i := range m.steps {
			if m.steps[i].key == msg.Stage {
				m.steps[i].status = msg.Status
				m.steps[i].detail = msg.Detail
				break
			}
		}
		return m, m.nextEventCmd()

	case runDoneMsg:
		m.done = true
		m.result = msg.res
		m.err = msg.err
		return m, nil

	case tea.KeyMsg:
		switch strings.ToLower(msg.String()) {
		case "ctrl+c":
			if !m.done {
				m.cancelled = true
			}
			m.cancel()
			return m, tea.Quit
		case "q", "esc":
			if !m.done {
				m.cancelled = true
			}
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

func (m *runModel) renderStepBadge(st backup.StageStatus) string {
	switch st {
	case backup.StageRunning:
		return m.spinner.View() + " " + badgeRun
	case backup.StageDone:
		return "  " + badgeOK
	case backup.StageWarn:
		return "  " + badgeWarn
	case backup.StageFailed:
		return "  " + badgeFail
	case backup.StageSkipped:
		return "  " + badgeSkip
	default:
		return badgeWait
	}
}

func (m *runModel) View() string {
	boxWidth := clampWidth(m.width)
	var b strings.Builder

	subtitle := fmt.Sprintf("%s (%s) · %s -> %s",
		m.cfg.AppName, m.cfg.Environment, m.cfg.DB.Driver, m.cfg.StorageMode)
	b.WriteString(renderHeader("Backup Runner", subtitle))
	b.WriteString("\n\n")

	var rows []string
	for _, st := range m.steps {
		badge := m.renderStepBadge(st.status)
		name := valueStyle.Width(18).Render(st.label)
		detail := mutedStyle.Render("menunggu...")
		if st.detail != "" {
			detail = st.detail
		}
		rows = append(rows, fmt.Sprintf("%s  %s %s", badge, name, detail))
	}

	if !m.done {
		elapsed := notify.FormatDuration(time.Since(m.startedAt))
		rows = append(rows, "", mutedStyle.Render("Sedang berjalan... durasi sementara: "+elapsed))
		b.WriteString(activeCardStyle.Width(boxWidth).Render(strings.Join(rows, "\n")))
		b.WriteString("\n\n")
		if m.embedded {
			b.WriteString(renderKeyHints("q / esc", "batalkan & kembali", "ctrl+c", "keluar"))
		} else {
			b.WriteString(renderKeyHints("q / ctrl+c", "hentikan"))
		}
		b.WriteString("\n")
		return b.String()
	}

	b.WriteString(cardStyle.Width(boxWidth).Render(strings.Join(rows, "\n")))
	b.WriteString("\n\n")

	if m.err != nil {
		errLines := []string{
			badgeFail + "  " + valueStyle.Render("Backup gagal mendarat"),
			"",
			m.err.Error(),
		}
		b.WriteString(errorCardStyle.Width(boxWidth).Render(strings.Join(errLines, "\n")))
	} else {
		summary := []string{
			badgeOK + "  " + valueStyle.Render("Backup aman sentosa!"),
			"",
			kvLine("File", m.result.Filename),
			kvLine("Ukuran", notify.FormatBytes(m.result.SizeBytes)),
			kvLine("Durasi", notify.FormatDuration(m.result.Duration)),
			kvLine("SHA-256", m.result.SHA256[:min(16, len(m.result.SHA256))]),
			kvLine("Lokasi", m.result.RemoteLocation),
		}
		if m.cfg.RetentionDays > 0 {
			summary = append(summary, kvLine("Retention", fmt.Sprintf("%d file lama dibersihkan (simpan %d hari)", m.result.PrunedCount, m.cfg.RetentionDays)))
		}
		if m.result.RetentionWarning != "" {
			summary = append(summary, "", badgeWarn+" "+m.result.RetentionWarning)
			b.WriteString(warnCardStyle.Width(boxWidth).Render(strings.Join(summary, "\n")))
		} else {
			b.WriteString(successCardStyle.Width(boxWidth).Render(strings.Join(summary, "\n")))
		}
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

// RunBackup launches the interactive single-run backup TUI.
func RunBackup(cfg config.Config, envFile string) (int, error) {
	m := newRunModel(cfg, envFile, false)
	p := tea.NewProgram(m)
	finalModel, err := p.Run()
	res := m
	if fm, ok := finalModel.(*runModel); ok && fm != nil {
		res = fm
	}
	// Wait briefly for the runner goroutine to abort child dump processes and remove
	// temporary plaintext dump directories before exiting the process.
	res.waitCleanup(5 * time.Second)
	if err != nil {
		return 1, err
	}
	if res.cancelled {
		return 130, errors.New("backup dibatalkan oleh user")
	}
	if res.err != nil {
		return 1, res.err
	}
	if !res.done {
		return 1, errors.New("backup berhenti sebelum selesai")
	}
	return 0, nil
}
