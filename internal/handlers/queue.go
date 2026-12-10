package handlers

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/aitorHolzmann/listoElLava/internal/domain"
	"github.com/aitorHolzmann/listoElLava/internal/notify"
	"github.com/aitorHolzmann/listoElLava/internal/service"
	"github.com/aitorHolzmann/listoElLava/internal/views"
)

type queueHandler struct {
	logger        *slog.Logger
	queue         *service.QueueService
	notifications *service.NotificationService
	sched         domain.Schedule
}

func (h *queueHandler) postJoin(w http.ResponseWriter, r *http.Request) {
	if h.queue == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	slug := r.PathValue("slug")
	user, _ := UserFromContext(r.Context())

	res, err := h.queue.BookWasher(r.Context(), user, slug)
	if err != nil {
		h.writeQueueError(w, r, err)
		return
	}

	redirectAfterAuth(w, r, "/turns/"+strconv.FormatInt(res.WasherTurn.ID, 10))
}

func (h *queueHandler) getTurn(w http.ResponseWriter, r *http.Request) {
	if h.queue == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	turnID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid turn id", http.StatusBadRequest)
		return
	}

	detail, err := h.queue.GetTurnDetail(r.Context(), turnID)
	if err != nil {
		h.writeQueueError(w, r, err)
		return
	}

	var viewerPtr *domain.User
	if viewer, ok := UserFromContext(r.Context()); ok {
		viewerPtr = &viewer
	}
	if detail.Turn.IsTerminal() && viewerPtr == nil {
		redirectToLogin(w, r)
		return
	}
	props := h.buildTurnDetailProps(r, detail, viewerPtr)

	if isHTMX(r) {
		renderComponent(w, h.logger, r, http.StatusOK, views.TurnDetailFragment(props))
		return
	}
	renderComponent(w, h.logger, r, http.StatusOK, views.TurnDetailPage(props))
}

func (h *queueHandler) postStart(w http.ResponseWriter, r *http.Request) {
	if h.queue == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	turnID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid turn id", http.StatusBadRequest)
		return
	}
	user, _ := UserFromContext(r.Context())

	res, err := h.queue.StartTurn(r.Context(), user, turnID)
	if err != nil {
		h.writeQueueError(w, r, err)
		return
	}

	redirectAfterAuth(w, r, "/turns/"+strconv.FormatInt(res.StartedTurn.ID, 10))
}

func (h *queueHandler) postRelease(w http.ResponseWriter, r *http.Request) {
	if h.queue == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	turnID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid turn id", http.StatusBadRequest)
		return
	}
	user, _ := UserFromContext(r.Context())

	res, err := h.queue.ReleaseTurn(r.Context(), user, turnID)
	if err != nil {
		h.writeQueueError(w, r, err)
		return
	}

	turnURL := "/turns/" + strconv.FormatInt(res.ReleasedTurn.ID, 10)
	if isHTMX(r) {
		h.renderTurnCardAfterAction(w, r, res.ReleasedTurn.ID, "Turno marcado como libre.", res.WhatsApp)
		return
	}

	http.Redirect(w, r, turnURL, http.StatusSeeOther)
}

func (h *queueHandler) postCancel(w http.ResponseWriter, r *http.Request) {
	if h.queue == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	turnID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid turn id", http.StatusBadRequest)
		return
	}
	user, _ := UserFromContext(r.Context())

	res, err := h.queue.CancelTurn(r.Context(), user, turnID)
	if err != nil {
		h.writeQueueError(w, r, err)
		return
	}

	turnURL := "/turns/" + strconv.FormatInt(res.CancelledTurn.ID, 10)
	if isHTMX(r) {
		h.renderTurnCardAfterAction(w, r, res.CancelledTurn.ID, "Turno cancelado.", res.WhatsApp)
		return
	}

	http.Redirect(w, r, turnURL, http.StatusSeeOther)
}

func (h *queueHandler) postNudge(w http.ResponseWriter, r *http.Request) {
	if h.queue == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	turnID, err := parsePathID(r.PathValue("id"))
	if err != nil {
		http.Error(w, "invalid turn id", http.StatusBadRequest)
		return
	}
	user, _ := UserFromContext(r.Context())

	res, err := h.queue.NudgeOvertime(r.Context(), user, turnID)
	if err != nil {
		h.writeQueueError(w, r, err)
		return
	}

	wa := res.WhatsApp
	renderActionFeedback(w, h.logger, r, views.ActionFeedbackProps{
		Title:    "Aviso de atraso",
		Notice:   "Aviso registrado.",
		BackURL:  "/turns/" + strconv.FormatInt(res.Turn.ID, 10),
		WhatsApp: &wa,
	})
}

func (h *queueHandler) buildTurnDetailProps(r *http.Request, detail service.TurnDetailView, viewer *domain.User) views.TurnDetailPageProps {
	loc := h.sched.Loc
	if loc == nil {
		loc = time.UTC
	}

	var closeReason string
	if detail.Turn.CloseReason != nil {
		closeReason = string(*detail.Turn.CloseReason)
	}

	var estWindow string
	if detail.EstimatedStart != nil && detail.EstimatedEnd != nil {
		estWindow = fmt.Sprintf("%s – %s", detail.EstimatedStart.In(loc).Format("15:04"), detail.EstimatedEnd.In(loc).Format("15:04"))
	}

	timerLabel, timerSinceISO, timerElapsed := formatTimerDisplay(detail.TimerKind, detail.TimerSince, detail.TimerDuration)

	actions := detail.ActionsFor(viewer, h.sched)
	if detail.Machine.Kind == domain.KindDryer && !detail.Machine.Enabled && (viewer == nil || !viewer.IsAdmin()) {
		actions.CanNudge = false
	}

	var adminWaURL string
	if viewer != nil && viewer.IsAdmin() && viewer.Active {
		phone, err := h.queue.GetTurnOwnerPhoneForAdmin(r.Context(), *viewer, detail.Turn.ID)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "get admin turn owner phone failed",
				slog.String("request_id", RequestIDFromContext(r.Context())),
				slog.String("error", err.Error()),
			)
		} else if phone != "" {
			adminWaURL = notify.BuildWhatsAppURL(phone, "")
		}
	}

	unread := unreadCountFor(r.Context(), h.logger, r, h.notifications, viewer)

	return views.TurnDetailPageProps{
		TurnID:               detail.Turn.ID,
		ModuleName:           detail.Module.Name,
		ModuleSlug:           detail.Module.Slug,
		MachineName:          detail.Machine.Name,
		MachineKind:          string(detail.Machine.Kind),
		MachineEnabled:       detail.Machine.Enabled,
		OwnerPublicLabel:     detail.OwnerPublicLabel,
		Status:               string(detail.Turn.Status),
		CloseReason:          closeReason,
		EstimatedWindow:      estWindow,
		TimerLabel:           timerLabel,
		TimerKind:            string(detail.TimerKind),
		TimerSinceISO:        timerSinceISO,
		TimerElapsedText:     timerElapsed,
		CycleDurationMinutes: detail.Turn.CycleDurationMinutes,
		CanStart:             actions.CanStart,
		CanTakeOver:          actions.CanTakeOver,
		CanRelease:           actions.CanRelease,
		CanCancel:            actions.CanCancel,
		CanNudge:             actions.CanNudge,
		AdminWhatsAppURL:     adminWaURL,
		Viewer:               viewer,
		UnreadCount:          unread,
	}
}

func parsePathID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, domain.ErrValidation
	}
	return id, nil
}

func formatDurationMMSS(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	totalSeconds := int(d.Seconds())
	minutes := totalSeconds / 60
	seconds := totalSeconds % 60
	return fmt.Sprintf("%02d:%02d", minutes, seconds)
}

// writeQueueError renders a queue action failure as the app's HTML feedback
// view (fragment for HTMX requests, full page otherwise) instead of plain text,
// preserving the original status codes and Spanish messages.
func (h *queueHandler) writeQueueError(w http.ResponseWriter, r *http.Request, err error) {
	status, msg := 0, ""
	switch {
	case errors.Is(err, domain.ErrNotFound):
		status, msg = http.StatusNotFound, "turno o módulo no encontrado"
	case errors.Is(err, domain.ErrForbidden):
		status, msg = http.StatusForbidden, "acción no permitida"
	case errors.Is(err, domain.ErrUserInactive):
		status, msg = http.StatusForbidden, "tu cuenta está inactiva"
	case errors.Is(err, domain.ErrOutsideOperatingDays):
		status, msg = http.StatusUnprocessableEntity, "solo se opera de lunes a viernes"
	case errors.Is(err, domain.ErrBookingClosed):
		status, msg = http.StatusUnprocessableEntity, "la reserva abre a las 06:00"
	case errors.Is(err, domain.ErrCutoffExceeded):
		status, msg = http.StatusUnprocessableEntity, "el horario estimado supera el límite de las 19:59"
	case errors.Is(err, domain.ErrMachineDisabled):
		status, msg = http.StatusUnprocessableEntity, "la máquina está deshabilitada"
	case errors.Is(err, domain.ErrDryerDirectBookingForbidden):
		status, msg = http.StatusUnprocessableEntity, "no podés anotarte directo al secarropas"
	case errors.Is(err, domain.ErrMachineNotOpenYet):
		status, msg = http.StatusUnprocessableEntity, "la máquina habilita el inicio desde las 08:00"
	case errors.Is(err, domain.ErrNotInOvertime):
		status, msg = http.StatusUnprocessableEntity, "el turno actual todavía está dentro de su tiempo"
	case errors.Is(err, domain.ErrNudgeCooldown):
		w.Header().Set("Retry-After", strconv.Itoa(int(domain.NudgeCooldown.Seconds())))
		status, msg = http.StatusTooManyRequests, "ya enviaste un aviso recientemente; esperá unos minutos antes de volver a avisar"
	case errors.Is(err, domain.ErrWeeklyQuotaExceeded):
		status, msg = http.StatusConflict, "ya utilizaste tu turno semanal de lavarropas"
	case errors.Is(err, domain.ErrAlreadyQueuedOnMachine):
		status, msg = http.StatusConflict, "ya tenés un turno activo en esta máquina"
	case errors.Is(err, domain.ErrInvalidTransition), errors.Is(err, domain.ErrConflict):
		status, msg = http.StatusConflict, "el estado del turno cambió y no permite esta acción"
	case errors.Is(err, domain.ErrValidation):
		status, msg = http.StatusBadRequest, "datos inválidos"
	default:
		h.logger.ErrorContext(r.Context(), "queue handler error",
			slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("error", err.Error()),
		)
		status, msg = http.StatusInternalServerError, "error interno del servidor"
	}

	var viewerPtr *domain.User
	if viewer, ok := UserFromContext(r.Context()); ok {
		viewerPtr = &viewer
	}
	props := views.ActionFeedbackProps{
		Title:       "Error",
		Notice:      msg,
		BackURL:     "/",
		Viewer:      viewerPtr,
		UnreadCount: unreadCountFor(r.Context(), h.logger, r, h.notifications, viewerPtr),
	}
	if isHTMX(r) {
		renderComponent(w, h.logger, r, status, views.ActionFeedbackFragment(props))
		return
	}
	renderComponent(w, h.logger, r, status, views.ActionFeedbackPage(props))
}

// renderTurnCardAfterAction re-renders the whole turn card after a state-changing
// HTMX action so the page never mixes the new feedback with stale status or buttons.
func (h *queueHandler) renderTurnCardAfterAction(w http.ResponseWriter, r *http.Request, turnID int64, notice string, wa *notify.WhatsAppPrompt) {
	detail, err := h.queue.GetTurnDetail(r.Context(), turnID)
	if err != nil {
		h.writeQueueError(w, r, err)
		return
	}
	var viewerPtr *domain.User
	if viewer, ok := UserFromContext(r.Context()); ok {
		viewerPtr = &viewer
	}
	props := h.buildTurnDetailProps(r, detail, viewerPtr)
	props.Notice = notice
	props.WhatsApp = wa
	renderComponent(w, h.logger, r, http.StatusOK, views.TurnDetailFragment(props))
}
