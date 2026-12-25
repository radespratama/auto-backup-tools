package scheduler

import (
	"testing"
	"time"
)

func TestValidateScheduleMidnight(t *testing.T) {
	sched, err := ValidateSchedule("0 0 * * *")
	if err != nil {
		t.Fatalf("expected valid midnight cron, got %v", err)
	}

	base := time.Date(2026, 12, 25, 14, 30, 0, 0, time.UTC)
	next := sched.Next(base)
	want := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("expected next run %s, got %s", want, next)
	}

	if _, err := ValidateSchedule("not-a-cron"); err == nil {
		t.Fatalf("expected error for invalid cron expression")
	}
}
