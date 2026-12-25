package storage

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tools-client-backup/internal/config"
)

func TestS3CheckListUploadDelete(t *testing.T) {
	var uploadedKey string
	var deletedKey string
	var headLen string = "12"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/backup-mtc" && r.URL.Query().Get("list-type") == "2":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>backup-mtc</Name>
  <IsTruncated>false</IsTruncated>
  <Contents>
    <Key>prod/2026-12-25-001.sql.gz</Key>
    <LastModified>2026-12-25T00:00:05.000Z</LastModified>
    <Size>512</Size>
  </Contents>
  <Contents>
    <Key>prod/nested/2026-12-25-009.sql.gz</Key>
    <LastModified>2026-12-25T00:00:05.000Z</LastModified>
    <Size>512</Size>
  </Contents>
</ListBucketResult>`)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/backup-mtc/"):
			_, _ = io.Copy(io.Discard, r.Body)
			uploadedKey = strings.TrimPrefix(r.URL.Path, "/backup-mtc/")
			w.Header().Set("ETag", `"deadbeef"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodHead && strings.HasPrefix(r.URL.Path, "/backup-mtc/"):
			w.Header().Set("Content-Length", headLen)
			w.Header().Set("ETag", `"deadbeef"`)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/backup-mtc/"):
			deletedKey = strings.TrimPrefix(r.URL.Path, "/backup-mtc/")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected S3 request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	store, err := NewS3(context.Background(), config.S3Config{
		Endpoint:        srv.URL,
		Region:          "auto",
		Bucket:          "backup-mtc",
		AccessKeyID:     "test-ak",
		SecretAccessKey: "test-sk",
		Prefix:          "prod",
		ForcePathStyle:  true,
	})
	if err != nil {
		t.Fatalf("NewS3 failed: %v", err)
	}

	if err := store.Check(context.Background()); err != nil {
		t.Fatalf("Check failed: %v", err)
	}

	files, err := store.List(context.Background(), "2026-12-25-")
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(files) != 1 || files[0].Name != "2026-12-25-001.sql.gz" || files[0].ID != "prod/2026-12-25-001.sql.gz" {
		t.Fatalf("unexpected listed files: %+v", files)
	}

	tmp := filepath.Join(t.TempDir(), "backup.sql.gz")
	if err := os.WriteFile(tmp, []byte("gzip-content"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := store.Upload(context.Background(), UploadRequest{
		LocalPath:    tmp,
		RemoteName:   "2026-12-25-002.sql.gz",
		SHA256:       "abc123",
		ExpectedSize: 12,
	})
	if err != nil {
		t.Fatalf("Upload failed: %v", err)
	}
	if uploadedKey != "prod/2026-12-25-002.sql.gz" || res.ID != "prod/2026-12-25-002.sql.gz" {
		t.Fatalf("unexpected upload key/result: key=%q res=%+v", uploadedKey, res)
	}

	// Verify size mismatch fails upload.
	headLen = "4"
	if _, err := store.Upload(context.Background(), UploadRequest{
		LocalPath:    tmp,
		RemoteName:   "2026-12-25-003.sql.gz",
		ExpectedSize: 12,
	}); err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("expected S3 size mismatch error, got: %v", err)
	}

	if err := store.Delete(context.Background(), "prod/2026-12-25-001.sql.gz"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if deletedKey != "prod/2026-12-25-001.sql.gz" {
		t.Fatalf("unexpected deleted key: %q", deletedKey)
	}
}
