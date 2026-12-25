package storage

import (
	"testing"
	"time"
)

func TestNextSequenceAndFormat(t *testing.T) {
	runTime := time.Date(2026, 12, 25, 0, 0, 5, 0, time.UTC)

	if got := NextSequence("", runTime, nil); got != 1 {
		t.Fatalf("expected sequence 1 on empty folder, got %d", got)
	}

	existing := []RemoteFile{
		{Name: "2026-12-24-005.sql.gz"},
		{Name: "2026-12-25-001.sql.gz"},
		{Name: "2026-12-25-003.dump"},
		{Name: "2026-12-25-notes.txt"},
		{Name: "random-file.sql.gz"},
	}

	got := NextSequence("", runTime, existing)
	if got != 4 {
		t.Fatalf("expected next sequence 4, got %d", got)
	}

	filename := FormatBackupFilename("", runTime, got, 3, ".sql.gz")
	if filename != "2026-12-25-004.sql.gz" {
		t.Fatalf("unexpected formatted filename: %q", filename)
	}

	prefixed := FormatBackupFilename("mtc", runTime, 2, 3, ".dump")
	if prefixed != "mtc-2026-12-25-002.dump" {
		t.Fatalf("unexpected prefixed filename: %q", prefixed)
	}
}

func TestExpiredFilesProtectsUnrelatedAndCurrentBackup(t *testing.T) {
	loc := time.FixedZone("WIB", 7*3600)
	now := time.Date(2026, 12, 25, 0, 1, 0, 0, loc)

	files := []RemoteFile{
		{ID: "1", Name: "2026-12-10-001.sql.gz"}, // 15 days old -> expired (retention 14)
		{ID: "2", Name: "2026-12-11-001.sql.gz"}, // 14 days old -> kept (cutoff is Dec 11)
		{ID: "3", Name: "2026-12-25-001.sql.gz"}, // today -> kept
		{ID: "4", Name: "manual-important.sql"},  // unrelated -> never deleted
		{ID: "5", Name: "2026-11-01-001.dump"},   // very old -> expired unless excluded
	}

	expired := ExpiredFiles("", files, now, 14, "5")
	if len(expired) != 1 || expired[0].ID != "1" {
		t.Fatalf("expected only file ID 1 expired, got %+v", expired)
	}
}

func TestExpiredFilesWithMinKeepPreventsClockSkewWipeout(t *testing.T) {
	// Simulate VPS clock jumping 60 days ahead so all historical backups appear expired.
	futureNow := time.Date(2027, 2, 25, 0, 1, 0, 0, time.UTC)
	files := []RemoteFile{
		{ID: "d1", Name: "2026-12-20-001.sql.gz"},
		{ID: "d2", Name: "2026-12-21-001.sql.gz"},
		{ID: "d3", Name: "2026-12-22-001.sql.gz"},
		{ID: "d4", Name: "2026-12-23-001.sql.gz"},
	}

	// Freshly uploaded "today-new" is 1 keep slot; minKeep=3 must protect d4 and d3 too.
	expired := ExpiredFilesWithMinKeep("", files, futureNow, 14, "today-new", 3)
	if len(expired) != 2 {
		t.Fatalf("expected exactly 2 expired files with minKeep=3, got %+v", expired)
	}
	if expired[0].ID != "d1" || expired[1].ID != "d2" {
		t.Fatalf("expected oldest d1 and d2 expired while keeping d3 and d4, got %+v", expired)
	}
}
