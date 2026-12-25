package scheduler

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/robfig/cron/v3"
)

// ValidateSchedule checks that expr is a valid standard 5-field cron expression
// (minute hour day-of-month month day-of-week).
func ValidateSchedule(expr string) (cron.Schedule, error) {
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	sched, err := parser.Parse(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid cron expression %q (expected 5 fields, e.g. '0 0 * * *'): %w", expr, err)
	}
	return sched, nil
}

// Run blocks and invokes job on the configured cron schedule in loc until ctx is cancelled.
// Overlapping runs are skipped safely so slow uploads never pile up.
func Run(ctx context.Context, expr string, loc *time.Location, job func(context.Context)) error {
	if _, err := ValidateSchedule(expr); err != nil {
		return err
	}
	if loc == nil {
		loc = time.Local
	}

	c := cron.New(
		cron.WithLocation(loc),
		cron.WithChain(
			cron.SkipIfStillRunning(cron.DefaultLogger),
			cron.Recover(cron.DefaultLogger),
		),
	)

	entryID, err := c.AddFunc(expr, func() {
		job(ctx)
	})
	if err != nil {
		return fmt.Errorf("register schedule %q: %w", expr, err)
	}

	c.Start()
	entry := c.Entry(entryID)
	log.Printf("scheduler started schedule=%q timezone=%s next_run=%s",
		expr, loc.String(), entry.Next.Format(time.RFC3339))

	<-ctx.Done()
	log.Printf("shutdown signal received; waiting for active backup job (if any) to finish")
	stopCtx := c.Stop()
	<-stopCtx.Done()
	log.Printf("scheduler stopped cleanly")
	return nil
}
