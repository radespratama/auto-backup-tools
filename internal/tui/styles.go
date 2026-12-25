package tui

import (
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var (
	colorPrimary = lipgloss.Color("#7D56F4")
	colorCyan    = lipgloss.Color("#00D7FF")
	colorGreen   = lipgloss.Color("#04B575")
	colorAmber   = lipgloss.Color("#FFB86C")
	colorRed     = lipgloss.Color("#FF5F87")
	colorMuted   = lipgloss.Color("#7A7F9A")
	colorBorder  = lipgloss.Color("#3E445E")
	colorWhite   = lipgloss.Color("#FAFAFA")

	bannerStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorWhite).
			Background(colorPrimary).
			Padding(0, 2)

	subBannerStyle = lipgloss.NewStyle().
			Foreground(colorCyan).
			Bold(true)

	cardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorder).
			Padding(1, 2)

	activeCardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorPrimary).
			Padding(1, 2)

	successCardStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorGreen).
				Padding(1, 2)

	warnCardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorAmber).
			Padding(1, 2)

	errorCardStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorRed).
			Padding(1, 2)

	urlBoxStyle = lipgloss.NewStyle().
			Border(lipgloss.NormalBorder()).
			BorderForeground(colorCyan).
			Foreground(colorCyan).
			Padding(0, 1)

	labelStyle = lipgloss.NewStyle().
			Foreground(colorMuted).
			Width(14)

	valueStyle = lipgloss.NewStyle().
			Foreground(colorWhite).
			Bold(true)

	mutedStyle = lipgloss.NewStyle().
			Foreground(colorMuted)

	helpKeyStyle = lipgloss.NewStyle().
			Foreground(colorCyan).
			Bold(true)

	badgeOK = lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#0A0A0A")).
		Background(colorGreen).
		Padding(0, 1).
		Render("OK")

	badgeRun = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#0A0A0A")).
			Background(colorCyan).
			Padding(0, 1).
			Render("RUN")

	badgeWarn = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#0A0A0A")).
			Background(colorAmber).
			Padding(0, 1).
			Render("WARN")

	badgeFail = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorWhite).
			Background(colorRed).
			Padding(0, 1).
			Render("FAIL")

	badgeSkip = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorWhite).
			Background(colorMuted).
			Padding(0, 1).
			Render("SKIP")

	badgeWait = lipgloss.NewStyle().
			Foreground(colorMuted).
			Render("  ··  ")
)

func renderHeader(title, subtitle string) string {
	head := bannerStyle.Render("  " + title + "  ")
	if subtitle != "" {
		return head + "\n" + mutedStyle.Render(subtitle)
	}
	return head
}

func renderKeyHints(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, helpKeyStyle.Render("["+pairs[i]+"]")+" "+mutedStyle.Render(pairs[i+1]))
	}
	return strings.Join(parts, mutedStyle.Render("  ·  "))
}

func kvLine(k, v string) string {
	return labelStyle.Render(k) + valueStyle.Render(v)
}

func clampWidth(winWidth int) int {
	if winWidth <= 0 {
		return 78
	}
	w := winWidth - 4
	if w > 92 {
		w = 92
	}
	if w < 44 {
		w = 44
	}
	return w
}

// wrapHard splits long unbroken strings (like OAuth URLs) so they fit neatly inside a bordered box.
func wrapHard(s string, maxWidth int) string {
	if maxWidth < 20 || len(s) <= maxWidth {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i += maxWidth {
		if i > 0 {
			b.WriteByte('\n')
		}
		end := i + maxWidth
		if end > len(s) {
			end = len(s)
		}
		b.WriteString(s[i:end])
	}
	return b.String()
}

// openBrowser tries to launch url in the desktop's default browser.
func openBrowser(rawURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", rawURL)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", rawURL)
	default:
		if _, err := exec.LookPath("xdg-open"); err != nil {
			return fmt.Errorf("xdg-open tidak tersedia (mungkin ini VPS headless; buka URL di browser laptop kamu)")
		}
		cmd = exec.Command("xdg-open", rawURL)
	}
	return cmd.Start()
}

// copyClipboard attempts to copy text using common Linux/macOS clipboard utilities.
func copyClipboard(text string) error {
	candidates := [][]string{
		{"wl-copy"},
		{"xclip", "-selection", "clipboard"},
		{"xsel", "--clipboard", "--input"},
		{"pbcopy"},
	}
	for _, args := range candidates {
		bin, err := exec.LookPath(args[0])
		if err != nil {
			continue
		}
		cmd := exec.Command(bin, args[1:]...)
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err == nil {
			return nil
		}
	}
	return fmt.Errorf("clipboard CLI (wl-copy/xclip/xsel/pbcopy) tidak ditemukan")
}
