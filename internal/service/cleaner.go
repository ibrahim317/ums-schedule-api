package service

import (
	"context"
	"log/slog"
	"time"
)

// StartCleaner launches a background goroutine that periodically purges expired events (> retention days).
func StartCleaner(ctx context.Context, svc *ScheduleService, interval time.Duration, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	go func() {
		runPurge := func() {
			pCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			deleted, err := svc.PurgeExpired(pCtx)
			if err != nil {
				logger.Error("retention cleanup failed", "error", err)
				return
			}
			if deleted > 0 {
				logger.Info("retention cleanup purged expired records", "rows_deleted", deleted)
			}
		}

		// Initial sweep on startup
		runPurge()

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				runPurge()
			}
		}
	}()
}
