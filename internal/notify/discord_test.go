package notify

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscordSuccessAndFailureEmbeds(t *testing.T) {
	var payloads []struct {
		Embeds []embed `json:"embeds"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Embeds []embed `json:"embeds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Errorf("decode payload: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		payloads = append(payloads, p)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, "https://gif.example/ok.gif", "https://gif.example/fail.gif", true, 2*time.Minute)
	d.client = srv.Client()
	d.retryDelay = 0
	midnight := time.Date(2026, 12, 25, 0, 0, 12, 0, time.UTC)
	d.now = func() time.Time { return midnight }

	ok := d.NotifySuccess(SuccessReport{
		AppName:        "MTC Engine",
		Environment:    "production",
		Hostname:       "vps-mtc-01",
		DBEngine:       "postgres",
		DBTarget:       "127.0.0.1:5432/mtc_prod",
		StorageMode:    "gdrive",
		StorageTarget:  "gdrive://MTC-Prod",
		Filename:       "2026-12-25-001.sql.gz",
		RemoteLocation: "https://drive.google.com/file/d/abc/view",
		SizeBytes:      44_879_052,
		SHA256:         "abcdef1234567890",
		Duration:       12 * time.Second,
		Sequence:       1,
		RetentionDays:  14,
		PrunedCount:    2,
		RunTime:        midnight,
	})
	if !ok {
		t.Fatalf("expected NotifySuccess to return true")
	}

	ok = d.NotifyFailure(FailureAlert{
		AppName:       "MTC Engine",
		Environment:   "production",
		Hostname:      "vps-mtc-01",
		DBEngine:      "postgres",
		DBTarget:      "127.0.0.1:5432/mtc_prod",
		StorageMode:   "s3",
		StorageTarget: "s3://backup-mtc/prod",
		Stage:         "upload",
		Attempts:      3,
		MaxAttempts:   3,
		Duration:      8 * time.Second,
		Detail:        "connection reset by peer",
	})
	if !ok {
		t.Fatalf("expected NotifyFailure to return true")
	}

	// Duplicate failure within cooldown should be suppressed.
	dup := d.NotifyFailure(FailureAlert{
		AppName:       "MTC Engine",
		Environment:   "production",
		Hostname:      "vps-mtc-01",
		DBEngine:      "postgres",
		DBTarget:      "127.0.0.1:5432/mtc_prod",
		StorageMode:   "s3",
		StorageTarget: "s3://backup-mtc/prod",
		Stage:         "upload",
		Detail:        "connection reset by peer",
	})
	if dup {
		t.Fatalf("expected duplicate failure within cooldown to be skipped")
	}

	if len(payloads) != 2 {
		t.Fatalf("expected 2 webhook calls, got %d", len(payloads))
	}

	succ := payloads[0].Embeds[0]
	if succ.Color != colorSuccess || succ.Image == nil || succ.Image.URL != "https://gif.example/ok.gif" {
		t.Fatalf("unexpected success embed: %+v", succ)
	}
	if !strings.Contains(succ.Title, "MTC Engine") || succ.Description == "" {
		t.Fatalf("expected witty description and title, got %+v", succ)
	}
	foundLink := false
	for _, f := range succ.Fields {
		if f.Name == "File Backup" && f.Value == "[2026-12-25-001.sql.gz](https://drive.google.com/file/d/abc/view)" {
			foundLink = true
		}
	}
	if !foundLink {
		t.Fatalf("expected clickable link in File Backup field, got %+v", succ.Fields)
	}

	fail := payloads[1].Embeds[0]
	if fail.Color != colorFailure || !strings.Contains(fail.Title, "kepleset") {
		t.Fatalf("unexpected failure embed: %+v", fail)
	}
}

func TestDiscordHandles429RateLimit(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, "", "", true, time.Minute)
	d.client = srv.Client()
	d.retryDelay = 0

	if d.NotifyFailure(FailureAlert{AppName: "App", Stage: "dump", Detail: "err"}) {
		t.Fatalf("expected false on 429")
	}
	if d.NotifyFailure(FailureAlert{AppName: "App", Stage: "upload", Detail: "err2"}) {
		t.Fatalf("expected second alert skipped during 429 cooldown")
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("expected exactly 1 HTTP request, got %d", calls)
	}
}

func TestDiscordScrubsEmbeddedURLCredentialsAndWebhook(t *testing.T) {
	var sentDetail string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Embeds []embed `json:"embeds"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		for _, f := range p.Embeds[0].Fields {
			if f.Name == "Ringkasan Error" {
				sentDetail = f.Value
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	d := NewDiscord(srv.URL, "", "", true, time.Minute)
	d.client = srv.Client()
	d.retryDelay = 0

	ok := d.NotifyFailure(FailureAlert{
		AppName: "App",
		Stage:   "dump",
		Detail:  "connect postgresql://pguser:SuperSecretPW@10.0.0.1:5432/db webhook=" + srv.URL,
	})
	if !ok {
		t.Fatalf("expected alert sent")
	}
	if strings.Contains(sentDetail, "SuperSecretPW") || strings.Contains(sentDetail, srv.URL) {
		t.Fatalf("Discord embed leaked credentials/webhook: %q", sentDetail)
	}
}
