package storage

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tools-client-backup/internal/config"
)

func TestGDriveCheckListUploadDelete(t *testing.T) {
	var trashedID string
	var uploaded bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/files/folder-123"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "folder-123",
				"name":     "MTC-Prod",
				"mimeType": "application/vnd.google-apps.folder",
				"trashed":  false,
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/files"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"files": []map[string]any{
					{"id": "f1", "name": "2026-12-25-001.sql.gz", "size": "1024"},
					{"id": "f2", "name": "other-2026-12-25-009.sql.gz", "size": "2048"},
				},
			})
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/upload/drive/v3/files"):
			_, _ = io.Copy(io.Discard, r.Body)
			uploaded = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "f-new",
				"name":        "2026-12-25-002.sql.gz",
				"webViewLink": "https://drive.google.com/file/d/f-new/view",
			})
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/files/f1"):
			trashedID = "f1"
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "f1", "trashed": true})
		default:
			t.Errorf("unexpected Drive request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	gd, err := newGDriveWithEndpoint(context.Background(), config.GDriveConfig{
		FolderID: "folder-123",
	}, srv.URL, srv.Client())
	if err != nil {
		t.Fatalf("newGDriveWithEndpoint failed: %v", err)
	}

	if err := gd.Check(context.Background()); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if !strings.Contains(gd.TargetSummary(), "MTC-Prod") {
		t.Fatalf("expected folder name in summary, got %q", gd.TargetSummary())
	}

	files, err := gd.List(context.Background(), "2026-12-25-")
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	// List filters strictly by prefix even though Drive "contains" can return mid-name matches.
	if len(files) != 1 || files[0].Name != "2026-12-25-001.sql.gz" {
		t.Fatalf("unexpected listed files: %+v", files)
	}

	tmp := filepath.Join(t.TempDir(), "backup.sql.gz")
	if err := os.WriteFile(tmp, []byte("fake-gzip-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := gd.Upload(context.Background(), UploadRequest{
		LocalPath:  tmp,
		RemoteName: "2026-12-25-002.sql.gz",
		SHA256:     "abc123",
	})
	if err != nil {
		t.Fatalf("Upload failed: %v", err)
	}
	if !uploaded || res.ID != "f-new" {
		t.Fatalf("unexpected upload result: uploaded=%v res=%+v", uploaded, res)
	}

	if err := gd.Delete(context.Background(), "f1"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if trashedID != "f1" {
		t.Fatalf("expected file f1 to be moved to trash")
	}
}

func TestGDriveUploadSizeMismatchAndScopeResolution(t *testing.T) {
	if got := GDriveScopeFor(config.GDriveScopeFile); !strings.HasSuffix(got, "/auth/drive.file") {
		t.Fatalf("expected drive.file scope, got %q", got)
	}
	if got := GDriveScopeFor(config.GDriveScopeFull); !strings.HasSuffix(got, "/auth/drive") {
		t.Fatalf("expected drive scope, got %q", got)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":   "f-bad",
			"name": "2026-12-25-001.sql.gz",
			"size": "5", // truncated remote size vs local 15 bytes
		})
	}))
	defer srv.Close()

	gd, err := newGDriveWithEndpoint(context.Background(), config.GDriveConfig{FolderID: "folder-123"}, srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}

	tmp := filepath.Join(t.TempDir(), "backup.sql.gz")
	if err := os.WriteFile(tmp, []byte("fake-gzip-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = gd.Upload(context.Background(), UploadRequest{
		LocalPath:    tmp,
		RemoteName:   "2026-12-25-001.sql.gz",
		ExpectedSize: 15,
	})
	if err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("expected size mismatch error, got: %v", err)
	}
}
