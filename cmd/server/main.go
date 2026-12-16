package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ibrahim317/ums-schedule-api/internal/cache"
	"github.com/ibrahim317/ums-schedule-api/internal/config"
	"github.com/ibrahim317/ums-schedule-api/internal/httpapi"
	"github.com/ibrahim317/ums-schedule-api/internal/service"
	"github.com/ibrahim317/ums-schedule-api/internal/store/sqlite"
	"github.com/ibrahim317/ums-schedule-api/web"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.Load()
	if err != nil {
		logger.Error("configuration error", "error", err)
		os.Exit(1)
	}

	st, err := sqlite.Open(cfg.DBPath, cfg.Location)
	if err != nil {
		logger.Error("failed to initialize sqlite store", "error", err, "db_path", cfg.DBPath)
		os.Exit(1)
	}
	defer func() { _ = st.Close() }()

	snap := cache.NewSnapshotCache(cfg.RetentionDays)
	svc := service.NewScheduleService(st, snap, cfg.Location, cfg.DefaultTimezone, cfg.RetentionDays)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Initial snapshot build & start hourly 7-day retention cleaner
	if err := svc.RefreshSnapshot(ctx); err != nil {
		logger.Error("failed initial snapshot load", "error", err)
		os.Exit(1)
	}
	service.StartCleaner(ctx, svc, cfg.CleanupInterval, logger)

	limiter := httpapi.NewPublicRateLimiter(httpapi.RateLimitConfig{
		PairBurst:        cfg.RateLimitPairBurst,
		PairRefill:       cfg.RateLimitPairRefill,
		IPMaxDistinctIDs: cfg.RateLimitIPMaxDistinctIDs,
		IPMaxRequests:    cfg.RateLimitIPMaxRequests,
		IPWindow:         cfg.RateLimitIPWindow,
	})

	adminFS, err := web.AdminFS()
	if err != nil {
		logger.Error("failed to load embedded admin UI", "error", err)
		os.Exit(1)
	}

	router := httpapi.NewRouter(cfg, svc, limiter, adminFS, logger)

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		logger.Info("ums-schedule-api started",
			"port", cfg.Port,
			"db_path", cfg.DBPath,
			"timezone", cfg.DefaultTimezone,
			"retention_days", cfg.RetentionDays,
			"trust_proxy", cfg.TrustProxy,
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down server")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "error", err)
	}
}
