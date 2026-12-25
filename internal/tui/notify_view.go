package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"

	"tools-client-backup/internal/config"
	"tools-client-backup/internal/notify"
	"tools-client-backup/internal/storage"
)

type notifyDoneMsg struct {
	sentSuccess bool
	sentFailure bool
	errMsg      string
}

type notifyModel struct {
	cfg         config.Config
	sendFailure bool
	embedded    bool
	spinner     spinner.Model
	width       int
	sending     bool
	done        bool
	sentSuccess bool
	sentFailure bool
	errMsg      string
	exitBack    bool
}

func newNotifyModel(cfg config.Config, sendFailure, embedded bool) *notifyModel {
	sp := spinner.New()
	sp.Spinner = spinner.MiniDot
	sp.Style = subBannerStyle
	return &notifyModel{
		cfg:         cfg,
		sendFailure: sendFailure,
		embedded:    embedded,
		spinner:     sp,
		width:       84,
		sending:     !embedded,
	}
}

func (m *notifyModel) sendCmd() tea.Cmd {
	return func() tea.Msg {
		if m.cfg.Discord.WebhookURL == "" {
			return notifyDoneMsg{errMsg: "DISCORD_WEBHOOK_URL belum diisi di .env"}
		}

		d := notify.NewDiscord(
			m.cfg.Discord.WebhookURL,
			m.cfg.Discord.SuccessGIF,
			m.cfg.Discord.FailureGIF,
			true,
			m.cfg.Discord.AlertCooldown,
		)

		now := time.Now().In(m.cfg.Location)
		storageTarget := "s3://" + m.cfg.S3.Bucket
		if m.cfg.StorageMode == config.StorageModeGDrive {
			storageTarget = "gdrive://" + m.cfg.GDrive.FolderID
		} else if m.cfg.S3.Prefix != "" {
			storageTarget = fmt.Sprintf("s3://%s/%s", m.cfg.S3.Bucket, m.cfg.S3.Prefix)
		}

		sampleExt := ".sql.gz"
		if m.cfg.DB.Driver == config.DBDriverPostgres && m.cfg.DB.PGDumpFormat == config.PGFormatCustom {
			sampleExt = ".dump"
		}
		if m.cfg.AgeRecipient != "" {
			sampleExt += ".age"
		}

		okSucc := d.NotifySuccess(notify.SuccessReport{
			AppName:       m.cfg.AppName,
			Environment:   m.cfg.Environment,
			Hostname:      m.cfg.Hostname,
			DBEngine:      m.cfg.DB.Driver,
			DBTarget:      m.cfg.DB.DisplayTarget(),
			StorageMode:   m.cfg.StorageMode,
			StorageTarget: storageTarget,
			Filename:      storage.FormatBackupFilename(m.cfg.FilenamePrefix, now, 1, m.cfg.SeqDigits, sampleExt),
			SizeBytes:     24_576_000,
			SHA256:        "e3b0c44298fc1c149afbf4c8996fb924",
			Duration:      9 * time.Second,
			Sequence:      1,
			RetentionDays: m.cfg.RetentionDays,
			PrunedCount:   1,
			RunTime:       now,
		})
		if !okSucc {
			return notifyDoneMsg{errMsg: "Gagal mengirim embed sukses ke Discord webhook"}
		}

		okFail := false
		if m.sendFailure {
			okFail = d.NotifyFailure(notify.FailureAlert{
				AppName:       m.cfg.AppName,
				Environment:   m.cfg.Environment,
				Hostname:      m.cfg.Hostname,
				DBEngine:      m.cfg.DB.Driver,
				DBTarget:      m.cfg.DB.DisplayTarget(),
				StorageMode:   m.cfg.StorageMode,
				StorageTarget: storageTarget,
				Stage:         "upload",
				Attempts:      3,
				MaxAttempts:   3,
				Duration:      14 * time.Second,
				Detail:        "simulasi error: dial tcp: i/o timeout (ini cuma tes notifikasi, santai aja!)",
			})
			if !okFail {
				return notifyDoneMsg{sentSuccess: true, errMsg: "Embed sukses terkirim, tapi embed simulasi gagal ditolak Discord"}
			}
		}

		return notifyDoneMsg{sentSuccess: okSucc, sentFailure: okFail}
	}
}

func (m *notifyModel) Init() tea.Cmd {
	if m.sending {
		return tea.Batch(m.spinner.Tick, m.sendCmd())
	}
	return m.spinner.Tick
}

func (m *notifyModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		return m, nil
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		return m, cmd
	case notifyDoneMsg:
		m.sending = false
		m.done = true
		m.sentSuccess = msg.sentSuccess
		m.sentFailure = msg.sentFailure
		m.errMsg = msg.errMsg
		return m, nil
	case tea.KeyMsg:
		key := strings.ToLower(msg.String())
		if !m.sending && !m.done {
			switch key {
			case "1":
				m.sendFailure = false
				m.sending = true
				return m, m.sendCmd()
			case "2":
				m.sendFailure = true
				m.sending = true
				return m, m.sendCmd()
			case "esc", "q":
				if m.embedded {
					m.exitBack = true
					return m, nil
				}
				return m, tea.Quit
			case "ctrl+c":
				return m, tea.Quit
			}
			return m, nil
		}

		switch key {
		case "ctrl+c":
			return m, tea.Quit
		case "q", "esc":
			if m.embedded {
				m.exitBack = true
				return m, nil
			}
			return m, tea.Quit
		case "enter":
			if m.done {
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

func (m *notifyModel) View() string {
	boxWidth := clampWidth(m.width)
	var b strings.Builder

	b.WriteString(renderHeader("Discord Webhook Tester", "Cek tampilan embed, copy lucu, dan GIF di channel Discord kamu"))
	b.WriteString("\n\n")

	if !m.sending && !m.done {
		body := strings.Join([]string{
			subBannerStyle.Render("Pilih jenis simulasi yang mau dikirim:"),
			"",
			helpKeyStyle.Render("[1]") + " Kirim contoh notifikasi " + valueStyle.Render("Sukses saja"),
			helpKeyStyle.Render("[2]") + " Kirim contoh notifikasi " + valueStyle.Render("Sukses + Simulasi Gagal"),
		}, "\n")
		b.WriteString(activeCardStyle.Width(boxWidth).Render(body))
		b.WriteString("\n\n")
		b.WriteString(renderKeyHints("1", "sukses", "2", "sukses + gagal", "esc", "kembali"))
		b.WriteString("\n")
		return b.String()
	}

	if m.sending {
		b.WriteString(activeCardStyle.Width(boxWidth).Render(
			m.spinner.View() + " " + valueStyle.Render("Mengirim simulasi embed ke Discord..."),
		))
		b.WriteString("\n")
		return b.String()
	}

	if m.errMsg != "" {
		b.WriteString(errorCardStyle.Width(boxWidth).Render(
			badgeFail + "  " + valueStyle.Render(m.errMsg),
		))
	} else {
		lines := []string{
			badgeOK + "  " + valueStyle.Render("Embed sukses terkirim ke Discord!"),
		}
		if m.sentFailure {
			lines = append(lines, badgeOK+"  "+valueStyle.Render("Embed simulasi gagal juga sudah terkirim!"))
		}
		lines = append(lines, "", mutedStyle.Render("Intip channel Discord kamu sekarang buat lihat hasilnya."))
		b.WriteString(successCardStyle.Width(boxWidth).Render(strings.Join(lines, "\n")))
	}

	b.WriteString("\n\n")
	if m.embedded {
		b.WriteString(renderKeyHints("enter / esc", "kembali ke menu"))
	} else {
		b.WriteString(renderKeyHints("enter / q", "selesai"))
	}
	b.WriteString("\n")
	return b.String()
}

// RunTestNotify launches the standalone interactive Discord webhook tester TUI.
func RunTestNotify(cfg config.Config, sendFailure bool) (int, error) {
	m := newNotifyModel(cfg, sendFailure, false)
	p := tea.NewProgram(m)
	finalModel, err := p.Run()
	if err != nil {
		return 1, err
	}
	res := finalModel.(*notifyModel)
	if res.errMsg != "" {
		return 1, nil
	}
	return 0, nil
}
