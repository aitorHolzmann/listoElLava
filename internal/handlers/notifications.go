package handlers

import (
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/service"
	"github.com/aitorHolzmann/listoElLava/internal/views"
)

type notificationsHandler struct {
	logger        *slog.Logger
	notifications *service.NotificationService
	swaps         *service.SwapService
	loc           *time.Location
}

func (h *notificationsHandler) getNotifications(w http.ResponseWriter, r *http.Request) {
	if h.notifications == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	user, _ := UserFromContext(r.Context())

	props, err := h.buildInboxProps(r, &user)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "list notifications failed",
			slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("error", err.Error()),
		)
		http.Error(w, "error interno del servidor", http.StatusInternalServerError)
		return
	}

	if isHTMX(r) {
		renderComponent(w, h.logger, r, http.StatusOK, views.NotificationsFragment(props))
		return
	}
	renderComponent(w, h.logger, r, http.StatusOK, views.NotificationsPage(props))
}

func (h *notificationsHandler) postMarkRead(w http.ResponseWriter, r *http.Request) {
	if h.notifications == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	notifID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid notification id", http.StatusBadRequest)
		return
	}
	user, _ := UserFromContext(r.Context())

	if err := h.notifications.MarkRead(r.Context(), user.ID, notifID); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			http.Error(w, "notificación no encontrada", http.StatusNotFound)
			return
		}
		h.logger.ErrorContext(r.Context(), "mark notification read failed",
			slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("error", err.Error()),
		)
		http.Error(w, "error interno del servidor", http.StatusInternalServerError)
		return
	}

	if isHTMX(r) {
		props, err := h.buildInboxProps(r, &user)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "reload notifications failed",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("error", err.Error()),
			)
			http.Error(w, "error interno del servidor", http.StatusInternalServerError)
			return
		}
		renderComponent(w, h.logger, r, http.StatusOK, views.NotificationsWithBadgeOOB(props))
		return
	}

	http.Redirect(w, r, "/notifications", http.StatusSeeOther)
}

func (h *notificationsHandler) buildInboxProps(r *http.Request, user *domain.User) (views.NotificationsPageProps, error) {
	inbox, err := h.notifications.ListForUser(r.Context(), user.ID, 50)
	if err != nil {
		return views.NotificationsPageProps{}, err
	}

	loc := h.loc
	if loc == nil {
		loc = time.UTC
	}

	items := make([]views.NotificationViewItem, 0, len(inbox.Items))
	for _, it := range inbox.Items {
		items = append(items, views.NotificationViewItem{
			ID:        it.ID,
			TurnID:    it.TurnID,
			Kind:      it.Kind,
			Message:   it.Message,
			IsRead:    it.ReadAt != nil,
			CreatedAt: it.CreatedAt.In(loc).Format("02/01 15:04"),
		})
	}

	var swapItems []views.PendingSwapViewItem
	if h.swaps != nil {
		swaps, err := h.swaps.ListPendingSwapsForUser(r.Context(), user.ID)
		if err != nil {
			return views.NotificationsPageProps{}, err
		}
		swapItems = make([]views.PendingSwapViewItem, 0, len(swaps))
		for _, sw := range swaps {
			swapItems = append(swapItems, views.PendingSwapViewItem{
				ID:                   sw.ID,
				RequesterPublicLabel: sw.RequesterPublicLabel,
				TargetPublicLabel:    sw.TargetPublicLabel,
				ModuleName:           sw.ModuleName,
				MachineName:          sw.MachineName,
				IsIncoming:           sw.IsIncoming,
				IsOutgoing:           sw.IsOutgoing,
			})
		}
	}

	return views.NotificationsPageProps{
		UnreadCount: inbox.UnreadCount,
		Items:       items,
		Swaps:       swapItems,
		Viewer:      user,
	}, nil
}
