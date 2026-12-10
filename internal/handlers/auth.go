package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/a-h/templ"
	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/service"
	"github.com/aitorHolzmann/listoElLava/internal/views"
)

const sessionCookieMaxAgeSeconds = 30 * 24 * 3600

type authHandler struct {
	logger          *slog.Logger
	auth            *service.AuthService
	notifications   *service.NotificationService
	loginLimiter    *rateLimiter
	passwordLimiter *rateLimiter
	secureCookies   bool
}

func (h *authHandler) getLogin(w http.ResponseWriter, r *http.Request) {
	if _, ok := UserFromContext(r.Context()); ok {
		redirectAfterAuth(w, r, "/")
		return
	}
	renderComponent(w, h.logger, r, http.StatusOK, views.LoginPage(views.LoginPageProps{}))
}

func (h *authHandler) postLogin(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}

	email := r.FormValue("email")
	password := r.FormValue("password")

	if h.loginLimiter != nil {
		rules := []limitRule{{key: "login:ip:" + clientIP(r), max: loginMaxPerIP}}
		if emailKey := loginEmailRateKey(email); emailKey != "" {
			rules = append(rules, limitRule{key: emailKey, max: loginMaxPerEmail})
		}
		if allowed, retryAfter := h.loginLimiter.allowAll(rules...); !allowed {
			writeRateLimitExceeded(w, r, retryAfter, func() {
				renderComponent(w, h.logger, r, http.StatusTooManyRequests, views.LoginPage(views.LoginPageProps{
					Error: rateLimitExceededMessage,
				}))
			})
			return
		}
	}

	if h.auth == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}

	_, rawToken, err := h.auth.Login(r.Context(), email, password)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalidCredentials):
			renderComponent(w, h.logger, r, http.StatusUnauthorized, views.LoginPage(views.LoginPageProps{
				Error: "Email o contraseña inválidos.",
			}))
		case errors.Is(err, domain.ErrUserInactive):
			renderComponent(w, h.logger, r, http.StatusForbidden, views.LoginPage(views.LoginPageProps{
				Error: "Tu cuenta está inactiva. Contactá al administrador.",
			}))
		default:
			h.logger.ErrorContext(r.Context(), "login failed",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("error", err.Error()),
			)
			renderComponent(w, h.logger, r, http.StatusInternalServerError, views.LoginPage(views.LoginPageProps{
				Error: "No se pudo iniciar sesión.",
			}))
		}
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.secureCookies,
		MaxAge:   sessionCookieMaxAgeSeconds,
	})
	redirectAfterAuth(w, r, "/")
}

func (h *authHandler) postLogout(w http.ResponseWriter, r *http.Request) {
	if h.auth != nil {
		if cookie, err := r.Cookie(SessionCookieName); err == nil && cookie.Value != "" {
			if logoutErr := h.auth.Logout(r.Context(), cookie.Value); logoutErr != nil {
				h.logger.ErrorContext(r.Context(), "logout delete session failed",
					slog.String("request_id", RequestIDFromContext(r.Context())),
					slog.String("error", logoutErr.Error()),
				)
			}
		}
	}

	h.clearSessionCookie(w)
	redirectAfterAuth(w, r, "/login")
}

func (h *authHandler) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.secureCookies,
		MaxAge:   -1,
	})
}

func (h *authHandler) getProfile(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFromContext(r.Context())
	unread := unreadCountFor(r.Context(), h.logger, r, h.notifications, &user)
	renderComponent(w, h.logger, r, http.StatusOK, views.ProfilePage(views.ProfilePageProps{User: user, UnreadCount: unread}))
}

func (h *authHandler) postProfile(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.auth == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	user, _ := UserFromContext(r.Context())
	unread := unreadCountFor(r.Context(), h.logger, r, h.notifications, &user)

	updated, err := h.auth.UpdateProfile(r.Context(), user.ID, r.FormValue("name"), r.FormValue("phone"))
	if err != nil {
		status := http.StatusInternalServerError
		msg := "No se pudo actualizar el perfil."
		if errors.Is(err, domain.ErrValidation) {
			status = http.StatusUnprocessableEntity
			msg = "El nombre es obligatorio."
		} else {
			h.logger.ErrorContext(r.Context(), "update profile failed",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("error", err.Error()),
			)
		}
		renderComponent(w, h.logger, r, status, views.ProfilePage(views.ProfilePageProps{
			User:        user,
			UnreadCount: unread,
			Error:       msg,
		}))
		return
	}

	renderComponent(w, h.logger, r, http.StatusOK, views.ProfilePage(views.ProfilePageProps{
		User:        updated,
		UnreadCount: unread,
		Notice:      "Perfil actualizado.",
	}))
}

func (h *authHandler) postProfilePassword(w http.ResponseWriter, r *http.Request) {
	if !parseFormWithLimit(w, r) {
		return
	}
	if h.auth == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	user, _ := UserFromContext(r.Context())

	if h.passwordLimiter != nil {
		rules := []limitRule{
			{key: "pw:user:" + strconv.FormatInt(user.ID, 10), max: passwordMaxPerUser},
			{key: "pw:ip:" + clientIP(r), max: passwordMaxPerIP},
		}
		if allowed, retryAfter := h.passwordLimiter.allowAll(rules...); !allowed {
			writeRateLimitExceeded(w, r, retryAfter, func() {
				unread := unreadCountFor(r.Context(), h.logger, r, h.notifications, &user)
				renderComponent(w, h.logger, r, http.StatusTooManyRequests, views.ProfilePage(views.ProfilePageProps{
					User:        user,
					UnreadCount: unread,
					Error:       rateLimitExceededMessage,
				}))
			})
			return
		}
	}

	err := h.auth.ChangePassword(
		r.Context(),
		user.ID,
		r.FormValue("current_password"),
		r.FormValue("new_password"),
	)
	if err != nil {
		unread := unreadCountFor(r.Context(), h.logger, r, h.notifications, &user)
		status := http.StatusInternalServerError
		msg := "No se pudo cambiar la contraseña."
		switch {
		case errors.Is(err, domain.ErrInvalidCredentials):
			status = http.StatusUnauthorized
			msg = "La contraseña actual es incorrecta."
		case errors.Is(err, domain.ErrValidation):
			status = http.StatusUnprocessableEntity
			msg = "La nueva contraseña debe tener al menos 6 caracteres."
		default:
			h.logger.ErrorContext(r.Context(), "change password failed",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("error", err.Error()),
			)
		}
		renderComponent(w, h.logger, r, status, views.ProfilePage(views.ProfilePageProps{
			User:        user,
			UnreadCount: unread,
			Error:       msg,
		}))
		return
	}

	h.clearSessionCookie(w)
	redirectAfterAuth(w, r, "/login")
}

func unreadCountFor(ctx context.Context, logger *slog.Logger, r *http.Request, svc *service.NotificationService, viewer *domain.User) int64 {
	if viewer == nil || svc == nil {
		return 0
	}
	inbox, err := svc.ListForUser(ctx, viewer.ID, 1)
	if err != nil {
		logger.ErrorContext(ctx, "count unread notifications failed",
			slog.String("request_id", RequestIDFromContext(ctx)),
			slog.String("error", err.Error()),
		)
		return 0
	}
	return inbox.UnreadCount
}

func renderComponent(w http.ResponseWriter, logger *slog.Logger, r *http.Request, status int, comp templ.Component) {
	if _, ok := UserFromContext(r.Context()); ok {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Vary", "Cookie")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := comp.Render(r.Context(), w); err != nil {
		logger.ErrorContext(r.Context(), "render templ component failed",
			slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("error", err.Error()),
		)
	}
}
