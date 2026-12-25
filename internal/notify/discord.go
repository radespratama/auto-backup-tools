package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var notifyURLCredsPattern = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^:@/\s]+):([^@/\s]+)@`)

const (
	colorSuccess = 5763719  // Green
	colorWarning = 16705372 // Amber
	colorFailure = 15548997 // Red
)

// SuccessReport carries rich context for a completed database backup.
type SuccessReport struct {
	AppName          string
	Environment      string
	Hostname         string
	DBEngine         string
	DBTarget         string
	StorageMode      string
	StorageTarget    string
	Filename         string
	RemoteLocation   string
	SizeBytes        int64
	SHA256           string
	Duration         time.Duration
	Sequence         int
	RetentionDays    int
	PrunedCount      int
	RetentionWarning string
	RunTime          time.Time
}

// FailureAlert carries actionable debug context when a backup run fails.
type FailureAlert struct {
	AppName       string
	Environment   string
	Hostname      string
	DBEngine      string
	DBTarget      string
	StorageMode   string
	StorageTarget string
	Stage         string
	Attempts      int
	MaxAttempts   int
	Duration      time.Duration
	Detail        string
}

// Notifier abstracts alert delivery so backup.Runner stays easy to test and extend.
type Notifier interface {
	NotifySuccess(report SuccessReport) bool
	NotifyFailure(alert FailureAlert) bool
}

// Discord sends informative, lighthearted embeds to a Discord webhook with
// TCP4-first dialing, deduplication cooldown, and HTTP 429 backoff.
type Discord struct {
	webhookURL       string
	successGIF       string
	failureGIF       string
	notifySuccessOn  bool
	cooldown         time.Duration
	retryDelay       time.Duration
	client           *http.Client
	now              func() time.Time
	mu               sync.Mutex
	lastSignature    string
	lastSentAt       time.Time
	rateLimitedUntil time.Time
}

func newDiscordHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Prefer tcp4 so broken VPS IPv6 routing does not stall Discord webhook delivery.
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err == nil && !strings.Contains(host, ":") {
			conn, dialErr := dialer.DialContext(ctx, "tcp4", addr)
			if dialErr == nil {
				return conn, nil
			}
			if fallbackConn, fbErr := dialer.DialContext(ctx, network, addr); fbErr == nil {
				return fallbackConn, nil
			}
			return nil, dialErr
		}
		return dialer.DialContext(ctx, network, addr)
	}
	transport.TLSHandshakeTimeout = 8 * time.Second
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
	}
}

func sanitizeHTTPError(err error) string {
	if err == nil {
		return ""
	}
	var uErr *url.Error
	if errors.As(err, &uErr) {
		return fmt.Sprintf("%s: %v", uErr.Op, uErr.Err)
	}
	return err.Error()
}

func NewDiscord(webhookURL, successGIF, failureGIF string, notifySuccess bool, cooldown time.Duration) *Discord {
	return &Discord{
		webhookURL:      strings.TrimSpace(webhookURL),
		successGIF:      strings.TrimSpace(successGIF),
		failureGIF:      strings.TrimSpace(failureGIF),
		notifySuccessOn: notifySuccess,
		cooldown:        cooldown,
		retryDelay:      time.Second,
		client:          newDiscordHTTPClient(),
		now:             time.Now,
	}
}

// TruncateDetail cleans control chars, scrubs embedded URL credentials, escapes fenced
// code blocks, and keeps the trailing portion of an error log up to limit runes.
func TruncateDetail(text string, limit int) string {
	clean := strings.TrimSpace(strings.ReplaceAll(text, "\r", ""))
	clean = notifyURLCredsPattern.ReplaceAllString(clean, "${1}[REDACTED]@")
	clean = strings.ReplaceAll(clean, "```", "'''")
	if clean == "" {
		return "Tidak ada detail tambahan; cek log service di server."
	}
	runes := []rune(clean)
	if len(runes) <= limit {
		return clean
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return "..." + string(runes[len(runes)-(limit-3):])
}

func (n *Discord) scrubWebhook(text string) string {
	if n != nil && n.webhookURL != "" {
		return strings.ReplaceAll(text, n.webhookURL, "[REDACTED]")
	}
	return text
}

func FormatDuration(d time.Duration) string {
	if d < time.Second {
		return "<1s"
	}
	total := int(d.Round(time.Second).Seconds())
	if total < 60 {
		return fmt.Sprintf("%ds", total)
	}
	mins := total / 60
	secs := total % 60
	if mins < 60 {
		return fmt.Sprintf("%dm %02ds", mins, secs)
	}
	hours := mins / 60
	mins = mins % 60
	return fmt.Sprintf("%dh %02dm %02ds", hours, mins, secs)
}

func FormatBytes(b int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.2f MB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	if h == "" {
		return "-"
	}
	return h
}

// ParseRetryAfter converts a Retry-After header (seconds) into a capped duration.
func ParseRetryAfter(header string) time.Duration {
	if seconds, err := strconv.ParseFloat(strings.TrimSpace(header), 64); err == nil && seconds > 0 {
		d := time.Duration(seconds * float64(time.Second))
		if d > 5*time.Minute {
			return 5 * time.Minute
		}
		return d
	}
	return 30 * time.Second
}

func pickSuccessVibe(r SuccessReport, now time.Time) string {
	if r.RetentionWarning != "" {
		return "Tenang, file backup hari ini tetap selamat sampai tujuan. Cuma tukang sapu file lama (retention) lagi kesandung sedikit — cek catatan di bawah ya."
	}

	refTime := r.RunTime
	if refTime.IsZero() {
		refTime = now
	}
	hour := refTime.Hour()

	if hour >= 23 || hour <= 3 {
		lines := []string{
			"Shift ronda tengah malam beres! Database sudah aman mendarat, kamu boleh lanjut tidur tanpa mimpi buruk `DROP TABLE`.",
			"Jam pocong lewat, backup tetap mendarat mulus. Server kerja keras bagai kuda biar kamu bisa rebahan tenang.",
			"Laporan ronda 00:00: brankas data terkunci rapat. Kalau besok ada yang lupa `WHERE` pas `DELETE`, kita masih punya nyawa cadangan.",
		}
		return lines[(refTime.YearDay()+r.Sequence)%len(lines)]
	}
	if r.SizeBytes >= 500*1024*1024 {
		return "File backup-nya lumayan montok nih, tapi tetap meluncur mulus sampai tujuan tanpa drama."
	}
	if r.Duration > 0 && r.Duration < 5*time.Second {
		return "Sat-set banget! Belum sempat nyeruput kopi, backup database sudah rapi tersimpan di cloud."
	}

	lines := []string{
		"Database udah aman mendarat di cloud. Tidur makin nyenyak, klien makin tenang.",
		"Snapshot hari ini terkunci rapi. Satu langkah lebih jauh dari tragedi lembur dadakan.",
		"Misi pengamanan data sukses. Server tetap adem, arsip tersimpan manis.",
		"Backup beres tanpa drama! Data aman, mental developer pun aman.",
	}
	return lines[(refTime.YearDay()+r.Sequence)%len(lines)]
}

func pickFailureVibe(stage string) string {
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case "preflight":
		return "Baru pemanasan udah keseleo! Ada binary atau koneksi yang belum siap sebelum backup dimulai."
	case "dump":
		return "Waduh, proses dump database-nya ngambek. Cek koneksi DB, kredensial, atau ruang disk sebelum klien ikut deg-degan."
	case "sequence":
		return "Gagal ngintip daftar file di storage buat hitung nomor urutan `YYYY-MM-DD-urutan`. Curiga token atau akses folder/bucket lagi bermasalah."
	case "upload":
		return "Dump udah jadi padahal, tapi pas mau dikirim ke storage malah gagal mendarat. Cek jaringan, token OAuth/R2, atau kuota storage."
	default:
		return "Backup hari ini kepleset di tengah jalan. Tarik napas, seduh kopi, lalu intip error di bawah ini."
	}
}

func (n *Discord) ResetCooldown() {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lastSignature = ""
	n.lastSentAt = time.Time{}
}

type embedField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline,omitempty"`
}

type embedFooter struct {
	Text string `json:"text"`
}

type embedImage struct {
	URL string `json:"url"`
}

type embed struct {
	Title       string       `json:"title"`
	Description string       `json:"description,omitempty"`
	Color       int          `json:"color"`
	Fields      []embedField `json:"fields"`
	Image       *embedImage  `json:"image,omitempty"`
	Footer      embedFooter  `json:"footer"`
	Timestamp   string       `json:"timestamp"`
}

func (n *Discord) postEmbed(kind string, e embed) bool {
	payload := struct {
		Embeds []embed `json:"embeds"`
	}{
		Embeds: []embed{e},
	}

	body, err := json.Marshal(payload)
	if err != nil {
		log.Printf("failed to marshal discord %s payload: %v", kind, err)
		return false
	}

	const maxAttempts = 2
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		reqCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, n.webhookURL, bytes.NewReader(body))
		if err != nil {
			cancel()
			log.Printf("failed to build discord %s request: %s", kind, sanitizeHTTPError(err))
			return false
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := n.client.Do(req)
		if err != nil {
			cancel()
			if attempt < maxAttempts {
				if n.retryDelay > 0 {
					time.Sleep(n.retryDelay)
				}
				continue
			}
			log.Printf("discord %s notification failed: %s", kind, sanitizeHTTPError(err))
			return false
		}

		statusCode := resp.StatusCode
		retryAfter := resp.Header.Get("Retry-After")
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		cancel()

		if statusCode == http.StatusTooManyRequests {
			wait := ParseRetryAfter(retryAfter)
			n.mu.Lock()
			n.rateLimitedUntil = n.now().Add(wait)
			n.mu.Unlock()
			log.Printf("discord rate-limited %s alert (429); pausing for %s", kind, wait)
			return false
		}
		if statusCode >= 500 && attempt < maxAttempts {
			if n.retryDelay > 0 {
				time.Sleep(n.retryDelay)
			}
			continue
		}
		if statusCode < 200 || statusCode >= 300 {
			log.Printf("discord rejected %s notification status=%d", kind, statusCode)
			return false
		}
		return true
	}
	return false
}

// NotifySuccess resets failure cooldown and sends a green (or amber on retention warning) embed.
func (n *Discord) NotifySuccess(report SuccessReport) bool {
	if n == nil {
		return false
	}
	n.ResetCooldown()
	if n.webhookURL == "" || !n.notifySuccessOn {
		return false
	}

	now := n.now()
	n.mu.Lock()
	if now.Before(n.rateLimitedUntil) {
		until := n.rateLimitedUntil
		n.mu.Unlock()
		log.Printf("skipping discord success alert app=%q env=%s during rate-limit cooldown until=%s",
			report.AppName, report.Environment, until.Format(time.RFC3339))
		return false
	}
	n.mu.Unlock()

	title := fmt.Sprintf("✅ Backup %s aman sentosa", report.AppName)
	color := colorSuccess
	if report.RetentionWarning != "" {
		title = fmt.Sprintf("⚠️ Backup %s aman, retention perlu dicek", report.AppName)
		color = colorWarning
	}

	fileValue := "`" + report.Filename + "`"
	if strings.HasPrefix(report.RemoteLocation, "https://") || strings.HasPrefix(report.RemoteLocation, "http://") {
		fileValue = fmt.Sprintf("[%s](%s)", report.Filename, report.RemoteLocation)
	}

	fields := []embedField{
		{Name: "Environment", Value: "`" + report.Environment + "`", Inline: true},
		{Name: "Server", Value: "`" + report.Hostname + "`", Inline: true},
		{Name: "Durasi", Value: "`" + FormatDuration(report.Duration) + "`", Inline: true},
		{Name: "Database", Value: fmt.Sprintf("`%s · %s`", report.DBEngine, report.DBTarget), Inline: true},
		{Name: "Ukuran", Value: "`" + FormatBytes(report.SizeBytes) + "`", Inline: true},
		{Name: "SHA-256", Value: "`" + shortHash(report.SHA256) + "`", Inline: true},
		{Name: "File Backup", Value: fileValue},
		{Name: "Tujuan Storage", Value: fmt.Sprintf("`%s` · `%s`", report.StorageMode, report.StorageTarget)},
	}

	if report.RetentionDays > 0 {
		retentionText := fmt.Sprintf("Simpan %d hari · %d file lama dibersihkan", report.RetentionDays, report.PrunedCount)
		fields = append(fields, embedField{Name: "Retention", Value: retentionText})
	}
	if report.RetentionWarning != "" {
		fields = append(fields, embedField{
			Name:  "Catatan Retention",
			Value: "```text\n" + TruncateDetail(n.scrubWebhook(report.RetentionWarning), 450) + "\n```",
		})
	}

	e := embed{
		Title:       title,
		Description: pickSuccessVibe(report, now),
		Color:       color,
		Fields:      fields,
		Footer:      embedFooter{Text: fmt.Sprintf("client-backup · %s · %s", report.AppName, report.Environment)},
		Timestamp:   now.UTC().Format(time.RFC3339),
	}
	if n.successGIF != "" {
		e.Image = &embedImage{URL: n.successGIF}
	}

	return n.postEmbed("success", e)
}

// NotifyFailure sends a red embed unless suppressed by cooldown or 429 backoff.
func (n *Discord) NotifyFailure(alert FailureAlert) bool {
	if n == nil || n.webhookURL == "" {
		return false
	}

	scrubbedDetail := n.scrubWebhook(alert.Detail)
	trimmedDetail := TruncateDetail(scrubbedDetail, 900)
	sig := alert.AppName + "|" + alert.Environment + "|" + alert.Stage + "|" + TruncateDetail(scrubbedDetail, 120)

	now := n.now()
	n.mu.Lock()
	if now.Before(n.rateLimitedUntil) {
		until := n.rateLimitedUntil
		n.mu.Unlock()
		log.Printf("skipping discord failure alert app=%q env=%s during rate-limit cooldown until=%s",
			alert.AppName, alert.Environment, until.Format(time.RFC3339))
		return false
	}
	if n.lastSignature == sig && !n.lastSentAt.IsZero() && now.Sub(n.lastSentAt) < n.cooldown {
		n.mu.Unlock()
		log.Printf("skipping duplicate discord failure alert app=%q env=%s stage=%q cooldown=%s",
			alert.AppName, alert.Environment, alert.Stage, n.cooldown)
		return false
	}
	n.mu.Unlock()

	fields := []embedField{
		{Name: "Environment", Value: "`" + alert.Environment + "`", Inline: true},
		{Name: "Server", Value: "`" + alert.Hostname + "`", Inline: true},
		{Name: "Tahap", Value: "`" + alert.Stage + "`", Inline: true},
		{Name: "Database", Value: fmt.Sprintf("`%s · %s`", alert.DBEngine, alert.DBTarget), Inline: true},
		{Name: "Storage", Value: fmt.Sprintf("`%s` · `%s`", alert.StorageMode, alert.StorageTarget), Inline: true},
	}
	if alert.Duration > 0 {
		fields = append(fields, embedField{Name: "Durasi", Value: "`" + FormatDuration(alert.Duration) + "`", Inline: true})
	}
	if alert.MaxAttempts > 1 && alert.Attempts > 0 {
		fields = append(fields, embedField{Name: "Percobaan", Value: fmt.Sprintf("`%d/%d`", alert.Attempts, alert.MaxAttempts), Inline: true})
	}
	fields = append(fields, embedField{
		Name:  "Ringkasan Error",
		Value: "```text\n" + trimmedDetail + "\n```",
	})

	e := embed{
		Title:       fmt.Sprintf("🚨 Backup %s kepleset!", alert.AppName),
		Description: pickFailureVibe(alert.Stage),
		Color:       colorFailure,
		Fields:      fields,
		Footer:      embedFooter{Text: fmt.Sprintf("client-backup · %s · %s", alert.AppName, alert.Environment)},
		Timestamp:   now.UTC().Format(time.RFC3339),
	}
	if n.failureGIF != "" {
		e.Image = &embedImage{URL: n.failureGIF}
	}

	if !n.postEmbed("failure", e) {
		return false
	}

	n.mu.Lock()
	n.lastSignature = sig
	n.lastSentAt = now
	n.mu.Unlock()
	return true
}
