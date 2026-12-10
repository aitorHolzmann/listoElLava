package handlers

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/service"
)

type DBPinger interface {
	Ping(ctx context.Context) error
}

type RouterDeps struct {
	Logger        *slog.Logger
	Pinger        DBPinger
	Auth          *service.AuthService
	AdminUsers    *service.AdminUserService
	Queue         *service.QueueService
	Swaps         *service.SwapService
	Notifications *service.NotificationService
	AdminQueue    *service.AdminQueueService
	Schedule      domain.Schedule
	Clock         func() time.Time
	SecureCookies bool
}

func NewMux(logger *slog.Logger, pinger DBPinger) http.Handler {
	return NewRouter(RouterDeps{
		Logger:        logger,
		Pinger:        pinger,
		SecureCookies: true,
	})
}

func NewRouter(deps RouterDeps) http.Handler {
	logger := deps.Logger
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if deps.Pinger == nil {
			logger.ErrorContext(r.Context(), "healthz missing pinger", slog.String("request_id", RequestIDFromContext(r.Context())))
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unavailable"}`))
			return
		}
		if err := deps.Pinger.Ping(ctx); err != nil {
			logger.ErrorContext(r.Context(), "healthz database ping failed",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("error", err.Error()),
			)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unavailable"}`))
			return
		}

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	mux.HandleFunc("GET /static/{file}", serveStatic)

	sched := deps.Schedule
	if sched.Loc == nil {
		sched = domain.NewSchedule(time.UTC)
	}

	homeH := &homeHandler{
		logger:        logger,
		queue:         deps.Queue,
		swaps:         deps.Swaps,
		notifications: deps.Notifications,
		sched:         sched,
	}
	mux.HandleFunc("GET /{$}", homeH.getHome)

	authH := &authHandler{
		logger:          logger,
		auth:            deps.Auth,
		notifications:   deps.Notifications,
		loginLimiter:    newRateLimiter(deps.Clock, authRateLimitWindow),
		passwordLimiter: newRateLimiter(deps.Clock, authRateLimitWindow),
		secureCookies:   deps.SecureCookies,
	}
	mux.HandleFunc("GET /login", authH.getLogin)
	mux.HandleFunc("POST /login", withMaxBodyBytes(authH.postLogin))
	mux.HandleFunc("POST /logout", withMaxBodyBytes(authH.postLogout))
	mux.HandleFunc("GET /profile", requireAuth(authH.getProfile))
	mux.HandleFunc("POST /profile", requireAuth(withMaxBodyBytes(authH.postProfile)))
	mux.HandleFunc("POST /profile/password", requireAuth(withMaxBodyBytes(authH.postProfilePassword)))

	adminH := &adminUsersHandler{
		logger:        logger,
		adminUsers:    deps.AdminUsers,
		queue:         deps.Queue,
		notifications: deps.Notifications,
		sched:         sched,
	}
	mux.HandleFunc("GET /admin", requireAdmin(adminH.getAdmin))
	mux.HandleFunc("POST /admin/users", requireAdmin(withMaxBodyBytes(adminH.postCreateUser)))
	mux.HandleFunc("POST /admin/users/{id}", requireAdmin(withMaxBodyBytes(adminH.postUpdateUser)))
	mux.HandleFunc("POST /admin/users/{id}/reset-password", requireAdmin(withMaxBodyBytes(adminH.postResetPassword)))
	mux.HandleFunc("POST /admin/users/{id}/toggle-active", requireAdmin(withMaxBodyBytes(adminH.postToggleActive)))

	queueH := &queueHandler{
		logger:        logger,
		queue:         deps.Queue,
		notifications: deps.Notifications,
		sched:         sched,
	}
	mux.HandleFunc("POST /modules/{slug}/join", requireAuth(withMaxBodyBytes(queueH.postJoin)))
	mux.HandleFunc("GET /turns/{id}", queueH.getTurn)
	mux.HandleFunc("POST /turns/{id}/start", requireAuth(withMaxBodyBytes(queueH.postStart)))
	mux.HandleFunc("POST /turns/{id}/release", requireAuth(withMaxBodyBytes(queueH.postRelease)))
	mux.HandleFunc("POST /turns/{id}/cancel", requireAuth(withMaxBodyBytes(queueH.postCancel)))
	mux.HandleFunc("POST /turns/{id}/nudge", requireAuth(withMaxBodyBytes(queueH.postNudge)))

	swapH := &swapsHandler{
		logger: logger,
		swaps:  deps.Swaps,
	}
	mux.HandleFunc("POST /swaps", requireAuth(withMaxBodyBytes(swapH.postRequestSwap)))
	mux.HandleFunc("POST /swaps/{id}/accept", requireAuth(withMaxBodyBytes(swapH.postAcceptSwap)))
	mux.HandleFunc("POST /swaps/{id}/reject", requireAuth(withMaxBodyBytes(swapH.postRejectSwap)))
	mux.HandleFunc("POST /swaps/{id}/cancel", requireAuth(withMaxBodyBytes(swapH.postCancelSwap)))

	notifH := &notificationsHandler{
		logger:        logger,
		notifications: deps.Notifications,
		swaps:         deps.Swaps,
		loc:           sched.Loc,
	}
	mux.HandleFunc("GET /notifications", requireAuth(notifH.getNotifications))
	mux.HandleFunc("POST /notifications/{id}/read", requireAuth(withMaxBodyBytes(notifH.postMarkRead)))

	adminQueueH := &adminQueueHandler{
		logger:     logger,
		adminQueue: deps.AdminQueue,
	}
	mux.HandleFunc("POST /admin/turns", requireAdmin(withMaxBodyBytes(adminQueueH.postAddTurn)))
	mux.HandleFunc("POST /admin/machines/{id}/reorder", requireAdmin(withMaxBodyBytes(adminQueueH.postReorderMachine)))
	mux.HandleFunc("POST /admin/machines/{id}/toggle", requireAdmin(withMaxBodyBytes(adminQueueH.postToggleMachine)))

	csrf := http.NewCrossOriginProtection()
	return withRequestID(logger, withSession(logger, deps.Auth, csrf.Handler(mux)))
}
