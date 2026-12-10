package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/aitorHolzmann/listoElLava/internal/db"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/handlers"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
	"github.com/aitorHolzmann/listoElLava/internal/service"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	if err := run(logger); err != nil {
		logger.Error("server exited with error", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	tzName := os.Getenv("TZ")
	if tzName == "" {
		tzName = "America/Argentina/Buenos_Aires"
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return err
	}
	sched := domain.NewSchedule(loc)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}

	defaultPhonePrefix := strings.TrimSpace(os.Getenv("DEFAULT_PHONE_PREFIX"))
	if defaultPhonePrefix == "" {
		defaultPhonePrefix = domain.DefaultPhonePrefix
	}
	secureCookies := !strings.EqualFold(strings.TrimSpace(os.Getenv("SECURE_COOKIES")), "false")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	store := db.NewStore(pool)
	inAppNotifier := notify.NewInAppNotifier(store, time.Now)
	authSvc := service.NewAuthService(store, time.Now, defaultPhonePrefix)
	adminUserSvc := service.NewAdminUserService(store, time.Now, defaultPhonePrefix)
	queueSvc := service.NewQueueService(store, sched, time.Now)
	queueSvc.SetNotifier(inAppNotifier)
	swapSvc := service.NewSwapService(store, sched, time.Now, inAppNotifier)
	notifSvc := service.NewNotificationService(store, time.Now)
	adminQueueSvc := service.NewAdminQueueService(store, sched, time.Now)

	if err := authSvc.BootstrapAdmin(
		ctx,
		os.Getenv("BOOTSTRAP_ADMIN_EMAIL"),
		os.Getenv("BOOTSTRAP_ADMIN_PASSWORD"),
	); err != nil {
		return err
	}

	if _, err := queueSvc.RunDailyReset(ctx); err != nil {
		logger.ErrorContext(ctx, "initial daily reset failed", slog.String("error", err.Error()))
	}

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				resetCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				if _, resetErr := queueSvc.RunDailyReset(resetCtx); resetErr != nil && !errors.Is(resetErr, context.Canceled) {
					logger.ErrorContext(resetCtx, "background daily reset failed", slog.String("error", resetErr.Error()))
				}
				cancel()
			}
		}
	}()

	router := handlers.NewRouter(handlers.RouterDeps{
		Logger:        logger,
		Pinger:        pool,
		Auth:          authSvc,
		AdminUsers:    adminUserSvc,
		Queue:         queueSvc,
		Swaps:         swapSvc,
		Notifications: notifSvc,
		AdminQueue:    adminQueueSvc,
		Schedule:      sched,
		SecureCookies: secureCookies,
	})

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", slog.String("addr", srv.Addr))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
